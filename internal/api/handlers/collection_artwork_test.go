package handlers

import (
	"bytes"
	"context"
	"errors"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/fstest"

	"github.com/Silo-Server/silo-server/internal/artworkkey"
	"github.com/Silo-Server/silo-server/internal/blobstore"
	"github.com/Silo-Server/silo-server/internal/blobstore/blobstoretest"
	"github.com/Silo-Server/silo-server/internal/catalog"
	"github.com/Silo-Server/silo-server/internal/imageutil"
	"github.com/Silo-Server/silo-server/internal/models"
	"github.com/Silo-Server/silo-server/internal/s3client"
	"github.com/Silo-Server/silo-server/internal/userstore"
)

type collectionArtworkS3Recorder struct {
	server *httptest.Server
	mu     sync.Mutex
	puts   []string
}

func newCollectionArtworkS3Recorder(t *testing.T) *collectionArtworkS3Recorder {
	t.Helper()

	recorder := &collectionArtworkS3Recorder{}
	recorder.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		_ = r.Body.Close()
		if r.Method == http.MethodPut {
			recorder.mu.Lock()
			recorder.puts = append(recorder.puts, r.URL.Path)
			recorder.mu.Unlock()
		}
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(recorder.server.Close)
	return recorder
}

func (r *collectionArtworkS3Recorder) client() *s3client.Client {
	return s3client.NewClient(s3client.BucketConfig{
		Endpoint:  r.server.URL,
		Region:    "us-east-1",
		Bucket:    "public-assets",
		AccessKey: "test",
		SecretKey: "test",
		PathStyle: true,
	})
}

func (r *collectionArtworkS3Recorder) putPaths() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]string, len(r.puts))
	copy(out, r.puts)
	return out
}

// recordedReservation is one call to a fakeCollectionReserver.
type recordedReservation struct {
	original   string
	imageType  string
	keys       []string
	putsBefore int
}

// fakeCollectionReserver stands in for catalog.ArtworkReservations. It answers
// held or free, and records each reservation with how many objects the store
// had been given by then.
type fakeCollectionReserver struct {
	held  bool
	store *putRecordingStore
	calls []recordedReservation
}

func (r *fakeCollectionReserver) Reserve(_ context.Context, original, imageType string, keys []string) (bool, error) {
	call := recordedReservation{original: original, imageType: imageType, keys: slices.Clone(keys)}
	if r.store != nil {
		call.putsBefore = len(r.store.written())
	}
	r.calls = append(r.calls, call)
	return r.held, nil
}

// fakeCollectionRows stands in for the collection repository. Like the real
// one, it answers not found to GetByID and Update for a collection that does
// not exist; it records the ids asked and the updates made.
type fakeCollectionRows struct {
	missing bool
	asked   []string
	updates []catalog.UpdateLibraryCollectionInput
}

func (f *fakeCollectionRows) GetByID(_ context.Context, id string) (*models.LibraryCollection, error) {
	f.asked = append(f.asked, id)
	if f.missing {
		return nil, catalog.ErrLibraryCollectionNotFound
	}
	return &models.LibraryCollection{ID: id}, nil
}

func (f *fakeCollectionRows) Update(_ context.Context, input catalog.UpdateLibraryCollectionInput) error {
	if f.missing {
		return catalog.ErrLibraryCollectionNotFound
	}
	f.updates = append(f.updates, input)
	return nil
}

// putRecordingStore is a memory store that records the keys written to it.
type putRecordingStore struct {
	*blobstoretest.Memory
	mu   sync.Mutex
	puts []string
}

func newPutRecordingStore() *putRecordingStore {
	return &putRecordingStore{Memory: blobstoretest.New()}
}

func (s *putRecordingStore) Put(ctx context.Context, key string, data []byte) error {
	s.mu.Lock()
	s.puts = append(s.puts, key)
	s.mu.Unlock()
	return s.Memory.Put(ctx, key, data)
}

func (s *putRecordingStore) written() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.puts)
}

// variantNames returns the variant each key names ("original", "w300", ...),
// sorted.
func variantNames(keys []string) []string {
	names := make([]string, 0, len(keys))
	for _, key := range keys {
		file := key[strings.LastIndex(key, "/")+1:]
		name, _, _ := strings.Cut(file, ".")
		names = append(names, name)
	}
	slices.Sort(names)
	return names
}

func TestStoreBundledCollectionPosterIfS3Configured_UploadsTemplatePoster(t *testing.T) {
	recorder := newCollectionArtworkS3Recorder(t)
	frontendFS := fstest.MapFS{
		"images/collection-templates/template.jpg": {
			Data: testCollectionPosterJPEG(t),
		},
	}

	gotPath, gotThumbhash, stored, err := storeBundledCollectionPosterIfS3Configured(
		context.Background(),
		blobstore.NewS3(recorder.client()),
		&fakeCollectionReserver{},
		frontendFS,
		"collection-1",
		adminCollectionImagePrefix,
		"/images/collection-templates/template.jpg",
	)
	if err != nil {
		t.Fatalf("storeBundledCollectionPosterIfS3Configured: %v", err)
	}
	if !stored {
		t.Fatal("stored = false, want true")
	}
	// Keys carry the revision of the encoded variants (issue #1258), so the
	// stored path names the revision of the bytes that were stored.
	variants, err := imageutil.GenerateVariants(testCollectionPosterJPEG(t), collectionPosterWidths)
	if err != nil {
		t.Fatalf("GenerateVariants: %v", err)
	}
	revision := variants.Revision()
	base := "collection-images/collection-1/poster/"
	if gotPath != base+"original."+revision+".webp" {
		t.Fatalf("path = %q, want %q", gotPath, base+"original."+revision+".webp")
	}
	if gotThumbhash == "" {
		t.Fatal("thumbhash is empty")
	}

	want := map[string]bool{
		"/public-assets/" + base + "original." + revision + ".webp": true,
		"/public-assets/" + base + "w500." + revision + ".webp":     true,
		"/public-assets/" + base + "w300." + revision + ".webp":     true,
	}
	puts := recorder.putPaths()
	if len(puts) != len(want) {
		t.Fatalf("PUT paths = %#v", puts)
	}
	for _, path := range puts {
		if !want[path] {
			t.Fatalf("unexpected PUT path %q in %#v", path, puts)
		}
	}
}

// Issue #1258: replacing collection artwork left the original image displayed
// because every upload wrote the same fixed key, so the public URL never
// changed and CDN/browser caches kept serving the old bytes. Keys now carry a
// content revision: different bytes yield a different key (a fresh URL), while
// identical bytes stay stable.
func TestUploadCollectionImageVariants_ContentAddressedKeysBustCache(t *testing.T) {
	recorder := newCollectionArtworkS3Recorder(t)
	store := blobstore.NewS3(recorder.client())
	reserver := &fakeCollectionReserver{}

	first := testCollectionPosterJPEG(t)
	second := testCollectionSolidJPEG(t)

	pathA, _, err := uploadCollectionImageVariants(context.Background(), store, reserver, adminCollectionImagePrefix, "collection-1", "poster", first)
	if err != nil {
		t.Fatalf("first upload: %v", err)
	}
	pathB, _, err := uploadCollectionImageVariants(context.Background(), store, reserver, adminCollectionImagePrefix, "collection-1", "poster", second)
	if err != nil {
		t.Fatalf("second upload: %v", err)
	}
	pathARepeat, _, err := uploadCollectionImageVariants(context.Background(), store, reserver, adminCollectionImagePrefix, "collection-1", "poster", first)
	if err != nil {
		t.Fatalf("repeat upload: %v", err)
	}

	if pathA == pathB {
		t.Fatalf("replacement reused the key %q; the URL would stay cached", pathA)
	}
	if pathA != pathARepeat {
		t.Fatalf("identical bytes produced different keys %q and %q", pathA, pathARepeat)
	}
	// The revision uses the shared artworkkey shape inside .../poster/, so
	// deleting an admin collection still clears it by prefix and the signed
	// artwork route treats the key as immutable.
	if !strings.HasPrefix(pathA, "collection-images/collection-1/poster/original.") ||
		artworkkey.Revision(pathA) == "" {
		t.Fatalf("unexpected key shape %q", pathA)
	}
	if got := cardThumbnailPath(pathA); got != artworkkey.Variant(pathA, "w300") {
		t.Fatalf("card thumbnail path = %q, want the w300 variant of %q", got, pathA)
	}
}

func testCollectionSolidJPEG(t *testing.T) []byte {
	t.Helper()

	img := image.NewRGBA(image.Rect(0, 0, 32, 48))
	for y := 0; y < 48; y++ {
		for x := 0; x < 32; x++ {
			img.Set(x, y, color.RGBA{R: 10, G: 200, B: 40, A: 255})
		}
	}

	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: 90}); err != nil {
		t.Fatalf("encode jpeg: %v", err)
	}
	return buf.Bytes()
}

func testCollectionPosterJPEG(t *testing.T) []byte {
	t.Helper()

	img := image.NewRGBA(image.Rect(0, 0, 32, 48))
	for y := 0; y < 48; y++ {
		for x := 0; x < 32; x++ {
			img.Set(x, y, color.RGBA{R: uint8(x * 6), G: uint8(y * 4), B: 120, A: 255})
		}
	}

	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: 90}); err != nil {
		t.Fatalf("encode jpeg: %v", err)
	}
	return buf.Bytes()
}

// The keys an upload writes name their caching class: an admin upload is
// public art, a personal upload private art, and each carries the revision of
// its encoded bytes (64 hex digits), not a short hash of the source.
func TestUploadCollectionImageVariants_KeysClassifyByNamespace(t *testing.T) {
	for _, tc := range []struct {
		name, prefix, imageType, want string
	}{
		{"admin poster", adminCollectionImagePrefix, "poster", artworkkey.CacheMonth},
		{"admin backdrop", adminCollectionImagePrefix, "backdrop", artworkkey.CacheMonth},
		{"personal poster", userCollectionImagePrefix, "poster", artworkkey.CacheWeek},
	} {
		t.Run(tc.name, func(t *testing.T) {
			store := newPutRecordingStore()
			if _, _, err := uploadCollectionImageVariants(t.Context(), store, &fakeCollectionReserver{}, tc.prefix, "c1", tc.imageType, testCollectionPosterJPEG(t)); err != nil {
				t.Fatalf("upload: %v", err)
			}
			keys := store.written()
			if len(keys) == 0 {
				t.Fatal("upload wrote no objects")
			}
			for _, key := range keys {
				if got := artworkkey.CacheControl(key); got != tc.want {
					t.Errorf("CacheControl(%q) = %q, want %q", key, got, tc.want)
				}
				if rev := artworkkey.Revision(key); len(rev) != 64 {
					t.Errorf("revision of %q = %q, want 64 hex digits", key, rev)
				}
			}
		})
	}
}

// An upload reserves the exact objects it is about to write before it writes
// the first one, so the collector cannot take them while they are written, and
// deletes them if the upload dies before the collection names them.
func TestCollectionUploadReservesBeforeWriting(t *testing.T) {
	t.Run("admin backdrop", func(t *testing.T) {
		store := newPutRecordingStore()
		reserver := &fakeCollectionReserver{store: store}
		path, _, err := uploadCollectionImageVariants(t.Context(), store, reserver, adminCollectionImagePrefix, "c1", "backdrop", testCollectionPosterJPEG(t))
		if err != nil {
			t.Fatalf("upload: %v", err)
		}
		if len(reserver.calls) != 1 {
			t.Fatalf("reservations = %d, want 1", len(reserver.calls))
		}
		call := reserver.calls[0]
		if call.putsBefore != 0 {
			t.Errorf("%d objects were written before the reservation", call.putsBefore)
		}
		if call.original != path || call.imageType != "backdrop" {
			t.Errorf("reserved %q as %q, want %q as backdrop", call.original, call.imageType, path)
		}
		if got, want := variantNames(call.keys), []string{"original", "w1280", "w300"}; !slices.Equal(got, want) {
			t.Errorf("reserved variants = %v, want %v", got, want)
		}
		if !slices.Equal(slices.Sorted(slices.Values(call.keys)), slices.Sorted(slices.Values(store.written()))) {
			t.Errorf("reserved keys %v differ from the keys written %v", call.keys, store.written())
		}
	})

	t.Run("personal poster", func(t *testing.T) {
		store := newPutRecordingStore()
		reserver := &fakeCollectionReserver{store: store}
		row := &posterUpdateStore{}
		h := &CollectionHandler{ArtworkStore: store, ArtworkReservations: reserver}
		if _, err := h.processCollectionPoster(t.Context(), row, "c1", "p1", func() ([]byte, error) { return testCollectionPosterJPEG(t), nil }, ""); err != nil {
			t.Fatalf("processCollectionPoster: %v", err)
		}
		if len(reserver.calls) != 1 {
			t.Fatalf("reservations = %d, want 1", len(reserver.calls))
		}
		call := reserver.calls[0]
		if call.putsBefore != 0 {
			t.Errorf("%d objects were written before the reservation", call.putsBefore)
		}
		if call.original != row.posterURL || call.imageType != "poster" {
			t.Errorf("reserved %q as %q, want the committed %q as poster", call.original, call.imageType, row.posterURL)
		}
		if !strings.HasPrefix(call.original, "user-collection-images/c1/poster/original.") {
			t.Errorf("reserved %q, want a key in the collection's own poster directory", call.original)
		}
		if got, want := variantNames(call.keys), []string{"original", "w300", "w500"}; !slices.Equal(got, want) {
			t.Errorf("reserved variants = %v, want %v", got, want)
		}
		if !slices.Equal(slices.Sorted(slices.Values(call.keys)), slices.Sorted(slices.Values(store.written()))) {
			t.Errorf("reserved keys %v differ from the keys written %v", call.keys, store.written())
		}
	})
}

// An upload to a collection id that does not exist answers not found before
// it reserves or writes anything, so no objects wait for the collector.
func TestCollectionUploadToMissingCollectionWritesNothing(t *testing.T) {
	for _, kind := range []string{"poster", "backdrop"} {
		t.Run(kind, func(t *testing.T) {
			store := newPutRecordingStore()
			reserver := &fakeCollectionReserver{store: store}
			rows := &fakeCollectionRows{missing: true}
			h := &LibraryCollectionHandler{collectionRowsOverride: rows, ArtworkStore: store, ArtworkReservations: reserver}

			err := h.UploadAdminCollectionArtwork(t.Context(), "missing", kind, testCollectionPosterJPEG(t))
			if !errors.Is(err, catalog.ErrLibraryCollectionNotFound) {
				t.Fatalf("err = %v, want catalog.ErrLibraryCollectionNotFound", err)
			}
			if !slices.Equal(rows.asked, []string{"missing"}) {
				t.Fatalf("collection lookups = %v, want one for %q", rows.asked, "missing")
			}
			if len(reserver.calls) != 0 {
				t.Fatalf("reservations = %+v, want none", reserver.calls)
			}
			if got := store.written(); len(got) != 0 {
				t.Fatalf("an upload to a missing collection wrote %v", got)
			}
		})
	}
}

// A path the collector holds may be mid-delete, so an upload that would write
// the same keys is refused: busy, retry later, with nothing written and the
// collection unchanged.
func TestCollectionUploadRefusedWhileCollectorHoldsPath(t *testing.T) {
	requireHeld := func(t *testing.T, err error) {
		t.Helper()
		apiErr, ok := errors.AsType[*APIError](err)
		if !ok || apiErr.Status != http.StatusServiceUnavailable || apiErr.Code != policyErrorUnavailable || apiErr.RetryAfter != 30 {
			t.Fatalf("err = %#v, want a 503 %s with Retry-After 30", err, policyErrorUnavailable)
		}
	}

	t.Run("admin upload", func(t *testing.T) {
		store := newPutRecordingStore()
		h := &LibraryCollectionHandler{collectionRowsOverride: &fakeCollectionRows{}, ArtworkStore: store, ArtworkReservations: &fakeCollectionReserver{held: true}}
		err := h.UploadAdminCollectionArtwork(t.Context(), "c1", "poster", testCollectionPosterJPEG(t))
		requireHeld(t, err)
		requireHeld(t, collectionArtworkError(err, "Failed to process uploaded images"))
		if got := store.written(); len(got) != 0 {
			t.Fatalf("a refused upload wrote %v", got)
		}
	})

	t.Run("personal upload", func(t *testing.T) {
		store := newPutRecordingStore()
		row := &posterUpdateStore{posterURL: "user-collection-images/c1/poster/original.kept.webp"}
		h := &CollectionHandler{ArtworkStore: store, ArtworkReservations: &fakeCollectionReserver{held: true}}
		_, err := h.processCollectionPoster(t.Context(), row, "c1", "p1", func() ([]byte, error) { return testCollectionPosterJPEG(t), nil }, "")
		requireHeld(t, collectionArtworkError(err, "Failed to store collection artwork"))
		if got := store.written(); len(got) != 0 {
			t.Fatalf("a refused upload wrote %v", got)
		}
		if row.posterURL != "user-collection-images/c1/poster/original.kept.webp" {
			t.Fatalf("a refused upload changed the poster to %q", row.posterURL)
		}
	})
}

// A bundled template poster whose path is held takes the existing failed
// upload path: the helper stores nothing and changes nothing.
func TestImportBundledPosterHeldLeavesCollectionUnchanged(t *testing.T) {
	store := newPutRecordingStore()
	row := &countingPosterStore{}
	h := &UserCollectionImportHandler{
		ArtworkStore:        store,
		ArtworkReservations: &fakeCollectionReserver{held: true},
		frontendFS: fstest.MapFS{
			"images/collection-templates/template.jpg": {Data: testCollectionPosterJPEG(t)},
		},
	}
	collection := &userstore.Collection{ID: "c1", CreatorProfileID: "p1"}

	if err := h.storeBundledTemplatePoster(t.Context(), row, collection, collectionTemplateImageDir+"template.jpg"); err != nil {
		t.Fatalf("storeBundledTemplatePoster: %v", err)
	}
	if got := store.written(); len(got) != 0 {
		t.Fatalf("a held poster wrote %v", got)
	}
	if row.updates != 0 || collection.PosterURL != "" {
		t.Fatalf("a held poster changed the collection: %d updates, poster %q", row.updates, collection.PosterURL)
	}
}

// With no reservation service wired, an upload is refused before it writes
// anything, instead of writing objects the collector does not know about.
func TestCollectionUploadRefusesWithoutReserver(t *testing.T) {
	requireInternalError := func(t *testing.T, err error) {
		t.Helper()
		if apiErr, ok := errors.AsType[*APIError](err); !ok || apiErr.Status != http.StatusInternalServerError {
			t.Fatalf("err = %#v, want a 500 APIError", err)
		}
	}

	t.Run("admin upload", func(t *testing.T) {
		store := newPutRecordingStore()
		h := &LibraryCollectionHandler{collectionRowsOverride: &fakeCollectionRows{}, ArtworkStore: store}
		err := h.UploadAdminCollectionArtwork(t.Context(), "c1", "poster", testCollectionPosterJPEG(t))
		if err == nil {
			t.Fatal("upload without a reserver succeeded")
		}
		requireInternalError(t, collectionArtworkError(err, "Failed to process uploaded images"))
		if got := store.written(); len(got) != 0 {
			t.Fatalf("an upload without a reserver wrote %v", got)
		}
	})

	t.Run("personal upload", func(t *testing.T) {
		store := newPutRecordingStore()
		row := &posterUpdateStore{}
		h := &CollectionHandler{ArtworkStore: store}
		_, err := h.processCollectionPoster(t.Context(), row, "c1", "p1", func() ([]byte, error) { return testCollectionPosterJPEG(t), nil }, "")
		if err == nil {
			t.Fatal("upload without a reserver succeeded")
		}
		requireInternalError(t, collectionArtworkError(err, "Failed to store collection artwork"))
		if got := store.written(); len(got) != 0 || row.posterURL != "" {
			t.Fatalf("an upload without a reserver wrote %v and set the poster to %q", got, row.posterURL)
		}
	})

	t.Run("bundled template poster", func(t *testing.T) {
		store := newPutRecordingStore()
		frontendFS := fstest.MapFS{"images/collection-templates/template.jpg": {Data: testCollectionPosterJPEG(t)}}
		_, _, stored, err := storeBundledCollectionPosterIfS3Configured(t.Context(), store, nil, frontendFS, "c1", adminCollectionImagePrefix, collectionTemplateImageDir+"template.jpg")
		if err == nil || stored {
			t.Fatalf("stored = %v, err = %v, want a refusal", stored, err)
		}
		if got := store.written(); len(got) != 0 {
			t.Fatalf("an upload without a reserver wrote %v", got)
		}
	})
}

// posterUpdateStore is a personal collection store that holds one poster path
// and can fail the poster update.
type posterUpdateStore struct {
	userstore.UserStore
	posterURL string
	updateErr error
}

func (s *posterUpdateStore) GetCollection(_ context.Context, id string) (*userstore.Collection, error) {
	return &userstore.Collection{ID: id, PosterURL: s.posterURL}, nil
}

func (s *posterUpdateStore) UpdateCollection(_ context.Context, input userstore.UpdateCollectionInput) error {
	if s.updateErr != nil {
		return s.updateErr
	}
	if input.PosterURL != nil {
		s.posterURL = *input.PosterURL
	}
	return nil
}

// countingPosterStore counts the collection updates that leave the poster
// alone.
type countingPosterStore struct {
	userstore.UserStore
	updates int
}

func (s *countingPosterStore) UpdateCollection(_ context.Context, input userstore.UpdateCollectionInput) error {
	if input.PosterURL == nil {
		s.updates++
	}
	return nil
}

func seedPersonalPoster(t *testing.T, artwork blobstore.Store) string {
	t.Helper()
	oldPath, _, err := uploadCollectionImageVariants(t.Context(), artwork, &fakeCollectionReserver{}, userCollectionImagePrefix, "c1", collectionImagePoster, testCollectionPosterJPEG(t))
	if err != nil {
		t.Fatalf("seed poster: %v", err)
	}
	return oldPath
}

// A replacement whose upload succeeds but whose update fails must leave the
// stored poster readable: the row still points at the old key.
func TestProcessCollectionPoster_FailedUpdateKeepsStoredPoster(t *testing.T) {
	artwork, err := blobstore.NewFilesystem(t.TempDir())
	if err != nil {
		t.Fatalf("NewFilesystem: %v", err)
	}
	oldPath := seedPersonalPoster(t, artwork)
	store := &posterUpdateStore{posterURL: oldPath, updateErr: errors.New("update failed")}
	h := &CollectionHandler{ArtworkStore: artwork, ArtworkReservations: &fakeCollectionReserver{}}

	replacement := testCollectionSolidJPEG(t)
	if _, err := h.processCollectionPoster(t.Context(), store, "c1", "p1", func() ([]byte, error) { return replacement, nil }, ""); err == nil {
		t.Fatal("processCollectionPoster succeeded, want the update error")
	}
	for _, key := range []string{oldPath, cardThumbnailPath(oldPath)} {
		if _, err := artwork.Stat(t.Context(), key); err != nil {
			t.Fatalf("stored poster %q is gone after a failed update: %v", key, err)
		}
	}
}

// A committed replacement points at a new revision and leaves the superseded
// one in storage: a link issued before the replacement keeps working until it
// expires, and the collector removes the objects after the retention.
func TestProcessCollectionPoster_ReplacementKeepsOldRevisionForRetention(t *testing.T) {
	artwork, err := blobstore.NewFilesystem(t.TempDir())
	if err != nil {
		t.Fatalf("NewFilesystem: %v", err)
	}
	oldPath := seedPersonalPoster(t, artwork)
	store := &posterUpdateStore{posterURL: oldPath}
	h := &CollectionHandler{ArtworkStore: artwork, ArtworkReservations: &fakeCollectionReserver{}}

	replacement := testCollectionSolidJPEG(t)
	if _, err := h.processCollectionPoster(t.Context(), store, "c1", "p1", func() ([]byte, error) { return replacement, nil }, ""); err != nil {
		t.Fatalf("processCollectionPoster: %v", err)
	}
	if store.posterURL == oldPath || artworkkey.Revision(store.posterURL) == "" {
		t.Fatalf("poster path = %q, want a new revision replacing %q", store.posterURL, oldPath)
	}
	if _, err := artwork.Stat(t.Context(), store.posterURL); err != nil {
		t.Fatalf("new poster %q missing: %v", store.posterURL, err)
	}
	for _, key := range []string{oldPath, artworkkey.Variant(oldPath, "w300")} {
		if _, err := artwork.Stat(t.Context(), key); err != nil {
			t.Fatalf("superseded object %q was deleted before its retention: %v", key, err)
		}
	}
}

func TestDownloadCollectionImageURL_ClientErrorsAre400(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.NotFound(w, r)
	}))
	t.Cleanup(server.Close)

	for name, rawURL := range map[string]string{
		"missing source": server.URL + "/poster.jpg",
		"non-http":       "ftp://example.invalid/poster.jpg",
		"no host":        "http://",
		"opaque":         "http:example.invalid/poster.jpg",
	} {
		t.Run(name, func(t *testing.T) {
			_, err := downloadCollectionImageURL(context.Background(), server.Client(), rawURL)
			apiErr, ok := errors.AsType[*APIError](err)
			if !ok || apiErr.Status != http.StatusBadRequest {
				t.Fatalf("err = %v, want a 400 APIError", err)
			}
		})
	}
}

func TestCollectionArtworkError_HidesServerFailures(t *testing.T) {
	err := collectionArtworkError(errors.New("uploading original: connection reset"), "Failed to store collection artwork")
	apiErr, ok := errors.AsType[*APIError](err)
	if !ok || apiErr.Status != http.StatusInternalServerError || apiErr.Message != "Failed to store collection artwork" {
		t.Fatalf("err = %#v, want the 500 fallback", err)
	}
}

// Linux libvips reads a truncated PNG's header and fails inside Process; other
// builds may accept the damaged data. Either way it must not become a 500.
func TestUploadCollectionImageVariants_TruncatedPNGIsNotAServerError(t *testing.T) {
	img := image.NewRGBA(image.Rect(0, 0, 600, 900))
	for y := 0; y < 900; y++ {
		for x := 0; x < 600; x++ {
			img.Set(x, y, color.RGBA{R: uint8(x), G: uint8(y), B: 99, A: 255})
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatalf("encode png: %v", err)
	}
	data := buf.Bytes()

	store, err := blobstore.NewFilesystem(t.TempDir())
	if err != nil {
		t.Fatalf("NewFilesystem: %v", err)
	}
	_, _, err = uploadCollectionImageVariants(t.Context(), store, &fakeCollectionReserver{}, userCollectionImagePrefix, "c1", "poster", data[:len(data)/2])
	if err == nil {
		return
	}
	if apiErr, ok := errors.AsType[*APIError](err); !ok || apiErr.Status != http.StatusBadRequest {
		t.Fatalf("err = %v, want nil or a 400 APIError", err)
	}
}

// An upload that cannot be decoded must answer 400 and leave the stored poster
// and the row untouched.
func TestProcessCollectionPoster_InvalidImageKeepsStoredPoster(t *testing.T) {
	artwork, err := blobstore.NewFilesystem(t.TempDir())
	if err != nil {
		t.Fatalf("NewFilesystem: %v", err)
	}
	oldPath := seedPersonalPoster(t, artwork)
	store := &posterUpdateStore{posterURL: oldPath}
	h := &CollectionHandler{ArtworkStore: artwork, ArtworkReservations: &fakeCollectionReserver{}}

	_, err = h.processCollectionPoster(t.Context(), store, "c1", "p1", func() ([]byte, error) { return []byte("not an image"), nil }, "")
	mapped := collectionArtworkError(err, "Failed to store collection artwork")
	if apiErr, ok := errors.AsType[*APIError](mapped); !ok || apiErr.Status != http.StatusBadRequest {
		t.Fatalf("mapped err = %v, want a 400 APIError", mapped)
	}
	if store.posterURL != oldPath {
		t.Fatalf("poster path = %q, want the stored %q", store.posterURL, oldPath)
	}
	for _, key := range []string{oldPath, cardThumbnailPath(oldPath)} {
		if _, err := artwork.Stat(t.Context(), key); err != nil {
			t.Fatalf("stored poster %q is gone after an invalid upload: %v", key, err)
		}
	}
}
