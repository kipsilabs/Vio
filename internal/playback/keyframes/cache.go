package keyframes

import (
	"container/list"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"sync"
	"time"

	"github.com/Silo-Server/silo-server/internal/fspath"
)

// ErrUnverified means the file's index passed the quick check and is being
// checked against every cluster in the background; until that finishes it
// isn't used. It is reported as ErrNoIndex.
var ErrUnverified = fmt.Errorf("%w: keyframe index not verified yet", ErrNoIndex)

// Version identifies the source of an index. A local revision distinguishes
// replacements even when a library preserves size and modification time.
// Relayed reads use the revision granted by the core.
type Version struct {
	Path     string
	Size     int64
	ModTime  time.Time
	Revision string
	Stamp    fspath.FileStamp
}

// SourceVersion uses the open file whose bytes supplied the index.
func SourceVersion(path string, reader fspath.Reader, info fs.FileInfo) Version {
	v := Version{Path: path, Size: info.Size(), ModTime: info.ModTime()}
	if f, ok := reader.(*os.File); ok && info.Mode().IsRegular() {
		v.Revision, v.Stamp, _ = fspath.FileRevision(f, info)
	}
	return v
}

type cacheEntry struct {
	key   cacheKey
	index Index
	err   error
}

// maxRejectedFiles bounds the rejections kept. A file is rejected only when a
// playback finds its Cues wrong, which mainstream muxers don't produce.
const maxRejectedFiles = 4096

// indexCache holds read results, including files without a usable index, so
// a later playback, a rebuilt session or a second viewer doesn't read the
// file again. A replacement has a new source version. Rejections (Reject)
// are kept apart from the results, so evicting results never forgets one.
var indexCache = struct {
	sync.Mutex
	order    *list.List
	entries  map[cacheKey]*list.Element
	inFlight map[cacheKey]struct{}
}{order: list.New(), entries: map[cacheKey]*list.Element{}, inFlight: map[cacheKey]struct{}{}}

// verifySlots runs one full check at a time: each reads every block header
// of a file.
var verifySlots = make(chan struct{}, 1)

// Load returns the keyframe index of the media file at path once it has been
// checked against every cluster. The first call for a file runs the quick
// check and, if it passes, queues the full check in the background and
// returns ErrUnverified; calls after it finishes get the result from the
// cache. A file without a usable index, including any that isn't Matroska or
// WebM or is malformed, gets ErrNoIndex.
func Load(path string) (Index, error) {
	return load(context.Background(), path, false)
}

// LoadVerified is Load that runs the full check itself instead of in the
// background. The check stops when ctx is done, and a stopped check isn't
// cached.
func LoadVerified(ctx context.Context, path string) (Index, error) {
	return load(ctx, path, true)
}

func load(ctx context.Context, path string, wait bool) (Index, error) {
	f, err := fspath.Open(path)
	if err != nil {
		return Index{}, err
	}
	defer func() { _ = f.Close() }()
	info, err := f.Stat()
	if err != nil {
		return Index{}, err
	}
	key := SourceVersion(path, f, info)
	if idx, err, ok := cached(key); ok {
		return idx, err
	}

	idx, err := readPlanIndex(ctx, f, info.Size())
	if err != nil && transient(err) {
		return Index{}, err
	}
	idx, err = settle(idx, err)
	if err == nil {
		idx.File = key
	}
	return storeFirst(key, idx, err)
}

// Reject records that file has an index FFmpeg doesn't cut at: its Cues
// leave out keyframes the checks didn't read. Until the file changes, Load
// reports ErrIncompleteIndex for it, so later playbacks keep FFmpeg's
// playlist. It takes the version Load read rather than looking at the path
// again, so a file replaced since isn't rejected for its predecessor, and it
// reads nothing. The cache is in memory, so a restart reads the file again.
func Reject(file Version) {
	if file == (Version{}) {
		return
	}
	indexCache.Lock()
	defer indexCache.Unlock()
	if len(indexCache.rejected) >= maxRejectedFiles {
		// Forget an arbitrary one: its file is read and checked again.
		for k := range indexCache.rejected {
			delete(indexCache.rejected, k)
			break
		}
		idx, err = settle(idx, err)
		store(key, idx, err)
		return idx, err
	}

	if idx, err := ReadMatroska(f, info.Size()); err != nil {
		if transient(err) {
			return Index{}, err
		}
		idx, err = settle(idx, err)
		store(key, idx, err)
		return idx, err
	}
	if startCheck(key) {
		go verifyInBackground(key)
		return Index{}, ErrUnverified
	}
	// Not queued: a check may have finished since the lookup above, so
	// return its result rather than ErrUnverified.
	if idx, err, ok := cached(key); ok {
		return idx, err
	}
	return Index{}, ErrUnverified
}

// transient reports a failed or canceled read, which says nothing lasting
// about the file: a later playback tries again. Anything else describes the
// file.
func transient(err error) bool {
	return errors.As(err, new(*fs.PathError)) ||
		errors.Is(err, context.Canceled) ||
		errors.Is(err, context.DeadlineExceeded)
}

// settle turns a lasting failure into ErrNoIndex: the file isn't Matroska, is
// malformed, or has no complete index.
func settle(idx Index, err error) (Index, error) {
	if err == nil || errors.Is(err, ErrNoIndex) {
		return idx, err
	}
	return Index{}, fmt.Errorf("%w: %w", ErrNoIndex, err)
}

// startCheck records a full check for key, unless one is already queued or
// the queue is full.
func startCheck(key cacheKey) bool {
	indexCache.Lock()
	defer indexCache.Unlock()
	if _, ok := indexCache.inFlight[key]; ok || len(indexCache.inFlight) >= maxQueuedChecks {
		return false
	}
	if _, ok := indexCache.entries[key]; ok {
		return false // a check finished meanwhile
	}
	indexCache.inFlight[key] = struct{}{}
	return true
}

func verifyInBackground(key cacheKey) {
	verifySlots <- struct{}{}
	defer func() { <-verifySlots }()

	idx, err := func() (Index, error) {
		f, err := fspath.Open(key.path)
		if err != nil {
			return Index{}, err
		}
		defer func() { _ = f.Close() }()
		info, err := f.Stat()
		if err != nil {
			return Index{}, err
		}
		if info.Size() != key.size || !info.ModTime().Equal(key.modTime) {
			return Index{}, &fs.PathError{Op: "verify", Path: key.path, Err: errors.New("file changed during the check")}
		}
		return VerifyMatroska(f, info.Size())
	}()

	if err != nil && transient(err) {
		slog.Warn("keyframe index: check file", "component", "playback", "path", key.path, "error", err)
		indexCache.Lock()
		delete(indexCache.inFlight, key) // a later playback tries again
		indexCache.Unlock()
		return
	}
	idx, err = settle(idx, err)
	// Publish the result and end the check together, so no Load sees
	// neither and queues the file again.
	indexCache.Lock()
	storeLocked(key, idx, err)
	delete(indexCache.inFlight, key)
	indexCache.Unlock()
}

func cached(key cacheKey) (Index, error, bool) {
	indexCache.Lock()
	defer indexCache.Unlock()
	if _, ok := indexCache.inFlight[key]; ok {
		return Index{}, ErrUnverified, true
	}
	el, ok := indexCache.entries[key]
	if !ok {
		return Index{}, nil, false
	}
	indexCache.order.MoveToFront(el)
	entry, _ := el.Value.(*cacheEntry)
	return entry.index, entry.err, true
}

func store(key cacheKey, idx Index, err error) {
	indexCache.Lock()
	defer indexCache.Unlock()
	storeLocked(key, idx, err)
}

func storeLocked(key cacheKey, idx Index, err error) {
	if el, ok := indexCache.entries[key]; ok {
		entry, _ := el.Value.(*cacheEntry)
		entry.index, entry.err = idx, err
		indexCache.order.MoveToFront(el)
		return
	}
	indexCache.entries[key] = indexCache.order.PushFront(&cacheEntry{key: key, index: idx, err: err})
	for indexCache.order.Len() > maxCachedFiles {
		oldest := indexCache.order.Back()
		indexCache.order.Remove(oldest)
		if entry, ok := oldest.Value.(*cacheEntry); ok {
			delete(indexCache.entries, entry.key)
		}
	}
}
