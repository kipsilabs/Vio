package metadata

import "errors"

// ErrAmbiguousSeriesMatch means a choice neither confirms the shared item
// nor identifies a provider claim the selected library can take.
var ErrAmbiguousSeriesMatch = errors.New("cannot separate this provider choice from the shared series")

// SeriesMatchTarget describes a verified choice that needs a separate series.
// A provider without a canonical anchor uses an existing owner or a local ID.
type SeriesMatchTarget struct {
	ContentID string
	Provider  string
	Title     string
	Year      int
	Existing  bool
	// RelatedIDs holds only additional IDs confirmed by this provider
	// that still belong to the source from a previous Identify.
	RelatedIDs  map[string]string
	VerifiedIDs map[string]string
}
