package abs

import (
	"context"
	"time"
)

// RSSFeedStore is the storage contract for the abs_rss_feeds table.
type RSSFeedStore interface {
	ListUserFeeds(ctx context.Context, userID, profileID string) ([]RSSFeed, error)
	GetFeed(ctx context.Context, id string) (RSSFeed, error)
	GetFeedBySlug(ctx context.Context, slug string) (RSSFeed, error)
	CreateFeed(ctx context.Context, f RSSFeed) error
	CloseFeed(ctx context.Context, id string) error
}

// RSSFeed mirrors an abs_rss_feeds row.
type RSSFeed struct {
	ID        string
	UserID    string
	ProfileID string
	// LibraryItemID names the book of a libraryItem feed; EntityType,
	// EntityID and the collection fields name what a collection or series
	// feed publishes.
	LibraryItemID string
	EntityType    string
	EntityID      string
	CollectionID  string
	// CollectionUserID is the account that owns a shared collection feed,
	// when the feed publishes another account's public collection.
	CollectionUserID string
	Title            string
	Slug             string
	Minified         bool
	CreatedAt        time.Time
	ClosedAt         *time.Time
}

// RSS feed entity types, the abs_rss_feeds.entity_type values.
const (
	FeedEntityLibraryItem = "libraryItem"
	FeedEntityCollection  = "collection"
	FeedEntitySeries      = "series"
)

// rssFeedToABS shapes a feed in the ABS wire format. `url` is built
// from the supplied base URL + slug.
func rssFeedToABS(f RSSFeed, baseURL string) map[string]any {
	url := baseURL + "/feed/" + f.Slug + ".xml"
	return map[string]any{
		"id":            f.ID,
		"userId":        f.UserID,
		"libraryItemId": f.LibraryItemID,
		"slug":          f.Slug,
		"minified":      f.Minified,
		"createdAt":     f.CreatedAt.UnixMilli(),
		"url":           url,
	}
}
