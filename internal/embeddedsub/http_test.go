package embeddedsub

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
)

// A virtual source reaches the index through the playback relay's loopback
// HTTP URL, not a library path. The reader must answer HEAD and byte ranges
// the way the relay does.
func TestReadIndexThroughLoopbackHTTP(t *testing.T) {
	server := httptest.NewServer(http.FileServer(http.Dir("../scanner/testdata")))
	defer server.Close()

	ctx := context.Background()
	cache := NewCache(1 << 20)
	idx, err := cache.Index(ctx, server.URL+"/subtitles.mkv")
	if err != nil {
		t.Fatalf("read index over HTTP: %v", err)
	}
	track, ok := idx.Track(3)
	if !ok {
		t.Fatalf("track 3 not found; tracks: %d", len(idx.Tracks))
	}
	res, err := ReadPackets(ctx, server.URL+"/subtitles.mkv", idx, track.Number, WholeFrom, WholeTo, ReadOptions{MaxBytes: WindowMaxBytes})
	if err != nil {
		t.Fatalf("read packets over HTTP: %v", err)
	}
	if len(res.Packets) != 1 {
		t.Fatalf("packets = %d, want 1", len(res.Packets))
	}
	if res.Stats.Bytes == 0 {
		t.Fatal("the read reported no fetched bytes")
	}
}
