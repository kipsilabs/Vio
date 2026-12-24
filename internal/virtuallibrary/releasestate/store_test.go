package releasestate

import (
	"context"
	"testing"
	"time"
)

func TestCompletedIsStickyAndWinsOverFailedAndDownloading(t *testing.T) {
	store := New(nil, nil)
	ctx := context.Background()
	now := time.Now()
	store.RecordObservation(ctx, Observation{
		ProviderKey: "14TH.2026.1080p.NF.WEB-DL.DDP5.1.H.264-FLUX",
		ReleaseName: "14TH.2026.1080p.NF.WEB-DL.DDP5.1.H.264-FLUX",
		Size:        4_850_000_000,
		State:       StateCompleted,
		Source:      "probe",
		At:          now,
	})
	// A later failed posting from another indexer must not downgrade it.
	store.RecordObservation(ctx, Observation{
		ProviderKey: "14th.2026.1080p.nf.web-dl.ddp5.1.264-flux",
		ReleaseName: "14th.2026.1080p.nf.web-dl.ddp5.1.264-flux",
		Size:        4_900_000_000,
		State:       StateFailed,
		Source:      "altmount",
		At:          now.Add(time.Hour),
	})
	store.RecordObservation(ctx, Observation{
		ProviderKey: "14TH.2026.1080p.NF.WEB-DL.DDP5.1.H.264-FLUX",
		ReleaseName: "14TH.2026.1080p.NF.WEB-DL.DDP5.1.H.264-FLUX",
		Size:        4_850_000_000,
		State:       StateDownloading,
		Source:      "altmount",
		At:          now.Add(2 * time.Hour),
	})
	// Same release under the provider's .264/H.264 spelling shares state.
	if !store.Completed("14th.2026.1080p.nf.web-dl.ddp5.1.264-flux", 4_900_000_000) {
		t.Fatal("canonical equivalent provider key did not see completed release state")
	}
	if state, known := store.Lookup("14TH.2026.1080p.NF.WEB-DL.DDP5.1.H.264-FLUX", 4_850_000_000); !known || state != StateCompleted {
		t.Fatalf("state = %q known=%v, want completed", state, known)
	}
}

func TestFailedDoesNotBeatCompletedEvenWhenNewer(t *testing.T) {
	store := New(nil, nil)
	now := time.Now()
	store.RecordObservation(context.Background(), Observation{
		ProviderKey: "Movie.2024.1080p.WEB-DL.x264-GRP",
		State:       StateCompleted,
		Source:      "playback",
		At:          now,
	})
	store.RecordObservation(context.Background(), Observation{
		ProviderKey: "Movie.2024.1080p.WEB-DL.x264-GRP",
		State:       StateFailed,
		Source:      "altmount",
		At:          now.Add(time.Minute),
	})
	if !store.Completed("Movie.2024.1080p.WEB-DL.x264-GRP", 0) {
		t.Fatal("completed release was downgraded to failed")
	}
}

func TestCompletedDoesNotExpire(t *testing.T) {
	store := New(nil, nil)
	old := time.Now().AddDate(-3, 0, 0)
	store.RecordObservation(context.Background(), Observation{
		ProviderKey: "Old.Movie.2020.2160p.WEB-DL.HEVC-GRP",
		Size:        14_830_000_000,
		State:       StateCompleted,
		Source:      "probe",
		At:          old,
	})
	if !store.Completed("Old.Movie.2020.2160p.WEB-DL.HEVC-GRP", 14_990_000_000) {
		t.Fatal("completed release expired or failed size-drift match")
	}
	// Materially different size is a different release, not completed.
	if store.Completed("Old.Movie.2020.2160p.WEB-DL.HEVC-GRP", 4_000_000_000) {
		t.Fatal("different size bucket matched completed release")
	}
}

func TestProviderKeysActAsFirstClassAliases(t *testing.T) {
	store := New(nil, nil)
	store.RecordObservation(context.Background(), Observation{
		ProviderKey:  "altmount-release-key-42",
		ProviderKeys: []string{"altmount-release-key-42", "AIO.Streams.Release.2025.1080p-FLUX"},
		ReleaseName:  "The.Movie.2025.1080p.WEB-DL.H.264-FLUX",
		Size:         8_000_000_000,
		State:        StateCompleted,
		Source:       "altmount",
	})
	if !store.Completed("altmount-release-key-42", 0) {
		t.Fatal("provider key alias did not resolve to completed release")
	}
	if !store.Completed("AIO.Streams.Release.2025.1080p-FLUX", 0) {
		t.Fatal("second provider alias did not resolve to completed release")
	}
}

func TestEvidenceKeyedByCanonicalReleaseAndVariant(t *testing.T) {
	store := New(nil, nil)
	ctx := context.Background()
	store.RecordEvidence(ctx, "Movie.2024.1080p.WEB-DL.H.264-GRP", 8_000_000_000, "variant-a", []byte(`{"audio":"eac3"}`))
	if payload, ok := store.LookupEvidence("movie 2024 1080p web dl x264 grp", 8_100_000_000, "variant-a"); !ok || string(payload) != `{"audio":"eac3"}` {
		t.Fatalf("canonical release/variant evidence lookup failed: ok=%v payload=%q", ok, payload)
	}
	if _, ok := store.LookupEvidence("Movie.2024.1080p.WEB-DL.H.264-GRP", 8_000_000_000, "variant-b"); ok {
		t.Fatal("evidence leaked across variants")
	}
}
