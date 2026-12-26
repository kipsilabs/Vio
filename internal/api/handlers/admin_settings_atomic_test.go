package handlers

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

type serializedSettingsStore struct {
	mu sync.Mutex

	values map[string]string

	atomicCalls int
	directSets  int
	directBatch int
}

func newSerializedSettingsStore(values map[string]string) *serializedSettingsStore {
	return &serializedSettingsStore{values: values}
}

func (s *serializedSettingsStore) Get(_ context.Context, key string) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.values[key], nil
}

func (s *serializedSettingsStore) GetAll(context.Context) (map[string]string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return cloneSettings(s.values), nil
}

func (s *serializedSettingsStore) Set(_ context.Context, key, value string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.directSets++
	s.values[key] = value
	return nil
}

func (s *serializedSettingsStore) SetMany(_ context.Context, values map[string]string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.directBatch++
	for key, value := range values {
		s.values[key] = value
	}
	return nil
}

func (s *serializedSettingsStore) UpdateAtomic(
	_ context.Context,
	update func(current map[string]string) (map[string]string, error),
) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.atomicCalls++

	// Widen the race window: a handler that reads outside this capability would
	// allow both prospective snapshots to validate against the same state.
	time.Sleep(10 * time.Millisecond)
	writes, err := update(cloneSettings(s.values))
	if err != nil {
		return err
	}
	for key, value := range writes {
		s.values[key] = value
	}
	return nil
}

func cloneSettings(values map[string]string) map[string]string {
	cloned := make(map[string]string, len(values))
	for key, value := range values {
		cloned[key] = value
	}
	return cloned
}

func TestAdminSettingsAtomicUpdateSerializesCrossFieldValidation(t *testing.T) {
	store := newSerializedSettingsStore(map[string]string{
		"auth.access_token_expiry":  "8h",
		"auth.refresh_token_expiry": "30d",
	})
	handler := &AdminHandler{SettingsRepo: store}
	start := make(chan struct{})
	responses := make(chan *httptest.ResponseRecorder, 2)

	run := func(body string) {
		<-start
		req := httptest.NewRequest(http.MethodPut, "/admin/settings", strings.NewReader(body))
		rec := httptest.NewRecorder()
		handler.HandleUpdateSettings(rec, req)
		responses <- rec
	}
	go run(`{"values":{"auth.access_token_expiry":"48h"}}`)
	go run(`{"values":{"auth.refresh_token_expiry":"24h"}}`)
	close(start)

	first := <-responses
	second := <-responses
	okCount := 0
	badRequestCount := 0
	for _, response := range []*httptest.ResponseRecorder{first, second} {
		switch response.Code {
		case http.StatusOK:
			okCount++
		case http.StatusBadRequest:
			badRequestCount++
		default:
			t.Fatalf("unexpected status = %d body=%s", response.Code, response.Body.String())
		}
	}
	if okCount != 1 || badRequestCount != 1 {
		t.Fatalf("statuses = [%d, %d], want one 200 and one 400", first.Code, second.Code)
	}

	current, err := store.GetAll(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if err := validateProspectiveAdminSettings(current, false); err != nil {
		t.Fatalf("serialized final settings are invalid: %v; values=%#v", err, current)
	}
	if store.atomicCalls != 2 {
		t.Fatalf("atomic calls=%d, want 2", store.atomicCalls)
	}
}
