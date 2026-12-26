package apiv2

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"reflect"
	"strconv"
	"strings"

	"github.com/danielgtaylor/huma/v2"
	"github.com/danielgtaylor/huma/v2/adapters/humachi"
	"github.com/go-chi/chi/v5"

	apihandlers "github.com/Silo-Server/silo-server/internal/api/handlers"
	"github.com/Silo-Server/silo-server/internal/playback"
)

const (
	playbackAccountToken  = "token"
	playbackContentLength = "Content-Length"
	playbackLastModified  = "Last-Modified"
	playbackIntegerFormat = "int64"

	playbackMediaBinary        = "application/octet-stream"
	playbackMediaOperation     = "getPlaybackMedia"
	playbackSegmentOperation   = "getPlaybackSegment"
	playbackSubtitleOperation  = "getPlaybackSubtitle"
	playbackSubtitleHead       = "headPlaybackSubtitle"
	playbackParamTrack         = "track"
	playbackParamFileID        = "file_id"
	playbackParamPosition      = "position"
	playbackTag                = "playback"
	playbackSubtitleSubrip     = "application/x-subrip"
	playbackSubtitleVTT        = "text/vtt"
	playbackSubtitleSSA        = "text/x-ssa"
	playbackParamPath          = "path"
	playbackParamQuery         = "query"
	playbackSegmentName        = "name"
	playbackBinaryFormat       = "binary"
	playbackCacheControlHeader = "Cache-Control"
	playbackContentEncoding    = "Content-Encoding"
	// playbackTranscodePath prefixes the HLS playlist and segment routes.
	playbackTranscodePath = "/playback/transcode/"
	// playbackMediaBytesProtocol marks the original-file stream routes.
	playbackMediaBytesProtocol = "media-bytes"
	// protocolHLS marks the HLS playlist and segment routes, playback's and
	// live TV's.
	protocolHLS = "hls"
)

// PlaybackMediaHandlers shares the raw byte delivery protocols and the typed
// font service. Token-carried reconstruction and deny markers live in these
// shared operations; the v2 listener owns JSON envelopes and problem responses.
type PlaybackMediaHandlers struct {
	Original      http.Handler
	Manifest      http.Handler
	Segment       http.Handler
	Subtitle      http.Handler
	SubtitleFonts SubtitleFontService
	// ReferenceManifest and ReferenceSegment serve the HLS routes that carry
	// the stream reference as a path segment. Each is the same handler as
	// Manifest or Segment, observed under its own route pattern; nil uses
	// Manifest or Segment.
	ReferenceManifest http.Handler
	ReferenceSegment  http.Handler
}

type SubtitleFontService interface {
	SubtitleFonts(context.Context, apihandlers.SubtitleFontRequest) ([]playback.SubtitleFontBundleItem, bool, error)
}

// SubtitleFontFallbackService is the optional extension of SubtitleFontService
// that reports an explicit system-font fallback reason. A transport checks for
// it by assertion so older fakes keep the two-result contract.
type SubtitleFontFallbackService interface {
	SubtitleFontsWithFallback(context.Context, apihandlers.SubtitleFontRequest) ([]playback.SubtitleFontBundleItem, bool, string, error)
}

type PlaybackSubtitleFont struct {
	Name string `json:"name" doc:"Attachment file name as authored in the container"`
	Data string `json:"data" doc:"Base64-encoded font bytes"`
}
type PlaybackSubtitleFontsInput struct {
	SessionID           ID     `path:"session_id" minLength:"1"`
	Track               string `path:"track" minLength:"1" doc:"Combined subtitle ordinal from the plan inventory"`
	FileID              string `query:"file_id" doc:"Source media file the inventory URL names; must be the plan's effective or requested file"`
	EmbeddedStreamIndex string `query:"embedded_stream_index" doc:"Stable embedded subtitle stream index from the issued inventory URL; resolves the track independently of its combined ordinal"`
	Reference           string `query:"st" doc:"Signed stream reference the plan's font bundle URL carries; account authentication and viewer authorization are always required"`
	Token               string `query:"token" doc:"Media-element fallback for the account bearer token"`
	query               url.Values
}

func (in *PlaybackSubtitleFontsInput) Resolve(ctx huma.Context) []error {
	r, _ := humachi.Unwrap(ctx)
	in.query = r.URL.Query()
	return nil
}

type PlaybackSubtitleFontsOutput struct {
	CacheControl string `header:"Cache-Control"`
	// FontBundlePending marks an in-flight extraction: the body is a valid
	// empty bundle the client must not retain as a definitive font-less
	// result. Empty on definitive answers. The header name matches the bridge
	// API's pending marker so one client constant covers both surfaces.
	FontBundlePending string `header:"X-Vio-Font-Bundle-Pending"`
	// FontBundleFallback names an explicit system-font fallback: subsetting an
	// oversized font pack was the only path to a bundle and failed. Empty on
	// an ordinary empty bundle and on a still-running extraction. The header
	// name matches the bridge API's fallback marker.
	FontBundleFallback string `header:"X-Vio-Font-Bundle-Fallback"`
	Body               Collection[PlaybackSubtitleFont]
}

func registerPlaybackDelivery(reg *Registry) {
	var handlers PlaybackMediaHandlers
	if reg.deps.PlaybackMedia != nil {
		handlers = *reg.deps.PlaybackMedia
	}
	if handlers.ReferenceManifest == nil {
		handlers.ReferenceManifest = handlers.Manifest
	}
	if handlers.ReferenceSegment == nil {
		handlers.ReferenceSegment = handlers.Segment
	}
	segmentMedia := []string{"video/mp4", "video/mp2t", playbackSubtitleVTT, playbackMediaBinary, "multipart/byteranges"}
	for _, route := range []struct {
		method, path, id, protocol string
		handler                    http.Handler
		media                      []string
		ranges                     bool
	}{
		{http.MethodGet, "/stream/{session_id}", "getPlaybackMedia", playbackMediaBytesProtocol, handlers.Original, append(playback.MediaMIMETypes(), playbackMediaBinary, "multipart/byteranges"), true},
		{http.MethodHead, "/stream/{session_id}", "headPlaybackMedia", playbackMediaBytesProtocol, handlers.Original, nil, true},
		{http.MethodGet, "/playback/transcode/{session_id}/master.m3u8", "getPlaybackManifest", protocolHLS, handlers.Manifest, []string{"application/vnd.apple.mpegurl"}, false},
		{http.MethodHead, "/playback/transcode/{session_id}/master.m3u8", playbackManifestHead, protocolHLS, handlers.Manifest, nil, false},
		{http.MethodGet, "/playback/transcode/{session_id}/segment/{name}", playbackSegmentOperation, protocolHLS, handlers.Segment, segmentMedia, true},
		{http.MethodGet, "/playback/transcode/{session_id}/st/{st}/master.m3u8", playbackManifestReferenceOperation, protocolHLS, handlers.ReferenceManifest, []string{"application/vnd.apple.mpegurl"}, false},
		{http.MethodHead, "/playback/transcode/{session_id}/st/{st}/master.m3u8", playbackManifestReferenceHead, protocolHLS, handlers.ReferenceManifest, nil, false},
		{http.MethodGet, "/playback/transcode/{session_id}/st/{st}/segment/{name}", playbackSegmentReferenceOperation, protocolHLS, handlers.ReferenceSegment, segmentMedia, true},
		{http.MethodGet, "/stream/{session_id}/subtitles/{track}", playbackSubtitleOperation, "subtitle-sidecar", handlers.Subtitle, []string{playbackSubtitleVTT, playbackSubtitleSSA, playbackSubtitleSubrip, playbackMediaBinary}, false},
		{http.MethodHead, "/stream/{session_id}/subtitles/{track}", playbackSubtitleHead, "subtitle-sidecar", handlers.Subtitle, nil, false},
	} {
		params := []*huma.Param{
			{Name: "session_id", In: playbackParamPath, Required: true, Schema: &huma.Schema{Type: huma.TypeString, MinLength: new(1)}},
			{Name: playbackAccountToken, In: playbackParamQuery, Description: "Media-element fallback for the account bearer token when an Authorization header cannot be set. Header-authenticated media requires the Authorization header and the profile selector.", Schema: &huma.Schema{Type: huma.TypeString}},
		}
		if strings.Contains(route.path, "/st/{st}/") {
			params = append(params, &huma.Param{Name: "st", In: playbackParamPath, Required: true, Description: "Signed stream reference the plan's HLS URL carries, as a path segment so that the playlist's relative URIs inherit it and no segment line repeats it. It has the meaning and authority of the st query parameter on the other delivery routes.", Schema: &huma.Schema{Type: huma.TypeString, MinLength: new(1)}})
		} else {
			params = append(params, &huma.Param{Name: "st", In: playbackParamQuery, Description: "Signed stream reference the plan URL carries; it reconstructs the session after a restart. Without an Authorization header or token, it alone authorizes this session's media as the account and profile it names, while the login session that started playback is active; viewer authorization still applies. Omitted for header-authenticated media. For HLS served through the API, new plans use the path form (getPlaybackManifestByReference) unless deliveries.hls.features includes hls_variable_substitution_v1 or client_playback_context.output.sink_type is cast. Those attempts keep the query form. Older URLs with st in the query still work. A media proxy serving signed HLS URLs uses its own path form even for Cast.", Schema: &huma.Schema{Type: huma.TypeString}})
		}
		if route.protocol == "media-bytes" {
			params = append(params, &huma.Param{Name: playback.RemuxRangeQueryParam, In: playbackParamQuery, Description: "Set to refuse by the server on a server_remux_progressive URL whose attempt listed progressive_range_refusal_v1 in deliveries.progressive.features. A progressive remux streams from its seek origin and cannot resume: with it, a GET whose Range starts past byte 0 (or is a suffix range) answers 409 before the remux starts, and the client reopens the stream at its current position. Without it such a range streams from the origin with 200.", Schema: &huma.Schema{Type: huma.TypeString, Enum: []any{playback.RemuxRangeRefuse}}})
		}
		if route.protocol == protocolHLS {
			params = append(params, &huma.Param{Name: playback.TransportQueryParam, In: playbackParamQuery, Description: "Opaque transport generation the plan's HLS URL carries, when the attempt listed hls_transport_marker_v1 in deliveries.hls.features, and the playlist echoes into its URIs; clients must not compose, strip or move it. When the session has a recorded current transport, a request naming a transport a replan replaced answers 404 playback_transport_superseded. A session rebuilt from its recipe (after a server restart, or on a server that did not hold it) has none until its next replan and serves the request as if the marker were absent. Absent, the request is served by the session's current transport.", Schema: &huma.Schema{Type: huma.TypeString}})
		}
		if route.id == playbackSegmentOperation || route.id == playbackSegmentReferenceOperation {
			params = append(params, &huma.Param{Name: playbackSegmentName, In: playbackParamPath, Required: true, Description: "Segment name from the media playlist. sub_NNNNN.vtt names a WebVTT subtitle rendition segment, answered from the cues already produced; one the transcode does not reach in time is an empty WebVTT document. sub_<track>_NNNNN.vtt names a segment of the on-demand rendition of container track <track> (hls_subtitle_renditions_all_v1), read from the source when it is requested.", Schema: &huma.Schema{Type: huma.TypeString, MinLength: new(1)}})
		}
		if route.id == playbackManifestOperation || route.id == playbackManifestHead ||
			route.id == playbackManifestReferenceOperation || route.id == playbackManifestReferenceHead {
			params = append(params, &huma.Param{Name: playback.SubtitleRenditionQueryParam, In: playbackParamQuery, Description: "Set by the multivariant playlist of a plan with subtitle.hls_rendition: video selects the media playlist, subtitles the WebVTT subtitle playlist. Absent, such a plan's manifest is the multivariant playlist.", Schema: &huma.Schema{Type: huma.TypeString, Enum: []any{"video", "subtitles"}}},
				&huma.Param{Name: playback.SubtitleRenditionTrackQueryParam, In: playbackParamQuery, Description: "Set with silo_rendition=subtitles by the multivariant playlist of a plan with on-demand renditions (hls_subtitle_renditions_all_v1): the container track number whose WebVTT playlist to answer.", Schema: &huma.Schema{Type: huma.TypeString, Pattern: "^[1-9][0-9]{0,19}$"}})
		}
		subtitle := route.id == playbackSubtitleOperation || route.id == playbackSubtitleHead
		if subtitle {
			params = append(params,
				&huma.Param{Name: playbackParamTrack, In: playbackParamPath, Required: true, Description: "Combined subtitle ordinal from the plan inventory, optionally suffixed with the sidecar extension (.vtt, .ass, .sup, .srt) the inventory URL carries.", Schema: &huma.Schema{Type: huma.TypeString, MinLength: new(1)}},
				&huma.Param{Name: playbackParamFileID, In: playbackParamQuery, Description: "Source media file the inventory URL names; must be the plan's effective or requested file.", Schema: &huma.Schema{Type: huma.TypeString}},
				&huma.Param{Name: playback.DownloadedSubtitleIDParamV3, In: playbackParamQuery, Description: "Stable downloaded-subtitle identity the inventory URL carries; must belong to the source file.", Schema: &huma.Schema{Type: huma.TypeString}},
				&huma.Param{Name: playback.SubtitleOriginalParamV3, In: playbackParamQuery, Description: "1 on a .srt URL published under subrip_sidecar_v1: serve the stored SRT bytes instead of the WebVTT conversion.", Schema: &huma.Schema{Type: huma.TypeString}},
				&huma.Param{Name: playbackParamPosition, In: playbackParamQuery, Description: "Seek position in seconds for windowed text extraction.", Schema: &huma.Schema{Type: huma.TypeNumber}},
				&huma.Param{Name: "duration", In: playbackParamQuery, Description: "Window length in seconds for text extraction.", Schema: &huma.Schema{Type: huma.TypeNumber}},
				&huma.Param{Name: "windowed", In: playbackParamQuery, Description: "PGS: opt into a positioned window instead of the whole track. It can begin with display sets from before position, so that a decoder can draw the screen at position.", Schema: &huma.Schema{Type: huma.TypeString}})
		}
		content := map[string]*huma.MediaType{}
		for _, media := range route.media {
			content[media] = &huma.MediaType{Schema: &huma.Schema{Type: huma.TypeString, Format: playbackBinaryFormat}}
		}
		headers := map[string]*huma.Param{playbackContentLength: {Schema: &huma.Schema{Type: huma.TypeInteger, Format: playbackIntegerFormat}}, playbackCacheControlHeader: {Schema: &huma.Schema{Type: huma.TypeString}}}
		responses := map[string]*huma.Response{"200": {Description: "Playback bytes or HEAD metadata", Content: content, Headers: headers}}
		if route.ranges {
			headers["Accept-Ranges"] = &huma.Param{Schema: &huma.Schema{Type: huma.TypeString}}
			headers[etagField] = &huma.Param{Schema: &huma.Schema{Type: huma.TypeString}}
			headers[playbackLastModified] = &huma.Param{Schema: &huma.Schema{Type: huma.TypeString}}
			responses["206"] = &huma.Response{Description: "Requested byte range", Content: content, Headers: map[string]*huma.Param{"Content-Range": {Schema: &huma.Schema{Type: huma.TypeString}}}}
			responses["304"] = &huma.Response{Description: "The authorized representation has not changed"}
			params = append(params, &huma.Param{Name: ifMatchField, In: paramInHeader, Schema: &huma.Schema{Type: huma.TypeString}}, &huma.Param{Name: "If-Unmodified-Since", In: paramInHeader, Schema: &huma.Schema{Type: huma.TypeString}}, &huma.Param{Name: "Range", In: paramInHeader, Schema: &huma.Schema{Type: huma.TypeString}}, &huma.Param{Name: "If-Range", In: paramInHeader, Schema: &huma.Schema{Type: huma.TypeString}}, &huma.Param{Name: ifNoneMatchField, In: paramInHeader, Schema: &huma.Schema{Type: huma.TypeString}}, &huma.Param{Name: "If-Modified-Since", In: paramInHeader, Schema: &huma.Schema{Type: huma.TypeString}})
		}
		// 503 covers a v1 handler's own 503 dependency failure and its
		// retryable 502 upstream failures, which playbackDeliveryProblemType
		// remaps onto dependency_unavailable.
		statuses := []int{400, 404, 409, 410, 422, 500, 503}
		if route.ranges {
			statuses = append(statuses, 412, 416)
		}
		if subtitle {
			statuses = append(statuses, 415)
		}
		for _, status := range statuses {
			responses[strconv.Itoa(status)] = &huma.Response{Description: http.StatusText(status), Content: map[string]*huma.MediaType{problemContentType: {Schema: reg.api.OpenAPI().Components.Schemas.Schema(reflect.TypeFor[Problem](), true, "")}}}
		}
		if route.ranges {
			responses["416"].Headers = map[string]*huma.Param{"Content-Range": {Schema: &huma.Schema{Type: huma.TypeString}}}
		}
		reason := "Token-authorized media retains native byte, range, HEAD and HLS semantics without JSON buffering."
		if subtitle {
			reason = "Token-authorized sidecar text and bitmap bytes are streamed as extracted."
		}
		// The web player reads the original-file stream from the admin's media
		// origin and times its connection; a Google Cast receiver plays HLS
		// from a script on its own origin.
		raw := RawOperation{Operation: Operation{Operation: huma.Operation{Method: route.method, Path: Prefix + route.path, OperationID: route.id, Tags: []string{playbackTag}, Parameters: params, Responses: responses}, Class: ClassProfileScoped, ProfileOptional: true, ServiceBacked: true, Untimed: !strings.HasSuffix(route.path, ".m3u8")}, Protocol: route.protocol, Reason: reason, TimingAllowOrigin: strings.HasPrefix(route.path, playbackTranscodePath) || route.protocol == playbackMediaBytesProtocol}
		RegisterRaw(reg, withRawOrigins(raw, grantedOwnStreamMedia), http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if !playbackUUID(chi.URLParam(r, "session_id")) {
				writeProblem(w, r, validationProblem("path.session_id", "invalid", "Expected a canonical UUID."))
				return
			}
			if route.handler == nil {
				writeProblem(w, r, NewProblem(TypeDependencyUnavailable, "Playback delivery is not configured."))
				return
			}
			route.handler.ServeHTTP(&playbackDeliveryWriter{ResponseWriter: w, request: r}, r)
		}))
	}
	fonts := humaOp(http.MethodGet, Prefix+"/stream/{session_id}/subtitles/{track}/fonts", "getPlaybackSubtitleFonts", playbackTag,
		"Read the attached-font bundle of a session's embedded ASS/SSA subtitle track. Admission is the sidecar's: account authentication, viewer authorization and the session the plan named.")
	fonts.Errors = []int{http.StatusNotFound, http.StatusGone}
	Register(reg, Operation{Operation: fonts, Class: ClassProfileScoped, ProfileOptional: true, ServiceBacked: true, Origins: grantedOwnStreamMedia}, func(ctx context.Context, in *PlaybackSubtitleFontsInput) (*PlaybackSubtitleFontsOutput, error) {
		if !playbackUUID(string(in.SessionID)) {
			return nil, validationProblem("path.session_id", "invalid", "Expected a canonical UUID.")
		}
		if reg.deps.PlaybackMedia == nil || reg.deps.PlaybackMedia.SubtitleFonts == nil {
			return nil, NewProblem(TypeDependencyUnavailable, "Playback delivery is not configured.")
		}
		items, pending, fallback, err := func() ([]playback.SubtitleFontBundleItem, bool, string, error) {
			request := apihandlers.SubtitleFontRequest{
				SessionID: string(in.SessionID), Track: in.Track, Query: in.query,
			}
			if detailed, ok := reg.deps.PlaybackMedia.SubtitleFonts.(SubtitleFontFallbackService); ok {
				return detailed.SubtitleFontsWithFallback(ctx, request)
			}
			items, pending, err := reg.deps.PlaybackMedia.SubtitleFonts.SubtitleFonts(ctx, request)
			return items, pending, "", err
		}()
		if err != nil {
			return nil, playbackSubtitleFontProblem(err)
		}
		fonts := make([]PlaybackSubtitleFont, 0, len(items))
		for _, item := range items {
			fonts = append(fonts, PlaybackSubtitleFont{Name: item.Name, Data: item.Data})
		}
		out := &PlaybackSubtitleFontsOutput{Body: NewCollection(fonts)}
		if pending {
			// In-flight extraction: uncacheable empty bundle plus the pending
			// marker, mirroring the bridge API. The client falls back to
			// default fonts immediately and re-fetches for the completed
			// bundle instead of retaining the empty state.
			out.CacheControl = "no-store"
			out.FontBundlePending = "true"
			out.FontBundleFallback = fallback
		} else {
			// Definitive answer (fonts or a genuinely font-less file):
			// cacheable, so the client stops after one fetch instead of
			// treating every response as pending.
			out.CacheControl = "private, max-age=600"
		}
		return out, nil
	})
}

func playbackSubtitleFontProblem(err error) *Problem {
	failure, ok := errors.AsType[*apihandlers.APIError](err)
	if !ok || failure.Status >= 500 && failure.Status != http.StatusServiceUnavailable {
		return NewProblem(TypeInternalError, "An unexpected error occurred.")
	}
	kind := playbackProblemType(failure.Status, failure.Code)
	if failure.Status == http.StatusGone {
		kind = TypePlaybackSessionEnded
	}
	detail := failure.Message
	if detail == "" {
		detail = kind.Title
	}
	return NewProblem(kind, detail)
}

// playbackDeliveryWriter carries the v1 handler's machine-readable error code
// to the v2 delivery adapter so a semantic problem (e.g. a retryable
// provider_unavailable) survives the status-only adaptation. The v1 handler
// writes its code into the response body, which the adapter discards before
// commitment, so the code is captured out of band.
type playbackDeliveryWriter struct {
	http.ResponseWriter
	request      *http.Request
	inner        *streamResponseWriter
	problemCode  string
	problemCause error
}

// SetPlaybackProblemCode records the v1 error code for the next pre-body
// WriteHeader. It is a no-op after the response is committed.
func (w *playbackDeliveryWriter) SetPlaybackProblemCode(code string) {
	if w.problemCode == "" {
		w.problemCode = code
	}
}

// SetPlaybackProblemCause records the underlying stream failure behind the v1
// handler's generic error body, so the request log and the discarded-body log
// name it. Like SetPlaybackProblemCode the cause is carried out of band and
// never reaches the response body. It is a no-op after the response is
// committed.
func (w *playbackDeliveryWriter) SetPlaybackProblemCause(err error) {
	if w.problemCause == nil {
		w.problemCause = err
	}
}

func (w *playbackDeliveryWriter) transport() *streamResponseWriter {
	if w.inner == nil {
		w.inner = &streamResponseWriter{ResponseWriter: w.ResponseWriter, request: w.request, problemType: func(status int) ProblemType {
			return playbackDeliveryProblemType(status, w.problemCode)
		}, redactHeaders: []string{playbackContentLength, playbackContentEncoding, directDisposition, jobLocationHeader, etagField, playbackLastModified}, cause: w.problemCause}
	}
	return w.inner
}

// playbackDeliveryProblemType maps a pre-body failure status of a v1 media
// handler onto the catalog. A 410 is the stream deny marker (the session was
// stopped or expired), which has its own corrective action: start again. A 502
// is a retryable upstream/dependency failure (a virtual source resolve, relay,
// or transcode node), not a server defect: the catalog represents temporary
// dependency unavailability as 503 dependency_unavailable, so map it there
// rather than letting the catalog's internal_error default report a server bug.
// The v2 route declares 503 for exactly this reason.
//
// A v1 handler may also write a 503 with a machine-readable code that deserves
// its own v2 type: provider_unavailable distinguishes a transient provider
// outage (keep retrying this release) from a missing server dependency, and
// subtitle_source_unavailable distinguishes a subtitle sidecar whose live layout
// could not be verified (retry after the advertised delay) from a broken
// delivery route. Matching the catalog by code keeps every such type additive:
// an operation only needs a catalog entry, not an adapter special case. The code
// is matched only at 503 so a mismatched handler can never mint a type whose
// status disagrees with the response.
func playbackDeliveryProblemType(status int, code string) ProblemType {
	switch status {
	case http.StatusGone:
		return TypePlaybackSessionEnded
	case http.StatusBadGateway:
		return TypeDependencyUnavailable
	case http.StatusServiceUnavailable:
		for _, candidate := range Catalog() {
			if candidate.ID == code && candidate.Status == http.StatusServiceUnavailable {
				return candidate
			}
		}
	}
	return TypeForStatus(status)
}
func (w *playbackDeliveryWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

func (w *playbackDeliveryWriter) WriteHeader(status int) {
	// A raw byte handler writes its own error envelope and discards the
	// detail; the v2 request log would otherwise record only a bare 500. The
	// v1 machine-readable code was captured by SetPlaybackProblemCode, so
	// record it (with the request ID already on the context) before the
	// adapter collapses the body into a problem envelope.
	if status >= http.StatusInternalServerError {
		code := w.problemCode
		if code == "" {
			code = TypeInternalError.ID
		}
		message := fmt.Sprintf("playback delivery failed: status=%d code=%s", status, code)
		if w.problemCause != nil {
			message = fmt.Sprintf("%s: %v", message, w.problemCause)
		}
		noteOperationError(w.request.Context(), errors.New(message))
	}
	w.transport().WriteHeader(status)
}

func (w *playbackDeliveryWriter) Write(data []byte) (int, error) { return w.transport().Write(data) }
func (w *playbackDeliveryWriter) FlushError() error              { return w.transport().FlushError() }
func (w *playbackDeliveryWriter) ReadFrom(src io.Reader) (int64, error) {
	return w.transport().ReadFrom(src)
}
