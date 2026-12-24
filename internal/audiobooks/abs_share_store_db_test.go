package audiobooks

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strconv"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/Silo-Server/silo-server/internal/audiobooks/abs"
)

// TestABSShareStoreDB covers share creation and its unique constraints, the
// live-share lookup by slug and by item, and deletion.
func TestABSShareStoreDB(t *testing.T) {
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
	name := fmt.Sprintf("abs-share-%d", suffix)
	book := name + "-book"
	var userID int
	if err := pool.QueryRow(ctx, `INSERT INTO users (username, role) VALUES ($1, 'user') RETURNING id`, name).Scan(&userID); err != nil {
		t.Fatalf("seed user: %v", err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO media_items (content_id, type, title, status) VALUES ($1, 'audiobook', 'Book', 'local')`, book); err != nil {
		t.Fatalf("seed book: %v", err)
	}
	t.Cleanup(func() {
		ctx := context.Background()
		_, _ = pool.Exec(ctx, `DELETE FROM abs_media_item_shares WHERE user_id = $1`, userID)
		_, _ = pool.Exec(ctx, `DELETE FROM media_items WHERE content_id = $1`, book)
		_, _ = pool.Exec(ctx, `DELETE FROM users WHERE id = $1`, userID)
	})

	store := &ABSShareStore{Pool: pool}
	now := time.Now()
	share := abs.MediaItemShare{
		ID: name + "-share", Slug: name + "-slug", MediaItemID: book,
		MediaItemType: "book", UserID: strconv.Itoa(userID), ProfileID: "00000000-0000-0000-0000-000000000001",
		CreatedAt: now, UpdatedAt: now,
	}
	if err := store.CreateShare(ctx, share); err != nil {
		t.Fatalf("CreateShare: %v", err)
	}
	if err := store.CreateShare(ctx, abs.MediaItemShare{
		ID: name + "-dup", Slug: name + "-slug-2", MediaItemID: book,
		MediaItemType: "book", UserID: strconv.Itoa(userID), CreatedAt: now, UpdatedAt: now,
	}); !errors.Is(err, abs.ErrItemAlreadyShared) {
		t.Fatalf("duplicate item err = %v, want ErrItemAlreadyShared", err)
	}
	if err := store.CreateShare(ctx, abs.MediaItemShare{
		ID: name + "-dup2", Slug: name + "-slug", MediaItemID: name + "-other",
		MediaItemType: "book", UserID: strconv.Itoa(userID), CreatedAt: now, UpdatedAt: now,
	}); !errors.Is(err, abs.ErrSlugInUse) {
		t.Fatalf("duplicate slug err = %v, want ErrSlugInUse", err)
	}

	bySlug, err := store.GetShareBySlug(ctx, share.Slug)
	if err != nil || bySlug.ID != share.ID {
		t.Fatalf("GetShareBySlug = %+v err = %v", bySlug, err)
	}
	byItem, err := store.SharesForItems(ctx, []string{book, name + "-none"})
	if err != nil || len(byItem) != 1 || byItem[book].Slug != share.Slug {
		t.Fatalf("SharesForItems = %+v err = %v", byItem, err)
	}

	session := abs.ShareSession{
		ID: name + "-sess", ShareID: share.ID, Duration: 100,
		IPAddress: "203.0.113.5", CreatedAt: now, UpdatedAt: now,
	}
	if err := store.PutShareSession(ctx, session); err != nil {
		t.Fatalf("PutShareSession: %v", err)
	}
	got, err := store.GetShareSession(ctx, session.ID)
	if err != nil || got.ShareID != share.ID || got.Duration != 100 {
		t.Fatalf("GetShareSession = %+v err = %v", got, err)
	}
	if err := store.UpdateShareSessionTime(ctx, session.ID, 42); err != nil {
		t.Fatalf("UpdateShareSessionTime: %v", err)
	}
	if got, err := store.GetShareSession(ctx, session.ID); err != nil || got.CurrentTime != 42 {
		t.Fatalf("after update = %+v err = %v", got, err)
	}
	if _, err := pool.Exec(ctx, `UPDATE abs_media_item_share_sessions SET updated_at = now() - interval '25 hours' WHERE id = $1`, session.ID); err != nil {
		t.Fatalf("age session: %v", err)
	}
	if _, err := store.GetShareSession(ctx, session.ID); !errors.Is(err, abs.ErrNotFound) {
		t.Fatalf("stale session err = %v, want ErrNotFound", err)
	}

	removed, err := store.DeleteShare(ctx, share.ID)
	if err != nil || !removed {
		t.Fatalf("DeleteShare = %v err = %v", removed, err)
	}
	if _, err := store.GetShareBySlug(ctx, share.Slug); !errors.Is(err, abs.ErrNotFound) {
		t.Fatalf("after delete err = %v, want ErrNotFound", err)
	}
}
