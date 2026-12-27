package playback

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
)

// A remote output-bound read reaches the node: with the shared worker secret
// it carries a signature, and without one it goes out unsigned rather than
// failing.
func TestRemoteOutputBoundSignsWithWorkerSecret(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name     string
		secret   string
		wantAuth bool
	}{
		{"shared secret", "worker-secret", true},
		{"no secret", "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var gotAuth string
			node := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				gotAuth = r.Header.Get("Authorization")
				_, _ = w.Write([]byte(`{"output_bound":true}`))
			}))
			defer node.Close()

			m := NewTranscodeManager()
			m.JWTSecretFn = func() string { return tc.secret }
			bound, err := m.RemoteOutputBound(context.Background(), "transport-1", node.URL)
			if err != nil {
				t.Fatalf("RemoteOutputBound: %v", err)
			}
			if !bound {
				t.Errorf("bound = false, want true")
			}
			if (gotAuth != "") != tc.wantAuth {
				t.Errorf("authorization = %q, want present = %v", gotAuth, tc.wantAuth)
			}
		})
	}
}
