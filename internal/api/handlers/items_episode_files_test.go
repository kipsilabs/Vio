package handlers

import (
<<<<<<< HEAD
	"encoding/json"
=======
	"context"
	"fmt"
>>>>>>> upstream/main
	"strings"
	"testing"
	"time"

	"github.com/Silo-Server/silo-server/internal/catalog"
	"github.com/Silo-Server/silo-server/internal/models"
)

// The v2 episode view learns which files ffprobe rejected, while the frozen
// v1 episode JSON stays what it was.
func TestEpisodeFileResponsesCarryUnreadableOffTheV1Wire(t *testing.T) {
	failedAt := time.Now().UTC()
	files := []*models.MediaFile{
		{ID: 1, FilePath: "/library/show/S01E03.mkv", ProbeFailedAt: &failedAt},
		{ID: 2, FilePath: "/library/show/S01E04.mkv", Resolution: "1080p"},
	}
	resp := episodeFileResponses(files, catalog.AccessFilter{})
	if len(resp) != 2 || !resp[0].Unreadable || resp[1].Unreadable {
		t.Fatalf("responses = %+v", resp)
	}
	body, err := json.Marshal(resp)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(body), "nreadable") {
		t.Fatalf("v1 episode files leaked the v2 field: %s", body)
	}
}

// A season list shows a multi-episode file once: an episode the file spans
// leaves the list and its number range and parts move onto the file's first
// episode. It folds only when nothing else plays it: an episode with a file of
// its own stays, and so does one the first episode has a version without.
func TestSeasonListFoldsEpisodesOfMultiEpisodeFiles(t *testing.T) {
	multi := func(id int, first string, start, end int) *models.MediaFile {
		return &models.MediaFile{ID: id, EpisodeID: first, MediaFolderID: 1, Resolution: "1080p", MultiEpisodeStart: start, MultiEpisodeEnd: end}
	}
	single := func(id int, episode string) *models.MediaFile {
		return &models.MediaFile{ID: id, EpisodeID: episode, MediaFolderID: 1, Resolution: "1080p"}
	}
	h := &ItemsHandler{fileRepo: ceilingTestFiles{byEpisode: map[string][]*models.MediaFile{
		"e1": {single(1, "e1")},
		"e2": {multi(2, "e2", 2, 3)},
		"e3": {multi(2, "e2", 2, 3)},
		// E4 has a single-episode version too, which does not play E5.
		"e4": {multi(4, "e4", 4, 5), single(5, "e4")},
		"e5": {multi(4, "e4", 4, 5)},
		// E7 has a file of its own besides the E6-E7 file.
		"e6": {multi(6, "e6", 6, 7)},
		"e7": {multi(6, "e6", 6, 7), single(7, "e7")},
	}}}
	var episodes []*models.Episode
	for n := 1; n <= 7; n++ {
		id := fmt.Sprintf("e%d", n)
		episodes = append(episodes, &models.Episode{ContentID: id, SeasonNumber: 1, EpisodeNumber: n, Title: "Title " + id, Overview: "Overview " + id})
	}

	got := h.buildEpisodeResponses(t.Context(), ItemViewer{}, episodes)
	var ids []string
	for _, ep := range got {
		ids = append(ids, ep.ContentID)
	}
	if strings.Join(ids, ",") != "e1,e2,e4,e5,e6,e7" {
		t.Fatalf("episodes = %v, want e3 folded into e2 only", ids)
	}
	for _, ep := range got {
		wantEnd := 0
		if ep.ContentID == "e2" {
			wantEnd = 3
		}
		if ep.EpisodeNumberEnd != wantEnd {
			t.Errorf("%s episode_number_end = %d, want %d", ep.ContentID, ep.EpisodeNumberEnd, wantEnd)
		}
	}
	parts := got[1].SpannedEpisodes
	if len(parts) != 1 || parts[0].ContentID != "e3" || parts[0].EpisodeNumber != 3 || parts[0].Title != "Title e3" || parts[0].Overview != "Overview e3" {
		t.Fatalf("e2 spanned episodes = %+v, want e3 with its title and overview", parts)
	}
}

// A season list folds by the versions the viewer may play: a multi-episode
// file in a library they cannot open folds nothing, and a version they cannot
// play does not keep a playable multi-episode file from folding.
func TestSeasonListFoldsOnlyFilesTheViewerMayPlay(t *testing.T) {
	file := func(id, folder int, first string, start, end int) *models.MediaFile {
		return &models.MediaFile{ID: id, EpisodeID: first, MediaFolderID: folder, Resolution: "1080p", MultiEpisodeStart: start, MultiEpisodeEnd: end}
	}
	hidden := file(1, 2, "e1", 1, 2)
	playable := file(3, 1, "e3", 3, 4)
	h := &ItemsHandler{fileRepo: ceilingTestFiles{byEpisode: map[string][]*models.MediaFile{
		"e1": {hidden},
		"e2": {hidden},
		"e3": {playable, file(4, 2, "e3", 0, 0)},
		"e4": {playable},
	}}}
	var episodes []*models.Episode
	for n := 1; n <= 4; n++ {
		episodes = append(episodes, &models.Episode{ContentID: fmt.Sprintf("e%d", n), SeasonNumber: 1, EpisodeNumber: n})
	}

	got := h.buildEpisodeResponses(t.Context(), ItemViewer{Access: catalog.AccessFilter{AllowedLibraryIDs: []int{1}}}, episodes)
	var rows []string
	for _, ep := range got {
		rows = append(rows, fmt.Sprintf("%s-%d", ep.ContentID, ep.EpisodeNumberEnd))
	}
	if strings.Join(rows, ",") != "e1-0,e2-0,e3-4" {
		t.Fatalf("rows = %v, want e1 and e2 unfolded and e4 folded into e3", rows)
	}
}
