package abs

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/Silo-Server/silo-server/internal/models"
)

func writeBookFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

// listBookFolder lists the book's indexed audio and its sidecars, and leaves
// out partial downloads, hidden files, extras folders and another book that
// happens to sit below the same root.
func TestListBookFolderKeepsOnlyTheBookAndItsSidecars(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	first := filepath.Join(root, "01.mp3")
	second := filepath.Join(root, "Disc 1", "02.mp3")
	writeBookFile(t, first, "audio")
	writeBookFile(t, second, "audio")
	writeBookFile(t, filepath.Join(root, "cover.jpg"), "image")
	writeBookFile(t, filepath.Join(root, "book.epub"), "ebook")
	writeBookFile(t, filepath.Join(root, "notes.txt"), "text")
	writeBookFile(t, filepath.Join(root, "partial.part"), "partial")
	writeBookFile(t, filepath.Join(root, ".hidden"), "hidden")
	writeBookFile(t, filepath.Join(root, "Extras", "bonus.mp3"), "audio")
	writeBookFile(t, filepath.Join(root, "Other Book", "01.mp3"), "audio")
	writeBookFile(t, filepath.Join(root, "Other Book", "cover.jpg"), "image")

	files := []*models.MediaFile{{FilePath: first}, {FilePath: second}}
	entries, err := listBookFolder(root, files)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]bool{}
	for _, e := range entries {
		got[filepath.Base(e.Path)] = true
	}
	for _, want := range []string{"01.mp3", "02.mp3", "cover.jpg", "book.epub", "notes.txt"} {
		if !got[want] {
			t.Errorf("listing is missing %q: %v", want, got)
		}
	}
	for _, unwanted := range []string{"partial.part", ".hidden", "bonus.mp3"} {
		if got[unwanted] {
			t.Errorf("listing includes %q: %v", unwanted, got)
		}
	}
	if len(got) != 5 {
		t.Errorf("listing = %v, want the two parts and three sidecars", got)
	}
}

func TestBuildLibraryFilesAddsSidecarTypes(t *testing.T) {
	t.Parallel()

	root := "/library/Ada Lab/The Book"
	modified := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	audio := AudioFile{
		Ino:       "111",
		Metadata:  fileMetadataFor(root, root+"/01.mp3", 10, modified),
		AddedAt:   1000,
		UpdatedAt: 1000,
	}
	listing := []folderEntry{
		{Path: root + "/01.mp3", Size: 10, ModTime: modified},
		{Path: root + "/cover.jpg", Size: 20, ModTime: modified},
		{Path: root + "/book.epub", Size: 30, ModTime: modified},
		{Path: root + "/notes.txt", Size: 4, ModTime: modified},
		{Path: root + "/metadata.json", Size: 5, ModTime: modified},
	}
	files := buildLibraryFiles(root, []AudioFile{audio}, listing, 1234)
	byRel := map[string]LibraryFile{}
	for _, f := range files {
		byRel[f.Metadata.RelPath] = f
	}
	if got := byRel["01.mp3"]; got.FileType != fileTypeAudio || got.Ino != "111" {
		t.Errorf("audio file = %+v, want the audio file's own ino and type", got)
	}
	want := map[string]string{
		"cover.jpg":     "image",
		"book.epub":     "ebook",
		"notes.txt":     "text",
		"metadata.json": fileTypeMetadata,
	}
	for rel, kind := range want {
		got, ok := byRel[rel]
		if !ok {
			t.Errorf("%s missing from %v", rel, byRel)
			continue
		}
		if got.FileType != kind || got.AddedAt != 1234 || got.Metadata.Size == 0 {
			t.Errorf("%s = %+v, want type %q and the item's added time", rel, got, kind)
		}
		if got.Ino != inoForPath(root+"/"+rel) {
			t.Errorf("%s ino = %q, want the path-derived ino", rel, got.Ino)
		}
	}
	if len(files) != 5 {
		t.Errorf("got %d library files, want 5", len(files))
	}
}

func TestItemDetailReportsLibraryCounts(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	first := root + "/01.mp3"
	second := root + "/02.mp3"
	writeBookFile(t, first, "audio")
	writeBookFile(t, second, "audio")
	writeBookFile(t, root+"/cover.jpg", "image")
	files := []*models.MediaFile{
		{FilePath: first, ObservedRootPath: root, FileSize: 5, Duration: 30},
		{FilePath: second, ObservedRootPath: root, FileSize: 5, Duration: 30},
	}
	item := &models.MediaItem{ContentID: "book-counts", Title: "Book", Type: "audiobook"}
	detail := siloItemToLibraryItemDetail(item, files, AudiobookLibrary{}, "https://silo.example")
	if detail.Media.NumAudioFiles != 2 || detail.Media.NumTracks != 2 {
		t.Errorf("media counts = %d audio / %d tracks, want 2/2", detail.Media.NumAudioFiles, detail.Media.NumTracks)
	}
	if detail.Media.NumChapters != 2 || len(detail.Media.Chapters) != 2 {
		t.Errorf("chapters = %d/%d, want one per file", detail.Media.NumChapters, len(detail.Media.Chapters))
	}
	if detail.NumFiles != 3 || len(detail.LibraryFiles) != 3 {
		t.Errorf("library files = %d/%d, want two parts and a cover", detail.NumFiles, len(detail.LibraryFiles))
	}
	if detail.IsMissing {
		t.Error("IsMissing = true for an item with files")
	}
}

// The item detail carries the book's root path and timestamps: a folder for a
// multipart book, the file for a loose single-file book.
func TestItemDetailReadsTheRootPath(t *testing.T) {
	t.Parallel()

	root := filepath.Join(t.TempDir(), "The Book")
	writeBookFile(t, filepath.Join(root, "01.mp3"), "audio")
	writeBookFile(t, filepath.Join(root, "02.mp3"), "audio")
	files := []*models.MediaFile{
		{FilePath: filepath.Join(root, "01.mp3"), ObservedRootPath: root},
		{FilePath: filepath.Join(root, "02.mp3"), ObservedRootPath: root},
	}
	item := &models.MediaItem{ContentID: "book-root", Title: "The Book", Type: "audiobook"}
	detail := siloItemToLibraryItemDetail(item, files, AudiobookLibrary{}, "https://silo.example")
	if detail.Path != filepath.ToSlash(root) || detail.RelPath != "The Book" || detail.IsFile {
		t.Errorf("root = %q rel=%q isFile=%v, want the book folder", detail.Path, detail.RelPath, detail.IsFile)
	}
	info, err := os.Stat(root)
	if err != nil {
		t.Fatal(err)
	}
	if detail.MtimeMs != info.ModTime().UnixMilli() {
		t.Errorf("MtimeMs = %d, want the folder's %d", detail.MtimeMs, info.ModTime().UnixMilli())
	}

	loose := filepath.Join(t.TempDir(), "Loose Book.m4b")
	writeBookFile(t, loose, "audio")
	looseDetail := siloItemToLibraryItemDetail(item, []*models.MediaFile{{FilePath: loose, ObservedRootPath: loose}}, AudiobookLibrary{}, "https://silo.example")
	if looseDetail.Path != filepath.ToSlash(loose) || looseDetail.RelPath != "Loose Book.m4b" || !looseDetail.IsFile {
		t.Errorf("loose root = %q rel=%q isFile=%v, want the file", looseDetail.Path, looseDetail.RelPath, looseDetail.IsFile)
	}
}

// The item detail attaches the first ebook sidecar, and the ebook route can
// resolve it by its path-derived ino.
func TestItemDetailAttachesTheEbookSidecar(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	audio := filepath.Join(root, "01.mp3")
	ebook := filepath.Join(root, "book.epub")
	writeBookFile(t, audio, "audio")
	writeBookFile(t, ebook, "ebook")
	files := []*models.MediaFile{{FilePath: audio, ObservedRootPath: root, FileSize: 5}}
	item := &models.MediaItem{ContentID: "book-ebook", Title: "Book", Type: "audiobook"}
	detail := siloItemToLibraryItemDetail(item, files, AudiobookLibrary{}, "https://silo.example")
	if detail.Media.EbookFile == nil {
		t.Fatal("EbookFile is nil, want the sidecar")
	}
	if got := detail.Media.EbookFile; got.Ino != inoForPath(ebook) || got.EbookFormat != "epub" ||
		got.Metadata.Filename != "book.epub" || got.Metadata.Size == 0 {
		t.Errorf("EbookFile = %+v", got)
	}
	if entry, ok := ebookEntryForIno(files, inoForPath(ebook)); !ok || entry.Path != ebook {
		t.Errorf("ebookEntryForIno = %+v/%v, want the epub", entry, ok)
	}
	if _, ok := ebookEntryForIno(files, inoForPath(audio)); ok {
		t.Error("audio ino resolved as an ebook")
	}
}

func TestEbookContentType(t *testing.T) {
	t.Parallel()
	for path, want := range map[string]string{
		"a.epub": "application/epub+zip",
		"a.pdf":  "application/pdf",
		"a.cbz":  "application/vnd.comicbook+zip",
		"a.mobi": "application/octet-stream",
	} {
		if got := ebookContentType(path); got != want {
			t.Errorf("%s = %q, want %q", path, got, want)
		}
	}
}

func TestBuildLibraryFilesIsEmptyWithoutFiles(t *testing.T) {
	t.Parallel()
	if files := buildLibraryFiles("/library/book", nil, nil, 0); len(files) != 0 {
		t.Fatalf("library files = %+v, want none", files)
	}
}
