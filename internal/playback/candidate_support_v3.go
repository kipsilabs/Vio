package playback

// Staged support for the candidate planner. These helpers exist in upstream's
// planner layer; they are ported here unchanged so the candidate files compile
// beside the fork's walk before the cutover. Nothing calls them yet.

import (
	"slices"

	"github.com/Silo-Server/silo-server/internal/models"
)

const (
	candidatePlayerPositionRestorationV3 = "player_position"
	candidateDVDiscardedWarningCodeV3    = "dolby_vision_enhancement_layer_discarded"
)

func applyServerBitrateCapV3(input *PlannerInputV3, file *models.MediaFile, source SourceDescriptorV3) bool {
	if input.ServerBitrateCapKbps <= 0 {
		return false
	}
	if requestCapKbps := optionalValueV3(input.Request.BandwidthCapKbps); requestCapKbps == 0 || input.ServerBitrateCapKbps < requestCapKbps {
		input.Request.BandwidthCapKbps = &input.ServerBitrateCapKbps
	}
	capKbps := optionalValueV3(input.Request.BandwidthCapKbps)
	totalBitrateKbps := normalizeBitrateKbpsV3(file.Bitrate)
	return totalBitrateKbps <= 0 || totalBitrateKbps > capKbps || source.BitrateKbps > capKbps
}

func markNativeSelectableV3(plan *PlanV3, file *models.MediaFile, input PlannerInputV3) {
	if plan.Delivery != DeliveryOriginalHTTPV3 || file == nil {
		return
	}
	var inventory []SubtitleInventoryItemV3
	for i, item := range plan.Subtitle.Inventory {
		if item.Source != SubtitleSourceEmbeddedV3 {
			continue
		}
		ordinal := item.CombinedIndex - len(file.ExternalSubtitles)
		if _, _, ok := nativeEmbeddedSubtitleV3(file, input.Request, DeliveryClassOriginalHTTPV3, ordinal, input.AudioTrackIndex, input.SubtitleTrackFacts); !ok {
			continue
		}
		if inventory == nil {
			inventory = slices.Clone(plan.Subtitle.Inventory)
		}
		inventory[i].NativeSelectable = true
	}
	if inventory != nil {
		plan.Subtitle.Inventory = inventory
	}
}
