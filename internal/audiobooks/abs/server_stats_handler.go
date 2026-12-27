package abs

import (
	"log/slog"
	"math"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/Silo-Server/silo-server/internal/models"
)

// ServerStatsTotals is the whole server's audiobook totals: live audio bytes,
// distinct books and audio files.
type ServerStatsTotals struct {
	TotalSize     int64
	NumItems      int64
	NumAudioFiles int64
}

// absKeyTotal is the response member holding the combined totals.
const absKeyTotal = "total"

// serverStatsSize is the per-media-type block of GET /stats/server.
type serverStatsSize struct {
	TotalSize     int64 `json:"totalSize"`
	NumItems      int64 `json:"numItems"`
	NumAudioFiles int64 `json:"numAudioFiles"`
}

// handleServerStats — GET /stats/server (admin)
// StatsController.getServerStats: the books, podcasts and combined totals. A
// book library has no podcasts, so that block and the total cover books alone.
func (h *Handler) handleServerStats(w http.ResponseWriter, r *http.Request) {
	if _, ok := h.requireAdmin(w, r, http.StatusForbidden); !ok {
		return
	}
	totals, err := h.deps.MediaStore.ServerStats(r.Context())
	if err != nil {
		slog.ErrorContext(r.Context(), "abs server stats failed", "component", "audiobooks", "err", err)
		http.Error(w, "stats unavailable", http.StatusInternalServerError)
		return
	}
	books := serverStatsSize(totals)
	writeJSON(w, http.StatusOK, map[string]any{
		"books":     books,
		"podcasts":  serverStatsSize{},
		absKeyTotal: books,
	})
}

// ServerYearStats is a year's raw report: listening in the window, the books
// and authors added in it, the totals of every book by the window's end, and
// the listening time of each book listened to.
type ServerYearStats struct {
	NumListeningSessions int
	TotalListeningTime   float64
	Listening            map[string]float64

	BooksAdded           int
	BooksAddedSize       int64
	BooksAddedDuration   float64
	BooksAddedWithCovers []string
	AuthorsAdded         int

	// The Total fields count every book added before the window's end.
	TotalBooks         int
	TotalBooksSize     int64
	TotalBooksDuration float64
}

// namedTime is one entry of the top-authors and top-narrators lists.
type namedTime struct {
	Name string  `json:"name"`
	Time float64 `json:"time"`
}

// genreTime is one entry of the top-genres list.
type genreTime struct {
	Genre string  `json:"genre"`
	Time  float64 `json:"time"`
}

// serverYearStatsBody is the admin year report's wire shape.
type serverYearStatsBody struct {
	NumListeningSessions    int         `json:"numListeningSessions"`
	NumBooksAdded           int         `json:"numBooksAdded"`
	NumAuthorsAdded         int         `json:"numAuthorsAdded"`
	TotalBooksAddedSize     int64       `json:"totalBooksAddedSize"`
	TotalBooksAddedDuration float64     `json:"totalBooksAddedDuration"`
	BooksAddedWithCovers    []string    `json:"booksAddedWithCovers"`
	TotalBooksSize          int64       `json:"totalBooksSize"`
	TotalBooksDuration      float64     `json:"totalBooksDuration"`
	TotalListeningTime      float64     `json:"totalListeningTime"`
	NumBooks                int         `json:"numBooks"`
	TopAuthors              []namedTime `json:"topAuthors"`
	TopNarrators            []namedTime `json:"topNarrators"`
	TopGenres               []genreTime `json:"topGenres"`
}

// handleServerYearStats — GET /stats/year/{year} (admin)
// StatsController.getAdminStatsForYear: listening on the whole server in the
// year, the books and authors added in it, the totals of every book by the
// year's end, and the most-listened authors, narrators and genres. A year
// outside 2000-9999 is 400.
func (h *Handler) handleServerYearStats(w http.ResponseWriter, r *http.Request) {
	if _, ok := h.requireAdmin(w, r, http.StatusForbidden); !ok {
		return
	}
	year, err := strconv.Atoi(chi.URLParam(r, "year"))
	if err != nil || year < 2000 || year > 9999 {
		http.Error(w, "Invalid year", http.StatusBadRequest)
		return
	}
	from := time.Date(year, time.January, 1, 0, 0, 0, 0, time.UTC)
	st, err := h.deps.MediaStore.ServerYearStats(r.Context(), from, from.AddDate(1, 0, 0))
	if err != nil {
		slog.ErrorContext(r.Context(), "abs year stats failed", "component", "audiobooks", "err", err, "year", year)
		http.Error(w, "stats unavailable", http.StatusInternalServerError)
		return
	}
	out := serverYearStatsBody{
		NumListeningSessions:    st.NumListeningSessions,
		NumBooksAdded:           st.BooksAdded,
		NumAuthorsAdded:         st.AuthorsAdded,
		TotalBooksAddedSize:     st.BooksAddedSize,
		TotalBooksAddedDuration: math.Round(st.BooksAddedDuration),
		BooksAddedWithCovers:    st.BooksAddedWithCovers,
		TotalBooksSize:          st.TotalBooksSize,
		TotalBooksDuration:      st.TotalBooksDuration,
		TotalListeningTime:      st.TotalListeningTime,
		NumBooks:                st.TotalBooks,
		TopAuthors:              []namedTime{},
		TopNarrators:            []namedTime{},
		TopGenres:               []genreTime{},
	}
	if out.BooksAddedWithCovers == nil {
		out.BooksAddedWithCovers = []string{}
	}
	// Most listened books first, so a tie between names goes to the book heard
	// the longest, deterministically.
	ids := make([]string, 0, len(st.Listening))
	for id := range st.Listening {
		ids = append(ids, id)
	}
	sort.Slice(ids, func(i, j int) bool {
		if st.Listening[ids[i]] != st.Listening[ids[j]] {
			return st.Listening[ids[i]] > st.Listening[ids[j]]
		}
		return ids[i] < ids[j]
	})
	var items map[string]*models.MediaItem
	if len(ids) > 0 {
		items, err = h.deps.MediaStore.GetAudiobooksByIDs(r.Context(), ids, emptyAccessFilter())
		if err != nil {
			slog.WarnContext(r.Context(), "abs year stats: hydrate items failed", "component", "audiobooks", "err", err)
			items = nil
		}
	}
	authors, narrators, genres := newYearTally(), newYearTally(), newYearTally()
	for _, id := range ids {
		item := items[id]
		if item == nil {
			continue
		}
		listened := st.Listening[id]
		for _, p := range item.People {
			switch p.Kind {
			case models.PersonKindAuthor:
				authors.add(p.Name, listened)
			case models.PersonKindNarrator:
				narrators.add(p.Name, listened)
			}
		}
		for _, g := range item.Genres {
			if lower := strings.ToLower(g); g != "" && !strings.Contains(lower, "audiobook") && !strings.Contains(lower, "audio book") {
				genres.add(g, listened)
			}
		}
	}
	for _, e := range authors.top(3) {
		out.TopAuthors = append(out.TopAuthors, namedTime{Name: e.Name, Time: math.Round(e.Time)})
	}
	for _, e := range narrators.top(3) {
		out.TopNarrators = append(out.TopNarrators, namedTime{Name: e.Name, Time: math.Round(e.Time)})
	}
	for _, e := range genres.top(3) {
		out.TopGenres = append(out.TopGenres, genreTime{Genre: e.Name, Time: math.Round(e.Time)})
	}
	writeJSON(w, http.StatusOK, out)
}

// yearTallyEntry is one accumulated name.
type yearTallyEntry struct {
	Name string
	Time float64
}

// yearTally sums listening time per name, keeping first-seen order for ties.
type yearTally struct {
	order []string
	time  map[string]float64
}

func newYearTally() *yearTally {
	return &yearTally{time: map[string]float64{}}
}

func (t *yearTally) add(name string, seconds float64) {
	if _, ok := t.time[name]; !ok {
		t.order = append(t.order, name)
	}
	t.time[name] += seconds
}

// top returns the n names with the most time, ties in first-seen order.
func (t *yearTally) top(n int) []yearTallyEntry {
	out := make([]yearTallyEntry, 0, len(t.order))
	for _, name := range t.order {
		out = append(out, yearTallyEntry{Name: name, Time: t.time[name]})
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Time > out[j].Time })
	if len(out) > n {
		out = out[:n]
	}
	return out
}
