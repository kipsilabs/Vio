package scanner

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
)

// The prefetch changes when listings happen, never what the walk sees: the
// collected files, failures and sidecars equal the sequential walk's.
func TestWalkPrefetchMatchesSequentialWalk(t *testing.T) {
	root := t.TempDir()
	for _, dir := range []string{"a", "a/b", "a/b/c", "d", "e"} {
		if err := os.MkdirAll(filepath.Join(root, dir), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for _, file := range []string{"a/Movie One.mkv", "a/b/Movie Two.mkv", "a/b/c/Movie Three.mkv", "d/Movie Four.mkv", "d/poster.jpg", "e/Movie Five.mkv"} {
		writeTestFile(t, filepath.Join(root, file), "x")
	}
	if err := os.Symlink(filepath.Join(root, "d"), filepath.Join(root, "link")); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}

	run := func(enabled bool) (files, failures []string, sidecars SidecarListing) {
		t.Helper()
		walkPrefetchEnabled = enabled
		t.Cleanup(func() { walkPrefetchEnabled = true })
		files, failures, sidecars, err := collectLogicalFilePathsAndSidecars(t.Context(), []string{root}, "movies", []string{root})
		if err != nil {
			t.Fatal(err)
		}
		slices.Sort(files)
		return files, failures, sidecars
	}
	parallelFiles, parallelFailures, parallelSidecars := run(true)
	sequentialFiles, sequentialFailures, sequentialSidecars := run(false)
	if !slices.Equal(parallelFiles, sequentialFiles) {
		t.Fatalf("prefetch walk files = %v, want the sequential %v", parallelFiles, sequentialFiles)
	}
	if !slices.Equal(parallelFailures, sequentialFailures) {
		t.Fatalf("prefetch walk failures = %v, want %v", parallelFailures, sequentialFailures)
	}
	if len(parallelSidecars) != len(sequentialSidecars) {
		t.Fatalf("prefetch sidecar dirs = %d, want %d", len(parallelSidecars), len(sequentialSidecars))
	}
	for dir, names := range sequentialSidecars {
		if got := parallelSidecars[dir]; !slices.Equal(got, names) {
			t.Fatalf("sidecars[%s] = %v, want %v", dir, got, names)
		}
	}
	if len(parallelFiles) != 5 {
		t.Fatalf("walk found %d movies, want 5", len(parallelFiles))
	}
}
