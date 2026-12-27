package api

import (
	"context"
	"errors"
	"os"
	"strconv"
	"time"

	"github.com/Silo-Server/silo-server/internal/api/handlers"
	"github.com/Silo-Server/silo-server/internal/mediaartifact"
	"github.com/Silo-Server/silo-server/internal/models"
	"github.com/Silo-Server/silo-server/internal/playback"
	"github.com/Silo-Server/silo-server/internal/serversettings"
	"github.com/Silo-Server/silo-server/internal/subtitles"
	"github.com/Silo-Server/silo-server/internal/subtitles/subsync"
)

// newSubtitleSyncService wires subtitle sync. Speech decoding runs on
// transcode nodes when the pool has any (see subtitles.sync_execution).
func newSubtitleSyncService(
	deps *Dependencies,
	manager *subtitles.Manager,
	repo *subtitles.PgRepository,
	settings serversettings.SettingsStore,
	notifier *playback.SubtitleReadyNotifier,
	playbackHandler *handlers.PlaybackHandler,
) *subsync.Service {
	node, _ := os.Hostname()
	d := subsync.Deps{
		AppContext: deps.AppContext,
		WorkQueues: deps.WorkQueues,
		Jobs:       subsync.NewStore(deps.DB),
		Subtitles:  manager,
		Rows:       repo,
		External:   repo,
		Files:      deps.FileRepo,
		Artifacts:  mediaartifact.NewStore(deps.DB),
		Settings:   settings,
		FFmpegPath: func() string { return deps.CurrentConfig().Playback.FFmpegPath },
		Node:       node,
		NodeKeys:   deps.NodeKeys,
	}
	if deps.TranscodePool != nil {
		d.Nodes = deps.TranscodePool
	}
	if notifier != nil {
		d.Notifier = syncNotifier{notifier}
	}
	if playbackHandler != nil {
		d.ResolveInput = virtualSyncInputResolver(playbackHandler)
	}
	return subsync.NewService(d)
}

// virtualSyncInputResolver turns a virtual media file's virtual:// handle into
// an ffmpeg-readable loopback relay URL, reusing the playback virtual resolver
// and remote stream relay. Without it the sync job hands ffmpeg a virtual://
// URI it cannot open and the client only sees a generic busy failure.
func virtualSyncInputResolver(p *handlers.PlaybackHandler) func(context.Context, *models.MediaFile) (string, func(), error) {
	return func(ctx context.Context, file *models.MediaFile) (string, func(), error) {
		if file == nil {
			return "", nil, errors.New("no media file")
		}
		var resolvedURL string
		var headers map[string]string
		ownerID := file.VirtualOwnerInstallationID
		switch {
		case p.VirtualMediaDetailedResolver != nil:
			resolved, err := p.VirtualMediaDetailedResolver.ResolveVirtualMediaDetailed(
				ctx, file.FilePath, file.VirtualOwnerInstallationID, 0, "", false, nil, "",
			)
			if err != nil {
				return "", nil, err
			}
			resolvedURL, headers = resolved.URL, resolved.RequestHeaders
			if resolved.OwnerID != 0 {
				ownerID = resolved.OwnerID
			}
		case p.VirtualMediaResolver != nil:
			url, err := p.VirtualMediaResolver.ResolveVirtualMedia(
				ctx, file.FilePath, file.VirtualOwnerInstallationID, 0, "",
			)
			if err != nil {
				return "", nil, err
			}
			resolvedURL = url
		default:
			return "", nil, errors.New("virtual media resolver is not configured")
		}
		if p.RemoteStreamRelay == nil {
			return resolvedURL, func() {}, nil
		}
		if p.AllowPrivateStreams != nil && p.AllowPrivateStreams(ownerID) {
			relayURL, cleanup, err := p.RemoteStreamRelay.RegisterInsecureWithHeaders(ctx, resolvedURL, headers)
			if err != nil {
				return "", nil, err
			}
			return relayURL, cleanup, nil
		}
		relayURL, cleanup, err := p.RemoteStreamRelay.RegisterWithHeaders(ctx, resolvedURL, headers)
		if err != nil {
			return "", nil, err
		}
		return relayURL, cleanup, nil
	}
}

// syncNotifier hands sync job updates to the playback realtime notifier in
// the shape players receive.
type syncNotifier struct {
	*playback.SubtitleReadyNotifier
}

func (n syncNotifier) SubtitleSyncUpdated(ctx context.Context, u subsync.Update) {
	n.SubtitleReadyNotifier.SubtitleSyncUpdated(ctx, playback.SubtitleSyncUpdate{
		FileID: u.Target.MediaFileID, SubtitleID: u.Target.StoredID, SyncKey: u.Target.Key(),
		Timing: syncTimingPayload(u.Timing), Job: syncJobPayload(u.Job),
	})
}

func syncTimingPayload(t subtitles.Timing) playback.SubtitleSyncTiming {
	n := t.Normalized()
	return playback.SubtitleSyncTiming{OffsetMS: n.OffsetMS, Scale: n.Scale}
}

// syncJobPayload mirrors the native API's SubtitleSyncJobState.
func syncJobPayload(job subsync.Job) playback.SubtitleSyncJob {
	instant := func(t time.Time) string { return t.UTC().Format("2006-01-02T15:04:05.000Z") }
	out := playback.SubtitleSyncJob{
		ID: strconv.FormatInt(job.ID, 10), Status: job.Status, Trigger: job.Trigger,
		Phase: job.PublicPhase(), Progress: job.PublicProgress(), Failure: job.PublicFailure(),
		Confidence: job.Confidence, CreatedAt: instant(job.CreatedAt),
	}
	if job.Result != nil {
		out.Result = new(syncTimingPayload(*job.Result))
	}
	if job.FinishedAt != nil {
		out.FinishedAt = new(instant(*job.FinishedAt))
	}
	return out
}
