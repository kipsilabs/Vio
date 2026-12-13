package abs

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

type fakeSearcher struct {
	providers []MetadataProviderInfo
	matches   map[string][]BookMatch
}

func (f fakeSearcher) BookProviders(context.Context) ([]MetadataProviderInfo, error) {
	return f.providers, nil
}

func (f fakeSearcher) SearchBooks(_ context.Context, slug, _, _ string) ([]BookMatch, error) {
	return f.matches[slug], nil
}

// The provider menu lists the configured providers; book search answers the
// found books and falls back to the first provider for an unknown one.
func TestMetadataSearchRoutes(t *testing.T) {
	t.Parallel()

	h := New(Dependencies{
		MediaStore: noopMediaStore{},
		MetadataSearcher: fakeSearcher{
			providers: []MetadataProviderInfo{{Slug: "audible", Name: "Audible"}, {Slug: "openlib", Name: "Open Library"}},
			matches: map[string][]BookMatch{
				"audible": {{Title: "Dune", PublishedYear: 1965, Author: "Frank Herbert", Cover: "https://c/1.jpg", Description: "Arid"}},
			},
		},
	})
	call := func(fn http.HandlerFunc, target string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, target, nil)
		req = req.WithContext(context.WithValue(req.Context(), ctxKey{}, ctxAuth{UserID: "1", ProfileID: "p1"}))
		rec := httptest.NewRecorder()
		fn(rec, req)
		return rec
	}

	rec := call(h.handleSearchProviders, "/api/search/providers")
	if rec.Code != http.StatusOK {
		t.Fatalf("providers status = %d", rec.Code)
	}
	var providers struct {
		Providers struct {
			Books       []providerOption `json:"books"`
			BooksCovers []providerOption `json:"booksCovers"`
		} `json:"providers"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &providers); err != nil {
		t.Fatal(err)
	}
	if len(providers.Providers.Books) != 2 || providers.Providers.Books[0].Value != "audible" ||
		len(providers.Providers.BooksCovers) != 4 || providers.Providers.BooksCovers[0].Value != "best" {
		t.Errorf("providers = %+v", providers.Providers)
	}

	rec = call(h.handleSearchBooks, "/api/search/books?title=Dune&provider=audible")
	if rec.Code != http.StatusOK {
		t.Fatalf("books status = %d", rec.Code)
	}
	var books []bookMatchJSON
	if err := json.Unmarshal(rec.Body.Bytes(), &books); err != nil {
		t.Fatal(err)
	}
	if len(books) != 1 || books[0].Title != "Dune" || books[0].PublishedYear == nil || *books[0].PublishedYear != "1965" ||
		books[0].Author == nil || *books[0].Author != "Frank Herbert" {
		t.Errorf("books = %+v", books)
	}

	// An unknown provider falls back to the first one.
	rec = call(h.handleSearchBooks, "/api/search/books?title=Dune&provider=google")
	if !json.Valid(rec.Body.Bytes()) || len(rec.Body.Bytes()) <= 3 {
		t.Errorf("fallback books = %q", rec.Body.String())
	}

	rec = call(h.handleSearchCovers, "/api/search/covers?title=Dune")
	var covers struct {
		Results []string `json:"results"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &covers); err != nil || len(covers.Results) != 1 || covers.Results[0] != "https://c/1.jpg" {
		t.Errorf("covers = %+v err = %v", covers, err)
	}
	if rec := call(h.handleSearchCovers, "/api/search/covers"); rec.Code != http.StatusBadRequest {
		t.Errorf("missing title status = %d, want 400", rec.Code)
	}

	rec = call(h.handleSearchAuthor, "/api/search/authors?q=frank")
	if rec.Code != http.StatusOK || rec.Body.String() != "null\n" {
		t.Errorf("author = %d %q", rec.Code, rec.Body.String())
	}
	rec = call(h.handleSearchChapters, "/api/search/chapters?asin=1234567890")
	if rec.Code != http.StatusOK || !json.Valid(rec.Body.Bytes()) {
		t.Errorf("chapters = %d %q", rec.Code, rec.Body.String())
	}
}
