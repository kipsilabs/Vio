package mdblist

// AccountList is a list of the account that owns the API key: one of its own,
// private ones included, or one it liked. A movie list and a show list that
// share a name and slug ("twins") share a URL, so they are one entry.
//
// The fork's MDBList client reads lists by user and slug; this type is the
// shape the watch-sync layer reports to the personal-collection code, which is
// why it lives here rather than in that package.
type AccountList struct {
	Name string
	// URL is the list's mdblist.com page, what a synced collection stores.
	URL string
	// MediaTypes holds "movie", "show", or both.
	MediaTypes []string
	Items      int
	Private    bool
	Dynamic    bool
	// Owned is false for a list the account liked.
	Owned bool
}
