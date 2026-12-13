package abs

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"

	"github.com/go-chi/chi/v5"

	"github.com/Silo-Server/silo-server/internal/logredact"
)

// MetadataSearcher looks books up with Silo's audiobook metadata providers,
// the plugins Silo matches audiobooks with.
type MetadataSearcher interface {
	// BookProviders lists the providers, highest priority first.
	BookProviders(ctx context.Context) ([]MetadataProviderInfo, error)
	// SearchBooks asks the provider with slug for books matching title and
	// author.
	SearchBooks(ctx context.Context, slug, title, author string) ([]BookMatch, error)
}

// MetadataProviderInfo names one metadata provider.
type MetadataProviderInfo struct {
	Slug string
	Name string
}

// BookMatch is one book a provider found.
type BookMatch struct {
	Title         string
	Author        string
	PublishedYear int
	Description   string
	Cover         string
	ISBN          string
	ASIN          string
}

// The search routes follow Audiobookshelf's SearchController with Silo's
// providers in place of Audiobookshelf's built-in ones: a provider's value is
// its Silo slug. A provider name Silo does not have (Audiobookshelf's default
// "google", say) searches with Silo's first provider, as Audiobookshelf falls
// back to Google Books. Silo has no podcast directory, author lookup, or
// chapter source, so those searches find nothing, answered as Audiobookshelf
// answers when its sources find nothing.

// bookProviders lists Silo's audiobook providers; a failed read is logged and
// lists none.
func (h *Handler) bookProviders(ctx context.Context) []MetadataProviderInfo {
	if h.deps.MetadataSearcher == nil {
		return nil
	}
	providers, err := h.deps.MetadataSearcher.BookProviders(ctx)
	if err != nil {
		slog.WarnContext(ctx, "abs metadata providers unavailable", "component", "audiobooks", "err", err)
		return nil
	}
	return providers
}

const (
	absKeyBooks   = "books"
	absKeyResults = "results"
)

type providerOption struct {
	Value string `json:"value"`
	Text  string `json:"text"`
}

// handleSearchProviders — GET /search/providers: the provider picker's
// options for books and covers. Silo has no podcast directory.
func (h *Handler) handleSearchProviders(w http.ResponseWriter, r *http.Request) {
	books := []providerOption{}
	for _, p := range h.bookProviders(r.Context()) {
		books = append(books, providerOption{Value: p.Slug, Text: p.Name})
	}
	covers := append([]providerOption{{Value: "best", Text: "Best"}}, books...)
	covers = append(covers, providerOption{Value: "all", Text: "All"})
	writeJSON(w, http.StatusOK, map[string]any{"providers": map[string]any{
		absKeyBooks:   books,
		"booksCovers": covers,
		"podcasts":    []providerOption{},
	}})
}

// searchProviders resolves a provider value to the slugs to search: every
// provider for "best" and "all", the named one when Silo has it, else the
// first.
func searchProviders(providers []MetadataProviderInfo, value string) []string {
	if len(providers) == 0 {
		return nil
	}
	if value == "best" || value == "all" {
		out := make([]string, len(providers))
		for i, p := range providers {
			out[i] = p.Slug
		}
		return out
	}
	for _, p := range providers {
		if p.Slug == value {
			return []string{p.Slug}
		}
	}
	return []string{providers[0].Slug}
}

// searchBooks runs a book search on the given providers in order. A provider
// that fails is logged and skipped, as Audiobookshelf's providers answer an
// empty list on error.
func (h *Handler) searchBooks(ctx context.Context, slugs []string, title, author string) []BookMatch {
	var out []BookMatch
	for _, slug := range slugs {
		found, err := h.deps.MetadataSearcher.SearchBooks(ctx, slug, title, author)
		if err != nil {
			slog.WarnContext(ctx, "abs metadata search failed", "component", "audiobooks", "provider", slug, "err", logredact.SanitizeURLError(err))
			continue
		}
		out = append(out, found...)
	}
	return out
}

// bookMatchJSON is a book search result in the shape Audiobookshelf's
// providers share; values a Silo provider does not report are null.
type bookMatchJSON struct {
	Title         string   `json:"title"`
	Subtitle      *string  `json:"subtitle"`
	Author        *string  `json:"author"`
	Narrator      *string  `json:"narrator"`
	Publisher     *string  `json:"publisher"`
	PublishedYear *string  `json:"publishedYear"`
	Description   *string  `json:"description"`
	Cover         *string  `json:"cover"`
	Genres        []string `json:"genres"`
	ISBN          *string  `json:"isbn"`
	ASIN          *string  `json:"asin"`
}

func bookMatchToJSON(m BookMatch) bookMatchJSON {
	out := bookMatchJSON{
		Title:       m.Title,
		Author:      optString(m.Author),
		Description: optString(m.Description),
		Cover:       optString(m.Cover),
		ISBN:        optString(m.ISBN),
		ASIN:        optString(m.ASIN),
	}
	if m.PublishedYear > 0 {
		y := strconv.Itoa(m.PublishedYear)
		out.PublishedYear = &y
	}
	return out
}

// handleSearchBooks — GET /search/books?title=&author=&provider=&id=.
func (h *Handler) handleSearchBooks(w http.ResponseWriter, r *http.Request) {
	provider := r.URL.Query().Get("provider")
	title := r.URL.Query().Get("title")
	author := r.URL.Query().Get("author")
	out := []bookMatchJSON{}
	if title != "" {
		slugs := searchProviders(h.bookProviders(r.Context()), provider)
		for _, m := range h.searchBooks(r.Context(), slugs, title, author) {
			out = append(out, bookMatchToJSON(m))
		}
	}
	writeJSON(w, http.StatusOK, out)
}

// handleSearchCovers — GET /search/covers?title=&author=&provider=:
// {results: [cover URLs]}, each once.
func (h *Handler) handleSearchCovers(w http.ResponseWriter, r *http.Request) {
	title := r.URL.Query().Get("title")
	if title == "" {
		http.Error(w, "Query parameter \"title\" is required", http.StatusBadRequest)
		return
	}
	author := r.URL.Query().Get("author")
	provider := r.URL.Query().Get("provider")
	results := []string{}
	if r.URL.Query().Get("podcast") != "1" {
		seen := map[string]bool{}
		for _, m := range h.searchBooks(r.Context(), searchProviders(h.bookProviders(r.Context()), provider), title, author) {
			if m.Cover != "" && !seen[m.Cover] {
				seen[m.Cover] = true
				results = append(results, m.Cover)
			}
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{absKeyResults: results})
}

// handleSearchAuthor — GET /search/authors?q=: the author a lookup finds, or
// null. Silo has no author lookup by name.
func (h *Handler) handleSearchAuthor(w http.ResponseWriter, r *http.Request) {
	if r.URL.Query().Get("q") == "" {
		http.Error(w, "Query parameter \"q\" is required", http.StatusBadRequest)
		return
	}
	writeJSON(w, http.StatusOK, nil)
}

var asinPattern = regexp.MustCompile(`^[A-Z0-9]{10}$`)

// handleSearchChapters — GET /search/chapters?asin=&region=. Errors are
// answered 200 with an error body, as Audiobookshelf does; Silo has no
// chapter source, so a valid ASIN finds no chapters.
func (h *Handler) handleSearchChapters(w http.ResponseWriter, r *http.Request) {
	type chapterError struct {
		Error     string `json:"error"`
		StringKey string `json:"stringKey"`
	}
	invalidASIN := chapterError{"Invalid ASIN", "MessageInvalidAsin"}
	asin := r.URL.Query().Get("asin")
	switch {
	case asin == "":
		writeJSON(w, http.StatusOK, invalidASIN)
	case !asinPattern.MatchString(strings.ToUpper(asin)):
		writeJSON(w, http.StatusOK, invalidASIN)
	default:
		writeJSON(w, http.StatusOK, chapterError{"Chapters not found", "MessageChaptersNotFound"})
	}
}

// mountSearchRoutes registers the metadata search menu and lookups under
// prefix.
func (h *Handler) mountSearchRoutes(r chi.Router, prefix string) {
	r.Get(prefix+"/search/providers", h.handleSearchProviders)
	r.Get(prefix+"/search/books", h.handleSearchBooks)
	r.Get(prefix+"/search/covers", h.handleSearchCovers)
	r.Get(prefix+"/search/authors", h.handleSearchAuthor)
	r.Get(prefix+"/search/chapters", h.handleSearchChapters)
}

// customProviderJSON is a provider in Audiobookshelf's
// CustomMetadataProvider toClientJson shape.
type customProviderJSON struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	MediaType string `json:"mediaType"`
	Slug      string `json:"slug"`
}

// handleListCustomProviders — GET /custom-metadata-providers (admin)
// Silo's metadata providers are plugins, so the list shows them read-only:
// adding or removing a provider is installing or removing a plugin.
func (h *Handler) handleListCustomProviders(w http.ResponseWriter, r *http.Request) {
	if _, ok := h.requireAdmin(w, r, http.StatusForbidden); !ok {
		return
	}
	out := make([]customProviderJSON, 0)
	for _, p := range h.bookProviders(r.Context()) {
		out = append(out, customProviderJSON{ID: p.Slug, Name: p.Name, MediaType: LibraryMediaType, Slug: p.Slug})
	}
	writeJSON(w, http.StatusOK, map[string]any{"providers": out})
}

// handleCreateCustomProvider — POST /custom-metadata-providers (admin)
// The body is validated, then refused: Silo has no HTTP metadata endpoints to
// register.
func (h *Handler) handleCreateCustomProvider(w http.ResponseWriter, r *http.Request) {
	if _, ok := h.requireAdmin(w, r, http.StatusForbidden); !ok {
		return
	}
	var body struct {
		Name      any `json:"name"`
		URL       any `json:"url"`
		MediaType any `json:"mediaType"`
	}
	_ = json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&body)
	name, _ := body.Name.(string)
	rawURL, _ := body.URL.(string)
	mediaType, _ := body.MediaType.(string)
	if strings.TrimSpace(name) == "" || strings.TrimSpace(mediaType) == "" || strings.TrimSpace(rawURL) == "" {
		http.Error(w, "Invalid request body", http.StatusBadRequest)
		return
	}
	parsed, err := url.Parse(rawURL)
	if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Host == "" {
		http.Error(w, "Invalid url", http.StatusBadRequest)
		return
	}
	http.Error(w, "forbidden", http.StatusForbidden)
}

// handleDeleteCustomProvider — DELETE /custom-metadata-providers/{id} (admin)
// 403 for one of Silo's providers, 404 for an unknown one.
func (h *Handler) handleDeleteCustomProvider(w http.ResponseWriter, r *http.Request) {
	if _, ok := h.requireAdmin(w, r, http.StatusForbidden); !ok {
		return
	}
	id := chi.URLParam(r, "id")
	for _, p := range h.bookProviders(r.Context()) {
		if p.Slug == id {
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
	}
	http.Error(w, "provider not found", http.StatusNotFound)
}
