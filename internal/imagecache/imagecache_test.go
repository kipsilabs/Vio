package imagecache

import (
	"bytes"
	"context"
	"errors"
	"image"
	"image/color"
	"image/jpeg"
	"net/http"
	"net/http/httptest"
	"slices"
	"sort"
	"strings"
	"sync"
	"testing"

	"github.com/Silo-Server/silo-server/internal/blobstore"
	"github.com/Silo-Server/silo-server/internal/metadata"
	"github.com/Silo-Server/silo-server/internal/netguard"
)

const (
	testTMDBProviderID    = "tmdb"
	testMoviesContentType = "movies"
)

// makeTestJPEG generates a minimal solid-color JPEG for use in tests.
func makeTestJPEG(t *testing.T) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 400, 600))
	for y := range 600 {
		for x := range 400 {
			img.SetRGBA(x, y, color.RGBA{R: 100, G: 149, B: 237, A: 255})
		}
	}
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: 80}); err != nil {
		t.Fatalf("makeTestJPEG: encode: %v", err)
	}
	return buf.Bytes()
}

// mockS3 records all Put calls for test assertions.
type mockS3 struct {
	mu     sync.Mutex
	puts   []string
	bucket string
}

type trackedRevision struct {
	originalPath string
	imageType    string
	objectKeys   []string
}

type recordingRevisionTracker struct {
	mu    sync.Mutex
	calls []trackedRevision
	err   error
}

func (t *recordingRevisionTracker) TrackArtworkRevision(_ context.Context, originalPath, imageType string, objectKeys []string) error {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.calls = append(t.calls, trackedRevision{
		originalPath: originalPath,
		imageType:    imageType,
		objectKeys:   append([]string(nil), objectKeys...),
	})
	return t.err
}

func (t *recordingRevisionTracker) recorded() []trackedRevision {
	t.mu.Lock()
	defer t.mu.Unlock()
	result := make([]trackedRevision, len(t.calls))
	copy(result, t.calls)
	return result
}

func (m *mockS3) Put(_ context.Context, key string, _ []byte) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.puts = append(m.puts, key)
	return nil
}

func (m *mockS3) Bucket() string { return m.bucket }

func (m *mockS3) Matches(context.Context, string, []byte) (bool, error) { return false, nil }

func (m *mockS3) keys() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return slices.Clone(m.puts)
}

func (m *mockS3) objectData(key string) []byte {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, c := range m.calls {
		if c.key == key {
			return c.data
		}
	}
	return nil
}

func (m *mockS3) checkedKeys() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	keys := make([]string, len(m.existsCalls))
	copy(keys, m.existsCalls)
	return keys
}

func (m *mockS3) resetCalls() {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.calls = nil
	m.existsCalls = nil
}

func TestCacheBytesTracksPendingThenExactRevision(t *testing.T) {
	s3 := &mockS3{bucket: "artwork"}
	tracker := &recordingRevisionTracker{}
	cacher := newWithHTTPClient(s3, nil)
	cacher.SetArtworkRevisionTracker(tracker)

	result, err := cacher.CacheBytes(context.Background(), makeTestJPEG(t), CacheRequest{
		ProviderID:  testTMDBProviderID,
		ContentType: testMoviesContentType,
		ContentID:   "335984",
		ImageType:   metadata.ImagePoster,
	})
	if err != nil {
		t.Fatalf("CacheBytes: %v", err)
	}

	calls := tracker.recorded()
	if len(calls) != 2 {
		t.Fatalf("tracker calls = %d, want pending and complete manifests", len(calls))
	}
	if calls[0].originalPath != result.OriginalPath {
		t.Fatalf("tracked original = %q, want %q", calls[0].originalPath, result.OriginalPath)
	}
	if calls[0].imageType != "poster" {
		t.Fatalf("tracked image type = %q, want poster", calls[0].imageType)
	}
	if len(calls[0].objectKeys) != 0 {
		t.Fatalf("pending keys = %v, want none before uploads complete", calls[0].objectKeys)
	}
	wantKeys := make([]string, 0, len(result.VariantPaths))
	for _, key := range result.VariantPaths {
		wantKeys = append(wantKeys, key)
	}
	sort.Strings(wantKeys)
	if !slices.Equal(calls[1].objectKeys, wantKeys) {
		t.Fatalf("completed keys = %v, want %v", calls[1].objectKeys, wantKeys)
	}
}

func TestCacheBytesDoesNotUploadWhenRevisionTrackingFails(t *testing.T) {
	s3 := &mockS3{bucket: "artwork"}
	tracker := &recordingRevisionTracker{err: errors.New("registry unavailable")}
	cacher := newWithHTTPClient(s3, nil)
	cacher.SetArtworkRevisionTracker(tracker)

	_, err := cacher.CacheBytes(context.Background(), makeTestJPEG(t), CacheRequest{
		ProviderID:  testTMDBProviderID,
		ContentType: testMoviesContentType,
		ContentID:   "335984",
		ImageType:   metadata.ImagePoster,
	})
	if err == nil || !strings.Contains(err.Error(), "track artwork revision") {
		t.Fatalf("CacheBytes error = %v, want tracking failure", err)
	}
	if got := len(s3.keys()); got != 0 {
		t.Fatalf("uploaded objects = %d, want 0", got)
	}
}

// startImageServer starts an httptest server that serves JPEG data.
// If statusCode != 200, it returns that status with an empty body.
func startImageServer(t *testing.T, data []byte, statusCode int) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if statusCode != http.StatusOK {
			w.WriteHeader(statusCode)
			return
		}
		w.Header().Set("Content-Type", "image/jpeg")
		_, _ = w.Write(data)
	}))
	t.Cleanup(srv.Close)
	return srv
}

// Without private access the cache refuses a local-network source, including
// a host name that only resolves to one when the transport dials it. With
// private access it still refuses a blocked address such as cloud metadata.
func TestCacheRefusesPrivateSources(t *testing.T) {
	srv := startImageServer(t, makeTestJPEG(t), http.StatusOK)
	for _, tc := range []struct {
		name          string
		sourceURL     string
		privateAccess bool
		want          error
	}{
		{"local network", srv.URL + "/poster.jpg", false, netguard.ErrPrivateDestination},
		{"host resolving to local network", strings.Replace(srv.URL, "127.0.0.1", "localhost", 1) + "/poster.jpg", false, netguard.ErrPrivateDestination},
		{"blocked with private access", "http://169.254.169.254/latest/poster.jpg", true, netguard.ErrBlockedDestination},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			if tc.privateAccess {
				ctx = netguard.WithPrivateAccess(ctx)
			}
			s3 := &mockS3{bucket: "media"}
			_, err := New(s3).Cache(ctx, CacheRequest{
				SourceURL:   tc.sourceURL,
				ProviderID:  "tmdb",
				ContentType: "movies",
				ContentID:   "550",
				ImageType:   metadata.ImagePoster,
			})
			if !errors.Is(err, tc.want) {
				t.Fatalf("Cache error = %v, want %v", err, tc.want)
			}
			if got := s3.keys(); len(got) != 0 {
				t.Fatalf("uploaded keys = %v, want none", got)
			}
		})
	}
}

func newWithHTTPClient(s3 ObjectPutter, client *http.Client) *Cacher {
	if client == nil {
		client = http.DefaultClient
	}
	return &Cacher{s3: s3, httpClient: client}
}

// The processor's two steps, EncodeImageBytes then StoreEncodedImage, store
// what CacheImageBytes stores, and the encode writes nothing.
func TestEncodeThenStoreMatchesCacheImageBytes(t *testing.T) {
	data := makeTestJPEG(t)
	req := metadata.CacheImageRequest{
		SourceURL:        "file:///library/show/season01/still.jpg",
		ProviderID:       "local",
		ContentType:      "series",
		ContentID:        "1396",
		ImageType:        metadata.ImageStill,
		SeasonNumber:     new(1),
		EpisodeNumber:    new(2),
		Language:         "en",
		KeyDiscriminator: "deadbeef",
	}

	direct := &mockS3{bucket: "artwork"}
	want, err := newWithHTTPClient(direct, nil).CacheImageBytes(context.Background(), data, req)
	if err != nil {
		t.Fatalf("CacheImageBytes: %v", err)
	}

	split := &mockS3{bucket: "artwork"}
	tracker := &recordingRevisionTracker{}
	cacher := newWithHTTPClient(split, nil)
	cacher.SetArtworkRevisionTracker(tracker)
	encoded, err := cacher.EncodeImageBytes(data, req)
	if err != nil {
		t.Fatalf("EncodeImageBytes: %v", err)
	}
	if len(split.keys()) != 0 || len(tracker.recorded()) != 0 {
		t.Fatalf("encode wrote %v and tracked %d revisions, want nothing before the store", split.keys(), len(tracker.recorded()))
	}
	got, err := cacher.StoreEncodedImage(context.Background(), encoded)
	if err != nil {
		t.Fatalf("StoreEncodedImage: %v", err)
	}
	if *got != *want {
		t.Fatalf("encode then store = %+v, want %+v", got, want)
	}
	gotKeys, wantKeys := split.keys(), direct.keys()
	sort.Strings(gotKeys)
	sort.Strings(wantKeys)
	if !slices.Equal(gotKeys, wantKeys) {
		t.Fatalf("stored keys = %v, want %v", gotKeys, wantKeys)
	}
	if len(tracker.recorded()) != 2 {
		t.Fatalf("tracked %d revisions, want pending and complete", len(tracker.recorded()))
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) {
	return f(r)
}

func TestDownloadExcludesBudgetWaitFromNetworkTimeout(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		payload := bytes.Repeat([]byte("x"), 2<<20)
		fastClient := &http.Client{Transport: roundTripFunc(func(_ *http.Request) (*http.Response, error) {
			return &http.Response{
				StatusCode:    http.StatusOK,
				ContentLength: int64(len(payload)),
				Body:          io.NopCloser(bytes.NewReader(payload)),
			}, nil
		})}

		// Blocking inside the budget callback longer than downloadTimeout must
		// not fail a healthy response.
		ctx := metadata.WithArtworkByteReservation(t.Context(), func(waitCtx context.Context, _ int64) error {
			timer := time.NewTimer(2 * downloadTimeout)
			defer timer.Stop()
			select {
			case <-timer.C:
				return nil
			case <-waitCtx.Done():
				return waitCtx.Err()
			}
		})
		got, err := downloadWithTimeout(ctx, fastClient, "https://example.test/poster.jpg", false, maxDownloadBytes, downloadTimeout)
		if err != nil {
			t.Fatalf("download paused for budget failed: %v", err)
		}
		if len(got) != len(payload) {
			t.Fatalf("got %d bytes, want %d", len(got), len(payload))
		}

		// A genuinely stalled remote server still hits the network timeout.
		stalledClient := &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			<-r.Context().Done()
			return nil, r.Context().Err()
		})}
		if _, err := downloadWithTimeout(t.Context(), stalledClient, "https://example.test/slow.jpg", false, maxDownloadBytes, downloadTimeout); !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("stalled download error = %v, want context.DeadlineExceeded", err)
		}
	})
}
