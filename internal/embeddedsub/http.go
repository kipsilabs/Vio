package embeddedsub

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/http"
	"net/url"
	"os"
	"sync"
	"time"

	"github.com/Silo-Server/silo-server/internal/fspath"
)

// The playback relay in front of a virtual source serves the source at a
// loopback HTTP URL and supports byte ranges. It is not registered with
// fspath, so a path-based index read of a relay source would fall back to
// os.Open and fail. openHTTPReader reads such a URL directly: the index only
// asks for small, scattered ranges, which the relay serves without pulling the
// rest of the release.

const (
	httpPageBytes  = 64 << 10
	httpRangeBytes = 1 << 20
	httpFetchSlots = 128
)

// loopbackHTTPClient reads the relay directly. A proxy configured for this
// process must not receive a loopback capability URL.
var loopbackHTTPClient = &http.Client{Transport: &http.Transport{
	Proxy:                 nil,
	MaxIdleConns:          httpFetchSlots,
	MaxIdleConnsPerHost:   httpFetchSlots,
	IdleConnTimeout:       30 * time.Second,
	ResponseHeaderTimeout: 30 * time.Second,
}}

// isLoopbackHTTP reports whether raw is an HTTP URL on this host. Only those
// are read here: a relay URL is a loopback capability, and a library path is
// never an absolute URL.
func isLoopbackHTTP(raw string) bool {
	parsed, err := url.Parse(raw)
	if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Host == "" {
		return false
	}
	host := parsed.Hostname()
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

type httpSourceInfo struct {
	size    int64
	modTime time.Time
}

func (i httpSourceInfo) Name() string       { return "relay source" }
func (i httpSourceInfo) Size() int64        { return i.size }
func (i httpSourceInfo) Mode() fs.FileMode  { return 0o444 }
func (i httpSourceInfo) ModTime() time.Time { return i.modTime }
func (i httpSourceInfo) IsDir() bool        { return false }
func (i httpSourceInfo) Sys() any           { return nil }

type httpPage struct {
	done chan struct{}
	data []byte
	err  error
}

type httpRangeReader struct {
	ctx    context.Context //nolint:containedctx // bounds the reader's reads, as the caller's context
	cancel context.CancelFunc
	url    string
	info   httpSourceInfo
	slots  chan struct{}

	mu     sync.Mutex
	pages  map[int64]*httpPage
	closed bool
}

func openHTTPReader(ctx context.Context, raw string) (*httpRangeReader, error) {
	info, err := httpHead(ctx, raw)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithCancel(ctx)
	return &httpRangeReader{
		ctx:    ctx,
		cancel: cancel,
		url:    raw,
		info:   info,
		slots:  make(chan struct{}, httpFetchSlots),
		pages:  make(map[int64]*httpPage),
	}, nil
}

// StatSource describes path for an index read or cache key: a library path or
// a registered relayed input through fspath, or a playback relay's loopback URL
// through its HTTP headers. A relay URL is not registered with fspath, and
// os.Stat on it would make every virtual source look like an unreadable file.
func StatSource(ctx context.Context, path string) (os.FileInfo, error) {
	info, err := fspath.StatContext(ctx, path)
	if err == nil {
		return info, nil
	}
	if isLoopbackHTTP(path) {
		return httpHead(ctx, path)
	}
	return nil, err
}

// httpHead describes the source. A server that refuses HEAD is asked for its
// first byte instead; both forms of a relay answer carry the full length.
func httpHead(ctx context.Context, raw string) (httpSourceInfo, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodHead, raw, nil)
	if err != nil {
		return httpSourceInfo{}, err
	}
	resp, err := loopbackHTTPClient.Do(req)
	if err == nil {
		defer func() { _ = resp.Body.Close() }()
		if resp.StatusCode == http.StatusOK && resp.ContentLength >= 0 {
			modTime, _ := http.ParseTime(resp.Header.Get("Last-Modified"))
			return httpSourceInfo{size: resp.ContentLength, modTime: modTime}, nil
		}
	}
	req, err = http.NewRequestWithContext(ctx, http.MethodGet, raw, nil)
	if err != nil {
		return httpSourceInfo{}, err
	}
	req.Header.Set("Range", "bytes=0-0")
	resp, err = loopbackHTTPClient.Do(req)
	if err != nil {
		return httpSourceInfo{}, err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusPartialContent {
		return httpSourceInfo{}, fmt.Errorf("subtitle source %s: HTTP %d", "relay", resp.StatusCode)
	}
	size, err := contentRangeSize(resp.Header.Get("Content-Range"))
	if err != nil {
		return httpSourceInfo{}, err
	}
	modTime, _ := http.ParseTime(resp.Header.Get("Last-Modified"))
	return httpSourceInfo{size: size, modTime: modTime}, nil
}

func contentRangeSize(header string) (int64, error) {
	var start, end, size int64
	if _, err := fmt.Sscanf(header, "bytes %d-%d/%d", &start, &end, &size); err != nil {
		return 0, fmt.Errorf("subtitle source content range %q: %w", header, err)
	}
	return size, nil
}

func (r *httpRangeReader) Stat() (os.FileInfo, error) { return r.info, nil }

func (r *httpRangeReader) Close() error {
	r.mu.Lock()
	r.closed = true
	r.mu.Unlock()
	r.cancel()
	return nil
}

func (r *httpRangeReader) ReadAt(p []byte, off int64) (int, error) {
	if off < 0 {
		return 0, errors.New("negative offset")
	}
	if off >= r.info.size {
		return 0, io.EOF
	}
	want := int64(len(p))
	if off+want > r.info.size {
		want = r.info.size - off
	}
	copied := int64(0)
	for copied < want {
		at := off + copied
		pageAt := at / httpPageBytes * httpPageBytes
		if want-copied > httpPageBytes {
			length := min(want-copied, int64(httpRangeBytes))
			data, err := r.fetch(at, length)
			if err != nil {
				return int(copied), err
			}
			copied += int64(copy(p[copied:want], data))
			continue
		}
		data, err := r.page(pageAt)
		if err != nil {
			return int(copied), err
		}
		copied += int64(copy(p[copied:want], data[at-pageAt:]))
	}
	if copied < int64(len(p)) {
		return int(copied), io.EOF
	}
	return int(copied), nil
}

func (r *httpRangeReader) page(offset int64) ([]byte, error) {
	r.mu.Lock()
	if r.closed {
		r.mu.Unlock()
		return nil, context.Canceled
	}
	entry := r.pages[offset]
	if entry == nil {
		entry = &httpPage{done: make(chan struct{})}
		r.pages[offset] = entry
		go func() {
			length := min(int64(httpPageBytes), r.info.size-offset)
			entry.data, entry.err = r.fetch(offset, length)
			r.mu.Lock()
			delete(r.pages, offset)
			r.mu.Unlock()
			close(entry.done)
		}()
	}
	r.mu.Unlock()
	select {
	case <-entry.done:
		return entry.data, entry.err
	case <-r.ctx.Done():
		return nil, r.ctx.Err()
	}
}

func (r *httpRangeReader) fetch(offset, length int64) ([]byte, error) {
	select {
	case r.slots <- struct{}{}:
	case <-r.ctx.Done():
		return nil, r.ctx.Err()
	}
	defer func() { <-r.slots }()
	req, err := http.NewRequestWithContext(r.ctx, http.MethodGet, r.url, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Range", fmt.Sprintf("bytes=%d-%d", offset, offset+length-1))
	resp, err := loopbackHTTPClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusPartialContent {
		return nil, fmt.Errorf("subtitle source range: HTTP %d", resp.StatusCode)
	}
	data := make([]byte, length)
	if _, err := io.ReadFull(resp.Body, data); err != nil {
		return nil, err
	}
	return data, nil
}
