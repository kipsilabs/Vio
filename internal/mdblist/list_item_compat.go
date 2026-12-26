package mdblist

// ListItem is one movie or show in an authenticated list-items page. The
// authenticated API uses different field names than the public /json feed
// (tvdb_id / release_date), so the catalog maps these separately.
type ListItem struct {
	TMDBID      int
	TVDBID      *int
	IMDbID      string
	MediaType   string
	Title       string
	ReleaseYear int
	ReleaseDate string
	Rank        int
}
