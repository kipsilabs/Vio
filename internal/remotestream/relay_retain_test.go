package remotestream

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
)

// TestRetainKeepsRegistrationAliveAcrossRelease pins the relay handoff: a new
// generation that retains a live registration survives the outgoing
// generation's release, and the retained reference releases it afterwards.
func TestRetainKeepsRegistrationAliveAcrossRelease(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("ok"))
	}))
	defer upstream.Close()
	relay := NewRelay()
	defer func() { _ = relay.Close(context.Background()) }()

	relayURL, release, err := relay.RegisterInsecureWithHeaders(context.Background(), upstream.URL, nil)
	if err != nil {
		t.Fatal(err)
	}
	retained, ok := relay.Retain(relayURL)
	if !ok {
		t.Fatal("retain of a live registration failed")
	}
	release()
	if got := relay.RegistrationStatus(relayURL); got != RegistrationLive {
		t.Fatalf("status after the original release = %v, want live", got)
	}
	retained()
	if got := relay.RegistrationStatus(relayURL); got != RegistrationAbsent {
		t.Fatalf("status after the retained release = %v, want absent", got)
	}
	if _, ok := relay.Retain("http://127.0.0.1:1/source/missing/stream"); ok {
		t.Fatal("retained a missing registration")
	}
}
