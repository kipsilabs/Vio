package scanner

import (
	"os"
	"path/filepath"
	"testing"
)

func TestExternalSubtitleDirCacheKeepsSidecarsWhenASubtitleFolderFails(t *testing.T) {
	dir := t.TempDir()
	for _, name := range []string{"Movie.mkv", "Movie.en.srt", "Subs/English.srt"} {
		path := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, nil, 0600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Chmod(filepath.Join(dir, "Subs"), 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(filepath.Join(dir, "Subs"), 0700) })
	if _, err := os.ReadDir(filepath.Join(dir, "Subs")); err == nil {
		t.Skip("an unreadable directory is still readable here (running as root)")
	}
	got, err := newExternalSubtitleDirCache("movies").Detect(filepath.Join(dir, "Movie.mkv"))
	if err == nil || len(got) != 1 || got[0].Title != "Movie.en.srt" {
		t.Fatalf("Detect = %#v, %v; want the sidecar beside the video and an error", got, err)
	}
}

// A hidden subtitle file is never a sidecar, even in a folder whose files all
// belong to the video: a macOS "._" file keeps the original's name and
// extension but holds no subtitles.
func TestExternalSubtitleDirCacheSkipsHiddenFiles(t *testing.T) {
	dir := t.TempDir()
	for _, name := range []string{
		"Movie.mkv", "Movie.en.srt",
		".Subs/Movie.fr.srt",
		"Subs/Movie/2_English.srt", "Subs/Movie/._2_English.srt",
	} {
		writeTestFile(t, filepath.Join(dir, name), "")
	}
	got, err := newExternalSubtitleDirCache("movies").Detect(filepath.Join(dir, "Movie.mkv"))
	if err != nil {
		t.Fatal(err)
	}
	var titles []string
	for _, sub := range got {
		titles = append(titles, sub.Title)
	}
	slices.Sort(titles)
	if want := []string{"2_English.srt", "Movie.en.srt"}; !slices.Equal(titles, want) {
		t.Fatalf("sidecars = %v, want %v", titles, want)
	}
}
