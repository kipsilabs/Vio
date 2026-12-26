import type { QueryClient } from "@tanstack/react-query";
import { catalogKeys, historyKeys, personKeys, progressKeys, recKeys, sectionKeys } from "./keys";
import { isTerminalItemDetailNotFound } from "./mediaSurfaceRefresh";
import type { Query, QueryClient, QueryFilters } from "@tanstack/react-query";
import { isLibraryLayoutQueryKey } from "@/lib/queryInvalidation";
import {
  catalogKeys,
  historyKeys,
  isTitlePageRecapKey,
  personKeys,
  progressKeys,
  recKeys,
  sectionKeys,
  watchCompanionKeys,
} from "./keys";

const playbackSurfaceFilters: QueryFilters[] = [
  { queryKey: catalogKeys.all },
  { queryKey: progressKeys.all },
  { queryKey: historyKeys.all },
  { queryKey: recKeys.all },
  { queryKey: personKeys.all },
  { queryKey: sectionKeys.homeItemsRoot() },
  {
    queryKey: sectionKeys.libraryRoot(),
    predicate: (query) => !isLibraryLayoutQueryKey(query.queryKey),
  },
  {
    queryKey: watchCompanionKeys.reads(),
    predicate: (query) => isTitlePageRecapKey(query.queryKey),
  },
];

/**
 * Marks playback-derived surfaces stale so the next mounted screen revalidates
 * continue-watching and related rows without a full app refresh.
 */
export async function invalidatePlaybackSurfaceQueries(queryClient: QueryClient) {
  await Promise.all([
    queryClient.invalidateQueries({
      queryKey: catalogKeys.all,
      predicate: (query) => !isTerminalItemDetailNotFound(query),
    }),
    queryClient.invalidateQueries({ queryKey: progressKeys.all }),
    queryClient.invalidateQueries({ queryKey: historyKeys.all }),
    queryClient.invalidateQueries({ queryKey: recKeys.all }),
    queryClient.invalidateQueries({ queryKey: personKeys.all }),
    queryClient.invalidateQueries({ queryKey: sectionKeys.homeItemsRoot() }),
    queryClient.invalidateQueries({ queryKey: sectionKeys.libraryRoot() }),
  ]);
}
