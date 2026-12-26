import type { EpisodeListItem } from "@/api/types";
import { useItemEpisodes, useSeasonEpisodes } from "@/hooks/queries/episodes";

/**
 * The episodes playback picks from, for a list read under `libraryId`.
 *
 * With catalog.scope_versions_to_library on, a list read under a library holds
 * only that library's files, but playback uses every version. When an episode
 * shows no file in `episodes`, this also reads the list without the library,
 * and that list decides what plays. `pending` stays true until it arrives (or
 * if it fails), and `episodes` falls back to the scoped list meanwhile.
 */
export function useEpisodePlaybackList(
  itemOrSeriesId: string | undefined,
  libraryOrSeason: number | undefined,
  episodesOrLibrary: EpisodeListItem[] | number | undefined,
  maybeEpisodes?: EpisodeListItem[],
) {
  const oldShape = Array.isArray(episodesOrLibrary);
  const episodes = oldShape ? episodesOrLibrary : (maybeEpisodes ?? []);
  const libraryId = oldShape ? libraryOrSeason : (episodesOrLibrary as number | undefined);
  const needsUnscopedFiles =
    libraryId !== undefined && episodes.some((episode) => (episode.files?.length ?? 0) === 0);
  const oldQuery = useItemEpisodes(
    oldShape && needsUnscopedFiles ? itemOrSeriesId : undefined,
  );
  const seasonQuery = useSeasonEpisodes(
    !oldShape && needsUnscopedFiles ? itemOrSeriesId : undefined,
    !oldShape ? ((libraryOrSeason ?? 0) as number) : 0,
  );
  if (oldShape) {
    return {
      episodes: (needsUnscopedFiles ? oldQuery.data?.episodes : undefined) ?? episodes,
      pending: needsUnscopedFiles && !oldQuery.data,
    };
  }
  return {
    episodes: (needsUnscopedFiles ? seasonQuery.data?.episodes : undefined) ?? episodes,
    pending: needsUnscopedFiles && !seasonQuery.data,
    retry:
      needsUnscopedFiles && !seasonQuery.data && seasonQuery.isError
        ? () => void seasonQuery.refetch()
        : undefined,
  };
}
