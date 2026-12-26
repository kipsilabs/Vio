import { useCallback, useEffect, useRef, useState } from "react";
import { Link, useSearchParams } from "react-router";
import { Cable, Flame, History, RefreshCw, Search, X } from "lucide-react";

import { PageHeader } from "@/components/page/PageHeader";
import { Card, CardContent, CardHeader, CardTitle } from "@/components/ui/card";
import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from "@/components/ui/select";
import { History, RefreshCw } from "lucide-react";
import {
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from "@/components/ui/table";
import { Skeleton } from "@/components/ui/skeleton";
import { formatRelativeTime } from "@/lib/date";
import { formatDateTime as formatPreferredDateTime } from "@/lib/datetime";
import type { AdminPlaybackHistoryItem } from "@/api/types";
import { useT, type Translate } from "@/i18n";
import type { MessageKey } from "@/locales/keys";

import { episodeCode } from "./admin-users/detail/format";
import { formatDecisionLabel } from "./adminActivityPresentation";

const ALL_USERS = "all";
const ALL_PROFILES = "all";
const ALL_COMPLETION = "all";
const PAGE_SIZE_OPTIONS = ["25", "50", "100"] as const;
const REFRESH_SPINNER_MIN_VISIBLE_MS = 1_000;
// Media types the server sends; others print as sent.
const MEDIA_TYPE_LABELS: Record<string, MessageKey> = {
  movie: "web.admin.history.mediaType.movie",
  episode: "web.admin.history.mediaType.episode",
  series: "web.admin.history.mediaType.series",
};

export default function AdminPlaybackHistory() {
  const t = useT();
  const [searchParams, setSearchParams] = useSearchParams();
  const { data: users = [] } = useAdminUsers();
  const [page, setPage] = useState(0);
  const [pageSize, setPageSize] = useState(25);
  const manualRefreshStartedAtRef = useRef<number | null>(null);
  const [isManualRefreshPending, setIsManualRefreshPending] = useState(false);

  const selectedUser = searchParams.get("user_id") ?? ALL_VALUE;
  const selectedProfile = searchParams.get("profile_id") ?? ALL_VALUE;
  const selectedLibrary = searchParams.get("library_id") ?? ALL_VALUE;
  const selectedMethod = searchParams.get("play_method") ?? ALL_VALUE;
  const selectedCompleted = searchParams.get("completed") ?? ALL_VALUE;
  const selectedLocation = searchParams.get("stream_location") ?? ALL_VALUE;
  const selectedSiloDirect = searchParams.get("media_transport") === "direct";
  const selectedBurnIn = searchParams.get("subtitle_burn_in") === "true";
  const selectedMediaItemId = searchParams.get("media_item_id")?.trim() ?? "";

  // Bind the cursor stack to the effective filter fingerprint so any URL
  // navigation (profile link clicks, Back/Forward, filter edits, page size)
  // immediately starts from page 1 rather than sending a mismatched cursor.
  const filterKey = JSON.stringify([
    selectedUser,
    selectedProfile,
    selectedLibrary,
    selectedMethod,
    selectedCompleted,
    selectedLocation,
    selectedSiloDirect,
    selectedBurnIn,
    selectedMediaItemId,
    selectedSeriesId,
    selectedClientName,
    selectedPlatform,
    selectedCodec,
    selectedReason,
    selectedStartedAfter,
    selectedStartedBefore,
    urlSearch,
    pageSize,
  ]);
  const [cursorState, setCursorState] = useState<{ key: string; stack: string[] }>({
    key: filterKey,
    stack: [],
  });
  const cursorStack = useMemo(
    () => (cursorState.key === filterKey ? cursorState.stack : []),
    [cursorState, filterKey],
  );

  const [searchDraft, setSearchDraft] = useState(urlSearch);
  const [syncedUrlSearch, setSyncedUrlSearch] = useState(urlSearch);
  if (syncedUrlSearch !== urlSearch) {
    setSyncedUrlSearch(urlSearch);
    setSearchDraft(urlSearch);
  }

  useEffect(() => {
    const trimmed = searchDraft.trim();
    if (trimmed === urlSearch) return;
    const timer = window.setTimeout(() => {
      const next = new URLSearchParams(searchParams);
      if (trimmed) {
        next.set("search", trimmed);
      } else {
        next.delete("search");
      }
      setSearchParams(next, { replace: true });
    }, 250);
    return () => window.clearTimeout(timer);
  }, [searchDraft, urlSearch, searchParams, setSearchParams]);

  const selectedUserId = selectedUser !== ALL_VALUE ? Number(selectedUser) : undefined;
  const selectedLibraryId = selectedLibrary !== ALL_VALUE ? Number(selectedLibrary) : undefined;
  const activeCursor = cursorStack.length > 0 ? cursorStack[cursorStack.length - 1] : undefined;

  const history = useAdminPlaybackHistoryPage({
    userId: selectedUserId,
    profileId: selectedProfile !== ALL_PROFILES ? selectedProfile : undefined,
    mediaItemId: selectedMediaItemId || undefined,
    completed:
      selectedCompleted === "true" || selectedCompleted === "false" ? selectedCompleted : "all",
    streamLocation:
      selectedLocation === "local" || selectedLocation === "remote" ? selectedLocation : "all",
    mediaTransport: selectedSiloDirect ? "direct" : "all",
    subtitleBurnIn: selectedBurnIn ? "true" : "all",
    clientName: selectedClientName || undefined,
    devicePlatform: selectedPlatform || undefined,
    sourceVideoCodec: selectedCodec || undefined,
    adaptationReason: selectedReason || undefined,
    startedAfter: selectedStartedAfter || undefined,
    startedBefore: selectedStartedBefore || undefined,
    search: urlSearch || undefined,
    cursor: activeCursor,
    limit: pageSize,
  });
  const profiles = useAdminUserProfiles(selectedUserId);
  const { refetch: refetchHistory } = history;

  const refreshHistory = useCallback(async () => {
    manualRefreshStartedAtRef.current = Date.now();
    setIsManualRefreshPending(true);
    try {
      await refetchHistory();
    } finally {
      const startedAt = manualRefreshStartedAtRef.current;
      if (startedAt !== null) {
        const elapsed = Date.now() - startedAt;
        const remaining = REFRESH_SPINNER_MIN_VISIBLE_MS - elapsed;
        if (remaining > 0) {
          await delay(remaining);
        }
      }
      manualRefreshStartedAtRef.current = null;
      setIsManualRefreshPending(false);
    }
  }, [refetchHistory]);

  useEffect(() => {
    if (selectedUser === ALL_USERS && selectedProfile !== ALL_PROFILES) {
      const next = new URLSearchParams(searchParams);
      next.delete("profile_id");
      setSearchParams(next, { replace: true });
      return;
    }
    if (
      selectedUser !== ALL_USERS &&
      selectedProfile !== ALL_PROFILES &&
      profiles.data &&
      profiles.data.length > 0 &&
      !profiles.data.some((profile) => profile.id === selectedProfile)
    ) {
      const next = new URLSearchParams(searchParams);
      next.delete("profile_id");
      setSearchParams(next, { replace: true });
    }
  }, [profiles.data, searchParams, selectedProfile, selectedUser, setSearchParams]);

  function updateFilter(key: string, value: string) {
    const next = new URLSearchParams(searchParams);
    if (value === ALL_USERS || value === ALL_PROFILES || value === ALL_COMPLETION) {
      next.delete(key);
    } else {
      next.set(key, value);
    }
    if (key === "user_id") {
      next.delete("profile_id");
    }
    setPage(0);
    setSearchParams(next, { replace: true });
  }

  function resetFilters() {
    setPage(0);
    setSearchParams(new URLSearchParams(), { replace: true });
  }

  const allRows = history.data ?? [];
  const total = allRows.length;
  const paginatedRows = allRows.slice(page * pageSize, (page + 1) * pageSize);
  const activeMediaItemLabel = allRows[0] ? historyRowLabel(allRows[0], t) : selectedMediaItemId;

  return (
    <div className="space-y-6 pb-4 sm:pb-6">
      <PageHeader
        title={t("web.admin.history.title")}
        subtitle={t("web.admin.history.subtitle")}
        actions={
          <div className="flex flex-wrap items-center gap-2">
            {selectedMediaItemId && (
              <div className="border-border bg-muted/40 flex items-center gap-2 rounded-md border px-3 py-2 text-xs">
                <span className="text-muted-foreground font-medium">
                  {t("web.admin.history.itemFilterActive")}
                </span>
                <Link
                  to={`/item/${encodeURIComponent(selectedMediaItemId)}`}
                  className="hover:text-primary font-semibold transition-colors hover:underline"
                >
                  {activeMediaItemLabel}
                </Link>
              </div>
            )}

            <Select value={selectedUser} onValueChange={(value) => updateFilter("user_id", value)}>
              <SelectTrigger className="w-[220px]">
                <SelectValue placeholder={t("web.admin.history.filter.allUsers")} />
              </SelectTrigger>
              <SelectContent>
                <SelectItem value={ALL_USERS}>{t("web.admin.history.filter.allUsers")}</SelectItem>
                {users.map((user) => (
                  <SelectItem key={user.id} value={String(user.id)}>
                    {user.username}
                  </SelectItem>
                ))}
              </SelectContent>
            </Select>

            <Select
              value={selectedProfile}
              onValueChange={(value) => updateFilter("profile_id", value)}
              disabled={selectedUser === ALL_USERS}
            >
              <SelectTrigger className="w-[220px]">
                <SelectValue
                  placeholder={
                    selectedUser === ALL_USERS
                      ? t("web.admin.history.filter.chooseUserFirst")
                      : t("web.admin.history.filter.allProfiles")
                  }
                />
              </SelectTrigger>
              <SelectContent>
                <SelectItem value={ALL_PROFILES}>
                  {t("web.admin.history.filter.allProfiles")}
                </SelectItem>
                {(profiles.data ?? []).map((profile) => (
                  <SelectItem key={profile.id} value={profile.id}>
                    {profile.name}
                  </SelectItem>
                ))}
              </SelectContent>
            </Select>

            <Select
              value={selectedCompleted}
              onValueChange={(value) => updateFilter("completed", value)}
            >
              <SelectTrigger className="w-[180px]">
                <SelectValue placeholder={t("web.admin.history.filter.allAttempts")} />
              </SelectTrigger>
              <SelectContent>
                <SelectItem value={ALL_COMPLETION}>
                  {t("web.admin.history.filter.allAttempts")}
                </SelectItem>
                <SelectItem value="true">{t("web.admin.history.filter.completed")}</SelectItem>
                <SelectItem value="false">{t("web.admin.history.filter.partial")}</SelectItem>
              </SelectContent>
            </Select>

            <Button variant="outline" size="sm" onClick={resetFilters}>
              {t("web.admin.history.filter.reset")}
            </Button>
            <Button
              variant="outline"
              size="sm"
              className="min-w-[8.25rem] justify-center"
              onClick={() => {
                void refreshHistory();
              }}
              disabled={isManualRefreshPending}
              aria-busy={isManualRefreshPending}
            >
              <RefreshCw
                className={`h-3.5 w-3.5 ${isManualRefreshPending ? "animate-spin" : ""}`}
              />
              {isManualRefreshPending
                ? t("web.admin.activity.page.refreshing")
                : t("web.admin.activity.page.refresh")}
            </Button>
          </div>
        }
      />

      {/* Multi-facet Filter Bar */}
      <div className="surface-panel space-y-3 rounded-2xl border-0 p-3.5">
        <div className="flex flex-wrap items-center gap-2">
          <div className="relative min-w-[220px] flex-1">
            <Search className="text-muted-foreground pointer-events-none absolute start-2.5 top-1/2 h-3.5 w-3.5 -translate-y-1/2" />
            <Input
              value={searchDraft}
              onChange={(e) => setSearchDraft(e.target.value)}
              placeholder={t("web.admin.history.filter.searchPlaceholder")}
              className="h-9 ps-8 text-xs"
            />
          </div>

          <Select value={selectedUser} onValueChange={(value) => updateFilter("user_id", value)}>
            <SelectTrigger className="h-9 max-w-[14rem] min-w-[8.5rem] text-xs">
              <SelectValue placeholder={t("web.admin.history.filter.allUsers")} />
            </SelectTrigger>
            <SelectContent>
              <SelectItem value={ALL_VALUE}>{t("web.admin.history.filter.allUsers")}</SelectItem>
              {users.map((user) => (
                <SelectItem key={user.id} value={String(user.id)}>
                  {user.username}
                </SelectItem>
              ))}
            </SelectContent>
          </Select>

          <Select
            value={selectedProfile}
            onValueChange={(value) => updateFilter("profile_id", value)}
            disabled={selectedUser === ALL_VALUE}
          >
            <SelectTrigger className="h-9 max-w-[16rem] min-w-[9.5rem] text-xs">
              <SelectValue
                placeholder={
                  selectedUser === ALL_VALUE
                    ? t("web.admin.history.filter.chooseUserFirst")
                    : t("web.admin.history.filter.allProfiles")
                }
              />
            </SelectTrigger>
            <SelectContent>
              <SelectItem value={ALL_VALUE}>{t("web.admin.history.filter.allProfiles")}</SelectItem>
              {missingProfileFallbackLabel ? (
                <SelectItem value={selectedProfile}>{missingProfileFallbackLabel}</SelectItem>
              ) : null}
              {(profiles.data ?? []).map((profile) => (
                <SelectItem key={profile.id} value={profile.id}>
                  {profile.name}
                </SelectItem>
              ))}
            </SelectContent>
          </Select>

          <Select
            value={selectedLibrary}
            onValueChange={(value) => updateFilter("library_id", value)}
          >
            <SelectTrigger className="h-9 max-w-[14rem] min-w-[8.5rem] text-xs">
              <SelectValue placeholder={t("web.admin.history.filter.allLibraries")} />
            </SelectTrigger>
            <SelectContent>
              <SelectItem value={ALL_VALUE}>
                {t("web.admin.history.filter.allLibraries")}
              </SelectItem>
              {libraries.map((lib) => (
                <SelectItem key={lib.id} value={String(lib.id)}>
                  {lib.name}
                </SelectItem>
              ))}
            </SelectContent>
          </Select>

          <Select
            value={selectedMethod}
            onValueChange={(value) => updateFilter("play_method", value)}
          >
            <SelectTrigger className="h-9 max-w-[12rem] min-w-[8rem] text-xs">
              <SelectValue placeholder={t("web.admin.history.filter.allMethods")} />
            </SelectTrigger>
            <SelectContent>
              <SelectItem value={ALL_VALUE}>{t("web.admin.history.filter.allMethods")}</SelectItem>
              <SelectItem value="direct">{t("web.admin.activity.decision.direct")}</SelectItem>
              <SelectItem value="remux">{t("web.admin.activity.decision.remux")}</SelectItem>
              <SelectItem value="transcode">
                {t("web.admin.activity.decision.transcode")}
              </SelectItem>
            </SelectContent>
          </Select>

          <Select
            value={selectedCompleted}
            onValueChange={(value) => updateFilter("completed", value)}
          >
            <SelectTrigger className="h-9 max-w-[12rem] min-w-[8rem] text-xs">
              <SelectValue placeholder={t("web.admin.history.filter.allAttempts")} />
            </SelectTrigger>
            <SelectContent>
              <SelectItem value={ALL_VALUE}>{t("web.admin.history.filter.allAttempts")}</SelectItem>
              <SelectItem value="true">{t("web.admin.history.filter.completed")}</SelectItem>
              <SelectItem value="false">{t("web.admin.history.filter.partial")}</SelectItem>
            </SelectContent>
          </Select>

          <Select
            value={selectedLocation}
            onValueChange={(value) => updateFilter("stream_location", value)}
          >
            <SelectTrigger className="h-9 max-w-[12rem] min-w-[8rem] text-xs">
              <SelectValue placeholder={t("web.admin.history.filter.allLocations")} />
            </SelectTrigger>
            <SelectContent>
              <SelectItem value={ALL_VALUE}>
                {t("web.admin.history.filter.allLocations")}
              </SelectItem>
              <SelectItem value="local">{t("web.admin.history.filter.locationLocal")}</SelectItem>
              <SelectItem value="remote">{t("web.admin.history.filter.locationRemote")}</SelectItem>
            </SelectContent>
          </Select>

          <Button
            type="button"
            variant={selectedSiloDirect ? "secondary" : "outline"}
            size="sm"
            title={t("web.player.routeBadge.siloDirectTitle")}
            aria-pressed={selectedSiloDirect}
            onClick={() =>
              updateFilter("media_transport", selectedSiloDirect ? ALL_VALUE : "direct")
            }
            className="h-9 gap-1.5 text-xs"
          >
            <Cable className="h-3.5 w-3.5" />
            {t("web.player.routeBadge.siloDirect")}
          </Button>

          <Button
            type="button"
            variant={selectedBurnIn ? "secondary" : "outline"}
            size="sm"
            aria-pressed={selectedBurnIn}
            onClick={() => updateFilter("subtitle_burn_in", selectedBurnIn ? ALL_VALUE : "true")}
            className="h-9 gap-1.5 text-xs"
          >
            <Flame className="h-3.5 w-3.5" />
            {t("web.admin.history.filter.burnInOnly")}
          </Button>
        </div>

        {(selectedTitleId || activeChips.length > 0) && (
          <div className="flex flex-wrap items-center gap-2 pt-0.5">
            {selectedTitleId ? (
              <div className="border-border bg-muted/40 inline-flex items-center gap-2 rounded-md border px-2.5 py-1 text-xs">
                <span className="text-muted-foreground font-medium">
                  {t("web.admin.history.itemFilterActive")}
                </span>
                <Link
                  to={`/item/${encodeURIComponent(selectedTitleId)}`}
                  className="hover:text-primary font-semibold transition-colors hover:underline"
                >
                  {activeMediaItemLabel}
                </Link>
                <button
                  type="button"
                  onClick={() => removeFilterKeys(["media_item_id", "series_id"])}
                  aria-label={t("web.admin.history.filter.removeChip", {
                    label: activeMediaItemLabel,
                  })}
                  className="text-muted-foreground hover:text-foreground cursor-pointer"
                >
                  <X className="h-3 w-3" />
                </button>
              </div>
            ) : null}
            {activeChips.map((chip) => (
              <span
                key={chip.key}
                className="border-border bg-muted/40 inline-flex items-center gap-1.5 rounded-md border px-2.5 py-1 text-xs"
              >
                <span>{chip.label}</span>
                <button
                  type="button"
                  onClick={() => removeFilterKeys(chip.removeKeys)}
                  aria-label={t("web.admin.history.filter.removeChip", { label: chip.label })}
                  className="text-muted-foreground hover:text-foreground cursor-pointer"
                >
                  <X className="h-3 w-3" />
                </button>
              </span>
            ))}
          </div>
        )}
      </div>

      <div className="grid grid-cols-1 gap-3 sm:grid-cols-3">
        <InfoCard label={t("web.admin.history.stats.visibleRows")} value={String(allRows.length)} />
        <InfoCard
          label={t("web.admin.history.stats.completed")}
          value={String(allRows.filter((row) => row.completed).length)}
        />
        <InfoCard
          label={t("web.admin.history.stats.partial")}
          value={String(allRows.filter((row) => !row.completed).length)}
        />
      </div>

      <Card className="surface-panel rounded-2xl border-0">
        <CardHeader className="flex flex-row items-center justify-between space-y-0">
          <CardTitle className="text-sm font-bold">
            {t("web.admin.history.recent.heading")}
          </CardTitle>
          <div className="text-muted-foreground text-xs">
            {history.isFetching
              ? t("web.admin.activity.page.refreshing")
              : t("web.admin.history.recent.autoRefreshing")}
          </div>
        </CardHeader>
        <CardContent>
          {history.isLoading ? (
            <div className="space-y-3">
              <Skeleton className="h-10 w-full rounded-lg" />
              {Array.from({ length: 5 }).map((_, i) => (
                <Skeleton key={i} className="h-12 w-full rounded-lg" />
              ))}
            </div>
          ) : history.error ? (
            <div className="text-destructive py-8 text-center text-sm">
              {history.error instanceof Error
                ? history.error.message
                : t("web.admin.history.loadError")}
            </div>
          ) : allRows.length === 0 ? (
            <div className="flex flex-col items-center justify-center gap-3 py-12 text-center">
              <History className="text-muted-foreground/50 h-10 w-10" />
              <div className="space-y-1">
                <p className="text-sm font-medium">{t("web.admin.history.empty.title")}</p>
                <p className="text-muted-foreground max-w-sm text-xs">
                  {t("web.admin.history.empty.body")}
                </p>
              </div>
            </div>
          ) : (
            <>
              <div className="overflow-x-auto">
                <Table>
                  <TableHeader>
                    <TableRow>
                      <TableHead>{t("web.admin.history.column.media")}</TableHead>
                      <TableHead>{t("web.admin.history.column.user")}</TableHead>
                      <TableHead>{t("web.admin.history.column.profile")}</TableHead>
                      <TableHead>{t("web.admin.history.column.method")}</TableHead>
                      <TableHead>{t("web.admin.history.column.watchTime")}</TableHead>
                      <TableHead>{t("web.admin.history.column.status")}</TableHead>
                      <TableHead>{t("web.admin.history.column.ended")}</TableHead>
                      <TableHead className="text-end">
                        {t("web.admin.history.column.logs")}
                      </TableHead>
                    </TableRow>
                  </TableHeader>
                  <TableBody>
                    {paginatedRows.map((row) => {
                      const watch = watchTime(row);
                      const { title, detail } = historyRowTitle(row, t);
                      const titleBlock = (
                        <>
                          {title}
                          {detail ? (
                            <div className="text-muted-foreground font-normal">{detail}</div>
                          ) : null}
                        </>
                      );
                      const profileLabel = row.profile_name || row.profile_id;
                      return (
                        <TableRow key={row.session_id}>
                          <TableCell>
                            <div className="max-w-[18rem] min-w-[12rem] space-y-1 break-words whitespace-normal">
                              {row.media_item_id ? (
                                <Link
                                  to={`/item/${encodeURIComponent(row.media_item_id)}`}
                                  className="hover:text-primary block font-medium transition-colors hover:underline"
                                >
                                  {titleBlock}
                                </Link>
                              ) : (
                                <div className="font-medium">{titleBlock}</div>
                              )}
                              <div className="text-muted-foreground text-xs">
                                {t("web.admin.history.row.meta", {
                                  media_type: mediaTypeLabel(row.media_type, t),
                                  session: row.session_id.slice(0, 8),
                                })}
                              </div>
                            </div>
                          </TableCell>
                          <TableCell>
                            <Link
                              to={`/admin/users/${row.user_id}`}
                              className="hover:text-primary font-medium transition-colors hover:underline"
                            >
                              {row.username ||
                                t("web.admin.activity.userFallback", { id: row.user_id })}
                            </Link>
                          </TableCell>
                          <TableCell>
                            <div className="space-y-1">
                              <Link
                                to={`/admin/history?user_id=${row.user_id}&profile_id=${encodeURIComponent(row.profile_id)}`}
                                className="hover:text-primary block transition-colors hover:underline"
                              >
                                {profileLabel}
                              </Link>
                              <div className="text-muted-foreground text-xs">{row.profile_id}</div>
                            </div>
                          </TableCell>
                          <TableCell>
                            <Badge variant="secondary">
                              {formatDecisionLabel(row.play_method)}
                            </Badge>
                          </TableCell>
                          <TableCell>
                            <div className="space-y-1">
                              <div
                                title={
                                  watch.estimated
                                    ? t("web.admin.history.row.estimatedTitle")
                                    : undefined
                                }
                              >
                                {watch.estimated
                                  ? t("web.admin.history.row.estimatedDuration", {
                                      duration: formatDuration(watch.seconds, t),
                                    })
                                  : formatDuration(watch.seconds, t)}
                              </div>
                              <div className="text-muted-foreground text-xs">
                                {t("web.admin.history.row.ofDuration", {
                                  duration: formatDuration(row.duration_seconds, t),
                                })}
                              </div>
                            </div>
                          </TableCell>
                          <TableCell>
                            <Badge variant={row.completed ? "default" : "outline"}>
                              {row.completed
                                ? t("web.admin.history.row.completed")
                                : t("web.admin.history.row.partial")}
                            </Badge>
                          </TableCell>
                          <TableCell>
                            <div className="space-y-1">
                              <div>{formatDateTime(row.ended_at)}</div>
                              <div className="text-muted-foreground text-xs">
                                {t("web.admin.history.row.started", {
                                  time: formatRelative(row.started_at),
                                })}
                              </div>
                            </div>
                          </TableCell>
                          <TableCell className="text-end">
                            <div className="flex justify-end gap-3">
                              <Link
                                to={`/admin/logs?playback_session_id=${encodeURIComponent(row.session_id)}&focus=playback`}
                                className="text-primary text-sm font-medium"
                              >
                                {t("web.admin.activity.row.viewLogs")}
                              </Link>
                              <Link
                                to={`/admin/logs?playback_session_id=${encodeURIComponent(row.session_id)}&focus=playback&component=ffmpeg`}
                                className="text-primary text-sm"
                              >
                                {t("web.admin.activity.row.ffmpegLogs")}
                              </Link>
                            </div>
                          </TableCell>
                        </TableRow>
                      );
                    })}
                  </TableBody>
                </Table>
              </div>
              {total > 0 && (
                <div className="flex items-center justify-between px-2 py-4">
                  <div className="flex items-center gap-4">
                    <span className="text-muted-foreground text-sm">
                      {t("web.admin.history.pagination.range", {
                        from: page * pageSize + 1,
                        to: Math.min((page + 1) * pageSize, total),
                        total: total,
                      })}
                    </span>
                    <Select
                      value={String(pageSize)}
                      onValueChange={(v) => {
                        setPageSize(Number(v));
                        setPage(0);
                      }}
                    >
                      <SelectTrigger className="h-8 min-w-[100px]">
                        <SelectValue />
                      </SelectTrigger>
                      <SelectContent>
                        {PAGE_SIZE_OPTIONS.map((size) => (
                          <SelectItem key={size} value={size}>
                            {t("web.admin.history.pagination.pageSize", { count: Number(size) })}
                          </SelectItem>
                        ))}
                      </SelectContent>
                    </Select>
                  </div>
                  <div className="flex gap-2">
                    <Button
                      variant="outline"
                      size="sm"
                      onClick={() => setPage((p) => p - 1)}
                      disabled={page === 0}
                    >
                      {t("web.admin.history.pagination.previous")}
                    </Button>
                    <Button
                      variant="outline"
                      size="sm"
                      onClick={() => setPage((p) => p + 1)}
                      disabled={(page + 1) * pageSize >= total}
                    >
                      {t("web.admin.history.pagination.next")}
                    </Button>
                  </div>
                </div>
              )}
            </>
          )}
        </CardContent>
      </Card>
    </div>
  );
}

/**
 * An episode leads with its series title, with "S02E04 · Episode title" as the
 * detail line. A row without a series title keeps its own title.
 */
function historyRowTitle(
  row: AdminPlaybackHistoryItem,
  t: Translate,
): { title: string; detail: string } {
  if (row.series_title) {
    // A pilot named after its show would otherwise repeat the series title.
    const episodeTitle = row.media_title === row.series_title ? "" : row.media_title;
    const detail = [episodeCode(row.season_number, row.episode_number), episodeTitle]
      .filter(Boolean)
      .join(" · ");
    return { title: row.series_title, detail };
  }
  return {
    title:
      row.media_title ||
      row.media_item_id ||
      t("web.common.activity.title.file", { id: row.media_file_id }),
    detail: "",
  };
}

function historyRowLabel(row: AdminPlaybackHistoryItem, t: Translate): string {
  const { title, detail } = historyRowTitle(row, t);
  return detail ? `${title} · ${detail}` : title;
}

function InfoCard({ label, value }: { label: string; value: string }) {
  return (
    <div className="surface-panel rounded-2xl border-0 p-4">
      <div className="text-muted-foreground text-[11px] font-medium">{label}</div>
      <div className="mt-1 text-2xl font-extrabold tracking-tight">{value}</div>
    </div>
  );
}

// Measured watch time, or for a play recorded before it was measured the
// server's estimate: the end position capped at the session's length.
function watchTime(row: AdminPlaybackHistoryItem) {
  if (row.played_seconds !== null) return { seconds: row.played_seconds, estimated: false };
  const elapsed = (Date.parse(row.ended_at) - Date.parse(row.started_at)) / 1000;
  const capped = Number.isFinite(elapsed)
    ? Math.min(row.watched_seconds, Math.max(elapsed, 0))
    : row.watched_seconds;
  return { seconds: Math.max(capped, 0), estimated: true };
}

function mediaTypeLabel(mediaType: string, t: Translate): string {
  if (!mediaType) return t("web.admin.history.mediaType.unknown");
  const key = MEDIA_TYPE_LABELS[mediaType];
  return key ? t(key) : mediaType;
}

function formatDuration(seconds: number | null, t: Translate) {
  if (!seconds || Number.isNaN(seconds)) return t("web.admin.history.duration.none");
  const rounded = Math.max(0, Math.floor(seconds));
  const hours = Math.floor(rounded / 3600);
  const minutes = Math.floor((rounded % 3600) / 60);
  const secs = rounded % 60;

  if (hours > 0) {
    return t("web.admin.history.duration.hoursMinutes", {
      hours: hours,
      minutes: minutes,
    });
  }
  if (minutes > 0) {
    return t("web.admin.history.duration.minutesSeconds", {
      minutes: minutes,
      seconds: secs,
    });
  }
  return t("web.admin.history.duration.seconds", { seconds: secs });
}

function formatDateTime(value: string) {
  const date = new Date(value);
  if (Number.isNaN(date.getTime())) return value;
  return formatPreferredDateTime(date);
}

function formatRelative(value: string) {
  return formatRelativeTime(value, { rounding: "floor" }) ?? value;
}

function delay(ms: number) {
  return new Promise<void>((resolve) => {
    window.setTimeout(resolve, ms);
  });
}
