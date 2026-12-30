package scanner

import (
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"sync"
	"testing"
)

func TestSidecarBelongsToMostSpecificVideo(t *testing.T) {
	videos := []string{"Film.2010", "Film.2010.CD1", "Film.2010.cd1", "Film.2010.CD2"}
	for base, owner := range map[string]string{
		"Film.2010.CD2.en": "Film.2010.CD2",
		"Film.2010.cd2.en": "Film.2010.CD2",
		"Film.2010.cd1.en": "Film.2010.cd1", // only an exact match breaks a tie
	} {
		for _, video := range videos {
			suffix, ok := sidecarSuffix(video, base, videos)
			if ok != (video == owner) || ok && suffix != ".en" {
				t.Errorf("sidecarSuffix(%q, %q) = %q, %t", video, base, suffix, ok)
			}
		}
	}
}

func TestVideoSubtitleFolderKeepsTagsOfAMoreSpecificName(t *testing.T) {
	dir := t.TempDir()
	for _, name := range []string{"Film.mkv", "Film.CD2.mkv", "Subs/Film/Film.CD2.de.forced.srt"} {
		path := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	got, err := newExternalSubtitleDirCache("movies").Detect(filepath.Join(dir, "Film.mkv"))
	if err != nil || len(got) != 1 || got[0].Language != "de" || !got[0].Forced {
		t.Fatalf("Detect = %+v, %v; want one forced German sidecar", got, err)
	}
}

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
