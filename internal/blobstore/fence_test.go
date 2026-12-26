package blobstore

import (
	"context"
	"errors"
	"io"
	"testing"
	"testing/synctest"
)

// A checked delete runs its check after the fence's wait, not before it, so a
// check that proves the caller still holds its lock is not stale by the time
// the delete starts.
func TestFencedDeleteCheckedRunsCheckAfterTheFence(t *testing.T) {
	base, err := NewFilesystem(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	synctest.Test(t, func(t *testing.T) {
		store := WithMutationFence(base)
		const key = "local/movies/1/1a2b3c4d/poster/original.r1.webp"
		if err := store.Put(t.Context(), key, []byte("image")); err != nil {
			t.Fatal(err)
		}
		resume, err := PauseMutations(t.Context(), store)
		if err != nil {
			t.Fatal(err)
		}
		matcher := store.(interface {
			Matches(context.Context, string, []byte) (bool, error)
		})
		var matched bool
		done := make(chan error, 1)
		go func() {
			var err error
			matched, err = matcher.Matches(t.Context(), key, []byte("image"))
			done <- err
		}()
		synctest.Wait()
		select {
		case err := <-done:
			t.Fatalf("Matches passed the fence: %v, %v", matched, err)
		default:
		}
		resume()
		if err := <-done; err != nil || !matched {
			t.Fatalf("Matches after the fence = %v, %v; want true, nil", matched, err)
		}
	})
}

// The image cache publishes an image it finds already stored without writing
// it. During a storage move that check must wait like a write, or an upload
// saved after the move's final read names files the new storage lacks.
func TestFencedMatchesWaitsForTheFence(t *testing.T) {
	base, err := NewFilesystem(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	synctest.Test(t, func(t *testing.T) {
		store := WithMutationFence(base)
		const key = "local/movies/1/1a2b3c4d/poster/original.r1.webp"
		if err := store.Put(t.Context(), key, []byte("image")); err != nil {
			t.Fatal(err)
		}
		resume, err := PauseMutations(t.Context(), store)
		if err != nil {
			t.Fatal(err)
		}
		matcher := store.(interface {
			Matches(context.Context, string, []byte) (bool, error)
		})
		var matched bool
		done := make(chan error, 1)
		go func() {
			var err error
			matched, err = matcher.Matches(t.Context(), key, []byte("image"))
			done <- err
		}()
		synctest.Wait()
		select {
		case err := <-done:
			t.Fatalf("Matches passed the fence: %v, %v", matched, err)
		default:
		}
		resume()
		if err := <-done; err != nil || !matched {
			t.Fatalf("Matches after the fence = %v, %v; want true, nil", matched, err)
		}
	})
}
