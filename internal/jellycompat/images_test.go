package jellycompat

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/go-chi/chi/v5"

	"github.com/Silo-Server/silo-server/internal/blobstore/blobstoretest"
	"github.com/Silo-Server/silo-server/internal/catalog"
	"github.com/Silo-Server/silo-server/internal/models"
	"github.com/jackc/pgx/v5"
)

func TestRedirectImageURLRejectsNonHTTPURL(t *testing.T) {
	h := &ImagesHandler{}
	req := httptest.NewRequest(http.MethodGet, "/Items/1/Images/Primary", nil)
	rec := httptest.NewRecorder()

	h.redirectImageURL(rec, req, "catalog/poster.jpg")

	if rec.Code != http.StatusBadGateway {
		t.Fatalf("status = %d, body = %s; want 502", rec.Code, rec.Body.String())
	}
	if got := rec.Header().Get("Location"); got != "" {
		t.Fatalf("Location = %q, want empty", got)
	}
}

// TestHandleItemImagePrimaryCacheHitRedirectsWithoutSession verifies a warm
// Primary cache entry serves an anonymous <img> request via redirect, never
// consulting auth.
func TestHandleItemImagePrimaryCacheHitRedirectsWithoutSession(t *testing.T) {
	codec := NewResourceIDCodec()
	contentID := "movie-1"
	routeID := codec.EncodeStringID(EncodedIDItem, contentID)
	upstreamURL := "https://cdn.example.test/poster.jpg"
	h := &ImagesHandler{
		codec:     codec,
		images:    NewImageCache(time.Hour, time.Now),
		itemRepo:  fakeImageItemRepo{item: &models.MediaItem{ContentID: contentID}},
		imageTags: newImageTagSigner("image-secret"),
	}
	h.images.RememberSized(routeID, "Primary", upstreamURL, compatCardImageSize)

	req := httptest.NewRequest(http.MethodGet, "/Items/"+routeID+"/Images/Primary", nil)
	req = withImageRouteParams(req, routeID, "Primary")
	rec := httptest.NewRecorder()

	h.HandleItemImage(rec, req)

	assertImageRedirect(t, rec, upstreamURL)

	// Roku probes artwork with HEAD and shows it only on a 200. Following a
	// redirect would send the HEAD to a URL presigned for GET. Locally served
	// artwork resolves to Silo's own signed artwork route.
	for _, imageURL := range []string{upstreamURL, "/api/v2/artwork/poster-token"} {
		h.images.RememberSized(routeID, "Primary", imageURL, compatCardImageSize)
		req = httptest.NewRequest(http.MethodHead, "/Items/"+routeID+"/Images/Primary", nil)
		req = withImageRouteParams(req, routeID, "Primary")
		rec = httptest.NewRecorder()
		h.HandleItemImage(rec, req)
		if rec.Code != http.StatusOK || rec.Header().Get("Location") != "" || rec.Body.Len() != 0 {
			t.Fatalf("HEAD %s = %d, Location %q, %d body bytes; want 200 with no redirect or body", imageURL, rec.Code, rec.Header().Get("Location"), rec.Body.Len())
		}
	}
}

type recordingImageResolver struct {
	path    string
	variant string
}

func (r *recordingImageResolver) ResolveImageURL(_ context.Context, path string, variant string) string {
	r.path = path
	r.variant = variant
	return "https://cdn.example.test/" + path
}

func (r *recordingImageResolver) ResolveImageURLs(ctx context.Context, paths []string, variant string) map[string]string {
	out := make(map[string]string, len(paths))
	for _, path := range paths {
		out[path] = r.ResolveImageURL(ctx, path, variant)
	}
	return out
}

type fakeImagePersonRepo struct {
	person *models.Person
}

func (r fakeImagePersonRepo) Get(_ context.Context, id int64) (*models.Person, error) {
	if r.person != nil && r.person.ID == id {
		return r.person, nil
	}
	return nil, errors.New("person not found")
}

type fakeImageItemRepo struct {
	item *models.MediaItem
}

func (r fakeImageItemRepo) GetArtworkByID(_ context.Context, contentID string) (*models.MediaItem, error) {
	if r.item != nil && r.item.ContentID == contentID {
		return r.item, nil
	}
	return nil, catalog.ErrItemNotFound
}

func (r fakeImageItemRepo) EnsureAccessible(context.Context, string, catalog.AccessFilter) error {
	return nil
}

func TestPersonImageRechecksViewerBeforeSharedCache(t *testing.T) {
	codec := NewResourceIDCodec()
	routeID := codec.EncodeIntID(EncodedIDPerson, 287)
	resolver := &recordingImageResolver{}
	detail := &catalog.DetailService{}
	detail.SetImageResolver(resolver)
	h := &ImagesHandler{codec: codec, images: NewImageCache(time.Hour, time.Now), personRepo: fakeImagePersonRepo{person: &models.Person{ID: 287, PhotoPath: "tmdb/people/287/profile/original.abc123.webp"}}, detailSvc: detail,
		accessFilter: func(_ context.Context, _ int, profileID string) catalog.AccessFilter {
			if profileID == "visible" {
				return catalog.AccessFilter{}
			}
			return catalog.AccessFilter{AllowedLibraryIDs: []int{}}
		}}
	request := func(profile string, authenticated bool, tag string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, "/Items/"+routeID+"/Images/Primary?tag="+tag, nil)
		req = withImageRouteParams(req, routeID, "Primary")
		if authenticated {
			req = req.WithContext(context.WithValue(req.Context(), compatSessionKey, &Session{StreamAppUserID: 7, ProfileID: profile}))
		}
		rr := httptest.NewRecorder()
		h.HandleItemImage(rr, req)
		return rr
	}
	first := request("visible", true, "")
	if first.Code != http.StatusFound {
		t.Fatalf("visible first=%d %s", first.Code, first.Body.String())
	}
	if _, ok := h.images.LookupSized(personImageCacheRouteID(routeID, "tmdb/people/287/profile/original.abc123.webp"), "Primary", "", compatCardImageSize); !ok {
		t.Fatal("authorized request did not warm shared cache")
	}
	legacyTag := tagValue(first.Header().Get("Location"))
	for _, tc := range []struct {
		profile       string
		authenticated bool
		tag           string
	}{{"hidden", true, ""}, {"", false, ""}, {"hidden", true, legacyTag}, {"", false, legacyTag}} {
		rr := request(tc.profile, tc.authenticated, tc.tag)
		if rr.Code != http.StatusNotFound || rr.Header().Get("Location") != "" {
			t.Fatalf("cache disclosure for %+v: status=%d location=%q", tc, rr.Code, rr.Header().Get("Location"))
		}
	}
	if rr := request("visible", true, ""); rr.Code != http.StatusFound {
		t.Fatalf("authorized cache hit=%d", rr.Code)
	}
}

type fakeImageFolderRepo struct {
	folder *models.MediaFolder
}

func (r fakeImageFolderRepo) GetPosterPath(_ context.Context, id int) (string, error) {
	if r.folder != nil && r.folder.ID == id {
		return r.folder.PosterPath, nil
	}
	return "", catalog.ErrFolderNotFound
}

type fakeLibraryPosterPresigner struct {
	url string
}

func (p fakeLibraryPosterPresigner) PresignGetURL(context.Context, string, string, time.Duration) (string, error) {
	return p.url, nil
}

func (p fakeLibraryPosterPresigner) Bucket() string {
	return "test-bucket"
}

func withImageRouteParams(r *http.Request, routeID, imageType string) *http.Request {
	routeCtx := chi.NewRouteContext()
	routeCtx.URLParams.Add("id", routeID)
	routeCtx.URLParams.Add("imageType", imageType)
	return r.WithContext(context.WithValue(r.Context(), chi.RouteCtxKey, routeCtx))
}

func (r fakeImagePersonRepo) EnsureAccessible(_ context.Context, id int64, filter catalog.AccessFilter) error {
	if r.person == nil || r.person.ID != id || (filter.AllowedLibraryIDs != nil && len(filter.AllowedLibraryIDs) == 0) {
		return pgx.ErrNoRows
	}
	return nil
}

type countingImageResolver struct {
	paths []string
}

func (r *countingImageResolver) ResolveImageURL(_ context.Context, path string, _ string) string {
	r.paths = append(r.paths, path)
	return "https://cdn.example.test/" + path
}

func (r *countingImageResolver) ResolveImageURLs(ctx context.Context, paths []string, variant string) map[string]string {
	out := make(map[string]string, len(paths))
	for _, path := range paths {
		out[path] = r.ResolveImageURL(ctx, path, variant)
	}
	return out
}

// TestHandleItemImagePresignsOnlyRequestedType checks that a tagged image
// request presigns the requested type, and its fallback only when the
// requested type has no artwork.
func TestHandleItemImagePresignsOnlyRequestedType(t *testing.T) {
	codec := NewResourceIDCodec()
	contentID := "movie-1"
	routeID := codec.EncodeStringID(EncodedIDItem, contentID)
	updatedAt := time.Date(2026, 5, 26, 12, 0, 0, 0, time.UTC)
	const (
		posterPath   = "tmdb/movies/1/poster/original.abc.webp"
		backdropPath = "tmdb/movies/1/backdrop/original.def.webp"
		logoPath     = "tmdb/movies/1/logo/original.ghi.webp"
	)
	signer := newImageTagSigner("image-secret")

	tests := []struct {
		name       string
		item       models.MediaItem
		imageType  string
		tagType    string
		tagPath    string
		wantPrefix []string
	}{
		{name: "primary", imageType: "Primary", tagType: "Primary", tagPath: posterPath, wantPrefix: []string{"tmdb/movies/1/poster/"}},
		{name: "backdrop", imageType: "Backdrop", tagType: "Backdrop", tagPath: backdropPath, wantPrefix: []string{"tmdb/movies/1/backdrop/"}},
		{name: "thumb", imageType: "Thumb", tagType: "Backdrop", tagPath: backdropPath, wantPrefix: []string{"tmdb/movies/1/backdrop/"}},
		{name: "logo", imageType: "Logo", tagType: "Logo", tagPath: logoPath, wantPrefix: []string{"tmdb/movies/1/logo/"}},
		{
			name:       "primary falls back to backdrop",
			item:       models.MediaItem{PosterPath: "-"},
			imageType:  "Primary",
			tagType:    "Primary",
			tagPath:    "-",
			wantPrefix: []string{"tmdb/movies/1/backdrop/"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			item := &models.MediaItem{
				ContentID:    contentID,
				PosterPath:   posterPath,
				BackdropPath: backdropPath,
				LogoPath:     logoPath,
				UpdatedAt:    updatedAt,
			}
			if tt.item.PosterPath != "" {
				item.PosterPath = tt.item.PosterPath
			}
			resolver := &countingImageResolver{}
			detailSvc := &catalog.DetailService{}
			detailSvc.SetImageResolver(resolver)
			h := &ImagesHandler{
				codec:     codec,
				images:    NewImageCache(time.Hour, time.Now),
				itemRepo:  fakeImageItemRepo{item: item},
				detailSvc: detailSvc,
				imageTags: signer,
			}
			tag := signer.Tag(imageTagSeed(contentID, tt.tagType, compatCardImageSize, tt.tagPath, "", updatedAt), tt.tagPath)

			req := httptest.NewRequest(http.MethodGet, "/Items/"+routeID+"/Images/"+tt.imageType+"?tag="+tag, nil)
			req = withImageRouteParams(req, routeID, tt.imageType)
			rec := httptest.NewRecorder()
			h.HandleItemImage(rec, req)

			if rec.Code != http.StatusFound {
				t.Fatalf("status = %d, body = %s; want 302", rec.Code, rec.Body.String())
			}
			if len(resolver.paths) != len(tt.wantPrefix) {
				t.Fatalf("presigned %d paths %v, want %d", len(resolver.paths), resolver.paths, len(tt.wantPrefix))
			}
			for i, prefix := range tt.wantPrefix {
				if !strings.HasPrefix(resolver.paths[i], prefix) {
					t.Fatalf("presign %d = %q, want prefix %q", i, resolver.paths[i], prefix)
				}
			}
		})
	}
}

// A season's backdrop on a cold node (no tag, nothing in the route cache) is
// the season's own when it has one and the series' otherwise, as season detail
// serves it.
func TestHandleItemImageSeasonBackdropPrefersTheSeasonsOwn(t *testing.T) {
	codec := NewResourceIDCodec()
	series := &models.MediaItem{ContentID: "series-1", Type: "series", BackdropPath: "tmdb/series/1/backdrop/original.ghi.webp"}
	routeID := codec.EncodeStringID(EncodedIDSeason, "season-2")

	tests := []struct {
		name           string
		seasonBackdrop string
		wantPrefix     string
	}{
		{name: "own backdrop", seasonBackdrop: "tmdb/series/1/season/2/backdrop/original.def.webp", wantPrefix: "tmdb/series/1/season/2/backdrop/"},
		{name: "no backdrop of its own", wantPrefix: "tmdb/series/1/backdrop/"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			season := &models.Season{ContentID: "season-2", SeriesID: "series-1", SeasonNumber: 2, BackdropPath: tt.seasonBackdrop}
			detailSvc := &catalog.DetailService{}
			detailSvc.SetImageResolver(&countingImageResolver{})
			h := &ImagesHandler{
				codec:      codec,
				images:     NewImageCache(time.Hour, time.Now),
				itemRepo:   fakeImageItemRepo{item: series},
				seasonRepo: &fakeSeasonByIDRepo{seasons: map[string]*models.Season{"season-2": season}},
				detailSvc:  detailSvc,
			}

			rec := requestItemImage(h, routeID, "Backdrop", "")
			if rec.Code != http.StatusFound {
				t.Fatalf("status = %d, body = %s; want 302", rec.Code, rec.Body.String())
			}
			if got := rec.Header().Get("Location"); !strings.HasPrefix(got, "https://cdn.example.test/"+tt.wantPrefix) {
				t.Fatalf("Location = %q, want the image under %q", got, tt.wantPrefix)
			}
		})
	}
}

// TestSearchHintImageTagResolvesThroughTagCache pins why the cache keeps its
// tag map when image tags are signed: /Search/Hints emits URL-derived tags,
// which only the tag map can answer for a sessionless image request. The
// short-lived S3 cases cover a direct-S3 deployment whose
// s3.metadata_presign_expiry is five minutes or less.
func TestSearchHintImageTagResolvesThroughTagCache(t *testing.T) {
	now := fixedNow()
	s3URL := func(lifetime time.Duration) string {
		return fmt.Sprintf("https://bucket.s3.example.test/posters/movie-1.jpg?X-Amz-Algorithm=AWS4-HMAC-SHA256&X-Amz-Date=%s&X-Amz-Expires=%d&X-Amz-Signature=sig",
			now.Format("20060102T150405Z"), int(lifetime.Seconds()))
	}
	tests := []struct {
		name      string
		posterURL string
	}{
		{name: "unsigned passthrough", posterURL: "https://cdn.example.test/poster.jpg"},
		{name: "s3 presign 60s", posterURL: s3URL(time.Minute)},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			codec := NewResourceIDCodec()
			contentID := "movie-1"
			cfg := &config.Config{Auth: config.AuthConfig{JWTSecret: "image-secret"}}
			cache := NewImageCache(time.Hour, func() time.Time { return now })
			items := &ItemsHandler{
				content: &recordingSearchContentService{result: &upstreamBrowseResponse{Items: []upstreamListItem{{
					ContentID:  contentID,
					Type:       "movie",
					Title:      "Movie",
					PosterURL:  tt.posterURL,
					PosterPath: "posters/movie-1.jpg",
				}}}},
				userData: &mockUserDataService{},
				codec:    codec,
				mapper:   newMapper(codec, cfg),
				images:   cache,
			}
			searchReq := httptest.NewRequest(http.MethodGet, "/Search/Hints?SearchTerm=movie", nil)
			searchReq = searchReq.WithContext(context.WithValue(searchReq.Context(), compatSessionKey, &Session{
				StreamAppUserID: 1,
				ProfileID:       "profile-1",
			}))
			searchRec := httptest.NewRecorder()
			items.HandleSearchHints(searchRec, searchReq)
			var hints searchHintResultDTO
			if err := json.Unmarshal(searchRec.Body.Bytes(), &hints); err != nil || len(hints.SearchHints) != 1 {
				t.Fatalf("search hints: status %d, body %s, err %v", searchRec.Code, searchRec.Body.String(), err)
			}
			hint := hints.SearchHints[0]
			if hint.PrimaryImageTag == "" {
				t.Fatal("search hint has no primary image tag")
			}

			h := &ImagesHandler{
				codec:     codec,
				images:    cache,
				itemRepo:  fakeImageItemRepo{item: &models.MediaItem{ContentID: contentID, PosterPath: "posters/movie-1.jpg"}},
				imageTags: newImageTagSigner(cfg.Auth.JWTSecret),
			}
			req := httptest.NewRequest(http.MethodGet, "/Items/"+hint.ItemID+"/Images/Primary?tag="+hint.PrimaryImageTag, nil)
			req = withImageRouteParams(req, hint.ItemID, "Primary")
			rec := httptest.NewRecorder()

			h.HandleItemImage(rec, req)

			assertImageRedirect(t, rec, tt.posterURL)
		})
	}
}

// TestHandleItemImageInfosListsAdvertisedArtwork covers the Roku details
// screen, which picks its poster from /Items/{id}/Images: every entry names an
// image type and tag the item's ImageTags already advertise.
func TestHandleItemImageInfosListsAdvertisedArtwork(t *testing.T) {
	codec := NewResourceIDCodec()
	h := &ItemsHandler{
		codec:    codec,
		mapper:   newMapper(codec, &config.Config{Auth: config.AuthConfig{JWTSecret: "image-secret"}}),
		images:   NewImageCache(time.Hour, time.Now),
		userData: &mockUserDataService{},
		content: &stubContentService{detail: &upstreamItemDetail{
			ContentID: "movie-1", Type: "movie", Title: "Movie",
			PosterURL: "https://cdn.example.test/poster.jpg", PosterPath: "metadb://poster/movie-1",
			BackdropURL: "https://cdn.example.test/backdrop.jpg", BackdropPath: "metadb://backdrop/movie-1",
			LogoURL: "https://cdn.example.test/logo.png", LogoPath: "metadb://logo/movie-1",
		}},
	}
	routeID := codec.EncodeStringID(EncodedIDItem, "movie-1")
	req := httptest.NewRequest(http.MethodGet, "/Items/"+routeID+"/Images", nil)
	routeCtx := chi.NewRouteContext()
	routeCtx.URLParams.Add("id", routeID)
	req = req.WithContext(context.WithValue(req.Context(), chi.RouteCtxKey, routeCtx))
	req = req.WithContext(context.WithValue(req.Context(), compatSessionKey, &Session{Token: "token"}))
	rec := httptest.NewRecorder()
	h.HandleItemImageInfos(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
	var infos []imageInfoDTO
	if err := json.Unmarshal(rec.Body.Bytes(), &infos); err != nil {
		t.Fatal(err)
	}
	item := h.mapper.itemFromDetail(*h.content.(*stubContentService).detail, false, nil)
	want := map[string]string{"Backdrop/0": item.BackdropImageTags[0], "Logo": item.ImageTags["Logo"], "Primary": item.ImageTags["Primary"]}
	got := map[string]string{}
	for _, info := range infos {
		key := info.ImageType
		if info.ImageIndex != nil {
			key += "/" + strconv.Itoa(*info.ImageIndex)
		}
		got[key] = info.ImageTag
	}
	if !maps.Equal(got, want) {
		t.Fatalf("image infos = %v, want %v", got, want)
	}

	// An id /Items/{id} cannot resolve answers the same way here.
	req = httptest.NewRequest(http.MethodGet, "/Items/not-an-id/Images", nil)
	routeCtx = chi.NewRouteContext()
	routeCtx.URLParams.Add("id", "not-an-id")
	req = req.WithContext(context.WithValue(req.Context(), chi.RouteCtxKey, routeCtx))
	req = req.WithContext(context.WithValue(req.Context(), compatSessionKey, &Session{Token: "token"}))
	rec = httptest.NewRecorder()
	h.HandleItemImageInfos(rec, req)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("unknown id status = %d, want 404", rec.Code)
	}
}

type failingImageFolderRepo struct{ err error }

func (r failingImageFolderRepo) GetPosterPath(context.Context, int) (string, error) { return "", r.err }

// A database failure reading a library poster returns a server error instead of
// looking like a missing library, even without a valid image tag.
func TestLibraryImagePosterLookupFailureIsServerError(t *testing.T) {
	codec := NewResourceIDCodec()
	routeID := codec.EncodeIntID(EncodedIDLibrary, 7)
	h := &ImagesHandler{
		codec:        codec,
		images:       NewImageCache(time.Hour, time.Now),
		folderRepo:   failingImageFolderRepo{err: errors.New("database unavailable")},
		posterSigner: fakeLibraryPosterPresigner{url: "https://example.test/poster.jpg"},
		imageTags:    newImageTagSigner("secret"),
	}
	req := httptest.NewRequest(http.MethodGet, "/Items/"+routeID+"/Images/Primary?tag=stale", nil)
	req = withImageRouteParams(req, routeID, "Primary")
	rec := httptest.NewRecorder()
	h.HandleItemImage(rec, req)
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d, want 500; body=%s", rec.Code, rec.Body.String())
	}
}
