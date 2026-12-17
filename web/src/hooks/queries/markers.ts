import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { toast } from "sonner";
import { t } from "@/i18n";
import type { SetMarkersRequest } from "@/api/types";
import {
  getFileMarkerHistory,
  getFileMarkers,
  getItemMarkers,
  getItemMarkerHistory,
  setFileMarkers,
  setItemMarkers,
} from "@/api/v2/markers";
import { adminKeys, itemKeys } from "@/hooks/queries/keys";

/** Loads the markers + provenance for a catalog item's primary file. */
export function useItemMarkers(itemId: string | undefined, options?: { enabled?: boolean }) {
  return useQuery({
    queryKey: itemKeys.markers(itemId ?? ""),
    queryFn: ({ signal }) => getItemMarkers(itemId ?? "", signal),
    enabled: Boolean(itemId) && (options?.enabled ?? true),
    staleTime: 30_000,
  });
}

/** Sets/clears manual markers on a catalog item's primary file. */
export function useSetItemMarkers(itemId: string | undefined) {
  const queryClient = useQueryClient();
  return useMutation({
    mutationFn: (body: SetMarkersRequest) => setItemMarkers(itemId ?? "", body),
    onSuccess: (data) => {
      toast.success(t("web.common.toast.markers.saved"));
      if (itemId) {
        queryClient.setQueryData(itemKeys.markers(itemId), data);
        // Detail/watch responses embed markers, so refresh them too. Invalidate
        // by the item-scoped prefix (without the trailing libraryId/fileId
        // discriminators) so every cached variant for this item is refreshed.
        void queryClient.invalidateQueries({ queryKey: ["items", "detail", itemId] });
        void queryClient.invalidateQueries({ queryKey: ["items", "watchDetail", itemId] });
        void queryClient.invalidateQueries({ queryKey: adminKeys.markerItemHistory(itemId) });
        void queryClient.invalidateQueries({ queryKey: adminKeys.markerHistoryRoot() });
      }
    },
    onError: (error: unknown) => {
      toast.error(
        error instanceof Error ? error.message : t("web.common.toast.markers.saveFailed"),
      );
    },
  });
}

export function useItemMarkerHistory(
  itemId: string | undefined,
  options?: { enabled?: boolean; limit?: number },
) {
  const limit = options?.limit ?? 25;
  const historyKey = itemId ? adminKeys.markerItemHistory(itemId) : adminKeys.markerItemHistory("");
  return useQuery({
    queryKey: [...historyKey, limit],
    queryFn: ({ signal }) => getItemMarkerHistory(itemId ?? "", limit, signal),
    enabled: Boolean(itemId) && (options?.enabled ?? true),
    staleTime: 30_000,
  });
}

/** Loads the markers of the file the item page is showing. */
export function useFileMarkers(
  itemId: string | undefined,
  fileId: number | undefined,
  options?: { enabled?: boolean },
) {
  return useQuery({
    queryKey: itemKeys.fileMarkers(itemId ?? "", fileId ?? 0),
    queryFn: ({ signal }) => getFileMarkers(fileId ?? 0, signal),
    enabled: Boolean(itemId) && fileId != null && (options?.enabled ?? true),
    staleTime: 30_000,
  });
}

/** Sets/clears manual markers on the displayed file, not the item's default. */
export function useSetFileMarkers(itemId: string | undefined, fileId: number | undefined) {
  const queryClient = useQueryClient();
  return useMutation({
    mutationFn: (body: SetMarkersRequest) => setFileMarkers(fileId ?? 0, body),
    onSuccess: (data) => {
      toast.success(t("web.common.toast.markers.saved"));
      if (itemId && fileId != null) {
        queryClient.setQueryData(itemKeys.fileMarkers(itemId, fileId), data);
        void queryClient.invalidateQueries({ queryKey: ["items", "detail", itemId] });
        void queryClient.invalidateQueries({ queryKey: ["items", "watchDetail", itemId] });
        void queryClient.invalidateQueries({ queryKey: adminKeys.markerItemHistory(itemId) });
        void queryClient.invalidateQueries({ queryKey: adminKeys.markerHistoryRoot() });
      }
    },
    onError: (error: unknown) => {
      toast.error(
        error instanceof Error ? error.message : t("web.common.toast.markers.saveFailed"),
      );
    },
  });
}

export function useFileMarkerHistory(
  itemId: string | undefined,
  fileId: number | undefined,
  options?: { enabled?: boolean; limit?: number },
) {
  const limit = options?.limit ?? 25;
  const historyKey = itemId ? adminKeys.markerItemHistory(itemId) : adminKeys.markerItemHistory("");
  return useQuery({
    queryKey: [...historyKey, "file", fileId ?? 0, limit],
    queryFn: ({ signal }) => getFileMarkerHistory(fileId ?? 0, limit, signal),
    enabled: Boolean(itemId) && fileId != null && (options?.enabled ?? true),
    staleTime: 30_000,
  });
}
