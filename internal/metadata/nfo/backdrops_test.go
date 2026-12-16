package nfo

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/Silo-Server/silo-server/internal/metadata"
)

func discoverImages(t *testing.T, contentType, mediaPath, dir string) []metadata.RemoteImage {
	t.Helper()
	images, err := NewProvider().GetImages(context.Background(), metadata.ImageRequest{
		ContentType:               contentType,
		RepresentativeFilePath:    mediaPath,
		PrimarySidecarSearchPaths: []string{dir},
	})
	if err != nil {
		t.Fatalf("GetImages: %v", err)
	}
	return images
}

// AppleDouble files such as ._fanart1.jpg carry a dot prefix and are not
// artwork, but their extension is an image one, so extrafanart listed them as
// backdrops with the hidden name.
func TestGetImagesSkipsHiddenExtrafanart(t *testing.T) {
	dir := t.TempDir()
	moviePath := filepath.Join(dir, "Film.mkv")
	writeImageFile(t, moviePath)
	fanartDir := filepath.Join(dir, "extrafanart")
	writeImageFile(t, filepath.Join(fanartDir, "._fanart1.jpg"))
	visible := filepath.Join(fanartDir, "fanart1.jpg")
	writeImageFile(t, visible)

	images := discoverImages(t, "movie", moviePath, dir)
	byType := imagesByType(images)
	if got := sidecarPath(t, byType[metadata.ImageBackdrop].URL); got != visible {
		t.Fatalf("backdrop = %q, want only fanart1.jpg; the ._fanart1.jpg AppleDouble file must be skipped", got)
	}
	for _, img := range images {
		if path, ok := artworkFile(img.URL); ok && path == filepath.Join(fanartDir, "._fanart1.jpg") {
			t.Fatalf("hidden AppleDouble file listed as %v: %q", img.Type, img.URL)
		}
	}
}

// With only hidden files in extrafanart there is no backdrop at all.
func TestGetImagesHiddenOnlyExtrafanartHasNoBackdrop(t *testing.T) {
	dir := t.TempDir()
	moviePath := filepath.Join(dir, "Film.mkv")
	writeImageFile(t, moviePath)
	writeImageFile(t, filepath.Join(dir, "extrafanart", "._fanart1.jpg"))

	images := discoverImages(t, "movie", moviePath, dir)
	if img, ok := imagesByType(images)[metadata.ImageBackdrop]; ok {
		t.Fatalf("backdrop = %q, want none from a folder of hidden files", img.URL)
	}
}
