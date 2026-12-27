package jellycompat

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/Silo-Server/silo-server/internal/config"
)

// genresContentService serves a catalog with one visible title for each genre
// and studio; its other methods come from countingContentService.
type genresContentService struct {
	countingContentService
	genres, studios []string
}

func (s *genresContentService) ListItemFilters(context.Context, *Session, url.Values) (*upstreamItemFiltersResponse, error) {
	return &upstreamItemFiltersResponse{Genres: s.genres, Studios: s.studios}, nil
}

func (s *genresContentService) BrowseItems(_ context.Context, _ *Session, params url.Values) (*upstreamBrowseResponse, error) {
	total := 0
	for _, name := range splitNonemptyGenres(params.Get("genres")) {
		if slices.Contains(s.genres, name) {
			total++
		}
	}
	for _, name := range splitNonemptyGenres(params.Get("studios")) {
		if slices.Contains(s.studios, name) {
			total++
		}
	}
	return &upstreamBrowseResponse{Total: total}, nil
}

// Jellyfin Web opens a genre or studio page by requesting that genre or studio
// as an item, reads its Type to choose GenreIds or StudioIds, and never leaves
// its loading spinner when the request fails. A name only other viewers can see
// must read as unknown.
func TestGenreAndStudioIDsOpenAsItems(t *testing.T) {
	cfg, err := config.LoadFromDB(map[string]string{})
	if err != nil {
		t.Fatalf("LoadFromDB: %v", err)
	}
	const token = "genre-test-token"
	userID := PseudoUserID(1, "p1")
	sessions := NewSessionStore(time.Hour, time.Now)
	if err := sessions.Put(Session{Token: token, StreamAppUserID: 1, ProfileID: "p1", PseudoUserID: userID}); err != nil {
		t.Fatalf("seed session: %v", err)
	}
	codec := NewResourceIDCodec()
	router := NewRouter(Dependencies{Config: cfg, SessionStore: sessions, IDCodec: codec, ContentService: &genresContentService{
		genres: []string{"Science Fiction"}, studios: []string{"Studio Ghibli", "007"},
	}})
	get := func(t *testing.T, path string, wantStatus int, into any) {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet, path, nil)
		req.Header.Set("X-Emby-Token", token)
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		if rec.Code != wantStatus {
			t.Fatalf("GET %s = %d, want %d; body=%s", path, rec.Code, wantStatus, rec.Body.String())
		}
		if err := json.Unmarshal(rec.Body.Bytes(), into); err != nil {
			t.Fatalf("GET %s: %v", path, err)
		}
	}
	itemPath := "/Users/" + userID.String() + "/Items/"
	for _, tc := range []struct {
		list, wantType string
		kind           EncodedIDType
		wantNames      []string
	}{
		{"/Genres", "Genre", EncodedIDGenre, []string{"Science Fiction"}},
		{"/Studios", "Studio", EncodedIDStudio, []string{"Studio Ghibli", "007"}},
	} {
		t.Run(tc.wantType, func(t *testing.T) {
			var list queryResultDTO
			get(t, tc.list, http.StatusOK, &list)
			if len(list.Items) != len(tc.wantNames) {
				t.Fatalf("GET %s returned %d items, want %d", tc.list, len(list.Items), len(tc.wantNames))
			}
			for i, listed := range list.Items {
				var item baseItemDTO
				get(t, itemPath+listed.ID, http.StatusOK, &item)
				if item.ID != listed.ID || item.Type != tc.wantType || item.Name != tc.wantNames[i] || item.ServerID != listed.ServerID {
					t.Errorf("item = %q %q %q on server %q, want %q %q %q on %q", item.ID, item.Type, item.Name, item.ServerID, listed.ID, tc.wantType, tc.wantNames[i], listed.ServerID)
				}
			}
			// Encoding registers the name, as another viewer's list would. The
			// browse splits names on "|", so the second one must not pass as
			// the visible name it contains.
			for _, name := range []string{"Hidden", "Hidden|" + tc.wantNames[0]} {
				var hidden map[string]any
				get(t, itemPath+codec.EncodeStringID(tc.kind, name), http.StatusNotFound, &hidden)
			}
		})
	}
}

func TestHandleGenreByName(t *testing.T) {
	codec := NewResourceIDCodec()
	h := &ItemsHandler{
		content:  &genresContentService{genres: []string{"Action", "Science Fiction"}},
		userData: &mockUserDataService{},
		codec:    codec,
		mapper:   newMapper(codec, &config.Config{}),
		images:   NewImageCache(time.Hour, time.Now),
	}

	router := chi.NewRouter()
	router.Get("/Genres/{name}", h.HandleGenreByName)

	req := httptest.NewRequest("GET", "/Genres/"+url.PathEscape("science fiction"), nil)
	req = req.WithContext(context.WithValue(req.Context(), compatSessionKey, &Session{StreamAppUserID: 1, ProfileID: "p1"}))
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	if rec.Code != 200 {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	var dto baseItemDTO
	if err := json.Unmarshal(rec.Body.Bytes(), &dto); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if dto.Type != "Genre" || dto.Name != "Science Fiction" {
		t.Fatalf("expected canonical genre DTO, got %+v", dto)
	}
	if dto.ID != codec.EncodeStringID(EncodedIDGenre, "Science Fiction") {
		t.Fatalf("genre ID does not round-trip: %q", dto.ID)
	}

	req = httptest.NewRequest("GET", "/Genres/Nope", nil)
	req = req.WithContext(context.WithValue(req.Context(), compatSessionKey, &Session{StreamAppUserID: 1, ProfileID: "p1"}))
	rec = httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	if rec.Code != 404 {
		t.Fatalf("expected 404 for unknown genre, got %d", rec.Code)
	}
}

// Jellyfin returns every genre when Limit is absent and none for Limit=0; the
// default page size of 24 is for item browsing.
func TestHandleGenresListsAllWithoutLimit(t *testing.T) {
	genres := make([]string, 30)
	for i := range genres {
		genres[i] = fmt.Sprintf("Genre %02d", i)
	}
	h := &ItemsHandler{content: &genresContentService{genres: genres}, codec: NewResourceIDCodec(), mapper: &mapper{serverID: "genre-server"}}
	for _, tc := range []struct {
		query     string
		wantItems int
		wantTotal int
		wantFirst string
	}{
		{"", 30, 30, "Genre 00"},
		{"?searchTerm=genre+1", 10, 10, "Genre 10"},
		{"?StartIndex=2&Limit=5", 5, 30, "Genre 02"},
		{"?Limit=0", 0, 30, ""},
	} {
		req := httptest.NewRequest("GET", "/Genres"+tc.query, nil)
		req = req.WithContext(context.WithValue(req.Context(), compatSessionKey, &Session{StreamAppUserID: 1, ProfileID: "p1"}))
		rec := httptest.NewRecorder()
		h.HandleGenres(rec, req)
		var result queryResultDTO
		if err := json.Unmarshal(rec.Body.Bytes(), &result); err != nil {
			t.Fatalf("%q: %v: %s", tc.query, err, rec.Body.String())
		}
		first := ""
		if len(result.Items) > 0 {
			first = result.Items[0].Name
		}
		if len(result.Items) != tc.wantItems || result.TotalRecordCount != tc.wantTotal || first != tc.wantFirst {
			t.Errorf("%q: items=%d total=%d first=%q, want %d, %d and %q", tc.query, len(result.Items), result.TotalRecordCount, first, tc.wantItems, tc.wantTotal, tc.wantFirst)
		}
		for _, item := range result.Items {
			if item.ServerID != h.mapper.serverID {
				t.Fatalf("%q: %s ServerId = %q, want %q", tc.query, item.Name, item.ServerID, h.mapper.serverID)
			}
		}
	}
}
