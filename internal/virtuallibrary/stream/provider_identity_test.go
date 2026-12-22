package stream

import "testing"

func TestCandidateDisplayNameDoesNotAppendSize(t *testing.T) {
	first := StreamCandidate{Name: "AIO", Title: "Release 1.00 GB", URL: "https://provider.example/one.mkv"}
	second := StreamCandidate{Name: "AIO", Title: "Release 2.00 GB", URL: "https://provider.example/two.mkv"}
	for _, candidate := range []StreamCandidate{first, second} {
		ParseStreamDetails(&candidate)
		want := candidate.Name + "\n" + candidate.Title
		if got := CandidateDisplayName(candidate); got != want {
			t.Fatalf("display name = %q, want %q without an appended size", got, want)
		}
		if candidate.FileSize == 0 {
			t.Fatal("size metadata must still be parsed")
		}
	}
	if CandidateVariantID(first) == CandidateVariantID(second) {
		t.Fatal("distinct versions must not share a variant ID")
	}
}

// TestCandidateVideoHashAcceptsInfoHashAndHint pins the fallback order for the
// provider-declared content hash: the explicit Stremio behaviorHints.videoHash
// wins, and a torrent infoHash is the durable alternative an addon like AltMount
// sends instead. Both identify the same bytes across a result renumbering.
func TestCandidateVideoHashAcceptsInfoHashAndHint(t *testing.T) {
	hashOnly := StreamCandidate{}
	hashOnly.BehaviorHints.VideoHash = "HINT-HASH"
	if got := CandidateVideoHash(hashOnly); got != "HINT-HASH" {
		t.Fatalf("videoHash tier = %q, want the hint", got)
	}

	infoOnly := StreamCandidate{InfoHash: "abc123"}
	if got := CandidateVideoHash(infoOnly); got != "abc123" {
		t.Fatalf("infoHash fallback = %q, want the infoHash", got)
	}

	both := StreamCandidate{InfoHash: "abc123"}
	both.BehaviorHints.VideoHash = "HINT-HASH"
	if got := CandidateVideoHash(both); got != "HINT-HASH" {
		t.Fatalf("both tiers = %q, want the explicit hint to win", got)
	}

	if got := CandidateVideoHash(StreamCandidate{}); got != "" {
		t.Fatalf("no hash = %q, want empty", got)
	}
}

// TestParseStreamMetadataUsesVideoSizeHint proves a provider that declares only
// behaviorHints.videoSize still yields a size tier, so its name+size identity is
// re-matchable without size text in the title.
func TestParseStreamMetadataUsesVideoSizeHint(t *testing.T) {
	candidate := StreamCandidate{Name: "My.Movie.2024.1080p", Title: "My.Movie.2024.1080p"}
	candidate.BehaviorHints.VideoSize = 8_500_000_000
	ParseStreamDetails(&candidate)
	if candidate.FileSize != 8_500_000_000 {
		t.Fatalf("FileSize = %d, want the videoSize hint", candidate.FileSize)
	}

	// A parseable size text wins over the hint, because the parsed value is the
	// one the dedup chain already compares against.
	text := StreamCandidate{Name: "My.Movie.2024.1080p 4.00 GB", Title: "My.Movie.2024.1080p 4.00 GB"}
	text.BehaviorHints.VideoSize = 8_500_000_000
	ParseStreamDetails(&text)
	if text.FileSize != 4_000_000_000 {
		t.Fatalf("FileSize = %d, want the parsed size text", text.FileSize)
	}
}

// TestCandidateDeclaredSizePrefersParsedSize pins the size accessor used by the
// durable identity tiers when the stream-level size is unset.
func TestCandidateDeclaredSizePrefersParsedSize(t *testing.T) {
	candidate := StreamCandidate{FileSize: 4_000_000_000}
	candidate.BehaviorHints.VideoSize = 8_500_000_000
	if got := CandidateDeclaredSize(candidate); got != 4_000_000_000 {
		t.Fatalf("declared size = %d, want the parsed stream size", got)
	}
	hintOnly := StreamCandidate{}
	hintOnly.BehaviorHints.VideoSize = 8_500_000_000
	if got := CandidateDeclaredSize(hintOnly); got != 8_500_000_000 {
		t.Fatalf("declared size = %d, want the videoSize hint", got)
	}
}

// TestCandidateVariantIDIgnoresAltMountCachedBadge pins the fix for a release
// whose AltMount stream name gains the "⚡ Cached" prefix when its queue item
// completes. The pre-cache and cached listings must hash to one ?result= id so
// persisted virtual rows keep resolving to their own release instead of being
// orphaned and substituted.
func TestCandidateVariantIDIgnoresAltMountCachedBadge(t *testing.T) {
	uncached := StreamCandidate{
		Name:  "AltMount FHD - Veer-Zaara (2004) [1080p]",
		Title: "Veer-Zaara.2004.1080p.AMZN.WEB-DL.DDP5.1.H.264-NINJACENTRAL | 💾 16.77 GB 🌐 NinjaCentral",
		URL:   "http://192.168.1.116:8085/stremio/key/play?release=r2-f85cc",
	}
	uncached.BehaviorHints.Filename = "Veer-Zaara.2004.1080p.AMZN.WEB-DL.DDP5.1.H.264-NINJACENTRAL"
	ParseStreamDetails(&uncached)
	cached := uncached
	cached.Name = "⚡ Cached · " + uncached.Name
	if got, want := CandidateVariantID(cached), CandidateVariantID(uncached); got != want {
		t.Fatalf("cached variant id = %q, want the uncached id %q", got, want)
	}
	// Different releases, or a different leading locale badge, must still not
	// collapse into one identity.
	other := uncached
	other.URL = "http://192.168.1.116:8085/stremio/key/play?release=r2-other"
	other.BehaviorHints.Filename = "Another.Release.1080p-GRP"
	if CandidateVariantID(other) == CandidateVariantID(uncached) {
		t.Fatal("distinct releases share a variant id")
	}
}

// TestCandidateVariantIDIncludesInfoHash proves the ?result= identity is not
// stable across two different releases distinguished only by infoHash.
func TestCandidateVariantIDIncludesInfoHash(t *testing.T) {
	base := StreamCandidate{Name: "Release", Title: "Release", URL: "https://p.example/a.mkv"}
	one := base
	one.InfoHash = "hash-one"
	two := base
	two.InfoHash = "hash-two"
	if CandidateVariantID(one) == CandidateVariantID(two) {
		t.Fatal("two candidates differing only by infoHash share a variant id")
	}
}
