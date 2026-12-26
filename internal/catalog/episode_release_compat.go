package catalog

import (
	"strings"
	"time"
)

const (
	EpisodeReleaseUpcoming = "upcoming"
	EpisodeReleaseReleased = "released"
)

func ReleaseStateForAirDate(airDate string) string {
	day, err := time.Parse("2006-01-02", strings.TrimSpace(airDate))
	if err != nil {
		return ""
	}
	if day.After(time.Now().UTC().Truncate(24 * time.Hour)) {
		return EpisodeReleaseUpcoming
	}
	return EpisodeReleaseReleased
}
