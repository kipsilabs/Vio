package scanner

import (
	"context"

	"github.com/Silo-Server/silo-server/internal/catalog"
	"github.com/Silo-Server/silo-server/internal/models"
)

// ListDetailFilesByContentIDs returns media files grouped by content ID with
// the fields proj skips removed, for batched item details.
//
// The fork scanner reads full rows and strips the projected-out fields in
// memory rather than narrowing the SELECT list: the fork row scanner scans
// the fixed fileColumns list, and a second narrowed scan would duplicate it.
// The observable contract matches upstream's narrowed read, including the
// chapters presence distinction probe repair relies on: a file whose
// chapters were probed (even to an empty list) keeps a non-nil Chapters,
// while SQL NULL and JSONB null stay nil so they still need a repair. Only
// the wire saving is forgone.
func (r *FileRepository) ListDetailFilesByContentIDs(ctx context.Context, contentIDs []string, proj catalog.DetailFileProjection) (map[string][]*models.MediaFile, error) {
	grouped, err := r.ListByContentIDs(ctx, contentIDs)
	if err != nil {
		return nil, err
	}
	for _, files := range grouped {
		for _, f := range files {
			applyDetailFileProjection(f, proj)
		}
	}
	return grouped, nil
}

func applyDetailFileProjection(f *models.MediaFile, proj catalog.DetailFileProjection) {
	if proj.SkipChapters && f.Chapters != nil {
		// Keep the probed marker: an empty non-nil list reads as "probed,
		// no chapters" to probe repair, exactly like upstream's
		// has-chapters presence column.
		f.Chapters = []models.MediaChapter{}
	}
	if proj.SkipMarkers {
		f.IntroStart, f.IntroEnd = nil, nil
		f.CreditsStart, f.CreditsEnd = nil, nil
		f.RecapStart, f.RecapEnd = nil, nil
		f.PreviewStart, f.PreviewEnd = nil, nil
		f.MarkerSegments = nil
		f.MarkersSource, f.MarkersConfidence = nil, nil
		f.IntroMarkersSource, f.IntroMarkersProvider = nil, nil
		f.IntroMarkersConfidence, f.IntroMarkersAlgorithm = nil, nil
		f.IntroMarkersDetectedAt = nil
		f.CreditsMarkersSource, f.CreditsMarkersProvider = nil, nil
		f.CreditsMarkersConfidence, f.CreditsMarkersAlgorithm = nil, nil
		f.CreditsMarkersDetectedAt = nil
		f.RecapMarkersSource, f.RecapMarkersProvider = nil, nil
		f.RecapMarkersConfidence, f.RecapMarkersAlgorithm = nil, nil
		f.RecapMarkersDetectedAt = nil
		f.PreviewMarkersSource, f.PreviewMarkersProvider = nil, nil
		f.PreviewMarkersConfidence, f.PreviewMarkersAlgorithm = nil, nil
		f.PreviewMarkersDetectedAt = nil
	}
	if proj.SkipMarkerThumbnails {
		f.MarkerThumbnails = nil
	}
}
