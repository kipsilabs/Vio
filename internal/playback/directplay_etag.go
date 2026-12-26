package playback

import (
	"crypto/sha256"
	"fmt"
	"io"
	"os"
	"strconv"
	"sync"

	"github.com/Silo-Server/silo-server/internal/fspath"
	"github.com/Silo-Server/silo-server/internal/models"
)

const directPlayETagVersion = "dsr1"

	// directPlaySampleBytes is the length read at each end of a file.
	directPlaySampleBytes = 64 << 10

	// directPlayWholeFileBytes is the size from which only the two ends are
	// read; a smaller file is hashed whole.
	directPlayWholeFileBytes = 2 * directPlaySampleBytes

	// directPlayTagCacheEntries bounds the process-wide tag cache.
	directPlayTagCacheEntries = 4096
)

// DirectPlayEntityTag is the strong-form ETag ServeDirectPlay sends for file.
// A route that serves the same bytes through another writer sends it so
// If-Range resumes match.
//
// The tag is a SHA-256 over the file's size, its modification time to the
// microsecond, and its first and last 64 KiB (the whole file under 128 KiB).
// It holds no device, inode or change time, so it is the same wherever a
// reader sees the same size, modification time and sampled bytes: after inode
// churn on a FUSE mount, after chmod or a hardlink removal, and on another API
// server.
//
// The local stat decides only when to read the file again. A cache keyed by
// the path, the platform's filesystem revision and the hash header returns a
// stored tag without a read; any change of those inputs misses and samples
// again. The header is part of the key because Windows takes its revision from
// separate handle queries (fspath/revision_windows.go), apart from the
// size and modification time in info, and a write between them could otherwise
// store one file's tag under another's revision. Without a revision (the
// fallback build, a failed handle query, a Unix FileInfo without Sys) the
// file is sampled on every call and the cache is skipped; the tag is the
// same.
//
// Two changes keep the old tag: a same-size edit with the modification time
// kept or restored that leaves both ends unchanged, and, on a mount whose
// stat hides a write, an edit at an end until the next stat change, restart
// or eviction.
//
// A failed read, including a short one, returns an error and no tag, and
// nothing is cached; the caller logs the error and serves without a tag.
func DirectPlayEntityTag(file *os.File, info os.FileInfo) (string, error) {
	header := directPlayTagHeader(info)
	revision, _, ok := fspath.FileRevision(file, info)
	if !ok {
		return ""
	}

	hasher := sha256.New()
	_, _ = io.WriteString(hasher, directPlayETagVersion+"\x00"+revision)
	const sampleSize int64 = 64 << 10
	size := info.Size()
	offsets := []int64{0}
	if size > sampleSize {
		offsets = append(offsets, max(0, size/2-sampleSize/2), max(0, size-sampleSize))
	}
	buffer := make([]byte, sampleSize)
	for _, offset := range offsets {
		n, err := file.ReadAt(buffer, offset)
		if n > 0 {
			_, _ = hasher.Write(buffer[:n])
		}
		if err != nil && err != io.EOF {
			return ""
		}
	}
	digest := hasher.Sum(nil)
	return fmt.Sprintf("\"%s-%x\"", directPlayETagVersion, digest)
}
