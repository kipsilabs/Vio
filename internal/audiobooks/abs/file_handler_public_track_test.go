package abs

import (
	"context"
	"time"

	"github.com/Silo-Server/silo-server/internal/catalog"
	"github.com/Silo-Server/silo-server/internal/models"
)

// fakePlaybackSessionStore is an in-memory ABSPlaybackSessionStore for the
// public-track tests. Only Get is exercised; the other methods are no-ops.
type fakePlaybackSessionStore struct {
	ABSPlaybackSessionStore

	sessions map[string]ABSPlaybackSession
	reported map[string]string // client session id → open reported play id
}

func (f *fakePlaybackSessionStore) InsertPlaybackSession(_ context.Context, s ABSPlaybackSession) error {
	if f.sessions == nil {
		f.sessions = map[string]ABSPlaybackSession{}
	}
	f.sessions[s.ID] = s
	return nil
}
func (f *fakePlaybackSessionStore) GetPlaybackSession(_ context.Context, id string) (ABSPlaybackSession, error) {
	s, ok := f.sessions[id]
	if !ok {
		return ABSPlaybackSession{}, ErrNotFound
	}
	return s, nil
}
func (f *fakePlaybackSessionStore) SyncPlaybackSession(context.Context, string, float64, int) error {
	return nil
}
func (f *fakePlaybackSessionStore) ClosePlaybackSession(_ context.Context, id string, _ *FinalSync) (bool, error) {
	s, ok := f.sessions[id]
	if !ok || s.ClosedAt != nil {
		return false, nil
	}
	now := time.Now()
	s.ClosedAt = &now
	f.sessions[id] = s
	return true, nil
}

func (f *fakePlaybackSessionStore) AggregateStats(_ context.Context, userID, profileID string) (Stats, error) {
	return Stats{Days: []DayStat{}, Monthly: []MonthStat{}}, nil
}

func (f *fakePlaybackSessionStore) ListClosedSessions(_ context.Context, userID, profileID string, limit, offset int) ([]ABSPlaybackSession, int, error) {
	return nil, 0, nil
}

func (f *fakePlaybackSessionStore) ListOpenSessions(context.Context, time.Time) ([]AdminOpenSession, error) {
	return nil, nil
}

func (f *fakePlaybackSessionStore) ListAllListeningSessions(context.Context, int, int) ([]AdminOpenSession, int, error) {
	return nil, 0, nil
}

func (f *fakePlaybackSessionStore) DeletePlaybackSessions(context.Context, []string) ([]ABSPlaybackSession, error) {
	return nil, nil
}

func (f *fakePlaybackSessionStore) ListClosedSessionsForItem(context.Context, string, string, string, int, int) ([]ABSPlaybackSession, int, error) {
	return nil, 0, nil
}

// RecordLocalSession keeps one row per client session, as the Postgres store
// does: the caller's row with the session's id, else the session's reported
// play, else a new closed row under the id. Another principal's id is
// refused.
func (f *fakePlaybackSessionStore) RecordLocalSession(_ context.Context, ls LocalSession) (bool, error) {
	if f.sessions == nil {
		f.sessions = map[string]ABSPlaybackSession{}
	}
	id := ls.ID
	if s, ok := f.sessions[id]; ok && !sameABSPrincipal(ctxAuth{UserID: ls.UserID, ProfileID: ls.ProfileID}, s.UserID, s.ProfileID) {
		return false, nil
	} else if !ok && f.reported[id] != "" {
		id = f.reported[id]
	}
	s, ok := f.sessions[id]
	if !ok {
		now := time.Now()
		d := ls.Details
		f.order = append(f.order, id)
		s = ABSPlaybackSession{ID: id, UserID: ls.UserID, ProfileID: ls.ProfileID, ContentID: ls.ContentID,
			StartedAt: ls.StartedAt, ClosedAt: &now, ReportOnly: true, LibraryID: d.LibraryID, DeviceInfo: d.DeviceInfo,
			MediaPlayer: d.MediaPlayer, PlayMethod: d.PlayMethod, StartTimeSeconds: d.StartTimeSeconds, DurationSeconds: d.DurationSeconds}
	}
	s.TimeListeningSeconds = max(s.TimeListeningSeconds, int(ls.ListeningSeconds))
	s.CurrentPositionSeconds = ls.PositionSeconds
	s.LastSyncAt = ls.UpdatedAt
	f.sessions[id] = s
	return true, nil
}

// filesMediaStore returns a fixed slice of MediaFile entries for the
// configured contentID, satisfying the MediaStore interface for the
// public-track tests. Unconfigured methods inherit no-op behavior from
// noopMediaStore via embedding.
type filesMediaStore struct {
	noopMediaStore
	contentID string
	files     []*models.MediaFile
}

func (f *filesMediaStore) GetMediaFiles(_ context.Context, contentID string, _ catalog.AccessFilter) ([]*models.MediaFile, error) {
	if contentID != f.contentID {
		return nil, nil
	}
	return f.files, nil
}
