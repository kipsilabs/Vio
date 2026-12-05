package handlers

import (
	"context"
	"fmt"
	"strings"
	"time"

	apimw "github.com/Silo-Server/silo-server/internal/api/middleware"
	"github.com/Silo-Server/silo-server/internal/models"
	"github.com/Silo-Server/silo-server/internal/playback"
)

// EvaluateVersionPlayability plans each authorized version row against the
// client capability block the versions check carried. It reuses the production
// planner, planner settings, transformation registry and DV probe seams, so a
// verdict is the same terminal the start would produce instead of a second
// notion of client capability.
//
// Only a non-retryable terminal is a verdict. A retryable terminal, a
// capability probe that did not finish, and an unwired planner all leave the
// row's verdict absent, which callers must read as unknown: the row stays
// selectable and the start retries it. That split keeps an anchor-budget
// expiry or a provider hiccup from hiding a version that may play on the next
// attempt.
//
// The pass never probes, so it plans with DeclaredFactsOnly: a terminal the
// row's declared facts already prove (an HDR range this client cannot present
// with no HDR recipe installed) is reported now, because that same row would
// come back from the planner as an unknown retryable refusal and the picker
// would keep offering a version the start refuses. A Dolby Vision row with no
// probed profile is deliberately not one of those terminals: the virtual probe
// can still record the profile and base layer, so the planner answers the
// retryable metadata incompleteness and the row stays selectable.
func (h *PlaybackHandler) EvaluateVersionPlayability(ctx context.Context, files []*models.MediaFile, client VersionPlayabilityClient) map[int]VersionPlayability {
	out := make(map[int]VersionPlayability, len(files))
	if h == nil || len(files) == 0 {
		return out
	}
	// The settings store drives every terminal policy below it (transcoding,
	// 4K, tone-map, HEVC). A failed read is not evidence about a version, so
	// the whole pass reports unknown rather than a capability refusal.
	settings, err := h.plannerSettingsV3Result(ctx)
	if err != nil {
		return out
	}
	// A probe error means the registry may be missing transformations the
	// server actually has. Planning against it would turn the probe failure
	// into a permanent-looking refusal, so answer unknown.
	registry, registryErr := h.probedTransformationRegistryV3(ctx)
	if registryErr != nil {
		return out
	}
	// The provider verdict is only as fresh as its last refresh, and the native
	// release statuses do not survive a restart. Refresh stale provider state
	// once for a batch that carries provider releases so the gate below sees the
	// current verdict instead of an empty map on the first picker check after a
	// restart. The refresh runs on its own detached budget: this pass's budget is
	// only two seconds, and spending it on the provider would leave every row
	// unknown exactly when the refresh was needed. Rows without a provider
	// release never pay for the refresh.
	for _, file := range files {
		if file != nil && strings.TrimSpace(file.ProviderReleaseName) != "" {
			refreshCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
			h.refreshStaleVirtualProvider(refreshCtx)
			cancel()
			break
		}
	}
	profileID := apimw.GetProfileID(ctx)
	for _, file := range files {
		if file == nil || file.ID <= 0 {
			continue
		}
		if ctx.Err() != nil {
			// The pass ran out of its own budget. Remaining rows are unknown,
			// not unplayable.
			return out
		}
		// A release the provider source of truth brands failed is dead for
		// every client; keep it out of the picker before planning. An unknown
		// or unconfigured provider leaves the row to the capability pass.
		if h.VirtualReleaseFailed != nil {
			if failed, known := h.VirtualReleaseFailed(strings.TrimSpace(file.ProviderReleaseName)); known && failed {
				out[file.ID] = VersionPlayability{
					Playable: false,
					Reason:   "provider_release_failed",
					Message:  "The provider reports this release failed; choose another version.",
				}
				continue
			}
		}
		start := playback.StartRequestV3{
			ProtocolVersion:   playback.ProtocolV3,
			ClientFeatures:    append([]string(nil), client.ClientFeatures...),
			FileID:            file.ID,
			ProfileID:         profileID,
			PlaybackAttemptID: fmt.Sprintf("version-check-%d", file.ID),
			// Auto quality keeps the verdict about whether the row can play at
			// all. A viewer's resolution cap may still be served by a
			// degradation path, and folding it in here would hide a row the
			// start would play at source quality.
			QualityPreference:          playback.QualityAutoV3,
			SubtitleFidelityPreference: playback.SubtitleFidelityCompatibleV3,
			FileSelection:              playback.FileSelectionAutoV3,
			Capabilities:               client.Capabilities,
			ClientPlaybackContext:      client.PlaybackContext,
		}
		result, capabilityErr := h.planPlaybackWithCapabilitiesV3(ctx, playback.PlannerInputV3{
			Request:       start,
			RequestedFile: file,
			EffectiveFile: file,
			// Auto audio selection: playability is not a verdict about one
			// audio track. A row with any playable track stays playable.
			AudioTrackIndex: -1,
			Settings:        settings,
			Registry:        registry,
			DVRPUStrippable: h.lazyDVRPUStrippableV3(ctx, file),
			Now:             time.Now(),
			// This pass never probes: it plans the row the picker already
			// holds. A terminal the declared facts prove must be reported now,
			// because a retryable incomplete-metadata refusal would leave the
			// row selectable and the start would refuse the pick.
			DeclaredFactsOnly: true,
		})
		if capabilityErr != nil {
			// Tone-map discovery could not complete; the same start would
			// report a retryable capability failure, not this row's defect.
			continue
		}
		if result.Terminal == nil {
			out[file.ID] = VersionPlayability{Playable: true}
			continue
		}
		if result.Terminal.Retryable {
			// Transient by contract (an anchor budget, an incomplete probe, a
			// missing toolchain): the row stays selectable.
			continue
		}
		out[file.ID] = VersionPlayability{
			Playable: false,
			Reason:   result.Terminal.Reason,
			Message:  result.Terminal.Message,
		}
	}
	return out
}
