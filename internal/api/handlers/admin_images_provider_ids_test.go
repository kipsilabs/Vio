package handlers

import "github.com/Silo-Server/silo-server/internal/models"

// fakeImageProviderIDs is what the test image services answer for the picker's
// stored-ID lookup: the item's ID at each provider that has one.
func fakeImageProviderIDs(item *models.MediaItem) map[string]string {
	ids := make(map[string]string, 3)
	if item == nil {
		return ids
	}
	if item.TmdbID != "" {
		ids["tmdb"] = item.TmdbID
	}
	if item.TvdbID != "" {
		ids["tvdb"] = item.TvdbID
	}
	if item.ImdbID != "" {
		ids["imdb"] = item.ImdbID
	}
	return ids
}
