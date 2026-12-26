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
import { DeviceConnections } from "@/components/admin/DeviceConnections";
import { Children } from "react";
import { isValidElement } from "react";
import { useRef } from "react";
import { ReactNode } from "react";
import { Link } from "react-router";
import { Activity } from "lucide-react";
import { AlertTriangle } from "lucide-react";
import { ArrowUpRight } from "lucide-react";
import { ChevronRight } from "lucide-react";
import { Clock } from "lucide-react";
import { Sparkles } from "lucide-react";
import { Subtitles } from "lucide-react";
import { AdminDeviceSetting } from "@/hooks/queries/admin/users";
import { useAdminDeviceDetail } from "@/hooks/queries/admin/users";
import { useAdminDeviceOverrides } from "@/hooks/queries/admin/users";
import { useAdminUserSettings } from "@/hooks/queries/admin/users";
import { useDeleteAdminUserDeviceSetting } from "@/hooks/queries/admin/users";
import { useDeleteAllAdminUserDeviceSettingsForDevice } from "@/hooks/queries/admin/users";
import { useUpdateAdminUserDeviceSetting } from "@/hooks/queries/admin/users";
import { AdminDeviceSummary } from "@/api/types";
import { ConfirmDialog } from "@/components/ConfirmDialog";
import { Dialog } from "@/components/ui/dialog";
import { DialogContent } from "@/components/ui/dialog";
import { DialogHeader } from "@/components/ui/dialog";
import { DialogTitle } from "@/components/ui/dialog";
import { DeviceProfileTabs } from "@/components/admin/deviceOverrides";
import { deviceSettingKeysForPlatform } from "@/components/admin/deviceOverrides";
import { PlatformTile } from "@/components/admin/deviceOverrides";
import { UNKNOWN_PROFILE_ID } from "@/components/admin/deviceOverrides";
import { formatRelative } from "@/components/admin/deviceOverrides";
import { platformKindLabel } from "@/components/admin/deviceOverrides";
import { platformLabel } from "@/components/admin/deviceOverrides";
import { DeviceProfileTabEntry } from "@/components/admin/deviceOverrides";
import { SETTING_KEYS } from "@/lib/settingsContract";
import { AdminSubtitleAppearanceDialog } from "@/components/admin/AdminSubtitleAppearanceDialog";
import { cn } from "@/lib/utils";
import { numberText } from "@/i18n";
import { MessageKey } from "@/i18n";
import { Translate } from "@/i18n";
import { formatDecimal } from "@/lib/numberFormat";
import { joinList } from "@/lib/appLocale";
import { formatDate } from "@/lib/datetime";
import { useDateTimeFormat } from "@/hooks/useDateTimeFormat";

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

const DAY_MS = 86_400_000;

const PLATFORM_ORDER: PlatformKind[] = ["tv", "mobile", "tablet", "desktop", "unknown"];

const OVERRIDE_RANGES: Exclude<OverrideRange, "all">[] = ["none", "1-2", "3-5", "6+"];

const RECENCY_BUCKETS: Exclude<RecencyBucket, "all">[] = ["<24h", "<7d", "<30d", ">30d"];

const RECENCY_FILTER_LABELS: Record<Exclude<RecencyBucket, "all">, MessageKey> = {
  "<24h": "web.admin.devices.filters.recency24h",
  "<7d": "web.admin.devices.filters.recency7d",
  "<30d": "web.admin.devices.filters.recency30d",
  ">30d": "web.admin.devices.filters.recencyOlder",
};

const ACTIVITY_GROUP_LABELS: Record<Exclude<RecencyBucket, "all">, MessageKey> = {
  "<24h": "web.admin.devices.group.last24h",
  "<7d": "web.admin.devices.group.thisWeek",
  "<30d": "web.admin.devices.group.thisMonth",
  ">30d": "web.admin.devices.group.older",
};

function deviceKeyHints(device: AdminDeviceSummary): string {
  // We don't have key info on the summary, so we approximate "HDR-related"
  // and "Subtitle custom" using the override count + platform — good enough
  // as a soft hint for saved-view filtering until we add a key facet to the
  // summary endpoint.
  return [device.device_platform, device.device_name].filter(Boolean).join(" ").toLowerCase();
}

function SettingsScopeControl({
  showAllSettings,
  totalSettings,
  overrideCount,
  disabled,
  lockToAllSettings,
  onChange,
}: {
  showAllSettings: boolean;
  totalSettings: number;
  overrideCount: number;
  disabled: boolean;
  lockToAllSettings: boolean;
  onChange: (showAllSettings: boolean) => void;
}) {
  const t = useT();
  const canShowOverrides = !disabled && !lockToAllSettings;

  return (
    <div
      className={cn(
        "border-border/70 bg-background/40 inline-flex overflow-hidden rounded-md border",
        disabled && "opacity-40",
      )}
      title={
        disabled
          ? t("web.admin.devices.settingsScope.noProfile")
          : lockToAllSettings
            ? t("web.admin.devices.settingsScope.noOverrides")
            : undefined
      }
    >
      <button
        type="button"
        onClick={() => {
          if (!disabled) onChange(true);
        }}
        disabled={disabled}
        aria-pressed={showAllSettings}
        className={cn(
          "inline-flex items-center gap-1.5 px-2.5 py-1 text-[11.5px] transition-colors disabled:cursor-not-allowed",
          segmentClass(showAllSettings),
        )}
      >
        <span>{t("web.admin.devices.settingsScope.allSettings")}</span>
        <span className="text-muted-foreground font-mono text-[10.5px] tabular-nums">
          {numberText(totalSettings)}
        </span>
      </button>
      <button
        type="button"
        onClick={() => {
          if (canShowOverrides) onChange(false);
        }}
        disabled={!canShowOverrides}
        aria-pressed={!showAllSettings}
        className={cn(
          "border-border/60 inline-flex items-center gap-1.5 border-s px-2.5 py-1 text-[11.5px] transition-colors disabled:cursor-not-allowed disabled:opacity-50",
          segmentClass(!showAllSettings),
        )}
      >
        <span>{t("web.admin.devices.settingsScope.overrides")}</span>
        <span className="text-muted-foreground font-mono text-[10.5px] tabular-nums">
          {numberText(overrideCount)}
        </span>
      </button>
    </div>
  );
}

function Stat({ label, value, tone }: { label: string; value: number; tone?: "destructive" }) {
  return (
    <span className="inline-flex items-baseline gap-1.5">
      <span
        className={cn(
          "font-medium tabular-nums",
          tone === "destructive" ? "text-destructive" : "text-foreground",
        )}
      >
        {value}
      </span>
      <span className="text-muted-foreground text-[10px] tracking-[0.08em] uppercase">{label}</span>
    </span>
  );
}

/**
 * A wrapping row with a separator between its items. Each item carries the
 * separator before it, and the row starts one separator slot outside a
 * clipped box, so the separator that would lead a line is hidden and none
 * ends one. The slot has a fixed width so the offset always matches it; a
 * wider separator (the pseudo-locale's) is centred and clipped to the slot.
 * The padding and matching negative margin on the clip box keep a focus ring
 * at a line start visible. The admin user header lays out its meta line the
 * same way.
 */
function SeparatedRow({
  wide = false,
  separatorClassName,
  className,
  children,
}: {
  /** A wider slot around each separator, for spaced-out stats. */
  wide?: boolean;
  separatorClassName: string;
  className?: string;
  children: ReactNode;
}) {
  const t = useT();
  return (
    <div className={cn("-mx-1 min-w-0 overflow-x-clip px-1", className)}>
      <div className={cn("flex flex-wrap items-baseline gap-y-1", wide ? "-ms-9" : "-ms-5")}>
        {Children.toArray(children).map((child, i) => (
          <span
            key={isValidElement(child) ? child.key : i}
            className="inline-flex max-w-full min-w-0 items-baseline"
          >
            <span
              aria-hidden
              className={cn(
                "inline-flex shrink-0 justify-center overflow-hidden whitespace-nowrap",
                wide ? "w-9" : "w-5",
                separatorClassName,
              )}
            >
              {t("web.admin.devices.separator")}
            </span>
            <span className="min-w-0 wrap-anywhere">{child}</span>
          </span>
        ))}
      </div>
    </div>
  );
}

function Histogram({ counts, max }: { counts: number[]; max: number }) {
  // 28 bars feels right for the "fleet at a glance" — if there are more
  // devices we sample, fewer we just render what we have.
  const SLOTS = 28;
  const slots: number[] = useMemo(() => {
    if (counts.length === 0) return Array.from({ length: SLOTS }, () => 0);
    if (counts.length <= SLOTS) {
      return [...counts, ...Array(SLOTS - counts.length).fill(0)];
    }
    const step = counts.length / SLOTS;
    return Array.from({ length: SLOTS }, (_, i) => counts[Math.floor(i * step)] ?? 0);
  }, [counts]);

  const safeMax = Math.max(max, 1);
  return (
    <span className="flex h-6 items-end gap-[2px]" aria-hidden>
      {slots.map((n, i) => {
        const h = Math.max((n / safeMax) * 100, n > 0 ? 16 : 6);
        const tone =
          n === 0
            ? "bg-border/60"
            : n >= safeMax * 0.6
              ? "bg-foreground/85"
              : "bg-muted-foreground/70";
        return (
          <span
            key={i}
            className={cn("w-[3px] rounded-[1px] transition-colors", tone)}
            style={{ height: `${h}%` }}
          />
        );
      })}
    </span>
  );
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

function SegmentedControl<T extends string>({
  label,
  value,
  onChange,
  options,
}: {
  /** The group's accessible name. */
  label: string;
  value: T;
  onChange: (v: T) => void;
  options: { value: T; label: string }[];
}) {
  return (
    <div
      role="group"
      aria-label={label}
      className="border-border/70 bg-background/40 inline-flex overflow-hidden rounded-md border"
    >
      {options.map((opt, i) => {
        const active = value === opt.value;
        return (
          <button
            key={opt.value}
            type="button"
            aria-pressed={active}
            onClick={() => onChange(opt.value)}
            className={cn(
              "px-2.5 py-1 text-[11.5px] transition-colors",
              i > 0 && "border-border/60 border-s",
              segmentClass(active),
            )}
          >
            {opt.label}
          </button>
        );
      })}
    </div>
  );
}

function FilterGroup({
  label,
  action,
  children,
}: {
  label: string;
  action?: ReactNode;
  children: ReactNode;
}) {
  return (
    <div>
      <div className="text-muted-foreground mb-2 flex items-center justify-between px-1 text-[10px] font-semibold tracking-[0.12em] uppercase">
        <span>{label}</span>
        {action}
      </div>
      <div className="space-y-0.5">{children}</div>
    </div>
  );
}

function SavedViewRow({
  icon,
  label,
  count,
  active,
  tone,
  onClick,
}: {
  icon: ReactNode;
  label: string;
  count: number;
  active: boolean;
  tone?: "destructive";
  onClick: () => void;
}) {
  return (
    <button
      type="button"
      onClick={onClick}
      className={cn(
        "group flex w-full items-center gap-2 rounded-md px-2 py-1.5 text-start transition-colors",
        active
          ? "bg-surface-hover/70 text-foreground"
          : "text-muted-foreground hover:bg-surface-hover/40 hover:text-foreground",
      )}
    >
      <span
        className={cn(
          "shrink-0 transition-colors",
          tone === "destructive"
            ? "text-destructive/85"
            : active
              ? "text-foreground/90"
              : "text-muted-foreground/70 group-hover:text-foreground/80",
        )}
      >
        {icon}
      </span>
      <span className="flex-1 truncate">{label}</span>
      <span
        className={cn(
          "font-mono text-[10.5px] tabular-nums",
          active ? "text-foreground" : "text-muted-foreground",
        )}
      >
        {numberText(count)}
      </span>
    </button>
  );
}

function FacetCheckbox({
  label,
  count,
  checked,
  onToggle,
}: {
  label: string;
  count: number;
  checked: boolean;
  onToggle: () => void;
}) {
  return (
    <label
      className={cn(
        "group flex cursor-pointer items-center justify-between rounded-md px-2 py-1.5 transition-colors",
        checked
          ? "bg-surface-hover/60 text-foreground"
          : "text-muted-foreground hover:bg-surface-hover/30 hover:text-foreground",
      )}
    >
      <span className="flex items-center gap-2">
        <input
          type="checkbox"
          className="border-input bg-background/60 checked:bg-foreground checked:border-foreground checked:text-background h-3 w-3 cursor-pointer appearance-none rounded-[3px] border transition-colors checked:bg-[image:url('data:image/svg+xml;utf8,<svg%20xmlns=%22http://www.w3.org/2000/svg%22%20viewBox=%220%200%2012%2012%22%20fill=%22none%22%20stroke=%22%23141417%22%20stroke-width=%222.4%22%20stroke-linecap=%22round%22%20stroke-linejoin=%22round%22><polyline%20points=%222.5,6.5%205,9%209.5,3.5%22/></svg>')] checked:bg-[length:9px_9px] checked:bg-center checked:bg-no-repeat"
          checked={checked}
          onChange={onToggle}
        />
        <span>{label}</span>
      </span>
      <span
        className={cn(
          "font-mono text-[10.5px] tabular-nums",
          checked ? "text-foreground" : "text-muted-foreground",
        )}
      >
        {numberText(count)}
      </span>
    </label>
  );
}

// ─────────────────────────────────────────────────────────────────────
// Device list — grouped, with override gauge + anomaly indicator
// ─────────────────────────────────────────────────────────────────────

interface DeviceGroupData {
  key: string;
  label: string;
  href?: string;
  devices: AdminDeviceSummary[];
  meta: { devices: number; profiles: number; overrides: number; lastUpdated?: string };
  anomalyCount: number;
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

function DeviceRow({
  device,
  isAnomaly,
  active,
  activeProfileId,
}: {
  device: AdminDeviceSummary;
  isAnomaly: boolean;
  active: boolean;
  activeProfileId: string | null;
}) {
  const t = useT();
  const lastPointerDown = useRef(Number.NEGATIVE_INFINITY);
  const lastPointerUp = useRef(Number.NEGATIVE_INFINITY);
  const kind = classifyPlatform(device.device_platform);
  const profileSuffix = activeProfileId ? `?profile=${encodeURIComponent(activeProfileId)}` : "";
  const href = `/admin/devices/${device.user_id}/${encodeURIComponent(device.device_id)}${profileSuffix}`;
  const recency = bucketRecency(device.last_updated);

  return (
    <Link
      to={href}
      // The margin keeps a row that keyboard focus scrolls to clear of its
      // group's sticky header. Firefox doesn't scroll a partly covered row on
      // focus, and a larger minimum font can make the header taller than the
      // margin, so move the row out from under the header here. Not for a
      // pointer press: it focuses on mousedown (or on a tap), and moving the
      // row then would land the release elsewhere and lose the click. Times,
      // not a flag: a touch held longer than the window still focuses just
      // after its release, and a press that never focuses (a right-click, a
      // press on the focused row) ages out instead of blocking the keyboard.
      onPointerDown={() => {
        lastPointerDown.current = performance.now();
      }}
      onPointerUp={() => {
        lastPointerUp.current = performance.now();
      }}
      onFocus={(e) => {
        const now = performance.now();
        if (
          now - lastPointerDown.current < POINTER_FOCUS_WINDOW_MS ||
          now - lastPointerUp.current < POINTER_FOCUS_WINDOW_MS
        ) {
          return;
        }
        revealRowUnderHeader(e.currentTarget);
      }}
      className={cn(
        "group relative flex scroll-mt-10 items-center gap-2.5 rounded-md px-2 py-1.5 transition-colors",
        active ? "bg-surface-hover/70" : "hover:bg-surface-hover/40",
      )}
    >
      <span
        aria-hidden
        className={cn(
          "absolute start-0 top-1.5 bottom-1.5 w-[2px] rounded-e transition-opacity",
          active ? "bg-foreground opacity-100" : "opacity-0",
        )}
      />
      <PlatformTile kind={kind} />
      <div className="min-w-0 flex-1">
        <div className="flex items-center gap-1.5">
          <span dir="auto" className="text-foreground truncate text-[13px] font-medium">
            {device.device_name || t("web.admin.devices.unnamedDevice")}
          </span>
          {isAnomaly && (
            <span
              className="bg-destructive/90 ring-destructive/20 h-1.5 w-1.5 shrink-0 rounded-full ring-2"
              title={t("web.admin.devices.row.anomalyTitle")}
              aria-label={t("web.admin.devices.row.anomalyAriaLabel")}
            />
          )}
        </div>
        <div className="text-muted-foreground/80 mt-0.5 flex items-center gap-1.5 truncate text-[11px]">
          <span className="truncate">{platformLabel(device.device_platform)}</span>
          <span className="text-muted-foreground/40">{t("web.admin.devices.separator")}</span>
          <span className={cn("tabular-nums", recency === "<24h" && "text-success/80")}>
            {formatRelative(device.last_updated)}
          </span>
        </div>
      </div>
      <OverrideGauge count={device.override_count ?? 0} active={active} />
    </Link>
  );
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

function ReadoutCell({
  label,
  value,
  sub,
  /**
   * Optional override for the sub-line tooltip. When omitted, the sub text
   * is used as the title — fine for short subs, but inadequate when the
   * sub is a one-line summary that has a longer detail explanation behind
   * it (e.g., the Status cell on an anomaly).
   */
  subTitle,
  tone,
}: {
  label: string;
  value: string;
  sub?: string;
  subTitle?: string;
  tone?: "primary" | "destructive";
}) {
  return (
    <div className="min-w-0">
      <div className="text-muted-foreground text-[10px] font-semibold tracking-[0.12em] uppercase">
        {label}
      </div>
      <div
        className={cn(
          "mt-1 truncate font-mono text-[14px]",
          tone === "primary"
            ? "text-foreground"
            : tone === "destructive"
              ? "text-destructive"
              : "text-foreground/90",
        )}
        title={value}
      >
        {value}
      </div>
      {sub && (
        <div className="text-muted-foreground mt-0.5 truncate text-[11px]" title={subTitle ?? sub}>
          {sub}
        </div>
      )}
    </div>
  );
}
