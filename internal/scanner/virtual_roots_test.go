package scanner

import (
	"context"
	"testing"

	"github.com/Silo-Server/silo-server/internal/models"
)

// TestFilesystemRoots pins the split used by the scanner: virtual:// roots are
// catalog-backed and must never reach a probe, walk, or cleanup guard.
func TestFilesystemRoots(t *testing.T) {
	for _, tc := range []struct {
		name    string
		in      []string
		want    []string
		virtual bool
	}{
		{name: "virtual only", in: []string{"virtual://movies"}, want: nil, virtual: true},
		{name: "mixed", in: []string{"virtual://series", "/mnt/tv"}, want: []string{"/mnt/tv"}, virtual: true},
		{name: "filesystem only", in: []string{"/mnt/movies", "/mnt/tv"}, want: []string{"/mnt/movies", "/mnt/tv"}},
		{name: "empty", in: nil, want: nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, virtual := filesystemRoots(tc.in)
			if virtual != tc.virtual {
				t.Fatalf("virtual = %t, want %t", virtual, tc.virtual)
			}
			if len(got) != len(tc.want) {
				t.Fatalf("roots = %v, want %v", got, tc.want)
			}
			for i := range tc.want {
				if got[i] != tc.want[i] {
					t.Fatalf("roots = %v, want %v", got, tc.want)
				}
			}
		})
	}
}

// TestScanFolderSkipsVirtualOnlyLibrary pins the scanner side of the virtual
// root fix: a library whose only root is virtual:// has nothing to walk and
// must return a clean empty result instead of probing the URI as a dead mount.
func TestScanFolderSkipsVirtualOnlyLibrary(t *testing.T) {
	s := &Scanner{}
	folder := &models.MediaFolder{ID: 1, Type: "movies", Name: "Movies", Paths: []string{"virtual://movies"}}

	result, err := s.ScanFolder(context.Background(), folder)
	if err != nil {
		t.Fatalf("ScanFolder: %v", err)
	}
	if result == nil {
		t.Fatal("ScanFolder returned no result")
	}
	if result.New != 0 || result.Updated != 0 || result.Missing != 0 || result.FilesDeleted != 0 {
		t.Fatalf("virtual-only scan touched the catalog: %+v", result)
	}
	if len(result.UnreachableRoots) != 0 {
		t.Fatalf("virtual root reported unreachable: %v", result.UnreachableRoots)
	}
}
