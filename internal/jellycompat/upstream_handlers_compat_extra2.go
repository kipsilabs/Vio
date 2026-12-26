package jellycompat

import (
	"context"
	"errors"
	"strings"
	"time"
)
import (
	"github.com/Silo-Server/silo-server/internal/catalog"
	"github.com/Silo-Server/silo-server/internal/config"
	"github.com/Silo-Server/silo-server/internal/playback"
	"github.com/Silo-Server/silo-server/internal/tonemap"
	"github.com/Silo-Server/silo-server/internal/userstore"
)

type lifecycleAnnouncer interface {
	AnnounceStart(ctx context.Context, sessionID, frontend string)
	ReportPause(ctx context.Context, sessionID string, paused bool)
}

// detachedFinisher records the end of a play this replica no longer holds a
// native copy of (playback.SessionManager.FinishDetached).

func (h *PlaybackHandler) sourceThresholds(ctx context.Context, source *PlaybackMediaSource, identified bool) userstore.ProgressThresholds {
	t := h.playbackThresholds(ctx)
	if identified && source != nil {
		t.CreditsStartSeconds = source.EndCreditsStart
	}
	return t
}

var errRemoteKeyframePlanLost = errors.New("transcode node did not plan the keyframe playlist the player holds")

func compatToneMapProbeUnavailable(caps tonemap.ProbeResult, err error, policy tonemap.Policy, kind tonemap.SourceKind) bool {
	return (err != nil && kind != "" && !caps.SupportsPolicy(policy, kind)) || caps.ProbePending(policy, kind)
}

// compatToneMapCapabilityInventory returns both a planning union and per-node
// records so heterogeneous pools can be placed without losing executor identity.

func itemFilesOf(resolver any) catalog.FileVersionFetcher {
	fetcher, _ := resolver.(catalog.FileVersionFetcher)
	return fetcher
}

// NewPlaybackHandler creates a playback handler.

const compatTranscodePresetLookupTimeout = 2 * time.Second

func (h *PlaybackHandler) transcodePresetLookupTimeout() time.Duration {
	if h != nil && h.transcodePresetTimeout > 0 {
		return h.transcodePresetTimeout
	}
	return compatTranscodePresetLookupTimeout
}

func (h *PlaybackHandler) settingsTranscodePreset(ctx context.Context) (string, bool) {
	if h.SettingsRepo == nil {
		return "", false
	}
	v, err := h.SettingsRepo.Get(ctx, config.PlaybackTranscodePresetSettingKey)
	if err != nil {
		h.transcodePresetMu.Lock()
		prev := h.lastTranscodePreset
		h.transcodePresetMu.Unlock()
		return prev, prev != ""
	}
	preset := ""
	if strings.TrimSpace(v) != "" {
		preset = config.PlaybackTranscodePreset(v)
	}
	h.transcodePresetMu.Lock()
	h.lastTranscodePreset = preset
	h.transcodePresetMu.Unlock()
	return preset, preset != ""
}

func (h *PlaybackHandler) transcodePreset(ctx context.Context) string {
	if preset, ok := h.settingsTranscodePreset(ctx); ok {
		return preset
	}
	if h.PlaybackConfig != nil {
		if preset := strings.TrimSpace(h.PlaybackConfig().TranscodePreset); preset != "" {
			return config.PlaybackTranscodePreset(preset)
		}
	}
	if h.cfg != nil && strings.TrimSpace(h.cfg.Playback.TranscodePreset) != "" {
		return config.PlaybackTranscodePreset(h.cfg.Playback.TranscodePreset)
	}
	return config.DefaultPlaybackTranscodePreset
}
