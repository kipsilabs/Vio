import {
  Antenna,
  BarChart3,
  Blocks,
  Bot,
  CalendarClock,
  Captions,
  Compass,
  DatabaseBackup,
  Download,
  FileWarning,
  HardDriveDownload,
  History,
  KeyRound,
  LayoutDashboard,
  LayoutPanelTop,
  ListVideo,
  Library,
  MonitorSmartphone,
  PlayCircle,
  Puzzle,
  Radar,
  Radio,
  Rows2,
  ScrollText,
  Send,
  Server,
  Settings2,
  Shield,
  ShieldCheck,
  SkipForward,
  Tv,
  Users,
  UsersRound,
  Wrench,
} from "lucide-react";
import type { LucideIcon } from "lucide-react";

import type { PluginInstallation } from "@/api/types";
import type { SettingsSearchGroup, SettingsSearchItem } from "@/components/settings/settingsSearch";
import { ADMIN_SETTINGS_NAV, adminSettingsHref } from "@/lib/adminSettingsSearch";
import { pluginRouteHref } from "@/lib/pluginRouteHref";

export interface AdminNavItem extends SettingsSearchItem {
  label: string;
  icon: LucideIcon;
  href: string;
  exact?: boolean;
  /** Pages of this entry that do not sit under its own address. */
  alsoUnder?: readonly string[];
  external?: boolean;
}

/** Whether the page at `pathname` is this entry's: its own, or one beneath it. */
export function isAdminNavItemActive(item: AdminNavItem, pathname: string): boolean {
  if (item.exact) return pathname === item.href;
  return [item.href, ...(item.alsoUnder ?? [])].some(
    (href) => pathname === href || pathname.startsWith(`${href}/`),
  );
}

/** A sidebar topic: a heading that opens to list its pages. */
export interface AdminNavTopic {
  /** Stable key for the topic's remembered open state. */
  id: string;
  label: string;
  icon: LucideIcon;
  items: AdminNavItem[];
}

export type AdminNavEntry = AdminNavItem | AdminNavTopic;

export interface AdminNavSection {
  label: string;
  entries: AdminNavEntry[];
}

/** A flat group of pages, as the command palette lists them. */
export type AdminNavGroup = SettingsSearchGroup<AdminNavItem>;

export interface AdminNavVisibility {
  policyEditorAvailable?: boolean;
}

export function isAdminNavTopic(entry: AdminNavEntry): entry is AdminNavTopic {
  return "items" in entry;
}

/** An admin page before it becomes a sidebar item: its text as message ids. */
interface NavPageDefinition {
  labelKey: MessageKey;
  descriptionKey: MessageKey;
  /** English search synonyms; never shown. */
  keywords: readonly string[];
  /** Settings on the page, by their visible label, so search can find them. */
  settings?: readonly MessageKey[];
  icon: LucideIcon;
  href: string;
  exact?: boolean;
  alsoUnder?: readonly string[];
}

const PAGES = {
  dashboard: {
    label: "Dashboard",
    description: "Live sessions, content health, and server activity.",
    keywords: ["overview", "stats", "health", "scan all"],
    icon: LayoutDashboard,
    href: "/admin",
    exact: true,
  },
  insights: {
    labelKey: "web.admin.shell.nav.page.insights.label",
    descriptionKey: "web.admin.shell.nav.page.insights.description",
    keywords: [
      "activity",
      "live",
      "streams",
      "sessions",
      "now playing",
      "transcription",
      "translation",
      "analytics",
      "insights",
      "playback",
      "watch time",
      "bandwidth",
      "egress",
      "downloads",
      "devices",
      "codecs",
      "transcode",
      "heatmap",
      "leaderboard",
    ],
    settings: ["web.admin.subtitleJobs.title"],
    icon: BarChart3,
    href: "/admin/insights",
  },
  logs: {
    label: "Logs",
    description: "Server log stream and operational output.",
    keywords: ["server logs", "debug", "tail", "events"],
    icon: ScrollText,
    href: "/admin/logs",
  },
  diagnostics: {
    label: "Diagnostics",
    description: "Uploaded client crash reports, device context, and debug bundles.",
    keywords: ["client diagnostics", "crash reports", "debug bundles", "support"],
    icon: FileWarning,
    href: "/admin/diagnostics",
  },
  libraries: {
    label: "Libraries",
    description: "Media libraries, paths, scanning, and catalog import.",
    keywords: ["library", "paths", "scan", "catalog", "seed"],
    icon: Library,
    href: "/admin/libraries",
  },
  autoscanSources: {
    label: "Sources",
    description: "What Autoscan watches for changes: folders, webhooks, and servers.",
    keywords: ["autoscan", "scan sources", "polling", "webhook source", "run now"],
    icon: Radar,
    href: "/admin/autoscan",
    // Activity is its own page below this path.
    exact: true,
  },
  autoscanActivity: {
    label: "Activity",
    description: "Changes Autoscan received and the scans they started.",
    keywords: ["autoscan", "scan queue", "scan events", "scan history"],
    icon: Radar,
    href: "/admin/autoscan/activity",
  },
  virtualLibrary: {
    label: "Virtual Library",
    description: "Release desk for zero-storage items registered by plugins.",
    keywords: ["virtual", "zero-storage", "release desk", "queue", "streaming"],
    icon: Radio,
    href: "/admin/virtual-library",
  },
  collections: {
    label: "Collections",
    description: "Curated and smart collection management.",
    keywords: ["collection groups", "templates", "smart collections"],
    icon: LayoutPanelTop,
    href: "/admin/collections",
  },
  sections: {
    label: "Sections",
    description: "Rows on Home and on library pages.",
    keywords: ["home rows", "rows", "rails", "featured sections"],
    icon: Rows2,
    href: "/admin/sections",
  },
  requests: {
    label: "Requests",
    description: "Review, approve, and decline media requests.",
    // Servers, routing, and the request limit itself live on the Requests
    // settings page, which the command palette lists with its own keywords.
    // A group's or an account's own limit lives with the group or account.
    keywords: ["requested media", "approvals", "request queue", "decline"],
    icon: Send,
    href: "/admin/requests",
    // The Discover page editor is its own page below this path.
    exact: true,
  },
  requestDiscover: {
    label: "Discover Page",
    description: "The rows on the Requests page's Discover tab: charts, filters, and lists.",
    keywords: [
      "discover rows",
      "request rows",
      "mdblist",
      "tmdb list",
      "trending",
      "discover filters",
    ],
    icon: Compass,
    href: "/admin/requests/discover",
  },
  scheduledTasks: {
    label: "Scheduled Tasks",
    description: "Background task schedules, runs, and job history.",
    keywords: ["tasks", "jobs", "scheduler", "sync"],
    icon: CalendarClock,
    href: "/admin/tasks",
  },
  subtitleFiles: {
    label: "Subtitle Files",
    description: "Downloaded subtitle records and subtitle admin tools.",
    keywords: ["captions", "subtitle downloads", "providers"],
    icon: Captions,
    href: "/admin/subtitles",
  },
  markers: {
    label: "Markers",
    description: "Intro, recap, and credits marker history.",
    keywords: ["intro markers", "credits", "recaps", "chapters"],
    icon: SkipForward,
    href: "/admin/marker-history",
  },
  recommendations: {
    label: "Recommendations",
    description: "Recommendation diagnostics, seed data, and ranking controls.",
    keywords: ["taste", "ranking", "recommendation seeds"],
    icon: Bot,
    href: "/admin/recommendations",
  },
  users: {
    label: "Users",
    description: "Accounts, roles, profile settings, and access.",
    keywords: ["accounts", "profiles", "roles", "permissions"],
    icon: Users,
    href: "/admin/users",
  },
  accessGroups: {
    label: "Access Groups",
    description: "Shared access defaults: libraries, downloads, streams, requests, permissions.",
    keywords: [
      "groups",
      "roles",
      "permissions",
      "library access",
      "downloads",
      "limits",
      "request limits",
    ],
    icon: UsersRound,
    href: "/admin/access-groups",
  },
  devices: {
    label: "Devices",
    description: "Registered devices, overrides, and per-device settings.",
    keywords: ["clients", "device overrides", "sessions"],
    icon: MonitorSmartphone,
    href: "/admin/devices",
  },
  playbackHistory: {
    label: "Playback History",
    description: "Historical playback events across users and profiles.",
    keywords: ["history", "watched", "progress", "plays"],
    icon: History,
    href: "/admin/history",
  },
  historyImport: {
    label: "History Import",
    description: "Admin history import mappings and bulk import runs.",
    keywords: ["emby", "imports", "mappings", "watch history"],
    icon: Download,
    href: "/admin/history-import",
  },
  plugins: {
    label: "Plugins",
    description: "Plugin catalog, repositories, installs, and plugin configuration.",
    keywords: ["extensions", "plugin catalog", "repositories"],
    icon: Blocks,
    href: "/admin/plugins",
  },
  policy: {
    label: "Policy",
    description: "OPA policy documents, vendor modules, simulations, and decision logs.",
    keywords: ["opa", "rego", "authorization", "decision log", "access policy"],
    icon: ShieldCheck,
    href: "/admin/policy",
  },
  nodes: {
    label: "Nodes",
    description: "Stream nodes, remote worker status, and where playback work runs.",
    keywords: [
      "stream nodes",
      "workers",
      "transcode nodes",
      "proxy nodes",
      "routing",
      "egress",
      "gpu offload",
      "central egress",
    ],
    settings: [
      { label: "Routing preset" },
      { label: "Direct play egress" },
      { label: "Remux execution" },
      { label: "Remux egress" },
      { label: "Video transcode execution" },
      { label: "Video transcode egress" },
    ],
    icon: Server,
    href: "/admin/nodes",
  },
  downloads: {
    label: "Downloads",
    description: "Prepared download storage on the server and nodes, and device copies.",
    keywords: [
      "offline downloads",
      "prepared files",
      "artifacts",
      "disk space",
      "storage",
      "revoke",
      "devices",
    ],
    icon: HardDriveDownload,
    href: "/admin/downloads",
  },
  backups: {
    label: "Backups",
    description: "Nightly backups of the database and uploaded files, and how to restore them.",
    keywords: [
      "backup",
      "back up now",
      "restore",
      "recovery",
      "database dump",
      "pg_dump",
      "disaster recovery",
      "copies to keep",
      "retention",
    ],
    icon: DatabaseBackup,
    href: "/admin/backups",
  },
  apiKeys: {
    label: "API Keys",
    description: "Admin API keys and tier assignment.",
    keywords: ["tokens", "keys", "access", "scopes", "rate limit tier"],
    icon: KeyRound,
    href: "/admin/api-keys",
  },
  tvChannels: {
    labelKey: "web.admin.tv.nav.channels",
    descriptionKey: "web.admin.tv.setup.emptyHelp",
    keywords: ["tv", "scheduled channels", "schedule rule", "lineup", "guide"],
    icon: Tv,
    href: "/admin/tv/channels",
  },
  tvCollections: {
    labelKey: "web.admin.tv.nav.collections",
    descriptionKey: "web.admin.tv.collections.subtitle",
    keywords: ["tv", "channel collections", "channel groups", "kids channels", "grants"],
    icon: ListVideo,
    href: "/admin/tv/collections",
  },
  tvSources: {
    labelKey: "web.admin.tv.setup.sources",
    descriptionKey: "web.admin.tv.live.sources.subtitle",
    keywords: ["tv", "live", "tuner", "antenna", "playlist", "guide", "streams", "watching"],
    icon: Antenna,
    href: "/admin/tv/sources",
    alsoUnder: ["/admin/tv/guide-sources"],
  },
  maintenance: {
    label: "Maintenance",
    description: "Operational maintenance tools.",
    keywords: ["repair", "cleanup", "system maintenance"],
    icon: Wrench,
    href: "/admin/maintenance",
  },
} satisfies Record<string, NavPageDefinition>;

/** A page as a sidebar item; `labelKey` names it differently under a topic. */
function navPage(page: NavPageDefinition, labelKey: MessageKey = page.labelKey): AdminNavItem {
  return {
    get label() {
      return t(labelKey);
    },
    get description() {
      return t(page.descriptionKey);
    },
    get keywords() {
      return [...page.keywords, ...englishSearchTerms(labelKey, page.descriptionKey)];
    },
    settings: page.settings?.map(searchEntry),
    icon: page.icon,
    href: page.href,
    exact: page.exact,
    alsoUnder: page.alsoUnder,
  };
}

/**
 * A settings page as a sidebar entry. Under a topic that also holds tools the
 * page is just "Settings"; the topic already says whose. Its own name stays a
 * keyword, so searching "Logging" still finds Logs › Settings.
 *
 * The registry's text is read through getters, so this entry must keep them:
 * the nav is built while its module evaluates, before the admin catalog has
 * loaded, and reading the label here would freeze it as an empty string.
 */
function settingsPage(id: string, label?: string): AdminNavItem {
  const page = ADMIN_SETTINGS_NAV.find((item) => item.id === id);
  if (!page) throw new Error(`Unknown admin settings page ${id}`);
  return {
    get label() {
      return label ?? page.label;
    },
    get description() {
      return page.description;
    },
    get keywords() {
      return ["settings", "configuration", page.label, ...(page.keywords ?? [])];
    },
    settings: page.settings,
    icon: page.icon,
    href: adminSettingsHref(id),
  };
}

const SETTINGS: MessageKey = "web.admin.shell.nav.item.settings";

function navSection(id: string, labelKey: MessageKey, entries: AdminNavEntry[]): AdminNavSection {
  return {
    id,
    get label() {
      return t(labelKey);
    },
    get keywords() {
      return englishSearchTerms(labelKey);
    },
    entries,
  };
}

function navTopic(
  id: string,
  labelKey: MessageKey,
  icon: LucideIcon,
  items: AdminNavItem[],
): AdminNavTopic {
  return {
    id,
    get label() {
      return t(labelKey);
    },
    get keywords() {
      return englishSearchTerms(labelKey);
    },
    icon,
    items,
  };
}

/** `section` with other entries, keeping its label live. */
function withEntries(section: AdminNavSection, entries: AdminNavEntry[]): AdminNavSection {
  return {
    id: section.id,
    get label() {
      return section.label;
    },
    get keywords() {
      return section.keywords;
    },
    entries,
  };
}

/** `topic` with other items, keeping its label live. */
function topicWith(topic: AdminNavTopic, items: AdminNavItem[]): AdminNavTopic {
  return {
    id: topic.id,
    get label() {
      return topic.label;
    },
    get keywords() {
      return topic.keywords;
    },
    icon: topic.icon,
    items,
  };
}

/** A command-palette group named like `source` (a section, topic or group), label kept live. */
function groupOf(
  source: { readonly label: string; readonly keywords?: readonly string[] },
  items: readonly AdminNavItem[],
): AdminNavGroup {
  return {
    get label() {
      return source.label;
    },
    get keywords() {
      return source.keywords;
    },
    items,
  };
}

export const TV_ADMIN_TOPIC = navTopic("tv", "web.tv.title", Tv, [
  navPage(PAGES.tvChannels),
  navPage(PAGES.tvSources),
  navPage(PAGES.tvCollections),
  settingsPage("live-tv", SETTINGS),
]);

/**
 * The admin sidebar. Tools and settings sit together under the topic they are
 * about, so an admin looks for "Requests", not "request settings"; a topic's own
 * settings page is its last entry. Every admin page appears exactly once.
 */
export const ADMIN_NAV_SECTIONS: AdminNavSection[] = [
  navSection("monitor", "web.admin.shell.nav.section.monitor", [
    navPage(PAGES.dashboard),
    navPage(PAGES.insights),
    navTopic("logs", "web.admin.shell.nav.topic.logs", ScrollText, [
      navPage(PAGES.logs, "web.admin.shell.nav.item.serverLog"),
      navPage(PAGES.diagnostics, "web.admin.shell.nav.item.clientDiagnostics"),
      settingsPage("logging", SETTINGS),
    ]),
  ]),
  navSection("manage", "web.admin.shell.nav.section.manage", [
    navTopic("libraries", "web.admin.shell.nav.topic.libraries", Library, [
      navPage(PAGES.libraries),
      navPage(PAGES.collections),
      navPage(PAGES.sections, "web.admin.shell.nav.item.homeSections"),
      navPage(PAGES.subtitleFiles),
      settingsPage("library", SETTINGS),
    ]),
    navTopic("autoscan", "web.admin.shell.nav.topic.autoscan", Radar, [
      navPage(PAGES.autoscanActivity),
      navPage(PAGES.autoscanSources),
      settingsPage("autoscan", SETTINGS),
    ]),
    navTopic("requests", "web.admin.shell.nav.topic.requests", Send, [
      navPage(PAGES.requests, "web.admin.shell.nav.item.queue"),
      navPage(PAGES.requestDiscover),
      settingsPage("requests", SETTINGS),
    ]),
    navTopic("issues", "web.admin.shell.nav.topic.issues", Flag, [
      navPage(PAGES.issues, "web.admin.shell.nav.item.queue"),
      settingsPage("issues", SETTINGS),
    ]),
    navTopic("users", "web.admin.shell.nav.topic.users", Users, [
      navPage(PAGES.users),
      navPage(PAGES.accessGroups),
      navPage(PAGES.devices),
      navPage(PAGES.historyImport),
    ]),
    navTopic("playback", "web.admin.shell.nav.topic.playback", PlayCircle, [
      navPage(PAGES.playbackHistory, "web.admin.shell.nav.item.history"),
      navPage(PAGES.markers, "web.admin.shell.nav.item.skipMarkers"),
      navPage(PAGES.nodes),
      settingsPage("playback", SETTINGS),
    ]),
    TV_ADMIN_TOPIC,
    navTopic("downloads", "web.admin.shell.nav.topic.downloads", HardDriveDownload, [
      navPage(PAGES.downloads, "web.admin.shell.nav.item.preparedFiles"),
      settingsPage("downloads", SETTINGS),
    ]),
  ]),
  navSection("configure", "web.admin.shell.nav.section.configure", [
    navTopic("server", "web.admin.shell.nav.topic.server", Settings2, [
      settingsPage("general"),
      settingsPage("appearance"),
      settingsPage("storage"),
      settingsPage("search"),
      settingsPage("network-access"),
      navPage(PAGES.scheduledTasks),
      navPage(PAGES.maintenance),
      navPage(PAGES.backups),
    ]),
    navTopic("access", "web.admin.shell.nav.topic.access", Shield, [
      settingsPage("sign-in"),
      settingsPage("security"),
      navPage(PAGES.apiKeys),
      navPage(PAGES.policy),
    ]),
    navTopic("integrations", "web.admin.shell.nav.topic.integrations", Puzzle, [
      navPage(PAGES.plugins),
      settingsPage("providers"),
      settingsPage("email"),
      settingsPage("notifications"),
      settingsPage("ai"),
      navPage(PAGES.recommendations),
      settingsPage("compatibility"),
    ]),
  ]),
];

function visibleItem(item: AdminNavItem, visibility: AdminNavVisibility): boolean {
  return item.href !== "/admin/policy" || visibility.policyEditorAvailable === true;
}

export function buildAdminNavSections(visibility: AdminNavVisibility = {}): AdminNavSection[] {
  return ADMIN_NAV_SECTIONS.map((section) => ({
    ...section,
    entries: section.entries.flatMap((entry): AdminNavEntry[] => {
      if (!isAdminNavTopic(entry)) return visibleItem(entry, visibility) ? [entry] : [];
      const items = entry.items.filter((item) => visibleItem(item, visibility));
      return items.length > 0 ? [{ ...entry, items }] : [];
    }),
  }));
}

export function buildAdminPluginNavItems(
  installations: readonly PluginInstallation[] | undefined,
): AdminNavItem[] {
  const items: AdminNavItem[] = [];

  for (const installation of installations ?? []) {
    if (!installation.enabled) continue;

    for (const route of installation.routes ?? []) {
      if (!route.navigable || route.navigation_kind !== "admin") continue;

      const label = route.navigation_label || installation.plugin_id;
      items.push({
        label,
        description: `${installation.plugin_id} plugin app.`,
        keywords: [installation.plugin_id, "plugin", "plugin app"],
        icon: Puzzle,
        href: pluginRouteHref(installation.id, route.path),
        external: true,
      });
    }
  }

  return items;
}

export function appendAdminPluginNavSection(
  sections: readonly AdminNavGroup[],
  installations: readonly PluginInstallation[] | undefined,
): AdminNavGroup[] {
  const pluginItems = buildAdminPluginNavItems(installations);

  if (!pluginItems.length) {
    return sections.map((section) => ({ ...section, items: [...section.items] }));
  }

  return [
    ...sections.map((section) => ({ ...section, items: [...section.items] })),
    { label: "Plugin Apps", items: pluginItems },
  ];
}

/**
 * The command palette's groups: the sidebar's loose pages under their section,
 * and each topic as its own group, so a result reads "Requests" over
 * "Settings" rather than a bare "Settings". Every setting each settings page
 * indexes is searchable through its entry.
 */
export function buildAdminCommandNavSections(
  installations: readonly PluginInstallation[] | undefined,
  visibility: AdminNavVisibility = {},
): AdminNavGroup[] {
  const groups: AdminNavGroup[] = [];
  for (const section of buildAdminNavSections(visibility)) {
    const loose = section.entries.filter((entry): entry is AdminNavItem => !isAdminNavTopic(entry));
    if (loose.length > 0) groups.push({ label: section.label, items: loose });
    for (const entry of section.entries) {
      if (isAdminNavTopic(entry)) groups.push({ label: entry.label, items: entry.items });
    }
  }

  return appendAdminPluginNavSection(groups, installations);
}
