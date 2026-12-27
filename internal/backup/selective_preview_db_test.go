package backup

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/Silo-Server/silo-server/internal/blobstore"
	"github.com/Silo-Server/silo-server/internal/blobstore/blobstoretest"
)

// countingPreviewStore counts the requests a comparison makes. identity names its
// backend, and list, when set, replaces its listing.
type countingPreviewStore struct {
	*blobstoretest.Memory
	identity     string
	list         func(ctx context.Context, page []blobstore.ObjectInfo, next string) ([]blobstore.ObjectInfo, string, error)
	stats, lists atomic.Int64
}

func (s *countingPreviewStore) Identity() string { return s.identity }

func (s *countingPreviewStore) Stat(ctx context.Context, key string) (blobstore.ObjectInfo, error) {
	s.stats.Add(1)
	return s.Memory.Stat(ctx, key)
}

func (s *countingPreviewStore) List(ctx context.Context, prefix, cursor string, limit int) ([]blobstore.ObjectInfo, string, error) {
	s.lists.Add(1)
	page, next, err := s.Memory.List(ctx, prefix, cursor, limit)
	if err != nil || s.list == nil {
		return page, next, err
	}
	return s.list(ctx, page, next)
}

type countingQueryer struct {
	queryer
	queries int
}

func (q *countingQueryer) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	q.queries++
	return q.queryer.Query(ctx, sql, args...) //nolint:rowserrcheck // the caller checks the rows
}

func (q *countingQueryer) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	q.queries++
	return q.queryer.QueryRow(ctx, sql, args...)
}

// TestPreviewComparesManyImagesDB: a query and a storage request for each
// uploaded image keep the preview of a server with thousands of them in a
// remote bucket from ever answering. It reads the rows together and looks the
// files up in the bucket's listing, and finds the same files missing as
// checking each one does, also when the listing fails, hangs, or leaves objects
// out.
//
//nolint:funlen // upstream contract test runs the full preview comparison in one flow.
func TestPreviewComparesManyImagesDB(t *testing.T) {
	pool, _ := testDB(t)
	ctx := t.Context()
	const images = 1200
	suffix := randomHex(t, 4)
	source := "upload://sha256:" + strings.Repeat("ab", 32)
	rs := &RestoreSet{blobs: map[string]string{}}
	objects := map[string][]byte{}
	var ids, paths []string
	for i := range images {
		id := fmt.Sprintf("many-%s-%04d", suffix, i)
		dir := "local/movies/" + id + "/abcd1234/"
		original, variant := dir+"poster/original.r1.jpg", dir+"poster/w500.r1.jpg"
		ids, paths = append(ids, id), append(paths, original)
		rs.blobs[original], rs.blobs[variant] = "", ""
		rs.Collections.ItemArtwork = append(rs.Collections.ItemArtwork,
			ItemArtworkEntry{TargetType: "movie", ContentID: id, Title: id, ImageType: "poster", Path: original, Source: source})
		objects[original], objects[variant] = nil, nil
		// Artwork read from the library shares the prefix and spreads the
		// images over many listing pages.
		for n := range 12 {
			objects[fmt.Sprintf("%sbackdrop/w%d.r2.jpg", dir, n)] = nil
		}
	}
	dbExec(t, pool, `INSERT INTO media_items (content_id, type, title, poster_path, poster_source_path)
		SELECT id, 'movie', id, path, $3 FROM unnest($1::text[], $2::text[]) AS u(id, path)`, ids, paths, source)
	t.Cleanup(func() {
		_, _ = pool.Exec(context.Background(), `DELETE FROM media_items WHERE content_id = ANY($1)`, ids)
	})
	const replaced, unknown, lostOriginal, lostVariant = 7, 8, 9, images - 1
	dbExec(t, pool, `UPDATE media_items SET poster_source_path = '' WHERE content_id = $1`, ids[replaced])
	dbExec(t, pool, `DELETE FROM media_items WHERE content_id = $1`, ids[unknown])
	delete(objects, paths[lostOriginal])
	delete(objects, strings.Replace(paths[lostVariant], "original", "w500", 1))

	bucket, local := blobstore.BackendS3+"|https://s3.example|artwork|", blobstore.BackendLocal+"|/artwork"
	var hung atomic.Int64
	for name, tc := range map[string]struct {
		store *countingPreviewStore
		// maxRequests bounds the storage requests; zero leaves them unbounded.
		maxRequests int64
		allGone     bool
		// listTimeout replaces missingHereListTimeout when set.
		listTimeout time.Duration
	}{
		"bucket":       {store: &countingPreviewStore{Memory: &blobstoretest.Memory{Objects: objects}, identity: bucket}, maxRequests: 100},
		"empty bucket": {store: &countingPreviewStore{Memory: blobstoretest.New(), identity: bucket}, maxRequests: images, allGone: true},
		"listing refused": {store: &countingPreviewStore{Memory: &blobstoretest.Memory{Objects: objects}, identity: bucket,
			list: func(context.Context, []blobstore.ObjectInfo, string) ([]blobstore.ObjectInfo, string, error) {
				return nil, "", errors.New("access denied")
			}}},
		"listing hangs": {store: &countingPreviewStore{Memory: &blobstoretest.Memory{Objects: objects}, identity: bucket,
			list: func(ctx context.Context, page []blobstore.ObjectInfo, next string) ([]blobstore.ObjectInfo, string, error) {
				if hung.Add(1) <= 4 {
					return page, next, nil
				}
				<-ctx.Done()
				return nil, "", ctx.Err()
			}}, listTimeout: 100 * time.Millisecond},
		"listing cut short": {store: &countingPreviewStore{Memory: &blobstoretest.Memory{Objects: objects}, identity: bucket,
			list: func(_ context.Context, page []blobstore.ObjectInfo, _ string) ([]blobstore.ObjectInfo, string, error) {
				return page[:min(len(page), 100)], "", nil
			}}},
		"local storage": {store: &countingPreviewStore{Memory: &blobstoretest.Memory{Objects: objects}, identity: local}},
	} {
		t.Run(name, func(t *testing.T) {
			if tc.listTimeout > 0 {
				limit := missingHereListTimeout
				missingHereListTimeout = tc.listTimeout
				t.Cleanup(func() { missingHereListTimeout = limit })
			}
			ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
			defer cancel()
			q := &countingQueryer{queryer: pool}
			p := (&Service{stores: blobStores{storeAssets: tc.store}}).newPlanner(rs, q)
			items, err := p.planCollectionsSection(ctx, nil, nil)
			if err != nil {
				t.Fatal(err)
			}
			if len(items) != images {
				t.Fatalf("preview has %d images, want %d", len(items), images)
			}
			for i, item := range items {
				status, reason := ItemOnThisServer, ReasonSame
				switch {
				case i == replaced:
					status, reason = ItemDiffers, ""
				case i == unknown:
					status, reason = ItemNotOnThisServer, ReasonItemNotOnThisServer
				case tc.allGone || i == lostOriginal || i == lostVariant:
					status, reason = ItemDiffers, ReasonFilesMissingHere
				}
				if item.ID != rs.Collections.ItemArtwork[i].itemID() || item.Status != status || item.Reason != reason || item.Selectable != (status == ItemDiffers) {
					t.Fatalf("image %d = %+v, want %s %q", i, item, status, reason)
				}
			}
			requests := tc.store.stats.Load() + tc.store.lists.Load()
			if tc.maxRequests > 0 && requests > tc.maxRequests {
				t.Errorf("comparing %d images took %d storage requests, want at most %d", images, requests, tc.maxRequests)
			}
			if lists := tc.store.lists.Load(); tc.store.identity == local && lists > 0 {
				t.Errorf("local storage was listed %d times, want each file checked", lists)
			}
			if q.queries > 10 {
				t.Errorf("comparing %d images took %d queries, want at most 10", images, q.queries)
			}
		})
	}
}
