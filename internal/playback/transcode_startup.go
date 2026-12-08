package playback

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"
)

// ffmpegFilterSetupFailure is FFmpeg's graph-configuration error line, shared
// with the bitmap subtitle composite classifier.
const ffmpegFilterSetupFailure = "Error reinitializing filters!"

// TranscodeStartFunc launches one FFmpeg attempt. StartTranscode is the
// production implementation; callers substitute their own seams.
type TranscodeStartFunc func(context.Context, TranscodeOpts) (*TranscodeSession, error)

// TranscodeStartupRetry selects the single legacy retry a startup takes when
// its automatic pipeline is not enabled and FFmpeg exits before its first
// manifest. An enabled pipeline never takes it: its last stage is software.
type TranscodeStartupRetry uint8

const (
	// TranscodeStartupRetryNone fails on the first early exit.
	TranscodeStartupRetryNone TranscodeStartupRetry = iota
	// TranscodeStartupRetryOtherDevice retries one clean generation on the
	// acceleration StartupRetryHWAccel returns, preferring another configured
	// render device. It is the native local transport's policy.
	TranscodeStartupRetryOtherDevice
	// TranscodeStartupRetryAccelChange retries only when StartupRetryHWAccel
	// changes the acceleration (VideoToolbox to software). It is the transcode
	// node's policy.
	TranscodeStartupRetryAccelChange
)

// TranscodeStartup configures StartReadyTranscode and StartReconstructTranscode.
type TranscodeStartup struct {
	// Timeout bounds each attempt's wait for its first manifest. Zero uses
	// ManifestStartupTimeout.
	Timeout time.Duration
	// Budget bounds the whole startup across every attempt, spawn included.
	// Zero leaves the startup bounded only by each attempt's Timeout and the
	// caller's context, which under hw_accel=auto can total one Timeout per
	// execution path. Callers that must answer within a request-level deadline
	// set it explicitly.
	Budget time.Duration
	// Start launches one attempt. Nil uses StartTranscode.
	Start TranscodeStartFunc
	// LegacyRetry applies only when the pipeline is not enabled.
	LegacyRetry TranscodeStartupRetry
}

// TranscodeStartupError reports a startup whose FFmpeg process never produced
// its first manifest. A StartTranscode error is returned unchanged instead, so
// errors.As distinguishes a readiness failure from a spawn failure.
type TranscodeStartupError struct {
	// Err is the final attempt's readiness error.
	Err error
	// WasRunning is true when the final attempt was still running at the
	// deadline (fresh start only; the process has been closed).
	WasRunning bool
	// FailedDevice is the concrete device the final attempt ran on.
	FailedDevice string
}

func (e *TranscodeStartupError) Error() string {
	return fmt.Sprintf("transcode did not become ready: %v", e.Err)
}

func (e *TranscodeStartupError) Unwrap() error { return e.Err }

// StartReadyTranscode starts FFmpeg for a fresh generation and returns only
// after its first playable manifest. When FFmpeg exits before that manifest,
// an enabled pipeline moves to its next safer path, and a disabled one takes
// startup.LegacyRetry. A process still running at the deadline is closed and
// the start fails; it is never duplicated by a second encoder. Every failed
// attempt is closed, output directory included.
func StartReadyTranscode(ctx context.Context, pipeline *AutoTranscodePipeline, startup TranscodeStartup) (*TranscodeSession, error) {
	return runTranscodeStartup(ctx, pipeline, startup, false)
}

// StartReconstructTranscode rebuilds a lost generation in its existing output
// directory. It differs from StartReadyTranscode in three ways:
//   - With no fallback available (a disabled pipeline whose legacy retry does
//     not apply) it starts once and returns without waiting, because segment
//     requests already wait for a reconstructed process.
//   - A process still running at the deadline is kept and returned.
//   - A failed attempt followed by another is stopped with CloseProcess,
//     keeping segments the client may still request; only the final failure
//     closes the session and its directory.
func StartReconstructTranscode(ctx context.Context, pipeline *AutoTranscodePipeline, startup TranscodeStartup) (*TranscodeSession, error) {
	if !pipeline.Enabled() {
		if _, retryable := legacyStartupRetry(startup.LegacyRetry, pipeline.Current(), ""); !retryable {
			return startup.start(context.WithoutCancel(ctx), pipeline.Current())
		}
	}
	return runTranscodeStartup(context.WithoutCancel(ctx), pipeline, startup, true)
}

func (startup TranscodeStartup) start(ctx context.Context, opts TranscodeOpts) (*TranscodeSession, error) {
	if startup.Start == nil {
		return StartTranscode(ctx, opts)
	}
	return startup.Start(ctx, opts)
}

func (startup TranscodeStartup) timeout() time.Duration {
	if startup.Timeout <= 0 {
		return ManifestStartupTimeout
	}
	return startup.Timeout
}

// runTranscodeStartup starts attempts until one produces a manifest. See
// StartReconstructTranscode for the reconstruct rules.
func runTranscodeStartup(ctx context.Context, pipeline *AutoTranscodePipeline, startup TranscodeStartup, reconstruct bool) (*TranscodeSession, error) {
	// A fresh start stops waiting when its request ends: the caller holds the
	// session lifecycle lock for the whole wait and discards the transport once
	// its request is gone, so waiting on only delays the client's retry. A
	// reconstruct serves every segment request waiting on it, so it outlives
	// the one that triggered it — unless an overall startup budget bounds it,
	// so a fallback chain cannot outlive the caller's request budget.
	// Derived from the caller's ctx, so an explicit cancel still propagates.
	waitCtx := ctx
	if startup.Budget > 0 {
		budgetCtx, cancel := context.WithTimeout(ctx, startup.Budget)
		defer cancel()
		ctx = budgetCtx
		waitCtx = budgetCtx
	} else if reconstruct {
		waitCtx = context.WithoutCancel(ctx)
	}
	attempt := pipeline.Current()
	legacyRetryUsed := false
	for {
		if ctx.Err() != nil {
			// The overall budget ended between attempts: report it as a
			// readiness failure so callers keep the same classification.
			return nil, &TranscodeStartupError{Err: ctx.Err()}
		}
		session, err := startup.start(ctx, attempt)
		if err != nil {
			// Validation, directory, and exec failures are not hardware
			// failures; another path cannot fix them.
			return nil, err
		}

		_, err = session.WaitForGenerationManifestContext(waitCtx, startup.timeout())
		if err == nil {
			pipeline.RememberSuccess()
			return session, nil
		}
		// A decoder-confirmed rejection is terminal for this candidate, not a
		// hardware/safety failure another execution path can fix: advancing the
		// auto pipeline (or the legacy retry) would rebuild the same undecodable
		// bytes and multiply transcode starts. Surface the typed verdict so the
		// caller's rotation loop substitutes a different provider candidate.
		if errors.Is(err, ErrSourceDecodeRejected) {
			_ = session.Close()
			return nil, err
		}
		if ctx.Err() != nil {
			// The overall budget ended during this attempt's wait (or the
			// caller went away on a fresh start, where waitCtx is ctx).
			// Either way this says nothing about the device, so the
			// pipeline neither advances nor remembers a result. Report the
			// budget/request cause so callers classify it as the request
			// deadline, not as this attempt's unrelated per-attempt timeout.
			// (A reconstruct whose shared lifetime outlives its trigger
			// reports the per-attempt wait error below instead: the budget
			// did not end, the trigger just left while others may wait.)
			wasRunning := session.IsRunning()
			failedDevice := session.Opts().HWDevice
			_ = session.Close()
			return nil, &TranscodeStartupError{Err: ctx.Err(), WasRunning: wasRunning, FailedDevice: failedDevice}
		}

		// A generation that muxes segments without decoding a frame cannot show
		// a picture on this path. It is still running, so the process-exit
		// branch below would neither advance nor retry it: stop it and treat it
		// as the failure it is.
		frameLess := errors.Is(err, ErrTranscodeNoVideoFrames)
		wasRunning := session.IsRunning()
		if wasRunning && reconstruct && !frameLess {
			slog.WarnContext(ctx, "reconstructed transcode slow to produce a manifest",
				"component", "playback",
				"playback_session_id", attempt.SessionID,
				"error", err,
			)
			return session, nil
		}

		failedDevice := session.Opts().HWDevice
		next := false
		if !wasRunning || frameLess {
			if pipeline.AdvanceAfterFailure(failedDevice) {
				attempt = pipeline.Current()
				next = true
			} else if !pipeline.Enabled() && !legacyRetryUsed {
				attempt, next = legacyStartupRetry(startup.LegacyRetry, attempt, failedDevice)
				legacyRetryUsed = next
			}
		}
		if reconstruct && next {
			// The next attempt writes into this directory.
			_ = session.CloseProcess()
		} else {
			_ = session.Close()
		}
		if !next {
			return nil, &TranscodeStartupError{Err: err, WasRunning: wasRunning, FailedDevice: failedDevice}
		}

		slog.WarnContext(ctx, "transcode did not become ready during startup; trying a safer path",
			"component", "playback", "playback_session_id", attempt.SessionID,
			"failed_device", failedDevice, "no_video_frames", frameLess,
			"next_hw_accel", attempt.HWAccel, "next_software_decode", attempt.SoftwareVideoDecode,
			"error", err,
		)
	}
}

// hardwareDecodeUnsupportedMarkers are FFmpeg startup errors that mean the
// GPU's decoder cannot take this source at all, so running the same command
// again fails the same way.
//   - NVDEC prints the first when the card has no decoder for the codec,
//     profile or bit depth (HEVC on a Maxwell GM204, for example) even though
//     NVENC encodes fine.
//   - The second is ffmpegAV1HardwareDecodeUnavailable.
//   - FFmpeg prints the third when it decoded the source on the CPU because no
//     hardware decoder took it, and the graph that expects hardware frames
//     cannot accept system-memory ones. On a GPU-decoded start that is how a
//     QSV or VAAPI start fails for a codec or profile the GPU lacks.
//
// The generic "Failed setup for format" line is left out: FFmpeg prints it
// when other hardware setup fails too, and goes on to decode in
// software where the codec has a software decoder.
var hardwareDecodeUnsupportedMarkers = []string{
	"Hardware is lacking required capabilities",
	ffmpegAV1HardwareDecodeUnavailable,
	ffmpegFormatNegotiationFailure,
}

// ffmpegFormatNegotiationFailure is the line FFmpeg prints when two linked
// filters share no pixel format, colorspace or range it can convert between.
const ffmpegFormatNegotiationFailure = "Impossible to convert between the formats supported by the filter"

// ffmpegAV1HardwareDecodeUnavailable is the line FFmpeg's native AV1 decoder
// prints when the GPU has no AV1 decoder (an Intel Coffee Lake UHD 630, for
// example). That decoder has no software path, so it rejects every packet,
// and FFmpeg reads on to the end of the input before it exits. On a large
// file that outlasts the startup wait, so the process is stopped as soon as
// the line appears (see ffmpegStderrWriter) and the exit is classified like
// any other decoder rejection.
const ffmpegAV1HardwareDecodeUnavailable = "doesn't support hardware accelerated AV1 decoding"

// ffmpegAV1DecoderLogPrefix starts every line the native AV1 decoder logs,
// such as "[av1 @ 0x5581c2a0] Your platform doesn't support ...".
const ffmpegAV1DecoderLogPrefix = "[av1 @ "

// ErrHardwareDecodeUnsupported marks an FFmpeg failure whose diagnostics say
// the hardware decoder cannot decode the source. errors.Is finds it on the
// startup errors TranscodeSession and PrepareFile return.
var ErrHardwareDecodeUnsupported = errors.New("hardware decoder cannot decode the source")

// IsHardwareDecodeUnsupported reports whether a startup error says the
// hardware decoder cannot decode this source.
func IsHardwareDecodeUnsupported(err error) bool {
	return errors.Is(err, ErrHardwareDecodeUnsupported)
}

// classifyFFmpegFailure marks err with ErrHardwareDecodeUnsupported when
// stderr carries a decoder rejection, leaving its message unchanged. Callers
// pass FFmpeg's whole retained stderr, not the excerpt an error message keeps,
// so earlier output cannot push the rejection out of view.
func classifyFFmpegFailure(err error, stderr string) error {
	if err == nil {
		return nil
	}
	for _, marker := range hardwareDecodeUnsupportedMarkers {
		if strings.Contains(stderr, marker) {
			return &hardwareDecodeUnsupportedError{err: err}
		}
	}
	return err
}

// ErrGPUCompositeFailed marks an FFmpeg failure of a generation that
// composited bitmap subtitles on the GPU with overlay_cuda and could not
// configure its filter graph. errors.Is finds it on the same errors as
// ErrHardwareDecodeUnsupported; NewSoftwareDecodeRetryPipeline answers it
// first.
var ErrGPUCompositeFailed = errors.New("GPU subtitle composite failed")

// gpuCompositeFailure reports whether a generation that ran with opts
// composited subtitles on the GPU (overlay_cuda, silo_subtitles_cuda, or
// silo_subtitles_vt) and its stderr shows a GPU subtitle setup or frame
// processing failure. The one-frame probe cannot prove every source's graph or
// subtitle track, so this is how a real failure falls back to CPU compositing.
//
// Silo runs FFmpeg at -loglevel error, so every error emitted by a GPU text
// subtitle filter carries its parsed filter context ("Parsed_<filter>_"), its
// filter name prefix ("[<filter> @"), or its quoted filter name ("'<filter>'").
// Matching that directly catches both graph-setup and per-frame Metal/CUDA
// failures without misattributing shared Metal errors from silo_tonemap_vt.
func gpuCompositeFailure(opts TranscodeOpts, stderr string) bool {
	if nvencGPUOverlayActive(opts) {
		return strings.Contains(stderr, ffmpegFilterSetupFailure) ||
			strings.Contains(stderr, ffmpegFormatNegotiationFailure)
	}
	if !gpuTextSubtitleActive(opts) {
		return false
	}
	activeFilter := siloSubtitlesCUDAFilterName
	if vtGPUTextSubtitleActive(opts) {
		activeFilter = siloSubtitlesVTFilterName
	}
	return stderrMentionsFilter(stderr, activeFilter)
}

func stderrMentionsFilter(stderr, filterName string) bool {
	return strings.Contains(stderr, "Parsed_"+filterName+"_") ||
		strings.Contains(stderr, "["+filterName+" @") ||
		strings.Contains(stderr, "'"+filterName+"'")
}

// classifyGenerationFailure classifies an FFmpeg failure like
// classifyFFmpegFailure and also marks it with ErrGPUCompositeFailed when the
// generation that ran with opts failed its GPU subtitle composite.
func classifyGenerationFailure(err error, opts TranscodeOpts, stderr string) error {
	err = classifyFFmpegFailure(err, stderr)
	if err != nil && gpuCompositeFailure(opts, stderr) {
		return &gpuCompositeFailedError{err: err}
	}
	return err
}

type gpuCompositeFailedError struct{ err error }

func (e *gpuCompositeFailedError) Error() string { return e.err.Error() }

func (e *gpuCompositeFailedError) Unwrap() error { return e.err }

func (e *gpuCompositeFailedError) Is(target error) bool {
	return target == ErrGPUCompositeFailed
}

type hardwareDecodeUnsupportedError struct{ err error }

func (e *hardwareDecodeUnsupportedError) Error() string { return e.err.Error() }

func (e *hardwareDecodeUnsupportedError) Unwrap() error { return e.err }

func (e *hardwareDecodeUnsupportedError) Is(target error) bool {
	return target == ErrHardwareDecodeUnsupported
}

// NewSoftwareDecodeRetryPipeline returns the fallback for a startup whose
// hardware decoder rejected the source (see IsHardwareDecodeUnsupported): CPU
// decode with the configured hardware encoder, then CPU decode and encode.
// It is the same order hw_accel=auto walks after its first stage, so an
// explicit acceleration keeps its GPU encoder when the upload works and still
// reaches software when it does not. The pipeline keeps its own cache, so an
// explicit setting never changes what hw_accel=auto prefers.
//
// A failed GPU subtitle composite (ErrGPUCompositeFailed) is answered first:
// the same GPU decode and encoder with the subtitle composited on the CPU, then
// the order above when the attempt was HardwareDecodeRetryEligible. A
// tone-mapped attempt gets only the first stage, because its graph names its
// executor.
//
// The returned pipeline is disabled (Enabled reports false) when the cause is
// any other failure or the attempt was not HardwareDecodeRetryEligible.
func NewSoftwareDecodeRetryPipeline(failed TranscodeOpts, cause error) *AutoTranscodePipeline {
	if errors.Is(cause, ErrGPUCompositeFailed) && !failed.gpuCompositeFailed {
		retry := failed
		retry.gpuCompositeFailed = true
		pipeline := &AutoTranscodePipeline{base: retry, cache: newAutoTranscodePipelineCache(), enabled: true}
		pipeline.stages = []autoTranscodeStage{autoTranscodeFullHardware}
		if HardwareDecodeRetryEligible(failed) {
			pipeline.stages = append(pipeline.stages, autoTranscodeMixed, autoTranscodeSoftware)
		}
		pipeline.cacheKey = autoTranscodePipelineCacheKey(retry)
		return pipeline
	}
	if !IsHardwareDecodeUnsupported(cause) || !HardwareDecodeRetryEligible(failed) {
		return &AutoTranscodePipeline{base: failed}
	}
	retry := failed
	retry.SoftwareVideoDecode = true
	return newResolvedAutoTranscodePipeline(retry, newAutoTranscodePipelineCache())
}

// HardwareDecodeRetryEligible reports whether a start with opts could take the
// CPU-decode retry after a decoder rejection: a video transcode on a hardware
// backend that decodes on the GPU and carries no tone-map recipe (whose filter
// graph names its executor). A start that would not otherwise wait for its
// first manifest uses it to decide whether a rejection is worth waiting for.
// It reads only the options, so a backend that a probe later turns into
// software still counts.
func HardwareDecodeRetryEligible(opts TranscodeOpts) bool {
	return !resolveSoftwareVideoDecode(opts).SoftwareVideoDecode &&
		!IsMPEG4Part2VideoCodec(opts.SourceVideoCodec) &&
		opts.ToneMapMode == "" &&
		!strings.EqualFold(opts.TargetCodecVideo, "copy") &&
		isHardwareTranscodeBackend(opts.HWAccel)
}

// legacyDecodeRetryPipeline returns the CPU-decode fallback a startup outside
// the automatic pipeline takes in place of its legacy retry, or a disabled
// pipeline when policy allows no retry, the retry was taken, or cause is not a
// hardware decoder rejection.
func legacyDecodeRetryPipeline(policy TranscodeStartupRetry, pipeline *AutoTranscodePipeline, legacyRetryUsed bool, failed TranscodeOpts, cause error) *AutoTranscodePipeline {
	if policy == TranscodeStartupRetryNone || pipeline.Enabled() || legacyRetryUsed {
		return &AutoTranscodePipeline{base: failed}
	}
	return NewSoftwareDecodeRetryPipeline(failed, cause)
}

// legacyStartupRetry returns the single retry main takes outside the
// automatic pipeline, and whether policy allows one for failed.
func legacyStartupRetry(policy TranscodeStartupRetry, failed TranscodeOpts, failedDevice string) (TranscodeOpts, bool) {
	retry := failed
	switch policy {
	case TranscodeStartupRetryOtherDevice:
		retry.HWAccel = StartupRetryHWAccel(failed)
		retry.AvoidHWDevice = failedDevice
		return retry, true
	case TranscodeStartupRetryAccelChange:
		retryAccel := StartupRetryHWAccel(failed)
		if retryAccel == failed.HWAccel {
			return failed, false
		}
		retry.HWAccel = retryAccel
		return retry, true
	default:
		return failed, false
	}
}
