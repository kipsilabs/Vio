package catalog

import "testing"

// TestVersionDisplayName pins the label a client shows for a version: release
// identity first, provider/edition label second, a real file name third, never
// the opaque virtual candidate basename, with only the quality facets the base
// does not already carry.
func TestVersionDisplayName(t *testing.T) {
	const opaqueVirtualName = "617126?result=9fb4bca98abee01d3d089c9b"
	for _, tc := range []struct {
		name        string
		releaseName string
		editionRaw  string
		fileName    string
		resolution  string
		codecVideo  string
		codecAudio  string
		hdr         bool
		fileSize    int64
		want        string
	}{
		{
			name:        "release name wins and carries its own quality",
			releaseName: "The.Fantastic.Four.2025.2160p.HDR.HEVC.TrueHD-GRP",
			editionRaw:  "4K HDR",
			fileName:    "file.mkv",
			resolution:  "2160p",
			codecVideo:  "hevc",
			codecAudio:  "truehd",
			hdr:         true,
			fileSize:    50_397_000_000,
			want:        "The.Fantastic.Four.2025.2160p.HDR.HEVC.TrueHD-GRP · 46.9 GB",
		},
		{
			name:       "provider label with missing facets",
			editionRaw: "4K HDR",
			fileName:   opaqueVirtualName,
			resolution: "2160p",
			codecVideo: "hevc",
			codecAudio: "truehd",
			hdr:        true,
			fileSize:   50_397_000_000,
			want:       "4K HDR · 2160p HEVC TRUEHD · 46.9 GB",
		},
		{
			name:       "opaque virtual name never becomes the label",
			fileName:   opaqueVirtualName,
			resolution: "1080p",
			codecVideo: "h264",
			want:       "1080p H264",
		},
		{
			name:       "real file name falls back as the label",
			fileName:   "The.Fantastic.Four.2025.1080p.mkv",
			resolution: "1080p",
			fileSize:   3_221_225_472,
			want:       "The.Fantastic.Four.2025.1080p · 3.0 GB",
		},
		{name: "nothing to show"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := versionDisplayName(tc.releaseName, tc.editionRaw, tc.fileName, tc.resolution, tc.codecVideo, tc.codecAudio, tc.hdr, tc.fileSize)
			if got != tc.want {
				t.Fatalf("display name = %q, want %q", got, tc.want)
			}
		})
	}
}
