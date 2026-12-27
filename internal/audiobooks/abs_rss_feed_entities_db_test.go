package audiobooks

import (
	"context"
	"fmt"
	"os"
	"strconv"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/Silo-Server/silo-server/internal/audiobooks/abs"
)

// TestABSRSSFeedEntityScopeDB covers the feed rows' entity scope: an item feed
// keeps its book and gets the libraryItem defaults, a collection feed keeps the
// collection and its owner, and both read back whole.
func TestABSRSSFeedEntityScopeDB(t *testing.T) {
	dsn := os.Getenv("SILO_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("SILO_TEST_DATABASE_URL is not set")
	}
	ctx := t.Context()
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatalf("connect test database: %v", err)
	}
	t.Cleanup(pool.Close)

	suffix := time.Now().UnixNano()
	name := fmt.Sprintf("abs-feed-%d", suffix)
	book := name + "-book"
	var userID int
	if err := pool.QueryRow(ctx, `INSERT INTO users (username, role) VALUES ($1, 'user') RETURNING id`, name).Scan(&userID); err != nil {
		t.Fatalf("seed user: %v", err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO media_items (content_id, type, title, status) VALUES ($1, 'audiobook', 'Book', 'local')`, book); err != nil {
		t.Fatalf("seed book: %v", err)
	}
	collectionID := name + "-c1"
	if _, err := pool.Exec(ctx, `INSERT INTO user_personal_collections (id, user_id, profile_id, name) VALUES ($1, $2, $3, 'Mine')`,
		collectionID, userID, "00000000-0000-0000-0000-000000000001"); err != nil {
		t.Fatalf("seed collection: %v", err)
	}
	t.Cleanup(func() {
		ctx := context.Background()
		_, _ = pool.Exec(ctx, `DELETE FROM abs_rss_feeds WHERE user_id = $1`, userID)
		_, _ = pool.Exec(ctx, `DELETE FROM user_personal_collections WHERE id = $1`, collectionID)
		_, _ = pool.Exec(ctx, `DELETE FROM media_items WHERE content_id = $1`, book)
		_, _ = pool.Exec(ctx, `DELETE FROM users WHERE id = $1`, userID)
	})

	store := &ABSRSSFeedStore{Pool: pool}
	uid := strconv.Itoa(userID)

	itemFeed := abs.RSSFeed{ID: name + "-item", UserID: uid, LibraryItemID: book, Slug: name + "-item", CreatedAt: time.Now()}
	if err := store.CreateFeed(ctx, itemFeed); err != nil {
		t.Fatalf("CreateFeed item: %v", err)
	}
	item, err := store.GetFeed(ctx, itemFeed.ID)
	if err != nil || item.LibraryItemID != book || item.EntityType != abs.FeedEntityLibraryItem || item.EntityID != book {
		t.Fatalf("item feed = %+v err = %v", item, err)
	}

	collectionFeed := abs.RSSFeed{
		ID: name + "-col", UserID: uid, EntityType: abs.FeedEntityCollection, EntityID: collectionID,
		CollectionID: collectionID, CollectionUserID: uid, Title: "My Collection",
		Slug: name + "-col", CreatedAt: time.Now(),
	}
	if err := store.CreateFeed(ctx, collectionFeed); err != nil {
		t.Fatalf("CreateFeed collection: %v", err)
	}
	stored, err := store.GetFeedBySlug(ctx, collectionFeed.Slug)
	if err != nil || stored.EntityType != abs.FeedEntityCollection || stored.CollectionID != collectionID ||
		stored.CollectionUserID != uid || stored.Title != "My Collection" || stored.LibraryItemID != "" {
		t.Fatalf("collection feed = %+v err = %v", stored, err)
	}
	if _, err := pool.Exec(ctx, `DELETE FROM abs_rss_feeds WHERE id = $1`, collectionFeed.ID); err != nil {
		t.Fatalf("delete: %v", err)
	}
}
