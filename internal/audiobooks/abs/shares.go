package abs

import (
	"context"
	"errors"
	"time"
)

// ErrItemAlreadyShared: the book already has a share.
var ErrItemAlreadyShared = errors.New("item is already shared")

// ErrSlugInUse: another share already uses the slug.
var ErrSlugInUse = errors.New("share slug is already in use")

// ShareStore persists media item share links (abs_media_item_shares).
// An expired share is never returned: Audiobookshelf drops a share when it
// expires.
type ShareStore interface {
	// CreateShare inserts s. It returns ErrItemAlreadyShared when the book
	// has a share and ErrSlugInUse when the slug is taken.
	CreateShare(ctx context.Context, s MediaItemShare) error
	// GetShareBySlug returns ErrNotFound when no live share matches.
	GetShareBySlug(ctx context.Context, slug string) (MediaItemShare, error)
	// SharesForItems returns the live share of each of the books that has
	// one, keyed by content ID.
	SharesForItems(ctx context.Context, contentIDs []string) (map[string]MediaItemShare, error)
	// DeleteShare removes a share, reporting whether it existed.
	DeleteShare(ctx context.Context, id string) (bool, error)
}

// MediaItemShare mirrors an abs_media_item_shares row.
type MediaItemShare struct {
	ID            string
	Slug          string
	MediaItemID   string
	MediaItemType string
	// UserID and ProfileID are the administrator who shared the book.
	UserID         string
	ProfileID      string
	IsDownloadable bool
	ExpiresAt      *time.Time
	CreatedAt      time.Time
	UpdatedAt      time.Time
}

// absDate is a time as Sequelize serializes a DATE: ISO 8601 in UTC with
// milliseconds.
func absDate(t time.Time) string {
	return t.UTC().Format("2006-01-02T15:04:05.000Z")
}

// mediaItemShareJSON is MediaItemShare.toJSONForClient.
type mediaItemShareJSON struct {
	ID             string  `json:"id"`
	MediaItemID    string  `json:"mediaItemId"`
	MediaItemType  string  `json:"mediaItemType"`
	Slug           string  `json:"slug"`
	ExpiresAt      *string `json:"expiresAt"`
	CreatedAt      string  `json:"createdAt"`
	UpdatedAt      string  `json:"updatedAt"`
	IsDownloadable bool    `json:"isDownloadable"`
}

func mediaItemShareToJSON(s MediaItemShare) mediaItemShareJSON {
	out := mediaItemShareJSON{
		ID:             s.ID,
		MediaItemID:    s.MediaItemID,
		MediaItemType:  s.MediaItemType,
		Slug:           s.Slug,
		CreatedAt:      absDate(s.CreatedAt),
		UpdatedAt:      absDate(s.UpdatedAt),
		IsDownloadable: s.IsDownloadable,
	}
	if s.ExpiresAt != nil {
		e := absDate(*s.ExpiresAt)
		out.ExpiresAt = &e
	}
	return out
}
