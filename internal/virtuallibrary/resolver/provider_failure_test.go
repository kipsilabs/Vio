package resolver

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"
)

// TestGetCandidatesFreshProviderHTTPError proves a provider error is surfaced,
// not flattened into an empty successful answer. GetCandidatesFresh on a cold
// cache fetches synchronously with the caller's context.
func TestGetCandidatesFreshProviderHTTPError(t *testing.T) {
	p := newCountingProvider(t, func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "upstream exploded", http.StatusInternalServerError)
	})
	r := New(testConfig(p))

	candidates, _, _, err := r.GetCandidatesFresh(context.Background(), "virtual://movie/tt1")
	if err == nil {
		t.Fatalf("GetCandidatesFresh = %+v, nil; want an error", candidates)
	}
	if candidates != nil {
		t.Fatalf("candidates = %+v, want nil on provider error", candidates)
	}
	if !strings.Contains(err.Error(), "500") {
		t.Fatalf("error = %v, want it to name the provider status", err)
	}
	if !errors.Is(err, ErrProviderUnavailable) {
		t.Fatalf("error = %v, want the retryable ErrProviderUnavailable classification", err)
	}
}

// errorTransport fails every round-trip with err so a test can observe how a
// transport failure is rendered and classified without a live provider.
type errorTransport struct{ err error }

func (t errorTransport) RoundTrip(*http.Request) (*http.Response, error) { return nil, t.err }

// TestGetCandidatesFreshTransportErrorHidesProviderURL proves a transport
// failure keeps the unavailable classification and the deadline cause while
// rendering none of the *url.Error that embeds the addon URL and possibly its
// key.
func TestGetCandidatesFreshTransportErrorHidesProviderURL(t *testing.T) {
	const secret = "SECRETADDONKEY"
	const manifestURL = "https://provider.example/addon/" + secret + "/manifest.json"
	cases := []struct {
		name         string
		cause        error
		wantDeadline bool
	}{
		{name: "generic transport failure", cause: errors.New("dial tcp: connection refused")},
		{name: "deadline cause", cause: context.DeadlineExceeded, wantDeadline: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r := NewWithClient(Config{ManifestURL: manifestURL}, &http.Client{Transport: errorTransport{err: tc.cause}})

			_, _, _, err := r.GetCandidatesFresh(context.Background(), "virtual://movie/tt1")
			if err == nil {
				t.Fatal("GetCandidatesFresh = nil, want the transport failure")
			}
			if !errors.Is(err, ErrProviderUnavailable) {
				t.Fatalf("error = %v, want the retryable ErrProviderUnavailable classification", err)
			}
			if tc.wantDeadline && !errors.Is(err, context.DeadlineExceeded) {
				t.Fatalf("error = %v, want the deadline cause preserved", err)
			}
			for _, leak := range []string{"http", "://", secret} {
				if strings.Contains(err.Error(), leak) {
					t.Fatalf("transport error %q leaks %q from the provider URL", err, leak)
				}
			}
		})
	}
}

// TestGetCandidatesFreshTransportCancellationIsBare proves a canceled transport
// call yields the bare context sentinel, so no URL-bearing *url.Error escapes.
func TestGetCandidatesFreshTransportCancellationIsBare(t *testing.T) {
	const manifestURL = "https://provider.example/addon/SECRETADDONKEY/manifest.json"
	r := NewWithClient(Config{ManifestURL: manifestURL}, &http.Client{Transport: errorTransport{err: context.Canceled}})

	_, _, _, err := r.GetCandidatesFresh(context.Background(), "virtual://movie/tt1")
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("error = %v, want context.Canceled", err)
	}
	//nolint:errorlint // asserting the bare sentinel is returned, not a wrapped match.
	if err != context.Canceled {
		t.Fatalf("error = %v, want the bare context.Canceled sentinel", err)
	}
	if strings.Contains(err.Error(), "http") || strings.Contains(err.Error(), "://") {
		t.Fatalf("canceled error %q leaks the provider URL", err)
	}
}

// TestGetCandidatesFreshProviderStatusRejectedIsNotUnavailable proves a 4xx is
// a request/configuration fault, not a provider outage: it stays a generic
// error, gets no outage retry schedule, and does not poison the key, so the
// next resolve reaches the provider again instead of failing fast.
func TestGetCandidatesFreshProviderStatusRejectedIsNotUnavailable(t *testing.T) {
	p := newCountingProvider(t, func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "addon key revoked", http.StatusForbidden)
	})
	r := New(testConfig(p))

	_, _, _, err := r.GetCandidatesFresh(context.Background(), "virtual://movie/tt1")
	if err == nil {
		t.Fatal("GetCandidatesFresh = nil, want the provider 403 error")
	}
	if !strings.Contains(err.Error(), "403") {
		t.Fatalf("error = %v, want it to name the provider status", err)
	}
	if errors.Is(err, ErrProviderUnavailable) {
		t.Fatalf("error = %v, want a generic error, not ErrProviderUnavailable", err)
	}

	// The key must stay fetchable: a 4xx is not an outage, so the retry path
	// must reach the provider again rather than fail fast on the backoff.
	if _, _, _, err := r.GetCandidatesFresh(context.Background(), "virtual://movie/tt1"); errors.Is(err, ErrProviderUnavailable) {
		t.Fatalf("repeat error = %v, want the key not poisoned by the 4xx", err)
	}
	if got := p.requests(); got != 2 {
		t.Fatalf("provider requests = %d, want 2 (a 4xx must not enter the outage backoff)", got)
	}
}

// TestGetCandidatesFreshMalformedPayload proves an undecodable body is an
// error, so callers cannot mistake a broken provider for "no sources".
func TestGetCandidatesFreshMalformedPayload(t *testing.T) {
	p := newCountingProvider(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"streams":`)
	})
	r := New(testConfig(p))

	candidates, _, _, err := r.GetCandidatesFresh(context.Background(), "virtual://movie/tt1")
	if err == nil {
		t.Fatalf("GetCandidatesFresh = %+v, nil; want an error", candidates)
	}
	if !strings.Contains(err.Error(), "decode streaming provider response") {
		t.Fatalf("error = %v, want it to name the decode failure", err)
	}
}

// TestGetCandidatesFreshTimeout proves a caller deadline bounds the synchronous
// fetch instead of hanging or succeeding with partial data. The provider waits
// for its request context to be canceled, so the test does not linger.
func TestGetCandidatesFreshTimeout(t *testing.T) {
	p := newCountingProvider(t, func(w http.ResponseWriter, r *http.Request) {
		<-r.Context().Done()
	})
	cfg := testConfig(p)
	// Bound the detached shared fetch as well as the caller's wait, so the
	// stalled request does not outlive this test.
	cfg.HTTPTimeout = 250 * time.Millisecond
	r := New(cfg)

	ctx, cancel := context.WithTimeout(context.Background(), 75*time.Millisecond)
	defer cancel()

	done := make(chan error, 1)
	go func() {
		_, _, _, err := r.GetCandidatesFresh(ctx, "virtual://movie/tt1")
		done <- err
	}()

	select {
	case err := <-done:
		if err == nil {
			t.Fatal("GetCandidatesFresh = nil error, want a deadline error")
		}
		if !errors.Is(err, ErrProviderUnavailable) {
			t.Fatalf("timeout error = %v, want the retryable ErrProviderUnavailable classification", err)
		}
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("timeout error = %v, want the deadline cause preserved", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("GetCandidatesFresh ignored the context deadline")
	}
}

// TestGetCandidatesFreshEmptyListIsEmptySuccess documents the genuine empty
// answer: it is not an error, and it is cached as a negative so it is not
// re-fetched immediately (covered further in the cache tests).
func TestGetCandidatesFreshEmptyListIsEmptySuccess(t *testing.T) {
	p := newCountingProvider(t, func(w http.ResponseWriter, r *http.Request) {
		writeStreams(w, []StreamCandidate{})
	})
	r := New(testConfig(p))

	candidates, _, _, err := r.GetCandidatesFresh(context.Background(), "virtual://movie/tt1")
	if err != nil {
		t.Fatalf("GetCandidatesFresh = %v, want nil for an empty provider list", err)
	}
	if len(candidates) != 0 {
		t.Fatalf("candidates = %+v, want an empty list", candidates)
	}
	if errors.Is(err, ErrProviderUnavailable) {
		t.Fatal("an answered empty listing must not be classified as a provider outage")
	}
}

// TestGetCandidatesFreshSuccessIsNotUnavailable is the control: a provider
// that answers with a candidate is an ordinary successful listing, not the
// retryable unavailable condition.
func TestGetCandidatesFreshSuccessIsNotUnavailable(t *testing.T) {
	p := newCountingProvider(t, func(w http.ResponseWriter, r *http.Request) {
		writeStreams(w, []StreamCandidate{{URL: "https://cdn.example/one.mkv", Name: "One.Release.1080p"}})
	})
	r := New(testConfig(p))

	candidates, _, _, err := r.GetCandidatesFresh(context.Background(), "virtual://movie/tt1")
	if err != nil {
		t.Fatalf("GetCandidatesFresh = %v, want nil for a successful listing", err)
	}
	if len(candidates) != 1 {
		t.Fatalf("candidates = %+v, want the listed release", candidates)
	}
	if errors.Is(err, ErrProviderUnavailable) {
		t.Fatal("a successful listing must not be classified as a provider outage")
	}
}
