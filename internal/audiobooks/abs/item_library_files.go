package abs

import (
	"errors"
	"hash/fnv"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/Silo-Server/silo-server/internal/fspath"
	"github.com/Silo-Server/silo-server/internal/models"
	"github.com/Silo-Server/silo-server/internal/scanner"
)

// inoForPath is the ABS "ino" of a sidecar file: real ABS sends the filesystem
// inode, a decimal string. Silo derives a decimal of the same shape from the
// path (48 bits of its FNV-1a hash, exact in a JavaScript number), which is
// stable across rescans and the same on every node, unlike an inode on
// network storage.
func inoForPath(p string) string {
	h := fnv.New64a()
	_, _ = h.Write([]byte(p))
	return strconv.FormatUint(h.Sum64()>>16, 10)
}

// LibraryFile.fileType values, and the image formats covers are served in.
const (
	fileTypeAudio    = "audio"
	fileTypeMetadata = "metadata"
	fileTypeUnknown  = "unknown"
	imageJPEG        = "jpeg"
	imagePNG         = "png"
	imageWebP        = "webp"
)

// File type lists from ABS utils/globals.js, which classify LibraryFile.fileType.
var (
	absImageTypes    = []string{imagePNG, "jpg", imageJPEG, imageWebP}
	absAudioTypes    = []string{"m4b", "mp3", "m4a", "flac", "opus", "ogg", "oga", "mp4", "aac", "wma", "aiff", "aif", "wav", "webm", "webma", "mka", "awb", "caf", "mpg", "mpeg"}
	absEbookTypes    = []string{"epub", "pdf", "mobi", "azw3", "cbr", "cbz"}
	absTextTypes     = []string{"txt", "nfo"}
	absMetadataTypes = []string{"opf", "abs", "xml", "json"}
)

// absFileType is ABS LibraryFile.fileType for a file name.
func absFileType(name string) string {
	ext := strings.ToLower(strings.TrimPrefix(filepath.Ext(name), "."))
	for _, c := range []struct {
		kind  string
		types []string
	}{
		{"image", absImageTypes}, {fileTypeAudio, absAudioTypes}, {"ebook", absEbookTypes},
		{"text", absTextTypes}, {fileTypeMetadata, absMetadataTypes},
	} {
		for _, t := range c.types {
			if ext == t {
				return c.kind
			}
		}
	}
	return fileTypeUnknown
}

// folderEntry is one regular file under an item's root.
type folderEntry struct {
	Path    string
	Size    int64
	ModTime time.Time
}

// maxItemFolderEntries bounds the files read from one item folder. A book
// folder holds its parts and a few extras; the bound only stops a
// misconfigured root (a whole library as one book) from being walked.
const maxItemFolderEntries = 2000

// absIgnoredExtensions are the partial-download extensions ABS skips.
var absIgnoredExtensions = map[string]bool{
	".part": true, ".tmp": true, ".crdownload": true, ".download": true, ".bak": true,
	".old": true, ".temp": true, ".tempfile": true, ".tempfile~": true,
}

// errItemFolderTooLarge reports that a book folder contains more than
// maxItemFolderEntries files. Detail responses tolerate truncation while ZIP
// downloads fail explicitly instead of streaming an incomplete archive.
var errItemFolderTooLarge = errors.New("item folder exceeds file limit")

// setItemRoot fills the item's root path, its base name, whether it is a
// file, and the root's timestamps from the item's folder or loose file. An
// unreadable root leaves the fields at their defaults.
func setItemRoot(li *LibraryItem, root string) {
	if root == "" {
		return
	}
	info, err := fspath.Stat(root)
	if err != nil {
		return
	}
	li.Path = filepath.ToSlash(root)
	li.RelPath = filepath.Base(root)
	li.IsFile = info.Mode().IsRegular()
	mtime := info.ModTime().UnixMilli()
	li.MtimeMs, li.CtimeMs, li.BirthtimeMs = mtime, mtime, mtime
}

// ebookFileFor is the item's attached ebook: the first ebook sidecar in the
// book folder, or nil when it has none. ABS readers open it through
// /items/{id}/ebook/{ino}.
func ebookFileFor(listing []folderEntry, addedAt int64) *EbookFile {
	for _, entry := range listing {
		if absFileType(entry.Path) != "ebook" {
			continue
		}
		format := strings.TrimPrefix(strings.ToLower(filepath.Ext(entry.Path)), ".")
		ebook := &EbookFile{
			Ino:         inoForPath(entry.Path),
			EbookFormat: format,
			AddedAt:     addedAt,
			UpdatedAt:   addedAt,
		}
		ebook.Metadata.Filename = filepath.Base(entry.Path)
		ebook.Metadata.Ext = filepath.Ext(entry.Path)
		ebook.Metadata.Size = entry.Size
		return ebook
	}
	return nil
}

// ebookEntryForIno resolves an ebook sidecar by its path-derived ino from the
// item's own folder listing.
func ebookEntryForIno(files []*models.MediaFile, ino string) (folderEntry, bool) {
	root := itemRootPath(files)
	if root == "" {
		return folderEntry{}, false
	}
	listing, err := listBookFolder(root, files)
	if err != nil && len(listing) == 0 {
		return folderEntry{}, false
	}
	for _, entry := range listing {
		if absFileType(entry.Path) == "ebook" && inoForPath(entry.Path) == ino {
			return entry, true
		}
	}
	return folderEntry{}, false
}

// listBookFolder lists the regular files belonging to one indexed book under
// root: its indexed audio files plus its non-audio sidecars (covers, ebooks,
// metadata). It honors fspath encoding, skips dot files/folders, @eaDir,
// .siloignore subtrees, scanner extras folders, unindexed audio files, and
// separate subfolder books.
func listBookFolder(root string, files []*models.MediaFile) ([]folderEntry, error) {
	if root == "" {
		return nil, nil
	}
	if len(files) == 1 && files[0] != nil && files[0].FilePath == root {
		info, err := fspath.Stat(root)
		if err != nil {
			return nil, err
		}
		return []folderEntry{{Path: root, Size: info.Size(), ModTime: info.ModTime()}}, nil
	}
	cleanRoot := filepath.Clean(root)
	authorizedAudio, audioDirs := collectBookAudioDirs(cleanRoot, files)
	out, seen, foreignDirs, truncated, err := walkBookFolder(root, cleanRoot, authorizedAudio, audioDirs)
	if err != nil {
		return nil, err
	}
	out = filterForeignBookEntries(out, authorizedAudio, foreignDirs)
	out, extraTruncated := appendMissingAuthorizedFiles(out, files, seen)
	sort.Slice(out, func(i, j int) bool { return out[i].Path < out[j].Path })
	if truncated || extraTruncated {
		return out, errItemFolderTooLarge
	}
	return out, nil
}

func walkBookFolder(root, cleanRoot string, authorizedAudio, audioDirs map[string]bool) (out []folderEntry, seen, foreignDirs map[string]bool, truncated bool, err error) {
	fsRoot := fspath.Decode(root)
	seen = make(map[string]bool, len(authorizedAudio))
	foreignDirs = map[string]bool{}
	// fsRoot is decoded from the item's indexed folder in the catalog, not request input.
	err = filepath.WalkDir(fsRoot, func(p string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			if p == fsRoot {
				return walkErr
			}
			return nil
		}
		catPath := fspath.Encode(p)
		cleanCat := filepath.Clean(catPath)
		name := d.Name()
		if p != fsRoot && (strings.HasPrefix(name, ".") || strings.Contains(name, "@eaDir")) {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if d.IsDir() {
			if p != fsRoot && shouldSkipBookSubdir(p, cleanRoot, cleanCat, name, audioDirs, foreignDirs) {
				return filepath.SkipDir
			}
			return nil
		}
		if !d.Type().IsRegular() || absIgnoredExtensions[strings.ToLower(filepath.Ext(name))] {
			return nil
		}
		if absFileType(catPath) == fileTypeAudio && !authorizedAudio[cleanCat] {
			markForeignBookDir(cleanRoot, filepath.Clean(filepath.Dir(catPath)), audioDirs, foreignDirs)
			return nil
		}
		if info, infoErr := d.Info(); infoErr == nil {
			if len(out) >= maxItemFolderEntries {
				truncated = true
				return fs.SkipAll
			}
			out = append(out, folderEntry{Path: catPath, Size: info.Size(), ModTime: info.ModTime()})
			seen[cleanCat] = true
		}
		return nil
	})
	return out, seen, foreignDirs, truncated, err
}

func filterForeignBookEntries(out []folderEntry, authorizedAudio, foreignDirs map[string]bool) []folderEntry {
	if len(foreignDirs) == 0 {
		return out
	}
	filtered := out[:0]
	for _, e := range out {
		cleanPath := filepath.Clean(e.Path)
		if authorizedAudio[cleanPath] || !withinAnyDir(filepath.Clean(filepath.Dir(cleanPath)), foreignDirs) {
			filtered = append(filtered, e)
		}
	}
	return filtered
}

func appendMissingAuthorizedFiles(out []folderEntry, files []*models.MediaFile, seen map[string]bool) ([]folderEntry, bool) {
	truncated := false
	for _, f := range files {
		if f == nil || f.FilePath == "" {
			continue
		}
		cleanFile := filepath.Clean(f.FilePath)
		if seen[cleanFile] {
			continue
		}
		info, statErr := fspath.Stat(f.FilePath)
		if statErr != nil || !info.Mode().IsRegular() {
			continue
		}
		if len(out) >= maxItemFolderEntries {
			truncated = true
			break
		}
		out = append(out, folderEntry{Path: f.FilePath, Size: info.Size(), ModTime: info.ModTime()})
		seen[cleanFile] = true
	}
	return out, truncated
}

func collectBookAudioDirs(cleanRoot string, files []*models.MediaFile) (authorizedAudio, audioDirs map[string]bool) {
	authorizedAudio = make(map[string]bool, len(files))
	audioDirs = map[string]bool{cleanRoot: true}
	prefix := cleanRoot + string(filepath.Separator)
	for _, f := range files {
		if f == nil || f.FilePath == "" {
			continue
		}
		cleanFile := filepath.Clean(f.FilePath)
		authorizedAudio[cleanFile] = true
		for dir := filepath.Dir(cleanFile); dir != cleanRoot && strings.HasPrefix(dir, prefix); dir = filepath.Dir(dir) {
			audioDirs[dir] = true
			parent := filepath.Dir(dir)
			if parent == dir {
				break
			}
		}
	}
	return authorizedAudio, audioDirs
}

func shouldSkipBookSubdir(fsDir, cleanRoot, cleanCat, name string, audioDirs, foreignDirs map[string]bool) bool {
	if _, err := os.Stat(filepath.Join(fsDir, ".siloignore")); err == nil {
		return true
	}
	if audioDirs[cleanCat] {
		return false
	}
	if scanner.IsAudiobookExtrasDirName(name) {
		return true
	}
	entries, err := os.ReadDir(fsDir)
	if err != nil {
		return false
	}
	for _, entry := range entries {
		if entry.IsDir() || strings.HasPrefix(entry.Name(), ".") {
			continue
		}
		if absFileType(entry.Name()) == fileTypeAudio {
			markForeignBookDir(cleanRoot, cleanCat, audioDirs, foreignDirs)
			return true
		}
	}
	return false
}

// markForeignBookDir records the highest ancestor of dir below cleanRoot that
// does not hold any of the authorized book's audio files, so a nested multi-disc
// book (e.g. SubBook/cover.jpg + SubBook/Disc 1/ch01.mp3) excludes its root
// sidecars as well as its disc folder.
func markForeignBookDir(cleanRoot, dir string, audioDirs, foreignDirs map[string]bool) {
	if dir == cleanRoot || audioDirs[dir] {
		return
	}
	top := dir
	for {
		parent := filepath.Dir(top)
		if parent == top || parent == cleanRoot || audioDirs[parent] {
			break
		}
		top = parent
	}
	foreignDirs[top] = true
}

func withinAnyDir(dir string, parents map[string]bool) bool {
	for p := range parents {
		if dir == p || strings.HasPrefix(dir, p+string(filepath.Separator)) {
			return true
		}
	}
	return false
}

// buildLibraryFiles is the item's ABS libraryFiles: its audio files, then the
// folder's other files (cover images, ebooks, metadata) from listing, all in
// path order. Audio files not indexed as the book's parts are left out, so
// every audio library file is one of the book's audio files.
func buildLibraryFiles(root string, audioFiles []AudioFile, listing []folderEntry, addedAt int64) []LibraryFile {
	out := make([]LibraryFile, 0, len(audioFiles)+len(listing))
	for _, af := range audioFiles {
		out = append(out, LibraryFile{
			Ino: af.Ino, Metadata: af.Metadata, AddedAt: af.AddedAt, UpdatedAt: af.UpdatedAt, FileType: fileTypeAudio,
		})
	}
	for _, entry := range listing {
		kind := absFileType(entry.Path)
		if kind == fileTypeAudio {
			continue
		}
		out = append(out, LibraryFile{
			Ino: inoForPath(entry.Path), Metadata: fileMetadataFor(root, entry.Path, entry.Size, entry.ModTime),
			AddedAt: addedAt, UpdatedAt: addedAt, FileType: kind,
		})
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Metadata.RelPath < out[j].Metadata.RelPath })
	return out
}
