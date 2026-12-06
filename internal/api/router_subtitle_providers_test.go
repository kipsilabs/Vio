package api

import (
	"context"
	"slices"
	"testing"

	"github.com/Silo-Server/silo-server/internal/blobstore"
	"github.com/Silo-Server/silo-server/internal/blobstore/blobstoretest"
	"github.com/Silo-Server/silo-server/internal/subtitles"
)

type fakeSubtitleProviderConfigs struct {
	configs []subtitles.ProviderConfig
	err     error
}

func (f fakeSubtitleProviderConfigs) ListProviderConfigs(context.Context) ([]subtitles.ProviderConfig, error) {
	return f.configs, f.err
}

func TestRegisterSubtitleProvidersRegistersUsableOnes(t *testing.T) {
	manager := subtitles.NewManager(nil, blobstore.NewByteStore(blobstoretest.New()))
	registerSubtitleProviders(context.Background(), fakeSubtitleProviderConfigs{configs: []subtitles.ProviderConfig{
		{ProviderName: "opensubtitles", Enabled: true, Username: "user", Password: "pass"},
		{ProviderName: "subdl", Enabled: true, APIKey: "key"},
		{ProviderName: "subsource", Enabled: false, APIKey: "key"},
		{ProviderName: "opensubtitles", Enabled: true, Username: "user"},
	}}, manager)

	got := manager.ProviderNames()
	want := []string{"opensubtitles", "subdl"}
	if !slices.Equal(got, want) {
		t.Fatalf("registered providers = %v, want %v", got, want)
	}
}

func TestRegisterSubtitleProvidersWithoutConfigs(t *testing.T) {
	manager := subtitles.NewManager(nil, blobstore.NewByteStore(blobstoretest.New()))
	registerSubtitleProviders(context.Background(), fakeSubtitleProviderConfigs{}, manager)

	if got := manager.ProviderNames(); len(got) != 0 {
		t.Fatalf("registered providers = %v, want none", got)
	}
}
