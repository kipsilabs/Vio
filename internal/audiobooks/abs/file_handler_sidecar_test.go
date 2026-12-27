package abs

import (
	"path/filepath"
	"testing"

	"github.com/Silo-Server/silo-server/internal/models"
)

// A sidecar ino resolves only to a non-audio file the item's folder listing
// reports; audio inos keep using the index-derived route.
func TestSidecarFileForInoFindsOnlyListedSidecars(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	audio := filepath.Join(root, "01.mp3")
	cover := filepath.Join(root, "cover.jpg")
	ebook := filepath.Join(root, "book.epub")
	writeBookFile(t, audio, "audio")
	writeBookFile(t, cover, "image")
	writeBookFile(t, ebook, "ebook")
	files := []*models.MediaFile{{FilePath: audio, ObservedRootPath: root}}

	if entry, ok := new(Handler).sidecarFileForIno(files, inoForPath(cover)); !ok || entry.Path != cover {
		t.Errorf("cover = %+v/%v, want the cover", entry, ok)
	}
	if entry, ok := new(Handler).sidecarFileForIno(files, inoForPath(ebook)); !ok || entry.Path != ebook {
		t.Errorf("ebook = %+v/%v, want the ebook", entry, ok)
	}
	if _, ok := new(Handler).sidecarFileForIno(files, inoForPath(audio)); ok {
		t.Error("audio ino resolved as a sidecar")
	}
	if _, ok := new(Handler).sidecarFileForIno(files, "not-a-listed-ino"); ok {
		t.Error("unknown ino resolved as a sidecar")
	}
}
