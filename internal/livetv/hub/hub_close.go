package hub

import (
	"context"

	"github.com/Silo-Server/silo-server/internal/livetv"
	"github.com/Silo-Server/silo-server/internal/tv"
)

func (h *Hub) Close(ctx context.Context) error {
	h.mu.Lock()
	h.closed = true
	ended := h.stopAllLocked()
	h.mu.Unlock()
	h.stop()
	h.tell(ctx, ended...)
	done := make(chan struct{})
	go func() { h.running.Wait(); close(done) }()
	err := wait(ctx, done)
	h.capacity.Stop()
	return err
}

func wait(ctx context.Context, done <-chan struct{}) error {
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// StopIngest is livetv.Hub.StopIngest.
func (h *Hub) StopIngest(ctx context.Context, ingestID string) (livetv.IngestStatus, error) {
	h.mu.Lock()
	in := h.byID[ingestID]
	if in == nil || in.ended {
		h.mu.Unlock()
		return livetv.IngestStatus{}, livetv.ErrNotFound
	}
	status := livetv.IngestStatus{IngestID: in.id, ChannelID: in.channelID, SourceID: in.sourceID, State: in.stateLocked(),
		StartedAt: in.claimedAt, Viewers: len(in.viewers), Info: in.infoLocked(), Transcoding: in.encoder != nil, OwnerID: h.cfg.Owners.OwnerID()}
	in.stopped = true
	ended := h.endViewersLocked(in, livetv.EndStoppedByAdmin)
	h.mu.Unlock()
	h.capacity.Poke()
	h.tell(ctx, ended)
	// The claim is given back once the feed has returned: the stream's
	// place is free when this answers.
	return status, wait(ctx, in.done)
}
