package catalog

import "fmt"

const (
	episodeLabelsColumn   = "episode_labels"
	releaseDateTextColumn = columnReleaseDate + "::text"
)

// EpisodeAliasExclusionSQL drops an episode row that is only a layout alias.
// The expression is a fixed column or a package-owned alias, never caller input.
func EpisodeAliasExclusionSQL(episodeIDExpr string) string {
	return fmt.Sprintf(`NOT EXISTS (
		SELECT 1
		FROM episode_aliases ea
		WHERE ea.alias_episode_id = %s
	)`, episodeIDExpr)
}
