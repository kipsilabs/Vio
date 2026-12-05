package handlers

import (
	"testing"

	"github.com/Silo-Server/silo-server/internal/models"
)

// TestVirtualStartSelectionMovedV3 pins the start-level selected-row check: a
// resolved source must match the row's declared release, resolution and
// dynamic range; empty fields on either side are not a move.
func TestVirtualStartSelectionMovedV3(t *testing.T) {
	requested := &models.MediaFile{ID: 1, Resolution: "1080p", ProviderReleaseName: "Movie.2024.1080p.SUPPLY"}
	for _, tc := range []struct {
		name      string
		effective *models.MediaFile
		release   string
		want      bool
	}{
		{name: "same row", effective: &models.MediaFile{ID: 1, Resolution: "1080p"}, release: "Movie.2024.1080p.SUPPLY"},
		{name: "moved resolution", effective: &models.MediaFile{ID: 1, Resolution: "2160p"}, release: "Movie.2024.1080p.SUPPLY", want: true},
		{name: "moved to HDR", effective: &models.MediaFile{ID: 1, Resolution: "1080p", HDR: true}, release: "Movie.2024.1080p.SUPPLY", want: true},
		{name: "moved release", effective: &models.MediaFile{ID: 1, Resolution: "1080p"}, release: "Movie.2024.2160p.ONLY", want: true},
		{name: "incomplete effective metadata", effective: &models.MediaFile{ID: 1}, release: ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := virtualStartSelectionMovedV3(requested, resolvedVirtualPlaybackSource{File: tc.effective, ProviderReleaseName: tc.release})
			if got != tc.want {
				t.Fatalf("moved = %t, want %t", got, tc.want)
			}
		})
	}
}
