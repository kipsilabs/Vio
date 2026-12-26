package playback

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"log/slog"
	"math"
	"mime"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/google/uuid"

	"github.com/Silo-Server/silo-server/internal/fspath"
	"github.com/Silo-Server/silo-server/internal/mediacontainer"
	"github.com/Silo-Server/silo-server/internal/mediaprobe"
	"github.com/Silo-Server/silo-server/internal/models"
	"github.com/Silo-Server/silo-server/internal/playback/dovirpu"
	"github.com/Silo-Server/silo-server/internal/processmetrics"
	"github.com/Silo-Server/silo-server/internal/procgroup"
	"github.com/Silo-Server/silo-server/internal/tonemap"
)

func init() {
	// Register .m4s so http.ServeFile sets the correct Content-Type for
	// fMP4 HLS segments. Go's default MIME database does not include it.
	_ = mime.AddExtensionType(".m4s", "video/mp4")
	// Pin .ts for MPEG-TS HLS segments: the system database Go reads first
	// (shared-mime-info, as in the server image) lists .ts as Qt Linguist
	// text before video/mp2t.
	_ = mime.AddExtensionType(".ts", mimeVideoMPEGTS)
}

// TranscodeOpts holds configuration for an HLS transcode session.
type TranscodeOpts struct {
	AudioOnly bool
	// InputPath is the concrete source opened by FFmpeg for this process.
	InputPath string
	// MediaFileID identifies the catalog row behind InputPath. It is runtime
	// routing context and is deliberately not needed in FFmpeg arguments.
	MediaFileID                      int
	VirtualSourceOwnerInstallationID int
	// CanonicalInputPath is the durable source identity used by reconstruction
	// cards. Virtual playback sets this to virtual://... while InputPath points
	// at a short-lived, server-local relay. It is never passed to FFmpeg.
	CanonicalInputPath string
	// InputCleanup releases any transient relay registered for InputPath.
	// Runtime-only: recipe cards deliberately do not serialize callbacks.
	InputCleanup func()
	// RefreshInput obtains a fresh concrete source before an FFmpeg restart.
	// Virtual providers may rotate signed URLs while a long session is active.
	RefreshInput func(context.Context) (resolvedPath string, cleanup func(), err error)
	// OnDemuxFailure is invoked once per session when FFmpeg reports repeated
	// input demux ("Error during demuxing") failures, which indicate a bad
	// source candidate rather than a transient blip. It receives the effective
	// media_files id and the durable source path so the embedding handler can
	// stamp the candidate known-bad for the next failure recovery to rotate.
	// Runtime-only: recipe cards serialize byte-affecting fields explicitly and
	// never carry callbacks. No-op when nil.
	OnDemuxFailure func(ctx context.Context, mediaFileID int, canonicalPath string) error
	// OnSourceRejected is invoked once per session when the decoder rejects the
	// source past the confidence threshold, which is evidence about the source
	// candidate rather than a transport blip. It receives the effective
	// media_files id and the durable source path, exactly like OnDemuxFailure,
	// so the embedding handler can stamp the candidate known-bad with the same
	// mechanism. A copy target never invokes it. Runtime-only: no-op when nil.
	OnSourceRejected func(ctx context.Context, mediaFileID int, canonicalPath string) error
	OutputDir        string // e.g., /tmp/silo-transcode/{session_id}/
	// subtitleFilterInputPath is the libass subtitles filter input: the staged
	// subtitle track, or a parser-safe local alias of the media file.
	subtitleFilterInputPath string
	// subtitleFilterFontsDir holds attached fonts for a staged subtitle track.
	subtitleFilterFontsDir string
	// OutputSubdir is the signed, root-relative reconstruction directory. Empty
	// retains the legacy flat {session_id} layout.
	OutputSubdir         string
	TranscodeTransportID string
	SessionID            string
	SourceVideoCodec     string
	SourceVideoProfile   string
	SourceVideoBitDepth  int
	// SourceVideoProgressive says the source's first video track is
	// progressive; unknown counts as progressive. VAAPI and QSV then skip
	// deinterlace_vaapi, which copies every progressive frame through VPP and
	// drops its reference frames.
	SourceVideoProgressive bool
	// SourceVideoWidth and SourceVideoHeight are the catalog's coded size of
	// the source's first video track, or zero when unknown. A CUDA-decoded
	// NVENC transcode ends its graph at the output size they give.
	SourceVideoWidth     int
	SourceVideoHeight    int
	VideoBitstreamFilter string // validated copy-mode BSF or DV81 rewrite marker; see validVideoBitstreamFilter
	VideoSampleEntry     string // allowlisted copy-HLS sample entry: dvh1 or hvc1
	// VideoRange is the HLS VIDEO-RANGE a copy remux's subtitle rendition
	// variant names (CopyHLSVideoRange): "", PQ, or HLG.
	VideoRange string
	// CopyVideoMPEGTS packages copied video in MPEG-TS instead of fMP4. It is
	// durable because the segment extension and bytes must survive restarts.
	CopyVideoMPEGTS bool
	// CopyAudioCodec is the codec of the source audio track a "copy"
	// TargetCodecAudio keeps. fMP4 segments add aac_adtstoasc for a copied AAC
	// track; empty (older recipes and tokens) keeps the plain copy. It is
	// durable because reconstruction must write the same segment bytes.
	CopyAudioCodec string
	// KeyframePlaylist serves a copy-video stream that starts at the
	// beginning as one complete VOD playlist planned from the source's
	// keyframe index, instead of FFmpeg's growing playlist (#1466). It is
	// durable because a reconstructed session must keep serving the playlist
	// the player already has.
	KeyframePlaylist bool
	// KeyframePlanned reports that the session serves a keyframe plan, which
	// KeyframePlaylist only asks for: a copy that can't be planned keeps
	// FFmpeg's playlist. StartTranscode sets it from the plan it resolved,
	// whatever the caller passed. It is durable so a node-backed session's
	// recipe records which playlist the node served (#4044).
	KeyframePlanned bool
	// KeyframePlanResume records that a resume serves a keyframe plan. A
	// resume's plan numbers and cuts segments differently from FFmpeg's
	// playlist. This flag also identifies planned resumes in older recipes
	// that predate KeyframePlanned. A rebuild honors either flag.
	KeyframePlanResume bool
	// KeyframePlanTimeline is a planned session's timeline offset
	// (copyGroupAssembler.timeline), once its first run has set it. A start
	// that carries it, a move of the session to another node, gives the new
	// plan that timeline instead of letting the new node's first run decide,
	// so the segments it writes line up with the ones the player has. It is
	// durable for that move; a node reports it in its start response.
	KeyframePlanTimeline *float64
	// Reconstructed marks a session rebuilt from its recipe after its server
	// or node lost it. It isn't durable: each rebuild sets it.
	Reconstructed bool
	SeekSeconds   float64
	// StreamOriginSeconds is the keyframe timestamp at which a copy-video
	// stream actually begins. SeekSeconds remains the client-requested -ss so
	// FFmpeg performs exactly one demuxer seek; this origin keeps response and
	// reconstruction timelines aligned with the resulting media pre-roll.
	StreamOriginSeconds float64
	// CopySeekAnchorResolved distinguishes a valid zero-second origin from
	// older/shared recipes that never resolved a copy seek anchor.
	CopySeekAnchorResolved bool
	TargetResolution       string // e.g., 1080p, 720p
	// SourceFrameRate and SourceHeight are the probed source video facts a
	// forced encode needs to derive a frame-accurate GOP and to skip a no-op
	// scale. Zero is the historical 30 fps / unknown-height fallback.
	SourceFrameRate         float64
	SourceHeight            int
	TargetCodecVideo        string // e.g., h264 (or hevc if allowed)
	TargetCodecAudio        string // e.g., aac
	SegmentDuration         int    // seconds, default 6
	SegmentRetentionSeconds int    // downloaded media retained behind the client; 0 disables pruning
	StartSegmentNumber      int    // -hls_segment_start_number, default 0
	FFmpegPath              string // optional explicit ffmpeg binary path
	HWAccel                 string // auto, qsv, vaapi, nvenc, videotoolbox, none
	InitialHWAccel          string // requested HWAccel before resolution (e.g. qsv)
	// EncoderHWAccel reports a remote executor's actual video encoder when
	// HWAccel remains a GPU backend for tone mapping. Execution re-derives it.
	EncoderHWAccel string
	HWDevice       string // e.g., /dev/dri/renderD128 (default if empty)
	// AvoidHWDevice asks the initial multi-device allocator to prefer any other
	// present render device. It is a process-local startup hint used after an
	// early GPU failure; the selected concrete device remains fully reserved and
	// is the value frozen into the session recipe.
	AvoidHWDevice string
	// SoftwareVideoDecode keeps a hardware encoder while decoding the source
	// on the CPU. Intel's VAAPI/QSV decoders cannot accept 10-bit AVC, but the
	// decoded frames can still be converted to NV12, uploaded, and encoded by
	// QSV/VAAPI. The flag is frozen into recipe cards so restarts do not put the
	// unsupported hardware decoder back.
	SoftwareVideoDecode bool
	// nvencSoftwareDecode lets the automatic pipeline's mixed stage keep NVENC
	// encoding for a CPU-decoded source. Without it, NVENC plus
	// SoftwareVideoDecode resolves to libx264, which remains the rule for an
	// explicit NVENC setting. It is deliberately unexported so recipe cards and
	// stream tokens never freeze it: a reconstruct under auto rebuilds the
	// pipeline and derives it again from live configuration.
	nvencSoftwareDecode bool
	// Only the fresh generation can decode High 10 on CUDA. Keep the
	// identity of the file whose first frame passed the source check.
	nvdecHigh10 os.FileInfo
	// On a cold device, verify one rotated frame in the same CUDA context.
	high10ProbeKey string
	// gpuCompositeFailed moves NVENC bitmap subtitle burn-in from overlay_cuda
	// to the CPU composite after a generation that composited on CUDA could
	// not configure its filter graph (see gpuCompositeFailure). Hardware
	// decode and NVENC stay. Unexported like nvencSoftwareDecode, so a fresh
	// start probes overlay_cuda again.
	gpuCompositeFailed bool
	// A failed subtitle scaler keeps the original decoder, encoder and
	// compositor. Retry with the stock scaler for the rest of this session.
	gpuSubtitleScaleFailed bool
	// gpuDecodeFailed moves a running QSV or VAAPI session to CPU decode after
	// its GPU-decoded generation failed (see gpuDecodeFailedFilterSetupLocked).
	// On VAAPI it also stops FFmpeg rotating the CPU-decoded frames by the
	// source's display matrix: FFmpeg never rotates hardware frames, so the
	// segments already served are in coded orientation. QSV always passes
	// -noautorotate. It is deliberately unexported and leaves
	// SoftwareVideoDecode alone, so a recipe card or stream token written from
	// the live options still records GPU decode and a reconstruct produces the
	// same orientation.
	gpuDecodeFailed bool
	// softwareEncode retains a frozen GPU tone-map graph while its final
	// SDR frames feed a software encoder: libx265 on a device without HEVC
	// encoding, or either codec on a VAAPI device with no capped rate
	// control. It is derived again on reconstruction.
	softwareEncode bool
	// vaapiRateControl is the capped rate-control mode the selected VAAPI
	// device offers for the target encoder ("VBR" or "CBR"; empty for an
	// uncapped encode); see resolveVAAPIRateControl. Derived on every start.
	vaapiRateControl string
	// vulkanQueue belongs to one fresh startup attempt. Never freeze it in
	// a recipe or try it on an unobserved restart.
	vulkanQueue bool
	// The retry uses the original renderer but keeps partial segments private.
	vulkanQueueRetry bool
	// hwDeinterlaceFilter is the verified GPU deinterlace filter expression
	// selected for this hardware-decoded SDR run (empty when unsupported or
	// unneeded); see resolveHardwareDeinterlace. Derived on every start.
	hwDeinterlaceFilter   string
	hwDeinterlaceResolved bool
	// preparedFileEncode marks a single-file download encode. Nothing waits on
	// it in real time, so it trades encode speed for quality; HLS never sets it.
	preparedFileEncode bool
	// nvencOverlayCUDAState snapshots whether this command build uses GPU
	// overlay_cuda (0 = unset, 1 = disabled, 2 = enabled) so appendHWAccelArgs
	// and appendVideoFilterArgs always agree within a single command build.
	nvencOverlayCUDAState uint8
	// gpuTextSubtitleState snapshots whether this command build renders text
	// subtitles on CUDA, OpenCL or VideoToolbox surfaces (0 = unset, 1 = disabled, 2 = enabled) so
	// appendHWAccelArgs, appendVideoArgs, and appendVideoFilterArgs agree.
	gpuTextSubtitleState uint8
	// gpuCompositeFailed moves GPU subtitle compositing (overlay_cuda or the
	// Silo text-subtitle filters) back to CPU libass after a verified failure.
	gpuCompositeFailed bool
	// bitmapFitResolved and bitmapFit record, once per start, whether bitmap
	// burn-in fits the PGS canvas to the frame (see fitsBitmapSubtitle), so a
	// seek restart cannot move the subtitle when a scale probe that gave no
	// answer at the start answers later. See resolveBitmapSubtitleFit.
	bitmapFitResolved          bool
	bitmapFit                  bool
	ToneMapPolicy              tonemap.Policy
	ToneMapMode                tonemap.Mode
	ToneMapSourceKind          tonemap.SourceKind
	ToneMapFilter              string
	ToneMapRecipeVersion       string
	CopyFMP4RecipeVersion      string
	ToneMapPreflightRequired   bool
	ToneMapSourceRevision      tonemap.SourceRevision
	ToneMapDVConfigPresent     bool
	ToneMapDVBLCompatIDPresent bool
	ToneMapDVBLPresent         bool
	ToneMapDVRPUPresent        bool
	SubtitleTrackIndex         int // -1 = no subtitles
	SubtitleBurnIn             bool
	// SubtitleCodec is the probed codec of the burn-in track (e.g. "subrip",
	// "hdmv_pgs_subtitle"). Bitmap codecs (PGS/DVD/DVB) select the overlay
	// filter_complex pipeline; text codecs use the libass subtitles filter.
	// Empty preserves the legacy text path for callers minted before the field.
	SubtitleCodec string
	// SubtitleRendition emits the selected embedded text track
	// (SubtitleTrackIndex, never burned in) from this same ffmpeg process as
	// the WebVTT subtitle rendition of its HLS playlist, for a transcode or
	// an HLS copy remux. See subtitle_rendition.go.
	SubtitleRendition bool
	// SubtitleRenditionTracks, with SubtitleRendition, lists every embedded
	// text track as a rendition of its own, read on demand through the
	// source's index instead of by this ffmpeg process; SubtitleTrackIndex then
	// only names the selected one. See subtitle_rendition_tracks.go.
	SubtitleRenditionTracks []SubtitleRenditionTrack
	// SubtitleRenditionSource is the source version the on-demand renditions
	// were planned from; segments are read from that version only.
	SubtitleRenditionSource SubtitleRenditionSource
	// subtitleCueFile is the per-generation cue file the rendition output
	// writes. Process-local: every start and restart derives its own.
	subtitleCueFile string
	// PreparedTracks selects the multi-track stream layout of a prepared
	// download (PrepareFile only). Nil keeps the legacy single-audio,
	// subtitle-free layout that older artifacts were encoded with.
	PreparedTracks  *PreparedTracks
	AudioTrackIndex int // -1 = default (first track), >= 0 = specific track
	// RequireAudioTrack rejects sources missing the negotiated audio ordinal.
	RequireAudioTrack bool
	// SourceAudioChannels is the selected source stream's channel count. Zero
	// means unknown and deliberately disables stereo downmix gain: boosting an
	// already-stereo stream would change its authored level.
	SourceAudioChannels int
	// TargetAudioChannels selects mono (1), stereo (2/default), or 5.1 (6+)
	// output. Ignored for copy/passthrough audio targets.
	TargetAudioChannels int
	// TargetAudioBitrateKbps caps an encoded audio stream. Zero selects the
	// layout-appropriate AAC default. Ignored for copy/passthrough targets.
	TargetAudioBitrateKbps int
	TargetBitrateKbps      int     // max video bitrate in kbps; 0 = CRF-only (no cap)
	TotalDuration          float64 // total media duration in seconds (for VOD manifest)
	// SourceFrameRate is the source video's frame rate, used for FPS-aware
	// HLS GOP sizing and prepared-download progress reporting. Zero when
	// unknown (HLS falls back to 30 fps).
	SourceFrameRate float64
	// TranscodePreset selects the live SDR transcode speed/quality tier
	// ("speed", "balanced" [default], or "quality"). Empty or unrecognized
	// values resolve to TranscodePresetBalanced.
	TranscodePreset string
	// sdrCaps snapshots probed SDR filter and encoder capabilities once per
	// start so command builders stay pure and deterministic. Derived on every
	// start, never frozen into recipe cards or stream tokens.
	sdrCaps   sdrCapabilityState
	FastStart bool // fresh start: shorter hardware manifest lead
	// ThrottleSeconds is the resolved forward-buffer policy for this session.
	// Zero disables throttling. It is durable so a remote executor can preserve
	// the API server's policy across node reconstruction without reading settings.
	ThrottleSeconds int
	NodeType        string
	ExecutionMode   string
	FFmpegLogSink   FFmpegLogSink

	// HLSVariableSubstitution is the client's hls_variable_substitution_v1
	// delivery feature: the playlists the server builds and FFmpeg's real
	// playlist carry a credential-sized query once through EXT-X-DEFINE
	// instead of on every segment URI. Without it every playlist stays
	// literal. It changes playlist text only, never media bytes.
	HLSVariableSubstitution bool
	// PrepareProgressSink receives PrepareFile's live encode progress. Like
	// the log sink it is process-local and never frozen into a recipe.
	PrepareProgressSink PrepareProgressSink
}

// DV7ToHDR10BitstreamFilter turns a Dolby Vision stream into its plain HDR10
// base layer during a copy-mode remux. dovi_rpu removes the Dolby Vision
// configuration and RPUs. A single-track Profile 7 stream also interleaves its
// enhancement layer as NAL unit type 63 in the same video stream, which stream
// mapping cannot separate, so filter_units removes those units.
const DV7ToHDR10BitstreamFilter = "dovi_rpu=strip=1,filter_units=remove_types=63"

// CopyFMP4RecipeVersion identifies the byte-affecting copy-video HLS recipe.
// Remote starts attest it so rolling clusters never silently mix the old
// timestamp/bitstream recipe with the Jellyfin-compatible fMP4 recipe.
const CopyFMP4RecipeVersion = "2"

const (
	VideoSampleEntryDVH1 = "dvh1"
	VideoSampleEntryHVC1 = "hvc1"
)

func validVideoSampleEntry(value string) bool {
	return value == "" || value == VideoSampleEntryDVH1 || value == VideoSampleEntryHVC1
}

// VideoSampleEntryForDVCopy returns the sample entry a copy-video HLS session
// should tag when it preserves a Dolby Vision source as-is: dvh1 for the
// single-layer HEVC profiles (5 and 8), whose DOVI configuration record
// survives the copy and whose consumers key decoder selection off the sample
// entry. Every other profile keeps ffmpeg's default labeling.
func VideoSampleEntryForDVCopy(dvProfile int) string {
	if dvProfile == 5 || dvProfile == 8 {
		return VideoSampleEntryDVH1
	}
	return ""
}

const (
	// TranscodePresetSpeed prioritizes throughput, concurrency, and fast startup.
	TranscodePresetSpeed = "speed"
	// TranscodePresetBalanced is the default speed/quality tier.
	TranscodePresetBalanced = "balanced"
	// TranscodePresetQuality prioritizes visual fidelity at higher compute cost.
	TranscodePresetQuality = "quality"
)

// NormalizeTranscodePreset canonicalizes a configured or recipe transcode
// preset, defaulting empty or unrecognized values to TranscodePresetBalanced.
func NormalizeTranscodePreset(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case TranscodePresetSpeed:
		return TranscodePresetSpeed
	case TranscodePresetQuality:
		return TranscodePresetQuality
	default:
		return TranscodePresetBalanced
	}
}

const (
	transcodeCodecH264       = "h264"
	transcodeCodecHEVC       = "hevc"
	transcodeCodecH265       = "h265"
	transcodeCodecAV1        = "av1"
	transcodeCodecVP9        = "vp9"
	HWAccelNone              = "none"
	transcodeHWQSV           = "qsv"
	transcodeHWVAAPI         = "vaapi"
	transcodeHWNVENC         = "nvenc"
	transcodeHWVideoToolbox  = "videotoolbox"
	transcodeHWNone          = "none"
	transcodeResolution328p  = "328p"
	transcodeResolution420p  = "420p"
	transcodeResolution480p  = "480p"
	transcodeResolution720p  = "720p"
	transcodeResolution1080p = "1080p"
	transcodeResolution2160p = "2160p"
	// vaapiHWDeviceAlias names the VAAPI device every non-QSV hardware command
	// line declares; filter graphs and probes reference it by this alias.
	vaapiHWDeviceAlias = "hw"
	// nvencFilterDeviceAlias names the CUDA device an NVENC command
	// line declares for its hwupload filter.
	nvencFilterDeviceAlias = "cu"
)

// TranscodeSession manages a running ffmpeg HLS transcode process.
type TranscodeSession struct {
	high10Frame          *boundedTailBuffer
	high10Ready          chan struct{}
	cmd                  *exec.Cmd
	cancel               context.CancelFunc
	opts                 TranscodeOpts
	outputDir            string
	running              bool
	restarting           *restartFlight
	waitErr              error
	stderr               *boundedTailBuffer
	mu                   sync.Mutex
	done                 chan struct{} // closed when the monitor goroutine finishes
	stdinPipe            io.WriteCloser
	lastRequestedSegment int
	// unplacedSegment is a copied segment requested before FFmpeg's playlist
	// could place it, and unplacedSegmentAt when. The throttler reads both, and
	// segmentWaiters, for a copy (awaitedCopySegment). Guarded by mu.
	unplacedSegment      int
	unplacedSegmentAt    time.Time
	segmentWaiters       map[int]int
	lastCompletedSegment int
	lastPruneFloor       int
	lastPruneHighWater   int
	segmentPruneRunning  bool
	pruneBeforeStart     bool
	copyDurationMu       sync.Mutex
	copyDurationIndex    copyManifestDurationIndex
	copyTimelineMu       sync.Mutex
	copyTimeline         observedCopyTimeline
	parsedPlaylist       atomic.Pointer[parsedManifest]
	segmentGeneration    uint64
	segmentIncarnation   string
	// segmentAudioRecipe is the audioRecipeKey of the run that owns the
	// segments on disk. It is separate from opts because an audio switch
	// changes opts before it restarts FFmpeg. StartTranscode sets it, then only
	// the restart in flight reads or writes it.
	segmentAudioRecipe string
	// dv81Converted maps each media segment a DV7ToDV81BitstreamFilter
	// session has rewritten to the segmentGeneration it was rewritten in, so
	// a repeat request does not re-read it. dv81Mu guards it and serializes
	// the rewrites; it is never held with mu. dv81Track is the video track
	// read from init.mp4, which a restart of the same recipe does not change,
	// so media segments never reopen init.mp4 once it is known.
	dv81Mu             sync.Mutex
	dv81Converted      map[string]uint64
	dv81Track          dovirpu.Track
	// restartStartSegment is the absolute HLS segment number the most recent
	// in-place restart began producing at. Zero means no restart has happened
	// (or the restart cut from zero, as a planned copy stream does), so segment
	// numbering after it cannot be assumed to continue the previous generation's
	// timeline. The serve layer uses it to answer a stale `sgen` request from the
	// live generation only when that generation provably owns the same absolute
	// timeline position (see TranscodeSession.RestartContinuationSegment).
	restartStartSegment int
	// restartRecoverySeq is the arrival number of the segment request that
	// triggered the restart in flight, or zero for a plan-level restart (a
	// reanchor, an audio switch). A request numbered after it names a newer
	// viewer target and may supersede the restart's position. Guarded by mu.
	restartRecoverySeq uint64
	// restartTargetSegment is the absolute segment the restart in flight starts
	// producing at. It lets a plan-level restart (which has no originating
	// request number) still recognize a request that lies beyond its own
	// forward production as a newer seek. Guarded by mu.
	restartTargetSegment int
	// restartPredecessorToken is the exact generation token displaced by the
	// most recent in-place restart. Only this immediate predecessor may be
	// served from the live generation: an older token from generation A is not
	// evidence that generation C emits the same codec, track or init segment,
	// even when the requested segment number is at or after C's restart point.
	// Empty means no restart continuity is available. Guarded by mu.
	restartPredecessorToken string
	// restartRecipeStable reports that the restart kept the emitted-byte
	// recipe. Segment numbers only describe the same timeline when the codec,
	// audio selection, burn-in and packaging did not change; an init segment or
	// segment from a different recipe is not interchangeable.
	restartRecipeStable bool
	// runningRecipe is the emitted-byte recipe of the currently-running ffmpeg
	// process. It is frozen when the process is spawned and is deliberately not
	// updated by SetAudioTrackIndex / SetSourceAudioChannels, which mutate opts
	// ahead of Restart. A restart compares this frozen recipe, not the mutated
	// opts, against the replacement so retained segments were actually produced
	// by the same recipe. Guarded by mu.
	runningRecipe      emittedStreamRecipe
	throttler          *TranscodeThrottler
	stderrLinesLogged  int
	stderrBytesLogged  int
	stderrDroppedLines int
	stderrCapLogged    bool
	restartCount       int
	stderrLineIndex    int
	stderrWriter       *ffmpegStderrWriter
	restartHook        func(context.Context)
	// demuxErrorCount counts input demux I/O failures within the current decay
	// window; lastDemuxErrorAt timestamps the newest one. demuxStamped is set
	// once the count crosses demuxErrorThreshold and then refuses restarts so
	// the caller rotates instead of rebuilding the same bad transport. All
	// three are guarded by mu.
	demuxErrorCount  int
	lastDemuxErrorAt time.Time
	demuxStamped     bool
	// asyncRestartErr latches the terminal failure of a detached far-seek
	// restart. The worker that scheduled the restart answers its own request
	// with stale_generation unconditionally, so without the latch a dead source
	// (demux stamp, decoder rejection, resolve/validation failure) would present
	// as a second stale_generation on the retry and burn the client's recovery
	// budget before the ordinary failure path. The next segment request surfaces
	// this verdict instead; the next successful restart clears it. Guarded by mu.
	asyncRestartErr error
	// restartPublishFailed reports that a restart killed the live generation but
	// never published its replacement (a spawn or liveness failure after the
	// old process was reaped). The generation token still names the dead
	// generation, so a segment wait must answer a retryable failure instead of
	// fencing a URL whose successor never existed. Cleared when the next
	// replacement publishes. Guarded by mu.
	restartPublishFailed bool
	// lifecycleAlive, when non-nil, reports whether this session is still the
	// live mapped session. The manager installs it around a restart so the
	// restart cannot re-spawn ffmpeg for a session a concurrent stop already
	// unregistered. Nil means "not managed here" and is treated as alive.
	// Guarded by mu.
	lifecycleAlive func() bool
	// Decoder-verdict lifecycle. Each ffmpeg generation moves observing ->
	// suspected -> confirmed independently. decodeErrorCount counts decoder
	// failure lines within the current decay window and lastDecodeErrorAt
	// timestamps the newest; decodeSample keeps a representative matched line
	// for diagnostics. decodeErrorThreshold strikes inside the decay window set
	// decodeStage to suspected and anchor decodeSuspectAt; qualifying
	// current-generation video progress cancels the suspicion back to
	// observing, while decodeObservationWindow expiring without recovery
	// confirms it and sets sourceRejected. decodeStamped is the session-level
	// hardware latch: it survives a restart because it records that this
	// session's hardware decoder failed the source, which licenses a
	// software-decode rebuild, but it never blocks a replacement generation from
	// reaching its own verdict. decodeGeneration fences the evaluator and old
	// stderr writers; decodeWatchCancel stops the single evaluator on reset or
	// close. sourceRejectNotified is set once the confirmed rejection has been
	// handed to the source-candidate failure callback. All guarded by mu.
	decodeErrorCount     int
	lastDecodeErrorAt    time.Time
	decodeSample         string
	decodeStage          decodeVerdictStage
	decodeSuspectAt      time.Time
	decodeGeneration     uint64
	decodeWatchCancel    context.CancelFunc
	decodeStamped        bool
	sourceRejected       bool
	sourceRejectNotified bool
	// decodeNow and decodeProbe are test seams: the injected clock and the
	// generation-scoped progress probe. Production leaves both nil, using
	// time.Now and the output-directory scan.
	decodeNow   func() time.Time
	decodeProbe func(outputDir string, cutoff time.Time, videoFrames int64) bool
	// decodeReapTimeout is the per-session teardown bound for a confirmed
	// generation. Zero uses decodeReapTimeout. Tests shrink it without
	// mutating a package global.
	decodeReapTimeout time.Duration
	// decodeProbeMu guards decodeProbeRunning, the coalescing flag that keeps
	// concurrent verdict reads from multiplying output scans or serializing
	// behind a slow probe.
	decodeProbeMu      sync.Mutex
	decodeProbeRunning bool
	// generationStartedAt is when the currently-owning ffmpeg process was
	// spawned. Output in the shared directory older than this timestamp was
	// written by a previous generation (or a previous session sharing the
	// directory) and describes media this process has not produced yet.
	generationStartedAt time.Time
	// servedEarly keeps a first segment available after its admission window closes.
	servedEarly bool
	// inheritedManifest is the stream.m3u8 an earlier generation left in the
	// output directory before this process spawned, or nil. FFmpeg replaces the
	// playlist through a temp file and rename on every write, so a manifest that
	// is still this same file was not written by the current process.
	inheritedManifest os.FileInfo
	// firstPlaylist can wake a fresh remux wait. The files still decide readiness.
	firstPlaylist <-chan struct{}
	// hwWorkloadDevice is the device this session's GPU workload is counted
	// against, or empty when it holds none. Each replacement ffmpeg process
	// reacquires this same device rather than re-running selection, so a restart
	// keeps its GPU affinity and stays visible in per-device reporting.
	hwWorkloadDevice string
	// copyPlan is the planned segment list served instead of FFmpeg's
	// playlist, or nil. It is fixed when the session starts.
	copyPlan *copySegmentPlan
	// subtitleSpans lists each generation's subtitle rendition cue file,
	// oldest first, including those an earlier session recorded in the same
	// output directory. Guarded by mu.
	subtitleSpans []subtitleCueSpan
	// subtitleCueBase is added to segmentGeneration to number cue files, so
	// a session rebuilt on an output directory never reuses a recorded name.
	subtitleCueBase uint64
	// subtitleRecordMu serializes writes of the span record.
	subtitleRecordMu sync.Mutex
	// outputRemoved is set once shutdown removes the output directory, so a
	// late span record write cannot recreate files in it. Guarded by mu.
	outputRemoved bool
	// subtitleOriginMu serializes observations of a span's origin, so
	// concurrent subtitle requests share one ffprobe run.
	subtitleOriginMu sync.Mutex
	// closing is set once Close or CloseProcess begins. It is terminal: from
	// then on no restart publishes a generation and no throttler is armed.
	closing bool
	// streamEnd is the media's last segment, learned when an FFmpeg reads
	// its input to the end (see learnStreamEnd). It outlives later
	// generations, since the media does not grow, and holds for the audio
	// track it was learned with. Guarded by mu.
	streamEnd learnedStreamEnd
	// requestFrontier is the highest media segment requested from the
	// current FFmpeg run, and segmentWaiters counts the requests that
	// are waiting for each media segment or restarting FFmpeg for it. An
	// encoded session reads both to tell a player's parallel prefetch from a
	// seek (see segment_prefetch.go). Guarded by mu.
	requestFrontier int
	segmentWaiters  map[int]int
	// unplacedSegment is a copied segment requested before FFmpeg's playlist
	// could place it, and unplacedSegmentAt when. The throttler reads both, and
	// segmentWaiters, for a copy (awaitedCopySegment). Guarded by mu.
	unplacedSegment   int
	unplacedSegmentAt time.Time
}

// learnedStreamEnd is the last segment of an encoded transcode's media.
type learnedStreamEnd struct {
	known bool
	// segment is the last segment that exists. Segments after it are past
	// the end.
	segment int
	// seconds is where the media ends, set when a run wrote that last
	// segment; zero when only a run that wrote nothing bounded it.
	seconds float64
	// plannedSeconds is the stored duration that run was planned with.
	plannedSeconds float64
	// readSince is when that run started: it read the file as it was then.
	readSince time.Time
	// audioTrack is the AudioTrackIndex the end was learned with. Another
	// track can run longer.
	audioTrack int
}

// NewTranscodeSessionForTest exposes only the output directory needed by tests
// in other packages that exercise the mounted transcode-node media routes.
func NewTranscodeSessionForTest(outputDir string) *TranscodeSession {
	// Give the fixture a session identity so its generation token is real: the
	// segment-generation tests fence on `sgen`, and a tokenless session can
	// never match one.
	return &TranscodeSession{outputDir: outputDir, opts: TranscodeOpts{SessionID: "test-transcode-session"}}
}

// SetRestartHook registers a callback fired after every successful Restart.
// The owning handler uses it to re-arm the transcode throttler and the exit
// monitor; firing it from Restart itself keeps every restart caller (web
// segment recovery, audio switch, jellycompat seek) consistent.
func (s *TranscodeSession) SetRestartHook(fn func(context.Context)) {
	s.mu.Lock()
	s.restartHook = fn
	s.mu.Unlock()
}

// SegmentProgress describes the media ffmpeg has actually produced on disk.
type SegmentProgress struct {
	ProducedCount   int
	ProducedHead    int
	LastProducedAt  time.Time
	ManifestModTime time.Time
	// ActiveTempAt and ActiveTempSize describe the newest partial HLS segment
	// (the temp_file write before ffmpeg renames it). A slow encode still
	// advances this even while ProducedHead is unchanged.
	ActiveTempAt   time.Time
	ActiveTempSize int64
	// GenerationStartedAt is when the ffmpeg process that currently owns the
	// output directory was spawned. It is the zero time for sessions that never
	// started a process. Output stamped before it belongs to an earlier
	// generation and must not be read as this process's progress.
	GenerationStartedAt time.Time
	// StartupLatency is how long the current generation needed from spawn to its
	// first produced segment: the encoder's observed cost of opening the source
	// at the position that generation starts at. Zero until the generation has
	// produced a segment, and for sessions that never started a process.
	StartupLatency time.Duration
	HasManifest    bool
	// ProducedHeadCurrentGeneration is ProducedHead restricted to segments this
	// generation's process actually wrote, judged by file mtime at or after
	// GenerationStartedAt. On a restart that keeps a prior generation's segments
	// (identical recipe), ProducedHead includes media the new process did not
	// produce; throttling must measure prefetch against this head so a retained
	// window ahead cannot pause a process that has produced nothing. Equal to
	// ProducedHead when GenerationStartedAt is zero.
	ProducedHeadCurrentGeneration int
	// LastCompletedSegment is the highest segment the client finished
	// downloading in the current generation, read with the rest.
	LastCompletedSegment int
	// Failed is a stopped FFmpeg that exited with an error, read with the
	// rest so a restart cannot clear it between reads.
	Failed bool
	// copySegments is FFmpeg's playlist for a copy without a keyframe plan,
	// the one ProducedHead was read from: a copied segment lasts as long as
	// the source's keyframes make it. It is shared, so callers only read it.
	copySegments []manifestSegmentEntry
}

// SegmentRecoveryDecision tells the segment handler whether to briefly wait
// for ffmpeg or seek-restart immediately.
type SegmentRecoveryDecision struct {
	Wait             bool
	WaitTimeout      time.Duration
	RestartOnTimeout bool
	Reason           string
	// BeyondWaitReach reports that the request lies farther past the produced
	// head than the player's sequential prefetch can cover. Such a request is a
	// seek target: it becomes the newest viewer position, and it must not burn
	// the head budget waiting for an encoder that is not producing it.
	BeyondWaitReach bool
	// SeekTarget reports that the request names the viewer's newest position and
	// must become the session's newest seek target. It includes a forward seek
	// beyond the wait reach and, while a restart is in flight, a request behind
	// that restart's own production (a backward seek the restart will never
	// satisfy). Handlers mark the request with MarkSegmentSeek so older waits
	// and restarts are superseded by it.
	SeekTarget bool
	// RestartSuperseded reports that this request arrived after the restart in
	// flight and so names a newer target than the one that restart is
	// producing. It is only meaningful while Progress.Restarting is true.
	RestartSuperseded bool
	// RestartTargetSegment is the absolute segment the restart in flight
	// produces from, and RestartPlanLevel reports that the restart has no
	// originating request (a reanchor or an audio switch). A request beyond the
	// target's reach is a newer seek even for such a restart.
	RestartTargetSegment int
	RestartPlanLevel     bool
	Progress             SegmentProgress
}

// beyondWaitReach reports whether a request is farther past the produced head
// than a running encoder can plausibly serve as continuous playback. The
// produced head is allowed to run the throttle's minimum window (or more) ahead
// of the client, so a request beyond that window is the player asking for a
// position production has not reached: a seek.
func beyondWaitReach(segNum int, progress SegmentProgress) bool {
	return segNum > progress.ProducedHead+sequentialReach(progress.SegmentDuration)
}

// sequentialReach is how many segments past a produced head or restart target
// the player's forward prefetch can cover.
func sequentialReach(segmentDuration int) int {
	if segmentDuration <= 0 {
		segmentDuration = defaultSegmentDuration
	}
	reach := maxSequentialPrefetchSeconds / segmentDuration
	if reach < maxSequentialMissingSegments {
		reach = maxSequentialMissingSegments
	}
	return reach
}

// SegmentRecoveryFarSeekReason is the decision reason for a request whose
// segment lies past the produced window and cannot be reached by waiting on the
// active encode (an arbitrary seek, not the next sequential fragment). The
// recovery is a seek restart, and because any restart rotates the generation,
// the request that triggers it must be answered with the stale-generation
// verdict rather than held for bytes its own generation fence will refuse.
const SegmentRecoveryFarSeekReason = "request_beyond_produced_window"

// segmentReasonRestarting is the recovery reason while a restart is in flight.
const segmentReasonRestarting = "transcode_restarting"

// defaultSegmentDuration is the segment length when not specified. Short
// segments (2s) allow the player to start quickly while still maintaining
// efficient HTTP delivery. This matches the approach used by Plex.
const defaultSegmentDuration = 2

// DefaultSegmentDuration is the exported segment length used when a transcode
// request does not specify one. Callers minting a reconstruct recipe must embed
// a concrete (>0) value so the token passes the node's completeness gate and the
// embedded length matches what the node actually produces.
const DefaultSegmentDuration = defaultSegmentDuration

// maxSyntheticManifestSegments caps complete synthetic playlists by entry
// count. At the default two-second duration this preserves the historical
// 100,000-second limit; shorter fragments reach the same bound sooner.
const maxSyntheticManifestSegments = 50_000

// remountStartOffsetSeconds is a positive, effectively-zero HLS start offset.
// Media3 suppresses live-edge position projection for EVENT playlists only
// when EXT-X-START is positive. Anchoring one millisecond after the generation
// origin keeps an initial start indistinguishable from zero while giving a
// rebuilt MediaSource a stable timeline on which to restore its playhead.
const remountStartOffsetSeconds = 0.001

const maxPersistedFFmpegLines = 2000
const maxPersistedFFmpegBytes = 256 * 1024
const maxPersistedFFmpegChars = 2000

// Demux failure classification. A single input demux error (a provider blip)
// still takes the normal recovery path; demuxErrorThreshold of them inside
// demuxErrorDecay means the source candidate is bad. The window decays so
// unrelated failures separated by a long healthy stretch never accumulate into
// a false stamp.
const (
	demuxErrorThreshold = 3
	demuxErrorDecay     = 60 * time.Second
)

// Decoder failure classification. Only invalid-bitstream decoder lines count
// (see decodeErrorLine): a source the decoder truly cannot read emits them for
// every frame from the first one, so it crosses decodeErrorThreshold within
// milliseconds while an isolated warning never approaches it. Reference-list
// warnings ("Could not find ref with POC" / "Error constructing the frame RPS")
// are not counted: a decoder priming its reference lists on a Dolby Vision
// profile 8 stream emits a bounded burst of them and then produces valid
// segments (verified live), so counting them declared playable sources
// rejected. The window decays so failures separated by a long healthy stretch
// do not accumulate into a false stamp.
const (
	decodeErrorThreshold = 10
	decodeErrorDecay     = 60 * time.Second
)

// decodeObservationWindow is the internal grace between the strike threshold
// (suspected) and confirmation. A suspected generation can still prove recovery
// by muxing a segment within this window; expiry without recovery confirms the
// rejection. It is deliberately a code constant, not a user setting: the window
// is a safety margin sized to the segment cadence, not an operator preference.
const decodeObservationWindow = time.Second

// noVideoFramesGrace is how long a video encode may mux segments without
// reporting a single decoded frame before its start is declared unplayable. A
// healthy encode reports its first frames through FFmpeg's -progress stream
// before it can write the first segment, so the grace only elapses for a
// generation that is muxing audio without decoding video. It is deliberately a
// code constant, not a user setting: it trades a few seconds of start latency
// on a broken plan against the client's much longer startup guard.
const noVideoFramesGrace = 8 * time.Second

// reportsVideoFrames reports whether this plan's FFmpeg process is asked for a
// -progress stream whose frame counter can be read. Only a video encode decodes
// frames; a copy/remux passes no -progress, so its frame count is always zero
// and must never be read as evidence about the source.
func reportsVideoFrames(opts TranscodeOpts) bool {
	return !strings.EqualFold(opts.TargetCodecVideo, "copy")
}

// decodeVerdictStage is the internal decoder-verdict lifecycle for one ffmpeg
// generation: observing (no verdict), suspected (threshold crossed, awaiting a
// progress check or expiry), and confirmed (terminal for the generation).
type decodeVerdictStage uint8

const (
	decodeStageObserving decodeVerdictStage = iota
	decodeStageSuspected
	decodeStageConfirmed
)

// ManifestStartupTimeout is the maximum wait for FFmpeg's first safe playback
// window before the caller reports a retryable startup timeout.
const ManifestStartupTimeout = 30 * time.Second

// ManifestStartupBurnInTimeout is the longer first-window budget for a plan
// that composites a subtitle into the video. Burn-in runs extra filter work
// (libass rendering, bitmap overlay, and usually a tone-map) before the first
// segment can be muxed, so a slow-but-progressing burn-in must not be read as
// a dead release at the ordinary budget. It is deliberately bounded, not
// unbounded: a burn-in that truly produced nothing still reports a
// subtitle-local failure rather than rotating the release.
const ManifestStartupBurnInTimeout = 90 * time.Second

// ManifestStartupTimeoutFor returns the first-window budget for a session.
// A burn-in session gets the longer budget so a slow-but-progressing subtitle
// composite is not reclassified as a transport failure; every other plan keeps
// the historical timeout, so video-failure startup behavior is unchanged.
func ManifestStartupTimeoutFor(opts TranscodeOpts) time.Duration {
	if opts.SubtitleBurnIn && opts.SubtitleTrackIndex >= 0 {
		return ManifestStartupBurnInTimeout
	}
	return ManifestStartupTimeout
}

const (
	maxSequentialMissingSegments = 2
	// maxSequentialPrefetchSeconds bounds how far past the produced head a
	// request may lie and still count as the player prefetching the encoder's
	// own forward production. It is wider than the throttle's 60 s minimum
	// forward window, so ordinary read-ahead stays inside it, while a request
	// beyond it names a position production cannot reach by continuing.
	maxSequentialPrefetchSeconds = 120
	activeSegmentWait            = 12 * time.Second
	// SegmentStallTimeout is how long the produced head may remain unchanged
	// before a segment wait is treated as stalled. A slow encoder that keeps
	// advancing is allowed to use the full wait; only a generation that has
	// stopped producing is restarted.
	SegmentStallTimeout    = 6 * time.Second
	segmentWaitGrace       = 1500 * time.Millisecond
	maxSegmentWait         = 6 * time.Second
	minSegmentWait         = 3 * time.Second
	minStaleProducedWindow = 5 * time.Second
)

func createTranscodeOutput(dir string) error {
	if err := os.MkdirAll(dir, 0o755); err != nil { //nolint:gosec // G301: keep the existing HLS directory mode for first starts and retries.
		return fmt.Errorf("create output dir: %w", err)
	}
	return nil
}

// StartTranscode launches an ffmpeg process that produces HLS segments.
func StartTranscode(ctx context.Context, opts TranscodeOpts) (*TranscodeSession, error) {
	if !validVideoSampleEntry(opts.VideoSampleEntry) ||
		opts.VideoSampleEntry != "" && !strings.EqualFold(opts.TargetCodecVideo, "copy") &&
			(opts.VideoSampleEntry != VideoSampleEntryHVC1 || !strings.EqualFold(opts.TargetCodecVideo, transcodeCodecHEVC)) {
		return nil, fmt.Errorf("unsupported video sample-entry recipe")
	}
	if !validCopyHLSVideoRange(opts) {
		return nil, errors.New("unsupported HLS video range")
	}
	if opts.CopyVideoMPEGTS && !strings.EqualFold(opts.TargetCodecVideo, "copy") {
		return nil, fmt.Errorf("copy-video MPEG-TS requires video copy")
	}
	if !validVideoBitstreamFilter(opts.VideoBitstreamFilter, opts.TargetCodecVideo) {
		return nil, fmt.Errorf("unsupported video bitstream filter recipe")
	}
	if opts.SegmentDuration <= 0 {
		opts.SegmentDuration = defaultSegmentDuration
	}
	if opts.InitialHWAccel == "" {
		opts.InitialHWAccel = opts.HWAccel
	}
	opts = normalizeTranscodeOptsContext(ctx, opts)
	if err := validateToneMapOpts(opts); err != nil {
		return nil, err
	}
	// Resolve a multi-device hw_device list to one concrete GPU. Restarts reuse
	// the selected device, but each ffmpeg process owns its own reservation.
	// hwWorkloadDevice is whatever the allocator counted this workload under, so
	// the rule for which workloads are counted lives in one place.
	hwDevice, hwWorkloadDevice, releaseHWDevice := acquireHWDevice(opts.HWDevice, opts.HWAccel, opts.AvoidHWDevice)
	opts.HWDevice = hwDevice
	opts.AvoidHWDevice = ""
	var encoderErr error
	opts, encoderErr = resolveHEVCTranscodeEncoder(ctx, opts)
	if encoderErr != nil {
		releaseHWDevice()
		return nil, encoderErr
	}
	if opts, encoderErr = resolveVAAPIRateControl(ctx, opts); encoderErr != nil {
		releaseHWDevice()
		return nil, encoderErr
	}
	if opts.HWAccel == transcodeHWNone {
		releaseHWDevice()
		hwWorkloadDevice = ""
	}
	if opts, encoderErr = resolveNVENCOverlayCUDAContext(ctx, opts); encoderErr != nil {
		releaseHWDevice()
		return nil, encoderErr
	}
	if opts, encoderErr = resolveGPUTextSubtitleContext(ctx, opts); encoderErr != nil {
		releaseHWDevice()
		return nil, encoderErr
	}
	opts = resolveBitmapSubtitleFit(opts)
	// A previous launch may have held a different GPU or fewer reservations.
	opts.sdrCaps.qsvSubtitleScale = sdrCapUnset
	// SDR bitmap composition can select CPU decode. Resolve it before
	// probing a hardware deinterlacer that those frames cannot use.
	if opts, encoderErr = resolveSDRCapabilitiesContext(ctx, opts); encoderErr != nil {
		releaseHWDevice()
		return nil, encoderErr
	}
	if opts, encoderErr = resolveHardwareDeinterlace(ctx, opts); encoderErr != nil {
		releaseHWDevice()
		return nil, encoderErr
	}
	if err := validateToneMapSource(ctx, opts); err != nil {
		releaseHWDevice()
		return nil, err
	}

	// A fresh Vulkan launch has no subtitles, audio list or copy plan
	// to stage. Delay its directory until after the last startup check.
	vulkanStart := opts.vulkanQueue || opts.vulkanQueueRetry
	if !vulkanStart {
		if err := createTranscodeOutput(opts.OutputDir); err != nil {
			releaseHWDevice()
			return nil, err
		}
	}
	if err := prepareSubtitleFilterInput(ctx, &opts); err != nil {
		releaseHWDevice()
		return nil, err
	}
	copyPlan := resolveCopyPlan(ctx, opts)
	if copyPlan == nil && opts.Reconstructed && opts.KeyframePlaylist && ctx.Err() != nil {
		// Rebuilding without the plan would serve FFmpeg's playlist to a
		// player that may hold the planned one; a later request rebuilds.
		releaseHWDevice()
		return nil, fmt.Errorf("plan rebuilt keyframe playlist: %w", ctx.Err())
	}
	if copyPlan != nil {
		// The complete playlist is numbered from segment zero, so FFmpeg
		// starts at the planned boundary containing the requested position
		// and writes that segment under its playlist number. An initial
		// resume therefore skips the copied prefix without changing the
		// playlist the client receives.
		if start, segment, ok := copyPlan.seekTarget(opts.SeekSeconds); ok {
			opts.SeekSeconds, _ = copyPlan.segmentSeekPosition(segment)
			opts.StartSegmentNumber = segment
			opts.StreamOriginSeconds = start
			opts.CopySeekAnchorResolved = true
		}
		log.Printf("playback: session %s serves a %d-segment keyframe playlist from segment %d", opts.SessionID, len(copyPlan.durations), opts.StartSegmentNumber)
	}

	if opts.nvdecHigh10 != nil && !opts.high10SourceCurrent(ctx) {
		opts.resetHigh10NVDEC()
	}

	// The synchronous source guard above is bounded by the caller's startup
	// context. Once it succeeds, keep the established behavior where the
	// transcode process outlives a disconnected manifest request.
	launchCtx := ctx
	ctx, cancel := context.WithCancel(context.WithoutCancel(ctx))
	// Read before ffmpeg starts, while the playlist on disk is still the
	// earlier session's.
	var subtitleSpans []subtitleCueSpan
	var subtitleCueBase uint64
	if subtitleRenditionActive(opts) {
		subtitleSpans, subtitleCueBase = loadSubtitleSpans(opts, copyPlan)
		opts.subtitleCueFile = subtitleCueFileName(subtitleCueBase)
	}
	s := &TranscodeSession{
		cancel:                 cancel,
		opts:                   opts,
		outputDir:              opts.OutputDir,
		running:                true,
		done:                   make(chan struct{}),
		stderr:                 newBoundedTailBuffer(stderrTailMaxBytes),
		lastRequestedSegment:   opts.StartSegmentNumber,
		lastCompletedSegment:   opts.StartSegmentNumber - 1,
		lastPruneFloor:         opts.StartSegmentNumber - 1,
		lastPruneHighWater:     opts.StartSegmentNumber - 1,
		requestFrontier:        opts.StartSegmentNumber - 1,
		segmentIncarnation:     uuid.NewString(),
		segmentAudioRecipe:     audioRecipeKey(opts),
		hwWorkloadDevice:       hwWorkloadDevice,
		copyPlan:               copyPlan,
		copyGroups:             copyGroups,
		planStreamOrigin:       opts.StreamOriginSeconds,
		planSeekAnchorResolved: opts.CopySeekAnchorResolved,
		planResumeSeconds:      planResumeSeconds,
		subtitleSpans:          subtitleSpans,
		subtitleCueBase:        subtitleCueBase,
	}

	bin := opts.FFmpegPath
	if bin == "" {
		bin = ffmpegBinary()
	}
	s.logFFmpegEvent(ctx, "ffmpeg process starting", "")
	if vulkanStart {
		opts.resolveVulkanQueue(launchCtx, bin)
		if err := launchCtx.Err(); err != nil {
			cancel()
			releaseHWDevice()
			return nil, err
		}
		if err := createTranscodeOutput(opts.OutputDir); err != nil {
			cancel()
			releaseHWDevice()
			return nil, err
		}
		s.opts = opts
	}
	args := buildFFmpegArgs(opts)
	log.Printf("playback: ffmpeg cmd: %s %s", bin, fspath.RedactRelayed(strings.Join(args, " ")))

	cmd := fspath.CommandContext(ctx, bin, args...)
	stdinPipe, err := cmd.StdinPipe()
	if err != nil {
		cancel()
		releaseHWDevice()
		return nil, fmt.Errorf("create stdin pipe: %w", err)
	}
	if opts.high10ProbeKey != "" {
		s.opts.high10ProbeKey = ""
		s.high10Frame = newBoundedTailBuffer(512)
		s.high10Ready = make(chan struct{})
		cmd.Stdout = high10FrameWriter{s.high10Frame, sync.OnceFunc(func() { close(s.high10Ready) })}
	}
	cmd.Dir = opts.OutputDir
	cmd.Stderr = s.newStderrWriter(ctx)
	cmd.WaitDelay = 3 * time.Second
	progressPipe, err := attachProgressPipe(cmd, opts)
	if err != nil {
		cancel()
		releaseHWDevice()
		return nil, fmt.Errorf("create progress pipe: %w", err)
	}

	// Stamp the generation before the process can write anything, so every file
	// this ffmpeg produces is strictly newer than the stamp.
	inheritedManifest := statManifest(opts.OutputDir)
	releaseHWDevice = trackEncoder(opts, releaseHWDevice)
	startedAt := time.Now()
	if err := cmd.Start(); err != nil {
		processmetrics.Record(processmetrics.Transcode, nil, err, ctx.Err())
		cancel()
		releaseHWDevice()
		s.logFFmpegEvent(ctx, "ffmpeg process exit error", err.Error())
		return nil, fmt.Errorf("start ffmpeg: %w", err)
	}
	s.cmd = cmd
	s.stdinPipe = stdinPipe
	s.beginGeneration(startedAt)
	progressGeneration := s.progressGeneration
	s.inheritedManifest = inheritedManifest
	if opts.FastStart && copyGroups == nil && !opts.AudioOnly && strings.EqualFold(opts.TargetCodecVideo, "copy") {
		s.firstPlaylist = watchFirstPlaylist(opts.OutputDir)
	}
	s.startSubtitleSpanLocked(opts)
	s.saveSubtitleSpans()
	s.logFFmpegEvent(ctx, "ffmpeg process started", "")
	if progressPipe != nil {
		go s.consumeProgress(progressPipe, progressGeneration)
	}

	// Monitor ffmpeg in background. The process-specific reservation is released
	// before done closes, so waiters can safely launch a replacement process.
	go s.monitorFFmpeg(ctx, cmd, s.done, releaseHWDevice)

	return s, nil
}

// monitorFFmpeg waits for one FFmpeg run. run, inherited and startedAt are
// that run's options, the playlist an earlier run left when it started, and
// when it started: the session's own can already describe a replacement by
// the time the run exits.
func (s *TranscodeSession) monitorFFmpeg(ctx context.Context, cmd *exec.Cmd, done chan struct{}, releaseHWDevice func(), run TranscodeOpts, inherited os.FileInfo, startedAt time.Time) {
	var processExited, assemblyFinished chan struct{}
	var assemblyErr error
	if groups := s.copyGroups; groups != nil {
		processExited = make(chan struct{})
		assemblyFinished = make(chan struct{})
		go func() {
			defer close(assemblyFinished)
			// A run that stops assembling would copy on for nothing, so stop
			// FFmpeg. s.cancel is this run's until done closes.
			assemblyErr = groups.watch(ctx, run.InputPath, processExited, func() {
				s.mu.Lock()
				cancel := s.cancel
				s.mu.Unlock()
				if cancel != nil {
					cancel()
				}
			})
		}()
	}
	waitErr := cmd.Wait()
	if groups := s.copyGroups; groups != nil {
		// A short read can exit zero. A later seek that cancels this
		// run must not make its incomplete last segment reusable.
		if waitErr == nil && groups.processFailed.Load() {
			waitErr = errors.New("keyframe playlist: FFmpeg stopped on a demux error")
		} else if waitErr != nil && (ctx.Err() == nil || cmd.ProcessState == nil || cmd.ProcessState.Exited()) {
			// A seek can cancel the monitor after the process has
			// exited. Preserve its error even if the pipe closed
			// before the last diagnostic reached the reader.
			groups.processFailed.Store(true)
		}
	}
	// The child no longer owns the device once Wait returns. Release before
	// flushing/logging so slow diagnostics cannot make the allocator count a
	// process that has already exited.
	releaseHWDevice()
	if processExited != nil {
		// The final groups remain to be assembled after FFmpeg exits. Keep
		// waiters alive and prevent another run from replacing these groups
		// until the watcher has finished its final scan and stopped.
		close(processExited)
		<-assemblyFinished
		if assemblyErr != nil {
			// The session failed even if FFmpeg was only stopped for it, so
			// waiters get the transcode error rather than wait on.
			waitErr = fmt.Errorf("keyframe playlist: %w", assemblyErr)
		}
	}
	if groups := s.copyGroups; groups != nil {
		if waitErr == nil && ctx.Err() == nil {
			if err := groups.checkEnd(); err != nil {
				waitErr = fmt.Errorf("keyframe playlist: %w", err)
			}
		}
		groups.finishRun()
	}
	processmetrics.Record(processmetrics.Transcode, cmd.ProcessState, waitErr, ctx.Err())
	// Record the exit before delivering the last log line. A slow
	// diagnostic sink must not hold up a completed short movie.
	s.mu.Lock()
	lastLine, demuxError := s.stderrWriter.finish()
	s.stderrWriter = nil
	// FFmpeg that exits 0 without a demux error read its input to the end:
	// being stopped or replaced kills it, and a failed read logs
	// ffmpegDemuxErrorLine before an exit 0 that only looks clean.
	endedCleanly := waitErr == nil && !demuxError && ctx.Err() == nil
	s.running = false
	s.waitErr = waitErr
	if waitErr != nil && ctx.Err() == nil && run.HWAccel == transcodeHWQSV &&
		run.sdrCaps.qsvImages != nil && s.stderr != nil {
		run.sdrCaps.qsvImages.recordFailure(run, s.stderr.String())
	}
	if endedCleanly {
		s.learnStreamEndLocked(run, inherited, startedAt)
	}
	s.mu.Unlock()
	if lastLine != "" {
		s.logFFmpegLine(ctx, lastLine)
	}
	s.logWaitResult(ctx, waitErr)
	close(done)
}

// IsMPEG2VideoCodec reports whether a probed video codec name identifies
// MPEG-2 video. It accepts common FFmpeg aliases because codec strings can
// come from scan metadata, direct probes, or client capability lists.
func IsMPEG2VideoCodec(codec string) bool {
	normalized := strings.NewReplacer(
		" ", "",
		"-", "",
		"_", "",
		".", "",
	).Replace(strings.ToLower(strings.TrimSpace(codec)))
	switch normalized {
	case "mpeg2video", "mpeg2", "mp2v":
		return true
	default:
		return false
	}
}

// IsMPEG4Part2VideoCodec reports whether a codec name identifies MPEG-4 Part 2
// video, commonly found in older XviD/DivX AVI files.
func IsMPEG4Part2VideoCodec(codec string) bool {
	normalized := strings.NewReplacer(
		" ", "",
		"-", "",
		"_", "",
		".", "",
	).Replace(strings.ToLower(strings.TrimSpace(codec)))
	switch normalized {
	case "mpeg4", "mp4v", "xvid", "divx", "dx50":
		return true
	default:
		return false
	}
}

// RequiresSoftwareVideoDecode reports sources that the installed hardware
// execution recipes must not feed to their video decoders. AVC High 10 is not
// supported by Intel VAAPI/QSV decode; scanner rows are not perfectly uniform,
// so either the probed bit depth or the normalized profile is sufficient.
func RequiresSoftwareVideoDecode(codec, profile string, bitDepth int) bool {
	if normalizeCodecV3(codec) != transcodeCodecH264 {
		return false
	}
	normalizedProfile := normalizeVideoProfile(profile)
	return bitDepth > 8 || normalizedProfile == "high10" || normalizedProfile == "high10intra" || normalizedProfile == "hi10p"
}

func normalizeVideoProfile(profile string) string {
	return strings.NewReplacer(" ", "", "-", "", "_", "").Replace(strings.ToLower(strings.TrimSpace(profile)))
}

// SourceVideoTranscodeFacts returns the primary source facts needed to choose
// a safe FFmpeg decoder. Track metadata fills gaps in legacy media-file rows.
func SourceVideoTranscodeFacts(file *models.MediaFile) (codec, profile string, bitDepth int) {
	if file == nil {
		return "", "", 0
	}
	codec = file.CodecVideo
	if len(file.VideoTracks) == 0 {
		return codec, "", 0
	}
	track := file.VideoTracks[0]
	if strings.TrimSpace(codec) == "" {
		codec = track.Codec
	}
	prof := track.Profile
	if track.DVProfile > 0 && !strings.Contains(strings.ToLower(prof), "profile") {
		prof = fmt.Sprintf("%s Profile %d", prof, track.DVProfile)
	} else if track.DolbyVision != "" && !strings.Contains(strings.ToLower(prof), "profile") {
		prof = strings.TrimSpace(prof + " " + track.DolbyVision)
	}
	return codec, strings.TrimSpace(prof), models.NormalizeVideoBitDepth(track.BitDepth, track.PixelFormat, track.Profile)
}

func resolveSoftwareVideoDecode(opts TranscodeOpts) TranscodeOpts {
	if opts.nvdecHigh10 != nil && opts.HWAccel == transcodeHWNVENC && high10NVDECCandidate(opts) {
		return opts
	}
	if RequiresSoftwareVideoDecode(opts.SourceVideoCodec, opts.SourceVideoProfile, opts.SourceVideoBitDepth) {
		opts.SoftwareVideoDecode = true
	}
	return opts
}

// resolveVideoToolboxToneMapDecode keeps hardware decoding only for the HEVC
// Main 10 HEVC source shape exercised by the VideoToolbox tone-map capability
// probe. Other source shapes may still use scale_vt and the hardware encoder
// after CPU decoding, but must upload their frames explicitly rather than
// requesting unprobed VideoToolbox decoder surfaces.
func resolveVideoToolboxToneMapDecode(opts TranscodeOpts) TranscodeOpts {
	if opts.ToneMapMode == tonemap.ModeHardware && opts.HWAccel == transcodeHWVideoToolbox && !sourceIsHEVCMain10(opts) {
		opts.SoftwareVideoDecode = true
	}
	return opts
}

func sourceIsHEVCMain10(opts TranscodeOpts) bool {
	return normalizeCodecV3(opts.SourceVideoCodec) == transcodeCodecHEVC &&
		normalizeVideoProfile(opts.SourceVideoProfile) == "main10" &&
		opts.SourceVideoBitDepth == 10
}

// normalizeTranscodeOpts resolves source-specific decode safety and the
// configured hardware execution mode in one place. Every FFmpeg entry point
// must pass through this helper so streaming and prepared-file recipes cannot
// disagree about whether a source may use hardware decode or encode.
func normalizeTranscodeOpts(opts TranscodeOpts) TranscodeOpts {
	return normalizeTranscodeOptsContext(context.Background(), opts)
}

func normalizeTranscodeOptsContext(ctx context.Context, opts TranscodeOpts) TranscodeOpts {
	opts.EncoderHWAccel = ""
	opts.FFmpegPath = ResolveFFmpegPath(opts.FFmpegPath)
	opts = resolveSoftwareVideoDecode(opts)
	if opts.ToneMapMode == tonemap.ModeSoftware {
		opts.SoftwareVideoDecode = true
		opts.HWAccel = HWAccelNone
		return opts
	}
	opts.HWAccel = resolveEffectiveTranscodeHWAccelContext(ctx, opts)
	opts = resolveVideoToolboxToneMapDecode(opts)
	return opts
}

// ResolveToneMapFilterV3 picks the tone-map filter for the resolved executor.
// The opt-in VPP tone map replaces the probed filter only when the setting is
// on, the mode is hardware, and the backend is QSV; every other combination
// keeps the probed filter unchanged.
func ResolveToneMapFilterV3(probedFilter string, mode tonemap.Mode, hwAccel string, vppEnabled bool) string {
	// The legacy VPP tone-map setting is superseded by Silo FFmpeg's probed
	// filter selection, so it no longer changes the executor.
	return probedFilter
}

// validateToneMapOpts rejects partial, contradictory, or unsupported frozen
// recipes before any FFmpeg process can be started.
func validateToneMapOpts(opts TranscodeOpts) error {
	if opts.ToneMapMode == "" {
		if opts.ToneMapPolicy != "" || opts.ToneMapSourceKind != "" || opts.ToneMapFilter != "" || opts.ToneMapRecipeVersion != "" || opts.ToneMapPreflightRequired || !opts.ToneMapSourceRevision.IsZero() || opts.ToneMapDVConfigPresent || opts.ToneMapDVBLCompatIDPresent || opts.ToneMapDVBLPresent || opts.ToneMapDVRPUPresent {
			return fmt.Errorf("incomplete tone-map recipe")
		}
		return nil
	}
	if strings.EqualFold(opts.TargetCodecVideo, "copy") {
		return fmt.Errorf("tone mapping requires video encoding")
	}
	if !opts.ToneMapPolicy.Allows(opts.ToneMapMode) ||
		!tonemap.ValidSourceKind(opts.ToneMapSourceKind) || opts.ToneMapFilter == "" ||
		opts.ToneMapRecipeVersion != TransformationHDRToSDRToneMapRecipeVersionV3 ||
		opts.ToneMapSourceRevision.IsZero() {
		return fmt.Errorf("incomplete tone-map recipe")
	}
	switch opts.ToneMapMode {
	case tonemap.ModeSoftware:
		if !tonemap.IsSoftwareFilter(opts.ToneMapFilter) {
			return fmt.Errorf("unsupported software tone-map filter %q", opts.ToneMapFilter)
		}
	case tonemap.ModeHardware:
		switch opts.HWAccel {
		case transcodeHWQSV:
			if !tonemap.IsOpenCLFilter(opts.ToneMapFilter) {
				return fmt.Errorf("unsupported qsv tone-map filter %q", opts.ToneMapFilter)
			}
		case transcodeHWVAAPI:
			// The probe picks an OpenCL filter on Intel GPUs, whose own VAAPI
			// tone mapper gives wrong colors, libplacebo on AMD GPUs, whose
			// VAAPI tone mapper refuses HDR, and tonemap_vaapi elsewhere.
			if opts.ToneMapFilter != tonemap.HardwareFilterVAAPI && !tonemap.IsOpenCLFilter(opts.ToneMapFilter) && !tonemap.IsVulkanFilter(opts.ToneMapFilter) {
				return fmt.Errorf("unsupported vaapi tone-map filter %q", opts.ToneMapFilter)
			}
		case transcodeHWNVENC:
			if !tonemap.IsCUDAFilter(opts.ToneMapFilter) {
				return fmt.Errorf("unsupported nvenc tone-map filter %q", opts.ToneMapFilter)
			}
		case transcodeHWVideoToolbox:
			if !tonemap.IsVideoToolboxFilter(opts.ToneMapFilter) {
				return fmt.Errorf("unsupported videotoolbox tone-map filter %q", opts.ToneMapFilter)
			}
		default:
			return fmt.Errorf("hardware tone mapping requires qsv, vaapi, nvenc, or videotoolbox")
		}
	default:
		return fmt.Errorf("unsupported tone-map mode %q", opts.ToneMapMode)
	}
	if opts.ToneMapSourceKind == tonemap.SourceDolbyVision && !tonemap.FilterAppliesDolbyVision(opts.ToneMapFilter) {
		return fmt.Errorf("tone-map filter %q cannot apply a Dolby Vision RPU", opts.ToneMapFilter)
	}
	return nil
}

// ResolveToneMapExecutor validates a frozen tone-map recipe against the
// current FFmpeg binary and device, then fills the environment-specific
// backend and filter. The selected mode is never changed here.
func ResolveToneMapExecutor(ctx context.Context, opts TranscodeOpts) (TranscodeOpts, error) {
	if (opts.ToneMapPolicy == "" || opts.ToneMapPolicy == tonemap.PolicyNone) && opts.ToneMapMode == "" && opts.ToneMapSourceKind == "" && opts.ToneMapRecipeVersion == "" {
		opts.ToneMapPolicy = ""
		return opts, nil
	}
	if opts.ToneMapMode == "" || opts.ToneMapSourceKind == "" ||
		!opts.ToneMapPolicy.Allows(opts.ToneMapMode) ||
		opts.ToneMapRecipeVersion != TransformationHDRToSDRToneMapRecipeVersionV3 ||
		opts.ToneMapSourceRevision.IsZero() {
		return opts, fmt.Errorf("incomplete tone-map recipe")
	}
	backend := ResolveHWAccelWithFFmpegContext(ctx, opts.HWAccel, opts.FFmpegPath, opts.HWDevice)
	bin, device := ResolveFFmpegPath(opts.FFmpegPath), ToneMapProbeDevice(opts.HWDevice, backend)
	capabilities, err := tonemap.ProbeAvailable(ctx, bin, backend, device)
	if err == nil && capabilities.ExecutorPending(opts.ToneMapMode, opts.ToneMapSourceKind) {
		// Only an unverified frozen route needs the retry's new result.
		capabilities, err = tonemap.Probe(ctx, bin, backend, device)
	}
	if err != nil {
		return opts, fmt.Errorf("%w: probe tone-map executor: %w", ErrToneMapExecutorUnavailable, err)
	}
	if !capabilities.Supports(opts.ToneMapMode, opts.ToneMapSourceKind) {
		if capabilities.ExecutorPending(opts.ToneMapMode, opts.ToneMapSourceKind) {
			return opts, fmt.Errorf("%w: Vulkan probe: %w", ErrToneMapExecutorUnavailable, context.DeadlineExceeded)
		}
		return opts, fmt.Errorf("tone-map executor is not validated")
	}
	// A recipe frozen with the opt-in VPP tone map keeps it across a
	// reconstruction only while the resolved backend is still QSV. If the
	// deployment moved to another backend, fall through to the probed filter
	// instead of forcing a chain that backend cannot run.
	opts.ToneMapFilter = capabilities.FilterFor(opts.ToneMapMode, opts.ToneMapSourceKind)
	if opts.ToneMapMode == tonemap.ModeHardware {
		opts.HWAccel = capabilities.BackendFor(opts.ToneMapMode, opts.ToneMapSourceKind)
	} else {
		opts.HWAccel = HWAccelNone
	}
	return opts, nil
}

// validateToneMapSource rechecks the source revision and, for ambiguous
// classifications, runs the selected executor's representative-frame preflight.
func validateToneMapSource(ctx context.Context, opts TranscodeOpts) error {
	if opts.ToneMapMode == "" {
		return nil
	}
	lowerInput := strings.ToLower(strings.TrimSpace(opts.InputPath))
	lowerCanonical := strings.ToLower(strings.TrimSpace(opts.CanonicalInputPath))
	isVirtualOrHTTP := strings.HasPrefix(lowerInput, "http://") || strings.HasPrefix(lowerInput, "https://") ||
		strings.HasPrefix(lowerInput, "virtual://") || strings.HasPrefix(lowerCanonical, "virtual://") ||
		opts.VirtualSourceOwnerInstallationID > 0
	if isVirtualOrHTTP {
		return nil
	}
	if err := opts.ToneMapSourceRevision.ValidatePath(ctx, opts.InputPath); err != nil {
		if errors.Is(err, tonemap.ErrSourceRevisionChanged) {
			return err
		}
		return fmt.Errorf("%w: %w", ErrToneMapSourceValidationUnavailable, err)
	}
	probeCtx, cancel := context.WithTimeout(ctx, ManifestStartupTimeout)
	defer cancel()
	liveTrack, err := mediaprobe.ProbePrimaryVideoTrack(
		probeCtx,
		mediaprobe.FFprobePathFromFFmpeg(ResolveFFmpegPath(opts.FFmpegPath)),
		opts.InputPath,
	)
	if err != nil {
		if errors.Is(err, mediaprobe.ErrPrimaryVideoNotFound) {
			return fmt.Errorf("%w: %w", tonemap.ErrSourceRevisionChanged, err)
		}
		return fmt.Errorf("%w: %w", ErrToneMapSourceValidationUnavailable, err)
	}
	if err := tonemap.ValidateLivePrimaryVideoTrack(opts.ToneMapSourceRevision, liveTrack); err != nil {
		return err
	}
	if !opts.ToneMapPreflightRequired {
		return nil
	}
	backend := opts.HWAccel
	if opts.ToneMapMode == tonemap.ModeSoftware {
		backend = tonemap.BackendSoftware
	}
	if err := tonemap.ValidateSource(ctx, tonemap.SourcePreflightRequest{
		FFmpegPath:          ResolveFFmpegPath(opts.FFmpegPath),
		InputPath:           opts.InputPath,
		DurationSeconds:     opts.TotalDuration,
		SourceBitDepth:      opts.SourceVideoBitDepth,
		SoftwareVideoDecode: opts.SoftwareVideoDecode,
		Mode:                opts.ToneMapMode,
		Backend:             backend,
		Filter:              opts.ToneMapFilter,
		Kind:                opts.ToneMapSourceKind,
		RecipeVersion:       opts.ToneMapRecipeVersion,
		HardwareDevice:      opts.HWDevice,
		SourceRevision:      opts.ToneMapSourceRevision,
	}); err != nil {
		return classifyToneMapPreflightError(err)
	}
	return nil
}

func classifyToneMapPreflightError(err error) error {
	if errors.Is(err, tonemap.ErrSourcePreflightUnavailable) {
		return fmt.Errorf("%w: tone-map source preflight failed: %w", ErrToneMapSourceValidationUnavailable, err)
	}
	return fmt.Errorf("tone-map source preflight failed: %w", err)
}

// hlsMuxMaxDelayMicros is the -max_delay, in microseconds, of every HLS
// transcode. Jellyfin uses the same value.
const hlsMuxMaxDelayMicros = 5_000_000

// HLSMPEGTSTimestampOffset90k is how far, in 90 kHz ticks, ffmpeg's MPEG-TS
// muxer shifts every PTS and DTS of an HLS MPEG-TS segment: twice
// -max_delay, 10 s for hlsMuxMaxDelayMicros. With -copyts a segment's video
// PTS is the source time plus this offset, so a WebVTT X-TIMESTAMP-MAP for
// those segments must add it too or players show cues that much early.
// fMP4 segments carry no such shift.
const HLSMPEGTSTimestampOffset90k = 2 * hlsMuxMaxDelayMicros * 90_000 / 1_000_000

// buildFFmpegArgs constructs the full ffmpeg argument list from TranscodeOpts.
func buildFFmpegArgs(opts TranscodeOpts) []string {
	opts = normalizeTranscodeOpts(opts)
	opts = resolveNVENCOverlayCUDA(opts)
	opts = resolveGPUTextSubtitle(opts)
	opts = resolveSDRCapabilities(opts)

	isVideoCopy := strings.EqualFold(opts.TargetCodecVideo, "copy")
	isAudioCopy := opts.TargetCodecAudio == "copy"

	args := []string{
		"-hide_banner",
		"-loglevel", "error",
	}
	// A video encode reports machine-readable progress on stdout: the frame
	// counter is the only way to tell a muxing encode from one whose decoder
	// produced nothing. Copy/remux plans are unchanged: they decode nothing, so
	// a frame count would say nothing about them and their stdout stays unused.
	if reportsVideoFrames(opts) {
		args = append(args, "-progress", "pipe:1", "-nostats")
	}

	if qsvGPUTextSubtitleActive(opts) {
		// The compositor may encounter its first cue after the player
		// starts. Publish only complete fragments if it fails.
		args = append(args, "-abort_on", "partial_hls")
	}

	// Hardware acceleration — skip when copying video (no encoding needed).
	if !isVideoCopy {
		args = appendHWAccelArgs(args, opts)
	}

	lowerInput := strings.ToLower(strings.TrimSpace(opts.InputPath))
	isRemote := strings.HasPrefix(lowerInput, "http://") || strings.HasPrefix(lowerInput, "https://")
	// A video *encode* decodes what it writes, so its seek must be the one a
	// decoder needs. +fastseek seeks the demuxer without clamping to the
	// preceding keyframe, which on open-GOP content (HEVC in particular) starts
	// the decoder mid-GOP with reference frames it never saw: FFmpeg then muxes
	// segments that carry no decodable picture. Without +fastseek the ordinary
	// accurate seek lands on the keyframe and discards the leading pictures.
	// A copy/remux keeps +fastseek: it copies packets and never decodes, and
	// its own keyframe clamp lives in copy_seek_anchor.go.
	fflags := "+genpts"
	if isVideoCopy {
		fflags = "+genpts+fastseek"
	}
	analyzeDuration := "3000000" // 3 seconds (default 5s)
	probeSize := "5000000"       // 5 MB (default 5MB, explicit for clarity)
	if isRemote {
		fflags += "+nobuffer"
		analyzeDuration = "1000000" // 1 second for remote streams to avoid WAN stalling
		probeSize = "1000000"       // 1 MB
	}
	args = append(args,
		"-fflags", fflags,
		"-analyzeduration", analyzeDuration,
		"-probesize", probeSize,
	)
	if isRemote {
		args = append(args,
			"-seekable", "1",
			"-reconnect", "1",
			"-reconnect_at_eof", "1",
			"-reconnect_streamed", "1",
			"-reconnect_delay_max", "2",
		)
	}

	// Seek before input for fast seeking.
	if opts.SeekSeconds > 0 {
		args = append(args, "-ss", fmt.Sprintf("%.3f", opts.SeekSeconds))
		// When video is copied but audio is transcoded, accurate_seek causes
		// A/V desync: video must start at a keyframe but audio is trimmed to
		// the exact seek point. Disabling it keeps both streams aligned.
		if isVideoCopy && !isAudioCopy {
			args = append(args, "-noaccurate_seek")
		}
	}

	// Input file.
	if !fspath.IsRelayed(opts.InputPath) {
		args = append(args, localMediaInputRestrictions()...)
	}
	args = append(args, "-i", opts.InputPath)
	if opts.high10ProbeKey != "" {
		args = append(args, "-hwaccel", "cuda", "-hwaccel_device", nvencFilterDeviceAlias, "-hwaccel_output_format", "cuda",
			high10AutoRotateCUDA, "-threads", "1", "-protocol_whitelist", "data", "-f", "h264", "-i", high10NVDECFixture)
	}
	args = append(args, "-map_metadata", "-1")
	args = append(args, "-map_chapters", "-1")
	args = appendStreamSelectionArgs(args, opts)
	args = appendTimestampNormalizationArgs(args, opts)

	// Video codec and encoding settings.
	if isVideoCopy {
		args = append(args, "-c:v", "copy")
		videoBitstreamFilter := ""
		if strings.EqualFold(opts.SourceVideoCodec, transcodeCodecHEVC) || strings.EqualFold(opts.SourceVideoCodec, transcodeCodecH265) {
			videoBitstreamFilter = "hevc_mp4toannexb"
		} else if plannedMPEGTSCopiesH264(opts) {
			videoBitstreamFilter = plannedH264MPEGTSBitstreamFilter
		}
		if opts.VideoBitstreamFilter == DV7ToHDR10BitstreamFilter {
			if videoBitstreamFilter != "" {
				videoBitstreamFilter += ","
			}
			videoBitstreamFilter += opts.VideoBitstreamFilter
		}
		if videoBitstreamFilter != "" {
			args = append(args, "-bsf:v", videoBitstreamFilter)
		}
	} else {
		args = appendVideoArgs(args, opts)
	}
	// Chrome and Edge require HEVC fMP4 tracks to be hvc1-tagged so parameter
	// sets are carried in the initialization box. hvc1 is valid for copied
	// HEVC and for server-encoded HEVC; dvh1 remains copy-only.
	switch opts.VideoSampleEntry {
	case VideoSampleEntryDVH1:
		args = append(args, "-tag:v", VideoSampleEntryDVH1, "-strict", "unofficial")
	case VideoSampleEntryHVC1:
		args = append(args, "-tag:v", VideoSampleEntryHVC1)
	}

	// Copy-video sessions only do audio work on the filter/encode side.
	// ffmpeg's default thread selection spawns one filter thread per CPU
	// (observed 14 idle `af#0:1` threads for a 5.1→2.0 downmix), so pin
	// audio filter + encode to a single thread.
	if isVideoCopy && !isAudioCopy {
		args = append(args, "-threads", "1", "-filter_threads", "1", "-filter_complex_threads", "1")
	}

	// Audio codec.
	args = appendAudioArgs(args, opts)
	if HLSCopiesAACIntoFMP4(opts) {
		args = appendCopiedAACToMP4Args(args, opts.CopyAudioCodec)
	}

	// Subtitle burn-in and resolution scaling — only when encoding video.
	if !isVideoCopy {
		args = appendVideoFilterArgs(args, opts)
		args = appendSegmentBoundaryArgs(args, opts)
	}

	// HLS output options.
	// Codec-copy and HEVC sessions use fMP4 segments — no transmuxing needed in
	// hls.js, which avoids Safari MSE compatibility issues with certain codecs
	// in TS. MPEG-2 video is the exception: Apple consumes it as compatibility
	// HLS, so package it in MPEG-TS while still copying the video stream.
	// Actual transcoding uses MPEG-TS segments to avoid the hls.js endOfStream()
	// race with fMP4 (hls.js #6337).
	var segmentPattern string
	segmentType := HLSOutputContainer(opts)
	videoUsesFMP4 := videoUsesFMP4(opts)
	if videoUsesFMP4 {
		segmentType = "fmp4"
		segmentPattern = filepath.Join(opts.OutputDir, "seg_%05d.m4s")
	} else {
		segmentPattern = filepath.Join(opts.OutputDir, "seg_%05d.ts")
	}
	manifestPath := filepath.Join(opts.OutputDir, "stream.m3u8")

	args = append(args,
		"-max_muxing_queue_size", "2048",
		"-max_delay", strconv.Itoa(hlsMuxMaxDelayMicros),
		"-f", "hls",
		"-hls_time", fmt.Sprintf("%d", opts.SegmentDuration),
		// Bound real playlists as well as synthetic ones. Segment files remain on
		// disk because delete_segments is not enabled, while the manifest itself
		// cannot grow without limit during multi-day sessions.
		"-hls_list_size", strconv.Itoa(maxSyntheticManifestSegments),
		"-hls_segment_type", segmentType,
		// Write segments to temp files first so the player never fetches a
		// partially-written segment during a quality switch.
		"-hls_flags", "independent_segments+temp_file",
		"-hls_segment_filename", segmentPattern,
	)
	// fMP4 segments need movflags=+frag_discont so each fragment writes
	// audio DTS/PTS including the initial delay into MOOF→TRAF→TFDT.
	// Without this, some browsers (notably Chromium on macOS) can experience
	// A/V sync issues during copy-mode HLS playback. Matches Jellyfin's
	// proven fMP4 HLS pipeline.
	if videoUsesFMP4 {
		args = append(args, "-hls_segment_options", "movflags=+frag_discont")
	}
	if opts.StartSegmentNumber > 0 {
		args = append(args, "-start_number", fmt.Sprintf("%d", opts.StartSegmentNumber))
	}
	args = append(args, manifestPath)
	args = appendSubtitleRenditionOutputArgs(args, opts)
	if opts.high10ProbeKey != "" {
		args = append(args, "-map", "1:v:0", videoFilterOption, high10ProbeScale,
			ffmpegVideoFramesArg, "1", "-threads", "1", "-flush_packets", "1", "-f", "framecrc", "pipe:1")
	}

	return args
}

// resolveEffectiveTranscodeHWAccel returns the backend that will actually execute the recipe.
func resolveEffectiveTranscodeHWAccel(opts TranscodeOpts) string {
	return resolveEffectiveTranscodeHWAccelContext(context.Background(), opts)
}

func resolveEffectiveTranscodeHWAccelContext(ctx context.Context, opts TranscodeOpts) string {
	if opts.HWAccel == "" {
		return ""
	}
	if skipsVideoHardware(opts) {
		return HWAccelNone
	}
	// The device goes with the backend: resolution probes it, so a host whose
	// first render node belongs to another vendor is not verified on hardware
	// the transcode will never open.
	hwAccel := ResolveHWAccelWithFFmpegContext(ctx, opts.HWAccel, opts.FFmpegPath, opts.HWDevice)
	if hwAccel == transcodeHWVideoToolbox {
		// A frozen HEVC tone-map recipe retains its GPU graph; the target
		// validation after allocation can encode its converted frames on CPU.
		if ok, reason := videoToolboxSupportsTargetCodecContext(ctx, opts.FFmpegPath, opts.TargetCodecVideo); !ok &&
			(!strings.EqualFold(opts.TargetCodecVideo, transcodeCodecHEVC) || opts.ToneMapMode != tonemap.ModeHardware) {
			slog.WarnContext(ctx, "VideoToolbox target encoder unavailable; using software encoding",
				"target_codec", opts.TargetCodecVideo, "reason", reason)
			return transcodeHWNone
		}
		// A fully unconstrained request (no ladder rung, no bitrate cap —
		// e.g. the jellycompat paths) has always encoded with quality-based
		// CRF. VideoToolbox has no portable constant-quality mode and a flat
		// bitrate fallback visibly degrades high-resolution sources, so keep
		// ordinary unconstrained transcodes on the software encoder. A frozen
		// hardware tone-map recipe cannot change executors here; VideoToolbox's
		// default bitrate remains the safe executable form of that recipe.
		if opts.TargetBitrateKbps <= 0 && opts.TargetResolution == "" && opts.ToneMapMode != tonemap.ModeHardware {
			slog.InfoContext(ctx, "VideoToolbox skipped for unconstrained transcode; using quality-based software encoding")
			return transcodeHWNone
		}
	}
	// An explicit NVENC setting keeps the established libx264 fallback for a
	// source the CUDA decoder must not receive. Intel QSV/VAAPI have the
	// explicit upload paths below and retain hardware encoding. Only the
	// automatic pipeline's mixed stage, which falls back to software itself if
	// the CUDA upload fails, keeps NVENC encoding after a CPU decode.
	if opts.SoftwareVideoDecode && hwAccel == transcodeHWNVENC &&
		(!opts.nvencSoftwareDecode || opts.ToneMapMode != "") {
		return HWAccelNone
	}
	return hwAccel
}

// bitmapBurnInActive reports whether this transcode composites a bitmap
// subtitle track (PGS/VOBSUB/DVB) into the video via the overlay
// filter_complex pipeline. Bitmap burn-in requires a video encode: copy-video
// sessions never activate it (the API layer forces an encoding recipe before
// starting a burn-in transcode, this is a defensive backstop).
func bitmapBurnInActive(opts TranscodeOpts) bool {
	return opts.SubtitleBurnIn &&
		opts.SubtitleTrackIndex >= 0 &&
		NeedsBurnIn(opts.SubtitleCodec) &&
		!strings.EqualFold(opts.TargetCodecVideo, "copy")
}

// burnInEncodeActive reports whether this transcode encodes video while
// compositing a subtitle. Unlike bitmapBurnInActive it also covers text
// burn-in, because both paths share the realtime-sensitive quality-based rate
// control.
func burnInEncodeActive(opts TranscodeOpts) bool {
	return opts.SubtitleBurnIn &&
		opts.SubtitleTrackIndex >= 0 &&
		!strings.EqualFold(opts.TargetCodecVideo, "copy")
}

// burnInPeakCapKbps is the hard peak bitrate ceiling for a burn-in encode. It
// is keyed by output resolution rather than the requested target bitrate so a
// source-preserving encode can never run at the source bitrate.
func burnInPeakCapKbps(opts TranscodeOpts) int {
	switch resolutionHeightV3(opts.TargetResolution) {
	case 2160:
		return 40_000
	case 1080:
		return 10_000
	case 720:
		return 4_000
	}
	return opts.TargetBitrateKbps
}

// burnInPeakCapArgs emits the peak cap shared by every hardware burn-in
// encoder. It never emits -b:v: the quantizer drives quality, and -maxrate is a
// ceiling only.
func burnInPeakCapArgs(opts TranscodeOpts) []string {
	capKbps := burnInPeakCapKbps(opts)
	if capKbps <= 0 {
		return nil
	}
	return []string{
		"-maxrate", fmt.Sprintf("%dk", capKbps),
		"-bufsize", fmt.Sprintf("%dk", capKbps*2),
	}
}

// appendStreamSelectionArgs limits output to primary video/audio streams.
// When bitmap burn-in is active the video output comes from the overlay
// filter_complex graph's labeled pad instead of the raw input stream —
// mapping both would emit two video streams into the HLS mux.
func appendStreamSelectionArgs(args []string, opts TranscodeOpts) []string {
	audioTrackIndex := opts.AudioTrackIndex
	if opts.AudioOnly {
		// Audio-only prepared media has no video stream to map.
	} else if bitmapBurnInActive(opts) {
		args = append(args, "-map", "[vout]")
	} else {
		args = append(args, "-map", "0:v:0")
	}
	if audioTrackIndex >= 0 {
		audioMap := fmt.Sprintf("0:a:%d", audioTrackIndex)
		if !opts.RequireAudioTrack {
			audioMap += "?"
		}
		args = append(args, "-map", audioMap)
	} else {
		args = append(args, "-map", "0:a:0?")
	}
	args = append(args, "-sn")
	args = append(args, "-dn")
	return args
}

// HLSOutputContainer is shared by FFmpeg argument construction and activity
// reporting so copied MPEG-2/forced-TS streams cannot be mislabeled as fMP4.
// Encoded AV1 also packages as fMP4 (see transcodeVideoUsesFMP4).
func HLSOutputContainer(opts TranscodeOpts) string {
	if videoUsesFMP4(opts) {
		return OutputContainerFMP4
	}
	return OutputContainerMPEGTS
}

// HLSCopiesAACIntoFMP4 reports whether this plan copies an AAC audio track
// into fMP4 segments, which need aac_adtstoasc.
func HLSCopiesAACIntoFMP4(opts TranscodeOpts) bool {
	return !TranscodesAudio(opts.TargetCodecAudio) &&
		HLSOutputContainer(opts) == OutputContainerFMP4 &&
		copiedAudioIsAAC(opts.CopyAudioCodec)
}

// copyVideoUsesFMP4 reports whether copied video is packaged as fragmented MP4
// rather than MPEG-TS. Shared by segment-type selection and timestamp policy
// so the two cannot disagree.
func copyVideoUsesFMP4(opts TranscodeOpts) bool {
	return strings.EqualFold(opts.TargetCodecVideo, "copy") &&
		!opts.CopyVideoMPEGTS &&
		!IsMPEG2VideoCodec(opts.SourceVideoCodec)
}

// transcodeVideoUsesFMP4 reports whether an encoded video stream must be
// packaged as fragmented MP4. AV1 has no MPEG-TS stream type: FFmpeg muxes it
// as an unregistered private stream that HLS readers cannot identify, so an
// AV1 transcode always uses fMP4. Server-encoded HEVC also requires an
// hvc1-tagged ISO-BMFF track for the negotiated MSE recipe. Every other
// encoded codec keeps the established MPEG-TS packaging.
func transcodeVideoUsesFMP4(opts TranscodeOpts) bool {
	return !strings.EqualFold(opts.TargetCodecVideo, "copy") &&
		(strings.EqualFold(opts.TargetCodecVideo, transcodeCodecAV1) ||
			strings.EqualFold(opts.TargetCodecVideo, transcodeCodecHEVC))
}

// videoUsesFMP4 is the single packaging decision shared by the muxer arguments
// and the on-disk segment extension.
func videoUsesFMP4(opts TranscodeOpts) bool {
	return copyVideoUsesFMP4(opts) || transcodeVideoUsesFMP4(opts)
}

// Negative timestamps must still be lifted. When the audio is re-encoded to
// AAC the encoder's 1024-sample priming delay places the first audio packet
// before zero, and with "disabled" the mov muxer writes that value straight
// into the first fragment's tfdt (baseMediaDecodeTime -1024). ExoPlayer/Media3
// rejects any tfdt with the sign bit set ("Top bit not zero"). Both copy-video
// and encoded HEVC use fMP4, so both need make_non_negative. It shifts every
// stream by the same minimal offset only when a timestamp is negative,
// retaining positive source timestamps on seeks. MPEG-TS has no tfdt and
// keeps the source timestamps, though a copy from the file's start still
// comes out a B-frame delay later than a seek restart does; a
// keyframe-planned session lines its runs up (copyGroupAssembler.timeline).
func appendTimestampNormalizationArgs(args []string, opts TranscodeOpts) []string {
	const negativeTSDisabled = "disabled"
	negativeTS := negativeTSDisabled
	if videoUsesFMP4(opts) {
		negativeTS = "make_non_negative"
	}
	args = append(args,
		"-copyts",
		"-avoid_negative_ts", negativeTS,
	)
	if strings.EqualFold(opts.TargetCodecVideo, "copy") {
		args = append(args, "-start_at_zero")
	}
	return args
}

// framesPerSegment is the GOP length that makes one segment an integer number
// of source frames. The historical 30 fps ceiling is used when the source rate
// is unknown, so zero-valued legacy recipes keep their old GOP.
func framesPerSegment(opts TranscodeOpts) int {
	fps := PlausibleFrameRate(opts.SourceFrameRate)
	if fps <= 0 {
		fps = 30
	}
	segmentDuration := opts.SegmentDuration
	if segmentDuration <= 0 {
		segmentDuration = defaultSegmentDuration
	}
	frames := int(math.Round(fps * float64(segmentDuration)))
	if frames < 1 {
		frames = segmentDuration
	}
	return frames
}

// appendSegmentBoundaryArgs forces keyframes on segment boundaries so each HLS
// fragment starts cleanly and can be appended independently by the player.
//
// transcodeDisablesAutorotate reports whether appendHWAccelArgs passes
// -noautorotate for opts so FFmpeg leaves coded frame dimensions untouched.
func transcodeDisablesAutorotate(opts TranscodeOpts) bool {
	if opts.softwareEncode {
		return false
	}
	switch opts.HWAccel {
	case transcodeHWQSV:
		return true
	case transcodeHWNVENC:
		return !opts.SoftwareVideoDecode && opts.nvdecHigh10 == nil
	case transcodeHWVAAPI:
		return opts.SoftwareVideoDecode && opts.gpuDecodeFailed
	default:
		return false
	}
}

// sourceNeedsScale reports whether TargetResolution may require scaling.
// With -noautorotate, a matching height still needs scaling for an odd
// width. Otherwise QSV crops down instead of rounding up like scale=-2.
// With autorotation, a display matrix can swap the dimensions before -vf,
// so only skip scaling when both dimensions match the target height.
func sourceNeedsScale(opts TranscodeOpts) bool {
	targetHeight, ok := scaleTargetHeight(opts.TargetResolution)
	if !ok {
		return false
	}
	if opts.SourceVideoHeight <= 0 || opts.SourceVideoHeight != targetHeight {
		return true
	}
	if transcodeDisablesAutorotate(opts) {
		return opts.SourceVideoWidth > 0 && opts.SourceVideoWidth%2 != 0
	}
	return opts.SourceVideoWidth <= 0 || opts.SourceVideoWidth != targetHeight
}

// sourceIsKnown8Bit reports whether the catalog recorded an 8-bit video track.
// Zero (unknown) returns false so unprobed sources keep safe 8-bit conversion.
func sourceIsKnown8Bit(opts TranscodeOpts) bool {
	return opts.SourceVideoBitDepth > 0 && opts.SourceVideoBitDepth <= 8
}

// segmentGOPFrames computes the exact GOP frame count for one HLS segment
// from SourceFrameRate * SegmentDuration, falling back to SegmentDuration * 30
// when the frame rate is unknown or implausible.
func segmentGOPFrames(opts TranscodeOpts) int {
	segDur := opts.SegmentDuration
	if segDur <= 0 {
		segDur = defaultSegmentDuration
	}
	if fps := PlausibleFrameRate(opts.SourceFrameRate); fps > 0 {
		if gop := int(math.Round(fps * float64(segDur))); gop > 0 {
			return gop
		}
	}
	return segDur * 30
}

// qsvNativeDecodeActive reports whether a QSV transcode should run the native
// zero-copy QSV decode + vpp_qsv pipeline instead of VAAPI->QSV hwmap.
// Interlaced/unprobed streams, HDR tone-mapping, subtitle burn-in, software
// decode, and codecs other than H.264 stay on the VAAPI->QSV pipeline. HEVC is
// one of them because hevc_qsv hangs Intel GPUs on some files that the same
// driver decodes through VAAPI (#6771, intel/vpl-gpu-rt#394).
const (
	transcodeCodecH265  = "h265"
	encoderPresetMedium = "medium"
)

func isAVCSource(sourceCodec string) bool {
	switch strings.ToLower(strings.TrimSpace(sourceCodec)) {
	case transcodeCodecH264, "avc", "avc1":
		return true
	default:
		return false
	}
}

func isAVCOrHEVCSource(sourceCodec string) bool {
	switch strings.ToLower(strings.TrimSpace(sourceCodec)) {
	case transcodeCodecHEVC, transcodeCodecH265, "hvc1", "hev1":
		return true
	default:
		return isAVCSource(sourceCodec)
	}
}

func qsvNativeDecodeActive(opts TranscodeOpts) bool {
	if opts.HWAccel != transcodeHWQSV || opts.SoftwareVideoDecode || opts.ToneMapMode != "" {
		return false
	}
	if opts.SubtitleBurnIn && opts.SubtitleTrackIndex >= 0 {
		return false
	}
	if !opts.SourceVideoProgressive || !isAVCSource(opts.SourceVideoCodec) {
		return false
	}
	return qsvNativeDecoderActive(opts) && qsvVPPActive(opts)
}

// FFmpeg's force_key_frames expression clock starts at the first encoded
// frame, even with -copyts. Subtracting the source seek would suppress forced
// keyframes until that much output had elapsed. Segments would then follow the
// encoder's GOP instead of the synthetic manifest's fixed-duration timeline,
// giving the same segment number different source times after a seek restart.
func appendSegmentBoundaryArgs(args []string, opts TranscodeOpts) []string {
	if opts.softwareEncode {
		opts.HWAccel = transcodeHWNone
	}
	expr := fmt.Sprintf("expr:gte(t,n_forced*%d)", opts.SegmentDuration)
	if opts.ToneMapMode != "" {
		return appendToneMapSegmentBoundaryArgs(args, opts, expr)
	}
	gop := segmentGOPFrames(opts)
	gopStr := strconv.Itoa(gop)

	switch opts.HWAccel {
	case transcodeHWNVENC:
		// Pad -g past the forced-IDR cadence so NVENC never emits a colliding
		// natural I-frame right before a forced IDR, and promote forced frames
		// to true IDRs with -forced-idr 1. Time-based -force_key_frames keeps
		// HLS segment cuts aligned to the synthetic timeline across fractional,
		// variable, and unknown frame rates.
		return append(args,
			"-force_key_frames", expr,
			"-forced-idr", "1",
			"-g", strconv.Itoa(gop+12),
			"-keyint_min", gopStr,
			"-no-scenecut", "1",
		)
	case transcodeHWQSV:
		// QSV otherwise encodes force_key_frames requests as non-IDR intra frames.
		// Promote requested keyframes to IDRs so the muxer cuts cleanly at the
		// fixed-duration VOD manifest boundaries across 24p/30p/60p sources.
		return append(args,
			"-sc_threshold", "0",
			"-force_key_frames", expr,
			"-g", gopStr,
			"-keyint_min", gopStr,
			"-forced_idr", "1",
		)
	case transcodeHWVAAPI:
		return append(args,
			"-sc_threshold", "0",
			"-force_key_frames", expr,
			"-g", gopStr,
			"-keyint_min", gopStr,
		)
	case transcodeHWVideoToolbox:
		// With B-frames (-bf 2) enabled, pad -g/-keyint_min above the forced
		// segment cadence so Apple VT does not emit a duplicate IDR 3 frames
		// before -force_key_frames.
		padded := strconv.Itoa(gop + 12)
		return append(args,
			"-sc_threshold", "0",
			"-force_key_frames", expr,
			"-g", padded,
			"-keyint_min", padded,
		)
	default:
		return append(args,
			"-sc_threshold", "0",
			"-force_key_frames", expr,
		)
	}
}

func appendToneMapSegmentBoundaryArgs(args []string, opts TranscodeOpts, expr string) []string {
	args = append(args, "-sc_threshold", "0", "-force_key_frames", expr)
	if opts.HWAccel == transcodeHWQSV || opts.HWAccel == transcodeHWVAAPI ||
		opts.HWAccel == transcodeHWNVENC || opts.HWAccel == transcodeHWVideoToolbox {
		gopSize := strconv.Itoa(segmentGOPFrames(opts))
		args = append(args, "-g", gopSize, "-keyint_min", gopSize)
	}
	// As in appendSegmentBoundaryArgs, promote forced keyframes to IDRs on QSV
	// and NVENC. Both otherwise encode them as non-IDR intra frames, which
	// FFmpeg does not flag as key packets, so the HLS muxer cuts on the GOP
	// instead of the fixed-duration grid the VOD playlist lists (#5971).
	switch opts.HWAccel {
	case transcodeHWQSV:
		args = append(args, "-forced_idr", "1")
	case transcodeHWNVENC:
		// NVENC spells the same option with a hyphen.
		args = append(args, "-forced-idr", "1")
	}
	return args
}

// appendHWAccelArgs adds hardware acceleration flags based on the HWAccel setting.
// The caller must resolve "auto" via ResolveHWAccel before calling this.
func appendHWAccelArgs(args []string, opts TranscodeOpts) []string {
	switch opts.HWAccel {
	case "qsv":
		hwDevice := PickRenderDevice(opts.HWDevice)
		if hwDevice == "" {
			slog.Warn("no GPU render device found, QSV transcode may fail")
			hwDevice = "/dev/dri/renderD128" // last-resort fallback
		}
		if qsvNativeDecodeActive(opts) {
			// Native zero-copy QSV pipeline avoids VAAPI->QSV surface duplication
			// (halving RSS and enabling universal VEBOX/SFC via vpp_qsv).
			args = append(args,
				"-init_hw_device", "qsv=qs:hw_any,child_device="+hwDevice,
				"-filter_hw_device", "qs",
				"-c:v:0", encoderH264QSV,
				"-threads:v:0", "1",
			)
			if opts.sdrCaps.qsvDecodeAhead == sdrCapYes {
				args = append(args, "-async_depth", "8")
			} else if !qsvVMEActive(opts) {
				args = append(args, "-async_depth", "2")
			}
			return append(args,
				"-hwaccel", "qsv",
				"-hwaccel_output_format", "qsv",
				"-noautorotate",
				"-extra_hw_frames", "24",
			)
		}
		// VAAPI→QSV hardware pipeline: derive QSV from VAAPI device.
		args = append(args, tonemap.QSVInitDeviceArgs(hwDevice)...)
		if opts.ToneMapMode == tonemap.ModeHardware && tonemap.IsOpenCLFilter(opts.ToneMapFilter) ||
			!opts.SoftwareVideoDecode && !opts.gpuSubtitleScaleFailed && opts.sdrCaps.qsvSubtitleScale == sdrCapYes {
			args = append(args, "-init_hw_device", "opencl=ocl@va")
		}
		args = append(args, "-filter_hw_device", "va")
		if !opts.SoftwareVideoDecode {
			args = append(args, "-hwaccel", "vaapi", "-hwaccel_output_format", "vaapi")
			// Each extra host decode thread retains a 4K surface. Leave
			// room for concurrent subtitle jobs on the A310.
			fewCaptionThreads := limitCaptionThreads(opts)
			if oneThreadToneMapDecode(opts) || oneThreadHEVCDecode(opts) || fewCaptionThreads ||
				opts.sdrCaps.qsvOneThread && !opts.gpuSubtitleScaleFailed && opts.ToneMapMode == "" {
				args = append(args, "-threads:v:0", "1")
			}
			if fewCaptionThreads {
				args = append(args, "-filter_threads", captionFilterThreads)
			}
		}
		args = append(args, "-noautorotate")
	case "vaapi":
		vaapiDevice := PickRenderDevice(opts.HWDevice)
		if vaapiDevice == "" {
			vaapiDevice = "/dev/dri/renderD128" // last-resort fallback
		}
		if opts.vulkanQueue || opts.vulkanQueueRetry {
			args = append(args, "-abort_on", "partial_hls")
		}
		if opts.ToneMapMode == tonemap.ModeHardware {
			args = append(args, tonemap.VAAPIToneMapDeviceArgs(vaapiHWDeviceAlias, vaapiDevice, opts.ToneMapFilter, opts.ToneMapSourceKind)...)
		} else {
			args = append(args, tonemap.VAAPIInitDeviceArgs(vaapiHWDeviceAlias, vaapiDevice)...)
			args = append(args, "-filter_hw_device", vaapiHWDeviceAlias)
		}
		if !opts.SoftwareVideoDecode {
			args = append(args, "-hwaccel", "vaapi", "-hwaccel_output_format", "vaapi")
			// One host thread reduces decoder buffering for film. At 60 fps it
			// delayed the first HLS segment on Radeon, so retain auto threading.
			if opts.sdrCaps.amdTextThreads {
				args = append(args, "-threads:v", "1", "-filter_threads", "4")
			} else if limitCaptionThreads(opts) {
				args = append(args, "-threads:v", "1", "-filter_threads", captionFilterThreads)
			} else if oneThreadToneMapDecode(opts) || opts.sdrCaps.amdVAAPI == sdrCapYes && opts.SourceVideoProgressive &&
				opts.SourceFrameRate > 0 && opts.SourceFrameRate <= 30 &&
				!opts.SubtitleBurnIn && isAVCOrHEVCSource(opts.SourceVideoCodec) {
				args = append(args, "-threads:v", "1")
			}
		} else if opts.gpuDecodeFailed {
			args = append(args, "-noautorotate")
		}
	case transcodeHWNVENC:
		if opts.SoftwareVideoDecode {
			// CPU decode for the automatic pipeline's mixed stage. The filter
			// graph uploads with the generic hwupload filter, which honors
			// -filter_hw_device; hwupload_cuda would always open CUDA device 0.
			// No -noautorotate: frames are decoded to system memory, so
			// FFmpeg's automatic transpose runs before the upload, as it does
			// for the libx264 path.
			args = append(args, tonemap.CUDAInitDeviceArgs(nvencFilterDeviceAlias, opts.HWDevice)...)
			return append(args, "-filter_hw_device", nvencFilterDeviceAlias)
		}
		if opts.ToneMapMode == tonemap.ModeHardware || (opts.SubtitleBurnIn && opts.SubtitleTrackIndex >= 0) {
			// Any CPU composite or conversion must upload its result back
			// to the decoder's GPU, including on a retry or a download.
			args = append(args, tonemap.CUDADecodeDeviceArgs(nvencFilterDeviceAlias, opts.HWDevice)...)
			args = append(args, "-noautorotate")
			if opts.ToneMapMode == "" {
				args = append(args, "-threads", "1")
			}
			return args
		}
		if opts.high10ProbeKey != "" {
			args = append(args, tonemap.CUDADecodeDeviceArgs(nvencFilterDeviceAlias, opts.HWDevice)...)
			return append(args, high10AutoRotateCUDA, "-abort_on", "partial_hls", "-threads", "1")
		}
		args = append(args, "-hwaccel", "cuda", "-hwaccel_output_format", "cuda")
		if opts.nvdecHigh10 != nil {
			// A later H.264 IDR can carry a different display orientation.
			args = append(args, high10AutoRotateCUDA, "-abort_on", "partial_hls")
		} else {
			args = append(args, "-noautorotate")
		}
		if hwDevice := strings.TrimSpace(opts.HWDevice); hwDevice != "" {
			args = append(args, "-hwaccel_device", hwDevice)
		}
		if opts.ToneMapMode == "" {
			args = append(args, "-threads", "1")
		}
	case transcodeHWVideoToolbox:
		// Hardware tone mapping and progressive SDR VideoToolbox keep decoded
		// frames as IOSurfaces for silo_scale_vt / scale_vt / silo_subtitles_vt.
		// Interlaced/unprobed SDR and CPU subtitle burn-in land frames in system
		// memory so CPU bwdif/subtitles apply unchanged.
		if opts.ToneMapMode == tonemap.ModeHardware && opts.SoftwareVideoDecode {
			args = append(args, "-init_hw_device", "videotoolbox=vt", "-filter_hw_device", "vt")
		} else if !opts.SoftwareVideoDecode {
			if opts.ToneMapMode == "" && videoToolboxUsesHardwareSurface(opts) {
				args = append(args,
					"-init_hw_device", "videotoolbox=vt",
					"-hwaccel", "videotoolbox",
					"-hwaccel_output_format", "videotoolbox_vld",
				)
			} else {
				args = append(args, "-hwaccel", "videotoolbox")
				if videoToolboxUsesHardwareSurface(opts) {
					args = append(args, "-hwaccel_output_format", "videotoolbox_vld")
				}
			}
		}
	}
	return args
}

// oneThreadToneMapDecode reports whether a VAAPI-decoded tone map should decode
// on one host thread. FFmpeg otherwise starts a thread per CPU, and each one
// keeps another 4K P010 surface of GPU memory without decoding any faster.
// Image-based subtitles keep the extra threads: their canvas is drawn and
// uploaded by the CPU, and one decoder thread makes FFmpeg redraw it for far
// more frames. NVENC keeps them too, since NVDEC decodes slower with one.
func oneThreadToneMapDecode(opts TranscodeOpts) bool {
	return opts.ToneMapMode == tonemap.ModeHardware && !bitmapBurnInActive(opts)
}

// oneThreadHEVCDecode reports whether a plain HEVC transcode on QSV should
// decode with one host thread. The GPU does the decoding, so more threads only
// hold more surfaces: on a UHD 770 and an Arc A310, a 4K stream used about
// twice the GPU memory and started no sooner.
func oneThreadHEVCDecode(opts TranscodeOpts) bool {
	return opts.ToneMapMode == "" && opts.SourceVideoProgressive &&
		(!opts.SubtitleBurnIn || opts.SubtitleTrackIndex < 0) &&
		isAVCOrHEVCSource(opts.SourceVideoCodec) && !isAVCSource(opts.SourceVideoCodec)
}

// captionFilterThreads is the filter thread count limitCaptionThreads selects.
const captionFilterThreads = "2"

// limitCaptionThreads reports whether text burned into a GPU-decoded picture up
// to 1080p should run on few threads. FFmpeg downloads the picture, scales it
// and draws the text on the CPU. With a filter thread per core, handing out a
// picture this small costs about as much CPU time as scaling it. 4K keeps more
// threads, which it needs to stay ahead of playback.
func limitCaptionThreads(opts TranscodeOpts) bool {
	return opts.ToneMapMode == "" && textSubtitleBurnInActive(opts) && opts.SourceVideoProgressive &&
		opts.SourceVideoHeight > 0 && opts.SourceVideoHeight <= 1080
}

// inputProbeBudget returns the -analyzeduration and -probesize for an FFmpeg
// input. Matroska and MP4 describe their tracks in the container header, so a
// tight probe avoids scanning megabytes of sparse subtitle packets before
// frame 0. MPEG transport and program streams describe a track only through
// its packets, so they keep the wide 3 s / 5 MB probe; so does wide, for
// callers that need it regardless of the container.
func inputProbeBudget(path string, wide bool) (analyzeDuration, probeSize string) {
	if wide || needsWideInputProbe(path) {
		return "3000000", "5000000"
	}
	return "500000", "500000"
}

func isHEVCSourceCodec(codec string) bool {
	switch strings.ToLower(strings.TrimSpace(codec)) {
	case transcodeCodecHEVC, transcodeCodecH265, "hvc1", "hev1":
		return true
	default:
		return false
	}
}

// softwareDecodeThreadLimit bounds FFmpeg's input decoder thread count for
// live CPU-decoded starts. On speed preset for libx264, returning 0 leaves
// FFmpeg's auto decoder threading active for maximum throughput; balanced and
// quality bound decode threads to min(10, max(4, cpus/2)) to reduce thread
// contention with the encoder pool.
func softwareDecodeThreadLimit(opts TranscodeOpts, isVideoCopy, isAudioCopy bool) int {
	if isVideoCopy {
		if !isAudioCopy {
			return 1
		}
		return 0
	}
	if !opts.SoftwareVideoDecode && isHardwareTranscodeBackend(opts.HWAccel) {
		return 0
	}
	cpus := runtime.NumCPU()
	if cpus <= 0 {
		return 0
	}
	if opts.ToneMapMode != "" {
		capThreads := 4
		if opts.ToneMapMode == tonemap.ModeSoftware {
			capThreads = 8
		} else if h, ok := scaleTargetHeight(opts.TargetResolution); ok && h > 1080 {
			capThreads = 8
		}
		return min(cpus, capThreads)
	}
	if effectiveTargetVideoCodec(opts) == transcodeCodecHEVC {
		return min(cpus, 8)
	}
	if NormalizeTranscodePreset(opts.TranscodePreset) == TranscodePresetSpeed {
		return 0
	}
	return min(cpus, min(10, max(4, cpus/2)))
}

// softwareEncodeThreadLimit bounds FFmpeg's software encoder and filter thread
// pool on high-core servers while preserving throughput on multi-core hosts:
// speed caps at 20, balanced/quality cap at 16, targeting 75% of logical CPUs
// with a floor of 8 (clamped to NumCPU). HDR tone-map encodes retain their
// dedicated caps (16 software tone-map, 12 >1080p, 8 otherwise).
func softwareEncodeThreadLimit(opts TranscodeOpts) int {
	cpus := runtime.NumCPU()
	if cpus <= 0 {
		return 0
	}
	if opts.ToneMapMode != "" {
		capThreads := 8
		if opts.ToneMapMode == tonemap.ModeSoftware {
			capThreads = 16
		} else if h, ok := scaleTargetHeight(opts.TargetResolution); ok && h > 1080 {
			capThreads = 12
		}
		return min(cpus, capThreads)
	}
	capMax := 16
	if NormalizeTranscodePreset(opts.TranscodePreset) == TranscodePresetSpeed {
		capMax = 20
	}
	return min(cpus, min(capMax, max(8, cpus*3/4)))
}

// restartX264Params and fastStartX264Params preserve the dedicated x264
// lookahead split used by HDR tone-map software encodes.
const (
	restartX264Params   = "mbtree=1:rc-lookahead=10"
	fastStartX264Params = "sync-lookahead=0:rc-lookahead=0"
)

func toneMapVideoPreset(opts TranscodeOpts, hwAccel string) string {
	isHEVC := strings.EqualFold(opts.TargetCodecVideo, transcodeCodecHEVC)
	if opts.preparedFileEncode {
		if hwAccel != transcodeHWQSV && isHEVC {
			return "fast"
		}
		return encoderPresetMedium
	}
	if hwAccel == transcodeHWQSV {
		return "veryfast"
	}
	if opts.FastStart {
		return "superfast"
	}
	return "veryfast"
}

func appendToneMapCappedVBRArgs(args []string, capKbps int) []string {
	return append(args,
		"-b:v", fmt.Sprintf("%dk", capKbps*9/10),
		"-maxrate", fmt.Sprintf("%dk", capKbps),
		"-bufsize", fmt.Sprintf("%dk", capKbps*2))
}

func appendToneMapVideoToolboxRateControl(args []string, opts TranscodeOpts) []string {
	bitrateKbps := videoToolboxTargetBitrateKbps(opts)
	return append(args,
		"-b:v", fmt.Sprintf("%dk", bitrateKbps),
		"-maxrate", fmt.Sprintf("%dk", bitrateKbps),
		"-bufsize", fmt.Sprintf("%dk", bitrateKbps*2),
	)
}

// qsvUHDToneMap checks the QSV input and output bounds. Smaller rungs
// still need the full visible picture before OpenCL scales it.
func qsvUHDToneMap(opts TranscodeOpts) bool {
	height, _ := scaleTargetHeight(opts.TargetResolution)
	cropped := opts.SourceVideoHeight >= 1440 && opts.SourceVideoHeight < 2160 && opts.SourceVideoHeight%2 == 0 &&
		opts.ToneMapSourceKind == tonemap.SourcePQ && sourceIsHEVCMain10(opts)
	return opts.HWAccel == transcodeHWQSV && opts.ToneMapMode == tonemap.ModeHardware &&
		opts.ToneMapFilter == tonemap.HardwareFilterSiloOpenCL && !tonemap.IsSDRSource(opts.ToneMapSourceKind) &&
		!opts.SoftwareVideoDecode && !opts.gpuDecodeFailed && !opts.softwareEncode && !opts.preparedFileEncode &&
		opts.SourceVideoProgressive && opts.SourceVideoWidth == 3840 && (opts.SourceVideoHeight == 2160 || cropped) &&
		opts.TargetBitrateKbps > 0 && (height > 0 && height <= opts.SourceVideoHeight || opts.TargetResolution == "")
}

// Only native HEVC output uses the deeper queue and optional GPU text.
func qsvFullSizeHDR(opts TranscodeOpts) bool {
	return qsvUHDToneMap(opts) && normalizeCodecV3(opts.TargetCodecVideo) == transcodeCodecHEVC && !sourceNeedsScale(opts)
}

func appendToneMapHWVideoArgs(args []string, opts TranscodeOpts, codec string, hasBitrateCap bool) ([]string, bool) {
	preset := toneMapVideoPreset(opts, opts.HWAccel)
	switch {
	case opts.HWAccel == transcodeHWQSV && codec == transcodeCodecH264:
		args = append(args, "-c:v", "h264_qsv", "-preset", preset)
		if hasBitrateCap {
			return appendToneMapCappedVBRArgs(args, opts.TargetBitrateKbps), true
		}
		return append(args, "-global_quality", "23"), true
	case opts.HWAccel == transcodeHWQSV && codec == transcodeCodecHEVC:
		args = append(args, "-c:v", "hevc_qsv", "-preset", preset)
		if !opts.preparedFileEncode {
			depth := "1"
			// At 4K the next tone map can overlap a long HEVC encode.
			// Keep one frame in flight for smaller live outputs.
			if qsvFullSizeHDR(opts) && (!opts.SubtitleBurnIn || qsvGPUTextSubtitleActive(opts)) && hwDeviceActiveCount(opts.HWDevice) <= 1 {
				depth = "2"
			}
			args = append(args, "-async_depth", depth, "-bf", "0")
		}
		if hasBitrateCap {
			return appendToneMapCappedVBRArgs(args, opts.TargetBitrateKbps), true
		}
		return append(args, "-global_quality", "28"), true
	case opts.HWAccel == transcodeHWVAAPI && (codec == transcodeCodecH264 || codec == transcodeCodecHEVC):
		enc, qp := encoderH264VAAPI, "23"
		if codec == transcodeCodecHEVC {
			enc, qp = hevcVAAPIEncoderV3, "28"
		}
		args = append(args, "-c:v", enc)
		if hasBitrateCap {
			return appendToneMapCappedVBRArgs(appendVAAPIRateControl(args, opts), opts.TargetBitrateKbps), true
		}
		return append(args, "-qp", qp), true
	case opts.HWAccel == transcodeHWNVENC && (codec == transcodeCodecH264 || codec == transcodeCodecHEVC):
		enc, cq := encoderH264NVENC, "23"
		if codec == transcodeCodecHEVC {
			enc, cq = "hevc_nvenc", "28"
		}
		args = append(args, "-c:v", enc, "-rc:v", "vbr")
		if !opts.preparedFileEncode {
			args = append(args, "-preset", "p2", "-rc-lookahead", "0")
		}
		if hasBitrateCap {
			return appendToneMapCappedVBRArgs(args, opts.TargetBitrateKbps), true
		}
		return append(args, "-cq:v", cq, "-b:v", "0"), true
	case opts.HWAccel == transcodeHWVideoToolbox && codec == transcodeCodecH264:
		args = append(args, "-c:v", "h264_videotoolbox")
		if !videoToolboxUsesHardwareSurface(opts) {
			args = append(args, "-pix_fmt", pixelFormatYUV420P)
		}
		return appendToneMapVideoToolboxRateControl(append(args, "-profile:v", "high"), opts), true
	case opts.HWAccel == transcodeHWVideoToolbox && codec == transcodeCodecHEVC:
		args = append(args, "-c:v", "hevc_videotoolbox")
		if !videoToolboxUsesHardwareSurface(opts) {
			args = append(args, "-pix_fmt", pixelFormatYUV420P, "-profile:v", hevcMainProfileV3)
		} else if opts.ToneMapMode != tonemap.ModeHardware {
			args = append(args, "-profile:v", hevcMainProfileV3)
		}
		return appendToneMapVideoToolboxRateControl(args, opts), true
	default:
		return args, false
	}
}

// Frame workers avoid synchronizing slices on every picture.
// For 24 fps PQ movies, trellis quantization preserves fine detail at the
// highest 720p bitrate. Keep slices at lower rates to protect motion.
func hdrFrameX264Params(opts TranscodeOpts, codec string, threads int) string {
	if !opts.FastStart || codec != transcodeCodecH264 || threads < 8 ||
		opts.ToneMapMode != tonemap.ModeSoftware || opts.ToneMapFilter != tonemap.SoftwareFilterSilo ||
		!opts.SourceVideoProgressive || opts.SubtitleBurnIn || opts.SourceVideoHeight != 2160 {
		return ""
	}
	height, ok := scaleTargetHeight(opts.TargetResolution)
	if !ok || height != 720 {
		return ""
	}
	const frames = fastStartX264Params + ":sliced-threads=0"
	if opts.SourceFrameRate >= 50 && opts.SourceFrameRate <= 60 &&
		opts.TargetBitrateKbps >= 2000 && opts.TargetBitrateKbps <= 4000 &&
		(opts.ToneMapSourceKind == tonemap.SourcePQ || opts.ToneMapSourceKind == tonemap.SourceHLG) {
		return frames
	}
	if opts.TargetBitrateKbps == 4000 && opts.SegmentDuration == defaultSegmentDuration &&
		opts.SourceFrameRate >= 23.976 && opts.SourceFrameRate <= 24 &&
		opts.ToneMapSourceKind == tonemap.SourcePQ && opts.SourceVideoWidth == 3840 && sourceIsHEVCMain10(opts) {
		return frames + ":trellis=1"
	}
	return ""
}

func appendToneMapCPUCodecArgs(args []string, opts TranscodeOpts, codec, preset string) []string {
	threads := 0
	fastParams := fastStartX264Params + ":sliced-threads=1"
	if !opts.preparedFileEncode {
		threads = softwareEncodeThreadLimit(opts)
		if frames := hdrFrameX264Params(opts, codec, threads); frames != "" {
			args = append(args, "-threads", "4", "-filter_threads", "8")
			fastParams = frames
		} else {
			args = appendCPUEncodeThreadArgs(args, opts, codec, threads)
		}
	}
	if codec == transcodeCodecHEVC {
		args = append(args, "-c:v", "libx265", "-preset", preset, "-crf", "28", "-pix_fmt", pixelFormatYUV420P)
		if opts.preparedFileEncode {
			return args
		}
		// With an open GOP, x265 can mark a scene cut as a keyframe and
		// emit a plain I picture at the forced HLS boundary instead.
		params := fmt.Sprintf("scenecut=0:open-gop=0:pools=%d:frame-threads=%d", threads, min(threads, 4))
		if opts.FastStart {
			params += ":rc-lookahead=5"
		}
		return append(args, "-x265-params", params)
	}
	args = append(args, "-c:v", "libx264", "-preset", preset, "-crf", "23",
		"-pix_fmt", pixelFormatYUV420P, "-profile:v", "high")
	if opts.preparedFileEncode {
		return args
	}
	x264Params := restartX264Params
	if opts.FastStart {
		x264Params = fastParams
	}
	return append(args, "-x264-params", x264Params)
}

func appendToneMapVideoArgs(args []string, opts TranscodeOpts, codec string, hasBitrateCap bool) []string {
	if hwArgs, handled := appendToneMapHWVideoArgs(args, opts, codec, hasBitrateCap); handled {
		return hwArgs
	}
	preset := toneMapVideoPreset(opts, opts.HWAccel)
	args = appendToneMapCPUCodecArgs(args, opts, codec, preset)
	if hasBitrateCap {
		args = append(args,
			"-maxrate", fmt.Sprintf("%dk", opts.TargetBitrateKbps),
			"-bufsize", fmt.Sprintf("%dk", opts.TargetBitrateKbps*2))
	}
	return args
}

// appendVideoArgs adds video codec arguments.
func appendVideoArgs(args []string, opts TranscodeOpts) []string {
	if opts.softwareEncode {
		opts.HWAccel = transcodeHWNone
	}
	codec := effectiveTargetVideoCodec(opts)
	if codec == codecCopyV3 {
		return append(args, "-c:v", "copy")
	}

	hasBitrateCap := opts.TargetBitrateKbps > 0
	if opts.ToneMapMode != "" {
		args = appendToneMapVideoArgs(args, opts, codec, hasBitrateCap)
		args = append(args,
			"-color_range", "tv",
			"-color_primaries", "bt709",
			"-color_trc", "bt709",
		)
		// FFmpeg treats -colorspace as a requested pixel conversion for VAAPI,
		// QSV, and CUDA frames. VideoToolbox has already downloaded an NV12
		// software frame here and needs the explicit matrix because its encoder
		// otherwise preserves the source BT.2020 matrix in the H.264 stream.
		if opts.ToneMapMode == tonemap.ModeSoftware || opts.HWAccel == transcodeHWVideoToolbox || opts.softwareEncode {
			args = append(args, "-colorspace", "bt709")
		}
		return args
	}

	preset := NormalizeTranscodePreset(opts.TranscodePreset)

	switch {
	case opts.HWAccel == transcodeHWQSV && codec == transcodeCodecH264:
		args = appendQSVH264VideoArgs(args, opts, preset, hasBitrateCap)
	case opts.HWAccel == transcodeHWQSV && codec == transcodeCodecHEVC:
		args = appendQSVHEVCVideoArgs(args, opts, preset, hasBitrateCap)
	case opts.HWAccel == transcodeHWVAAPI && codec == transcodeCodecH264:
		args = appendVAAPIVideoArgs(args, opts, preset, false, hasBitrateCap)
	case opts.HWAccel == transcodeHWVAAPI && codec == transcodeCodecHEVC:
		args = appendVAAPIVideoArgs(args, opts, preset, true, hasBitrateCap)
	case opts.HWAccel == transcodeHWNVENC && codec == transcodeCodecH264:
		args = appendNVENCH264VideoArgs(args, opts, preset, hasBitrateCap)
	case opts.HWAccel == transcodeHWNVENC && codec == transcodeCodecHEVC:
		args = appendNVENCHEVCVideoArgs(args, opts, preset, hasBitrateCap)
	case opts.HWAccel == transcodeHWVideoToolbox && codec == transcodeCodecH264:
		// 8-bit output for browser MSE compatibility (mirrors the libx264
		// path); VideoToolbox has no 10-bit H.264 encode. Hardware surface
		// paths already hand IOSurfaces directly to VideoToolbox.
		args = append(args, "-c:v", "h264_videotoolbox")
		if !videoToolboxUsesHardwareSurface(opts) {
			args = append(args, "-pix_fmt", "yuv420p")
		}
		args = append(args, "-profile:v", "high")
		args = appendVideoToolboxRateControl(args, opts)
	case opts.HWAccel == transcodeHWVideoToolbox && codec == transcodeCodecHEVC:
		// HLS HEVC delivery promises Main 8-bit SDR output. Hardware surface
		// paths omit -pix_fmt yuv420p so IOSurfaces stay zero-copy.
		args = append(args, "-c:v", "hevc_videotoolbox")
		if !videoToolboxUsesHardwareSurface(opts) {
			args = append(args, "-pix_fmt", pixelFormatYUV420P, "-profile:v", hevcMainProfileV3)
		} else if opts.ToneMapMode != tonemap.ModeHardware {
			args = append(args, "-profile:v", hevcMainProfileV3)
		}
		args = appendVideoToolboxRateControl(args, opts)
	default:
		args = appendCPUVideoArgs(args, opts, codec, preset, hasBitrateCap)
	}

	return args
}

func appendQSVH264VideoArgs(args []string, opts TranscodeOpts, preset string, hasBitrateCap bool) []string {
	if opts.preparedFileEncode {
		args = append(args, "-c:v", "h264_qsv", "-preset", encoderPresetMedium)
		if hasBitrateCap {
			return appendCappedVBRArgs(args, opts.TargetBitrateKbps)
		}
		return append(args, "-global_quality", "23")
	}
	if qsvVMEActive(opts) {
		return appendQSVH264VMEVideoArgs(args, opts, preset, hasBitrateCap)
	}
	// Arc dGPU / VDENC-only QSV path.
	qsvPreset := encoderPresetMedium
	switch preset {
	case TranscodePresetSpeed:
		qsvPreset = "veryfast"
	case TranscodePresetQuality:
		qsvPreset = "slower"
	}
	args = append(args, "-c:v", "h264_qsv", "-profile:v", "high", "-preset", qsvPreset, "-async_depth", "2", "-bf", "3", "-mbbrc", "1")
	if hasBitrateCap {
		return appendQSVVBRArgs(args, opts.TargetBitrateKbps)
	}
	return append(args, "-global_quality", "23")
}

func appendQSVH264VMEVideoArgs(args []string, opts TranscodeOpts, preset string, hasBitrateCap bool) []string {
	if preset == TranscodePresetSpeed && intelLowPowerActive(opts) {
		args = append(args, "-c:v", "h264_qsv", "-profile:v", "high", "-low_power", "1", "-preset", encoderPresetMedium, "-mbbrc", "1")
		if hasBitrateCap {
			return appendQSVVBRArgs(args, opts.TargetBitrateKbps)
		}
		return append(args, "-global_quality", "23")
	}
	qsvPreset := "faster"
	switch preset {
	case TranscodePresetSpeed:
		// Broadwell (Gen8) and other VME-only GPUs without H.264 VDENC stay on
		// VME with the fastest preset instead of forcing -low_power 1.
		qsvPreset = "veryfast"
	case TranscodePresetQuality:
		qsvPreset = "veryslow"
	}
	args = append(args, "-c:v", "h264_qsv", "-profile:v", "high", "-low_power", "0", "-preset", qsvPreset, "-mbbrc", "1")
	if hasBitrateCap {
		return appendCappedVBRArgs(args, opts.TargetBitrateKbps)
	}
	return append(args, "-global_quality", "23")
}

func appendQSVHEVCVideoArgs(args []string, opts TranscodeOpts, preset string, hasBitrateCap bool) []string {
	if opts.preparedFileEncode {
		args = append(args, "-c:v", "hevc_qsv", "-preset", encoderPresetMedium)
		if hasBitrateCap {
			return appendCappedVBRArgs(args, opts.TargetBitrateKbps)
		}
		return append(args, "-global_quality", "28")
	}
	vme := qsvVMEActive(opts)
	qsvPreset := encoderPresetMedium
	switch preset {
	case TranscodePresetSpeed:
		if !vme {
			qsvPreset = "veryfast"
		}
	case TranscodePresetQuality:
		if vme {
			qsvPreset = "veryslow"
		} else {
			qsvPreset = "slower"
		}
	}
	args = append(args, "-c:v", "hevc_qsv", "-profile:v", hevcMainProfileV3)
	if intelLowPowerActive(opts) {
		args = append(args, "-low_power", "1")
	}
	args = append(args, "-preset", qsvPreset)
	if !vme {
		args = append(args, "-async_depth", "2")
	}
	args = append(args, "-mbbrc", "1", "-extbrc", "1", "-gpb", "0")
	if hasBitrateCap {
		return appendQSVVBRArgs(args, opts.TargetBitrateKbps)
	}
	return append(args, "-global_quality", "28")
}

func appendVAAPIVideoArgs(args []string, opts TranscodeOpts, preset string, isHEVC, hasBitrateCap bool) []string {
	encoder, profile, qp := encoderH264VAAPI, "high", "23"
	if isHEVC {
		encoder, profile, qp = "hevc_vaapi", hevcMainProfileV3, "28"
	}
	args = append(args, "-c:v", encoder)
	if !opts.preparedFileEncode {
		args = append(args, "-profile:v", profile)
		args = appendVAAPILivePresetArgs(args, opts, preset, isHEVC)
	}
	if hasBitrateCap {
		// An explicit -qp selects CQP, which ignores -maxrate entirely.
		return appendCappedVBRArgs(appendVAAPIRateControl(args, opts), opts.TargetBitrateKbps)
	}
	return append(args, "-qp", qp)
}

func appendVAAPILivePresetArgs(args []string, opts TranscodeOpts, preset string, isHEVC bool) []string {
	if opts.sdrCaps.amdVAAPI == sdrCapYes && !isHEVC && opts.TargetBitrateKbps > 0 {
		// Mesa encodes the preset in bits 1–2, pre-encoding in bit 3,
		// and the custom setting flag in bit 0. Level 1 enables adaptive
		// quantization and lost detail on Radeon. Keep Balanced unchanged.
		switch preset {
		case TranscodePresetSpeed:
			return append(args, "-quality", "3", "-bf", "0")
		case TranscodePresetQuality:
			return append(args, "-quality", "13")
		}
	}
	if !qsvVMEActive(opts) {
		switch preset {
		case TranscodePresetSpeed:
			return append(args, "-quality", "7")
		case TranscodePresetQuality:
			return append(args, "-quality", "1")
		default:
			return append(args, "-quality", "4")
		}
	}
	switch preset {
	case TranscodePresetSpeed:
		if intelLowPowerActive(opts) {
			args = append(args, "-low_power", "1")
		} else {
			if !isHEVC {
				args = append(args, "-low_power", "0")
			}
			args = append(args, "-quality", "7")
		}
		if !isHEVC {
			args = append(args, "-bf", "0")
		}
		return args
	case TranscodePresetQuality:
		if !isHEVC {
			args = append(args, "-low_power", "0")
		}
		return append(args, "-quality", "1")
	default:
		if !isHEVC {
			args = append(args, "-low_power", "0")
		}
		return args
	}
}

func appendNVENCH264VideoArgs(args []string, opts TranscodeOpts, preset string, hasBitrateCap bool) []string {
	if opts.preparedFileEncode {
		args = append(args, "-c:v", "h264_nvenc", "-rc:v", "vbr")
		if hasBitrateCap {
			return appendCappedVBRArgs(args, opts.TargetBitrateKbps)
		}
		return append(args, "-cq:v", "23", "-b:v", "0")
	}
	args = append(args, "-c:v", "h264_nvenc", "-rc:v", "vbr", "-profile:v", "high")
	cq := "24"
	switch preset {
	case TranscodePresetSpeed:
		args = append(args, "-preset", "p1")
		cq = "25"
	case TranscodePresetQuality:
		args = append(args, "-preset", "p7", "-bf", "4")
		if nvencH264TFActive(opts) {
			args = append(args, "-tf_level", "4")
		}
	default:
		args = append(args, "-preset", "p3")
	}
	args = append(args, "-cq:v", cq, "-b:v", "0")
	if hasBitrateCap {
		args = append(args,
			"-maxrate", fmt.Sprintf("%dk", opts.TargetBitrateKbps),
			"-bufsize", fmt.Sprintf("%dk", opts.TargetBitrateKbps*2),
		)
	}
	return args
}

func appendNVENCHEVCVideoArgs(args []string, opts TranscodeOpts, preset string, hasBitrateCap bool) []string {
	if opts.preparedFileEncode {
		args = append(args, "-c:v", "hevc_nvenc", "-rc:v", "vbr")
		if hasBitrateCap {
			return appendCappedVBRArgs(args, opts.TargetBitrateKbps)
		}
		return append(args, "-cq:v", "28", "-b:v", "0")
	}
	args = append(args, "-c:v", "hevc_nvenc", "-rc:v", "vbr", "-profile:v", hevcMainProfileV3)
	cq := "24"
	switch preset {
	case TranscodePresetSpeed:
		args = append(args, "-preset", "p1")
		cq = "25"
	case TranscodePresetQuality:
		if nvencHEVCQualityTFActive(opts) {
			args = append(args, "-preset", "p7", "-tune", "hq", "-multipass", "qres", "-rc-lookahead", "20", "-lookahead_level", "3", "-bf", "4", "-tf_level", "4")
		} else {
			// Omit -bf in the conservative fallback: Pascal/Volta GPUs support
			// hevc_nvenc with 0 HEVC B-frames and fail init if -bf > 0 is passed.
			args = append(args, "-preset", "p5", "-multipass", "qres", "-rc-lookahead", "20")
		}
	default:
		args = append(args, "-preset", "p4")
		if nvencHEVCSplitEncodeActive(opts) {
			args = append(args, "-split_encode_mode", "2")
		}
	}
	args = append(args, "-cq:v", cq, "-b:v", "0")
	if hasBitrateCap {
		args = append(args,
			"-maxrate", fmt.Sprintf("%dk", opts.TargetBitrateKbps),
			"-bufsize", fmt.Sprintf("%dk", opts.TargetBitrateKbps*2),
		)
	}
	return args
}

func appendCPUVideoArgs(args []string, opts TranscodeOpts, codec, preset string, hasBitrateCap bool) []string {
	// CPU encoding — force yuv420p for 8-bit MSE compatibility.
	encThreads := 0
	if !opts.preparedFileEncode {
		encThreads = softwareEncodeThreadLimit(opts)
		args = appendCPUEncodeThreadArgs(args, opts, codec, encThreads)
	}
	if codec == transcodeCodecHEVC {
		args = appendCPUHEVCVideoArgs(args, opts, preset, encThreads)
	} else {
		args = appendCPUH264VideoArgs(args, opts, preset)
	}
	if hasBitrateCap {
		args = append(args,
			"-maxrate", fmt.Sprintf("%dk", opts.TargetBitrateKbps),
			"-bufsize", fmt.Sprintf("%dk", opts.TargetBitrateKbps*2),
		)
	}
	return args
}

func appendCPUEncodeThreadArgs(args []string, opts TranscodeOpts, codec string, encThreads int) []string {
	if encThreads <= 0 {
		return args
	}
	ts := strconv.Itoa(encThreads)
	// Never pass output -threads to libx265: FFmpeg's libx265.c maps it
	// to frameNumThreads instead of WPP thread pools.
	if codec != transcodeCodecHEVC {
		args = append(args, "-threads", ts)
	}
	if opts.ToneMapMode == tonemap.ModeSoftware {
		args = append(args, "-filter_threads", ts)
	}
	return args
}

func appendCPUHEVCVideoArgs(args []string, opts TranscodeOpts, preset string, encThreads int) []string {
	if opts.preparedFileEncode {
		// Software HEVC at "medium" takes hours for a 4K film; "fast" keeps
		// download preparation practical while still beating veryfast.
		return append(args, "-c:v", "libx265", "-preset", "fast", "-crf", "28", "-pix_fmt", "yuv420p")
	}
	crf, lookahead := "23", 15
	switch preset {
	case TranscodePresetSpeed:
		crf, lookahead = "24", 10
	case TranscodePresetQuality:
		crf, lookahead = "22", 20
	}
	pools := max(1, encThreads)
	asmParam := ""
	if runtime.GOARCH == "amd64" {
		asmParam = "asm=avx512:"
	}
	keyintParam := ""
	if opts.SourceFrameRate > 0 && opts.SourceFrameRate <= 240 {
		gop := segmentGOPFrames(opts)
		keyintParam = fmt.Sprintf("keyint=%d:min-keyint=%d:", gop, gop)
	}
	x265Params := fmt.Sprintf(
		"%sscenecut=0:open-gop=0:info=0:pools=%d:frame-threads=4:%src-lookahead=%d:bframes=4:aq-mode=2:rskip=2:rskip-edge-threshold=2:sao=0:strong-intra-smoothing=0:subme=3:merange=25:ctu=32:max-tu-size=32",
		keyintParam, pools, asmParam, lookahead,
	)
	return append(args, "-c:v", "libx265", "-preset", "veryfast", "-crf", crf, "-pix_fmt", "yuv420p", "-x265-params", x265Params)
}

func appendCPUH264VideoArgs(args []string, opts TranscodeOpts, preset string) []string {
	if opts.preparedFileEncode {
		return append(args, "-c:v", "libx264", "-preset", encoderPresetMedium, "-crf", "23", "-pix_fmt", "yuv420p", "-profile:v", "high")
	}
	x264Preset, crf, lookahead := "faster", "22", 15
	switch preset {
	case TranscodePresetSpeed:
		x264Preset, crf, lookahead = "superfast", "23", 10
	case TranscodePresetQuality:
		x264Preset, crf, lookahead = encoderPresetMedium, "21", 25
	}
	x264Params := fmt.Sprintf("open-gop=0:mbtree=1:rc-lookahead=%d:trellis=1:aq-mode=2:aq-strength=0.8:deblock=-1,-1", lookahead)
	return append(args,
		"-c:v", "libx264",
		"-preset", x264Preset,
		"-crf", crf,
		"-pix_fmt", "yuv420p",
		"-profile:v", "high",
		"-x264-params", x264Params,
	)
}

// appendVAAPIRateControl forces the capped mode resolveVAAPIRateControl
// found on the device; FFmpeg's automatic mode could pick AVBR, which does
// not honor -maxrate.
func appendVAAPIRateControl(args []string, opts TranscodeOpts) []string {
	if opts.vaapiRateControl != "" {
		return append(args, "-rc_mode", opts.vaapiRateControl)
	}
	return args
}

// appendCappedVBRArgs applies the full 1.0x target bitrate ceiling for
// hardware encoders (VAAPI, QSV VME CBR-HRD, and prepared downloads).
func appendCappedVBRArgs(args []string, capKbps int) []string {
	return append(args,
		"-b:v", fmt.Sprintf("%dk", capKbps),
		"-maxrate", fmt.Sprintf("%dk", capKbps),
		"-bufsize", fmt.Sprintf("%dk", capKbps*2))
}

// appendQSVVBRArgs keeps QSV in VBR (rather than CBR padding) at full 1.0x
// target bitrate by setting maxrate to B*1000+1 bps.
func appendQSVVBRArgs(args []string, capKbps int) []string {
	return append(args,
		"-b:v", fmt.Sprintf("%dk", capKbps),
		"-maxrate", strconv.Itoa(capKbps*1000+1),
		"-bufsize", fmt.Sprintf("%dk", capKbps*2))
}

func videoToolboxTargetBitrateKbps(opts TranscodeOpts) int {
	bitrateKbps := opts.TargetBitrateKbps
	if bitrateKbps <= 0 {
		bitrateKbps = map[string]int{
			transcodeResolution480p:  1_500,
			transcodeResolution720p:  2_000,
			transcodeResolution1080p: 6_000,
			transcodeResolution2160p: 20_000,
		}[opts.TargetResolution]
		if bitrateKbps == 0 {
			bitrateKbps = 6_000
		}
	}
	return bitrateKbps
}

func appendVideoToolboxRateControl(args []string, opts TranscodeOpts) []string {
	bitrateKbps := videoToolboxTargetBitrateKbps(opts)
	if opts.preparedFileEncode {
		return append(args,
			"-b:v", fmt.Sprintf("%dk", bitrateKbps),
			"-maxrate", fmt.Sprintf("%dk", bitrateKbps),
			"-bufsize", fmt.Sprintf("%dk", bitrateKbps*2),
		)
	}
	preset := NormalizeTranscodePreset(opts.TranscodePreset)
	if vtVBRActive(opts) {
		switch preset {
		case TranscodePresetSpeed:
			return append(args,
				"-b:v", fmt.Sprintf("%dk", bitrateKbps),
				"-vbr", "1",
				"-maxrate", fmt.Sprintf("%dk", bitrateKbps),
				"-vbv_buf_dur", "2.0",
				"-prio_speed", "1",
				"-bf", "2",
				"-spatial_aq", "0",
			)
		case TranscodePresetQuality:
			return append(args,
				"-b:v", fmt.Sprintf("%dk", bitrateKbps),
				"-vbr", "1",
				"-maxrate", fmt.Sprintf("%dk", bitrateKbps),
				"-vbv_buf_dur", "4.0",
				"-prio_speed", "0",
				"-bf", "2",
				"-lookahead", "16",
				"-spatial_aq", "0",
			)
		default:
			return append(args,
				"-b:v", fmt.Sprintf("%dk", bitrateKbps),
				"-vbr", "1",
				"-maxrate", fmt.Sprintf("%dk", bitrateKbps),
				"-vbv_buf_dur", "2.5",
				"-prio_speed", "0",
				"-bf", "2",
				"-lookahead", "4",
				"-spatial_aq", "0",
			)
		}
	}
	// Fallback on silo4 / stock FFmpeg without -vbr/-lookahead: omit -spatial_aq
	// (unavailable on FFmpeg 7.1.x). When the request asked for an explicit
	// bitrate cap (TargetBitrateKbps > 0), retain -maxrate/-bufsize so ABR
	// cannot bank idle scenes and burst 7x over the cap; uncapped defaults omit
	// -maxrate to avoid Apple VT's 0.70x legacy DataRateLimits starvation.
	args = append(args, "-b:v", fmt.Sprintf("%dk", bitrateKbps))
	if opts.TargetBitrateKbps > 0 {
		args = append(args,
			"-maxrate", fmt.Sprintf("%dk", bitrateKbps),
			"-bufsize", fmt.Sprintf("%dk", bitrateKbps*2),
		)
	} else {
		args = append(args, "-qmin", "-1", "-qmax", "-1")
	}
	if preset == TranscodePresetSpeed {
		args = append(args, "-prio_speed", "1")
	}
	return append(args, "-bf", "2")
}

// appendVideoFilterArgs appends the -vf selection for an encoding (non-copy)
// video stream: the subtitle burn-in chain (which includes scaling and hw
// download/upload for QSV/VAAPI) or the hwaccel-appropriate standalone scale
// filter. The ONE home of this decision — the HLS builder and the single-file
// prepare builder must always produce identical filter chains (a fix landing
// in only one of them silently ships wrong cached artifacts).
func appendVideoFilterArgs(args []string, opts TranscodeOpts) []string {
	start := len(args)
	if opts.ToneMapMode != "" {
		return pinNVENCOutputSize(appendToneMapFilterArgs(args, opts), start, opts)
	}
	switch {
	case bitmapBurnInActive(opts):
		args = appendBitmapSubtitleBurnInArgs(args, opts)
	case opts.SubtitleBurnIn && opts.SubtitleTrackIndex >= 0:
		args = appendSubtitleBurnInArgs(args, opts)
	case opts.HWAccel == "qsv" && opts.SoftwareVideoDecode:
		args = append(args, "-vf", qsvSoftwareDecodeFilter(opts.TargetResolution))
	case opts.HWAccel == "vaapi" && opts.SoftwareVideoDecode:
		args = append(args, "-vf", vaapiSoftwareDecodeFilter(opts.TargetResolution))
	case opts.HWAccel == transcodeHWNVENC && opts.SoftwareVideoDecode:
		return append(args, "-vf", "format=nv12,hwupload,"+nvencSDRScaleFilter(opts, false))
	case opts.HWAccel == "qsv":
		if qsvNativeDecodeActive(opts) {
			if vf := qsvNativeSDRFilter(opts); vf != "" {
				return append(args, "-vf", vf)
			}
			return args
		}
		return append(args, "-vf", qsvVAAPISDRScaleFilter(opts))
	case opts.HWAccel == "vaapi":
		return append(args, "-vf", vaapiSDRScaleFilter(opts))
	case opts.HWAccel == transcodeHWNVENC:
		if vf := nvencSDRScaleFilter(opts, true); vf != "" {
			return append(args, "-vf", vf)
		}
		return args
	case opts.HWAccel == transcodeHWVideoToolbox && videoToolboxUsesHardwareSurface(opts):
		if vf := vtSDRScaleFilter(opts); vf != "" {
			return append(args, "-vf", vf)
		}
		return args
	default:
		if vf := cpuSDRScaleFilter(opts); vf != "" {
			return append(args, "-vf", vf)
		}
	}
	return pinNVENCOutputSize(appendSDRDeinterlaceFilter(args, start, opts), start, opts)
}

func formatNVENCSDRScale(useSilo bool, dims string) string {
	if useSilo {
		if dims == "" {
			return siloScaleCUDAFilterName + "=algo=lanczos:format=nv12"
		}
		return fmt.Sprintf("%s=%s:algo=lanczos:format=nv12", siloScaleCUDAFilterName, dims)
	}
	if dims == "" {
		return "scale_cuda=format=nv12"
	}
	return fmt.Sprintf("scale_cuda=%s:interp_algo=lanczos:format=nv12", dims)
}

func nvencSDRScaleFilter(opts TranscodeOpts, allowPin bool) string {
	useSilo := siloScaleCUDAActive(opts)
	if allowPin {
		if width, height, pinned := nvencOutputSize(opts); pinned {
			return formatNVENCSDRScale(useSilo, fmt.Sprintf("w=%d:h=%d", width, height))
		}
		if opts.SourceVideoProgressive && sourceIsKnown8Bit(opts) && !sourceNeedsScale(opts) {
			return ""
		}
	}
	if sourceNeedsScale(opts) {
		if height, ok := scaleTargetHeight(opts.TargetResolution); ok {
			return formatNVENCSDRScale(useSilo, fmt.Sprintf("w=-2:h=%d", height))
		}
	}
	return formatNVENCSDRScale(useSilo, "")
}

func qsvNativeSDRFilter(opts TranscodeOpts) string {
	needsScale := sourceNeedsScale(opts)
	known8Bit := sourceIsKnown8Bit(opts)
	if !needsScale && known8Bit {
		return ""
	}
	parts := make([]string, 0, 4)
	if needsScale {
		if height, ok := scaleTargetHeight(opts.TargetResolution); ok {
			// vpp_qsv rejects negative dimensions below -1 ("Size values less than -1
			// are not acceptable"), so compute the nearest even aspect-preserving width
			// using vpp_qsv's built-in eval_expr variables (oh, a=iw/ih) with no commas.
			parts = append(parts, fmt.Sprintf("w=trunc(oh*a/2+0.5)*2:h=%d", height))
		}
	}
	if !known8Bit {
		parts = append(parts, "format=nv12")
	}
	if qsvVPPVEActive(opts) {
		parts = append(parts, "scale_mode=ve")
	}
	if !qsvVMEActive(opts) {
		parts = append(parts, "async_depth=2")
	}
	return "vpp_qsv=" + strings.Join(parts, ":")
}

func vaapiSDRScaleMode(opts TranscodeOpts) string {
	if qsvVMEActive(opts) {
		return "default"
	}
	return "hq"
}

func vaapiSDRScaleFilter(opts TranscodeOpts) string {
	mode := vaapiSDRScaleMode(opts)
	if sourceNeedsScale(opts) {
		if height, ok := scaleTargetHeight(opts.TargetResolution); ok {
			return fmt.Sprintf("scale_vaapi=w=-2:h=%d:format=nv12:mode=%s:extra_hw_frames=24", height, mode)
		}
	}
	return fmt.Sprintf("scale_vaapi=format=nv12:mode=%s:extra_hw_frames=24", mode)
}

func qsvVAAPISDRScaleFilter(opts TranscodeOpts) string {
	return vaapiSDRScaleFilter(opts) + ",hwmap=derive_device=qsv,format=qsv"
}

func vtSDRScaleFilter(opts TranscodeOpts) string {
	needsScale := sourceNeedsScale(opts)
	known8Bit := sourceIsKnown8Bit(opts)
	if !needsScale && known8Bit {
		return ""
	}
	if siloScaleVTActive(opts) {
		if needsScale {
			if height, ok := scaleTargetHeight(opts.TargetResolution); ok {
				return fmt.Sprintf("%s=w=-2:h=%d:format=nv12:kernel=lanczos3", siloScaleVTFilterName, height)
			}
		}
		return siloScaleVTFilterName + "=w=iw:h=ih:format=nv12:kernel=lanczos3"
	}
	if needsScale {
		if height, ok := scaleTargetHeight(opts.TargetResolution); ok {
			return fmt.Sprintf("scale_vt=w=-2:h=%d", height)
		}
	}
	return ""
}

func cpuSDRScaleFilter(opts TranscodeOpts) string {
	if sourceNeedsScale(opts) {
		if height, ok := scaleTargetHeight(opts.TargetResolution); ok {
			if siloScaleActive(opts) {
				return fmt.Sprintf("%s=w=-2:h=%d:algo=lanczos:format=yuv420p", siloScaleFilterName, height)
			}
			return fmt.Sprintf("scale=-2:%d:flags=lanczos", height)
		}
	}
	if opts.SourceVideoBitDepth > 8 {
		return "format=yuv420p"
	}
	return ""
}

// appendToneMapFilterArgs selects the subtitle-aware or scale-only tone-map
// graph and leaves args unchanged if no valid graph exists.
func appendToneMapFilterArgs(args []string, opts TranscodeOpts) []string {
	start := len(args)
	args = appendToneMapExecutorFilterArgs(args, opts)
	if opts.softwareEncode && toneMapGraphOutputsHardwareSurface(opts) {
		// Each GPU graph ends in NV12 surfaces (including silo_tonemap_vt when
		// no CPU subtitle filter downloaded it). Download only after
		// conversion, scaling, GPU subtitle composition, and HDR metadata
		// removal.
		const download = ",hwdownload,format=nv12"
		for i := start; i+1 < len(args); i++ {
			switch args[i] {
			case "-vf": //nolint:goconst // FFmpeg flag stays inline with its -filter_complex twin below.
				args[i+1] += download
			case "-filter_complex":
				args[i+1] = strings.TrimSuffix(args[i+1], "[vout]") + download + "[vout]"
			}
		}
	}
	return args
}

// toneMapGraphOutputsHardwareSurface reports whether the tone-map filter graph
// for opts ends on a hardware GPU surface rather than system-memory frames.
func toneMapGraphOutputsHardwareSurface(opts TranscodeOpts) bool {
	if opts.ToneMapMode != tonemap.ModeHardware {
		return false
	}
	if opts.HWAccel != transcodeHWVideoToolbox {
		return true
	}
	if !tonemap.VideoToolboxOutputsHardwareNV12(opts.ToneMapFilter) || bitmapBurnInActive(opts) {
		return false
	}
	return !opts.SubtitleBurnIn || opts.SubtitleTrackIndex < 0 || vtGPUTextSubtitleActive(opts)
}

func appendToneMapExecutorFilterArgs(args []string, opts TranscodeOpts) []string {
	var filter string
	switch {
	case bitmapBurnInActive(opts):
		return appendToneMappedBitmapSubtitleArgs(args, opts)
	case opts.SubtitleBurnIn && opts.SubtitleTrackIndex >= 0:
		filter = toneMappedTextSubtitleFilter(opts)
	default:
		filter = toneMapScaleFilter(opts)
	}
	if filter == "" {
		return args
	}
	if opts.SourceVideoHeight < 2160 && qsvUHDToneMap(opts) {
		// VAAPI can leave a top crop on the surface. Apply it before
		// OpenCL derives the aspect ratio. Matched surfaces pass through.
		filter = fmt.Sprintf("scale_vaapi=w=%d:h=%d,", opts.SourceVideoWidth, opts.SourceVideoHeight) + filter
		if sourceNeedsScale(opts) {
			// OpenCL uses the VAAPI link aspect ratio when resizing.
			// Declare the visible ratio, retaining anamorphic pixels.
			filter = fmt.Sprintf("setdar=sar*%d/%d:max=100000,", opts.SourceVideoWidth, opts.SourceVideoHeight) + filter
		}
		// The fixed VAAPI target also handles size changes. FFmpeg's
		// automatic software scaler cannot read the QSV output.
		args = append(args, "-noautoscale")
	}
	return append(args, videoFilterOption, filter)
}

// softwareToneMapScaledFilter returns the software tone-map graph scaled to
// opts.TargetResolution when set, pre-scaling non-Dolby-Vision sources before
// tone mapping, fusing scaling inside silo_tonemap for all source kinds
// including Dolby Vision, and scaling legacy Dolby Vision after RPU reshaping.
func softwareToneMapScaledFilter(opts TranscodeOpts, filterName string) string {
	if height, ok := scaleTargetHeight(opts.TargetResolution); ok &&
		(opts.ToneMapSourceKind != tonemap.SourceDolbyVision || filterName == tonemap.SoftwareFilterSilo) {
		return tonemap.SoftwareFilterScaled(opts.ToneMapSourceKind, filterName, height)
	}
	filter := tonemap.SoftwareFilter(opts.ToneMapSourceKind, filterName)
	if scale := resolutionToScale(opts.TargetResolution); scale != "" {
		filter += "," + scale
	}
	return filter
}

// toneMapScaleFilter builds the subtitle-free graph for the frozen software or
// hardware executor, including output scaling and HDR metadata removal.
func toneMapScaleFilter(opts TranscodeOpts) string {
	switch opts.ToneMapMode {
	case tonemap.ModeSoftware:
		return softwareToneMapScaledFilter(opts, opts.ToneMapFilter)
	case tonemap.ModeHardware:
		switch opts.HWAccel {
		case transcodeHWQSV:
			height, _ := scaleTargetHeight(opts.TargetResolution)
			return softwareToneMapUploadFilter(opts) + tonemap.IntelFilter(opts.ToneMapFilter, opts.ToneMapSourceKind, height) + "," + tonemap.QSVInteropFilter() + "," + tonemap.HDRMetadataRemovalFilter()
		case transcodeHWVAAPI:
			if vaapiOpenCLToneMap(opts) {
				height, _ := scaleTargetHeight(opts.TargetResolution)
				return softwareToneMapUploadFilter(opts) + tonemap.IntelFilter(opts.ToneMapFilter, opts.ToneMapSourceKind, height) + "," + tonemap.HDRMetadataRemovalFilter()
			}
			if vaapiVulkanToneMap(opts) {
				filter := tonemap.VulkanPlaybackFilter(opts.ToneMapSourceKind, opts.vulkanSize(), opts.vulkanQueue)
				return softwareToneMapUploadFilter(opts) + filter + "," + tonemap.HDRMetadataRemovalFilter()
			}
			return softwareToneMapUploadFilter(opts) + tonemap.VAAPIFilter(opts.ToneMapSourceKind) + "," + vaapiScaleFilter(opts.TargetResolution) + "," + tonemap.HDRMetadataRemovalFilter()
		case transcodeHWNVENC:
			if tonemap.IsSDRSource(opts.ToneMapSourceKind) && !tonemap.CUDASupportsSDR(opts.ToneMapFilter) {
				return nvencSDRFallbackDownload(opts) + "," + softwareToneMapScaledFilter(opts, "") + ",format=nv12,hwupload"
			}
			height, scaled := scaleTargetHeight(opts.TargetResolution)
			stage := tonemap.SourceParameters(opts.ToneMapSourceKind) + "," + tonemap.CUDAFilterWith(opts.ToneMapFilter, opts.ToneMapSourceKind, height)
			if !scaled && opts.ToneMapFilter != tonemap.HardwareFilterSiloCUDA {
				stage += "," + nvencScaleFilter("")
			}
			return stage + "," + tonemap.HDRMetadataRemovalFilter()
		case transcodeHWVideoToolbox:
			if tonemap.VideoToolboxOutputsHardwareNV12(opts.ToneMapFilter) {
				return videoToolboxToneMapHardwareFilter(opts) + "," + tonemap.HDRMetadataRemovalFilter()
			}
			return videoToolboxToneMapCPUFilter(opts) + "," + tonemap.HDRMetadataRemovalFilter()
		}
	}
	return ""
}

// intelTextSubtitleFilter builds the Intel GPU tone-map and scale prefix ahead
// of hwdownload for CPU text subtitle rendering. Non-Dolby-Vision sources and
// silo_tonemap_opencl (which fuses scaling after RPU reshaping internally) use
// tonemap.IntelFilter directly; legacy tonemap_opencl keeps SourceDolbyVision
// at source resolution through RPU reshaping and scales on OpenCL before
// returning to VAAPI.
func intelTextSubtitleFilter(filter string, kind tonemap.SourceKind, targetResolution string) string {
	height, scaled := scaleTargetHeight(targetResolution)
	if scaled && kind == tonemap.SourceDolbyVision && filter != tonemap.HardwareFilterSiloOpenCL {
		return tonemap.IntelOpenCLToneMapFilter(filter, kind, 0) +
			fmt.Sprintf(",scale_opencl=w=-2:h=%d,", height) +
			tonemap.IntelOpenCLReturnFilter()
	}
	return tonemap.IntelFilter(filter, kind, height)
}

// toneMappedTextSubtitleFilter renders text subtitles after tone mapping,
// compositing directly on CUDA/Metal surfaces when Silo FFmpeg's GPU subtitle
// filters are verified, or scaling on the GPU before downloading to CPU memory
// for libass so PCIe transfers run at target resolution.
func vaapiTargetScaleFilter(res string) string {
	if height, ok := scaleTargetHeight(res); ok {
		return fmt.Sprintf("scale_vaapi=w=-2:h=%d:format=nv12", height)
	}
	return ""
}

func toneMappedTextSubtitleFilter(opts TranscodeOpts) string {
	subFilter := textSubtitleFilter(opts)
	if opts.ToneMapMode == tonemap.ModeSoftware {
		return softwareToneMapScaledFilter(opts, opts.ToneMapFilter) + "," + subFilter
	}
	switch opts.HWAccel {
	case transcodeHWQSV:
		if qsvGPUTextSubtitleActive(opts) {
			height, _ := scaleTargetHeight(opts.TargetResolution)
			return qsvOpenCLSubtitleGraph(opts.ToneMapSourceKind, height, namedTextSubtitleFilter(siloSubtitlesOpenCLFilterName, opts))
		}
		return softwareToneMapUploadFilter(opts) + intelTextSubtitleFilter(opts.ToneMapFilter, opts.ToneMapSourceKind, opts.TargetResolution) + ",hwdownload,format=nv12," + subFilter + ",format=nv12,hwupload,hwmap=derive_device=qsv:mode=read+write,format=qsv," + tonemap.HDRMetadataRemovalFilter()
	case transcodeHWVAAPI:
		if vaapiVulkanToneMap(opts) {
			return softwareToneMapUploadFilter(opts) + tonemap.VulkanDownloadFilter(opts.ToneMapSourceKind, opts.vulkanSize()) + "," + subFilter + ",format=nv12," + tonemap.VAAPIDerivedUploadFilter + "," + tonemap.HDRMetadataRemovalFilter()
		}
		var filter string
		if vaapiOpenCLToneMap(opts) {
			filter = intelTextSubtitleFilter(opts.ToneMapFilter, opts.ToneMapSourceKind, opts.TargetResolution)
		} else {
			filter = joinFilters(tonemap.VAAPIFilter(opts.ToneMapSourceKind), vaapiTargetScaleFilter(opts.TargetResolution))
		}
		return softwareToneMapUploadFilter(opts) + filter + ",hwdownload,format=nv12," + subFilter + ",format=nv12,hwupload," + tonemap.HDRMetadataRemovalFilter()
	case transcodeHWNVENC:
		if tonemap.IsSDRSource(opts.ToneMapSourceKind) && !tonemap.CUDASupportsSDR(opts.ToneMapFilter) {
			return nvencSDRFallbackDownload(opts) + "," + softwareToneMapScaledFilter(opts, "") + "," + subFilter + ",format=nv12,hwupload"
		}
		height, _ := scaleTargetHeight(opts.TargetResolution)
		gpuFilter := tonemap.SourceParameters(opts.ToneMapSourceKind) + "," + tonemap.CUDAFilterWith(opts.ToneMapFilter, opts.ToneMapSourceKind, height)
		if nvencGPUTextSubtitleActive(opts) {
			return gpuFilter + "," + namedTextSubtitleFilter(siloSubtitlesCUDAFilterName, opts) + "," + tonemap.HDRMetadataRemovalFilter()
		}
		return gpuFilter + ",hwdownload,format=nv12," + subFilter + ",format=nv12,hwupload," + tonemap.HDRMetadataRemovalFilter()
	case transcodeHWVideoToolbox:
		if vtGPUTextSubtitleActive(opts) {
			return videoToolboxToneMapHardwareFilter(opts) + "," + namedTextSubtitleFilter(siloSubtitlesVTFilterName, opts) + "," + tonemap.HDRMetadataRemovalFilter()
		}
		return videoToolboxToneMapCPUFilter(opts) + "," + subFilter + "," + tonemap.HDRMetadataRemovalFilter()
	default:
		return ""
	}
}

// appendToneMappedBitmapSubtitleArgs builds a complex graph that converts the
// video before overlaying a bitmap subtitle and then restores encoder surfaces.
func appendToneMappedBitmapSubtitleArgs(args []string, opts TranscodeOpts) []string {
	subInput := fmt.Sprintf("[0:s:%d]", opts.SubtitleTrackIndex)
	var graph string
	before, after := bitmapSubtitleScale(opts)
	scaleBeforeOverlay := before != ""
	if opts.ToneMapMode == tonemap.ModeSoftware {
		var mainFilters string
		if scaleBeforeOverlay {
			mainFilters = softwareToneMapScaledFilter(opts, opts.ToneMapFilter)
		} else {
			mainFilters = tonemap.SoftwareFilter(opts.ToneMapSourceKind, opts.ToneMapFilter)
		}
		graph = bitmapSubtitleGraph(opts, subInput, mainFilters, after)
		return append(args, "-filter_complex", graph)
	}

	switch opts.HWAccel {
	case transcodeHWQSV:
		if tonemap.IsSDRSource(opts.ToneMapSourceKind) {
			fit := fitsBitmapSubtitle(opts)
			height := 0
			postScale := opts.TargetResolution
			if fit {
				height, _ = scaleTargetHeight(opts.TargetResolution)
				postScale = ""
			}
			mainPrefix := softwareToneMapUploadFilter(opts) + tonemap.IntelFilter(opts.ToneMapFilter, opts.ToneMapSourceKind, height)
			postTail := qsvToneMapScaleFilter(postScale) + "," + tonemap.HDRMetadataRemovalFilter()
			graph = gpuBitmapSubtitleGraph(mainPrefix, subInput, vaapiBitmapSubtitleUploadFilter, overlayVAAPIFilter, postTail, fit)
		} else {
			graph = openCLBitmapSubtitleGraph(opts, subInput)
		}
	case transcodeHWVAAPI:
		if vaapiOpenCLToneMap(opts) {
			graph = openCLBitmapSubtitleGraph(opts, subInput)
		} else if vaapiVulkanToneMap(opts) {
			// AMD's VAAPI driver doesn't support overlay_vaapi, so the subtitle is
			// composited on the CPU, as on NVENC without overlay_cuda.
			height := 0
			if scaleBeforeOverlay {
				height, _ = scaleTargetHeight(opts.TargetResolution)
			}
			mainFilters := softwareToneMapUploadFilter(opts) + tonemap.VulkanDownloadFilter(opts.ToneMapSourceKind, tonemap.VulkanSize{Height: height})
			graph = bitmapSubtitleGraph(opts, subInput, mainFilters,
				joinFilters(after, "format=nv12,"+tonemap.VAAPIDerivedUploadFilter, tonemap.HDRMetadataRemovalFilter()))
		} else {
			fit := fitsBitmapSubtitle(opts)
			mainPrefix := softwareToneMapUploadFilter(opts) + tonemap.VAAPIFilter(opts.ToneMapSourceKind)
			postTail := vaapiScaleFilter(opts.TargetResolution) + "," + tonemap.HDRMetadataRemovalFilter()
			if fit {
				mainPrefix = joinFilters(mainPrefix, vaapiTargetScaleFilter(opts.TargetResolution))
				postTail = vaapiNV12Filter + "," + tonemap.HDRMetadataRemovalFilter()
			}
			graph = gpuBitmapSubtitleGraph(mainPrefix, subInput, vaapiBitmapSubtitleUploadFilter, overlayVAAPIFilter, postTail, fit)
		}
	case transcodeHWNVENC:
		cudaHandlesSource := tonemap.CUDASupportsSDR(opts.ToneMapFilter) || !tonemap.IsSDRSource(opts.ToneMapSourceKind)
		if cudaHandlesSource && nvencGPUOverlayActive(opts) {
			graph = cudaToneMappedBitmapSubtitleGraph(opts, subInput)
			break
		}
		mainFilters := nvencToneMappedCPUBitmapMainFilters(opts, cudaHandlesSource, scaleBeforeOverlay)
		graph = bitmapSubtitleGraph(opts, subInput, mainFilters,
			joinFilters(after, "format=nv12,hwupload", tonemap.HDRMetadataRemovalFilter()))
	case transcodeHWVideoToolbox:
		// The VideoToolbox filter already scales to the target.
		graph = bitmapSubtitleGraph(opts, subInput, videoToolboxToneMapCPUFilter(opts), tonemap.HDRMetadataRemovalFilter())
	}
	if graph == "" {
		return args
	}
	return append(args, "-filter_complex", graph)
}

func nvencToneMappedCPUBitmapMainFilters(opts TranscodeOpts, cudaHandlesSource, scaleBeforeOverlay bool) string {
	if !cudaHandlesSource {
		if scaleBeforeOverlay {
			return nvencSDRFallbackDownload(opts) + "," + softwareToneMapScaledFilter(opts, "")
		}
		return nvencSDRFallbackDownload(opts) + "," + tonemap.SoftwareFilter(opts.ToneMapSourceKind, "")
	}
	height := 0
	if scaleBeforeOverlay {
		height, _ = scaleTargetHeight(opts.TargetResolution)
	}
	return tonemap.SourceParameters(opts.ToneMapSourceKind) + "," + tonemap.CUDAFilterWith(opts.ToneMapFilter, opts.ToneMapSourceKind, height) + ",hwdownload,format=nv12"
}

// cudaToneMappedBitmapSubtitleGraph tone-maps HDR frames on CUDA, composites
// the bitmap subtitle directly on CUDA via overlay_cuda, and returns an NV12
// CUDA surface with HDR metadata stripped. Fitted PGS tracks scale to the
// target resolution before the overlay so the canvas is fitted at output size;
// other bitmap codecs overlay at source resolution and scale after.
func cudaToneMappedBitmapSubtitleGraph(opts TranscodeOpts, subInput string) string {
	fit := fitsBitmapSubtitle(opts)
	var mainPrefix, postTail string
	if fit {
		if opts.ToneMapFilter == tonemap.HardwareFilterSiloCUDA {
			height, _ := scaleTargetHeight(opts.TargetResolution)
			mainPrefix = tonemap.SourceParameters(opts.ToneMapSourceKind) + "," + tonemap.CUDAFilterWith(opts.ToneMapFilter, opts.ToneMapSourceKind, height)
		} else {
			mainPrefix = joinFilters(tonemap.SourceParameters(opts.ToneMapSourceKind), tonemap.CUDAFilterWith(opts.ToneMapFilter, opts.ToneMapSourceKind, 0), nvencFittedMainFilter(opts.TargetResolution))
		}
		postTail = nvencScaleFilter("") + "," + tonemap.HDRMetadataRemovalFilter()
	} else {
		mainPrefix = tonemap.SourceParameters(opts.ToneMapSourceKind) + "," + tonemap.CUDAFilterWith(opts.ToneMapFilter, opts.ToneMapSourceKind, 0) + "," + nvencOverlayFormatFilter
		postTail = nvencScaleFilter(opts.TargetResolution) + "," + tonemap.HDRMetadataRemovalFilter()
	}
	return gpuBitmapSubtitleGraph(mainPrefix, subInput, cudaBitmapSubtitleUploadFilter, overlayCUDAFilter, postTail, fit)
}

// openCLBitmapSubtitleGraph composites a bitmap subtitle onto an HDR frame
// while it is still on the OpenCL device after tone mapping, then scales it
// there, for QSV and for VAAPI on an Intel GPU. overlay_vaapi reading the
// tone-mapped surface corrupts frames the same way a scale_vaapi does (see
// tonemap.IntelFilter). The subtitle goes on at the source resolution before
// the scale, as with overlay_vaapi, and its RGB frames are converted with the
// BT.709 matrix of the tone-mapped frame.
//
// scale_opencl, overlay_opencl's eof_action and YUVA overlays, and a shared
// OpenCL device for both hwupload and hwmap come from Jellyfin/Silo FFmpeg,
// which the OpenCL tone-map path already requires. The probe's listing gate
// checks that both filters exist.
func openCLBitmapSubtitleGraph(opts TranscodeOpts, subInput string) string {
	fit := fitsBitmapSubtitle(opts)
	tail := tonemap.IntelOpenCLReturnFilter()
	if opts.HWAccel == transcodeHWQSV {
		tail += "," + tonemap.QSVInteropFilter()
	}
	var mainPrefix, postTail string
	if fit {
		height, _ := scaleTargetHeight(opts.TargetResolution)
		mainPrefix = softwareToneMapUploadFilter(opts) + tonemap.IntelOpenCLToneMapFilter(opts.ToneMapFilter, opts.ToneMapSourceKind, height)
		postTail = tail + "," + tonemap.HDRMetadataRemovalFilter()
	} else {
		scale := ""
		if height, ok := scaleTargetHeight(opts.TargetResolution); ok {
			scale = fmt.Sprintf("scale_opencl=w=-2:h=%d", height)
		}
		mainPrefix = softwareToneMapUploadFilter(opts) + tonemap.IntelOpenCLToneMapFilter(opts.ToneMapFilter, opts.ToneMapSourceKind, 0)
		postTail = joinFilters(scale, tail, tonemap.HDRMetadataRemovalFilter())
	}
	return gpuBitmapSubtitleGraph(mainPrefix, subInput, openCLBitmapSubtitleUploadFilter, overlayOpenCLFilter, postTail, fit)
}

// vaapiOpenCLToneMap reports whether a VAAPI recipe tone maps on OpenCL, as
// the probe selects on Intel GPUs.
func vaapiOpenCLToneMap(opts TranscodeOpts) bool {
	return opts.HWAccel == transcodeHWVAAPI && tonemap.OpenCLToneMaps(opts.ToneMapFilter, opts.ToneMapSourceKind)
}

// VAAPI leaves a top crop on the decoded surface. Derive the scaled
// width from the visible frame instead of including those hidden rows.
func (opts TranscodeOpts) vulkanSize() tonemap.VulkanSize {
	height, _ := scaleTargetHeight(opts.TargetResolution)
	size := tonemap.VulkanSize{Height: height}
	if opts.SoftwareVideoDecode || opts.softwareEncode || opts.preparedFileEncode || opts.ToneMapPreflightRequired ||
		!opts.SourceVideoProgressive || !sourceIsHEVCMain10(opts) || !opts.vulkanQueueSource() ||
		opts.SourceVideoWidth != 3840 || opts.SourceVideoHeight < 1440 || opts.SourceVideoHeight >= 2160 || opts.SourceVideoHeight%2 != 0 ||
		height == 0 || height > opts.SourceVideoHeight {
		return size
	}
	size.VAAPIHeight = height
	if opts.ToneMapSourceKind == tonemap.SourceDolbyVision {
		// Apply the crop only. libplacebo resizes after RPU processing.
		size.VAAPIHeight = opts.SourceVideoHeight
	}
	size.VAAPIWidth = scaledEvenWidth(opts.SourceVideoWidth, opts.SourceVideoHeight, size.VAAPIHeight)
	return size
}

// vaapiVulkanToneMap reports whether a VAAPI recipe tone maps on Vulkan, as
// the probe selects on AMD GPUs.
func vaapiVulkanToneMap(opts TranscodeOpts) bool {
	return opts.HWAccel == transcodeHWVAAPI && tonemap.VulkanToneMaps(opts.ToneMapFilter, opts.ToneMapSourceKind)
}

// softwareToneMapUploadFilter moves CPU-decoded frames onto the configured
// Intel or VAAPI device before invoking the selected hardware tone-map graph.
func softwareToneMapUploadFilter(opts TranscodeOpts) string {
	if opts.SoftwareVideoDecode && opts.HWAccel == transcodeHWVAAPI {
		return tonemap.VAAPISoftwareUploadFilter(opts.ToneMapFilter, opts.ToneMapSourceKind)
	}
	if opts.SoftwareVideoDecode && opts.HWAccel == transcodeHWQSV {
		return tonemap.SoftwareUploadFilter(opts.ToneMapSourceKind)
	}
	return ""
}

// nvencSDRFallbackDownload preserves the decoded bit depth while bringing an
// SDR Dolby Vision base layer to the CPU for unsupported CUDA color conversion.
func nvencSDRFallbackDownload(opts TranscodeOpts) string {
	return "hwdownload,format=" + tonemap.NVENCSoftwareFallbackPixelFormat(opts.SourceVideoBitDepth)
}

// videoToolboxToneMapHardwareFilter converts HDR frames directly into an 8-bit
// NV12 VideoToolbox IOSurface via silo_tonemap_vt with fused scaling, avoiding
// any CPU download when feeding VideoToolbox hardware encoders or
// silo_subtitles_vt.
func videoToolboxToneMapHardwareFilter(opts TranscodeOpts) string {
	height, _ := scaleTargetHeight(opts.TargetResolution)
	if opts.SoftwareVideoDecode {
		return tonemap.VideoToolboxUploadFilter(opts.ToneMapSourceKind, opts.SourceVideoBitDepth) + "," +
			tonemap.VideoToolboxToneMapFilter(opts.ToneMapFilter, opts.ToneMapSourceKind, height)
	}
	return tonemap.SourceParameters(opts.ToneMapSourceKind) + "," +
		tonemap.VideoToolboxToneMapFilter(opts.ToneMapFilter, opts.ToneMapSourceKind, height)
}

// videoToolboxToneMapCPUFilter converts on an IOSurface, integrates scaling,
// then returns an 8-bit NV12 software frame for VideoToolbox H.264 encoding
// (scale_vt) or CPU subtitle composition. Software-decoded sources are
// uploaded with explicit source color attachments first.
func videoToolboxToneMapCPUFilter(opts TranscodeOpts) string {
	if tonemap.VideoToolboxOutputsHardwareNV12(opts.ToneMapFilter) {
		return videoToolboxToneMapHardwareFilter(opts) + ",hwdownload,format=nv12"
	}
	width, height := videoToolboxScaleDimensions(opts.TargetResolution)
	filter := ""
	if opts.SoftwareVideoDecode {
		filter = tonemap.VideoToolboxUploadFilter(opts.ToneMapSourceKind, opts.SourceVideoBitDepth) + ","
	}
	return filter + tonemap.VideoToolboxFilter(width, height) + "," + tonemap.VideoToolboxDownloadFilter(opts.SourceVideoBitDepth)
}

// videoToolboxUsesHardwareSurface reports whether VideoToolbox decode keeps
// frames as hardware videotoolbox_vld IOSurfaces instead of landing them in
// system memory.
func videoToolboxUsesHardwareSurface(opts TranscodeOpts) bool {
	if opts.ToneMapMode == tonemap.ModeHardware {
		return true
	}
	if opts.ToneMapMode != "" || opts.SoftwareVideoDecode || opts.softwareEncode {
		return false
	}
	if opts.SubtitleBurnIn && opts.SubtitleTrackIndex >= 0 {
		return vtGPUTextSubtitleActive(opts)
	}
	// Without silo_scale_vt (stock FFmpeg / silo4 / silo5), stock scale_vt has
	// no format=nv12 option and cannot convert 10-bit or unprobed-depth
	// hardware surfaces to 8-bit NV12. Land frames in system memory so software
	// scaling and -pix_fmt yuv420p produce valid 8-bit output.
	if !sourceIsKnown8Bit(opts) && !siloScaleVTActive(opts) {
		return false
	}
	return opts.SourceVideoProgressive
}

func videoToolboxScaleDimensions(resolution string) (string, string) {
	if height, ok := scaleTargetHeight(resolution); ok {
		return "-2", strconv.Itoa(height)
	}
	return "iw", "ih"
}

// TranscodesAudio reports whether a transcode with the given target audio
// codec re-encodes the audio stream. Only an explicit "copy" passes audio
// through; an empty codec runs ffmpeg's AAC default (see appendAudioArgs), so
// every consumer of the session's audio decision — live stream state, recipe
// cards, and the compat mirror — must share this predicate or the activity
// bucket flips between remux and audio across restarts.
func TranscodesAudio(targetCodecAudio string) bool {
	return !strings.EqualFold(strings.TrimSpace(targetCodecAudio), "copy")
}

// IsAudioToAACStereoDownmixV3 reports whether the frozen audio facts select
// the versioned surround-to-stereo AAC recipe. A zero target channel count is
// the historical AAC default and therefore resolves to stereo; every other
// codec or output layout remains on its ordinary recipe.
func IsAudioToAACStereoDownmixV3(sourceChannels int, targetCodecAudio string, targetAudioChannels int) bool {
	codec := strings.TrimSpace(targetCodecAudio)
	return sourceChannels > 2 &&
		(codec == "" || strings.EqualFold(codec, "aac")) &&
		(targetAudioChannels == 0 || targetAudioChannels == 2)
}

const (
	aacTimestampNormalizeFilterV3 = "aresample=async=1"
	stereoDownmixBoostFilterV3    = "aresample=out_chlayout=stereo:async=1,alimiter=level_in=2:limit=0.794328235:attack=5:release=50:level=false:latency=true"
)

// appendStereoDownmixBoostArgs applies the playback downmix policy only after
// the source is explicitly rematrixed to stereo. The order matters: limiting
// the source channels before FFmpeg sums them would still allow the final
// stereo signal to clip. The limiter's input gain is +6.0206 dB; its -2 dBFS
// sample ceiling leaves headroom for lossy-codec and inter-sample overshoot.
// async=1 enables FFmpeg's timestamp-matching fill/trim behavior while
// retaining the source clock and first packet timestamp. On the affected
// inputs, the resulting fixed-duration AAC packets no longer carry the small
// PTS gaps that Firefox renders as audible zero-fill crackle.
func appendStereoDownmixBoostArgs(args []string, sourceChannels, outputChannels int) []string {
	if sourceChannels <= 2 || outputChannels != 2 {
		return args
	}
	return append(args, "-af", stereoDownmixBoostFilterV3)
}

// appendAACEncodeFilterArgs gives every AAC encode a continuous sample clock.
// Matroska commonly represents fixed 1024-sample AAC frames on a millisecond
// timebase, so their packet PTS alternate between rounded 21 ms and 22 ms
// steps. Carrying those timestamps into fragmented MP4 leaves sub-frame gaps
// that Firefox renders as audible crackle. The resampler corrects only the
// timestamp jitter; surround-to-stereo conversions retain the existing
// rematrix and limiter policy.
func appendAACEncodeFilterArgs(args []string, sourceChannels int, targetCodec string, targetChannels, outputChannels int) []string {
	if IsAudioToAACStereoDownmixV3(sourceChannels, targetCodec, targetChannels) && outputChannels == 2 {
		return appendStereoDownmixBoostArgs(args, sourceChannels, outputChannels)
	}
	return append(args, "-af", aacTimestampNormalizeFilterV3)
}

// appendAudioArgs adds audio codec arguments. Supports "copy" for passthrough,
// plus opus / aac / eac3 / ac3 as re-encode targets. EAC3 and AC3 are useful
// when we must transcode video but want to preserve surround channels for an
// HDMI receiver — both are legal in HLS fMP4 (not MPEG-TS; ensure the HLS
// packager is fMP4 when emitting these).
func appendAudioArgs(args []string, opts TranscodeOpts) []string {
	// Case-insensitive so the switch agrees with TranscodesAudio for any
	// client-supplied spelling.
	codec := strings.ToLower(strings.TrimSpace(opts.TargetCodecAudio))
	if codec == "" {
		codec = "aac"
	}

	switch codec {
	case "copy":
		args = append(args, "-c:a", "copy", "-strict", "-2")
	case "opus":
		args = append(args, "-c:a", "libopus", "-b:a", "192k", "-ac", "2")
	case "eac3":
		// Typical Dolby Digital Plus 5.1 bitrate; let the source dictate channel
		// count so we preserve surround when possible.
		args = append(args, "-c:a", "eac3", "-b:a", "384k")
	case "ac3":
		// Legacy Dolby Digital; universal AVR support.
		args = append(args, "-c:a", "ac3", "-b:a", "448k")
	default:
		channels, bitrateKbps := ResolveAACOutputV3(opts.TargetAudioChannels, opts.TargetAudioBitrateKbps)
		args = append(args, "-c:a", "aac", "-b:a", strconv.Itoa(bitrateKbps)+"k", "-ac", strconv.Itoa(channels))
		args = appendAACEncodeFilterArgs(args, opts.SourceAudioChannels, opts.TargetCodecAudio, opts.TargetAudioChannels, channels)
	}

	return args
}

// ResolveAACOutputV3 returns the encoded channel count and bitrate in kbps,
// applying the encoder defaults when no bitrate is specified. Negotiation and
// FFmpeg argument construction must use the same output facts.
func ResolveAACOutputV3(targetChannels, targetBitrateKbps int) (int, int) {
	channels := 2
	if targetChannels == 1 {
		channels = 1
	} else if targetChannels >= 6 {
		channels = 6
	}
	if targetBitrateKbps > 0 {
		return channels, targetBitrateKbps
	}
	switch channels {
	case 1:
		return channels, 128
	case 6:
		return channels, 384
	default:
		return channels, 192
	}
}

// hwSurfaceToCPUFilter brings hardware-decoded frames to the CPU for software
// subtitle rendering. It is two conversions, not one: hwdownload can only write
// the surface's own software format (nv12 at 8-bit, p010le at 10-bit), so the
// yuv420p that overlay and libass need has to come from a separate format=
// after the download. Asking hwdownload for yuv420p directly fails the graph
// with "Invalid output format yuv420p for hwframe download" before the encoder
// ever opens.
func hwSurfaceToCPUFilter(opts TranscodeOpts) string {
	return "hwdownload,format=" + tonemap.SurfaceDownloadPixelFormat(opts.SourceVideoBitDepth) + ",format=yuv420p"
}

var (
	scaleReferenceMu    sync.Mutex
	scaleReferenceCache map[string]bool
	// scaleReferenceRetry holds when a probe that gave no answer may run again.
	scaleReferenceRetry map[string]time.Time

	// scaleReferenceSupported is the probe bitmap burn-in consults; tests
	// replace it because they build arguments for fake FFmpeg paths.
	scaleReferenceSupported = supportsScaleReference
	// overlayCUDASupported is the probe NVENC bitmap burn-in consults before
	// selecting the GPU overlay_cuda graph; tests replace it for fake paths.
	overlayCUDASupported = supportsOverlayCUDA
	// siloSubtitlesCUDASupported and siloSubtitlesVTSupported are the probes
	// text subtitle burn-in consults before compositing directly on CUDA or
	// VideoToolbox GPU surfaces; tests replace them for fake paths.
	siloSubtitlesCUDASupported = supportsSiloSubtitlesCUDA
	siloSubtitlesVTSupported   = supportsSiloSubtitlesVT
)

// scaleReferenceRetryAfter is how long a probe that gave no answer waits
// before it runs again, so a struggling host doesn't pay its timeout on every
// PGS transcode.
const scaleReferenceRetryAfter = time.Minute

// supportsScaleReference reports whether the given FFmpeg binary's scale
// filter takes a second, reference input whose size the rw and rh expressions
// read (FFmpeg 7.1+). Older builds fail to parse the whole graph. Probed by
// running a tiny lavfi graph. A definite answer is cached per binary path:
// FFmpeg running the graph, or rejecting the expression as one it can't parse.
// Anything else (a timeout, a binary that won't start, another error) answers
// no for now and probes again after scaleReferenceRetryAfter.
func supportsScaleReference(bin string) bool {
	scaleReferenceMu.Lock()
	defer scaleReferenceMu.Unlock()
	if available, ok := scaleReferenceCache[bin]; ok {
		return available
	}
	if retry, ok := scaleReferenceRetry[bin]; ok && time.Now().Before(retry) {
		return false
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	var stderr bytes.Buffer
	cmd := procgroup.CommandContext(ctx, bin, "-hide_banner", "-nostdin", "-v", "error",
		"-f", "lavfi", "-i", "color=s=16x16:d=0.04",
		"-f", "lavfi", "-i", "color=s=32x32:d=0.04",
		"-filter_complex", "[0:v][1:v]scale=w='min(rw,iw*rw/(ih*rdar))':h=rh",
		"-f", "null", "-")
	cmd.Stderr = &stderr
	err := cmd.Run()
	available := err == nil
	var exitErr *exec.ExitError
	rejected := !available && ctx.Err() == nil && errors.As(err, &exitErr) &&
		bytes.Contains(stderr.Bytes(), []byte("Cannot parse expression"))
	if !available && !rejected {
		slog.Warn("could not probe ffmpeg's scale filter; PGS burn-in keeps the plain overlay for now", "ffmpeg", bin, "error", err)
		if scaleReferenceRetry == nil {
			scaleReferenceRetry = make(map[string]time.Time)
		}
		scaleReferenceRetry[bin] = time.Now().Add(scaleReferenceRetryAfter)
		return false
	}
	if rejected {
		slog.Warn("ffmpeg's scale filter has no reference input; PGS burn-in keeps the plain overlay and needs FFmpeg 7.1+ to fit cropped and scaled frames", "ffmpeg", bin)
	}
	if scaleReferenceCache == nil {
		scaleReferenceCache = make(map[string]bool)
	}
	scaleReferenceCache[bin] = available
	delete(scaleReferenceRetry, bin)
	return available
}

const (
	vaapiBitmapSubtitleUploadFilter  = "format=bgra,hwupload"
	openCLBitmapSubtitleUploadFilter = "scale=out_color_matrix=bt709:out_range=tv,format=yuva420p,hwupload=derive_device=opencl"
	// The CUDA upload leaves the subtitle's matrix and range to FFmpeg: from
	// 7.1, filter links negotiate both, and overlay_cuda needs its two inputs
	// to agree. Decoded CUDA frames keep the source's tags (BT.601, untagged,
	// BT.709) and cannot be converted on the GPU link, so pinning the subtitle
	// to BT.709 fails graph setup for every source not tagged BT.709. Left
	// open, the CPU conversion before hwupload matches the video.
	cudaBitmapSubtitleUploadFilter = "format=yuva420p,hwupload"

	overlayVAAPIFilter  = "overlay_vaapi=eof_action=pass"
	overlayOpenCLFilter = "overlay_opencl=eof_action=pass"
	overlayCUDAFilter   = "overlay_cuda=eof_action=pass"
)

const (
	nvencOverlayCUDAUnset    uint8 = 0
	nvencOverlayCUDADisabled uint8 = 1
	nvencOverlayCUDAEnabled  uint8 = 2
)

// resolveNVENCOverlayCUDAContext decides once per start, with the request's
// context, whether NVENC bitmap burn-in composites with overlay_cuda. A start
// whose ctx ends stops waiting on the probe and returns ctx.Err(). The decision
// stays on the session's options, so a restart after a seek keeps the same
// compositor, and the command builders reuse it rather than probing again.
func resolveNVENCOverlayCUDAContext(ctx context.Context, opts TranscodeOpts) (TranscodeOpts, error) {
	opts.nvencOverlayCUDAState = nvencOverlayCUDADisabled
	if !nvencGPUOverlayEligible(opts) {
		return opts, nil
	}
	supported := overlayCUDASupported(ctx, ResolveFFmpegPath(opts.FFmpegPath), opts.HWDevice)
	if err := ctx.Err(); err != nil {
		return opts, err
	}
	if supported {
		opts.nvencOverlayCUDAState = nvencOverlayCUDAEnabled
	}
	return opts, nil
}

// resolveNVENCOverlayCUDA snapshots overlay_cuda availability once per command
// build so appendHWAccelArgs and appendVideoFilterArgs never disagree across a
// cache TTL boundary. A decision resolveNVENCOverlayCUDAContext recorded is
// kept.
func resolveNVENCOverlayCUDA(opts TranscodeOpts) TranscodeOpts {
	if nvencGPUOverlayActive(opts) {
		opts.nvencOverlayCUDAState = nvencOverlayCUDAEnabled
	} else {
		opts.nvencOverlayCUDAState = nvencOverlayCUDADisabled
	}
	return keepNVENCOverlayDeinterlaced(opts)
}

// nvencGPUOverlayActive reports whether an NVENC bitmap burn-in transcode
// composites directly on CUDA via overlay_cuda rather than downloading frames
// to CPU. SoftwareVideoDecode keeps CPU composition because frames are already
// in system memory; SDR Dolby Vision base layers under tone mapping already
// download for CPU gamut conversion.
func nvencGPUOverlayActive(opts TranscodeOpts) bool {
	if opts.gpuCompositeFailed {
		return false
	}
	switch opts.nvencOverlayCUDAState {
	case nvencOverlayCUDAEnabled:
		return true
	case nvencOverlayCUDADisabled:
		return false
	}
	return nvencGPUOverlayEligible(opts) &&
		overlayCUDASupported(context.Background(), ResolveFFmpegPath(opts.FFmpegPath), opts.HWDevice)
}

// nvencGPUOverlayEligible reports whether an NVENC transcode's options allow
// the overlay_cuda composite, before asking whether FFmpeg supports it.
func nvencGPUOverlayEligible(opts TranscodeOpts) bool {
	if opts.HWAccel != transcodeHWNVENC || opts.SoftwareVideoDecode || opts.gpuCompositeFailed || !bitmapBurnInActive(opts) {
		return false
	}
	return opts.ToneMapMode == "" || (opts.ToneMapMode == tonemap.ModeHardware && (tonemap.CUDASupportsSDR(opts.ToneMapFilter) || !tonemap.IsSDRSource(opts.ToneMapSourceKind)))
}

const (
	gpuTextSubtitleUnset    uint8 = 0
	gpuTextSubtitleDisabled uint8 = 1
	gpuTextSubtitleEnabled  uint8 = 2
)

// resolveGPUTextSubtitleContext decides once per start whether text subtitle
// burn-in runs on CUDA, OpenCL or VideoToolbox surfaces.
func resolveGPUTextSubtitleContext(ctx context.Context, opts TranscodeOpts) (TranscodeOpts, error) {
	opts.gpuTextSubtitleState = gpuTextSubtitleDisabled
	switch {
	case qsvGPUTextSubtitleEligible(opts):
		// On shorter frames the extra probe delays startup on integrated GPUs.
		if (opts.SourceVideoHeight == 2160 || isArcA310(opts.HWDevice)) && supportsSiloSubtitlesOpenCL(ctx, ResolveFFmpegPath(opts.FFmpegPath), opts.HWDevice) {
			opts.gpuTextSubtitleState = gpuTextSubtitleEnabled
		}
		return opts, ctx.Err()
	case nvencGPUTextSubtitleEligible(opts):
		supported := siloSubtitlesCUDASupported(ctx, ResolveFFmpegPath(opts.FFmpegPath), opts.HWDevice)
		if err := ctx.Err(); err != nil {
			return opts, err
		}
		if supported {
			opts.gpuTextSubtitleState = gpuTextSubtitleEnabled
		}
	case vtGPUTextSubtitleEligible(opts):
		supported := siloSubtitlesVTSupported(ctx, ResolveFFmpegPath(opts.FFmpegPath))
		if err := ctx.Err(); err != nil {
			return opts, err
		}
		if supported {
			opts.gpuTextSubtitleState = gpuTextSubtitleEnabled
		}
	}
	return opts, nil
}

// resolveGPUTextSubtitle snapshots GPU text subtitle availability once per
// command build so appendHWAccelArgs, appendVideoArgs, and
// appendVideoFilterArgs always agree.
func resolveGPUTextSubtitle(opts TranscodeOpts) TranscodeOpts {
	if gpuTextSubtitleActive(opts) {
		opts.gpuTextSubtitleState = gpuTextSubtitleEnabled
	} else {
		opts.gpuTextSubtitleState = gpuTextSubtitleDisabled
	}
	return keepNVENCOverlayDeinterlaced(opts)
}

func gpuTextSubtitleActive(opts TranscodeOpts) bool {
	return nvencGPUTextSubtitleActive(opts) || vtGPUTextSubtitleActive(opts) || qsvGPUTextSubtitleActive(opts)
}

func qsvGPUTextSubtitleEligible(opts TranscodeOpts) bool {
	// A late cue can fail after the first manifest. A worker without the
	// local exit monitor could then wait forever for an unlisted segment.
	return !opts.Reconstructed && opts.ExecutionMode != "transcode_node" &&
		qsvFullSizeHDR(opts) && !opts.gpuCompositeFailed && textSubtitleBurnInActive(opts) &&
		(IsASS(opts.SubtitleCodec) || IsSubRip(opts.SubtitleCodec))
}

func qsvGPUTextSubtitleActive(opts TranscodeOpts) bool {
	return opts.gpuTextSubtitleState == gpuTextSubtitleEnabled && qsvGPUTextSubtitleEligible(opts)
}

func qsvOpenCLSubtitleGraph(kind tonemap.SourceKind, height int, subtitles string) string {
	return joinFilters(tonemap.IntelOpenCLToneMapFilter(tonemap.HardwareFilterSiloOpenCL, kind, height),
		subtitles, tonemap.IntelOpenCLSubtitleReturnFilter(), tonemap.QSVInteropFilter(), tonemap.HDRMetadataRemovalFilter())
}

func nvencGPUTextSubtitleActive(opts TranscodeOpts) bool {
	if opts.gpuCompositeFailed || opts.HWAccel != transcodeHWNVENC {
		return false
	}
	switch opts.gpuTextSubtitleState {
	case gpuTextSubtitleEnabled:
		return true
	case gpuTextSubtitleDisabled:
		return false
	}
	return nvencGPUTextSubtitleEligible(opts) &&
		siloSubtitlesCUDASupported(context.Background(), ResolveFFmpegPath(opts.FFmpegPath), opts.HWDevice)
}

func vtGPUTextSubtitleActive(opts TranscodeOpts) bool {
	if opts.gpuCompositeFailed || opts.HWAccel != transcodeHWVideoToolbox {
		return false
	}
	switch opts.gpuTextSubtitleState {
	case gpuTextSubtitleEnabled:
		return true
	case gpuTextSubtitleDisabled:
		return false
	}
	return vtGPUTextSubtitleEligible(opts) &&
		siloSubtitlesVTSupported(context.Background(), ResolveFFmpegPath(opts.FFmpegPath))
}

func textSubtitleBurnInActive(opts TranscodeOpts) bool {
	return opts.SubtitleBurnIn && opts.SubtitleTrackIndex >= 0 && !bitmapBurnInActive(opts)
}

func nvencGPUTextSubtitleEligible(opts TranscodeOpts) bool {
	if opts.HWAccel != transcodeHWNVENC || opts.SoftwareVideoDecode || opts.gpuCompositeFailed || !textSubtitleBurnInActive(opts) {
		return false
	}
	return opts.ToneMapMode == "" || (opts.ToneMapMode == tonemap.ModeHardware && (tonemap.CUDASupportsSDR(opts.ToneMapFilter) || !tonemap.IsSDRSource(opts.ToneMapSourceKind)))
}

func vtGPUTextSubtitleEligible(opts TranscodeOpts) bool {
	if opts.HWAccel != transcodeHWVideoToolbox || opts.gpuCompositeFailed || !textSubtitleBurnInActive(opts) {
		return false
	}
	if opts.ToneMapMode == tonemap.ModeHardware {
		return tonemap.VideoToolboxOutputsHardwareNV12(opts.ToneMapFilter)
	}
	return opts.ToneMapMode == "" && !opts.SoftwareVideoDecode && !opts.softwareEncode &&
		opts.SourceVideoProgressive && opts.SourceVideoBitDepth > 0 && opts.SourceVideoBitDepth <= 8
}

// gpuBitmapSubtitleGraph builds the GPU bitmap subtitle burn-in filter graph
// shared by overlay_vaapi, overlay_opencl, and overlay_cuda.
//
// When fit is set (PGS, see fitsBitmapSubtitle), the main hardware video is zero-copy split to
// supply live frame dimensions to CPU subtitle scaling without downloading
// video pixels. Each PGS frame is fitted proportionally in display proportions
// and centered on an exact video-sized transparent RGBA canvas before hwupload.
// Padding to the frame's exact dimensions before upload avoids mid-stream
// hardware frame-size changes when late PGS cues switch sub2video from the
// video size to 1920x1080, keeps chroma offsets even-aligned on YUVA420P
// overlays, and works uniformly with overlay_opencl's integer-only x/y and
// overlay_vaapi's init-time coordinate evaluation.
//
// overlay_cuda draws on the main picture itself. If the fit still holds that
// picture, FFmpeg copies it first, and the copy gets the padded height of its
// GPU surface (1088 rows for 1080), so the frame comes out squeezed with a
// green strip below. Converting to yuv420p after the split gives overlay_cuda
// a picture nothing else holds. passthrough=0 makes scale_cuda write a new
// picture even if the video is yuv420p already.
func gpuBitmapSubtitleGraph(mainPrefix, subInput, subUpload, gpuOverlay, postTail string, fit bool) string {
	overlayTail := joinFilters(gpuOverlay, postTail)
	if !fit {
		if mainPrefix == "" {
			return subInput + subUpload + "[sub];[0:v:0][sub]" + overlayTail + "[vout]"
		}
		return "[0:v:0]" + mainPrefix + "[vmain];" + subInput + subUpload + "[sub];[vmain][sub]" + overlayTail + "[vout]"
	}
	mainSplit := "[0:v:0]split=3[bsmain][bsref1][bsref2];"
	if mainPrefix != "" {
		mainSplit = "[0:v:0]" + mainPrefix + ",split=3[bsmain][bsref1][bsref2];"
	}
	mainPad, ownPicture := "[bsmain]", ""
	if gpuOverlay == overlayCUDAFilter {
		mainPad = "[bsdraw]"
		ownPicture = "[bsmain]" + nvencOverlayFormatFilter + ":passthrough=0" + mainPad + ";"
	}
	return mainSplit +
		gpuFittedSubtitleSubgraph(subInput, subUpload) +
		ownPicture + mainPad + "[sub]" + overlayTail + "[vout]"
}

// gpuFittedSubtitleSubgraph builds the CPU PGS fit-and-pad subgraph feeding
// [sub] for gpuBitmapSubtitleGraph. No format or premultiply filter precedes
// the subtitle split/scale so FFmpeg never inserts an eval=init auto_scale
// that would squash late-arriving 1920x1080 PGS frames into a cropped canvas.
func gpuFittedSubtitleSubgraph(subInput, subUpload string) string {
	return subInput + "split[bfg][bbg];" +
		"[bbg]scale=w=1:h=1:flags=neighbor:eval=frame,format=rgba,lut=c0=0:c1=0:c2=0:c3=0[bpx];" +
		"[bpx][bsref1]scale=w=rw:h=rh:flags=neighbor:eval=frame,format=rgba[bcanvas];" +
		"[bfg][bsref2]scale=w='min(rw,iw*rw/(ih*rdar))':h='min(rh,ih*rdar*rh/iw)':eval=frame,format=rgba[bsub];" +
		"[bcanvas][bsub]overlay=x=(main_w-overlay_w)/2:y=(main_h-overlay_h)/2:format=rgb:eof_action=pass," + subUpload + "[sub];"
}

// fitsBitmapSubtitle reports whether the burn-in fits the subtitle canvas to
// the frame: only PGS, and only when the FFmpeg that runs the graph supports
// scale's reference input.
func fitsBitmapSubtitle(opts TranscodeOpts) bool {
	if opts.bitmapFitResolved {
		return opts.bitmapFit
	}
	return IsPGS(opts.SubtitleCodec) && scaleReferenceSupported(ResolveFFmpegPath(opts.FFmpegPath))
}

// resolveBitmapSubtitleFit records fitsBitmapSubtitle on a start's options, so
// the session's restarts keep the subtitle placement its first segments used.
func resolveBitmapSubtitleFit(opts TranscodeOpts) TranscodeOpts {
	opts.bitmapFitResolved = false
	opts.bitmapFit = bitmapBurnInActive(opts) && fitsBitmapSubtitle(opts)
	opts.bitmapFitResolved = true
	return opts
}

// bitmapSubtitleComposite overlays the decoded bitmap subtitle sub onto the CPU
// frames at the pad main. A PGS canvas keeps the disc's frame size, usually
// 1920x1080, while the frame can be smaller: an encode that cropped the black
// bars, or video already scaled to the target. So each subtitle frame is fitted
// inside the video frame, keeping its aspect ratio, and centered. The fit works
// in display proportions (rdar), so an anamorphic frame doesn't stretch the
// square-pixel canvas, and the subtitle is premultiplied before the scale so a
// downscaled edge doesn't darken. A canvas the size of the frame stays at 0,0.
// The fit sizes the subtitle from the video
// frame with scale's reference input, which needs FFmpeg 7.1 or later; with an
// older FFmpeg, PGS falls back to the plain overlay at 0,0, which other bitmap
// codecs always use. GPU composites (overlay_vaapi, overlay_opencl,
// overlay_cuda) fit PGS canvases via gpuBitmapSubtitleGraph.
func bitmapSubtitleComposite(opts TranscodeOpts, main, sub string) string {
	if !fitsBitmapSubtitle(opts) {
		return main + sub + "overlay=eof_action=pass"
	}
	return main + "split[bsmain][bsref];" +
		sub + "premultiply=inplace=1[bspre];" +
		"[bspre][bsref]scale=w='min(rw,iw*rw/(ih*rdar))':h='min(rh,ih*rdar*rh/iw)':eval=frame[bsub];" +
		"[bsmain][bsub]overlay=x=(main_w-overlay_w)/2:y=(main_h-overlay_h)/2:eof_action=pass:alpha=premultiplied"
}

// bitmapSubtitleScale returns the target scale filter to run before and after
// bitmapSubtitleComposite; at most one is non-empty. A fitted PGS track scales
// first, so its canvas is fitted at the encoder's input size. The plain overlay
// composites at the source size and scales after.
func bitmapSubtitleScale(opts TranscodeOpts) (before, after string) {
	scale := resolutionToScale(opts.TargetResolution)
	if scale == "" {
		return "", ""
	}
	if fitsBitmapSubtitle(opts) {
		return scale, ""
	}
	return "", scale
}

// joinFilters joins the non-empty filters of a chain with commas.
func joinFilters(filters ...string) string {
	var nonEmpty []string
	for _, f := range filters {
		if f != "" {
			nonEmpty = append(nonEmpty, f)
		}
	}
	return strings.Join(nonEmpty, ",")
}

// bitmapSubtitleGraph labels the main video [vmain] after filters, then
// composites the subtitle and runs tail, ending at [vout]. An empty main chain
// becomes null, so the composite always reads a labeled pad and a deinterlace
// prepended to [0:v:0] still feeds it.
func bitmapSubtitleGraph(opts TranscodeOpts, sub, filters, tail string) string {
	if filters == "" {
		filters = "null"
	}
	graph := "[0:v:0]" + filters + "[vmain];" + bitmapSubtitleComposite(opts, "[vmain]", sub)
	if tail != "" {
		graph += "," + tail
	}
	return graph + "[vout]"
}

// appendBitmapSubtitleBurnInArgs adds burn-in arguments for BITMAP subtitle
// codecs (PGS/VOBSUB/DVB). libass's subtitles= filter cannot render bitmap
// tracks, so the decoded subtitle stream is composited onto the video with an
// overlay in a -filter_complex graph (the "Plex route"). The graph's output
// pad [vout] replaces the raw video stream in stream mapping (see
// appendStreamSelectionArgs), so -vf must never be emitted alongside this.
//
// On both CPU and GPU paths a PGS track is scaled to the target first and its
// canvas fitted to the frame when FFmpeg supports it (see
// bitmapSubtitleComposite and gpuBitmapSubtitleGraph); other bitmap codecs
// overlay at the source resolution and scale after.
// eof_action=pass keeps the video flowing untouched once the subtitle stream
// ends instead of freezing the last overlay frame on screen.
//
// QSV/VAAPI composite on the GPU via overlay_vaapi and NVENC composites on the
// GPU via overlay_cuda (when probed on the configured CUDA device): the decoded
// video never leaves hardware memory, and only the small, low-frequency
// subtitle bitmap is uploaded. This avoids the full-frame GPU→CPU→GPU roundtrip
// a software overlay forces — that roundtrip runs below realtime on 1080p
// sources (~0.7x), starving the client, and can crash the QSV buffer path with
// SIGBUS. NVENC falls back to the CPU roundtrip only when overlay_cuda is
// unavailable or fails verification. See appendSubtitleBurnInArgs for the TEXT
// path, which must stay on CPU because libass is a software renderer.
func appendBitmapSubtitleBurnInArgs(args []string, opts TranscodeOpts) []string {
	// [0:s:N] indexes subtitle streams only, matching the si=N semantics of
	// the text path — SubtitleTrackIndex is the embedded subtitle ordinal.
	subInput := fmt.Sprintf("[0:s:%d]", opts.SubtitleTrackIndex)

	var graph string
	switch opts.HWAccel {
	case "qsv":
		if opts.SoftwareVideoDecode {
			graph = softwareDecodedBitmapBurnInGraph(opts, subInput, true)
			break
		}
		// GPU composite: upload only the subtitle bitmap, overlay it onto the
		// QSV video surface, then scale for the encoder. Frames stay on the
		// QSV device end-to-end (no VAAPI surface derivation, which deadlocks
		// against remote HLS inputs).
		graph = subInput + "format=bgra,hwupload[sub];" +
			"[0:v:0][sub]overlay_vaapi=eof_action=pass," + qsvScaleFilter(opts.TargetResolution) + "[vout]"
	case "vaapi":
		if opts.SoftwareVideoDecode {
			graph = softwareDecodedBitmapBurnInGraph(opts, subInput, false)
			break
		}
		// GPU composite: same as QSV but the frames stay on VAAPI through the
		// encoder, so no cross-device map is needed.
		graph = subInput + "format=bgra,hwupload[sub];" +
			"[0:v:0][sub]overlay_vaapi=eof_action=pass," + vaapiScaleFilter(opts.TargetResolution) + "[vout]"
	default:
		// NVENC and CPU: software overlay on CPU frames. Build the overlay
		// fragment (subtitle input + optional post-scale) once, then wire it into
		// the encode-specific pipeline.
		cpuFilters := subInput + "overlay=eof_action=pass"
		if scale := resolutionToScale(opts.TargetResolution); scale != "" {
			cpuFilters += "," + scale
		}
		if opts.HWAccel == transcodeHWNVENC && opts.SoftwareVideoDecode {
			// CPU-decoded frames need no download; upload the composite to the
			// configured CUDA device.
			graph = softwareDecodedBitmapBurnInGraph(opts, subInput, false)
		} else if opts.HWAccel == transcodeHWNVENC {
			// Download to CPU for the overlay, then re-upload to CUDA.
			graph = "[0:v:0]" + hwSurfaceToCPUFilter(opts) + "[vmain];[vmain]" + cpuFilters +
				",format=nv12,hwupload_cuda[vout]"
		} else {
			// CPU encoding: overlay directly on decoded frames.
			graph = "[0:v:0]" + cpuFilters + "[vout]"
		}
		if nvencGPUOverlayActive(opts) {
			// GPU composite on CUDA: normalize NV12/P010LE decoded surfaces to
			// YUV420P (overlay_cuda takes a YUVA420P overlay only over YUV420P),
			// composite on GPU, then convert back to NV12 for NVENC. A fitted
			// graph converts to YUV420P itself, after its split.
			fit := fitsBitmapSubtitle(opts)
			var mainPrefix, postTail string
			if fit {
				mainPrefix = nvencFittedMainFilter(opts.TargetResolution)
				postTail = nvencScaleFilter("")
			} else {
				mainPrefix = nvencOverlayFormatFilter
				postTail = nvencScaleFilter(opts.TargetResolution)
			}
			graph = gpuBitmapSubtitleGraph(mainPrefix, subInput, cudaBitmapSubtitleUploadFilter, overlayCUDAFilter, postTail, fit)
			break
		}
		// Fallback when overlay_cuda is unavailable or fails verification:
		// download to CPU for software overlay, then re-upload to CUDA.
		before, after := bitmapSubtitleScale(opts)
		graph = bitmapSubtitleGraph(opts, subInput, joinFilters(hwSurfaceToCPUFilter(opts), before),
			joinFilters(after, "format=nv12,hwupload"))
	default:
		// CPU encoding: overlay directly on decoded frames.
		before, after := bitmapSubtitleScale(opts)
		graph = bitmapSubtitleGraph(opts, subInput, before, after)
	}

	return append(args, "-filter_complex", graph)
}

// softwareDecodedBitmapBurnInGraph composites decoded CPU frames and uploads
// the finished NV12 frames for the hardware encoder. It is the Hi10 AVC
// counterpart of the all-hardware overlay_vaapi graph above.
func softwareDecodedBitmapBurnInGraph(opts TranscodeOpts, subInput string, qsv bool) string {
	filters := subInput + "overlay=eof_action=pass"
	if scale := resolutionToScale(opts.TargetResolution); scale != "" {
		filters += "," + scale
	}
	filters += ",format=nv12,hwupload"
	if qsv {
		filters += ",hwmap=derive_device=qsv,format=qsv"
	}
	return "[0:v:0]format=yuv420p[vmain];[vmain]" + filters + "[vout]"
}

// knownScaleProfile limits the faster paths to tested AVC and HEVC
// profiles at their corresponding bit depths.
func knownScaleProfile(opts TranscodeOpts) bool {
	profile := normalizeVideoProfile(opts.SourceVideoProfile)
	switch normalizeCodecV3(opts.SourceVideoCodec) {
	case transcodeCodecH264:
		return opts.SourceVideoBitDepth == 8 && (profile == "baseline" || profile == "constrainedbaseline" || profile == "main" || profile == "high")
	case transcodeCodecHEVC:
		return (opts.SourceVideoBitDepth == 8 && profile == "main") || (opts.SourceVideoBitDepth == 10 && profile == "main10")
	default:
		return false
	}
}

// sdrTextDownscaleSize accepts only known 4:2:0 decode profiles. Bit depth
// alone also matches HEVC range extensions, whose 4:2:2 and 4:4:4 surfaces
// the Silo scalers do not support. Interlaced sources need bwdif first.
func sdrTextDownscaleSize(opts TranscodeOpts) (width, height int, ok bool) {
	if opts.ToneMapMode != "" || opts.preparedFileEncode || opts.softwareEncode || opts.SoftwareVideoDecode || opts.gpuDecodeFailed ||
		opts.gpuSubtitleScaleFailed || !opts.SourceVideoProgressive || !textSubtitleBurnInActive(opts) ||
		opts.SourceVideoWidth <= 0 || opts.SourceVideoWidth%2 != 0 || opts.SourceVideoHeight%2 != 0 {
		return 0, 0, false
	}
	height, ok = scaleTargetHeight(opts.TargetResolution)
	if !ok || height >= opts.SourceVideoHeight {
		return 0, 0, false
	}
	if !knownScaleProfile(opts) {
		return 0, 0, false
	}
	// Both hardware paths disable autorotation. Pass the planned width
	// explicitly because older Silo scalers round w=-2 differently.
	width = scaledEvenWidth(opts.SourceVideoWidth, opts.SourceVideoHeight, height)
	return width, height, width > 0
}

// appendSubtitleBurnInArgs scales before rendering text so libass sees
// the final frame size. Bitmap tracks have a separate overlay graph.
func appendSubtitleBurnInArgs(args []string, opts TranscodeOpts) []string {
	scale := resolutionToScale(opts.TargetResolution)
	subFilter := textSubtitleFilter(opts)
	width, height, downscale := sdrTextDownscaleSize(opts)

	switch opts.HWAccel {
	case transcodeHWQSV, transcodeHWVAAPI:
		input := "format=yuv420p"
		if !opts.SoftwareVideoDecode {
			input = hwSurfaceToCPUFilter(opts)
			if downscale && opts.HWAccel == transcodeHWQSV {
				switch opts.sdrCaps.qsvSubtitleScale {
				case sdrCapYes:
					input = qsvSubtitleScaleFilter(tonemap.SurfaceDownloadPixelFormat(opts.SourceVideoBitDepth), width, height)
					scale = ""
				case qsvSubtitleVAAPI:
					input, scale = arcSubtitleScaleFilter, ""
				}
				// Both dimensions are fixed. An automatic software scaler cannot
				// accept QSV frames when a size change rebuilds the graph.
				if scale == "" {
					args = append(args, "-noautoscale")
				}
			}
		}
		upload := "format=nv12,hwupload"
		if opts.HWAccel == transcodeHWQSV {
			upload += ",hwmap=derive_device=qsv,format=qsv"
		}
		return append(args, "-vf", joinFilters(input, scale, subFilter, upload))
	case transcodeHWNVENC:
		if opts.SoftwareVideoDecode {
			// CPU-decoded frames need no download. The generic hwupload filter
			// targets the configured CUDA device.
			return append(args, "-vf", joinFilters("format=yuv420p", scale, subFilter, "format=nv12,hwupload"))
		}
		gpuText := nvencGPUTextSubtitleActive(opts)
		if downscale && siloScaleCUDAActive(opts) {
			// Even when the GPU compositor failed, only download the
			// scaled NV12 frame for the software compositor.
			scale = formatNVENCSDRScale(true, fmt.Sprintf("w=%d:h=%d", width, height))
			if !gpuText {
				return append(args, "-vf", joinFilters(scale, "hwdownload,format=nv12", subFilter, "format=nv12,hwupload"))
			}
		} else if gpuText {
			scale = nvencScaleFilter(opts.TargetResolution)
		} else {
			return append(args, "-vf", joinFilters(hwSurfaceToCPUFilter(opts), scale, subFilter, "format=nv12,hwupload"))
		}
		return append(args, "-vf", joinFilters(scale, namedTextSubtitleFilter(siloSubtitlesCUDAFilterName, opts)))
	case transcodeHWVideoToolbox:
		if vtGPUTextSubtitleActive(opts) {
			vtSub := namedTextSubtitleFilter(siloSubtitlesVTFilterName, opts)
			if height, ok := scaleTargetHeight(opts.TargetResolution); ok {
				if siloScaleVTActive(opts) {
					vtSub = fmt.Sprintf("%s=w=-2:h=%d:format=nv12:kernel=lanczos3,%s", siloScaleVTFilterName, height, vtSub)
				} else {
					vtSub = fmt.Sprintf("scale_vt=w=-2:h=%d,%s", height, vtSub)
				}
			}
			return append(args, "-vf", vtSub)
		}
	}
	return append(args, "-vf", joinFilters(scale, subFilter))
}

// resolutionToScale returns an ffmpeg scale filter string for the target resolution.
func resolutionToScale(res string) string {
	if height, ok := scaleTargetHeight(res); ok {
		return fmt.Sprintf("scale=-2:%d", height)
	}
	return ""
}

// qsvScaleFilter returns the pure-QSV scale filter with optional resolution
// scaling. Width must use -1 (keep aspect) rather than -2: the iHD driver
// rejects scale_qsv auto-width values below -1 ("Size values less than -1 are
// not acceptable"), so the filter fails to configure and no segment is ever
// produced.
// scaleTargetHeight parses a target resolution label into the output height
// the scale filters produce: a ladder label such as "1080p" or an exact
// box-fit height such as "800p" for a cinema-aspect download, or the short
// frame an unusually wide source fits to. Odd heights, which 4:2:0 output
// cannot take, and heights above 4320 leave the source unscaled, as unknown
// labels always have.
func scaleTargetHeight(res string) (int, bool) {
	label := strings.ToLower(strings.TrimSpace(res))
	digits, ok := strings.CutSuffix(label, "p")
	if !ok {
		return 0, false
	}
	height, err := strconv.Atoi(digits)
	if err != nil || height < 2 || height > 4320 || height%2 != 0 {
		return 0, false
	}
	return height, true
}

// vaapiNV12Filter converts VAAPI frames to NV12 without scaling.
const vaapiNV12Filter = "scale_vaapi=format=nv12"

// qsvScaleFilter returns the VAAPI→QSV filter chain with optional resolution scaling.
func qsvScaleFilter(res string) string {
	return qsvScaleFilterWithMapMode(res, "")
}

func qsvScaleFilterWithMapMode(res, mapMode string) string {
	hwmap := "hwmap=derive_device=qsv"
	if mapMode != "" {
		hwmap += ":mode=" + mapMode
	}

	switch res {
	case "2160p":
		// min(2160,ih) mirrors vaapiScaleFilter: a 2160p target must not
		// upscale a shorter source (for example a 1440p version) that reached
		// this path without the planner's source-height clamp.
		return "scale_vaapi=w=-2:h=min(2160\\,ih):format=nv12," + hwmap + ",format=qsv"
	case "1080p":
		return "scale_vaapi=w=-2:h=1080:format=nv12," + hwmap + ",format=qsv"
	case "720p":
		return "scale_vaapi=w=-2:h=720:format=nv12," + hwmap + ",format=qsv"
	case "480p":
		return "scale_vaapi=w=-2:h=480:format=nv12," + hwmap + ",format=qsv"
	case transcodeResolution420p:
		return "scale_vaapi=w=-2:h=420:format=nv12," + hwmap + ",format=qsv"
	case transcodeResolution328p:
		return "scale_vaapi=w=-2:h=328:format=nv12," + hwmap + ",format=qsv"
	default:
		// The ladder fit can name an exact height (a 3840x1600 film at the
		// 1080p class encodes 1920x800): scale it like a named rung instead
		// of passing the source through at full size.
		if height, ok := scaleTargetHeight(res); ok {
			return fmt.Sprintf("scale_vaapi=w=-2:h=%d:format=nv12,", height) + hwmap + ",format=qsv"
		}
		return vaapiNV12Filter + "," + hwmap + ",format=qsv"
	}
}

// qsvToneMapScaleFilter maps VAAPI tone-map output with read/write access. The default
// read-only mapping succeeds for synthetic upload probes but fails against
// real decoded HEVC surfaces on Intel with ENOSYS during the first frame.
func qsvToneMapScaleFilter(res string) string {
	return qsvScaleFilterWithMapMode(res, "read+write")
}

// qsvToneMapTailFilter maps VAAPI tone-map output onto the QSV encoder device.
// When the target height is not below the source height the full-frame
// scale_vaapi is a no-op, so a map-only tail avoids one shader pass over every
// frame. A real reduction keeps the scale. Unknown dimensions keep the
// established filter so no driver interop step is skipped blindly.
func qsvToneMapTailFilter(opts TranscodeOpts) string {
	targetHeight := resolutionHeightV3(opts.TargetResolution)
	if targetHeight > 0 && opts.SourceHeight > 0 && targetHeight >= opts.SourceHeight {
		return "hwmap=derive_device=qsv:mode=read+write,format=qsv"
	}
	return qsvToneMapScaleFilter(opts.TargetResolution)
}

// qsvVPPInputScaleFilter scales frames already mapped to the QSV device with
// the media-engine VPP scaler. Width must use -1 rather than -2: the iHD driver
// rejects any auto-width below -1 ("Size values less than -1 are not
// acceptable"), the same constraint qsvScaleFilter documents for scale_qsv.
func qsvVPPInputScaleFilter(res string) string {
	switch res {
	case "2160p":
		return "vpp_qsv=w=-1:h=min(2160\\,ih):format=nv12"
	case "1080p":
		return "vpp_qsv=w=-1:h=1080:format=nv12"
	case "720p":
		return "vpp_qsv=w=-1:h=720:format=nv12"
	case "480p":
		return "vpp_qsv=w=-1:h=480:format=nv12"
	case transcodeResolution420p:
		return "vpp_qsv=w=-1:h=420:format=nv12"
	case transcodeResolution328p:
		return "vpp_qsv=w=-1:h=328:format=nv12"
	default:
		// Exact ladder-fit heights scale here too; width stays -1: the iHD
		// driver rejects scale_qsv auto-width values below -1.
		if height, ok := scaleTargetHeight(res); ok {
			return fmt.Sprintf("vpp_qsv=w=-1:h=%d:format=nv12", height)
		}
		return "vpp_qsv=format=nv12"
	}
}

func qsvSoftwareDecodeFilter(res string) string {
	cpuFilters := ""
	if scale := resolutionToScale(res); scale != "" {
		cpuFilters = scale + ","
	}
	// High 10 AVC is decoded on the CPU. Scale those software frames before
	// upload, matching the proven text-subtitle path; uploading first and then
	// invoking scale_vaapi can leave the VAAPI/QSV graph alive without ever
	// producing its initial HLS window.
	return cpuFilters + "format=nv12,hwupload,hwmap=derive_device=qsv,format=qsv"
}

// vaapiScaleFilter keeps VAAPI frames in hardware and converts them to a
// browser-compatible encoder format. Using the CPU scale filter on VAAPI frames
// causes FFmpeg auto_scale format-negotiation failures.
func vaapiScaleFilter(res string) string {

	switch res {
	case "2160p":
		return "scale_vaapi=w=-2:h=min(2160\\,ih):format=nv12"
	case "1080p":
		return "scale_vaapi=w=-2:h=1080:format=nv12"
	case "720p":
		return "scale_vaapi=w=-2:h=720:format=nv12"
	case "480p":
		return "scale_vaapi=w=-2:h=480:format=nv12"
	case transcodeResolution420p:
		return "scale_vaapi=w=-2:h=420:format=nv12"
	case transcodeResolution328p:
		return "scale_vaapi=w=-2:h=328:format=nv12"
	default:
		// Exact ladder-fit heights (see qsvScaleFilterWithMapMode).
		if height, ok := scaleTargetHeight(res); ok {
			return fmt.Sprintf("scale_vaapi=w=-2:h=%d:format=nv12", height)
		}
		return vaapiNV12Filter
	}
}

func vaapiSoftwareDecodeFilter(res string) string {
	cpuFilters := ""
	if scale := resolutionToScale(res); scale != "" {
		cpuFilters = scale + ","
	}
	return cpuFilters + "format=nv12,hwupload"
}

func nvencScaleFilter(res string) string {
	if height, ok := scaleTargetHeight(res); ok {
		return fmt.Sprintf("scale_cuda=w=-2:h=%d:format=nv12", height)
	}
	return "scale_cuda=format=nv12"
}

// nvencFittedMainFilter scales CUDA video to the target resolution ahead of a
// fitted bitmap subtitle overlay, or returns nothing when there is no target.
func nvencFittedMainFilter(res string) string {
	if _, ok := scaleTargetHeight(res); !ok {
		return ""
	}
	return nvencScaleFilter(res)
}

// nvencOverlayFormatFilter converts CUDA video surfaces (nv12 or p010le) to
// yuv420p on the GPU, the only main format overlay_cuda accepts under a
// yuva420p overlay.
const nvencOverlayFormatFilter = "scale_cuda=format=yuv420p"

// filterPathReplacer escapes special characters in file paths for ffmpeg filter syntax.
var filterPathReplacer = strings.NewReplacer(
	"\\", "\\\\",
	"'", "'\\''",
	"[", "\\[",
	"]", "\\]",
	";", "\\;",
	",", "\\,",
)

// escapeFilterPath escapes special characters in file paths for ffmpeg filter syntax.
func escapeFilterPath(path string) string {
	return filterPathReplacer.Replace(path)
}

const subtitleFilterAliasName = "subtitle-source.media"

// prepareSubtitleFilterInput avoids passing the library filename through
// FFmpeg's nested filter parsers. In particular, an apostrophe can be consumed
// by the filtergraph parser even after it was escaped for the subtitles filter.
// A stable alias in the session directory keeps the media input unchanged and
// is retained for seek restarts with the rest of TranscodeOpts.
// textSubtitleFilter is the libass subtitles filter of a text burn-in: the
// staged track, the only stream of its file, with its fonts, or else the
// track's index in the media file.
func textSubtitleFilter(opts TranscodeOpts) string {
	return namedTextSubtitleFilter("subtitles", opts)
}

func namedTextSubtitleFilter(filterName string, opts TranscodeOpts) string {
	if opts.subtitleFilterFontsDir != "" {
		return fmt.Sprintf("%s=filename='%s':fontsdir='%s'",
			filterName, escapeFilterPath(opts.subtitleFilterInputPath), escapeFilterPath(opts.subtitleFilterFontsDir))
	}
	subtitleInputPath := opts.InputPath
	if opts.subtitleFilterInputPath != "" {
		subtitleInputPath = opts.subtitleFilterInputPath
	}
	return fmt.Sprintf("%s=filename='%s':si=%d", filterName, escapeFilterPath(subtitleInputPath), opts.SubtitleTrackIndex)
}

// prepareSubtitleFilterInput gives the libass subtitles filter of a text
// burn-in its input. It stages the track on its own first
// (stageBurnInSubtitle), because given the media file libass reads all of it
// before the first frame. When the track can't be staged, the filter reads
// the media file through a stable alias in the session directory, which
// avoids passing the library filename through FFmpeg's nested filter
// parsers: an apostrophe can be consumed by the filtergraph parser even after
// it was escaped for the subtitles filter. Both are retained for seek
// restarts with the rest of TranscodeOpts.
func prepareSubtitleFilterInput(ctx context.Context, opts *TranscodeOpts) error {
	if !opts.SubtitleBurnIn || opts.SubtitleTrackIndex < 0 || NeedsBurnIn(opts.SubtitleCodec) {
		return nil
	}

	staged, err := stageBurnInSubtitle(ctx, *opts)
	if err == nil {
		opts.subtitleFilterInputPath = staged.trackPath
		opts.subtitleFilterFontsDir = staged.fontsDir
		return nil
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	slog.InfoContext(ctx, "burn-in subtitle not staged; libass reads the media file",
		"component", "playback", "playback_session_id", opts.SessionID, "subtitle_track", opts.SubtitleTrackIndex, "error", err)
	opts.subtitleFilterFontsDir = ""

	aliasPath := filepath.Join(opts.OutputDir, subtitleFilterAliasName)
	createdAlias := false
	// InputPath is fspath-encoded; the link must point at the real file name.
	target, err := fspath.Readlink(aliasPath)
	switch {
	case err == nil:
		if target != opts.InputPath {
			return fmt.Errorf("prepare subtitle filter input: alias targets unexpected source")
		}
	case errors.Is(err, os.ErrNotExist):
		if err := os.Symlink(fspath.Decode(opts.InputPath), aliasPath); err != nil {
			return fmt.Errorf("prepare subtitle filter input: %w", err)
		}
		createdAlias = true
	default:
		return fmt.Errorf("prepare subtitle filter input: inspect alias: %w", err)
	}

	// libass opens subtitleFilterInputPath through avformat_open_input without
	// inheriting FFmpeg's -format_whitelist or -protocol_whitelist. Verify the
	// alias itself probes as an admitted container before handing it to libass.
	if _, statErr := fspath.Stat(opts.InputPath); statErr == nil {
		if err := validateSubtitleFilterFallbackInput(ctx, opts.FFmpegPath, aliasPath); err != nil {
			if createdAlias {
				_ = os.Remove(aliasPath)
			}
			return fmt.Errorf("prepare subtitle filter input: %w", err)
		}
	}

	opts.subtitleFilterInputPath = aliasPath
	return nil
}

const (
	subtitleFilterFallbackProbeTimeout = 10 * time.Second
	ffmpegProtocolWhitelistArg         = "-protocol_whitelist"
	ffmpegFormatWhitelistArg           = "-format_whitelist"
	ffmpegProtocolFile                 = "file"
	ffmpegProtocolPipe                 = "pipe"
	ffmpegConcatDemuxer                = "concat"
)

// localMediaInputRestrictions holds a local FFmpeg input to the file protocol
// and the cataloged container demuxers (mediacontainer.FormatWhitelist).
func localMediaInputRestrictions() []string {
	return []string{ffmpegProtocolWhitelistArg, ffmpegProtocolFile, ffmpegFormatWhitelistArg, mediacontainer.FormatWhitelist()}
}

// validateSubtitleFilterFallbackInput checks that aliasPath probes under the
// file protocol and cataloged container demuxers before libass opens it.
func validateSubtitleFilterFallbackInput(ctx context.Context, ffmpegPath, aliasPath string) error {
	probeCtx, cancel := context.WithTimeout(ctx, subtitleFilterFallbackProbeTimeout)
	defer cancel()
	ffprobeBin := ffprobePathFromFFmpeg(ResolveFFmpegPath(ffmpegPath))
	args := append([]string{
		"-v", "error",
		"-show_entries", "format=format_name",
		"-of", "default=noprint_wrappers=1:nokey=1",
	}, localMediaInputRestrictions()...)
	args = append(args, aliasPath)
	cmd := fspath.CommandContext(probeCtx, ffprobeBin, args...)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return fmt.Errorf("source container format rejected: %w (stderr: %s)", err, truncateStderr(stderr.String()))
	}
	formatName := strings.TrimSpace(string(out))
	if !mediacontainer.AdmitsFormat(formatName) {
		return fmt.Errorf("source container format %q is not admitted", formatName)
	}
	return nil
}

// minManifestSegments is the startup lead for reconstructed generations that
// do not carry FastStart.
const minManifestSegments = 3

// minCopyManifestSegments is the startup lead for codec-copy sessions.
// Copying video while transcoding only audio can produce startup files far
// faster than real-time encoding, so waiting for 3 full segments adds
// unnecessary latency at playback start.
const minCopyManifestSegments = 1

// minFreshHardwareStartupSegments is the startup lead for fresh live starts on
// a hardware encoder. Once one full 2-second segment is flushed and renamed on
// disk, hardware fallback checks have passed, and the encoder runs far enough
// ahead of real time that the player does not catch up with it.
const minFreshHardwareStartupSegments = 1

// minFreshSoftwareStartupSegments normally keeps one segment of headroom for a fresh
// CPU encode. A heavy CPU encode (4K tone mapping, bitmap burn-in) runs close
// to real time, so with a one-segment lead the player would stall on the next
// segments instead of waiting a little longer for the first frame.
const minFreshSoftwareStartupSegments = 2

func startupSegmentRequirement(opts TranscodeOpts) int {
	if strings.EqualFold(opts.TargetCodecVideo, "copy") {
		return minCopyManifestSegments
	}
	if opts.FastStart {
		switch opts.HWAccel {
		case transcodeHWQSV, transcodeHWVAAPI, transcodeHWNVENC, transcodeHWVideoToolbox:
			return minFreshHardwareManifestSegments
		}
	}
	return minManifestSegments
}

// GetManifest returns the HLS m3u8 manifest content.
// It returns ErrManifestNotReady if the manifest does not yet contain enough
// segments for reliable HLS playback (see minManifestSegments).
func (s *TranscodeSession) GetManifest() ([]byte, error) {
	return s.getManifest(false)
}

var errFinalPlaylistPending = fmt.Errorf("%w: waiting for the final encoder status", ErrManifestNotReady)

// getManifest implements GetManifest. With currentGeneration set, the
// stream.m3u8 an earlier generation left in a reused output directory is
// treated as absent: it says nothing about whether this process can produce
// output. The check compares file identity rather than timestamps, so a
// filesystem whose clock differs from this host's cannot hide fresh output.
func (s *TranscodeSession) getManifest(currentGeneration bool) ([]byte, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	manifestPath := filepath.Join(s.outputDir, "stream.m3u8")
	var inherited os.FileInfo
	if currentGeneration {
		inherited = s.inheritedManifest
	}
	data, _, err := readManifestFile(manifestPath, inherited)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, s.startupMediaErrorLocked()
		}
		return nil, fmt.Errorf("read manifest: %w", err)
	}

	// An encoder can exit cleanly after writing audio but no pictures.
	// Accept a short final segment only if this generation produced media.
	if currentGeneration && s.opts.FastStart && !s.opts.AudioOnly && !audiobookHLS(s.opts) && !strings.EqualFold(s.opts.TargetCodecVideo, "copy") {
		// FFmpeg can flush a final playlist before reporting a failure.
		// With partial_hls it can instead leave the last complete cut.
		// A failed generation cannot establish readiness in either case.
		if s.running && bytes.HasSuffix(bytes.TrimSpace(data), []byte("\n#EXT-X-ENDLIST")) {
			return nil, errFinalPlaylistPending
		}
		if s.waitErr != nil || !positiveFirstDuration(data) || (!s.running && !startupFilesReady(data, s.outputDir, 1)) {
			return nil, s.startupMediaErrorLocked()
		}
	}

	requiredSegments := startupSegmentRequirement(s.opts)

	// A copy-mode manifest with a zero TARGETDURATION or non-positive EXTINF
	// durations is broken output, not playable media: fail fast with the
	// validation error so the broken fixture surfaces "invalid copy playback
	// manifest" instead of "manifest not ready after 30s". This runs before
	// the readiness gate because a zero-duration playlist can never satisfy
	// it: without the fail-fast it would block for ManifestStartupTimeout.
	// It also runs when the session stopped before the readiness check so
	// broken output from a finished-but-invalid transcode cannot leak to the
	// player either.
	if startupCopyManifestIsBroken(data) {
		if err := validateCopyPlaybackManifest(data); err != nil {
			return nil, fmt.Errorf("invalid copy playback manifest: %w", err)
		}
	}

	// Wait until enough startup media exists before serving. Counting #EXTINF
	// lines alone is not enough for FFmpeg's live-written manifest because the
	// playlist can reference copy-mode segments before the files are fully
	// flushed to disk, especially on resumed sessions with a non-zero media
	// sequence. Requiring the referenced startup files prevents the browser from
	// stalling on its very first segment fetch.
	if s.running && !startupFilesReady(data, s.outputDir, requiredSegments) {
		if requiredSegments != minFreshSoftwareStartupSegments || !s.fastSoftwareSegment(data, min(runtime.NumCPU(), runtime.GOMAXPROCS(0))) {
			return nil, ErrManifestNotReady
		}
	}
	if strings.EqualFold(s.opts.TargetCodecVideo, "copy") {
		if err := validateCopyPlaybackManifest(data); err != nil {
			return nil, fmt.Errorf("invalid copy playback manifest: %w", err)
		}
	}
	// Only readiness reads are gated on decoded video (see
	// videoFramesVerdictLocked): a manifest re-read for a session that already
	// served one must keep its prompt answer while a replacement warms up.
	if currentGeneration || !s.manifestServed {
		if err := s.videoFramesVerdictLocked(data, time.Now()); err != nil {
			return nil, err
		}
	}

	return data, nil
}

// startupMediaErrorLocked preserves the exit diagnostics used to choose
// the next decoder or compositor. The caller holds s.mu.
func (s *TranscodeSession) startupMediaErrorLocked() error {
	if s.running || s.restarting != nil {
		return ErrManifestNotReady
	}
	if s.waitErr == nil {
		return ErrTranscodeFailed
	}
	if s.stderr != nil {
		retained := s.stderr.String()
		if stderr := truncateStderr(retained); stderr != "" {
			return classifyGenerationFailure(fmt.Errorf("%w: %w (stderr: %s)", ErrTranscodeFailed, s.waitErr, stderr), s.opts, retained)
		}
	}
	return fmt.Errorf("%w: %w", ErrTranscodeFailed, s.waitErr)
}

// A single frame can have a positive duration even when TARGETDURATION
// rounds to zero. Read just the first entry of a potentially long playlist.
func positiveFirstDuration(data []byte) bool {
	for line := range bytes.SplitSeq(data, []byte("\n")) {
		line = bytes.TrimSpace(line)
		if value, found := bytes.CutPrefix(line, []byte("#EXTINF:")); found {
			duration, _, _ := bytes.Cut(value, []byte(","))
			seconds, err := strconv.ParseFloat(string(bytes.TrimSpace(duration)), 64)
			return err == nil && seconds > 0 && !math.IsInf(seconds, 1)
		}
		if len(line) != 0 && line[0] != '#' {
			break
		}
	}
	return false
}

// statManifest returns the output directory's current stream.m3u8, or nil.
func statManifest(outputDir string) os.FileInfo {
	if outputDir == "" {
		return nil
	}
	info, err := os.Stat(filepath.Join(outputDir, "stream.m3u8"))
	if err != nil {
		return nil
	}
	return info
}

// Limit the size hint and the retained playlist. FFmpeg's 50,000 ordinary
// segment entries fit in this budget. Larger playlists still parse normally.
const maxCachedManifestBytes = 2 << 20

// readManifestFile reads a playlist and its metadata from the same descriptor.
// When the open file is still inherited,
// it reports os.ErrNotExist without reading the old playlist, which a startup
// wait would otherwise read in full on every check. The comparison uses the
// open file: FFmpeg replaces the playlist by rename, so a separate Stat by path
// could describe a newer file than the bytes returned and let an inherited
// playlist pass as current.
func readManifestFile(path string, inherited os.FileInfo) ([]byte, os.FileInfo, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, nil, err
	}
	defer func() { _ = f.Close() }()
	info, err := f.Stat()
	if err != nil {
		return nil, nil, err
	}
	if inherited != nil && sameManifestFile(info, inherited) {
		return nil, info, os.ErrNotExist
	}
	// Size the read from the open playlist. Allow ReadFrom's final EOF
	// probe without growing the buffer again.
	var data bytes.Buffer
	data.Grow(int(min(info.Size(), maxCachedManifestBytes)) + bytes.MinRead)
	_, err = data.ReadFrom(f)
	return data.Bytes(), info, err
}

// sameManifestFile reports whether current is still the inherited playlist.
// Size and modification time guard against the filesystem reusing the old
// inode for a later rename.
func sameManifestFile(current, inherited os.FileInfo) bool {
	return os.SameFile(current, inherited) &&
		current.Size() == inherited.Size() &&
		current.ModTime().Equal(inherited.ModTime())
}

// outputPollInterval is the pause between checks while a request waits for
// FFmpeg output. FFmpeg tells the server nothing when it renames a finished
// segment into place or rewrites the playlist, so a finished file can go
// unnoticed for up to one interval. Every transcoded startup and seek waits on
// output at least once. A check opens or stats one file, or reads the playlist
// and stats its startup segments, so a short interval costs little.
const outputPollInterval = 10 * time.Millisecond

// WaitForManifestContext polls until the manifest is ready for playback or the
// timeout expires. It keeps the initial request open long enough for FFmpeg to
// write the first safe playback window instead of forcing the client to race a
// 503. It returns ctx.Err() as soon as ctx ends, and does not stop FFmpeg.
func (s *TranscodeSession) WaitForManifestContext(ctx context.Context, timeout time.Duration) ([]byte, error) {
	return s.waitForManifest(ctx, timeout, false)
}

// WaitForGenerationManifest is WaitForManifestContext for startup readiness: it
// accepts only a manifest the current FFmpeg generation wrote. A reconstruct
// or replacement that reuses an output directory still holds the previous
// generation's stream.m3u8 and segments, which would otherwise report a
// process that exited without output as ready.
func (s *TranscodeSession) WaitForGenerationManifest(timeout time.Duration) ([]byte, error) {
	return s.WaitForGenerationManifestContext(context.Background(), timeout)
}

// WaitForGenerationManifestContext is WaitForGenerationManifest with an owner deadline.
func (s *TranscodeSession) WaitForGenerationManifestContext(ctx context.Context, timeout time.Duration) ([]byte, error) {
	manifest, _, err := s.waitForManifestPolls(ctx, timeout, true)
	return manifest, err
}

// waitForManifest is the historical (manifest, error) form of the poll loop. It
// wraps waitForManifestPolls and drops the count, so existing callers are
// unchanged.
func (s *TranscodeSession) waitForManifest(ctx context.Context, timeout time.Duration, currentGeneration bool) ([]byte, error) {
	manifest, _, err := s.waitForManifestPolls(ctx, timeout, currentGeneration)
	return manifest, err
}

// waitForManifestPolls polls until the manifest is ready, the owner context
// ends, or timeout expires, reporting how many polls it ran. The count is
// observation only; every exit carries the same result the wait always
// produced.
func (s *TranscodeSession) waitForManifestPolls(ctx context.Context, timeout time.Duration, currentGeneration bool) ([]byte, int, error) {
	deadline := time.After(timeout)
	ready := s.firstPlaylist
	if s.copyGroups != nil {
		ready = s.copyGroups.firstSegmentReady()
	}
	copyOnly := s.copyGroups == nil && s.IsCopyVideo()
	var nextPoll <-chan time.Time
	for poll := 0; ; {
		manifest, err := s.getManifest(currentGeneration)
		if err == nil {
			return manifest, polls, nil
		}

		// A revoked generation surfaces its decode verdict here instead of
		// the deadline's generic startup timeout — but only for virtual
		// inputs. Virtual rotation needs the verdict pre-commit (it is the
		// only path that substitutes another provider candidate), while a
		// local file commits and recovers through the replan software path,
		// which requires the committed session the verdict must not preempt.
		// The production SPS/PPS incident decayed through this exact wait.
		// The check runs every 100ms tick alongside the manifest stat, so a
		// verdict surfaces within one tick without any notification channel.
		//
		// The verdict outranks every other wait outcome, including the
		// process teardown that confirmation itself starts: reaping the
		// rejected generation makes getManifest report the killed process
		// ("transcode process failed: signal: killed") on the next poll. If
		// that generic error were returned first, the caller would rotate the
		// transport silently instead of surfacing ErrSourceDecodeRejected to
		// the candidate-rotation loop.
		s.mu.Lock()
		virtualInput := isVirtualInputPath(s.opts.CanonicalInputPath)
		s.mu.Unlock()
		if virtualInput && s.IsSourceRejected() {
			return nil, polls, ErrSourceDecodeRejected
		}
		if !errors.Is(err, ErrManifestNotReady) {
			return nil, polls, err
		}

		// An ordinary remux can publish between early checks. Split only
		// the second and third intervals, then resume the regular cadence.
		// A wakeup must not postpone a check if the media is still missing.
		if nextPoll == nil {
			delay := outputPollInterval
			if copyOnly && poll >= 1 && poll <= 4 {
				delay /= 2
			}
			nextPoll = time.After(delay)
			poll++
		}
		select {
		case <-ctx.Done():
			return nil, polls, ctx.Err()
		case <-deadline:
			// A clean exit may land between the final poll and the
			// deadline. Recheck once without waiting on exit logging.
			if errors.Is(err, errFinalPlaylistPending) && ctx.Err() == nil && !s.IsRunning() {
				return s.getManifest(true)
			}
			return nil, s.manifestTimeoutError(timeout)
		case <-ready:
			ready = nil
		case <-nextPoll:
			nextPoll = nil
		}
	}
}

// isVirtualInputPath reports whether an ffmpeg input path names a virtual
// catalog source. Virtual playback carries the virtual:// URI in
// CanonicalInputPath while InputPath points at the loopback relay, so only
// the canonical path identifies it.
func isVirtualInputPath(path string) bool {
	return strings.HasPrefix(strings.ToLower(strings.TrimSpace(path)), "virtual://")
}

// BuildPlaybackManifest returns the manifest we should expose to clients.
//
// Copy-video sessions expose their keyframe plan or FFmpeg's real manifest, so
// the playlist timing matches the variable-length fragments FFmpeg actually
// writes and, without a plan, the seekable window reflects what FFmpeg has
// produced so far. Encoded transcodes
// use the synthetic full VOD manifest only while its segment count is bounded;
// longer media uses FFmpeg's real sliding playlist.
//
// A session with a subtitle rendition answers its multivariant playlist, or
// the media playlist rawQuery selects (see buildSubtitleRenditionPlaylist).
//
// A rawQuery longer than maxManifestQueryBytes, or one that would make the
// playlist larger than maxManifestBytes, is ErrManifestQueryTooLong.
func (s *TranscodeSession) BuildPlaybackManifest(segPrefix, rawQuery string) ([]byte, error) {
	return s.BuildPlaybackManifestContext(context.Background(), segPrefix, rawQuery)
}

// BuildPlaybackManifestContext stops waiting for FFmpeg output when ctx
// ends. The process remains available to other readers.
func (s *TranscodeSession) BuildPlaybackManifestContext(ctx context.Context, segPrefix, rawQuery string) ([]byte, error) {
	rawQuery, err := manifestQuery(rawQuery)
	if err != nil {
		return nil, err
	}
	return s.buildPlaybackManifest(ctx, segPrefix, rawQuery)
}

// buildPlaybackManifest is BuildPlaybackManifest for a query manifestQuery
// has already accepted.
func (s *TranscodeSession) buildPlaybackManifest(ctx context.Context, segPrefix, rawQuery string) ([]byte, error) {
	if s.HasSubtitleRendition() {
		return s.buildSubtitleRenditionPlaylist(ctx, segPrefix, rawQuery)
	}
	return s.buildVideoPlaylist(ctx, segPrefix, rawQuery)
}

// buildVideoPlaylist is the session's video media playlist.
func (s *TranscodeSession) buildVideoPlaylist(ctx context.Context, segPrefix, rawQuery string) ([]byte, error) {
	opts := s.Opts()
	if s.copyPlan != nil {
		if s.copyGroups != nil && s.copyGroups.refused() {
			return nil, ErrTranscodeFailed
		}
		return s.copyPlan.manifest(opts, segPrefix, rawQuery)
	}
	if strings.EqualFold(opts.TargetCodecVideo, "copy") ||
		!CanGenerateSyntheticManifest(opts.TotalDuration, opts.SegmentDuration) {
		// Copy-video, unknown-duration, or oversized sessions must use FFmpeg's
		// real manifest.
		manifest, err := s.WaitForManifestContext(ctx, ManifestStartupTimeout)
		if err != nil {
			return nil, err
		}
		manifest = stabilizeCopyHLSRemountTimeline(manifest, opts)
		if opts.HLSVariableSubstitution {
			return RewriteManifestPathsWithSubstitution(manifest, segPrefix, rawQuery)
		}
		return RewriteManifestPaths(manifest, segPrefix, rawQuery)
	}

	return s.GenerateFullManifest(segPrefix, rawQuery)
}

// stabilizeCopyHLSRemountTimeline marks a bounded copy-HLS playlist as an
// append-only EVENT and gives it a precise start at the generation origin.
//
// FFmpeg's real playlist has no end tag while it is growing, so players treat
// it as live. Media3 consequently chooses the production edge whenever a track
// change rebuilds its MediaSource, even though protocol v3 deliberately reused
// the same A/V generation and the requested historical position is still in
// the playlist. EVENT plus a positive EXT-X-START disables that projection and
// leaves the client free to restore the source position on the stable timeline.
//
// The EVENT promise is made only when the known complete media fits within the
// same 50,000-segment bound passed to FFmpeg. Such a playlist never evicts an
// entry, and segment files are retained because delete_segments is not enabled.
// Unknown or oversized real playlists remain ordinary sliding live playlists.
func stabilizeCopyHLSRemountTimeline(manifest []byte, opts TranscodeOpts) []byte {
	if !strings.EqualFold(opts.TargetCodecVideo, "copy") ||
		opts.TotalDuration <= 0 ||
		!CanGenerateSyntheticManifest(opts.TotalDuration, opts.SegmentDuration) ||
		validateManifestHeader(manifest) != nil {
		return manifest
	}

	lines := bytes.Split(manifest, []byte("\n"))
	hasPlaylistType := false
	hasStart := false
	insertAfter := 0
	for i, line := range lines {
		trimmed := bytes.TrimSpace(line)
		switch {
		case bytes.HasPrefix(trimmed, []byte("#EXT-X-PLAYLIST-TYPE:")):
			hasPlaylistType = true
		case bytes.HasPrefix(trimmed, []byte("#EXT-X-START:")):
			hasStart = true
		case bytes.HasPrefix(trimmed, []byte("#EXT-X-VERSION:")):
			insertAfter = i + 1
		}
	}
	if hasPlaylistType && hasStart {
		return manifest
	}

	tags := make([][]byte, 0, 2)
	if !hasPlaylistType {
		tags = append(tags, []byte("#EXT-X-PLAYLIST-TYPE:EVENT"))
	}
	if !hasStart {
		tags = append(tags, []byte(fmt.Sprintf("#EXT-X-START:TIME-OFFSET=%.3f,PRECISE=YES", remountStartOffsetSeconds)))
	}
	result := make([][]byte, 0, len(lines)+len(tags))
	result = append(result, lines[:insertAfter]...)
	result = append(result, tags...)
	result = append(result, lines[insertAfter:]...)
	return bytes.Join(result, []byte("\n"))
}

// SourceTimelineQueryParam opts a real transcode manifest into source-time
// alignment for compatibility clients that apply their resume position to the
// HLS timeline themselves.
const SourceTimelineQueryParam = "source_timeline"

// BuildSourceAlignedPlaybackManifest builds the normal playback manifest and,
// when it is a seeked real playlist, prepends a virtual unavailable span so the
// first produced segment retains its source-time position. Synthetic manifests
// already cover the full source timeline and need no adjustment.
func (s *TranscodeSession) BuildSourceAlignedPlaybackManifest(segPrefix, rawQuery string) ([]byte, error) {
	return s.BuildSourceAlignedPlaybackManifestContext(context.Background(), segPrefix, rawQuery)
}

// BuildSourceAlignedPlaybackManifestContext stops waiting for FFmpeg output when ctx
// ends. The process remains available to other readers.
func (s *TranscodeSession) BuildSourceAlignedPlaybackManifestContext(ctx context.Context, segPrefix, rawQuery string) ([]byte, error) {
	rawQuery, err := manifestQuery(rawQuery)
	if err != nil {
		return nil, err
	}
	rawQuery = s.generationScopedQuery(rawQuery)
	if s.copyPlan != nil {
		// A planned playlist doesn't depend on FFmpeg's progress or
		// restarts. One from the start is on the source's timeline already;
		// a resume's starts at its origin, so it gets the gap before it that
		// a seeked FFmpeg playlist gets.
		manifest, err := s.buildPlaybackManifest(ctx, segPrefix, rawQuery)
		if err != nil || !s.copyPlan.resumes() {
			return manifest, err
		}
		opts := s.Opts()
		opts.SeekSeconds, opts.StartSegmentNumber = s.planResumeSeconds, 0
		opts.StreamOriginSeconds, opts.CopySeekAnchorResolved = s.planStreamOrigin, true
		return AlignRealManifestToSourceTimeline(manifest, opts, sourceTimelineGapURI(manifest, opts, segPrefix, rawQuery))
	}
	s.mu.Lock()
	opts, generation, restarting := s.opts, s.segmentGeneration, s.restarting != nil
	s.mu.Unlock()
	if restarting {
		return nil, ErrManifestNotReady
	}
	manifest, err := s.buildPlaybackManifest(ctx, segPrefix, rawQuery)
	if err != nil {
		return nil, err
	}
	usesRealManifest := strings.EqualFold(opts.TargetCodecVideo, "copy") ||
		!CanGenerateSyntheticManifest(opts.TotalDuration, opts.SegmentDuration)
	if !usesRealManifest {
		return manifest, nil
	}

	gapURI := segPrefix + "source_timeline_gap" + hlsSegmentExtension(opts)
	if rawQuery != "" {
		// Gap URIs take the query form the real segment URIs got.
		gapQuery := rawQuery
		if definition, reference := manifestVariable(manifestQueryVariable, rawQuery, minRewrittenURISavings); definition != "" && bytes.Contains(manifest, []byte(definition)) {
			gapQuery = reference
		}
		gapURI += "?" + gapQuery
	}
	if strings.EqualFold(opts.TargetCodecVideo, "copy") && opts.CopySeekAnchorResolved {
		timeline, err := parseManifestTimeline(manifest)
		if err != nil {
			return nil, err
		}
		origin, err := s.copyManifestOrigin(opts, generation, timeline)
		if err != nil {
			return nil, err
		}
		opts.StreamOriginSeconds = origin
		opts.StartSegmentNumber = timeline.entries[0].number
		opts.SeekSeconds = max(opts.SeekSeconds, origin)
	}
	if opts.SeekSeconds <= 0 {
		return manifest, nil
	}
	return AlignRealManifestToSourceTimeline(manifest, opts, gapURI)
}

// AlignRealManifestToSourceTimeline prepends bounded EXT-X-GAP segments to a
// seeked FFmpeg playlist. The gaps contribute the omitted source time while
// allowing clients to seek to the original source position.
func AlignRealManifestToSourceTimeline(manifest []byte, opts TranscodeOpts, gapURI string) ([]byte, error) {
	if opts.SeekSeconds <= 0 {
		return manifest, nil
	}
	timeline, err := parseManifestTimeline(manifest)
	if err != nil {
		return nil, err
	}
	if len(timeline.entries) == 0 {
		return nil, fmt.Errorf("manifest contains no media segments")
	}

	segmentDuration := opts.SegmentDuration
	if segmentDuration <= 0 {
		segmentDuration = defaultSegmentDuration
	}
	firstSegment := timeline.entries[0].number
	advancedSegments := max(0, firstSegment-opts.StartSegmentNumber)
	gapDuration := opts.SeekSeconds + float64(advancedSegments*segmentDuration)
	if strings.EqualFold(opts.TargetCodecVideo, "copy") && opts.CopySeekAnchorResolved {
		// A copied stream begins at the demuxer-selected keyframe, which can
		// precede the requested seek. Its fragment timestamps must use that origin.
		if advancedSegments > 0 {
			return nil, fmt.Errorf("cannot align an evicted copy manifest without its original fragment timeline")
		}
		gapDuration = opts.StreamOriginSeconds
	}
	// BuildPlaybackManifest's generation-relative start (0.001) must not point
	// into the unavailable prefix after source-time alignment. Keep this hint
	// at the requested source position on every reload/remount, including a
	// seek whose copied keyframe is at source zero and needs no gap.
	lines := bytes.Split(manifest, []byte("\n"))
	startTag := []byte(fmt.Sprintf("#EXT-X-START:TIME-OFFSET=%.6f,PRECISE=YES", opts.SeekSeconds))
	foundStart := false
	for i, line := range lines {
		if bytes.HasPrefix(bytes.TrimSpace(line), []byte("#EXT-X-START:")) {
			lines[i] = startTag
			foundStart = true
		}
	}
	if !foundStart {
		lines = append(lines[:1], append([][]byte{startTag}, lines[1:]...)...)
	}
	if gapDuration <= 0 {
		return bytes.Join(lines, []byte("\n")), nil
	}
	if gapURI == "" {
		gapURI = "source_timeline_gap" + hlsSegmentExtension(opts)
	}

	targetDuration := segmentDuration
	for _, line := range lines {
		trimmed := bytes.TrimSpace(line)
		if !bytes.HasPrefix(trimmed, []byte("#EXT-X-TARGETDURATION:")) {
			continue
		}
		value := strings.TrimSpace(strings.TrimPrefix(string(trimmed), "#EXT-X-TARGETDURATION:"))
		parsed, parseErr := strconv.Atoi(value)
		if parseErr != nil || parsed <= 0 {
			return nil, fmt.Errorf("parse manifest target duration %q", value)
		}
		targetDuration = parsed
		break
	}

	// Keep the real segment's media sequence aligned with its FFmpeg segment
	// number when possible. Very large seeks remain bounded by the same limit as
	// generated VOD manifests; their gap durations grow instead of their count.
	gapCount := max(1, firstSegment)
	if gapCount > maxSyntheticManifestSegments {
		gapCount = maxSyntheticManifestSegments
	}
	gapSegmentDuration := gapDuration / float64(gapCount)
	requiredTargetDuration := int(math.Ceil(gapSegmentDuration))
	if requiredTargetDuration > targetDuration {
		targetDuration = requiredTargetDuration
	}
	mediaSequence := max(0, firstSegment-gapCount)
	if _, err := manifestSize(len(manifest), gapCount, manifestSegmentBytes+len(gapURI)); err != nil {
		return nil, err
	}
	gapLine := []byte(gapURI)

	result := make([][]byte, 0, len(lines)+gapCount*3)
	insertedGap := false
	foundSequence := false
	foundVersion := false
	for _, line := range lines {
		trimmed := bytes.TrimSpace(line)
		switch {
		case bytes.HasPrefix(trimmed, []byte("#EXT-X-VERSION:")):
			foundVersion = true
			value := strings.TrimSpace(strings.TrimPrefix(string(trimmed), "#EXT-X-VERSION:"))
			version, parseErr := strconv.Atoi(value)
			if parseErr != nil {
				return nil, fmt.Errorf("parse manifest version %q: %w", value, parseErr)
			}
			if version < 8 {
				line = []byte("#EXT-X-VERSION:8")
			}
		case bytes.HasPrefix(trimmed, []byte("#EXT-X-TARGETDURATION:")):
			line = []byte(fmt.Sprintf("#EXT-X-TARGETDURATION:%d", targetDuration))
		case bytes.HasPrefix(trimmed, []byte("#EXT-X-MEDIA-SEQUENCE:")):
			foundSequence = true
			line = []byte(fmt.Sprintf("#EXT-X-MEDIA-SEQUENCE:%d", mediaSequence))
		case bytes.HasPrefix(trimmed, []byte("#EXTINF:")) && !insertedGap:
			if !foundVersion {
				result = append(result, []byte("#EXT-X-VERSION:8"))
				foundVersion = true
			}
			if !foundSequence {
				result = append(result, []byte(fmt.Sprintf("#EXT-X-MEDIA-SEQUENCE:%d", mediaSequence)))
				foundSequence = true
			}
			for range gapCount {
				result = append(result,
					[]byte("#EXT-X-GAP"),
					[]byte(fmt.Sprintf("#EXTINF:%.6f,", gapSegmentDuration)),
					gapLine,
				)
			}
			insertedGap = true
		}
		result = append(result, line)
	}
	if !insertedGap {
		return nil, fmt.Errorf("manifest contains no segment duration")
	}
	return bytes.Join(result, []byte("\n")), nil
}

// CanGenerateSyntheticManifest reports whether a complete VOD playlist fits
// within the shared segment-count bound. Callers outside playback use the same
// decision so native and compatibility manifests cannot drift.
func CanGenerateSyntheticManifest(totalDuration float64, segmentDuration int) bool {
	if totalDuration <= 0 || math.IsNaN(totalDuration) || math.IsInf(totalDuration, 0) {
		return false
	}
	if segmentDuration <= 0 {
		segmentDuration = defaultSegmentDuration
	}
	return totalDuration <= float64(segmentDuration)*maxSyntheticManifestSegments
}

func firstNonEmptyManifestLine(manifest []byte) []byte {
	for line := range bytes.SplitSeq(manifest, []byte("\n")) {
		trimmed := bytes.TrimSpace(line)
		if len(trimmed) > 0 {
			return trimmed
		}
	}
	return nil
}

func validateManifestHeader(manifest []byte) error {
	if len(bytes.TrimSpace(manifest)) == 0 {
		return fmt.Errorf("manifest is empty")
	}
	if line := firstNonEmptyManifestLine(manifest); !bytes.Equal(line, []byte("#EXTM3U")) {
		return fmt.Errorf("manifest missing #EXTM3U header")
	}
	return nil
}

func parseTargetDuration(manifest []byte) (int, error) {
	for line := range bytes.SplitSeq(manifest, []byte("\n")) {
		trimmed := bytes.TrimSpace(line)
		if bytes.HasPrefix(trimmed, []byte("#EXT-X-TARGETDURATION:")) {
			value := strings.TrimSpace(strings.TrimPrefix(string(trimmed), "#EXT-X-TARGETDURATION:"))
			targetDuration, err := strconv.Atoi(value)
			if err != nil {
				return 0, fmt.Errorf("parse target duration %q: %w", value, err)
			}
			return targetDuration, nil
		}
	}
	return 0, fmt.Errorf("manifest missing #EXT-X-TARGETDURATION")
}

func validateCopyPlaybackManifest(manifest []byte) error {
	if err := validateManifestHeader(manifest); err != nil {
		return err
	}

	targetDuration, err := parseTargetDuration(manifest)
	if err != nil {
		return err
	}
	if targetDuration <= 0 {
		return fmt.Errorf("manifest target duration must be positive, got %d", targetDuration)
	}

	timeline, err := parseManifestTimeline(manifest)
	if err != nil {
		return err
	}
	if len(timeline.entries) == 0 {
		return fmt.Errorf("manifest contains no playable media segments")
	}
	for _, entry := range timeline.entries {
		if entry.duration <= 0 {
			return fmt.Errorf("segment %d has non-positive duration %.6f", entry.number, entry.duration)
		}
	}
	return nil
}

func extractMapURI(line []byte) string {
	const marker = `URI="`
	text := string(line)
	start := strings.Index(text, marker)
	if start < 0 {
		return ""
	}
	start += len(marker)
	end := strings.Index(text[start:], `"`)
	if end < 0 {
		return ""
	}
	return text[start : start+end]
}

func manifestURIToFilename(uri string) string {
	base, _, _ := strings.Cut(uri, "?")
	return filepath.Base(base)
}

func manifestStartupFiles(manifest []byte, maxSegments int) ([]string, int, float64, bool, bool) {
	files := make([]string, 0, maxSegments+1)
	segmentCount := 0
	duration := 0.0
	endList := false
	allValidDurations := true
	var pendingDuration float64
	var havePending bool

	// Scan the whole playlist: an EXTINF duration belongs to the URI line that
	// follows it, so durations accumulate per completed segment. Stop only
	// when BOTH the segment count and the duration runway hold — stopping at
	// the count alone would demand 4s inside a 1-segment prefix that can
	// never satisfy it (e.g. copy mode).
	complete := func() bool {
		return segmentCount >= maxSegments && duration >= minManifestDurationSeconds
	}

	for line := range bytes.SplitSeq(manifest, []byte("\n")) {
		trimmed := bytes.TrimSpace(line)
		if len(trimmed) == 0 {
			continue
		}
		if bytes.HasPrefix(trimmed, []byte("#EXT-X-ENDLIST")) {
			endList = true
			continue
		}
		if bytes.HasPrefix(trimmed, []byte("#EXT-X-MAP:")) {
			if uri := extractMapURI(trimmed); uri != "" {
				files = append(files, manifestURIToFilename(uri))
			}
			continue
		}
		if bytes.HasPrefix(trimmed, []byte("#EXTINF:")) {
			pendingDuration, havePending = 0, false
			raw := strings.TrimSpace(strings.TrimPrefix(string(trimmed), "#EXTINF:"))
			val, _, _ := strings.Cut(raw, ",")
			val = strings.TrimSpace(val)
			if seconds, err := strconv.ParseFloat(val, 64); err == nil && seconds > 0 && !math.IsNaN(seconds) && !math.IsInf(seconds, 0) {
				pendingDuration, havePending = seconds, true
			}
			continue
		}
		if trimmed[0] == '#' {
			continue
		}

		if !havePending || pendingDuration <= 0 {
			allValidDurations = false
		} else {
			duration += pendingDuration
			pendingDuration = 0
			havePending = false
		}
		files = append(files, manifestURIToFilename(string(trimmed)))
		segmentCount++
		if complete() {
			break
		}
	}

	return files, segmentCount, duration, endList, allValidDurations
}

// minManifestDurationSeconds is the minimum contiguous completed-segment duration
// required to declare transcode startup ready. Two 2s segments provide the
// ~4s runway the consumer needs to fetch the init map and first media without
// immediately catching the encoder head.
const minManifestDurationSeconds = 4.0

// startupCopyManifestIsBroken reports whether a manifest is a broken
// copy-mode playlist (zero TARGETDURATION or non-positive EXTINF durations).
// Callers gate on evidence completeness first (startupFilesReady true) so an
// incomplete live manifest waits for more media instead of asserting broken
// output.
func startupCopyManifestIsBroken(manifest []byte) bool {
	if err := validateManifestHeader(manifest); err != nil {
		return false
	}
	_, segmentCount, _, _, _ := manifestStartupFiles(manifest, 2)
	if segmentCount < 2 {
		return false
	}
	targetDuration, err := parseTargetDuration(manifest)
	if err != nil || targetDuration <= 0 {
		return true
	}
	timeline, err := parseManifestTimeline(manifest)
	if err != nil || len(timeline.entries) == 0 {
		return true
	}
	for _, entry := range timeline.entries {
		if entry.duration <= 0 {
			return true
		}
	}
	return false
}

func startupFilesReady(manifest []byte, outputDir string, requiredSegments int) bool {
	files, segmentCount, duration, endList, allValidDurations := manifestStartupFiles(manifest, requiredSegments)
	if !allValidDurations || segmentCount == 0 {
		return false
	}
	// A completed playlist with nonempty referenced files is valid content
	// even below the live runway: short clips and near-end seeks must start.
	if endList {
		if duration <= 0 {
			return false
		}
		for _, name := range files {
			info, err := os.Stat(filepath.Join(outputDir, name))
			if err != nil || info.Size() <= 0 {
				return false
			}
		}
		return true
	}
	if segmentCount < requiredSegments {
		return false
	}
	if duration < minManifestDurationSeconds {
		return false
	}

	for _, name := range files {
		info, err := os.Stat(filepath.Join(outputDir, name))
		if err != nil || !info.Mode().IsRegular() || info.Size() <= 0 {
			return false
		}
	}

	return true
}

type manifestSegmentEntry struct {
	number   int
	duration float64
}

type manifestTimeline struct {
	mediaSequence int
	entries       []manifestSegmentEntry
}

type parsedManifest struct {
	data     []byte
	timeline manifestTimeline
}

// fileTimeline takes ownership of the bytes read from stream.m3u8. Cache
// only the pure parse, never segment availability, timing or generation.
// Comparing bytes handles replacements of the same length and timestamp.
func (s *TranscodeSession) fileTimeline(data []byte) (manifestTimeline, error) {
	if previous := s.parsedPlaylist.Load(); previous != nil && bytes.Equal(data, previous.data) {
		return previous.timeline, nil
	}
	timeline, err := parseManifestTimeline(data)
	if err == nil && len(data) <= maxCachedManifestBytes && len(timeline.entries) <= maxSyntheticManifestSegments {
		s.parsedPlaylist.Store(&parsedManifest{data: data, timeline: timeline})
	}
	return timeline, err
}

func parseManifestTimeline(manifest []byte) (manifestTimeline, error) {
	if err := validateManifestHeader(manifest); err != nil {
		return manifestTimeline{}, err
	}

	// FFmpeg writes a duration and a URI line per segment.
	estimate := min(bytes.Count(manifest, []byte("\n"))/2, maxSyntheticManifestSegments)
	timeline := manifestTimeline{entries: make([]manifestSegmentEntry, 0, estimate)}
	currentNumber := 0
	var pendingDuration float64
	var haveDuration bool

	for line := range bytes.SplitSeq(manifest, []byte("\n")) {
		trimmed := bytes.TrimSpace(line)
		if len(trimmed) == 0 {
			continue
		}

		if bytes.HasPrefix(trimmed, []byte("#EXT-X-MEDIA-SEQUENCE:")) {
			value := strings.TrimSpace(strings.TrimPrefix(string(trimmed), "#EXT-X-MEDIA-SEQUENCE:"))
			sequence, err := strconv.Atoi(value)
			if err != nil {
				return manifestTimeline{}, fmt.Errorf("parse media sequence %q: %w", value, err)
			}
			timeline.mediaSequence = sequence
			currentNumber = sequence
			continue
		}

		if rest, ok := bytes.CutPrefix(trimmed, []byte("#EXTINF:")); ok {
			value := bytes.TrimSpace(bytes.TrimSuffix(rest, []byte(",")))
			duration, err := strconv.ParseFloat(string(value), 64)
			if err != nil {
				return manifestTimeline{}, fmt.Errorf("parse segment duration %q: %w", value, err)
			}
			pendingDuration = duration
			haveDuration = true
			continue
		}

		if trimmed[0] == '#' {
			continue
		}

		if !haveDuration {
			continue
		}

		segmentNumber := currentNumber
		if parsed, err := ParseSegmentNumber(filepath.Base(string(trimmed))); err == nil {
			segmentNumber = parsed
		}

		timeline.entries = append(timeline.entries, manifestSegmentEntry{
			number:   segmentNumber,
			duration: pendingDuration,
		})
		currentNumber = segmentNumber + 1
		haveDuration = false
	}

	return timeline, nil
}

// plannedH264MPEGTSBitstreamFilter repeats H.264 parameter sets at every
// keyframe of a keyframe-planned MPEG-TS copy. The mpegts muxer's own
// h264_mp4toannexb adds them only before IDR frames, but Matroska marks
// open-GOP recovery points as keyframes too, and a planned segment can start
// at one. dump_extra must see Annex B, so the conversion is explicit. It puts
// the parameter sets first in the packet, and the muxer adds an access unit
// delimiter only when the packet has none, so a source's own delimiters are
// removed first: the muxer then puts one at the front, where H.264 requires
// it.
const plannedH264MPEGTSBitstreamFilter = "h264_mp4toannexb,h264_metadata=aud=remove,dump_extra=freq=keyframe"

// plannedMPEGTSCopiesH264 reports a keyframe-planned run that copies H.264
// into MPEG-TS groups (copy_mpegts.go).
func plannedMPEGTSCopiesH264(opts TranscodeOpts) bool {
	return opts.copyGroupPrefix != "" && !videoUsesFMP4(opts) && normalizeCodecV3(opts.SourceVideoCodec) == transcodeCodecH264
}

// fmp4SegmentExt is the extension of an fMP4 session's media segments.
const fmp4SegmentExt = ".m4s"

func hlsSegmentExtension(opts TranscodeOpts) string {
	if videoUsesFMP4(opts) {
		return ".m4s"
	}
	return mpegtsSegmentExt
}

func segmentFilename(segNum int, opts TranscodeOpts) string {
	return fmt.Sprintf("seg_%05d%s", segNum, hlsSegmentExtension(opts))
}

func segmentWaitTimeout(segmentDuration int) time.Duration {
	if segmentDuration <= 0 {
		segmentDuration = defaultSegmentDuration
	}
	timeout := time.Duration(segmentDuration)*time.Second + segmentWaitGrace
	if timeout < minSegmentWait {
		timeout = minSegmentWait
	}
	if timeout > maxSegmentWait {
		timeout = maxSegmentWait
	}
	return timeout
}

func staleProducedWindow(segmentDuration int) time.Duration {
	if segmentDuration <= 0 {
		segmentDuration = defaultSegmentDuration
	}
	window := 2*time.Duration(segmentDuration)*time.Second + segmentWaitGrace
	if window < minStaleProducedWindow {
		window = minStaleProducedWindow
	}
	return window
}

// SegmentProgress reports the highest manifest-referenced segment that exists
// on disk with data. This is the produced media source of truth.
func (s *TranscodeSession) SegmentProgress(time.Time) SegmentProgress {
	s.mu.Lock()
	opts := s.opts
	progress := SegmentProgress{
		ProducedHead:                  opts.StartSegmentNumber - 1,
		ProducedHeadCurrentGeneration: opts.StartSegmentNumber - 1,
		Running:                       s.running,
		Restarting:                    s.restarting != nil,
		StartSegmentNumber:            opts.StartSegmentNumber,
		SegmentDuration:               opts.SegmentDuration,
		LastRequestedSegment:          s.lastRequestedSegment,
		LastCompletedSegment:          s.lastCompletedSegment,
		Failed:                        !s.running && s.waitErr != nil,
		GenerationStartedAt:           s.generationStartedAt,
		VideoFrames:                   s.videoFrames,
	}
	s.mu.Unlock()

	if progress.SegmentDuration <= 0 {
		progress.SegmentDuration = defaultSegmentDuration
	}

	manifestPath := filepath.Join(s.outputDir, "stream.m3u8")
	manifest, info, err := readManifestFile(manifestPath, nil)
	if info == nil && !os.IsNotExist(err) {
		// An unreadable playlist can still exist.
		info = statManifest(s.outputDir)
	}
	if info != nil {
		progress.HasManifest = true
		progress.ManifestModTime = info.ModTime()
	}
	if err != nil {
		return progress
	}
	timeline, err := s.fileTimeline(manifest)
	if err != nil {
		return progress
	}
	if strings.EqualFold(opts.TargetCodecVideo, "copy") {
		progress.copySegments = timeline.entries
	}

	if parseOK {
		for _, entry := range timeline.entries {
			segmentPath := filepath.Join(s.outputDir, segmentFilename(entry.number, opts))
			info, err := os.Stat(segmentPath)
			if err != nil || info.Size() <= 0 {
				continue
			}
			progress.ProducedCount++
			if entry.number > progress.ProducedHead {
				progress.ProducedHead = entry.number
			}
			if info.ModTime().After(progress.LastProducedAt) {
				progress.LastProducedAt = info.ModTime()
			}
			if progress.GenerationStartedAt.IsZero() || !info.ModTime().Before(progress.GenerationStartedAt) {
				if entry.number > progress.ProducedHeadCurrentGeneration {
					progress.ProducedHeadCurrentGeneration = entry.number
				}
				if firstGenerationSegmentAt.IsZero() || info.ModTime().Before(firstGenerationSegmentAt) {
					firstGenerationSegmentAt = info.ModTime()
				}
			}
		}
	} else if s.outputDir != "" {
		// Fallback: If the manifest is temporarily unreadable or being rewritten
		// by FFmpeg, scan the output directory for completed segment files so
		// ProducedHead does not falsely reset to -1.
		if entries, err := os.ReadDir(s.outputDir); err == nil {
			for _, entry := range entries {
				if entry.IsDir() {
					continue
				}
				segNum, err := ParseSegmentNumber(entry.Name())
				if err != nil || segNum < opts.StartSegmentNumber {
					continue
				}
				info, err := entry.Info()
				if err != nil || info.Size() <= 0 {
					continue
				}
				progress.ProducedCount++
				if segNum > progress.ProducedHead {
					progress.ProducedHead = segNum
				}
				if info.ModTime().After(progress.LastProducedAt) {
					progress.LastProducedAt = info.ModTime()
				}
				if progress.GenerationStartedAt.IsZero() || !info.ModTime().Before(progress.GenerationStartedAt) {
					if segNum > progress.ProducedHeadCurrentGeneration {
						progress.ProducedHeadCurrentGeneration = segNum
					}
					if firstGenerationSegmentAt.IsZero() || info.ModTime().Before(firstGenerationSegmentAt) {
						firstGenerationSegmentAt = info.ModTime()
					}
				}
			}
			if statErr == nil && progress.ProducedCount > 0 {
				progress.HasManifest = true
				progress.ManifestModTime = manifestInfo.ModTime()
			}
		}
	}
	if latency := startupLatencyOf(progress.GenerationStartedAt, firstGenerationSegmentAt); latency > 0 {
		progress.StartupLatency = latency
		s.mu.Lock()
		// Latch the first measurement for the generation this scan measured.
		// A generation that started while the scan was running owns a different
		// spawn stamp, so its (unmeasured) slot is left alone; a later scan of
		// this same generation cannot replace the first value, which is the one
		// a pruning floor cannot reach.
		if s.generationStartedAt.Equal(progress.GenerationStartedAt) && s.observedStartupLatency == 0 {
			s.observedStartupLatency = latency
		}
		s.mu.Unlock()
	}
	scanActiveTempProgress(s.outputDir, &progress)
	return progress
}

// beginGeneration records that a new owning ffmpeg generation spawned at
// startedAt. Callers hold mu, except StartTranscode before it publishes the
// session. Startup latency is measured per generation, so a replacement starts
// unmeasured instead of inheriting what an earlier generation cost. The frame
// counters belong to the same generation: a replacement that has not decoded a
// frame yet must not look like one that has, and progressGeneration fences the
// reader of the process that was just replaced.
func (s *TranscodeSession) beginGeneration(startedAt time.Time) {
	s.generationStartedAt = startedAt
	s.observedStartupLatency = 0
	s.videoFrames = 0
	s.videoOutTimeUS = 0
	s.lastVideoFrameAt = time.Time{}
	s.progressGeneration++
}

// startupLatencyOf reports how long a generation needed from its spawn stamp to
// its first produced segment, or zero when either stamp is missing.
func startupLatencyOf(generationStartedAt, firstSegmentAt time.Time) time.Duration {
	if generationStartedAt.IsZero() || firstSegmentAt.IsZero() {
		return 0
	}
	if latency := firstSegmentAt.Sub(generationStartedAt); latency > 0 {
		return latency
	}
	return 0
}

// StartupLatency reports the owning generation's measured startup: the time
// between its spawn and its first produced segment. The measurement belongs to
// one generation and is latched on its first scan, so it is zero until the
// current generation has produced output and never describes an earlier
// generation. Zero keeps the restart hold.
func (s *TranscodeSession) StartupLatency() time.Duration {
	if s == nil {
		return 0
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.observedStartupLatency
}

func scanActiveTempProgress(outputDir string, progress *SegmentProgress) {
	if outputDir == "" {
		return
	}
	entries, err := os.ReadDir(outputDir)
	if err != nil {
		return
	}
	var newest os.FileInfo
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasPrefix(entry.Name(), "seg_") || !strings.HasSuffix(entry.Name(), ".tmp") {
			continue
		}
		info, err := entry.Info()
		if err != nil || info.Size() <= 0 {
			continue
		}
		if newest == nil || info.ModTime().After(newest.ModTime()) {
			newest = info
		}
	}
	if newest != nil {
		progress.ActiveTempAt = newest.ModTime()
		progress.ActiveTempSize = newest.Size()
	}
}

// restartState reports the request number and absolute segment of the restart
// in flight. A zero request number marks a plan-level restart.
func (s *TranscodeSession) restartState() (recoverySeq uint64, targetSegment int) {
	if s == nil {
		return 0, 0
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.restartRecoverySeq, s.restartTargetSegment
}

// OutputBoundsClient reports whether the running encoder has no lead over the
// client: the client has completed downloading every produced segment but at
// most the newest. Playback is then paced by how fast the server produces
// segments, not by the link, so a stall the client reports now is the
// server's. An encoder that keeps up runs ahead of the client up to the
// throttle window; one that is slower than real time, such as a heavy
// subtitle burn-in, never gets ahead. Output left by an earlier FFmpeg
// generation is not this encoder's lead: until the running one writes its
// own, and while a restart replaces it, the client is waiting on it. An
// encoder that failed counts like one that runs: a client that caught up
// with its output waits on a server fault.
func (s *TranscodeSession) OutputBoundsClient() bool {
	progress := s.SegmentProgress(time.Now())
	if progress.Restarting {
		return true
	}
	if !progress.Running && !progress.Failed {
		// A finished encoder left every segment for the client to fetch.
		return false
	}
	// A running encoder, or one that failed, paces a client that has caught
	// up with its output.
	if progressPredatesGeneration(progress) {
		return true
	}
	return progress.ProducedHead-progress.LastCompletedSegment <= 1
}

// SegmentRecoveryDecision determines whether a missing segment should briefly
// wait for ffmpeg or immediately use the seek-restart path.
// Register the request with awaitSegment first so a duplicate sees both waiters.
func (s *TranscodeSession) SegmentRecoveryDecision(segNum int, now time.Time) SegmentRecoveryDecision {
	progress := s.SegmentProgress(now)
	decision := SegmentRecoveryDecision{
		WaitTimeout:      segmentWaitTimeout(progress.SegmentDuration),
		RestartOnTimeout: true,
		Progress:         progress,
	}
	age := now.Sub(progress.ActiveTempAt)
	return age >= 0 && age <= activeSegmentWait
}

// SegmentRecoveryDecision determines whether a missing segment should briefly
// wait for ffmpeg or immediately use the seek-restart path. It is the
// unnumbered form; handlers use SegmentRecoveryDecisionForRequest so a newer
// seek can supersede the restart in flight.
func (s *TranscodeSession) SegmentRecoveryDecision(segNum int, now time.Time) SegmentRecoveryDecision {
	return s.SegmentRecoveryDecisionForRequest(segNum, 0, now)
}

// SegmentRecoveryDecisionForRequest is SegmentRecoveryDecision for a request
// numbered by BeginSegmentRecovery. The sequence lets a request that arrived
// after the restart in flight be recognized as the viewer's newer target
// instead of being made to wait out a head budget the older restart will spend
// on the wrong position.
func (s *TranscodeSession) SegmentRecoveryDecisionForRequest(segNum int, seq uint64, now time.Time) SegmentRecoveryDecision {
	progress := s.SegmentProgress(now)
	restartSeq, restartTarget := s.restartState()
	decision := SegmentRecoveryDecision{
		WaitTimeout:          segmentWaitTimeout(progress.SegmentDuration),
		BeyondWaitReach:      beyondWaitReach(segNum, progress),
		RestartSuperseded:    seq != 0 && restartSeq != 0 && seq > restartSeq,
		RestartTargetSegment: restartTarget,
		RestartPlanLevel:     restartSeq == 0,
		Progress:             progress,
	}
	decision.SeekTarget = decision.BeyondWaitReach
	decision.RestartOnTimeout = true
	if s.copyPlan != nil {
		return s.plannedSegmentRecoveryDecision(segNum, decision)
	}

	switch {
	// Restarting must be checked before Running: the restart window runs
	// with running=false, and a concurrent sequential request must wait out
	// the in-flight restart rather than trigger another one. Dueling
	// restarts keep preempting the segment the player is blocked on,
	// which surfaces as a seek/intro-skip freeze (issue #243).
	//
	// A request that arrived after the restart in flight, and lies beyond the
	// head reach, is not the segment that restart is producing: it names a
	// newer viewer target. Waiting would hold the seek for the full head budget
	// and then abandon it, leaving the generation where the older target put
	// it. Record it as the seek it is and coalesce it onto the running restart
	// instead. A request issued before the restart waits for it as before.
	case progress.Restarting:
		// A request behind the restart's own target is not media that restart
		// will produce either: the replacement only produces forward from its
		// start, so a backward seek during a forward restart names the viewer's
		// newer position. Waiting for it would adopt the older forward position
		// (the "seek to 344 reverted to 950" shape). A request the restart does
		// produce waits as before.
		behindRestart := decision.RestartTargetSegment > 0 && segNum < decision.RestartTargetSegment
		newerThanRestart := decision.RestartSuperseded ||
			(decision.RestartPlanLevel &&
				(behindRestart || segNum > decision.RestartTargetSegment+sequentialReach(progress.SegmentDuration)))
		if (decision.BeyondWaitReach || behindRestart) && newerThanRestart {
			decision.SeekTarget = true
			decision.Reason = SegmentRecoveryFarSeekReason
			break
		}
		// This request does not own a new target: it either arrived before the
		// restart or names media the restart produces. It must not supersede the
		// restart in flight.
		decision.SeekTarget = false
		decision.Wait = true
		decision.WaitTimeout = activeSegmentWait
		decision.RestartOnTimeout = false
		decision.Reason = segmentReasonRestarting
	case !progress.Running:
		decision.Reason = "transcode_not_running"
	case segNum < progress.StartSegmentNumber:
		if anchor := s.playlistStartSegment(); anchor > 0 && segNum < anchor {
			// A seek-anchored playlist begins at this segment. A request below
			// it cannot name a segment this transport publishes, so it is a
			// stale playlist (or one the server never served) rather than a
			// seek this generation can satisfy. Restarting for it would kill a
			// healthy encoder and still leave the segment unlisted; let the
			// request fail so the client reloads the playlist it has.
			decision.Wait = false
			decision.RestartOnTimeout = false
			decision.Reason = "before_playlist_start"
			break
		}
		// Behind this generation's own start, the encoder will never write it:
		// the request is a backward seek and becomes the newest target.
		decision.SeekTarget = true
		decision.Reason = "before_start_segment"
	case segNum <= progress.ProducedHead:
		// At or below the produced head but absent (pruned or never written):
		// satisfying it restarts the encoder backward, so it is a seek too.
		decision.SeekTarget = true
		decision.Reason = "segment_missing_behind_produced_head"
	case !progress.HasManifest:
		if segNum <= progress.StartSegmentNumber+1 {
			decision.Wait = true
			decision.WaitTimeout = activeSegmentWait
			decision.RestartOnTimeout = false
			decision.Reason = "startup_manifest_not_ready"
		} else {
			decision.Reason = "startup_request_beyond_window"
		}
	case segNum > progress.ProducedHead+maxSequentialMissingSegments:
		decision.Reason = "request_beyond_produced_window"
	case producedOutputStale(progress, now) && !s.waitForSlowEncoder(segNum, progress, now):
		decision.Reason = "produced_output_stale"
	default:
		decision.Wait = true
		decision.WaitTimeout = activeSegmentWait
		decision.RestartOnTimeout = false
		decision.Reason = "near_produced_head"
	}

	return decision
}

// learnStreamEndLocked records the media's last segment after the FFmpeg run
// with options opts, started at startedAt, read its input to the end;
// inherited is the playlist an earlier run left when it started. Only an
// encoded transcode learns it: its synthetic playlist lists segments to the
// stored duration, which can outlast every stream, while copy-video serves
// FFmpeg's own playlist and a seek there re-cuts the segments at other
// keyframes.
//
// A run whose own playlist lists a segment with media sets the end to the last
// such segment, and the media ends where the run started (its seek) plus the
// length of what it wrote; a seek need not fall on a segment boundary. A run
// that wrote no media started past the end: FFmpeg then writes no playlist, or
// one listing a single empty segment (EXTINF 0, no bytes). The end lies before
// its first segment; such a run only ever lowers a known end, and one that
// started at segment 0 shows nothing about the media. Output the session
// cannot read teaches nothing. Must hold s.mu.
func (s *TranscodeSession) learnStreamEndLocked(opts TranscodeOpts, inherited os.FileInfo, startedAt time.Time) {
	if strings.EqualFold(opts.TargetCodecVideo, "copy") || s.copyPlan != nil ||
		!CanGenerateSyntheticManifest(opts.TotalDuration, opts.SegmentDuration) {
		return
	}
	manifest, _, err := readManifestFile(filepath.Join(s.outputDir, "stream.m3u8"), inherited)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			s.learnEndBeforeLocked(opts)
		}
		return
	}
	timeline, err := parseManifestTimeline(manifest)
	if err != nil {
		return
	}
	for i := len(timeline.entries) - 1; i >= 0; i-- {
		entry := timeline.entries[i]
		if entry.duration <= 0 {
			continue
		}
		info, err := os.Stat(filepath.Join(s.outputDir, segmentFilename(entry.number, opts)))
		if err != nil {
			return
		}
		if info.Size() <= 0 {
			continue
		}
		written := 0.0
		for _, e := range timeline.entries[:i+1] {
			written += e.duration
		}
		s.streamEnd = learnedStreamEnd{
			known:          true,
			segment:        entry.number,
			seconds:        max(opts.SeekSeconds, 0) + written,
			plannedSeconds: opts.TotalDuration,
			readSince:      startedAt,
			audioTrack:     opts.AudioTrackIndex,
		}
		return
	}
	s.learnEndBeforeLocked(opts)
}

// learnEndBeforeLocked records that the media ends before the first segment
// of the run with options opts, which wrote no media. Must hold s.mu.
func (s *TranscodeSession) learnEndBeforeLocked(opts TranscodeOpts) {
	if opts.StartSegmentNumber <= 0 {
		return
	}
	bound := opts.StartSegmentNumber - 1
	if current := s.streamEnd; current.known && current.audioTrack == opts.AudioTrackIndex && current.segment <= bound {
		return
	}
	s.streamEnd = learnedStreamEnd{known: true, segment: bound, audioTrack: opts.AudioTrackIndex}
}

// pastEndOfStream reports whether segNum lies after the media's last
// segment for the selected audio track.
func (s *TranscodeSession) pastEndOfStream(segNum int) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	end := s.streamEnd
	return end.known && end.audioTrack == s.opts.AudioTrackIndex && segNum > end.segment
}

// LearnedStreamEnd returns where the media ends, when a run of this session
// wrote its last segment, with the stored duration that run was planned with
// and when it started.
func (s *TranscodeSession) LearnedStreamEnd() (StreamEnd, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	end := s.streamEnd
	return StreamEnd{Seconds: end.seconds, PlannedSeconds: end.plannedSeconds, ReadSince: end.readSince}, end.known && end.seconds > 0
}

// GenerateFullManifest builds a complete VOD-style HLS manifest that lists
// every segment for the full media duration, matching Jellyfin's approach.
// The player can seek to any position immediately; the backend produces
// segments on demand when they are requested via HandleGetTranscodeSegment.
//
// segPrefix is prepended to each segment filename (e.g. "segment/") and
// rawQuery is appended as a query string (e.g. auth tokens). One that would
// make the playlist larger than maxManifestBytes is ErrManifestQueryTooLong.
func (s *TranscodeSession) GenerateFullManifest(segPrefix, rawQuery string) ([]byte, error) {
	segExt := hlsSegmentExtension(s.Opts())
	return s.generateSyntheticPlaylist(segPrefix, rawQuery, "seg_", segExt, segExt == ".m4s")
}

// playlistStartSegment is the first segment this session's complete VOD
// playlist lists, or zero for the historical whole-timeline playlist.
func (s *TranscodeSession) playlistStartSegment() int {
	opts := s.Opts()
	return syntheticPlaylistStartSegment(opts, syntheticSegmentCount(opts.TotalDuration, opts.SegmentDuration))
}

// syntheticSegmentCount is the number of fixed-duration segments the
// synthetic playlist lists for the media.
func syntheticSegmentCount(totalDuration float64, segmentDuration int) int {
	if segmentDuration <= 0 {
		segmentDuration = defaultSegmentDuration
	}
	if totalDuration <= 0 {
		totalDuration = float64(segmentDuration) // fallback: single segment
	}
	return max(1, int(math.Ceil(totalDuration/float64(segmentDuration))))
}

// generateSyntheticPlaylist lists the fixed-duration segments of the media
// under namePrefix%05d+ext. The video playlist and the subtitle rendition
// playlist share it, so both carry exactly the same segment timeline.
func (s *TranscodeSession) generateSyntheticPlaylist(segPrefix, rawQuery, namePrefix, segExt string, initMap bool) ([]byte, error) {
	opts := s.Opts()
	totalDur := opts.TotalDuration
	segDur := opts.SegmentDuration
	if segDur <= 0 {
		segDur = defaultSegmentDuration
	}
	if totalDur <= 0 {
		totalDur = float64(segDur) // fallback: single segment
	}
	segCount := syntheticSegmentCount(totalDur, segDur)
	start := syntheticPlaylistStartSegment(opts, segCount)

	queryDefinition, suffix, queryVersion, err := syntheticManifestQuery(segCount, rawQuery, opts.HLSVariableSubstitution)
	if err != nil {
		return nil, err
	}

	hlsVersion := 3
	if initMap {
		hlsVersion = 7
	}
	if queryVersion > hlsVersion {
		hlsVersion = queryVersion
	}

	var buf bytes.Buffer
	buf.Grow(segCount * (manifestSegmentBytes + len(suffix)))
	buf.WriteString("#EXTM3U\n")
	fmt.Fprintf(&buf, "#EXT-X-VERSION:%d\n", hlsVersion)
	buf.WriteString(queryDefinition)
	// Target duration is the maximum segment duration rounded to the nearest
	// integer. A frame-accurate GOP can slightly exceed the nominal segment
	// length (23.976 fps * 2 s rounds to 48 frames = 2.002 s), so advertise
	// SegDuration+1. EXTINF keeps the nominal duration and segment indexing is
	// unchanged.
	fmt.Fprintf(&buf, "#EXT-X-TARGETDURATION:%d\n", segDur+1)
	fmt.Fprintf(&buf, "#EXT-X-MEDIA-SEQUENCE:%d\n", start)
	buf.WriteString("#EXT-X-PLAYLIST-TYPE:VOD\n")

	if initMap {
		fmt.Fprintf(&buf, "#EXT-X-MAP:URI=\"%sinit.mp4%s\"\n", segPrefix, suffix)
	}

	for i := start; i < segCount; i++ {
		dur := float64(segDur)
		if i == segCount-1 {
			// Last segment covers the remainder.
			dur = totalDur - float64(i)*float64(segDur)
			if dur <= 0 {
				dur = float64(segDur)
			}
		}
		fmt.Fprintf(&buf, "#EXTINF:%.6f,\n", dur)
		fmt.Fprintf(&buf, "%s%s%05d%s%s\n", segPrefix, namePrefix, i, segExt, suffix)
	}

	buf.WriteString("#EXT-X-ENDLIST\n")
	return buf.Bytes(), nil
}

// syntheticPlaylistStartSegment is the first segment of a complete VOD
// playlist. An encoded generation that begins at a seek anchor produces
// segment files from that anchor; listing the earlier ones advertises media
// this generation cannot produce, and a player that prefetches the playlist's
// first entry would request one of them, making the segment layer restart a
// healthy encoder for bytes the player never plays. v3 plans anchored on a
// seek publish the same position as their timeline origin (see
// configureHLSTimelineV3), so the playlist's own clock and the client's agree.
//
// Every other caller keeps the historical whole-timeline playlist from segment
// zero: v1, Jellyfin compatibility, and seek restarts of a session that began
// at the source start all publish source-zero playlists.
func syntheticPlaylistStartSegment(opts TranscodeOpts, segCount int) int {
	if opts.StreamOriginSeconds <= 0 || strings.EqualFold(opts.TargetCodecVideo, "copy") {
		return 0
	}
	segDur := opts.SegmentDuration
	if segDur <= 0 {
		segDur = defaultSegmentDuration
	}
	start := int(math.Round(opts.StreamOriginSeconds / float64(segDur)))
	if start <= 0 {
		return 0
	}
	if segCount <= 0 {
		return 0
	}
	// A duration that rounds short of the anchor still lists its last segment
	// rather than an empty playlist.
	return min(start, segCount-1)
}

// GetSegment returns the file path of a named segment if it exists.
func (s *TranscodeSession) GetSegment(name string) (string, error) {
	// Sanitize the name to prevent directory traversal.
	clean := filepath.Base(name)
	segPath := filepath.Join(s.outputDir, clean)

	info, err := os.Stat(segPath)
	if err != nil {
		if os.IsNotExist(err) {
			return "", ErrSegmentNotFound
		}
		return "", fmt.Errorf("stat segment: %w", err)
	}
	if info.Size() <= 0 {
		// ffmpeg can create init.mp4 before it has written any bytes. Treat
		// zero-byte files as not-ready so callers fall back to WaitForSegment.
		return "", ErrSegmentNotFound
	}
	return segPath, nil
}

// SegmentLease binds an opened segment descriptor to the FFmpeg generation it
// came from. Keeping the descriptor open makes it a filesystem-backed lease: a
// concurrent prune may unlink the directory entry, but the response can still
// read the complete file on POSIX filesystems.
type SegmentLease struct {
	File            *os.File
	Info            os.FileInfo
	Generation      uint64
	GenerationToken string
}

// Close releases the opened segment descriptor.
func (l *SegmentLease) Close() error {
	return l.File.Close()
}

// OpenSegment opens a completed segment for serving and captures its FFmpeg
// generation atomically with the open.
//
// name must be a single file name inside the output directory. The open goes
// through os.Root, so a symlink in the directory cannot lead outside it: the
// subtitle filter alias points at the source media and must never be served as
// a segment.
func (s *TranscodeSession) OpenSegment(name string) (*SegmentLease, error) {
	lease, dv81, sessionID, err := s.openSegment(name)
	if errors.Is(err, ErrSegmentNotFound) && s.IsCopyVideo() {
		if segNum, parseErr := ParseSegmentNumber(name); parseErr == nil {
			s.noteUnplacedSegment(segNum)
		}
	}
	if err != nil || !dv81 {
		return lease, err
	}
	if err := s.convertDV81(name, lease, sessionID); err != nil {
		_ = lease.Close()
		return nil, err
	}
	return lease, nil
}

// openSegment is OpenSegment under s.mu. dv81 reports a
// DV7ToDV81BitstreamFilter session, whose file OpenSegment converts next;
// sessionID is read here because a restart replaces s.opts under s.mu.
func (s *TranscodeSession) openSegment(name string) (lease *SegmentLease, dv81 bool, sessionID string, err error) {
	if !servableSegmentName(name) {
		return nil, false, "", ErrSegmentNotFound
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	// Every serve attempt reaches OpenSegment (directly or through a wait loop),
	// and only a client request can start one. Record it before any early
	// return so a request for a generation that is already gone still counts as
	// the client trying.
	s.segmentRequested = true
	if s.restarting != nil {
		return nil, false, "", ErrSegmentNotFound
	}

	root, err := os.OpenRoot(s.outputDir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, false, "", ErrSegmentNotFound
		}
		return nil, false, "", fmt.Errorf("open segment directory: %w", err)
	}
	// Files opened through a Root hold their own descriptor and stay valid
	// after the Root closes.
	defer func() { _ = root.Close() }()
	// A DV7ToDV81BitstreamFilter session rewrites the leased file itself, so
	// a restart that replaces the name meanwhile cannot split what is
	// converted from what is served.
	flag := os.O_RDONLY
	if s.opts.VideoBitstreamFilter == DV7ToDV81BitstreamFilter {
		flag = os.O_RDWR
	}
	segment, err := root.OpenFile(name, flag, 0)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, false, "", ErrSegmentNotFound
		}
		return nil, false, "", fmt.Errorf("open segment: %w", err)
	}
	info, err := segment.Stat()
	if err != nil {
		_ = segment.Close()
		return nil, false, "", fmt.Errorf("stat segment: %w", err)
	}
	if !info.Mode().IsRegular() || info.Size() <= 0 {
		_ = segment.Close()
		return nil, false, "", ErrSegmentNotFound
	}
	// Bytes on disk are not the same as a whole segment. The HLS muxer still
	// holds "<name>.tmp" while it produces a media segment, and it truncates
	// and rewrites init.mp4 in place, so a request that races either can read a
	// prefix. Refuse that and let the caller wait or retry (ErrSegmentIncomplete)
	// instead of answering 200 with bytes the client cannot decode.
	if segmentTempInProgress(root, name) {
		_ = segment.Close()
		return nil, false, "", ErrSegmentIncomplete
	}
	if err := initSegmentComplete(name, segment, info.Size()); err != nil {
		_ = segment.Close()
		return nil, false, "", err
	}
	if s.segmentIncarnation == "" {
		s.segmentIncarnation = uuid.NewString()
	}
	return &SegmentLease{
		File:            segment,
		Info:            info,
		Generation:      s.segmentGeneration,
		GenerationToken: s.segmentGenerationTokenLocked(),
	}, s.opts.VideoBitstreamFilter == DV7ToDV81BitstreamFilter, s.opts.SessionID, nil
}

// convertDV81 rewrites a served file of a DV7ToDV81BitstreamFilter session
// in place before it is handed out: init.mp4's DOVI record, or a media
// segment's RPUs. dv81Mu serializes it, so no request sees a file mid-rewrite,
// without holding s.mu over the file I/O. It fails closed: a segment it cannot
// convert is not served under the plan's Dolby Vision 8.1 claim, so the client
// replans onto the next recipe. An init.mp4 that does not parse yet reads as
// not ready, like an empty one; one that parses but cannot carry 8.1 fails.
func (s *TranscodeSession) convertDV81(name string, lease *SegmentLease, sessionID string) error {
	s.dv81Mu.Lock()
	defer s.dv81Mu.Unlock()
	if name != hlsInitSegmentName && (!strings.HasSuffix(name, ".m4s") || s.dv81Converted[name] == lease.Generation+1) {
		return nil
	}
	// init.mp4 is converted only through its own lease. A media segment needs
	// just its track id and NAL length size: from the init already served, or
	// else read from the current init.mp4 without writing to it, which FFmpeg
	// may be rewriting after a restart.
	track := s.dv81Track
	if name == hlsInitSegmentName || track.NALLength == 0 {
		initTrack, err := s.dv81InitTrack(name, lease)
		switch {
		case errors.Is(err, dovirpu.ErrUnsupportedInit):
			slog.Error("playback: dolby vision 8.1 init segment cannot be converted", "session", sessionID, "error", err)
			return fmt.Errorf("convert init segment to dolby vision 8.1: %w", err)
		case err != nil:
			slog.Warn("playback: dolby vision 8.1 init segment not convertible yet", "session", sessionID, "error", err)
			return ErrSegmentNotFound
		}
		track, s.dv81Track = initTrack, initTrack
	}
	if name == hlsInitSegmentName {
		return nil
	}
	// A segment that cannot be converted, including one where no RPU
	// converted (dovirpu.ErrNoRPUConverted), is left unchanged and fails
	// every request.
	stats, err := dovirpu.ConvertSegmentFile(lease.File, track)
	if err != nil {
		slog.Error("playback: dolby vision 8.1 segment conversion failed", "session", sessionID, "segment", name, "error", err)
		return fmt.Errorf("convert segment to dolby vision 8.1: %w", err)
	}
	if stats.Dropped > 0 {
		slog.Warn("playback: dolby vision 8.1 RPUs left as HDR10", "session", sessionID, "segment", name,
			"dropped", stats.Dropped, "converted", stats.Converted)
	}
	if s.dv81Converted == nil {
		s.dv81Converted = make(map[string]uint64)
	}
	// Stored as generation+1 so the zero value means "never converted".
	s.dv81Converted[name] = lease.Generation + 1
	return nil
}

// dv81InitTrack converts the leased init.mp4 in place and returns its video
// track. For a media segment it reads the current init.mp4 read-only.
func (s *TranscodeSession) dv81InitTrack(name string, lease *SegmentLease) (dovirpu.Track, error) {
	if name == hlsInitSegmentName {
		return dovirpu.ConvertInitFile(lease.File)
	}
	root, err := os.OpenRoot(s.outputDir)
	if err != nil {
		return dovirpu.Track{}, err
	}
	defer func() { _ = root.Close() }()
	f, err := root.Open(hlsInitSegmentName)
	if err != nil {
		return dovirpu.Track{}, err
	}
	defer func() { _ = f.Close() }()
	return dovirpu.InitTrack(f)
}

// servableSegmentName reports whether name is a plain file name the segment
// route may open: local, a single path element, and not the subtitle filter
// alias.
func servableSegmentName(name string) bool {
	return filepath.IsLocal(name) && filepath.Base(name) == name && name != "." &&
		name != subtitleFilterAliasName
}

// OpenSegmentForGeneration opens a segment only when its generation token still
// names the generation that produced the opened descriptor. Empty tokens retain
// compatibility with URLs minted before generation fencing was introduced.
func (s *TranscodeSession) OpenSegmentForGeneration(name, generationToken string) (*SegmentLease, error) {
	lease, err := s.OpenSegment(name)
	if err != nil {
		return nil, err
	}
	if generationToken != "" && lease.GenerationToken != generationToken {
		_ = lease.Close()
		return nil, ErrStaleSegmentGeneration
	}
	return lease, nil
}

// FenceSegmentLease applies the generation check after a recovery or wait path
// that opened a descriptor before the request's token was revalidated.
func FenceSegmentLease(lease *SegmentLease, generationToken string) (*SegmentLease, error) {
	if lease == nil || generationToken == "" {
		return lease, nil
	}
	if lease.GenerationToken != generationToken {
		_ = lease.Close()
		return nil, ErrStaleSegmentGeneration
	}
	return lease, nil
}

// Close terminates the ffmpeg process and removes the temporary output directory.
func (s *TranscodeSession) Close() error {
	return s.shutdown(true)
}

// CloseProcess terminates the ffmpeg process but leaves the output directory in
// place. It is used when another session owns the same output directory (e.g. a
// concurrent reconstruct race loser): tearing down this duplicate must not wipe
// the segments and init.mp4 the winning session is actively serving.
//
// It advances the numeric generation, so a token minted before the stop no
// longer matches. Callers that are keeping the directory servable as a retained
// switchover predecessor must use CloseProcessRetained instead.
func (s *TranscodeSession) CloseProcess() error {
	return s.shutdown(false)
}

// CloseProcessRetained stops the process but keeps the output directory and the
// generation identity intact. A retained switchover predecessor must keep
// serving the exact sgen token its in-flight playlist was minted with; advancing
// the generation here would make every one-behind segment request a 412, which
// is the bug this method exists to avoid. Only the retained-overlap path may use
// it: every other stop advances the generation so a stopped session's stale
// timeline is fenced out.
func (s *TranscodeSession) CloseProcessRetained() error {
	err := s.shutdownProcess(false, false)
	// The stopped process may have died between opening a segment's temp file
	// and renaming it, and this directory keeps being served for the overlap: a
	// leftover would make that name look like a live writer for its duration.
	// CloseProcess deliberately does not do this, because its output directory
	// can belong to a live winning session that is still writing temp files.
	s.removeStaleSegmentTemps()
	return err
}

// shutdown kills the ffmpeg process and, when removeOutput is true, removes the
// temporary output directory. It advances the numeric generation.
func (s *TranscodeSession) shutdown(removeOutput bool) error {
	return s.shutdownProcess(removeOutput, true)
}

// shutdownProcess kills the ffmpeg process and, when removeOutput is true,
// removes the temporary output directory. bumpGeneration is false only for the
// retained switchover path, which must preserve the predecessor's published
// generation token (see CloseProcessRetained).
func (s *TranscodeSession) shutdownProcess(removeOutput, bumpGeneration bool) error {
	s.StopThrottler()
	// Cancel the context to kill the process (no mutex needed for cancel).
	if s.cancel != nil {
		s.cancel()
	}

	// Wait for the monitor goroutine to finish reaping the process.
	// This avoids a deadlock: the goroutine needs s.mu to mark running=false,
	// so we must not hold s.mu while waiting.
	// done is nil when no process was started (e.g. test-only sessions).
	if s.done != nil {
		<-s.done
	}

	if removeOutput {
		// A span record write still in flight (an origin probe can outlive
		// the request) must finish before the directory goes away.
		s.subtitleRecordMu.Lock()
		defer s.subtitleRecordMu.Unlock()
	}
	s.mu.Lock()
	defer s.mu.Unlock()

	s.running = false
	// Release the decoder-verdict evaluator so a closed session never keeps a
	// goroutine (or confirms a generation nobody is serving) alive.
	if s.decodeWatchCancel != nil {
		s.decodeWatchCancel()
		s.decodeWatchCancel = nil
	}
	s.inputCleanupOnce.Do(func() {
		if s.opts.InputCleanup != nil {
			s.opts.InputCleanup()
		}
	})
	if bumpGeneration {
		s.segmentGeneration++
		// A stopped/closed generation is not a restart successor: the old
		// playlist's timeline ended here, so retire any continuation lease
		// rather than letting a token from the last in-place restart cross it.
		s.restartStartSegment = 0
		s.restartPredecessorToken = ""
		s.restartRecipeStable = false
	}
	s.segmentPruneRunning = false

	// Clean up temporary directory.
	if removeOutput && s.outputDir != "" {
		s.outputRemoved = true
		if err := os.RemoveAll(s.outputDir); err != nil {
			return fmt.Errorf("remove output dir: %w", err)
		}
	}
	return nil
}

// Done returns a channel that closes when the current ffmpeg process exits.
func (s *TranscodeSession) Done() <-chan struct{} {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.done
}

// IsRunning reports whether the ffmpeg process is still running.
func (s *TranscodeSession) IsRunning() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.running
}

// processCanceledBySession reports whether the last process exit came from this
// session stopping its own ffmpeg — a decode-verdict reap, a restart, or a
// close — rather than from a crash. The exit monitor must not answer such an
// exit as worker loss: confirming a decoder rejection reaps the generation as
// the first step of the software-decode recovery, and tearing the playback
// session down in the window before the replacement installs would deny the
// recovery it just started.
func (s *TranscodeSession) processCanceledBySession() bool {
	if s == nil {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.processCanceled
}

// WaitError returns the error from the last ffmpeg process exit, or nil if
// the process exited cleanly. A nil return means all output was written
// successfully and segments should remain servable.
func (s *TranscodeSession) WaitError() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.waitErr
}

func IsHardwareTranscode(hwAccel string) bool {
	switch strings.ToLower(strings.TrimSpace(hwAccel)) {
	case "qsv", "vaapi", "nvenc", "cuda", "videotoolbox", "amf", "auto":
		return true
	default:
		return false
	}
}

// Opts returns the TranscodeOpts used to create this session (for testing).
func (s *TranscodeSession) Opts() TranscodeOpts {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.opts
}

// RecipeOpts returns the opts to persist for rebuilding the session. A
// keyframe-planned session's timeline is its plan, wherever a restart has
// moved the current run, so its recipe starts where its first run did: from
// the beginning, or at a resume's origin. The rebuild plans the same segments
// again, and a segment request restarts FFmpeg at the player's position.
// Once a run has set the plan's timeline, the recipe carries it too, so a
// rebuild without this directory's plan record lines its segments up with
// the ones the player has.
func (s *TranscodeSession) RecipeOpts() TranscodeOpts {
	// The assembler has its own lock; read it outside s.mu.
	timeline := s.KeyframePlanTimeline()
	s.mu.Lock()
	defer s.mu.Unlock()
	opts := s.opts
	if s.copyPlan != nil {
		opts.SeekSeconds, opts.StartSegmentNumber = s.planResumeSeconds, 0
		opts.StreamOriginSeconds, opts.CopySeekAnchorResolved = s.planStreamOrigin, s.planSeekAnchorResolved
		if timeline != nil {
			opts.KeyframePlanTimeline = timeline
		}
	}
	return opts
}

// SetAudioTrackIndex updates the audio track index in the session's opts.
// Must be called before Restart() to take effect on the new ffmpeg process.
func (s *TranscodeSession) SetAudioTrackIndex(index int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.opts.AudioTrackIndex = index
}

// SetRequireAudioTrack updates whether ffmpeg must fail rather than drop the
// selected audio track. Must be called before Restart() to take effect.
func (s *TranscodeSession) SetRequireAudioTrack(required bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.opts.RequireAudioTrack = required
}

// SetSourceAudioChannels updates the selected source track's channel count in
// the session's opts. Must be called before Restart() so the rebuilt ffmpeg
// command applies (or removes) the stereo-downmix loudness filter.
func (s *TranscodeSession) SetSourceAudioChannels(channels int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.opts.SourceAudioChannels = channels
}

// cleanStaleSegments removes segment files at or after startSegment and the
// old manifest so a restarted copy-mode FFmpeg process writes clean output.
// The init.mp4 is preserved — its codec configuration is derived from the
// source file and is identical across restarts.
func (s *TranscodeSession) cleanStaleSegments(startSegment int) {
	entries, err := os.ReadDir(s.outputDir)
	if err != nil {
		return
	}
	for _, entry := range entries {
		name := entry.Name()
		if name == "stream.m3u8" {
			_ = os.Remove(filepath.Join(s.outputDir, name))
			continue
		}
		if name == hlsInitSegmentName {
			continue
		}
		segNum, parseErr := ParseSegmentNumber(name)
		if parseErr != nil {
			continue
		}
		if segNum >= startSegment {
			_ = os.Remove(filepath.Join(s.outputDir, name))
		}
	}
}

// emittedStreamRecipe captures the opts fields that decide what bytes ffmpeg
// writes into the output directory. Two generations that agree on all of them
// emit interchangeable segments, so the older ones stay reusable for a backward
// seek; any difference makes the older segments wrong-generation media and
// their manifest a description of a stream that no longer exists.
type emittedStreamRecipe struct {
	videoCodec      string
	bitstreamFilter string
	toneMapMode     tonemap.Mode
	toneMapFilter   string
	hwAccel         string
	softwareEncode  bool
	nvdecHigh10     bool
}

func emittedRecipeOf(opts TranscodeOpts) emittedStreamRecipe {
	return emittedStreamRecipe{
		videoCodec:      strings.ToLower(strings.TrimSpace(opts.TargetCodecVideo)),
		bitstreamFilter: strings.TrimSpace(opts.VideoBitstreamFilter),
		toneMapMode:     opts.ToneMapMode,
		toneMapFilter:   strings.TrimSpace(opts.ToneMapFilter),
		hwAccel:         strings.ToLower(strings.TrimSpace(opts.HWAccel)),
		softwareEncode:  opts.softwareEncode,
		nvdecHigh10:     opts.nvdecHigh10 != nil,
	}
}

// cleanStaleOutputForRestart removes output the replacement generation must not
// inherit. Old segments are only reusable when the previous and next generation
// emit the identical recipe: a recipe change (copy to an encoded target, a
// tone-map mode or filter switch, a different hardware backend, a different
// sample entry or copy recipe version, an audio/packaging change) leaves both
// wrong-generation segments at or after the restart point and a manifest
// describing a stream the new process will never produce. Serving either mixes
// generations, and reading the stale manifest as produced progress makes the
// throttler pause a process that has not produced anything yet.
//
// A copy/remux restart with an unchanged recipe keeps its segments: the source
// bytes at a given timeline position are identical, so a seek back inside the
// retention window is served from the retained files instead of re-spawning
// FFmpeg. Segment boundaries for copy video follow source keyframes, but the
// numbering and origin are re-derived from the manifest on every restart, so
// retained files remain addressable.
//
// The previous recipe is read from the running process, not from the caller's
// options: SetAudioTrackIndex and SetSourceAudioChannels mutate s.opts before
// Restart, so a caller-supplied previous recipe would already describe the
// replacement and wrongly retain segments emitted with the earlier audio
// selection or filter.
//
// It reports whether it cleaned, so callers can log the decision.
func (s *TranscodeSession) cleanStaleOutputForRestart(first interface{}, rest ...interface{}) bool {
	switch v := first.(type) {
	case TranscodeOpts:
		if len(rest) < 2 {
			return false
		}
		previous := emittedRecipeOf(v)
		var next emittedStreamRecipe
		if nextOpts, ok := rest[0].(TranscodeOpts); ok {
			next = emittedRecipeOf(nextOpts)
		} else if nextRecipe, ok := rest[0].(emittedStreamRecipe); ok {
			next = nextRecipe
		}
		startSegment, _ := rest[1].(int)
		// Identical emitted recipes can safely reuse retained segments, including
		// copy-video restarts: absolute numbering keeps them on the same timeline.
		// Recipe changes must discard the replacement range to avoid wrong-track
		// or wrong-filter media being served.
		if previous == next {
			return false
		}
		s.cleanStaleSegments(startSegment)
		return true
	case emittedStreamRecipe:
		next := v
		var startSegment int
		if len(rest) > 0 {
			startSegment, _ = rest[0].(int)
		}
		s.mu.Lock()
		previous := s.runningRecipe
		s.mu.Unlock()
		if previous == next {
			return false
		}
		s.cleanStaleSegments(startSegment)
		return true
	default:
		return false
	}
}

// cleanSegmentsForAudioSwitch removes the manifest and every segment when next
// emits another audio recipe than the segments on disk, and reports whether it
// did. Segments before the restart point go too: a backward seek would replay
// the old track, and recovery can encode any of them again. A copy session
// can't always do that, since its recovery needs FFmpeg's playlist to list the
// segment, so it keeps them (see cleanStaleOutputForRestart).
//
// The recipe is recorded before the replacement starts, so a restart that rolls
// a failed switch back removes any segment written for the new track meanwhile.
func (s *TranscodeSession) cleanSegmentsForAudioSwitch(next TranscodeOpts) bool {
	previous, current := s.segmentAudioRecipe, audioRecipeKey(next)
	s.segmentAudioRecipe = current
	if previous == "" || previous == current || strings.EqualFold(next.TargetCodecVideo, "copy") {
		return false
	}
	s.cleanStaleSegments(0)
	return true
}

// cleanSegmentsForAudioSwitch removes the manifest and every segment when next
// emits another audio recipe than the segments on disk, and reports whether it
// did. Segments before the restart point go too: a backward seek would replay
// the old track, and recovery can encode any of them again. A copy session
// can't always do that, since its recovery needs FFmpeg's playlist to list the
// segment, so it keeps them (see cleanStaleOutputForRestart).
//
// The recipe is recorded before the replacement starts, so a restart that rolls
// a failed switch back removes any segment written for the new track meanwhile.
func (s *TranscodeSession) cleanSegmentsForAudioSwitch(next TranscodeOpts) bool {
	previous, current := s.segmentAudioRecipe, audioRecipeKey(next)
	s.segmentAudioRecipe = current
	if previous == "" || previous == current || strings.EqualFold(next.TargetCodecVideo, "copy") {
		return false
	}
	s.cleanStaleSegments(0)
	return true
}

// Restart kills the current ffmpeg process and starts a new one seeking to
// the given position. startSegment sets -hls_segment_start_number so that
// output filenames align with the expected segment numbering. Existing segment
// files are preserved so backward seeks can reuse them, but only while the
// replacement generation emits the same recipe; copy-mode restarts and
// recipe-changing restarts clean the manifest and the segments at or after the
// restart point (see cleanStaleOutputForRestart), and an encoded session's
// audio switch cleans every segment (see cleanSegmentsForAudioSwitch).
func (s *TranscodeSession) Restart(ctx context.Context, seekSeconds float64, startSegment int) error {
	return s.restart(ctx, seekSeconds, startSegment, 0, false, 0)
}

// RestartWithCopySeekAnchor restarts a copy-video stream with the keyframe
// origin resolved for this specific seek. Keeping this metadata explicit
// prevents a prior seek's origin from being reused after an audio switch.
func (s *TranscodeSession) RestartWithCopySeekAnchor(
	ctx context.Context,
	seekSeconds float64,
	startSegment int,
	streamOriginSeconds float64,
) error {
	return s.restart(ctx, seekSeconds, startSegment, streamOriginSeconds, true, 0)
}

// RestartSegment resolves and applies one missing-segment recovery as a single
// operation. Callers hold their session lifecycle lock around this method so
// the manifest used for copy-anchor mapping cannot be replaced by another
// restart before the resolved numbering is applied.
func (s *TranscodeSession) RestartSegment(ctx context.Context, segNum int) (SegmentRecoveryTarget, bool, error) {
	return s.RestartSegmentForRecovery(ctx, segNum, 0)
}

// RestartSegmentSince is RestartSegment for a request that decided to restart
// while the FFmpeg started at seenGeneration (its decision's
// Progress.GenerationStartedAt) was running. If another restart has replaced
// that FFmpeg since, and the new one already has the segment or is about to
// write it, the request waits for it instead of replacing that run: two
// requests for nearby segments far ahead must not restart one after the
// other, each discarding the other's run. A zero seenGeneration restarts
// unless a planned session already has the segment assembled on disk.
//
// An encoded session restarts at the lowest segment of the run of requests
// waiting just below segNum (see lowestWaitingSegment), so the new FFmpeg
// writes those too.
func (s *TranscodeSession) RestartSegmentSince(ctx context.Context, segNum int, seenGeneration time.Time) (SegmentRecoveryTarget, bool, error) {
	// A request can wait on the lifecycle lock behind another restart, and a
	// player that seeks again abandons it. Restarting for it would move FFmpeg
	// to a position nobody wants and delay the restart the player now waits
	// on. Once started, a restart runs to completion (see restart).
	if err := ctx.Err(); err != nil {
		return SegmentRecoveryTarget{}, false, err
	}
	if s.SegmentRecoverySuperseded(seq) {
		return SegmentRecoveryTarget{}, false, ErrSegmentRecoverySuperseded
	}
	target, ok, err := s.ResolveSegmentRecoveryTarget(ctx, segNum)
	if err != nil || !ok {
		return SegmentRecoveryTarget{}, ok, err
	}
	if !seenGeneration.IsZero() && s.plannedRunCoversSince(segNum, seenGeneration) {
		return target, true, nil
	}
	if s.copyGroups != nil && s.copyGroups.segmentOnDisk(segNum) {
		// Assembled while this request waited to restart: the FFmpeg that
		// wrote it is the one a restart would replace.
		return target, true, nil
	}
	// The restart reset the request frontier to the requests waiting on its
	// run; this request is the new run's.
	defer s.noteSegmentRequest(segNum)

	if target.CopySeekAnchorResolved {
		err = s.restart(
			ctx,
			target.SeekSeconds,
			target.StartSegmentNumber,
			target.StreamOriginSeconds,
			true,
			seq,
		)
	} else {
		err = s.restart(ctx, target.SeekSeconds, target.StartSegmentNumber, 0, false, seq)
	}
	if err != nil {
		return SegmentRecoveryTarget{}, false, err
	}
	return target, true, nil
}

// restartFlight carries the outcome of an in-flight restart so a concurrent
// caller waits for it and receives the result instead of assuming success and
// falling through to a stream the failed restart never produced.
type restartFlight struct {
	done chan struct{}
	err  error
	// startSegment is the first segment the replacement FFmpeg writes.
	startSegment int
}

// ffmpegFilterSetupFailure is the line FFmpeg prints when it cannot configure
// a filter graph. Silo runs FFmpeg at -loglevel error, so FFmpeg's reason for
// rebuilding a graph mid-stream (an info line) is never captured; this is.
const ffmpegFilterSetupFailure = "Error reinitializing filters!"

// gpuDecodeFailedFilterSetupLocked reports whether the last generation decoded
// on an Intel GPU and exited by itself because FFmpeg could not configure its
// filter graph. That is how a QSV or VAAPI transcode dies when the VAAPI
// decoder replaces its frames context mid-stream: the rebuilt graph cannot
// feed hardware frames to the encoder that is already open, and it fails at
// the same frame on every restart. CPU-decoded frames reach the same graph
// through an upload, so the restart takes that route once. The same goes for
// a generation stopped at FFmpeg's AV1 decoder rejection
// (ffmpegAV1HardwareDecodeUnavailable): the same command would be stopped
// again. The caller holds s.mu.
//
// The line also follows unrelated graph failures. Those sessions were failing
// anyway and lose only GPU decode. NVENC is left out: with CPU decode an
// explicit NVENC setting encodes on libx264.
func (s *TranscodeSession) gpuDecodeFailedFilterSetupLocked() bool {
	if s.running || s.waitErr == nil || s.stderr == nil || s.opts.SoftwareVideoDecode || s.opts.gpuDecodeFailed {
		return false
	}
	if s.opts.HWAccel != transcodeHWQSV && s.opts.HWAccel != transcodeHWVAAPI {
		return false
	}
	stderr := s.stderr.String()
	// A failed subtitle transfer can also trigger a generic graph error.
	// Keep the decoder when changing the compositor can fix the failure.
	return strings.Contains(stderr, ffmpegAV1HardwareDecodeUnavailable) ||
		(strings.Contains(stderr, ffmpegFilterSetupFailure) && !gpuCompositeFailure(s.opts, stderr))
}

// gpuCompositeFailedLocked reports a GPU subtitle failure. A restart can
// composite on the CPU and retain hardware decode and encode. The caller
// holds s.mu.
func (s *TranscodeSession) gpuCompositeFailedLocked() bool {
	if s.running || s.waitErr == nil || s.stderr == nil {
		return false
	}
	return gpuCompositeFailure(s.opts, s.stderr.String())
}

func (s *TranscodeSession) gpuSubtitleScaleFailedLocked() bool {
	return !s.running && s.waitErr != nil && s.stderr != nil && gpuSubtitleScaleFailure(s.opts, s.stderr.String())
}

// crashState reports, in one read, whether FFmpeg exited with an error and has
// not been restarted, and whether the next restart can recover by changing
// the decoder, subtitle compositor or scaler.
func (s *TranscodeSession) crashState() (crashed, restartsOnCPU bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.running || s.waitErr == nil {
		return false, false
	}
	return true, s.gpuDecodeFailedFilterSetupLocked() || s.gpuCompositeFailedLocked() || s.gpuSubtitleScaleFailedLocked()
}

// restartToneMapValidationTimeout bounds the tone-map source recheck on a
// restart. It is deliberately shorter than the caller's post-restart segment
// wait (30s) so a slow validation cannot consume the entire recovery window.
var restartToneMapValidationTimeout = 20 * time.Second

func (s *TranscodeSession) restart(
	ctx context.Context,
	seekSeconds float64,
	startSegment int,
	streamOriginSeconds float64,
	copySeekAnchorResolved bool,
	recoverySeq uint64,
) error {
	// Drive the shared evaluator before taking the lock: a suspected
	// generation whose observation deadline has passed confirms here exactly as
	// it would for serving or a waiter, so restart refuses the same way every
	// other verdict path does.
	s.evaluateDecodeVerdict()
	// The restart this call owns, resolved under the session lock. A numbered
	// request that arrives while an older restart is in flight is the viewer's
	// newer target: it waits for the older restart (which may already have
	// killed its process), then owns the next one instead of returning the
	// older restart's result and leaving the generation at the position the
	// viewer left.
	var flight *restartFlight
	var opts TranscodeOpts
	var previousRecipe emittedStreamRecipe
	var refreshInput func(context.Context) (string, func(), error)
	var cancelCurrent context.CancelFunc
	var done chan struct{}
	for {
		s.mu.Lock()
		// A source candidate already stamped known-bad must not be rebuilt: the
		// caller rotates on the next failure recovery instead of looping on the
		// same bad transport.
		if s.demuxStamped {
			s.mu.Unlock()
			return ErrVirtualSourceDemuxFailed
		}
		// A decoder-rejected generation must not be rebuilt either: the bytes are
		// undecodable, so a restart would only re-encode the same failure. The
		// gated verdict keeps healthy mid-stream sessions restartable; only a
		// storm with no output since this generation started refuses.
		if s.sourceRejectedLocked() {
			s.mu.Unlock()
			return ErrSourceDecodeRejected
		}
		// The last check before ownership: a seek recorded after
		// RestartSegmentForRecovery's earlier read must still refuse here, or
		// a superseded request moves FFmpeg to the position the viewer already
		// replaced and becomes the live generation.
		if recoverySeq != 0 && s.newestSeekSeq > recoverySeq {
			s.mu.Unlock()
			return ErrSegmentRecoverySuperseded
		}
		// Single-flight: a second caller arriving while a restart is in
		// progress must not kill the process the first restart just started.
		if s.restarting != nil {
			flight = s.restarting
			inflightSeq := s.restartRecoverySeq
			s.mu.Unlock()
			<-flight.done
			// An unnumbered caller (a plan-level restart) is not a viewer seek and
			// keeps the historical behavior: it takes the in-flight outcome. A
			// numbered caller is newer than the in-flight restart when that
			// restart was plan-level (no arrival number) or arrived earlier.
			if recoverySeq == 0 || (inflightSeq != 0 && recoverySeq <= inflightSeq) {
				return flight.err
			}
			s.evaluateDecodeVerdict()
			continue
		}
		flight = &restartFlight{done: make(chan struct{})}
		s.restarting = flight
		// Requests numbered after this one name newer viewer targets than the
		// position this restart is about to produce. A plan-level restart (recovery
		// seq zero) has no such number, so its own target segment is what a newer
		// seek is measured against.
		s.restartRecoverySeq = recoverySeq
		s.restartTargetSegment = startSegment
		opts = s.opts
		// The running process's recipe, not the possibly-mutated opts: a caller
		// that changed the audio selection before Restart leaves s.opts describing
		// the replacement, and only the frozen recipe proves the retained segments
		// came from the same emitted bytes.
		previousRecipe = s.runningRecipe
		refreshInput = s.opts.RefreshInput
		cancelCurrent = s.cancel
		done = s.done
		s.mu.Unlock()
		<-flight.done
		return flight.err
	}
	if s.closing {
		s.mu.Unlock()
		return errSessionClosing
	}
	flight := &restartFlight{done: make(chan struct{}), startSegment: startSegment}
	s.restarting = flight
	opts := s.opts
	scaleFailed := s.gpuSubtitleScaleFailedLocked()
	compositeOnCPU := !scaleFailed && s.gpuCompositeFailedLocked()
	decodeOnCPU := !scaleFailed && s.gpuDecodeFailedFilterSetupLocked()
	cancelCurrent := s.cancel
	done := s.done
	s.mu.Unlock()
	if scaleFailed {
		opts.gpuSubtitleScaleFailed = true
	}
	if decodeOnCPU {
		// The same command would fail the same way at the same frame. Decide
		// before the tone-map recheck below, so it validates the route this
		// restart will run.
		opts.gpuDecodeFailed = true
	}
	if compositeOnCPU {
		opts.gpuCompositeFailed = true
	}
	// Validate before stopping a working generation. A planned remux
	// can retain segments from that generation across seeks, so it must
	// never fill a gap with bytes from a replacement file.
	validationCtx, cancelValidation := context.WithTimeout(context.WithoutCancel(ctx), restartToneMapValidationTimeout)
	if s.copyPlan != nil {
		flight.err = s.copyPlan.checkSource(validationCtx, opts.InputPath)
	} else if err := validateToneMapSource(validationCtx, opts); err != nil {
		flight.err = fmt.Errorf("validate tone-map source before restart: %w", err)
	}
	cancelValidation()
	if flight.err != nil {
		s.mu.Lock()
		s.restarting = nil
		s.mu.Unlock()
		close(flight.done)
		return flight.err
	}
	previousThrottleSeconds := s.StopThrottler()
	if s.copyGroups != nil && done != nil {
		// Let the run being replaced set the session's timeline first.
		s.copyGroups.awaitTimeline(ctx, done)
	}

	// Kill current process without removing output directory.
	if cancelCurrent != nil {
		cancelCurrent()
	}
	if done != nil {
		<-done
	}
	// The reaped process may have died between opening a segment's temp file and
	// renaming it; a leftover would look like a live writer for that name.
	s.removeStaleSegmentTemps()
	s.closeSubtitleSpan()

	// A planned stream's complete VOD playlist keeps the same segment numbers
	// across a restart, so a seek restart lands on the plan's exact segment
	// boundary and FFmpeg continues from there. Backward segments stay on
	// disk; the requested segment remains the throttler's target.
	if s.copyPlan != nil {
		if !copySeekAnchorResolved {
			// A direct restart (an audio switch, or a caller that resolved no
			// anchor) still starts at the planned boundary containing the
			// request, so the replacement cuts the plan's own segments.
			if segmentStart, segment, ok := s.copyPlan.seekTarget(seekSeconds); ok {
				seekSeconds, _ = s.copyPlan.segmentSeekPosition(segment)
				startSegment = segment
				streamOriginSeconds = segmentStart
				copySeekAnchorResolved = true
			}
		}
		if copySeekAnchorResolved && startSegment >= 0 && startSegment < len(s.copyPlan.durations) {
			// The caller's request already names a planned segment; add its
			// bias so the demuxer lands on that boundary keyframe.
			if request, ok := s.copyPlan.segmentSeekPosition(startSegment); ok {
				seekSeconds = request
			}
		}
	}
	requestedSegment := startSegment

	s.mu.Lock()
	s.running = false
	s.waitErr = nil
	// The reap above belongs to the generation this restart just killed, not to
	// the replacement attempt that follows. A replacement that never publishes
	// must answer a retryable failure rather than the dead generation's
	// self-teardown verdict (which would fence a URL with no successor).
	s.processCanceled = false
	s.restartPublishFailed = false
	if s.stderr != nil {
		s.stderr.Reset()
	}
	// The copy plan may have moved the target above; requests are measured
	// against the position the replacement really produces from.
	s.restartTargetSegment = startSegment
	// Open the decoder-verdict generation as soon as the old process is dead
	// and before the replacement's stderr writer is created: this fences the
	// dead process's late stderr and any in-flight evaluator away from the
	// replacement, and lets the new writer capture the new generation.
	s.resetDecodeVerdictLocked()
	s.restartCount++
	if refreshedPath != "" {
		if refreshedPath == opts.InputPath {
			// A refresh that hands back the same path is a reuse of the pinned
			// transport: the resource the existing cleanup releases is exactly
			// the one the replacement opens, so retaining that cleanup is what
			// keeps the live relay alive. A cleanup the refresh returned for the
			// same path is a redundant registration, not the retained input's
			// owner, so release it here rather than leaking it until session
			// close (#158).
			if refreshedCleanup != nil {
				refreshedCleanup()
			}
		} else {
			// A genuinely new input: release the previous cleanup exactly once,
			// then adopt the replacement. The replacement cleanup is installed
			// for release on session close and is deliberately never invoked
			// here, so the swap can neither leak the old input nor tear down the
			// replacement (#158).
			if opts.InputCleanup != nil {
				opts.InputCleanup()
			}
			opts.InputPath = refreshedPath
			opts.InputCleanup = refreshedCleanup
			s.opts.InputPath = refreshedPath
			s.opts.InputCleanup = refreshedCleanup
		}
	}
	nextRecipe := emittedRecipeOf(opts)
	recipeUnchanged := previousRecipe == nextRecipe
	// Identify the exact generation this restart displaces. Continuation serving
	// is fenced on this relationship rather than on the segment number alone:
	// only the immediate predecessor can be the same timeline, and only a
	// restart that kept the emitted recipe can reuse its init/track identity.
	// The rotation itself is published only once the replacement process is
	// running (see below): rotating here would fence the live token while the
	// successor may still fail to spawn, leaving every later request stale with
	// no generation to reload.
	if s.segmentIncarnation == "" {
		s.segmentIncarnation = uuid.NewString()
	}
	predecessorToken := s.segmentGenerationTokenLocked()
	nextGeneration := s.segmentGeneration + 1
	s.segmentPruneRunning = false
	preStartRangePrunable := opts.SegmentRetentionSeconds > 0 && s.lastPruneFloor < startSegment
	s.lastRequestedSegment = startSegment
	s.lastCompletedSegment = startSegment - 1
	s.unplacedSegmentAt = time.Time{}
	// The new run's first requests are the ones waiting at and just above
	// its start, including those about to join it.
	s.requestFrontier = s.waitingRunEndLocked(startSegment-1, 1)
	if preStartRangePrunable {
		// Every restart preserves files below startSegment. Keep an older prune
		// cursor reachable until replacement downloads age out that range, even
		// when the reported restart position trails the download high-water mark.
		s.pruneBeforeStart = true
	} else {
		s.lastPruneFloor = startSegment - 1
		s.pruneBeforeStart = false
	}
	s.lastPruneHighWater = startSegment - 1
	hwWorkloadDevice := s.hwWorkloadDevice
	s.mu.Unlock()

	previousOpts := opts

	opts.vulkanQueue, opts.vulkanQueueRetry = false, false
	opts.SeekSeconds = seekSeconds
	opts.StartSegmentNumber = startSegment
	if strings.EqualFold(opts.TargetCodecVideo, "copy") {
		// A seek restart describes a new emitted timeline. Never retain the
		// previous copy seek's keyframe origin when the caller has not resolved
		// a replacement; falling back to SeekSeconds is conservative and matches
		// the behavior of recipes created before copy anchors were introduced.
		opts.StreamOriginSeconds = streamOriginSeconds
		opts.CopySeekAnchorResolved = copySeekAnchorResolved
	}
	opts.FastStart = false // a seek restart is not a fresh start
	// The first frame cannot establish orientation after a seek.
	opts.resetHigh10NVDEC()
	if subtitleRenditionActive(opts) {
		// Name the cue file for the generation this attempt will publish. A
		// failed attempt publishes nothing, so the next one reuses the number.
		opts.subtitleCueFile = subtitleCueFileName(s.subtitleCueBase + nextGeneration)
	}

	// Old segments are only reusable when this generation emits the same recipe
	// as the previous one; otherwise they, and the manifest describing them,
	// have to go before the replacement process starts.
	if s.copyGroups != nil {
		// Segments already assembled belong to the plan, not to a run, so
		// they stay; only the previous run's groups go.
		opts.copyGroupPrefix = s.copyGroups.startRun(startSegment, audioRecipeKey(opts), generation)
	} else if s.cleanSegmentsForAudioSwitch(opts) {
		log.Printf("playback: cleaned transcode output of the previous audio track before restart at segment %d", startSegment)
	} else if s.cleanStaleOutputForRestart(previousOpts, opts, startSegment) {
		log.Printf("playback: cleaned stale transcode output at/after segment %d before restart (video %q -> %q)",
			cleanedFrom, previousRecipe.videoCodec, opts.TargetCodecVideo)
	}

	// The previous process released its reservation before closing done. Keep
	// this session on the same concrete GPU while accounting for the replacement
	// process as a new active workload.
	releaseHWDevice := func() {}
	if hwWorkloadDevice != "" {
		releaseHWDevice = reserveConcreteHWDevice(hwWorkloadDevice)
	}

	// Recheck device load after reserving the replacement. Another
	// viewer may have joined or left since the previous generation.
	if opts.HWAccel == transcodeHWQSV {
		if qsvGPUTextSubtitleEligible(opts) {
			opts, _ = resolveGPUTextSubtitleContext(context.WithoutCancel(ctx), opts)
		}
		opts.sdrCaps.qsvDecodeAhead = sdrCapFlag(qsvDecodeAhead(opts, effectiveTargetVideoCodec(opts)))
		opts.sdrCaps.qsvSubtitleScale, opts.sdrCaps.qsvOneThread, opts.sdrCaps.qsvImages = qsvSubtitleScaleCapability(context.WithoutCancel(ctx), ResolveFFmpegPath(opts.FFmpegPath), opts)
	}
	args := buildFFmpegArgs(opts)
	bin := opts.FFmpegPath
	if bin == "" {
		bin = ffmpegBinary()
	}

	log.Printf("playback: ffmpeg restart cmd: %s %s", bin, strings.Join(args, " "))
	s.logFFmpegEvent(ctx, "ffmpeg process restart", "")

	// As on initial start, the caller bounds synchronous validation; the new
	// FFmpeg process keeps running after the segment request completes.
	ctx, cancel := context.WithCancel(context.WithoutCancel(ctx))
	cmd := fspath.CommandContext(ctx, bin, args...)
	stdinPipe, err := cmd.StdinPipe()
	if err != nil {
		cancel()
		releaseHWDevice()
		s.mu.Lock()
		flight.err = err
		s.restarting = nil
		s.waitErr = err
		s.restartPublishFailed = true
		s.mu.Unlock()
		close(flight.done)
		return fmt.Errorf("create stdin pipe: %w", err)
	}
	cmd.Dir = opts.OutputDir
	cmd.Stderr = s.newStderrWriter(ctx)
	cmd.WaitDelay = 3 * time.Second
	progressPipe, progressErr := attachProgressPipe(cmd, opts)
	if progressErr != nil {
		cancel()
		s.mu.Lock()
		flight.err = progressErr
		s.restarting = nil
		s.waitErr = progressErr
		s.restartPublishFailed = true
		s.mu.Unlock()
		close(flight.done)
		return fmt.Errorf("create progress pipe: %w", progressErr)
	}

	// As in StartTranscode, stamp the generation before the process can write.
	inheritedManifest := statManifest(opts.OutputDir)
	releaseHWDevice = trackEncoder(opts, releaseHWDevice)
	startedAt := time.Now()
	// A concurrent stop can unregister this session between the manager's
	// guarded check and this respawn. Re-check under no session lock right
	// before spawning so a closed session is not rebuilt at all.
	if !s.lifecycleAliveNow() {
		cancel()
		releaseHWDevice()
		if progressPipe != nil {
			_ = progressPipe.Close()
		}
		s.mu.Lock()
		flight.err = ErrSessionSuperseded
		s.restarting = nil
		s.waitErr = ErrSessionSuperseded
		s.restartPublishFailed = true
		s.mu.Unlock()
		close(flight.done)
		return ErrSessionSuperseded
	}
	if err := cmd.Start(); err != nil {
		processmetrics.Record(processmetrics.Transcode, nil, err, ctx.Err())
		cancel()
		releaseHWDevice()
		s.mu.Lock()
		flight.err = err
		s.restarting = nil
		s.waitErr = err
		s.restartPublishFailed = true
		s.mu.Unlock()
		close(flight.done)
		s.logFFmpegEvent(ctx, "ffmpeg process exit error", err.Error())
		return fmt.Errorf("restart ffmpeg: %w", err)
	}

	s.mu.Lock()
	if s.stdinPipe != nil {
		_ = s.stdinPipe.Close()
	}
	s.cmd = cmd
	s.cancel = cancel
	// An audio switch sets its options, then waits to restart FFmpeg behind
	// this restart, which began with the old ones: keep the switch's.
	latest := s.opts
	s.opts = opts
	s.opts.AudioTrackIndex = latest.AudioTrackIndex
	s.opts.RequireAudioTrack = latest.RequireAudioTrack
	s.opts.SourceAudioChannels = latest.SourceAudioChannels
	s.running = true
	s.restarting = nil
	// Publish the generation rotation now that a replacement process exists:
	// every fence answered from here on has a live successor behind it, and a
	// restart that failed above never invalidated the displaced token.
	s.segmentGeneration = nextGeneration
	s.restartPredecessorToken = predecessorToken
	// Record the absolute segment the replacement generation starts producing
	// at. A client still holding the displaced generation's playlist can then be
	// served from this generation for segments at or after this number, because
	// absolute segment numbering makes them the same timeline position.
	s.restartStartSegment = startSegment
	s.restartRecipeStable = recipeUnchanged
	s.restartPublishFailed = false
	// A successful replacement generation supersedes any latched failure from a
	// prior detached restart: the segment request path must not keep answering
	// the old verdict for a session that is producing again.
	s.asyncRestartErr = nil
	s.stdinPipe = stdinPipe
	s.lastRequestedSegment = requestedSegment
	s.lastCompletedSegment = startSegment - 1
	s.beginGeneration(startedAt)
	progressGeneration := s.progressGeneration
	// The verdict generation was already opened when the old process died,
	// before this replacement's stderr writer was created; do not bump it
	// again here or that writer would be fenced as stale.
	s.inheritedManifest = inheritedManifest
	s.startSubtitleSpanLocked(opts)
	s.done = make(chan struct{})
	hook := s.restartHook
	s.mu.Unlock()
	s.saveSubtitleSpans()
	close(flight.done)

	go s.monitorFFmpeg(ctx, cmd, s.done, releaseHWDevice)
	if progressPipe != nil {
		go s.consumeProgress(progressPipe, progressGeneration)
	}

	// Re-check after spawning: a stop that unregistered the session while this
	// process was starting already closed the previous one, so it would not have
	// killed this replacement. Stop it and wait for the reap so no ffmpeg
	// survives the close.
	if !s.lifecycleAliveNow() {
		cancel()
		if done := s.Done(); done != nil {
			<-done
		}
		return ErrSessionSuperseded
	}

	if hook != nil {
		hook(ctx)
	}

	return nil
}

// WaitForSegment polls until the named segment file exists on disk or the
// timeout expires. Returns the segment file path on success.
//
// Segments are served as soon as they appear on disk. The -hls_flags temp_file
// flag ensures ffmpeg writes to a .tmp file and atomically renames on completion,
// so a successful stat means the segment is fully written.
func (s *TranscodeSession) WaitForSegment(name string, timeout time.Duration) (string, error) {
	clean := filepath.Base(name)
	segPath := filepath.Join(s.outputDir, clean)

	deadline := time.After(timeout)
	for {
		info, statErr := os.Stat(segPath)
		segReady := statErr == nil && info.Size() > 0
		if segReady {
			return segPath, nil
		}

		s.mu.Lock()
		running := s.running
		restarting := s.restarting != nil
		waitErr := s.waitErr
		canceled := s.processCanceled
		publishFailed := s.restartPublishFailed
		virtualInput := isVirtualInputPath(s.opts.CanonicalInputPath)
		s.mu.Unlock()

		// A revoked generation reports its typed verdict ahead of every other
		// wait outcome: the bytes will never arrive, so the deadline,
		// exit-error, and restart branches below must not reclassify it.
		// Virtual-scoped like the manifest wait: local segment waits keep
		// their legacy timeout behavior. The check runs every 100ms tick
		// alongside the stat, so no notification channel is needed.
		if virtualInput && s.IsSourceRejected() {
			return "", ErrSourceDecodeRejected
		}

		if restarting {
			select {
			case <-deadline:
				return "", ErrSegmentNotFound
			case <-time.After(outputPollInterval):
				continue
			}
		}

		if !running && waitErr != nil {
			if publishFailed {
				// Same unpublished-rebuild verdict as the open-segment wait: the
				// token still names the dead generation, so this is a retry, not
				// a fence.
				return "", fmt.Errorf("%w: %w", ErrManifestNotReady, waitErr)
			}
			if canceled {
				// Our own teardown killed this generation. Its bytes are gone
				// with it, so answer the stale timeline (the client reloads the
				// manifest) instead of a transcode failure the client would
				// report as failure_recovery against a recipe that never failed.
				return "", ErrStaleSegmentGeneration
			}
			stderr := ""
			if s.stderr != nil {
				stderr = truncateStderr(s.stderr.String())
			}
			if stderr != "" {
				return "", fmt.Errorf("%w: %w (stderr: %s)", ErrTranscodeFailed, waitErr, stderr)
			}
			return "", fmt.Errorf("%w: %w", ErrTranscodeFailed, waitErr)
		}
		// If ffmpeg finished cleanly but the segment doesn't exist,
		// it won't appear later — fail fast.
		if !running {
			return "", ErrSegmentNotFound
		}

		select {
		case <-deadline:
			return "", ErrSegmentNotFound
		case <-time.After(outputPollInterval):
		}
	}
}

// WaitForOpenSegmentContext is the opened-file counterpart to WaitForSegment.
// It closes the stat-to-open race for HTTP serving while preserving the same
// restart and ffmpeg-exit error contract. It returns ctx.Err() as soon as ctx
// ends, so a request the client abandoned stops polling, and does not stop
// FFmpeg.
func (s *TranscodeSession) WaitForOpenSegmentContext(ctx context.Context, name string, timeout time.Duration) (*SegmentLease, error) {
	return s.waitForOpenSegmentContext(ctx, name, timeout, 0, "", 0)
}

// WaitForOpenSegmentRecoveryContext is WaitForOpenSegmentContext for a request
// that was numbered by BeginSegmentRecovery. A newer seek replaces the target
// this request is waiting for, so the wait ends at that seek instead of
// spending its whole head budget and then restarting FFmpeg at a position the
// viewer has already left. A stall watchdog runs when stall is positive. A zero
// sequence keeps the historical wait.
func (s *TranscodeSession) WaitForOpenSegmentRecoveryContext(ctx context.Context, name, generationToken string, seq uint64, timeout, stall time.Duration) (*SegmentLease, error) {
	return s.waitForOpenSegmentContext(ctx, name, timeout, stall, generationToken, seq)
}

// WaitForOpenSegmentGenerationContext is WaitForOpenSegmentContext for a
// request that named a segment generation. A wait can outlast the generation
// it belongs to (an in-place restart rotates it while the request is still
// ahead of the produced head). The old token cannot be served from that
// generation's files, so the wait answers the stale-generation verdict at the
// rotation instead of spending its whole head budget on bytes the fence will
// refuse. An empty token keeps the unfenced behavior.
func (s *TranscodeSession) WaitForOpenSegmentGenerationContext(ctx context.Context, name, generationToken string, timeout time.Duration) (*SegmentLease, error) {
	return s.waitForOpenSegmentContext(ctx, name, timeout, 0, generationToken, 0)
}

// SegmentCompletionBudget is how long a request may wait for a name this
// session has opened but not finished writing. It is the same budget a missing
// segment gets, so a request that races a writer's last bytes is served the
// whole segment instead of a retry, and a writer that never completes answers
// ErrSegmentIncomplete inside the client's own read allowance.
func (s *TranscodeSession) SegmentCompletionBudget() time.Duration {
	return segmentWaitTimeout(s.Opts().SegmentDuration)
}

// WaitForOpenSegmentWithStall is WaitForOpenSegment with a produced-head
// watchdog. A wait may use the full timeout while the encoder keeps advancing
// the head; if the head does not move for stall, it returns ErrSegmentStalled
// so the caller can restart the generation instead of treating a slow encode
// as a dead segment.
func (s *TranscodeSession) WaitForOpenSegmentWithStall(name string, timeout, stall time.Duration) (*SegmentLease, error) {
	return s.waitForOpenSegment(name, timeout, stall)
}

// WaitForOpenSegmentWithStallGeneration is WaitForOpenSegmentWithStall for a
// generation-scoped request; see WaitForOpenSegmentGenerationContext.
func (s *TranscodeSession) WaitForOpenSegmentWithStallGeneration(name, generationToken string, timeout, stall time.Duration) (*SegmentLease, error) {
	return s.waitForOpenSegmentContext(context.Background(), name, timeout, stall, generationToken, 0)
}

// checkSegmentStall samples produced-head progress at most twice a second and
// reports ErrSegmentStalled when the head has not moved for stall. It is split
// from the wait loop so the recovery condition stays readable.
func (s *TranscodeSession) checkSegmentStall(now time.Time, stall time.Duration, lastCheck *time.Time, lastHead *int, lastHeadAt, lastTempAt *time.Time, lastTempSize *int64) error {
	if !lastCheck.IsZero() && now.Sub(*lastCheck) < 500*time.Millisecond {
		return nil
	}
	progress := s.SegmentProgress(now)
	*lastCheck = now
	if !progress.HasManifest || progress.ProducedHead < progress.StartSegmentNumber {
		return nil
	}
	if progress.ProducedHead != *lastHead {
		*lastHead = progress.ProducedHead
		*lastHeadAt = now
	}
	// A growing partial segment is encoder progress even though the published
	// head cannot move until that segment is complete.
	if progress.ActiveTempAt.After(*lastTempAt) || progress.ActiveTempSize != *lastTempSize {
		*lastTempAt = progress.ActiveTempAt
		*lastTempSize = progress.ActiveTempSize
		*lastHeadAt = now
	}
	if !lastHeadAt.IsZero() && now.Sub(*lastHeadAt) >= stall {
		return ErrSegmentStalled
	}
	return nil
}

func (s *TranscodeSession) waitForOpenSegment(name string, timeout, stall time.Duration) (*SegmentLease, error) {
	return s.waitForOpenSegmentContext(context.Background(), name, timeout, stall, "", 0)
}

func (s *TranscodeSession) waitForOpenSegmentContext(ctx context.Context, name string, timeout, stall time.Duration, expectedGeneration string, recoverySeq uint64) (*SegmentLease, error) {
	if segNum, parseErr := ParseSegmentNumber(name); parseErr == nil && s.IsCopyVideo() {
		stopAwaiting := s.awaitSegment(segNum)
		defer stopAwaiting()
	}
	deadline := time.After(timeout)
	numbered := false
	if stall > 0 {
		_, parseErr := ParseSegmentNumber(name)
		numbered = parseErr == nil
	}
	lastHead := -1
	lastHeadAt := time.Time{}
	lastStallCheck := time.Time{}
	lastTempAt := time.Time{}
	var lastTempSize int64
	// incomplete records that this wait saw the name present but not whole. The
	// deadline answer then names that condition instead of a missing segment, so
	// the handler can answer a retry rather than a restart or a 404.
	incomplete := false
	deadlineErr := func() error {
		if incomplete {
			return ErrSegmentIncomplete
		}
		return ErrSegmentNotFound
	}
	for {
		// A newer seek replaced this request's target while it waited. The
		// viewer has moved, so neither the wait nor the restart after it may
		// move the generation to the old position.
		if s.SegmentRecoverySuperseded(recoverySeq) {
			return nil, ErrSegmentRecoverySuperseded
		}
		// A request minted against a replaced generation cannot be served from
		// its successor's files at the same name. Answer the fence now rather
		// than waiting out a head budget the successor will never spend on the
		// old token.
		if expectedGeneration != "" && !s.MatchesGenerationToken(expectedGeneration) {
			return nil, ErrStaleSegmentGeneration
		}
		segment, err := s.OpenSegment(name)
		if err == nil {
			if expectedGeneration != "" && !s.MatchesGenerationToken(expectedGeneration) {
				_ = segment.Close()
				return nil, ErrStaleSegmentGeneration
			}
			return segment, nil
		}
		if errors.Is(err, ErrSegmentIncomplete) {
			incomplete = true
		} else if !errors.Is(err, ErrSegmentNotFound) {
			return nil, err
		}

		s.mu.Lock()
		running := s.running
		restarting := s.restarting != nil
		waitErr := s.waitErr
		canceled := s.processCanceled
		publishFailed := s.restartPublishFailed
		virtualInput := isVirtualInputPath(s.opts.CanonicalInputPath)
		s.mu.Unlock()

		// Revocation outranks every other wait outcome (see WaitForSegment).
		// Virtual-scoped like the manifest wait; local segment waits keep
		// their legacy timeout behavior.
		if virtualInput && s.IsSourceRejected() {
			return nil, ErrSourceDecodeRejected
		}

		if restarting {
			lastHead = -1
			lastHeadAt = time.Time{}
			lastStallCheck = time.Time{}
			lastTempAt = time.Time{}
			lastTempSize = 0
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-deadline:
				return nil, deadlineErr()
			case <-time.After(100 * time.Millisecond):
				continue
			}
		}
		if !running && waitErr != nil {
			if publishFailed {
				// The restart killed the live generation but never published its
				// replacement. The token still names the dead generation, so the
				// answer is a retry the client can act on, not a fence against a
				// successor that does not exist.
				return nil, fmt.Errorf("%w: %w", ErrManifestNotReady, waitErr)
			}
			if canceled {
				// Same self-teardown verdict as WaitForSegment.
				return nil, ErrStaleSegmentGeneration
			}
			return nil, fmt.Errorf("%w: %w", ErrTranscodeFailed, waitErr)
		}
		if !running {
			// A stopped generation can still hold a prefix of a name (a writer
			// killed mid-segment); report it as the retryable condition it is
			// rather than as a segment that never existed.
			return nil, deadlineErr()
		}

		if numbered && stall > 0 {
			if err := s.checkSegmentStall(time.Now(), stall, &lastStallCheck, &lastHead, &lastHeadAt, &lastTempAt, &lastTempSize); err != nil {
				return nil, err
			}
		}

		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-deadline:
			return nil, deadlineErr()
		case <-time.After(100 * time.Millisecond):
		}
	}
}

// RewriteManifestPaths prefixes relative segment references in an HLS manifest
// with segPrefix (e.g. "segment/") and optionally appends rawQuery as a query
// string. This ensures the HLS player's segment requests match server routes
// and preserve any auth or cache-busting parameters from the manifest URL.
func RewriteManifestPaths(manifest []byte, segPrefix, rawQuery string) ([]byte, error) {
	return rewriteManifestPaths(manifest, segPrefix, rawQuery, false)
}

// RewriteManifestPathsWithSubstitution is RewriteManifestPaths for a session
// whose client negotiated hls_variable_substitution_v1: a credential-sized
// query (see minRewrittenURISavings) is carried once through variable
// substitution.
func RewriteManifestPathsWithSubstitution(manifest []byte, segPrefix, rawQuery string) ([]byte, error) {
	return rewriteManifestPaths(manifest, segPrefix, rawQuery, true)
}

func rewriteManifestPaths(manifest []byte, segPrefix, rawQuery string, substitute bool) ([]byte, error) {
	if err := validateManifestHeader(manifest); err != nil {
		return nil, fmt.Errorf("invalid manifest: %w", err)
	}

	lines := bytes.Split(manifest, []byte("\n"))
	var suffix, definition string
	if rawQuery != "" {
		suffix = "?" + rawQuery
	}
	// Never define a variable beside the input's own definitions.
	if substitute && rawQuery != "" && !bytes.Contains(manifest, []byte("#EXT-X-DEFINE:")) {
		var reference string
		definition, reference = manifestVariable(manifestQueryVariable, rawQuery, minRewrittenURISavings)
		if definition != "" {
			suffix = "?" + reference
		}
	}
	size, err := manifestSize(len(manifest), countManifestURIs(lines), len(segPrefix)+len(suffix))
	if err != nil {
		return nil, err
	}
	if definition != "" {
		lines = insertManifestDefinition(lines, definition)
	}

	// One buffer of the final size: a line of its own per URI would hold a
	// large playlist twice.
	var out bytes.Buffer
	out.Grow(size + len(definition))
	for i, line := range lines {
		if i > 0 {
			out.WriteByte('\n')
		}
		trimmed := bytes.TrimSpace(line)
		switch {
		case bytes.HasPrefix(trimmed, []byte("#EXT-X-MAP:")):
			rewritten, err := rewriteMapURI(trimmed, segPrefix, suffix)
			if err != nil {
				return nil, err
			}
			out.Write(rewritten)
		case len(trimmed) == 0 || trimmed[0] == '#':
			out.Write(line)
		default:
			// Segment filename line.
			out.WriteString(segPrefix)
			out.Write(trimmed)
			out.WriteString(suffix)
		}
	}
	return out.Bytes(), nil
}

// rewriteMapURI rewrites the URI value inside an #EXT-X-MAP tag.
func rewriteMapURI(line []byte, segPrefix, suffix string) ([]byte, error) {
	uriStart := bytes.Index(line, []byte(`URI="`))
	if uriStart < 0 {
		return nil, fmt.Errorf("invalid #EXT-X-MAP line: missing URI attribute")
	}
	uriStart += 5 // skip past URI="
	uriEnd := bytes.IndexByte(line[uriStart:], '"')
	if uriEnd < 0 {
		return nil, fmt.Errorf("invalid #EXT-X-MAP line: unterminated URI attribute")
	}
	uriEnd += uriStart

	oldURI := string(line[uriStart:uriEnd])
	newURI := segPrefix + oldURI + suffix

	result := make([]byte, 0, len(line)+len(newURI)-len(oldURI))
	result = append(result, line[:uriStart]...)
	result = append(result, []byte(newURI)...)
	result = append(result, line[uriEnd:]...)
	return result, nil
}

// AppendManifestQueryParam appends a single "key=value" query parameter to every
// segment, variant, #EXT-X-MAP init, and #EXT-X-MEDIA rendition URI in an HLS
// playlist, preserving any query the URI already carries (using "?" or "&" as
// appropriate). The value is appended verbatim — callers must supply a URL-safe
// value (a signed stream token is base64url and safe). A manifest without a valid #EXTM3U header is returned
// unchanged so a non-manifest body is never corrupted.
//
// It exists for the API proxy boundary: a transcode node builds its manifest from
// the forwarded request query, which deliberately omits the signed stream token
// ("st") so the token never reaches the node URL or its logs. That leaves the
// node-built segment URIs token-less, so a later segment fetch after a node/API
// restart cannot reconstruct the session. Re-injecting the client-facing token
// here keeps reconstruction working without ever exposing it to the node.
//
// A value that would make the playlist larger than maxManifestBytes is
// ErrManifestQueryTooLong.
func AppendManifestQueryParam(manifest []byte, key, value string) ([]byte, error) {
	return appendManifestQueryParam(manifest, key, value, false)
}

// AppendManifestQueryParamWithSubstitution is AppendManifestQueryParam for a
// session whose client negotiated hls_variable_substitution_v1: in a media
// playlist the value is carried once through variable substitution (a
// "silo_<key>" EXT-X-DEFINE) under the same rule as
// RewriteManifestPathsWithSubstitution. A multivariant playlist keeps the
// literal value.
func AppendManifestQueryParamWithSubstitution(manifest []byte, key, value string) ([]byte, error) {
	return appendManifestQueryParam(manifest, key, value, true)
}

func appendManifestQueryParam(manifest []byte, key, value string, substitute bool) ([]byte, error) {
	if key == "" || !bytes.Equal(firstNonEmptyManifestLine(manifest), []byte("#EXTM3U")) {
		return manifest, nil
	}
	param := key + "=" + value
	lines := bytes.Split(manifest, []byte("\n"))
	var definition string
	name := manifestParamVariablePrefix + key
	if substitute && isManifestVariableName(name) && isMediaPlaylist(lines) && !bytes.Contains(manifest, []byte(`NAME="`+name+`"`)) {
		var reference string
		definition, reference = manifestVariable(name, value, minRewrittenURISavings)
		if definition != "" {
			param = key + "=" + reference
		}
	}
	size, err := manifestSize(len(manifest), countManifestURIs(lines), len("&")+len(param))
	if err != nil {
		return nil, err
	}
	if definition != "" {
		lines = insertManifestDefinition(lines, definition)
	}
	var out bytes.Buffer
	out.Grow(size + len(definition))
	for i, line := range lines {
		if i > 0 {
			out.WriteByte('\n')
		}
		trimmed := bytes.TrimSpace(line)
		switch {
		case bytes.HasPrefix(trimmed, []byte("#EXT-X-MAP:")), bytes.HasPrefix(trimmed, []byte("#EXT-X-MEDIA:")):
			// A multivariant playlist's subtitle rendition carries its
			// playlist URI as an attribute, exactly like an init segment.
			out.Write(appendMapURIQueryParam(trimmed, param))
		case len(trimmed) == 0 || trimmed[0] == '#':
			out.Write(line)
		default:
			out.Write(trimmed)
			if bytes.IndexByte(trimmed, '?') >= 0 {
				out.WriteByte('&')
			} else {
				out.WriteByte('?')
			}
			out.WriteString(param)
		}
	}
	return out.Bytes(), nil
}

// appendMapURIQueryParam appends a "key=value" param to the URI inside an
// #EXT-X-MAP tag. A line without a well-formed URI attribute is returned
// unchanged.
func appendMapURIQueryParam(line []byte, param string) []byte {
	uriStart := bytes.Index(line, []byte(`URI="`))
	if uriStart < 0 {
		return line
	}
	uriStart += 5 // skip past URI="
	uriEnd := bytes.IndexByte(line[uriStart:], '"')
	if uriEnd < 0 {
		return line
	}
	uriEnd += uriStart

	sep := []byte("?")
	if bytes.IndexByte(line[uriStart:uriEnd], '?') >= 0 {
		sep = []byte("&")
	}
	result := make([]byte, 0, len(line)+len(sep)+len(param))
	result = append(result, line[:uriEnd]...)
	result = append(result, sep...)
	result = append(result, param...)
	result = append(result, line[uriEnd:]...)
	return result
}

func (s *TranscodeSession) manifestTimeoutError(timeout time.Duration) error {
	s.mu.Lock()
	running := s.running
	waitErr := s.waitErr
	stderr := ""
	if s.stderr != nil {
		stderr = truncateStderr(s.stderr.String())
	}
	s.mu.Unlock()

	switch {
	case waitErr != nil && stderr != "":
		return fmt.Errorf("%w after %s: ffmpeg exited: %w (stderr: %s)", ErrManifestNotReady, timeout, waitErr, stderr)
	case waitErr != nil:
		return fmt.Errorf("%w after %s: ffmpeg exited: %w", ErrManifestNotReady, timeout, waitErr)
	case running:
		return fmt.Errorf("%w after %s: ffmpeg still running", ErrManifestNotReady, timeout)
	default:
		return fmt.Errorf("%w after %s: ffmpeg is no longer running", ErrManifestNotReady, timeout)
	}
}

// IsCopyVideo reports whether this session is repackaging video without
// re-encoding. Copy-mode manifests must reflect FFmpeg's real fragment timing.
func (s *TranscodeSession) IsCopyVideo() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return strings.EqualFold(s.opts.TargetCodecVideo, "copy")
}

// CopyVODPlan reports the complete VOD timeline a planned copy session serves.
// A false result means the session uses FFmpeg's growing playlist instead, so
// the caller must keep the copy pre-roll timeline rather than claim the media
// is seekable.
func (s *TranscodeSession) CopyVODPlan() (CopyVODPlan, bool) {
	s.mu.Lock()
	plan := s.copyPlan
	s.mu.Unlock()
	if plan == nil || len(plan.durations) == 0 {
		return CopyVODPlan{}, false
	}
	return CopyVODPlan{Origin: plan.origin, Duration: plan.totalDuration(), Segments: len(plan.durations)}, true
}

// SegmentStartTime reports the source-timeline start time of the requested
// segment using the current on-disk manifest. The bool return is false when
// the segment is not present in the manifest yet.
func (s *TranscodeSession) SegmentStartTime(segNum int) (float64, bool, error) {
	baseSeekSeconds, timeline, err := s.manifestTimelineSnapshot()
	if err != nil {
		return 0, false, err
	}

	currentTime := baseSeekSeconds
	for _, entry := range timeline.entries {
		if entry.number == segNum {
			return currentTime, true, nil
		}
		currentTime += entry.duration
	}

	return 0, false, nil
}

func (s *TranscodeSession) manifestTimelineSnapshot() (float64, manifestTimeline, error) {
	s.mu.Lock()
	manifestPath := filepath.Join(s.outputDir, "stream.m3u8")
	baseSeekSeconds := s.opts.SeekSeconds
	opts := s.opts
	generation, restarting := s.segmentGeneration, s.restarting != nil
	if strings.EqualFold(s.opts.TargetCodecVideo, "copy") && s.opts.CopySeekAnchorResolved {
		baseSeekSeconds = s.opts.StreamOriginSeconds
	}
	s.mu.Unlock()
	if restarting {
		return 0, manifestTimeline{}, ErrManifestNotReady
	}

	manifest, err := os.ReadFile(manifestPath)
	if err != nil {
		if os.IsNotExist(err) {
			return 0, manifestTimeline{}, ErrManifestNotReady
		}
		return 0, manifestTimeline{}, fmt.Errorf("read manifest: %w", err)
	}

	timeline, err := s.fileTimeline(manifest)
	if err != nil {
		return 0, manifestTimeline{}, fmt.Errorf("parse manifest timeline: %w", err)
	}

	if len(timeline.entries) == 0 {
		return 0, manifestTimeline{}, ErrManifestNotReady
	}
	if strings.EqualFold(opts.TargetCodecVideo, "copy") && opts.CopySeekAnchorResolved {
		baseSeekSeconds, err = s.copyManifestOrigin(opts, generation, timeline)
		if err != nil {
			return 0, manifestTimeline{}, err
		}
	}
	return baseSeekSeconds, timeline, nil
}

const copySegmentStartMatchTolerance = 50 * time.Millisecond

// segmentNumberAtSourceTime maps an actual copied packet timestamp back onto
// the existing playlist. Copy HLS segment durations follow source keyframes,
// so fixed-duration arithmetic cannot preserve the URI numbering after a
// restart. The timestamp must match a real segment boundary; returning false is
// safer than publishing shifted content when the bounded manifest no longer
// contains the preceding anchor.
func (s *TranscodeSession) segmentNumberAtSourceTime(sourceSeconds float64) (int, bool, error) {
	baseSeekSeconds, timeline, err := s.manifestTimelineSnapshot()
	if err != nil {
		return 0, false, err
	}

	currentTime := baseSeekSeconds
	for _, entry := range timeline.entries {
		if math.Abs(currentTime-sourceSeconds) <= copySegmentStartMatchTolerance.Seconds() {
			return entry.number, true, nil
		}
		currentTime += entry.duration
	}

	return 0, false, nil
}

// SegmentRecoveryTarget describes the FFmpeg seek and HLS numbering for one
// missing-segment recovery. Copy-video recovery may begin before the requested
// segment when the demuxer emits pre-roll; encoded recovery remains exact.
type SegmentRecoveryTarget struct {
	SeekSeconds            float64
	StreamOriginSeconds    float64
	StartSegmentNumber     int
	CopySeekAnchorResolved bool
}

// ResolveSegmentRecoveryTarget preserves the existing manifest's
// URI-to-source-time mapping across a missing-segment restart.
func (s *TranscodeSession) ResolveSegmentRecoveryTarget(ctx context.Context, segNum int) (SegmentRecoveryTarget, bool, error) {
	if s.copyPlan != nil {
		// The plan already knows every segment's source-timeline start, so a
		// seek restarts FFmpeg at exactly that boundary with the segment
		// numbering the client's complete VOD playlist already names. Nothing
		// about the served playlist changes, and the transport is reused.
		seekSeconds, ok := s.copyPlan.segmentStart(segNum)
		if !ok {
			return SegmentRecoveryTarget{}, false, nil
		}
		requestSeconds, _ := s.copyPlan.segmentSeekPosition(segNum)
		return SegmentRecoveryTarget{
			SeekSeconds:            requestSeconds,
			StreamOriginSeconds:    seekSeconds,
			StartSegmentNumber:     segNum,
			CopySeekAnchorResolved: true,
		}, true, nil
	}
	seekSeconds, ok, err := s.RestartSeekTarget(segNum)
	if err != nil || !ok {
		return SegmentRecoveryTarget{}, ok, err
	}

	target := SegmentRecoveryTarget{SeekSeconds: seekSeconds, StartSegmentNumber: segNum}
	opts := s.Opts()
	if !strings.EqualFold(opts.TargetCodecVideo, "copy") {
		return target, true, nil
	}

	streamOriginSeconds, _, err := ResolveCopySeekAnchor(
		ctx,
		opts.FFmpegPath,
		opts.InputPath,
		seekSeconds,
		opts.SegmentDuration,
	)
	if err != nil {
		return SegmentRecoveryTarget{}, false, err
	}
	startSegmentNumber, mapped, err := s.segmentNumberAtSourceTime(streamOriginSeconds)
	if err != nil {
		return SegmentRecoveryTarget{}, false, err
	}
	if !mapped {
		// The probed anchor lies past every URI in the current manifest (or
		// between boundaries). Only a segment the manifest does not list at
		// all is the bounded forward jump RestartSeekTarget accepted; an
		// in-manifest segment whose anchor could not be aligned keeps the
		// retryable miss and lets the session finish producing real timing.
		if _, inManifest, segmentErr := s.SegmentStartTime(segNum); segmentErr != nil {
			return SegmentRecoveryTarget{}, false, segmentErr
		} else if inManifest {
			return SegmentRecoveryTarget{}, false, nil
		}
		if _, bounded := s.copyForwardJumpSeekTarget(segNum); !bounded {
			return SegmentRecoveryTarget{}, false, nil
		}
		startSegmentNumber = segNum
	}

	target.StreamOriginSeconds = streamOriginSeconds
	target.StartSegmentNumber = startSegmentNumber
	target.CopySeekAnchorResolved = true
	return target, true, nil
}

// RestartSeekTarget resolves the source-timeline time to restart FFmpeg for
// the requested segment. Copy-mode sessions prefer the current manifest's real
// timing when available; encoded sessions use fixed-duration seek math
// matching the synthetic VOD manifest.
func (s *TranscodeSession) RestartSeekTarget(segNum int) (float64, bool, error) {
	if strings.EqualFold(s.Opts().TargetCodecVideo, "copy") {
		seekSeconds, ok, err := s.SegmentStartTime(segNum)
		switch {
		case err == nil && ok:
			return seekSeconds, true, nil
		case err != nil && !errors.Is(err, ErrManifestNotReady):
			return 0, false, err
		}
		// Copy-mode fragments have variable durations, so the encoded
		// `seg×dur` math would seek FFmpeg to the wrong source time and
		// desync A/V after restart. When the manifest can't resolve this
		// segment yet (ok=false with no error, including ErrManifestNotReady
		// in a freshly reconstructed window), report the seek target as
		// unresolved (0, false, nil) rather than guessing. The caller treats
		// this as a retryable miss so the session keeps producing manifest
		// until real timing is available.
		//
		// A forward jump past the produced head is the bounded exception:
		// when the session knows the media duration, restart FFmpeg in place
		// at the estimated position for the requested segment instead of
		// forcing the client through a 404 -> replan -> provider re-resolve
		// -> transport startup cycle. Unknown-duration and before-start
		// targets still report unresolved.
		if seekSeconds, bounded := s.copyForwardJumpSeekTarget(segNum); bounded {
			return seekSeconds, true, nil
		}
		return 0, false, nil
	}

	segDuration := defaultSegmentDuration
	if opts := s.Opts(); opts.SegmentDuration > 0 {
		segDuration = opts.SegmentDuration
	}
	return float64(segNum * segDuration), true, nil
}

// copyForwardJumpSeekTarget estimates the source-timeline position for a
// copy-mode segment beyond the produced manifest window. The current
// generation begins at StreamOriginSeconds (or SeekSeconds when no keyframe
// origin was resolved) with StartSegmentNumber as its first URI, so the delta
// to the requested segment is the segment duration. The nominal hls_time is
// only a lower bound: keyframe-aligned copy fragments run longer, and the
// undershoot grows with the jump distance. When the manifest has at least two
// real timings their average is used instead of the nominal duration. The
// estimate is only valid when the media duration is known and it lands inside
// that envelope, so a target before the session start or past the end never
// fabricates a position.
func (s *TranscodeSession) copyForwardJumpSeekTarget(segNum int) (float64, bool) {
	opts := s.Opts()
	if opts.TotalDuration <= 0 || segNum < opts.StartSegmentNumber {
		return 0, false
	}
	segDuration := float64(opts.SegmentDuration)
	if segDuration <= 0 {
		segDuration = float64(defaultSegmentDuration)
	}
	if avg, ok := s.averageManifestSegmentDuration(); ok {
		segDuration = avg
	}
	base := opts.SeekSeconds
	if opts.CopySeekAnchorResolved {
		base = opts.StreamOriginSeconds
	}
	seekSeconds := base + float64(segNum-opts.StartSegmentNumber)*segDuration
	if seekSeconds <= 0 || seekSeconds > opts.TotalDuration {
		return 0, false
	}
	return seekSeconds, true
}

// averageManifestSegmentDuration returns the mean duration of the segments the
// manifest currently lists AND whose files exist on disk. It reports false when
// fewer than two produced entries are available, so callers fall back to the
// nominal segment duration. Copy-mode fragments are keyframe-aligned, so this
// real average is the better estimator for a jump past the produced head.
func (s *TranscodeSession) averageManifestSegmentDuration() (float64, bool) {
	_, timeline, err := s.manifestTimelineSnapshot()
	if err != nil || len(timeline.entries) < 2 {
		return 0, false
	}
	opts := s.Opts()
	var total float64
	produced := 0
	for _, entry := range timeline.entries {
		if entry.duration <= 0 {
			continue
		}
		info, statErr := os.Stat(filepath.Join(s.outputDir, segmentFilename(entry.number, opts)))
		if statErr != nil || info.Size() <= 0 {
			continue
		}
		total += entry.duration
		produced++
	}
	if produced < 2 {
		return 0, false
	}
	return total / float64(produced), true
}

// ReportSegmentDownloaded records that the client has downloaded the given
// segment number. Only updates if segNum exceeds the current high-water mark.
func (s *TranscodeSession) ReportSegmentDownloaded(segNum int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.reportSegmentDownloadedLocked(segNum)
}

// ReportSegmentDownloadedForGeneration records completion only if the served
// file belongs to the current ffmpeg timeline.
func (s *TranscodeSession) ReportSegmentDownloadedForGeneration(segNum int, generation uint64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if generation != s.segmentGeneration {
		return
	}
	s.reportSegmentDownloadedLocked(segNum)
}

// ReportSegmentDownloadedForGenerationToken records a completion relayed over
// HTTP only when it belongs to this exact session object and FFmpeg timeline.
// The opaque incarnation prevents a delayed proxy acknowledgement from matching
// a reconstructed session whose numeric generation restarted at zero.
func (s *TranscodeSession) ReportSegmentDownloadedForGenerationToken(segNum int, generationToken string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if generationToken == "" || generationToken != s.segmentGenerationTokenLocked() {
		return
	}
	s.reportSegmentDownloadedLocked(segNum)
}

// GenerationToken returns this session's current opaque generation token. The
// token binds the session identity, the per-session incarnation (a replacement
// or reconstructed session object is a fresh attempt and gets a new
// incarnation), and the numeric FFmpeg timeline generation. Manifest builders
// put it on every segment URI so a read landing after a switch can be refused
// rather than answered from the wrong generation's bytes. An empty token means
// the session has no generation identity to fence on and callers keep the
// pre-fencing behavior.
func (s *TranscodeSession) GenerationToken() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.opts.SessionID == "" {
		return ""
	}
	if s.segmentIncarnation == "" {
		s.segmentIncarnation = uuid.NewString()
	}
	return s.segmentGenerationTokenLocked()
}

// MatchesGenerationToken reports whether token names this session's current
// generation. An empty token never matches: callers that need the pre-fencing
// back-compat path must check for the empty token before calling this.
func (s *TranscodeSession) MatchesGenerationToken(token string) bool {
	if token == "" {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.segmentIncarnation == "" {
		return false
	}
	return token == s.segmentGenerationTokenLocked()
}

// RestartContinuationSegment reports the absolute segment the live generation
// started producing at when token names the exact generation displaced by the
// most recent in-place restart and that restart kept the emitted-byte recipe.
// Segment numbers are absolute in the HLS timeline, so a request at or after
// this point names the same timeline position in the successor. Requiring the
// immediate predecessor token — not merely a segment number — keeps an older
// generation's token from being answered by a later generation whose codec,
// selected track, or init segment may differ. It returns false for an empty or
// unrelated token, for a restart that changed the recipe, and after the session
// stopped (which retires the relationship).
//
// successorToken names the one generation allowed to answer the request. The
// serve path must re-check the lease against it after any wait or recovery: a
// second restart while that request was waiting displaces the successor, so the
// older token no longer names the live timeline even though it is still the
// predecessor of the generation that replaced its successor.
func (s *TranscodeSession) RestartContinuationSegment(token, segmentName string) (startSegment int, successorToken string, ok bool) {
	if token == "" || segmentName == "" {
		return 0, "", false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.restartStartSegment <= 0 || !s.restartRecipeStable ||
		s.restartPredecessorToken == "" || token != s.restartPredecessorToken {
		return 0, "", false
	}
	startSegment = s.restartStartSegment
	successorToken = s.segmentGenerationTokenLocked()
	if strings.EqualFold(segmentName, "init.mp4") {
		return startSegment, successorToken, true
	}
	requestedSegment, err := ParseSegmentNumber(segmentName)
	if err != nil || requestedSegment < startSegment {
		return 0, "", false
	}
	return startSegment, successorToken, true
}

// SeekRestartServeTimeout bounds how long a far-seek segment request waits for
// the restart it scheduled to produce its segment, measured from the start of
// the request's recovery rather than from the moment the detached restart was
// scheduled. FFmpeg spawn is normally 1-2s, but a request that already waited
// for a stalled head passes only the remainder of this budget to the
// continuation, so the composed hold cannot roughly double. Exceeding it falls
// back to the stale-generation verdict, which makes the client reload the
// playlist and retry once the restart has produced it. Kept below the 8s
// default HTTP read timeout of the ExoPlayer-based clients so the held request
// still delivers headers before their transport gives up. Shared by the API and
// remote-node segment handlers so both deployment shapes hold a seek for the
// same bound.
const SeekRestartServeTimeout = 6 * time.Second

// SeekRestartStallTimeout is the produced-head watchdog during a restart
// continuation. It is deliberately shorter than SeekRestartServeTimeout: the
// ordinary SegmentStallTimeout floor is six seconds, which equals the whole
// continuation ceiling, so a stall detector using it could never fire before
// the timeout. Three seconds reports a dead restart well before the client's
// read timeout while still leaving room for a normal spawn plus first segment.
const SeekRestartStallTimeout = 3 * time.Second

// RestartContinuationRemaining returns the part of SeekRestartServeTimeout a
// held segment request may still spend on the restart continuation. started is
// when the request began its recovery (before any stalled-head wait), so the
// wait before the restart and the wait after it draw from one budget instead of
// composing to roughly twice the client's premise. A non-positive result means
// the restart keeps running detached and the request answers the stale-
// generation verdict immediately.
func RestartContinuationRemaining(started time.Time) time.Duration {
	remaining := SeekRestartServeTimeout - time.Since(started)
	if remaining <= 0 {
		return 0
	}
	return remaining
}

// WaitForRestartContinuation waits for the segment an asynchronous seek
// restart was scheduled to produce. A successful restart is served through the
// absolute-segment continuity rule; a terminal restart failure is surfaced
// immediately, and a wait timeout or stall becomes the stale-generation verdict
// so the client refetches the playlist. Sharing this sequence keeps the API
// handler and the remote transcode node handler on one implementation.
func (s *TranscodeSession) WaitForRestartContinuation(name string) (*SegmentLease, error) {
	return s.WaitForRestartContinuationWithin(name, SeekRestartServeTimeout)
}

// WaitForRestartContinuationWithin is WaitForRestartContinuation with an
// explicit remaining budget. Callers that already spent request time waiting
// for a stalled head use it so the composed hold stays inside
// SeekRestartServeTimeout. A spent budget answers the stale-generation verdict
// without waiting; the detached restart still produces the segment for the
// client's playlist reload.
//
// The hold is also skipped when the current generation's own startup is known
// to need longer than the stall window to produce its first segment. A virtual
// provider that opens in 4.7-10s cannot reach the stall window, so holding the
// request spends the client's read budget on a wait that is already lost — the
// production 3.5s-then-412 for a 2062s seek. Answering the stale-generation
// verdict immediately is the same outcome the client gets after the hold, minus
// the wait; the restart keeps producing for the playlist reload it triggers. A
// session whose restarts start inside the stall window keeps the hold, so a
// seek that the encoder serves in a few hundred milliseconds is still served.
// The measurement describes one generation, and a generation that has not
// produced a segment yet has none, so its hold is never skipped unmeasured.
func (s *TranscodeSession) WaitForRestartContinuationWithin(name string, budget time.Duration) (*SegmentLease, error) {
	return s.WaitForRestartContinuationForRecovery(name, budget, 0)
}

// WaitForRestartContinuationForRecovery is WaitForRestartContinuationWithin for
// a request numbered by BeginSegmentRecovery. The hold ends as superseded as
// soon as a newer seek arrives, so a stale target's continuation does not keep
// the request (or the worker behind it) pointed at the old position.
func (s *TranscodeSession) WaitForRestartContinuationForRecovery(name string, budget time.Duration, seq uint64) (*SegmentLease, error) {
	if s.SegmentRecoverySuperseded(seq) {
		return nil, ErrSegmentRecoverySuperseded
	}
	if budget <= 0 {
		if restartErr := s.AsyncRestartFailure(); restartErr != nil {
			return nil, restartErr
		}
		return nil, ErrStaleSegmentGeneration
	}
	stall := SeekRestartStallTimeout
	if budget < stall {
		stall = budget
	}
	if startup := s.StartupLatency(); startup > 0 && startup > stall {
		if restartErr := s.AsyncRestartFailure(); restartErr != nil {
			return nil, restartErr
		}
		slog.Debug("transcode restart continuation answered without a hold: this session's restarts start slower than the stall window",
			"component", "playback",
			"segment", name,
			"startup_latency_ms", startup.Milliseconds(),
			"stall_ms", stall.Milliseconds(),
			"budget_ms", budget.Milliseconds(),
			"session", s.Opts().SessionID,
		)
		return nil, ErrStaleSegmentGeneration
	}
	lease, err := s.waitForOpenSegmentContext(context.Background(), name, budget, stall, "", seq)
	if err == nil {
		return lease, nil
	}
	if errors.Is(err, ErrSegmentRecoverySuperseded) {
		return nil, err
	}
	if restartErr := s.AsyncRestartFailure(); restartErr != nil {
		return nil, restartErr
	}
	if errors.Is(err, ErrSegmentNotFound) || errors.Is(err, ErrSegmentStalled) {
		return nil, ErrStaleSegmentGeneration
	}
	return nil, err
}

func (s *TranscodeSession) segmentGenerationTokenLocked() string {
	return s.opts.SessionID + ":" + s.segmentIncarnation + ":" + strconv.FormatUint(s.segmentGeneration, 10)
}

func (s *TranscodeSession) reportSegmentDownloadedLocked(segNum int) {
	if segNum > s.lastRequestedSegment {
		s.lastRequestedSegment = segNum
	}
	if segNum > s.lastCompletedSegment {
		s.lastCompletedSegment = segNum
	}
	s.scheduleSegmentPruneLocked()
}

// BeginSegmentRecovery assigns the next arrival number to a segment request
// that may wait for or restart the generation. The number is taken when the
// request reaches its recovery path, not when a wait ends, so two overlapping
// requests are ordered by the viewer's intent rather than by whichever timeout
// expires last.
func (s *TranscodeSession) BeginSegmentRecovery() uint64 {
	if s == nil {
		return 0
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.segmentRecoverySeq++
	return s.segmentRecoverySeq
}

// MarkSegmentSeek records that the request numbered seq names a seek target the
// produced window cannot reach. It becomes the newest viewer target: any wait
// or restart issued before it is superseded and must not restart the
// generation. A zero number (an unfenced legacy caller) records nothing.
func (s *TranscodeSession) MarkSegmentSeek(seq uint64) {
	if s == nil || seq == 0 {
		return
	}
	s.mu.Lock()
	if seq > s.newestSeekSeq {
		s.newestSeekSeq = seq
	}
	s.mu.Unlock()
}

// SegmentRecoverySuperseded reports that a newer seek target arrived after the
// request numbered seq. A zero number is never superseded, so callers that do
// not order their requests keep the historical behavior.
func (s *TranscodeSession) SegmentRecoverySuperseded(seq uint64) bool {
	if s == nil || seq == 0 {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.newestSeekSeq > seq
}

// LastRequestedSegment returns the highest segment number downloaded by the client.
func (s *TranscodeSession) LastRequestedSegment() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.lastRequestedSegment
}

// AbandonedBeforeFirstSegment reports that this session answered a playlist
// request and never received a single segment request afterwards. A failure
// recovery on such a session is a client that reached the stream and then
// walked away, not evidence about the recipe: the encode had a playlist ready
// and delivered nothing to a player that asked, so replanning it spends the
// adaptation budget on a route that never failed.
//
// The conditions are deliberately narrow. A session that never served a
// playlist is a failure the client met before reading anything (a resolve, a
// seek, a decoder, or a not-ready playlist), and a generation that is dead,
// mid-restart, no longer servable, or carries a decoder verdict is an ordinary
// failure; all of those keep the existing handling.
func (s *TranscodeSession) AbandonedBeforeFirstSegment() bool {
	if s == nil {
		return false
	}
	s.mu.Lock()
	requested := s.segmentRequested
	manifestServed := s.manifestServed
	running := s.running
	restarting := s.restarting != nil
	s.mu.Unlock()
	if requested || !manifestServed || !running || restarting || s.IsDecodeFailed() {
		return false
	}
	// GetManifest is the same readiness a client sees: it succeeds only once
	// the playlist exists and its startup media is on disk. Failing it (a
	// playlist still being written) keeps the ordinary failure handling.
	if _, err := s.GetManifest(); err != nil {
		return false
	}
	return true
}

// noteManifestServed marks a client-facing playlist request as answered. Only a
// request the session could serve counts: a not-ready playlist is a failure the
// client met inside the stream, not a client that abandoned it.
func (s *TranscodeSession) noteManifestServed(err error) {
	if s == nil || err != nil {
		return
	}
	s.mu.Lock()
	s.manifestServed = true
	s.mu.Unlock()
}

// StartThrottler creates and starts a throttler for this session.
// No-op if thresholdSeconds <= 0 or stdinPipe is nil.
func (s *TranscodeSession) StartThrottler(thresholdSeconds int) {
	s.mu.Lock()
	if s.stdinPipe == nil || thresholdSeconds <= 0 {
		s.mu.Unlock()
		return
	}
	t := NewTranscodeThrottler(s, s.stdinPipe, thresholdSeconds, s.opts.SegmentDuration)
	s.throttler = t
	s.mu.Unlock()
	t.Start()
}

// StopThrottler stops the throttler if one is running.
func (s *TranscodeSession) StopThrottler() {
	s.mu.Lock()
	t := s.throttler
	s.throttler = nil
	s.mu.Unlock()
	if t != nil {
		t.Stop()
	}
}

type ffmpegStderrWriter struct {
	session *TranscodeSession
	ctx     context.Context
	// generation is the decoder-verdict generation this writer belongs to.
	// Lines emitted after a reset (a replacement process is running) are
	// dropped so a dead process's stderr can never touch the replacement.
	generation uint64
	partial    []byte
}

func (w *ffmpegStderrWriter) line(line string) {
	w.session.logFFmpegLine(w.ctx, line)
}

func (w *ffmpegStderrWriter) Write(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	// The sink can block while the copy assembler serves a playlist.
	// Check the new bytes first, including a marker split across writes.
	start := max(0, len(w.partial)-len(ffmpegDemuxErrorLine)+1)
	w.partial = append(w.partial, p...)
	if !w.demuxError && bytes.Contains(w.partial[start:], []byte(ffmpegDemuxErrorLine)) {
		w.demuxError = true
		if w.session != nil && w.session.copyGroups != nil {
			w.session.copyGroups.processFailed.Store(true)
		}
	}
	for {
		idx := bytes.IndexByte(w.partial, '\n')
		if idx < 0 {
			break
		}
		line := strings.TrimRight(string(w.partial[:idx]), "\r")
		w.logLine(line)
		w.partial = append([]byte(nil), w.partial[idx+1:]...)
	}
	return len(p), nil
}

// stopOnHardwareDecodeUnavailable kills FFmpeg when line says its AV1
// decoder has no hardware to run on (see ffmpegAV1HardwareDecodeUnavailable).
// It runs on the stderr copy. No frame can follow, and the process would
// otherwise read the whole input first. The retained stderr already holds the
// line (the session's tail buffer is written before this writer), so the
// exit classifies as
// ErrHardwareDecodeUnsupported and startup, or download preparation, walks
// CPU decoding at once. A writer without a session only does this stop.
//
// Only the decoder's own line counts, on a command that asked for GPU
// decoding: FFmpeg echoes input paths in other lines, and a file named after
// the message must not stop a transcode that is working.
func (w *ffmpegStderrWriter) stopOnHardwareDecodeUnavailable(line string) {
	if w.stopped || w.cmd == nil || w.cmd.Process == nil ||
		!strings.HasPrefix(line, ffmpegAV1DecoderLogPrefix) ||
		!strings.Contains(line, ffmpegAV1HardwareDecodeUnavailable) ||
		!slices.Contains(w.cmd.Args, "-hwaccel") {
		return
	}
	w.stopped = true
	// Wait reaps FFmpeg before it finishes copying stderr, so this line can
	// arrive after FFmpeg exited on its own. Its group id may then belong to
	// another process, which procgroup.Kill must not signal. The process
	// handle knows whether it was reaped. The kill follows at once, so the
	// window between the check and the signal stays as short as it can be.
	if errors.Is(w.cmd.Process.Signal(syscall.Signal(0)), os.ErrProcessDone) {
		return
	}
	// The whole group: a configured FFmpeg path may be a wrapper script whose
	// real FFmpeg would otherwise read on, outside the device allocator.
	if errors.Is(procgroup.Kill(w.cmd), os.ErrProcessDone) {
		return
	}
	logger := slog.Default()
	if w.transportID != "" {
		logger = logger.With("transport_id", w.transportID)
	}
	logger.WarnContext(w.ctx, "ffmpeg has no hardware AV1 decoder for this source; stopped it",
		"component", "playback",
		"playback_session_id", w.sessionID,
	)
}

// finish runs after Wait, when no more stderr bytes can arrive.
func (w *ffmpegStderrWriter) finish() (string, bool) {
	if w == nil {
		return "", false
	}
	line := strings.TrimRight(string(w.partial), "\r")
	w.partial = nil
	return line, w.demuxError || strings.Contains(line, ffmpegDemuxErrorLine)
}

func (s *TranscodeSession) newStderrWriter(ctx context.Context, cmd *exec.Cmd) io.Writer {
	s.mu.Lock()
	defer s.mu.Unlock()
	lineWriter := &ffmpegStderrWriter{session: s, ctx: ctx, cmd: cmd, sessionID: s.opts.LogSessionID(), transportID: s.opts.logTransportID()}
	if s.stderr == nil {
		s.stderr = newBoundedTailBuffer(stderrTailMaxBytes)
	}
	s.stderrWriter = lineWriter
	return io.MultiWriter(s.stderr, lineWriter)
}

func (s *TranscodeSession) logFFmpegLine(ctx context.Context, line string) {
	if s == nil {
		return
	}
	s.mu.Lock()
	generation := s.decodeGeneration
	s.mu.Unlock()
	s.logFFmpegLineForGeneration(ctx, generation, line)
}

// writeFFmpegLogLocked persists one stderr line to the diagnostic sink,
// honoring the per-session cap. Callers hold mu.
func (s *TranscodeSession) writeFFmpegLogLocked(ctx context.Context, line string) {
	if s.opts.FFmpegLogSink == nil {
		return
	}
	line = strings.ToValidUTF8(line, "\uFFFD")
	if strings.TrimSpace(line) == "" {
		return
	}
	trimmed, truncated := truncateUTF8String(line, maxPersistedFFmpegChars)
	if truncated {
		trimmed += "...[truncated]"
	}

	// Capture the process identity and counters together, then let the
	// sink run without blocking session state or segment requests.
	s.mu.Lock()
	sink := s.opts.FFmpegLogSink
	if sink == nil {
		s.mu.Unlock()
		return
	}
	if s.stderrLinesLogged >= maxPersistedFFmpegLines || s.stderrBytesLogged+len(trimmed) > maxPersistedFFmpegBytes {
		s.stderrDroppedLines++
		if s.stderrCapLogged {
			s.mu.Unlock()
			return
		}
		s.stderrCapLogged = true
		sessionID := s.opts.LogSessionID()
		attrs := s.ffmpegAttrsLocked()
		attrs.DroppedLines = s.stderrDroppedLines
		s.mu.Unlock()
		sink.WriteEvent(ctx, sessionID, attrs, "ffmpeg stderr logging capped")
		return
	}
	s.stderrLinesLogged++
	s.stderrBytesLogged += len(trimmed)
	s.stderrLineIndex++
	sessionID := s.opts.LogSessionID()
	attrs := s.ffmpegAttrsLocked()
	attrs.LineIndex = s.stderrLineIndex
	s.mu.Unlock()
	sink.WriteLine(ctx, sessionID, attrs, trimmed)
}

func (s *TranscodeSession) newStderrWriter(ctx context.Context) io.Writer {
	s.mu.Lock()
	lineWriter := &ffmpegStderrWriter{session: s, ctx: ctx, generation: s.decodeGeneration}
	if s.stderr == nil {
		s.stderr = newBoundedTailBuffer(stderrTailMaxBytes)
	}
	s.stderrWriter = lineWriter
	s.mu.Unlock()
	return io.MultiWriter(s.stderr, lineWriter)
}

func (s *TranscodeSession) flushStderr(ctx context.Context) {
	s.mu.Lock()
	writer := s.stderrWriter
	s.stderrWriter = nil
	s.mu.Unlock()
	if writer != nil {
		writer.Flush()
	}
}

// demuxInputErrorLine reports whether an FFmpeg stderr line is an input
// demuxing I/O failure. Only failures reading the input container count;
// output errors and transient network reconnect chatter do not match.
func demuxInputErrorLine(line string) bool {
	return strings.Contains(line, "Error during demuxing")
}

// resetDecodeVerdictLocked opens a fresh decoder-verdict generation: strikes,
// window, sample, stage, deadline, and marker latch never cross a generation
// boundary, so a replacement process re-proves from zero instead of completing
// a threshold its predecessor accumulated. It bumps decodeGeneration so any
// evaluator or stderr writer still running for the dead generation is fenced,
// and cancels the dead generation's evaluator. decodeStamped deliberately
// persists: it records that this session's hardware decoder failed the source,
// which still licenses a software-decode rebuild after an unrelated seek
// restart, without blocking the replacement's own verdict.
//
// Callers must hold mu. Fresh sessions start zeroed, so the spawn path needs no
// call; the returned cancel function (if any) may be invoked after unlocking.
func (s *TranscodeSession) resetDecodeVerdictLocked() {
	s.decodeErrorCount = 0
	s.lastDecodeErrorAt = time.Time{}
	s.decodeSample = ""
	s.decodeStage = decodeStageObserving
	s.decodeSuspectAt = time.Time{}
	s.sourceRejected = false
	s.sourceRejectNotified = false
	s.decodeGeneration++
	if s.decodeWatchCancel != nil {
		s.decodeWatchCancel()
		s.decodeWatchCancel = nil
	}
}

// decodeClock returns the injected clock when a test set one, else time.Now.
func (s *TranscodeSession) decodeClock() time.Time {
	if s.decodeNow != nil {
		return s.decodeNow()
	}
	return time.Now()
}

// decodeErrorLine reports whether an FFmpeg stderr line is a decoder rejecting
// the source bitstream. Only failures that mean the bitstream itself is invalid
// count; encoder, muxer, output, HLS, and network chatter ([h264_qsv], Error
// writing, Broken pipe, HTTP error, reconnecting) never match, mirroring
// demuxInputErrorLine's discipline.
//
// Reference-list warnings are deliberately excluded. "Could not find ref with
// POC" / "Error constructing the frame RPS" are emitted by the HEVC decoder as
// a bounded opening burst while it primes its reference lists on a Dolby Vision
// profile 8 stream, and the decoder keeps producing valid, muxable frames
// afterwards: live sessions with 50-170 of those lines produced 17 to 1600
// decodable segments while the session was wrongly stamped as source-rejected.
// Counting them fatalised playable content. The lines that do mean the bytes
// are undecodable (a bad NAL split, an invalid NAL size, the decoder
// refusing a packet, or parameter sets the decoder never received) are matched
// instead. The SPS/PPS-missing family below is the production shape of a
// provider stream ffmpeg cannot open at all: repeated "SPS 0 does not exist"
// and "PPS id out of range" lines with zero segments produced.
//
// The pattern alone does not name a stream: a corrupt subtitle stream can make
// the same decoder refuse a packet, so logFFmpegLine only counts a match that
// videoStreamEvidenceV3 resolves to the video stream.
func decodeErrorLine(line string) bool {
	switch {
	case strings.Contains(line, "Error submitting packet to decoder"):
		return true
	case strings.Contains(line, "Invalid NAL unit size"):
		return true
	case strings.Contains(line, "Error splitting the input into NAL units"):
		return true
	case strings.Contains(line, "Failed to decode"):
		return true
	case strings.Contains(line, "decode_slice_header error"):
		return true
	case strings.Contains(line, "SPS") && strings.Contains(line, "does not exist"):
		return true
	case strings.Contains(line, "PPS id out of range"):
		return true
	case strings.Contains(line, "non-existing PPS"):
		return true
	default:
		return false
	}
}

// videoIdentityTokensV3 are the codec and bitstream identifiers FFmpeg prints
// when a line names a video stream without the media-type stream-class prefix.
var videoIdentityTokensV3 = []string{
	transcodeCodecH264, "avc1", transcodeCodecHEVC, transcodeCodecH265, "hev1", "hvc1", "dvh1",
	transcodeCodecAV1, transcodeCodecVP9, "vp8", "mpeg2video", "mpeg4", "mpegvideo",
	"vc1", "prores", "dnxhd", "theora", "h263", "wmv3",
	"nal unit", "bitstream", "slice_header",
}

// audioIdentityTagsV3 are the FFmpeg decoder tags that name an audio codec.
// FFmpeg prints the offending decoder in brackets when it rejects a packet
// ("[aac @ 0x...] Error submitting packet to decoder"), so the tag is matched
// with its opening bracket. Matching the bare codec substring would silence a
// video indictment whenever a hex address happened to contain "aac", "ac3", or
// "dts"; the bracket anchor keeps that collision out even though a missed
// indictment is cheaper than a wrong one. dca is the DTS decoder's FFmpeg name,
// and pcm_ covers the linear PCM family.
var audioIdentityTagsV3 = []string{
	"[aac", "[ac3", "[eac3", "[ec3", "[truehd", "[mlp", "[dts", "[dca",
	"[flac", "[opus", "[vorbis", "[alac", "[mp3", "[mp2", "[mp1",
	"[pcm_", "[adpcm_", "[s302m",
}

// audioStreamEvidenceV3 reports whether an FFmpeg stderr line names an audio
// stream as the subject of its error. The decoder tag is the strongest signal;
// the explicit "audio stream" wording catches the panics FFmpeg reports without
// a codec tag. It is deliberately narrower than a bare "audio" substring so an
// unrelated mention cannot silence a genuine video failure.
func audioStreamEvidenceV3(lower string) bool {
	for _, tag := range audioIdentityTagsV3 {
		if strings.Contains(lower, tag) {
			return true
		}
	}
	return strings.Contains(lower, "audio stream")
}

// videoStreamEvidenceV3 reports whether an FFmpeg stderr line positively
// identifies a video stream as the subject of its error. FFmpeg tags
// stream-scoped lines with a media-type prefix: vist#<file>:<stream>/<codec>
// is a video stream, aist#/sist# name audio and subtitle streams, and ost#
// names an output stream. A line with no stream-class tag falls back to an
// audio identity first, then a video codec or bitstream identifier. A
// container-level line such as "[in#0/matroska,webm @ 0x...] Error during
// demuxing" carries none of these: the same input holds the audio and subtitle
// streams, and a corrupt subtitle demuxes through the same container and can
// produce the same error. That ambiguity must not indict the video candidate —
// a missed indictment costs one failed start, a wrong one costs the viewer
// their release.
//
// The audio check runs before the video-token fallback because an audio decoder
// error can contain a video-shaped word ("bitstream", "NAL") while naming an
// audio codec; without the ordering an audio failure would stamp the video
// candidate or reject the source.
func videoStreamEvidenceV3(line string) bool {
	lower := strings.ToLower(line)
	switch {
	case strings.Contains(lower, "vist#"):
		return true
	case strings.Contains(lower, "aist#"), strings.Contains(lower, "sist#"), strings.Contains(lower, "ost#"):
		return false
	}
	if audioStreamEvidenceV3(lower) {
		return false
	}
	for _, token := range videoIdentityTokensV3 {
		if strings.Contains(lower, token) {
			return true
		}
	}
	return false
}

// decodeWatchInterval is the cadence of the suspicion evaluator. It is a code
// constant, not a setting, and is deliberately finer than the segment cadence
// so confirmation lands within one tick of the observation deadline.
const decodeWatchInterval = 100 * time.Millisecond

// decodeReapTimeout bounds the server-owned teardown of a confirmed generation.
const decodeReapTimeout = 2 * time.Second

// observeDecodeErrorLocked records one decoder failure line emitted by the
// writer that owns generation, binding the observation to that generation
// rather than re-reading the live one. The caller already holds mu and has
// verified generation's currency, so a reset cannot interleave between the
// check and this mutation; a line from a dead process can never misattribute a
// strike to the replacement. It advances the generation's verdict lifecycle:
// the counter resets when more than decodeErrorDecay elapsed since the previous
// failure, so decoder blips that recover are forgiven. Crossing
// decodeErrorThreshold enters the suspected stage and starts the single
// evaluator; it no longer confirms by itself — qualifying progress cancels
// suspicion and expiry without recovery confirms it (see
// evaluateDecodeVerdict). It reports true only on the call that enters
// suspicion, for logging. A copy target never observes: a decoder error there
// is an output/remux anomaly, not a decode verdict.
//
// It reads time through the session clock so production and tests share one
// timeline. Callers must hold mu.
func (s *TranscodeSession) observeDecodeErrorLocked(generation uint64, sample string, now time.Time) bool {
	if s == nil {
		return false
	}
	if strings.EqualFold(s.opts.TargetCodecVideo, "copy") {
		return false
	}
	// A generation can only be observed while it is live. A line that names a
	// generation the session has already replaced is stale and dropped.
	if generation != s.decodeGeneration {
		return false
	}
	// A confirmed generation is terminal: keep the diagnostic evidence
	// current but never reopen the verdict.
	if s.decodeStage == decodeStageConfirmed {
		s.recordDecodeEvidenceLocked(now, sample)
		return false
	}
	if !s.lastDecodeErrorAt.IsZero() && now.Sub(s.lastDecodeErrorAt) > decodeErrorDecay {
		s.decodeErrorCount = 0
	}
	s.decodeErrorCount++
	s.recordDecodeEvidenceLocked(now, sample)
	if s.decodeStage == decodeStageSuspected {
		return false
	}
	if s.decodeErrorCount < decodeErrorThreshold {
		return false
	}
	s.decodeStage = decodeStageSuspected
	s.decodeSuspectAt = now
	// The session-level hardware latch records that this session's hardware
	// decoder rejected the source; it licenses the reactive software-decode
	// rebuild and is deliberately set at suspicion, not confirmation, so the
	// client's replan can act on it without waiting out the observation window.
	// A software plan has no further decoder to fall back to and never latches.
	if !s.opts.SoftwareVideoDecode {
		s.decodeStamped = true
	}
	s.startDecodeWatchLocked()
	return true
}

// observeDecodeError records one decoder failure line for the generation that is
// current when it is called. It exists for callers that name no generation;
// production stderr flows through observeDecodeErrorLocked with the writer's
// own generation.
func (s *TranscodeSession) observeDecodeError(sample string) bool {
	if s == nil {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.observeDecodeErrorLocked(s.decodeGeneration, sample, s.decodeClock())
}

// recordDecodeEvidenceLocked advances the newest-failure timestamp and sample.
// Callers must hold mu.
func (s *TranscodeSession) recordDecodeEvidenceLocked(now time.Time, sample string) {
	s.lastDecodeErrorAt = now
	if strings.TrimSpace(sample) != "" {
		s.decodeSample = sample
	}
}

// startDecodeWatchLocked launches the one evaluator for a suspected generation.
// The watcher is generation-fenced by context: a reset or confirmation cancels
// it, and evaluateDecodeVerdict discards results whose generation moved on.
// Callers must hold mu.
func (s *TranscodeSession) startDecodeWatchLocked() {
	if s.decodeWatchCancel != nil {
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	s.decodeWatchCancel = cancel
	generation := s.decodeGeneration
	go s.watchDecodeSuspicion(ctx, generation)
}

// watchDecodeSuspicion drives the shared evaluator while this generation is
// suspected. Running it here, independent of further stderr, is what makes the
// deadline fire even when decoding goes quiet.
func (s *TranscodeSession) watchDecodeSuspicion(ctx context.Context, generation uint64) {
	ticker := time.NewTicker(decodeWatchInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			s.evaluateDecodeVerdict()
		}
	}
}

// IsSourceRejected reports whether the running plan's decoder confirmed that
// the source is undecodable. It drives the shared evaluator first so serving,
// waiters, restart, and notification all observe the same lifecycle: a read
// after the observation deadline confirms exactly like the watcher would. The
// serve path treats a confirmed verdict as permanent: once true, the client
// should replan (and, for a hardware plan, get the software-decode variant)
// instead of waiting out its own startup timeout.
//
// A read is cheap and never scans under the mutex; only a suspected generation
// samples progress, through one coalesced generation-scoped probe.
func (s *TranscodeSession) IsSourceRejected() bool {
	if s == nil {
		return false
	}
	s.evaluateDecodeVerdict()
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.sourceRejected
}

// sourceRejectedLocked reads the confirmed verdict without driving the
// evaluator. It exists for callers already holding mu (restart, notification).
func (s *TranscodeSession) sourceRejectedLocked() bool {
	return s.sourceRejected
}

// evaluateDecodeVerdict is the one shared evaluator for a suspected generation.
// It snapshots state under mu, samples progress outside the mutex, then applies
// the result only if the generation has not moved on. Recovery cancels
// suspicion; expiry confirms it and hands off to notification and bounded
// teardown. It is a no-op while observing or confirmed.
func (s *TranscodeSession) evaluateDecodeVerdict() {
	if s == nil {
		return
	}
	s.mu.Lock()
	if s.decodeStage != decodeStageSuspected {
		s.mu.Unlock()
		return
	}
	generation := s.decodeGeneration
	outputDir := s.outputDir
	suspectAt := s.decodeSuspectAt
	probe := s.decodeProbe
	videoFrames := s.videoFrames
	s.mu.Unlock()

	recovered, ok := s.runDecodeProbe(generation, outputDir, suspectAt, videoFrames, probe)
	if !ok {
		// Another probe owns the sampling path; a later tick applies its own
		// result. Never block a verdict read behind slow I/O.
		return
	}
	s.applyDecodeVerdict(generation, recovered)
}

// runDecodeProbe samples generation-scoped progress outside the session mutex,
// coalescing concurrent probes: while one probe is in flight, other callers
// return ok=false rather than launching a scan or serializing behind the first.
// A session with no output directory (unit fixtures) reports no recovery so the
// suspicion can still confirm on expiry. videoFrames is the generation's frame
// count snapshot: muxed output never counts as recovery without it.
func (s *TranscodeSession) runDecodeProbe(generation uint64, outputDir string, cutoff time.Time, videoFrames int64, probe func(string, time.Time, int64) bool) (recovered bool, ok bool) {
	if outputDir == "" {
		return false, true
	}
	s.decodeProbeMu.Lock()
	if s.decodeProbeRunning {
		s.decodeProbeMu.Unlock()
		return false, false
	}
	s.decodeProbeRunning = true
	s.decodeProbeMu.Unlock()

	if probe == nil {
		probe = videoProgressAfter
	}
	recovered = probe(outputDir, cutoff, videoFrames)

	s.decodeProbeMu.Lock()
	s.decodeProbeRunning = false
	s.decodeProbeMu.Unlock()
	return recovered, true
}

// applyDecodeVerdict folds a completed probe into the lifecycle, validating the
// generation first so a stale probe can never indict or clear a replacement.
func (s *TranscodeSession) applyDecodeVerdict(generation uint64, recovered bool) {
	s.mu.Lock()
	if generation != s.decodeGeneration || s.decodeStage != decodeStageSuspected {
		s.mu.Unlock()
		return
	}
	if recovered {
		// Qualifying progress retires the episode: strikes, suspicion
		// deadline, and pending notification all clear, so a later isolated
		// error needs fresh evidence.
		s.decodeErrorCount = 0
		s.lastDecodeErrorAt = time.Time{}
		s.decodeStage = decodeStageObserving
		s.decodeSuspectAt = time.Time{}
		cancel := s.decodeWatchCancel
		s.decodeWatchCancel = nil
		s.mu.Unlock()
		if cancel != nil {
			cancel()
		}
		return
	}
	now := s.decodeClock()
	if s.decodeSuspectAt.IsZero() || now.Sub(s.decodeSuspectAt) < decodeObservationWindow {
		s.mu.Unlock()
		return
	}
	s.confirmDecodeRejectionLocked()
	cancel := s.decodeWatchCancel
	notify, notifyOK := s.claimSourceRejectNotificationLocked()
	s.decodeWatchCancel = nil
	s.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	// Preserve the typed verdict before teardown: the process exit must not
	// reclassify a revoked generation, and notification must not depend on a
	// client replan or a marker landing. Teardown is server-owned and bounded.
	// The marker was claimed in the same critical section as the verdict, so a
	// reader that sees the confirmed verdict also sees the claim.
	if notifyOK {
		s.invokeSourceRejected(notify)
	}
	go s.reapRejectedGeneration(generation)
}

// decodeRejectNotification carries the identity a confirmed generation's marker
// callback needs, captured under mu so the callback can run detached.
type decodeRejectNotification struct {
	ctx       context.Context
	callback  func(context.Context, int, string) error
	fileID    int
	canonical string
}

// claimSourceRejectNotificationLocked claims the confirmed generation's marker
// exactly once, atomically with confirmation, and returns the callback identity
// to invoke. It reports false when the marker was already claimed or no
// callback is wired. Callers must hold mu.
func (s *TranscodeSession) claimSourceRejectNotificationLocked() (decodeRejectNotification, bool) {
	if !s.sourceRejected || s.sourceRejectNotified {
		return decodeRejectNotification{}, false
	}
	s.sourceRejectNotified = true
	cb := s.opts.OnSourceRejected
	if cb == nil {
		return decodeRejectNotification{}, false
	}
	canonical := strings.TrimSpace(s.opts.CanonicalInputPath)
	if canonical == "" {
		canonical = strings.TrimSpace(s.opts.InputPath)
	}
	return decodeRejectNotification{
		ctx:       context.Background(),
		callback:  cb,
		fileID:    s.opts.MediaFileID,
		canonical: canonical,
	}, true
}

// confirmDecodeRejectionLocked marks the generation confirmed. The
// session-level hardware latch was already set at suspicion entry; a software
// plan never sets it. Callers must hold mu.
func (s *TranscodeSession) confirmDecodeRejectionLocked() {
	s.decodeStage = decodeStageConfirmed
	s.sourceRejected = true
}

// reapRejectedGeneration tears down a confirmed generation's ffmpeg process
// within decodeReapTimeout, with no dependency on a client replan, waiters, or
// the marker callback. It is generation-fenced: a reset that installed a
// replacement first makes this a no-op, so cleanup racing reset cannot kill the
// new process.
func (s *TranscodeSession) reapRejectedGeneration(generation uint64) {
	if s == nil {
		return
	}
	s.mu.Lock()
	if generation != s.decodeGeneration || !s.sourceRejected {
		s.mu.Unlock()
		return
	}
	cancel := s.cancel
	done := s.done
	reapTimeout := s.decodeReapTimeout
	if reapTimeout <= 0 {
		reapTimeout = decodeReapTimeout
	}
	s.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	if done != nil {
		select {
		case <-done:
		case <-time.After(reapTimeout):
		}
	}
}

// videoProgressAfter reports whether the generation both decoded video and
// muxed non-empty segment output newer than cutoff. A segment alone says
// nothing about the decoder: an encode that decoded no frame still writes a
// non-empty segment for every audio packet, so segment existence must never
// cancel a decode suspicion. Manifests, empty files, unparseable names, and a
// generation that has not advanced its frame counter never count. It runs
// outside the session mutex.
func videoProgressAfter(outputDir string, cutoff time.Time, videoFrames int64) bool {
	if videoFrames <= 0 {
		return false
	}
	entries, err := os.ReadDir(outputDir)
	if err != nil {
		return false
	}
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		if _, err := ParseSegmentNumber(entry.Name()); err != nil {
			continue
		}
		info, err := entry.Info()
		if err != nil || info.Size() <= 0 {
			continue
		}
		if info.ModTime().After(cutoff) {
			return true
		}
	}
	return false
}

// DecodeErrorHeader names the machine-readable decode verdict on a media
// response that revokes a generation whose decoder rejected the source.
// DecodeErrorSourceRejectedCode is its only value today.
const (
	DecodeErrorHeader             = "X-Vio-Decode-Error"
	DecodeErrorSourceRejectedCode = "source_decode_failed"
)

// IsDecodeFailed reports whether repeated decoder failures stamped this
// session's hardware decoder as unable to handle the source. The handler reads
// it during failure recovery to decide whether to attempt a software-decode
// rebuild at replan.
//
// The evaluator call advances lifecycle processing — a suspected generation
// with no fresh progress still needs a probe sample before it can confirm —
// and shares that one verdict with the serving path. It does not make the
// hardware latch equivalent to current-generation rejection: decodeStamped
// intentionally survives recovery and restart, so a true read stays true even
// when no generation is suspected.
func (s *TranscodeSession) IsDecodeFailed() bool {
	if s == nil {
		return false
	}
	s.evaluateDecodeVerdict()
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.decodeStamped
}

// DecodeFailureEvidence returns a representative matched stderr line and the
// number of decoder failures counted for this session, for the replan decision
// log and the durable route event. Both are zero for a session that never
// matched a decoder failure.
func (s *TranscodeSession) DecodeFailureEvidence() (string, int) {
	if s == nil {
		return "", 0
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.decodeSample, s.decodeErrorCount
}

// observeDemuxErrorLocked records one input demux failure and reports whether
// it is the occurrence that crosses the known-bad threshold. The counter resets
// when more than demuxErrorDecay elapsed since the previous failure, so blips
// that recover are forgiven. It reports true at most once per session:
// demuxStamped is set under mu before returning, keeping the failure marker
// idempotent when concurrent stderr lines arrive. Callers must hold mu; the
// generation fence belongs to logFFmpegLineForGeneration, which calls this
// inside the same critical section as the check, so a stale line cannot
// misattribute the stamp to a replacement.
func (s *TranscodeSession) observeDemuxErrorLocked(now time.Time) bool {
	if s == nil {
		return false
	}
	if s.demuxStamped {
		return false
	}
	if !s.lastDemuxErrorAt.IsZero() && now.Sub(s.lastDemuxErrorAt) > demuxErrorDecay {
		s.demuxErrorCount = 0
	}
	s.demuxErrorCount++
	s.lastDemuxErrorAt = now
	if s.demuxErrorCount < demuxErrorThreshold {
		return false
	}
	s.demuxStamped = true
	return true
}

// observeDemuxError records one input demux failure for the current session. It
// exists for callers that name no generation; production stderr flows through
// observeDemuxErrorLocked inside the generation-fenced line path.
func (s *TranscodeSession) observeDemuxError(now time.Time) bool {
	if s == nil {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.observeDemuxErrorLocked(now)
}

// IsDemuxFailed reports whether repeated input demux failures stamped this
// session's source candidate known-bad. Once true, restarts are refused so the
// caller rotates instead of rebuilding the same bad transport.
func (s *TranscodeSession) IsDemuxFailed() bool {
	if s == nil {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.demuxStamped
}

// RecordAsyncRestartFailure latches a terminal detached-restart failure so the
// next segment request answers the real verdict rather than scheduling another
// restart and returning stale_generation a second time. The first failure wins:
// a later failure from a restart racing the same dead generation is not more
// specific, and keeping the earliest preserves the cause the client can act on.
func (s *TranscodeSession) RecordAsyncRestartFailure(err error) {
	if s == nil || err == nil {
		return
	}
	s.mu.Lock()
	if s.asyncRestartErr == nil {
		s.asyncRestartErr = err
	}
	s.mu.Unlock()
}

// AsyncRestartFailure returns the latched terminal failure of a detached
// far-seek restart, or nil when none is pending. Segment handlers consult it
// before their recovery machinery so a dead generation surfaces its own verdict
// instead of a second stale_generation.
func (s *TranscodeSession) AsyncRestartFailure() error {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.asyncRestartErr
}

// setLifecycleLiveness installs the predicate restart consults to confirm this
// session is still the live mapped one. The manager sets it while holding the
// per-session lifecycle lock, so only one restart observes it at a time, and
// clears it when the restart returns. Nil means the session is not managed and
// is treated as alive.
func (s *TranscodeSession) setLifecycleLiveness(fn func() bool) {
	if s == nil {
		return
	}
	s.mu.Lock()
	s.lifecycleAlive = fn
	s.mu.Unlock()
}

// lifecycleAliveNow reports whether the installed liveness predicate still
// accepts this session. It copies the predicate under mu and calls it after
// releasing mu, so the predicate may take other locks (the manager's map lock)
// without a lock-order inversion.
func (s *TranscodeSession) lifecycleAliveNow() bool {
	if s == nil {
		return false
	}
	s.mu.Lock()
	fn := s.lifecycleAlive
	s.mu.Unlock()
	return fn == nil || fn()
}

// notifyDemuxFailure invokes the wiring callback exactly once, off the stderr
// goroutine so a slow persistence write cannot stall FFmpeg's stderr pipe. The
// callback is read under mu alongside the identity it needs, then invoked with
// a detached, bounded context.
func (s *TranscodeSession) notifyDemuxFailure(ctx context.Context) {
	if s == nil {
		return
	}
	s.mu.Lock()
	cb := s.opts.OnDemuxFailure
	fileID := s.opts.MediaFileID
	canonical := strings.TrimSpace(s.opts.CanonicalInputPath)
	if canonical == "" {
		canonical = strings.TrimSpace(s.opts.InputPath)
	}
	s.mu.Unlock()
	if cb == nil {
		return
	}
	if ctx == nil {
		ctx = context.Background()
	}
	go func() {
		callCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
		defer cancel()
		if err := cb(callCtx, fileID, canonical); err != nil {
			log.Printf("playback: mark virtual candidate failed after repeated demux errors (file_id=%d): %v", fileID, err)
		}
	}()
}

// notifySourceRejected invokes the source-candidate failure callback exactly
// once, when the decoder rejection has been confirmed. It is the decode
// counterpart of notifyDemuxFailure and reuses the same identity (effective
// media file id + durable canonical path) so the embedding handler stamps the
// candidate through the one existing failed_at mechanism. The callback is read
// under mu, then invoked off the evaluator goroutine with a detached, bounded
// context so a slow write cannot stall the verdict. It is a no-op when the
// source was never confirmed or the callback is unset.
//
// It drives the shared evaluator first, exactly like serving, waiters, and
// restart: a suspected generation whose observation deadline has passed is
// confirmed here too, so notification observes the same lifecycle as every
// other verdict read instead of depending on one of them happening to run
// first. Calling it from applyDecodeVerdict after confirmation is harmless —
// the evaluator is a no-op once the stage is confirmed, and confirmation
// already claimed the marker in the same critical section, so this does not
// double-invoke.
func (s *TranscodeSession) notifySourceRejected(ctx context.Context) {
	if s == nil {
		return
	}
	s.evaluateDecodeVerdict()
	s.mu.Lock()
	notify, ok := s.claimSourceRejectNotificationLocked()
	s.mu.Unlock()
	if !ok {
		return
	}
	if ctx != nil {
		notify.ctx = ctx
	}
	s.invokeSourceRejected(notify)
}

// invokeSourceRejected hands a claimed marker to its callback off the evaluator
// goroutine, with a detached, bounded context so a slow persistence write
// cannot stall the verdict. An unset callback is a no-op.
func (s *TranscodeSession) invokeSourceRejected(notify decodeRejectNotification) {
	if notify.callback == nil {
		return
	}
	ctx := notify.ctx
	if ctx == nil {
		ctx = context.Background()
	}
	go func() {
		callCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
		defer cancel()
		if err := notify.callback(callCtx, notify.fileID, notify.canonical); err != nil {
			log.Printf("playback: mark virtual candidate failed after decoder rejection (file_id=%d): %v", notify.fileID, err)
		}
	}()
}

func (s *TranscodeSession) logFFmpegEvent(ctx context.Context, message, exitError string) {
	if s == nil || s.opts.FFmpegLogSink == nil {
		return
	}
	s.mu.Lock()
	attrs := s.ffmpegAttrsLocked()
	attrs.ExitError = exitError
	s.mu.Unlock()
	s.opts.FFmpegLogSink.WriteEvent(ctx, s.opts.SessionID, attrs, message)
}

func (s *TranscodeSession) logWaitResult(ctx context.Context, waitErr error, canceled bool) {
	if waitErr == nil {
		s.logFFmpegEvent(ctx, "ffmpeg process exited", "")
		return
	}
	if canceled {
		// Teardown of our own generation: a restart, a switchover, or a stop.
		// The exit status is our kill, not a verdict on the stream, so it stays
		// out of the error-shaped ffmpeg event log that failure-recovery triage
		// reads.
		slog.DebugContext(ctx, "ffmpeg process stopped by session teardown",
			"component", ffmpegComponent,
			"playback_session_id", s.opts.SessionID,
			"exit_error", formatWaitError(waitErr),
		)
		return
	}
	s.logFFmpegEvent(ctx, "ffmpeg process exit error", formatWaitError(waitErr))
}

func (s *TranscodeSession) ffmpegAttrsLocked() FFmpegLogAttrs {
	return FFmpegLogAttrs{
		NodeType:           s.opts.NodeType,
		ExecutionMode:      s.opts.ExecutionMode,
		InputPath:          s.opts.InputPath,
		OutputDir:          s.opts.OutputDir,
		TargetResolution:   s.opts.TargetResolution,
		TargetVideoCodec:   s.opts.TargetCodecVideo,
		TargetAudioCodec:   s.opts.TargetCodecAudio,
		HWAccel:            s.opts.HWAccel,
		SeekSeconds:        s.opts.SeekSeconds,
		StartSegmentNumber: s.opts.StartSegmentNumber,
		RestartCount:       s.restartCount,
		DroppedLines:       s.stderrDroppedLines,
	}
}

func formatWaitError(err error) string {
	if err == nil {
		return ""
	}
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) {
		if status, ok := exitErr.Sys().(syscall.WaitStatus); ok {
			return fmt.Sprintf("exit_code=%d: %v", status.ExitStatus(), err)
		}
	}
	return err.Error()
}
func syntheticManifestQuery(segmentCount int, rawQuery string) (definition, suffix string, minVersion int) {
	if rawQuery == "" {
		return "", "", 0
	}
	legacySuffix := "?" + rawQuery
	variableSuffix := "?{$" + manifestQueryVariable + "}"
	savingsPerSegment := len(legacySuffix) - len(variableSuffix)
	if savingsPerSegment <= 0 || int64(segmentCount)*int64(savingsPerSegment) < minManifestQuerySubstitutionSavings || strings.ContainsAny(rawQuery, "\"\r\n") {
		return "", legacySuffix, 0
	}
	definition = fmt.Sprintf("#EXT-X-DEFINE:NAME=\"%s\",VALUE=\"%s\"\n", manifestQueryVariable, rawQuery)
	return definition, variableSuffix, 8
}

// GetSegment returns the file path of a named segment if it exists.

// SegmentLease binds an opened segment descriptor to the FFmpeg generation it
// came from. Keeping the descriptor open makes it a filesystem-backed lease: a

const DV7ToDV81BitstreamFilter = "filter_units=remove_types=63"
