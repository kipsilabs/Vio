package handlers

import (
	"testing"

	"github.com/Silo-Server/silo-server/internal/models"
	"github.com/Silo-Server/silo-server/internal/playback"
)

func TestRepairVirtualReplanSubtitleFileFromPredecessorPlanInventory(t *testing.T) {
	const fileID = 5703383
	effective := &models.MediaFile{
		ID: fileID, FilePath: "virtual://movie/tmdb/656908?result=bba77e8da202227e04dfe2bb",
		Container: "virtual", AudioTracks: []models.AudioTrack{{Index: 1, Codec: "eac3", Channels: 6}},
	}
	source := &models.MediaFile{
		ID: fileID, FilePath: effective.FilePath,
		SubtitleTracks: []models.SubtitleTrack{
			{Index: 2, Language: "eng", Codec: "subrip"},
			{Index: 3, Language: "fre", Codec: "ass"},
		},
	}
	index := 1
	start := playback.StartRequestV3{
		FileID:             fileID,
		SubtitleTrackID:    playback.TrackIDV3(fileID, "subtitle", index),
		SubtitleTrackIndex: &index,
	}

	repaired := repairVirtualReplanSubtitleFileV3(effective, source, start)
	if repaired == nil || repaired.ID != fileID {
		t.Fatalf("repaired file = %+v, want same row %d", repaired, fileID)
	}
	if inventory := playback.BuildSubtitleInventoryV3(repaired, nil); len(inventory) != 2 {
		t.Fatalf("repaired subtitle inventory = %d tracks, want 2", len(inventory))
	}
	if len(effective.SubtitleTracks) != 0 {
		t.Fatalf("repair mutated the caller's row: %+v", effective.SubtitleTracks)
	}

	// A row that already publishes the selected ordinal is left untouched.
	liveWithTracks := *source
	if got := repairVirtualReplanSubtitleFileV3(&liveWithTracks, source, start); got != &liveWithTracks {
		t.Fatalf("live row with the selected track was replaced: %+v", got)
	}

	// An ordinal that neither inventory carries is not repaired.
	missing := 5
	start.SubtitleTrackIndex = &missing
	start.SubtitleTrackID = playback.TrackIDV3(fileID, "subtitle", missing)
	if got := repairVirtualReplanSubtitleFileV3(effective, source, start); got != effective {
		t.Fatalf("out-of-range selection was repaired: %+v", got)
	}

	// Local files never borrow a virtual plan inventory.
	local := *effective
	local.FilePath = "/media/movie/ramayana.mkv"
	zero := 0
	if got := repairVirtualReplanSubtitleFileV3(&local, source, playback.StartRequestV3{FileID: fileID, SubtitleTrackIndex: &zero}); got != &local {
		t.Fatalf("local file was repaired: %+v", got)
	}
}
