import { useMemo, useState } from "react";
import { useParams, useSearchParams } from "react-router";
import { Search, X } from "lucide-react";
import { useAdminUserDevices } from "@/hooks/queries/admin/userActivity";
import { useAdminDeviceAccounts } from "@/hooks/queries/admin/deviceAccounts";
import { useAdminDevices } from "@/hooks/queries/admin/users";
import { LoadMoreOnScroll } from "@/components/LoadMoreOnScroll";
import { PageHeader } from "@/components/page/PageHeader";
import { Button } from "@/components/ui/button";
import { Input } from "@/components/ui/input";
import { Skeleton } from "@/components/ui/skeleton";
import { classifyPlatform, type PlatformKind } from "@/components/admin/deviceOverrides";
import { SEARCH_SHORTCUT_LABEL } from "@/lib/keyboardShortcut";
import { formatAppVersion } from "@/lib/appVersion";
import { useT } from "@/i18n";
import { DeviceScopeControl, FilterRail, FleetPulse } from "./adminDevices/DeviceFilters";
import { AccountDeviceGroup, DeviceGroup } from "./adminDevices/DeviceGroup";
import { DeviceDetailPanel } from "./adminDevices/DeviceDetailPanel";
import {
  accountDevices,
  ageInDays,
  bucketOverrideCount,
  bucketRecency,
  buildGroups,
  detectAnomalies,
  deviceKey,
  fleetStats,
  fleetStatsOfSummary,
  isHdrHint,
  type GroupBy,
  type OverrideRange,
  type RecencyBucket,
  type SavedView,
} from "./adminDevices/fleet";
import { Children } from "react";
import { isValidElement } from "react";
import { useRef } from "react";
import { ReactNode } from "react";
import { Link } from "react-router";
import { AdminDeviceSummary } from "@/api/types";
import { PlatformTile } from "@/components/admin/deviceOverrides";
import { formatRelative } from "@/components/admin/deviceOverrides";
import { platformLabel } from "@/components/admin/deviceOverrides";
import { cn } from "@/lib/utils";
import { numberText } from "@/i18n";
import { MessageKey } from "@/i18n";

export default function AdminDevices() {
  const { userId: userIdParam, deviceId: deviceIdParam } = useParams<{
    userId?: string;
    deviceId?: string;
  }>();
  const [searchParams] = useSearchParams();
  const t = useT();
  const currentUserId = Number(userIdParam ?? 0);
  const currentDeviceId = deviceIdParam ?? "";
  const currentProfileId = searchParams.get("profile");

  // filters
  const [search, setSearch] = useState("");
  const [platforms, setPlatforms] = useState<Set<PlatformKind>>(new Set());
  const [overrideRange, setOverrideRange] = useState<Set<Exclude<OverrideRange, "all">>>(new Set());
  const [recency, setRecency] = useState<Set<Exclude<RecencyBucket, "all">>>(new Set());
  const [activeView, setActiveView] = useState<SavedView | null>(null);
  const [groupBy, setGroupBy] = useState<GroupBy>("user");
  const [overridesOnly, setOverridesOnly] = useState(false);

  const hasAnyFilter =
    activeView !== null ||
    overridesOnly ||
    platforms.size > 0 ||
    overrideRange.size > 0 ||
    recency.size > 0 ||
    search.length > 0;

  // The page opens on the list of users and the server's counts, and loads a
  // user's devices when their group opens. A filter, a search or another
  // grouping needs every device, so the full list loads then. It also stands in
  // when the users can't be read.
  const accounts = useAdminDeviceAccounts();
  const [searchFocused, setSearchFocused] = useState(false);
  const [accountsFailed, setAccountsFailed] = useState(false);
  // Latched while there are no users: a refetch clears the error, and the full
  // list must stay up until it succeeds.
  const accountsMissing = !accounts.data && (accounts.isError || accountsFailed);
  if (accountsMissing !== accountsFailed) setAccountsFailed(accountsMissing);
  const byAccount = !hasAnyFilter && groupBy === "user" && !accountsMissing;
  const fleet = useAdminDevices(!byAccount || searchFocused);
  const devices = useMemo(() => fleet.data ?? [], [fleet.data]);
  const isLoading = byAccount ? accounts.isPending : fleet.isPending;

  // anomaly detection
  const anomalies = useMemo(() => detectAnomalies(devices, t), [devices, t]);
  const scopedDevices = useMemo(
    () => (overridesOnly ? devices.filter((d) => (d.override_count ?? 0) > 0) : devices),
    [devices, overridesOnly],
  );
  const summary = accounts.data?.summary;
  const medians = useMemo(
    () => new Map(summary?.platform_kinds.map((p) => [p.kind, p.median_overrides])),
    [summary],
  );

  // The open device's flag, from its own account's devices until every device is loaded.
  const currentAccount = useAdminUserDevices(currentUserId, byAccount && currentDeviceId !== "");
  const currentAnomaly = useMemo(() => {
    if (!byAccount && fleet.data)
      return anomalies.get(deviceKey(currentUserId, currentDeviceId)) ?? null;
    if (!summary) return null;
    const own = accountDevices(currentAccount.data ?? [], {
      user_id: currentUserId,
      username: "",
      email: "",
    });
    return detectAnomalies(own, t, medians).get(deviceKey(currentUserId, currentDeviceId)) ?? null;
  }, [
    byAccount,
    fleet.data,
    anomalies,
    currentAccount.data,
    currentUserId,
    currentDeviceId,
    summary,
    medians,
    t,
  ]);

  // Header stats cover every device, so they don't change as you filter.
  const stats = useMemo(
    () =>
      summary && (byAccount || !fleet.data)
        ? fleetStatsOfSummary(summary)
        : fleetStats(devices, anomalies),
    [summary, byAccount, fleet.data, devices, anomalies],
  );
  // Facet counts follow the top-level device scope, but not the local facet
  // filters, so each row shows "what would I get inside this scope".
  const facets = useMemo(
    () => (overridesOnly && fleet.data ? fleetStats(scopedDevices, anomalies) : stats),
    [overridesOnly, fleet.data, scopedDevices, anomalies, stats],
  );

  // filter pipeline
  const filteredDevices = useMemo(() => {
    const query = search.trim().toLowerCase();
    return scopedDevices.filter((device) => {
      // saved view
      if (activeView === "anomalies" && !anomalies.has(deviceKey(device.user_id, device.device_id)))
        return false;
      if (activeView === "recent" && (ageInDays(device.last_updated) ?? Infinity) >= 7)
        return false;
      if (activeView === "hdr" && !isHdrHint(device)) return false;
      if (activeView === "subtitle" && (device.override_count ?? 0) < 3) return false;
      if (activeView === "dormant" && (ageInDays(device.last_updated) ?? 0) <= 30) return false;

      // platform
      if (platforms.size > 0 && !platforms.has(classifyPlatform(device.device_platform)))
        return false;

      // override count
      if (
        overrideRange.size > 0 &&
        !overrideRange.has(bucketOverrideCount(device.override_count ?? 0))
      )
        return false;

      // recency
      if (recency.size > 0 && !recency.has(bucketRecency(device.last_updated))) return false;

      // free-text search
      if (query) {
        const profileText = (device.profiles ?? [])
          .map((p) => `${p.profile_name} ${p.profile_id}`)
          .join(" ");
        const haystack = [
          device.device_name,
          device.device_id,
          device.username,
          device.email,
          device.device_platform,
          formatAppVersion(device.client_version, device.client_build),
          profileText,
        ]
          .filter(Boolean)
          .join(" ")
          .toLowerCase();
        if (!haystack.includes(query)) return false;
      }
      return true;
    });
  }, [scopedDevices, anomalies, activeView, platforms, overrideRange, recency, search]);

  // group pivot
  const groups = useMemo(
    () => buildGroups(filteredDevices, groupBy, t),
    [filteredDevices, groupBy, t],
  );

  const shownDevices = byAccount || isLoading ? stats.devices : filteredDevices.length;

  const clearAllFilters = () => {
    setActiveView(null);
    setPlatforms(new Set());
    setOverrideRange(new Set());
    setRecency(new Set());
    setOverridesOnly(false);
    setSearch("");
  };

  return (
    <div className="w-full space-y-5 pb-4 sm:pb-6">
      <PageHeader
        title={t("web.admin.devices.title")}
        subtitle={t("web.admin.devices.subtitle", {
          shortcut: SEARCH_SHORTCUT_LABEL,
          kbd: (chunks) => (
            <kbd className="bg-surface/70 border-border/70 text-foreground/80 inline-flex items-center rounded border px-1.5 py-0.5 font-mono text-[0.65625rem]">
              {chunks}
            </kbd>
          ),
        })}
        actions={
          <div className="relative w-full sm:w-[340px]">
            <Search className="text-muted-foreground absolute start-3 top-1/2 h-4 w-4 -translate-y-1/2" />
            <Input
              className="bg-background/60 h-9 ps-9 pe-9 text-[0.8125rem] text-ellipsis"
              placeholder={t("web.admin.devices.search.placeholder")}
              value={search}
              onChange={(event) => setSearch(event.target.value)}
              // A search needs every device; start loading them before the first key.
              onFocus={() => setSearchFocused(true)}
              onBlur={() => setSearchFocused(false)}
            />
            {search ? (
              <button
                type="button"
                onClick={() => setSearch("")}
                className="text-muted-foreground hover:text-foreground absolute end-2 top-1/2 -translate-y-1/2 rounded p-1 transition-colors"
                aria-label={t("web.admin.devices.search.clear")}
              >
                <X className="h-3.5 w-3.5" />
              </button>
            ) : null}
          </div>
        }
      />

      {/* fleet pulse */}
      {stats.devices > 0 && (
        <FleetPulse stats={stats} groupBy={groupBy} onGroupByChange={setGroupBy} />
      )}

      <div className="flex justify-start">
        <DeviceScopeControl
          overridesOnly={overridesOnly}
          totalDevices={stats.devices}
          devicesWithOverrides={stats.withOverrides}
          onChange={setOverridesOnly}
        />
      </div>

      {/* main 3-pane */}
      <div className="grid gap-4 lg:grid-cols-[200px_minmax(300px,360px)_minmax(0,1fr)] xl:grid-cols-[220px_minmax(320px,380px)_minmax(0,1fr)]">
        {/* filter rail */}
        <FilterRail
          activeView={activeView}
          onViewChange={setActiveView}
          savedViewCounts={facets.savedViews}
          platforms={platforms}
          onPlatformsChange={setPlatforms}
          platformCounts={facets.platforms}
          overrideRange={overrideRange}
          onOverrideRangeChange={setOverrideRange}
          overrideRangeCounts={facets.overrideRanges}
          recency={recency}
          onRecencyChange={setRecency}
          recencyCounts={facets.recency}
          hasAnyFilter={hasAnyFilter}
          onClearAll={clearAllFilters}
        />

        {/* device list */}
        <section className="surface-panel flex flex-col overflow-hidden rounded-xl border-0">
          <div className="border-border/60 text-muted-foreground flex items-center justify-between border-b px-3 py-2.5 text-[0.65625rem] tracking-[0.08em] uppercase">
            <span>
              {shownDevices !== stats.devices
                ? t("web.admin.devices.list.countOfTotal", {
                    count: shownDevices,
                    count_text: shownDevices,
                    total: stats.devices,
                    muted: (chunks) => <span className="text-muted-foreground/80">{chunks}</span>,
                  })
                : t("web.admin.devices.list.count", {
                    count: shownDevices,
                    count_text: shownDevices,
                  })}
            </span>
            {hasAnyFilter && (
              <button
                type="button"
                onClick={clearAllFilters}
                className="hover:text-foreground transition-colors"
              >
                {t("web.admin.devices.list.clearAll")}
              </button>
            )}
          </div>

          <div
            data-device-list
            className="overlay-scroll max-h-[max(calc(100vh-22rem),10rem)] flex-1 overflow-y-auto lg:max-h-[max(calc(100vh-18rem),10rem)]"
          >
            {isLoading ? (
              <div className="space-y-1.5 p-2.5">
                {Array.from({ length: 5 }).map((_, i) => (
                  <Skeleton key={i} className="h-[58px] w-full rounded-md" />
                ))}
              </div>
            ) : !byAccount && fleet.isError && !fleet.data ? (
              <div className="flex flex-col items-center gap-3 px-4 py-14 text-center">
                <p role="alert" className="text-muted-foreground text-sm">
                  {t("web.admin.users.detail.activity.devices.failed")}
                </p>
                <Button variant="outline" size="sm" onClick={() => void fleet.refetch()}>
                  {t("common.retry")}
                </Button>
              </div>
            ) : shownDevices === 0 ? (
              <EmptyFleet hasDevices={stats.devices > 0} onClear={clearAllFilters} />
            ) : byAccount ? (
              <>
                <div className="divide-border/60 divide-y">
                  {accounts.data?.accounts.map((account) => (
                    <AccountDeviceGroup
                      key={account.user_id}
                      account={account}
                      medians={medians}
                      currentUserId={currentUserId}
                      currentDeviceId={currentDeviceId}
                      currentProfileId={currentProfileId}
                      forceOpen={stats.users === 1}
                    />
                  ))}
                </div>
                <LoadMoreOnScroll
                  hasNextPage={accounts.hasNextPage}
                  // Also while the list refreshes: loading a page then would cancel it.
                  isFetchingNextPage={accounts.isFetching}
                  isError={accounts.isFetchNextPageError}
                  onLoadMore={() => void accounts.fetchNextPage()}
                  errorMessage={t("web.admin.users.list.loadFailed")}
                  showSpinner
                />
              </>
            ) : (
              <div className="divide-border/60 divide-y">
                {groups.map((group) => (
                  <DeviceGroup
                    key={`${groupBy}:${group.key}`}
                    group={group}
                    anomalies={anomalies}
                    currentUserId={currentUserId}
                    currentDeviceId={currentDeviceId}
                    currentProfileId={currentProfileId}
                    forceOpen={hasAnyFilter || groups.length === 1}
                  />
                ))}
              </div>
            )}
          </div>
        </section>

        {/* detail */}
        <section className="surface-panel overflow-hidden rounded-xl border-0">
          {currentUserId > 0 && currentDeviceId ? (
            <DeviceDetailPanel
              key={`${currentUserId}:${currentDeviceId}`}
              userId={currentUserId}
              deviceId={currentDeviceId}
              initialProfileId={currentProfileId}
              anomaly={currentAnomaly}
              defaultShowAllSettings={!overridesOnly}
            />
          ) : (
            <EmptyDetail />
          )}
        </section>
      </div>
    </div>
  );
}

function EmptyFleet({ hasDevices, onClear }: { hasDevices: boolean; onClear: () => void }) {
  const t = useT();
  return (
    <div className="flex flex-col items-center gap-3 px-4 py-14 text-center">
      <p className="text-foreground text-sm font-medium">
        {hasDevices
          ? t("web.admin.devices.empty.noMatchTitle")
          : t("web.admin.devices.empty.noDevicesTitle")}
      </p>
      <p className="text-muted-foreground max-w-xs text-[0.78125rem] leading-relaxed">
        {hasDevices
          ? t("web.admin.devices.empty.noMatchBody")
          : t("web.admin.devices.empty.noDevicesBody")}
      </p>
      {hasDevices && (
        <Button variant="outline" size="sm" onClick={onClear}>
          {t("web.admin.devices.empty.clearFilters")}
        </Button>
      )}
    </div>
  );
}

function EmptyDetail() {
  const t = useT();
  return (
    <div className="flex min-h-[420px] flex-col items-center justify-center gap-2 px-6 py-16 text-center">
      <h2 className="text-foreground text-base font-medium">
        {t("web.admin.devices.detail.emptyTitle")}
      </h2>
      <p className="text-muted-foreground max-w-sm text-[0.8125rem] leading-relaxed">
        {t("web.admin.devices.detail.emptyBody")}
      </p>
    </div>
  );
}

/**
 * Flag devices whose override pattern looks unusual relative to their
 * platform peers. We're conservative here — only data we have at the
 * list level (counts, last-update timestamps) — but two real signals:
 *   1. override_count is significantly higher than the platform median
 *   2. device hasn't been touched in 30+ days but still has overrides
 * Deeper per-key divergence detection requires the detail endpoint and
 * is left for a follow-up.
 */
/**
 * Reason a device was flagged anomalous. Carries the actual numbers so the
 * detail pane can show *why* — "6 overrides · 2× iOS median (3)" beats a
 * vague "diverges from platform peers" every time.
 */
export interface DeviceAnomalyReason {
  /** Which signals triggered the flag — both can be true. */
  outlier: boolean;
  stale: boolean;
  /** Override count on this device. */
  overrideCount: number;
  /** Median override count across same-platform peers. */
  platformMedian: number;
  /** Platform classification used for the comparison. */
  platform: PlatformKind;
  /** Days since `last_updated`, rounded down. Null if unknown. */
  staleDays: number | null;
  /** One-line summary suitable for a 2-line readout cell. */
  summary: string;
  /** Longer human explanation, used for tooltips and inline reason text. */
  detail: string;
}

/**
 * A segment of one of the page's segmented controls. The chosen one carries a
 * foreground bar along its bottom edge: a fill alone sits within 1.5:1 of its
 * neighbours, and in high contrast every label is the same colour. Forced
 * colors drops the shadow, so there the label is underlined instead.
 */
function segmentClass(selected: boolean) {
  return selected
    ? "bg-surface-hover text-foreground shadow-[inset_0_-2px_0_var(--foreground)] forced-colors:underline forced-colors:decoration-2 forced-colors:underline-offset-2"
    : "text-muted-foreground hover:bg-surface-hover/40 hover:text-foreground";
}

const POINTER_FOCUS_WINDOW_MS = 1000;

/** Scrolls the device list so its group's sticky header no longer covers `row`. */
function revealRowUnderHeader(row: HTMLElement) {
  const header = row.closest("section")?.querySelector("header");
  const list = row.closest<HTMLElement>("[data-device-list]");
  if (!header || !list) return;
  const overlap = header.getBoundingClientRect().bottom - row.getBoundingClientRect().top;
  if (overlap > 0) list.scrollTop -= overlap;
}

function OverrideGauge({ count, active }: { count: number; active: boolean }) {
  const SLOTS = 5;
  // Map count to slots: 0→0, 1-2→1-2, 3→3, 4-5→4, 6+→5 (full)
  const filled = count === 0 ? 0 : count >= 6 ? 5 : Math.min(count, 5);
  return (
    <div className="flex shrink-0 items-center gap-1.5">
      <span className="flex items-end gap-[2px]" aria-hidden>
        {Array.from({ length: SLOTS }).map((_, i) => (
          <span
            key={i}
            className={cn(
              "h-3 w-[3px] rounded-[1px] transition-colors",
              i < filled ? "bg-foreground/85" : "bg-border",
            )}
          />
        ))}
      </span>
      <span
        className={cn(
          "min-w-[14px] text-end font-mono text-[11px] tabular-nums",
          active ? "text-foreground" : "text-muted-foreground/85",
        )}
      >
        {numberText(count)}
      </span>
    </div>
  );
}
