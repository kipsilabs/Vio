package releaseidentity_test

import (
	"testing"

	"github.com/Silo-Server/silo-server/internal/virtuallibrary/releaseidentity"
)

func TestCanonicalNameCollapsesFormattingAndCodecSpellings(t *testing.T) {
	equiv := []struct {
		a, b string
	}{
		{"Thunderbolts.2025.1080p.DSNP.WEB-DL.MULTi.DDP5.1.DV.HDR.H.265-DUSKLiGHT",
			"Thunderbolts 2025 1080p DSNP WEB-DL MULTi DDP5 1 DV HDR H 265-DUSKLiGHT"},
		{"14th.2026.1080p.nf.web-dl.ddp5.1.264-flux",
			"14TH.2026.1080p.NF.WEB-DL.DDP5.1.H.264-FLUX"},
		{"Movie.2024.2160p.HEVC-GRP", "Movie.2024.2160p.x265-GRP"},
	}
	for _, tc := range equiv {
		if got, want := releaseidentity.CanonicalName(tc.a), releaseidentity.CanonicalName(tc.b); got != want {
			t.Fatalf("CanonicalName(%q)=%q, want %q from %q", tc.a, got, want, tc.b)
		}
	}
	distinct := [][2]string{
		{"14th.2026.DV.2160p.WEB.h265-GRACE", "14th.2026.DV.2160p.WEB.h265-GRACE-FTP"},
		{"Thunderbolts.2025.iNTERNAL.BluRay.2160p.UHD.MULTi.REMUX.HEVC.10bit.DV.Atmos.DTS-HD.MA.7.1-Aisha", "Thunderbolts.2025.4K.HDR.DV.2160p.BDRemux.Ita.Eng.x265-NAHOM"},
		{"Widows.Bay.S01E01.2160p.ATVP.WEB-DL.DDP5.1.Atmos.DV.HDR.H.265-BLOOM", "Widows.Bay.S01E01.2160p.ATVP.WEB-DL.DDP5.1.Atmos.DV.HDR.H.265-FLUX"},
		{"14th.2026.2160p.WEB.h265-GRACE", "14th.2026.DV.2160p.WEB.h265-GRACE"},
	}
	for _, pair := range distinct {
		if releaseidentity.CanonicalName(pair[0]) == releaseidentity.CanonicalName(pair[1]) {
			t.Fatalf("different releases collapsed: %q and %q", pair[0], pair[1])
		}
	}
}

func TestCanonicalKeySizeBucket(t *testing.T) {
	// Same normalized name and ~1% provider size rounding drift: same release.
	a := releaseidentity.CanonicalKey("14th.2026.DV.2160p.WEB.h265-GRACE", 14_830_000_000)
	b := releaseidentity.CanonicalKey("14th.2026.DV.2160p.WEB.h265-GRACE", 14_990_000_000)
	if a != b {
		t.Fatalf("rounded size drift split release identity: %q vs %q", a, b)
	}
	// Materially different size tiers remain distinct.
	c := releaseidentity.CanonicalKey("14th.2026.2160p.WEB.h265-GRACE", 9_410_000_000)
	if c == a {
		t.Fatalf("different-size releases collapsed: %q", c)
	}
	// Unknown size is not equated to a known bucket by CanonicalKey.
	if releaseidentity.CanonicalKey("Some.Release", 0) == releaseidentity.CanonicalKey("Some.Release", 8_000_000_000) {
		t.Fatal("unknown size collapsed into a known bucket")
	}
}

func TestCanonicalKeySampleGroups(t *testing.T) {
	same := [][2]string{
		{"14TH.2026.1080p.NF.WEB-DL.DDP5.1.H.264.DUAL-BiOMA", "14TH.2026.1080p.NF.WEB-DL.DDP5.1.H.264.DUAL-BiOMA"},
		{"14th.2026.1080p.nf.web-dl.ddp5.1.264-flux", "14TH.2026.1080p.NF.WEB-DL.DDP5.1.H.264-FLUX"},
	}
	for _, tc := range same {
		if releaseidentity.CanonicalKey(tc[0], 4_850_000_000) != releaseidentity.CanonicalKey(tc[1], 4_850_000_000) {
			t.Fatalf("expected same canonical key for %q and %q", tc[0], tc[1])
		}
	}
}
