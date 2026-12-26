import { useCallback } from "react";
import { useMutation, useQuery, useQueries, useQueryClient } from "@tanstack/react-query";
import type { ItemDetail } from "@/api/types";
import { StaleApiRequestContextError, type ProfileRequestContextSnapshot } from "@/api/client";
import { v2, type V2Result } from "@/api/v2/request";
import { catalogKeys, progressKeys } from "./keys";
import { fetchCatalogItemDetail } from "./catalogRead";
import { toast } from "sonner";
import { bumpHomeRefreshSignal } from "@/pages/homeSurfaceRefresh";
import { cancelItemDetailQueries } from "./mediaSurfaceRefresh";
import { dropInactiveWatchDetail } from "./mediaSurfaceRefresh";
import { invalidateMediaSurfaceQueries } from "./mediaSurfaceRefresh";
import { removeItemFromHomeSectionCaches } from "./mediaSurfaceRefresh";
import { updateCatalogItemDetail } from "./mediaSurfaceRefresh";

interface ContinueWatchingOptions {
  enabled?: boolean;
}

/** The first page of the profile's progress list as the v2 contract returns it. */
export type ProgressList = V2Result<"GET /api/v2/progress">;
export type ProgressListEntry = ProgressList["items"][number];

export function useProgressList(libraryId?: number, options?: ContinueWatchingOptions) {
  return useQuery({
    queryKey: progressKeys.list("in_progress", libraryId),
    queryFn: () =>
      v2("GET /api/v2/progress", {
        query: {
          status: "in_progress",
          limit: 20,
          library_id: libraryId ? String(libraryId) : undefined,
        },
      }),
    enabled: options?.enabled ?? true,
  });
}

export interface ContinueWatchingItem {
  progress: ProgressListEntry;
  detail: ItemDetail | undefined;
  isLoading: boolean;
}

export function useContinueWatching(
  libraryId?: number,
  options?: ContinueWatchingOptions,
): {
  items: ContinueWatchingItem[];
  isLoading: boolean;
} {
  const enabled = options?.enabled ?? true;
  const { data: progressData, isLoading: progressLoading } = useProgressList(libraryId, {
    enabled,
  });

  const entries = progressData?.items ?? [];

  // The player's On Deck row draws these details as cards, so it keeps its own
  // card-width copy under a longer key than the detail page's; invalidating the
  // item's detail still reaches it.
  const detailQueries = useQueries({
    queries: entries.map((entry) => ({
      queryKey: [...catalogKeys.itemDetail(entry.media_item_id), "on-deck"],
      queryFn: ({ signal }) =>
        fetchCatalogItemDetail(entry.media_item_id, undefined, { signal }, "onDeck"),
      enabled: enabled && !!entry.media_item_id,
      staleTime: 2 * 60 * 1000,
    })),
  });

  const items: ContinueWatchingItem[] = entries.map((entry, i) => ({
    progress: entry,
    detail: detailQueries[i]?.data,
    isLoading: detailQueries[i]?.isLoading ?? true,
  }));

  return {
    items,
    isLoading: enabled && progressLoading,
  };
}

interface ReportMediaProgressVars {
  contentId: string;
  positionSeconds: number;
  durationSeconds: number;
  forceOverwrite?: boolean;
}

// The mutation cache keeps a report's variables after it settles. The captured
// session holds tokens that must not stay there, so it is kept beside them.
const reportContexts = new WeakMap<ReportMediaProgressVars, ProfileRequestContextSnapshot>();

/**
 * Returns a function that saves a position for the profile that listened,
 * captured with the position. Null, when no session can carry it, refuses the
 * write: it must not go out as whoever is active when it is sent.
 */
export function useReportMediaProgress() {
  const queryClient = useQueryClient();
  const { mutate } = useMutation({
    mutationFn: async (report: ReportMediaProgressVars) => {
      const { contentId, positionSeconds, durationSeconds, forceOverwrite = true } = report;
      const profileContext = reportContexts.get(report);
      if (!profileContext) throw new StaleApiRequestContextError();
      const result = await v2("POST /api/v2/sync/progress", {
        profileContext,
        body: {
          items: [
            {
              media_item_id: contentId,
              position_ms: Math.round(positionSeconds * 1000),
              duration_ms: Math.round(durationSeconds * 1000),
              force_overwrite: forceOverwrite,
            },
          ],
        },
      });
      const failed = result.items.find((item) => item.status === "failure");
      if (failed?.status === "failure") throw new Error(failed.failure.detail);
      return result;
    },
    onSuccess: (_data, variables) => {
      // Progress genuinely changed → refresh progress-derived surfaces
      // (continue-watching etc.). Scope the catalog invalidation to THIS item's
      // detail rather than all of `catalog`: a progress report fires every ~10s
      // during playback, and invalidating catalogKeys.all refetched every active
      // browse/detail query — including the large audiobook author/narrator
      // group lists — on every tick.
      queryClient.invalidateQueries({ queryKey: progressKeys.all });
      queryClient.invalidateQueries({
        queryKey: catalogKeys.itemDetail(variables.contentId),
      });
    },
  });
  return useCallback(
    (report: ReportMediaProgressVars, profileContext: ProfileRequestContextSnapshot | null) => {
      if (profileContext) reportContexts.set(report, profileContext);
      mutate(report);
    },
    [mutate],
  );
}

/**
 * Clears the acting profile's resume position on a movie or episode, keeping
 * its watched state and watch history (issue #2134). The item leaves Continue
 * Watching at once, and its cached watch detail is dropped so playing it next
 * starts from the beginning instead of a stale resume point.
 */
export function useClearResumePosition() {
  const queryClient = useQueryClient();
  return useMutation({
    mutationFn: ({ contentId }: ClearResumePositionVars) =>
      v2("DELETE /api/v2/progress/{media_item_id}/position", {
        path: { media_item_id: contentId },
      }),
    onError: (error) => {
      toast.error(error instanceof Error ? error.message : "Failed to reset progress");
    },
    onSuccess: async (_data, { contentId }) => {
      await cancelItemDetailQueries(queryClient, contentId);
      updateCatalogItemDetail(queryClient, contentId, (detail) =>
        detail.user_data
          ? {
              ...detail,
              user_data: { ...detail.user_data, position_seconds: 0, is_in_progress: false },
            }
          : detail,
      );
      removeItemFromHomeSectionCaches(queryClient, contentId, "continue_watching");
      bumpHomeRefreshSignal(queryClient);
      toast.success("Progress reset");
      // The next play must start from the beginning, not the cached position.
      const knownRelatedIds = dropInactiveWatchDetail(queryClient, contentId);
      await invalidateMediaSurfaceQueries(queryClient, {
        itemId: contentId,
        skipSimilarItems: true,
        knownRelatedIds,
      });
      bumpHomeRefreshSignal(queryClient);
    },
  });
}

/**
 * The detail page's Reset Progress action: offered for a movie or episode with
 * a resume position, otherwise undefined.
 */
export function useResetProgressAction(
  item: Pick<ItemDetail, "content_id" | "type" | "user_data">,
): (() => void) | undefined {
  const { mutate } = useClearResumePosition();
  const contentId = item.content_id;
  const reset = useCallback(() => mutate({ contentId }), [contentId, mutate]);
  // Leaf detail also carries the season counters, so read the position itself.
  const userData = item.user_data;
  const position =
    userData && "position_seconds" in userData ? (userData.position_seconds ?? 0) : 0;
  const hasResumePosition = (item.type === "movie" || item.type === "episode") && position > 0;
  return hasResumePosition ? reset : undefined;
}

interface ClearResumePositionVars {
  contentId: string;
}
