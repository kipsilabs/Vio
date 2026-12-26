package scanner

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Silo-Server/silo-server/internal/models"
)

type probeRepairTestRepository struct {
	mu          sync.Mutex
	files       map[int]*models.MediaFile
	upsertCalls int
	markCalls   int
}

func (r *probeRepairTestRepository) GetByID(_ context.Context, id int) (*models.MediaFile, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	file, ok := r.files[id]
	if !ok {
		return nil, errors.New("media file not found")
	}
	copy := *file
	return &copy, nil
}

func (r *probeRepairTestRepository) SaveProbeRepair(
	_ context.Context,
	fileID int,
	build func(latest *models.MediaFile) (*models.MediaFile, bool),
) (*models.MediaFile, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	file, ok := r.files[fileID]
	if !ok {
		return nil, ErrFileNotFound
	}
	latest := *file
	if file.VideoTracks != nil {
		latest.VideoTracks = make([]models.VideoTrack, len(file.VideoTracks))
		copy(latest.VideoTracks, file.VideoTracks)
	}
	if file.Chapters != nil {
		latest.Chapters = make([]models.MediaChapter, len(file.Chapters))
		copy(latest.Chapters, file.Chapters)
	}
	updated, apply := build(&latest)
	if !apply || updated == nil {
		result := latest
		return &result, nil
	}
	r.upsertCalls++
	stored := *updated
	if updated.VideoTracks != nil {
		stored.VideoTracks = make([]models.VideoTrack, len(updated.VideoTracks))
		copy(stored.VideoTracks, updated.VideoTracks)
	}
	if updated.Chapters != nil {
		stored.Chapters = make([]models.MediaChapter, len(updated.Chapters))
		copy(stored.Chapters, updated.Chapters)
	}
	r.files[stored.ID] = &stored
	result := stored
	return &result, nil
}

func (r *probeRepairTestRepository) MarkProbeFailed(_ context.Context, id int, probedSize int64, probedMtime *time.Time) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.markCalls++
	file, ok := r.files[id]
	if !ok || file.ProbeUpdatedAt != nil || file.ProbeFailedAt != nil {
		return nil
	}
	if file.FileSize != probedSize || !sameProbeMtime(file.FileModifiedAt, probedMtime) {
		return nil
	}
	now := time.Now().UTC()
	file.ProbeFailedAt = &now
	return nil
}

func (r *probeRepairTestRepository) upserts() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.upsertCalls
}

func TestPlaybackProbeEnsurerCoalescesRepairWithoutLeaderCancellationPoison(t *testing.T) {
	modified := time.Date(2026, time.August, 14, 12, 0, 0, 0, time.UTC)
	stale := &models.MediaFile{
		ID:             42,
		FilePath:       "/library/movie.mkv",
		FileSize:       1_000_000,
		FileModifiedAt: &modified,
		FileHash:       "source-hash",
	}
	repo := &probeRepairTestRepository{files: map[int]*models.MediaFile{stale.ID: stale}}
	probeStarted := make(chan struct{})
	releaseProbe := make(chan struct{})
	var probeCalls atomic.Int32
	ensurer := &PlaybackProbeEnsurer{
		fileRepo:    repo,
		ffprobePath: "ffprobe",
		timeout:     time.Second,
		probeFile: func(ctx context.Context, _, _ string) (*ProbeData, error) {
			if probeCalls.Add(1) == 1 {
				close(probeStarted)
			}
			select {
			case <-releaseProbe:
				return completeProbeRepairTestData(), nil
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		},
	}

	leaderCtx, cancelLeader := context.WithCancel(context.Background())
	leaderResult := make(chan error, 1)
	go func() {
		_, err := ensurer.Ensure(leaderCtx, stale)
		leaderResult <- err
	}()
	select {
	case <-probeStarted:
	case <-time.After(time.Second):
		t.Fatal("leader did not start probe repair")
	}

	// An already-canceled caller must join the existing operation without
	// starting another FFprobe process.
	canceledCtx, cancelWaiter := context.WithCancel(context.Background())
	cancelWaiter()
	if _, err := ensurer.Ensure(canceledCtx, stale); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled waiter error = %v, want context.Canceled", err)
	}
	if got := probeCalls.Load(); got != 1 {
		t.Fatalf("probe calls with identical revision = %d, want 1", got)
	}

	cancelLeader()
	if err := <-leaderResult; !errors.Is(err, context.Canceled) {
		t.Fatalf("leader error = %v, want context.Canceled", err)
	}

	followerResult := make(chan struct {
		file *models.MediaFile
		err  error
	}, 1)
	go func() {
		file, err := ensurer.Ensure(context.Background(), stale)
		followerResult <- struct {
			file *models.MediaFile
			err  error
		}{file: file, err: err}
	}()
	close(releaseProbe)

	result := <-followerResult
	if result.err != nil {
		t.Fatalf("follower error = %v", result.err)
	}
	if NeedsCriticalProbeRepair(result.file) {
		t.Fatal("follower received stale probe metadata")
	}
	if got := probeCalls.Load(); got != 1 {
		t.Fatalf("probe calls after leader cancellation = %d, want 1", got)
	}
	if got := repo.upserts(); got != 1 {
		t.Fatalf("upsert calls = %d, want 1", got)
	}
}

func completeProbeRepairTestData() *ProbeData {
	return &ProbeData{
		CodecVideo:  "hevc",
		CodecAudio:  "aac",
		Resolution:  "1080p",
		Container:   "mkv",
		Duration:    7_200,
		VideoTracks: []VideoTrackInfo{{Codec: "hevc", ColorRange: "tv"}},
		AudioTracks: []AudioTrackInfo{{Codec: "aac"}},
		Chapters:    []ChapterInfo{},
	}
}

func TestPlaybackProbeEnsurerDetectsExternalSubtitles(t *testing.T) {
	dir := t.TempDir()
	mediaPath := filepath.Join(dir, "Movie.mkv")
	if err := os.WriteFile(mediaPath, []byte("fake media content"), 0644); err != nil {
		t.Fatal(err)
	}
	srtPath := filepath.Join(dir, "Movie.en.srt")
	if err := os.WriteFile(srtPath, []byte("1\n00:00:01,000 --> 00:00:02,000\nHello\n"), 0644); err != nil {
		t.Fatal(err)
	}

	modified := time.Now()
	stale := &models.MediaFile{
		ID:             55,
		FilePath:       mediaPath,
		FileSize:       1024,
		FileModifiedAt: &modified,
		FileHash:       "hash-55",
	}
	repo := &probeRepairTestRepository{files: map[int]*models.MediaFile{stale.ID: stale}}
	ensurer := &PlaybackProbeEnsurer{
		fileRepo:    repo,
		ffprobePath: "ffprobe",
		timeout:     time.Second,
		probeFile: func(ctx context.Context, _, _ string) (*ProbeData, error) {
			return completeProbeRepairTestData(), nil
		},
	}

	repaired, err := ensurer.EnsureProbeOnly(context.Background(), stale)
	if err != nil {
		t.Fatalf("EnsureProbeOnly: %v", err)
	}
	if len(repaired.ExternalSubtitles) != 1 {
		t.Fatalf("len(ExternalSubtitles) = %d, want 1", len(repaired.ExternalSubtitles))
	}
	if repaired.ExternalSubtitles[0].Language != "en" || repaired.ExternalSubtitles[0].Path != srtPath {
		t.Fatalf("ExternalSubtitle = %+v, want %s with en", repaired.ExternalSubtitles[0], srtPath)
	}
}

func sameProbeMtime(a, b *time.Time) bool {
	if a == nil || b == nil {
		return a == b
	}
	return models.NormalizeFileModifiedAt(*a).Equal(models.NormalizeFileModifiedAt(*b))
}
