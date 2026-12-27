package playback

import (
	"context"
	"net/http"
	"testing"

	"github.com/Silo-Server/silo-server/internal/playback/keyframes"
)

// TestCopySeekAnchorFromKeyframeIndexCachesBySource pins the prewarm contract:
// the index is cached under the stable virtual source identity, so a seek
// arriving on a different relay token for the same title does not read the
// source again.
func TestCopySeekAnchorFromKeyframeIndexCachesBySource(t *testing.T) {
	previous := loadHTTPKeyframeIndex
	t.Cleanup(func() { loadHTTPKeyframeIndex = previous })
	calls := 0
	loadHTTPKeyframeIndex = func(context.Context, *http.Client, string) (keyframes.Index, error) {
		calls++
		return keyframes.Index{Keyframes: []float64{0, 2, 4, 6, 8}}, nil
	}

	identity := "virtual://movie/tt-cache?result=cache-test"
	anchor, segment, ok := CopySeekAnchorFromKeyframeIndex(context.Background(), "http://relay/one/stream", identity, 5, 2)
	if !ok || anchor != 4 || segment != 2 {
		t.Fatalf("first anchor = %v/%d ok=%t, want 4/2", anchor, segment, ok)
	}
	anchor, _, ok = CopySeekAnchorFromKeyframeIndex(context.Background(), "http://relay/two/stream", identity, 7, 2)
	if !ok || anchor != 6 {
		t.Fatalf("second anchor = %v ok=%t, want 6", anchor, ok)
	}
	if calls != 1 {
		t.Fatalf("index reads = %d, want one source read shared across relay tokens", calls)
	}
}
