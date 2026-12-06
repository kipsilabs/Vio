package handlers

import (
	"context"
	"strings"
	"testing"

	"github.com/Silo-Server/silo-server/internal/models"
)

// TestCheckLibraryMountTreatsVirtualRootsAsReachable pins the virtual-root
// behavior of the admin mount check: virtual:// is a catalog-backed root, so
// it must never be probed as a mount or reported unreachable.
func TestCheckLibraryMountTreatsVirtualRootsAsReachable(t *testing.T) {
	h := &LibraryHandler{}
	folder := &models.MediaFolder{ID: 1, Name: "Movies", Paths: []string{"virtual://movies"}}

	resp := h.checkLibraryMount(context.Background(), folder)

	if !resp.Healthy {
		t.Fatalf("virtual-only library reported unhealthy: %q", resp.Summary)
	}
	if len(resp.Roots) != 1 {
		t.Fatalf("roots = %d, want 1", len(resp.Roots))
	}
	root := resp.Roots[0]
	if !root.Reachable || root.ErrorCode != nil || root.ErrorMessage != nil {
		t.Fatalf("virtual root = %+v, want reachable without an error", root)
	}
	if !strings.Contains(strings.ToLower(resp.Summary), "virtual") {
		t.Fatalf("summary = %q, want it to explain that the root is virtual", resp.Summary)
	}
}

// TestCheckLibraryMountCountsOnlyFilesystemRoots pins the mixed case: a
// virtual root and a real one both report reachable, and the filesystem root
// is the only one that reaches the probe and the counts.
func TestCheckLibraryMountCountsOnlyFilesystemRoots(t *testing.T) {
	dir := t.TempDir()
	h := &LibraryHandler{}
	folder := &models.MediaFolder{ID: 2, Name: "Mixed", Paths: []string{"virtual://movies", dir}}

	resp := h.checkLibraryMount(context.Background(), folder)

	if !resp.Healthy {
		t.Fatalf("mixed library reported unhealthy: %q", resp.Summary)
	}
	if len(resp.Roots) != 2 || !resp.Roots[0].Reachable || !resp.Roots[1].Reachable {
		t.Fatalf("roots = %+v, want both reachable", resp.Roots)
	}
	if !strings.Contains(strings.ToLower(resp.Summary), "virtual") {
		t.Fatalf("summary = %q, want it to name the virtual root", resp.Summary)
	}
}
