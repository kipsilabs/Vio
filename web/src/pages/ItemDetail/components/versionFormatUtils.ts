import type {
  FileVersion,
  VersionAudioTrack,
  VersionSubtitleTrack,
  VersionVideoTrack,
} from "@/api/types";
import { normalizeSortCriteria } from "@/components/streaming/scoringPresets";
import { englishLanguageName, getLanguageName, normalizeLanguageCode } from "@/lib/languageNames";
import type { ServerVersionRanking } from "@/lib/qualityRanking";
import { videoRangeLabel, type VideoRangeTrack } from "@/lib/videoRange";
import {
  audioTrackAtmosEvidence,
  formatBitrate,
  formatChannels,
  formatFileSize,
  formatSampleRate,
  mapAudioLabel,
  stripReleaseSizeToken,
} from "@/lib/mediaFormat";

/** Languages that carry no real identity and are skipped in summaries. */
const LANGUAGE_PLACEHOLDERS = new Set(["und", "unknown", "unk", ""]);

/**
 * Collects deduplicated, human-readable language labels from a version's
 * tracks. Release markers like MULTI/DUAL and ISO/BCP 47 codes both resolve
 * through formatLanguageName, so a virtual candidate advertising
 * ["MULTI", "FR", "eng"] summarizes to "Multi/French/English".
 */
export function collectLanguageLabels(
  languages: ReadonlyArray<string | undefined | null>,
): string[] {
  const seen = new Set<string>();
  const labels: string[] = [];
  for (const value of languages ?? []) {
    const language = value?.trim();
    if (!language || LANGUAGE_PLACEHOLDERS.has(language.toLowerCase())) continue;
    const label = formatLanguageName(language);
    // Deduplicate on the resolved display label: "eng", "en", and "English"
    // all render as "English", while distinct regions keep their qualifiers.
    const identity = label.toLowerCase();
    if (seen.has(identity)) continue;
    seen.add(identity);
    labels.push(label);
  }
  return labels;
}

/** The track fields both the catalog and the player version shapes expose. */
interface LanguageTrack {
  language?: string;
  languages?: string[];
}

/**
 * Audio language badges for a version row. A track advertising a `languages`
 * list (a MULTI track) contributes the whole list; otherwise its single
 * `language`. This is the one derivation both the item-page picker and the
 * in-player menu render, so the two lists agree badge for badge.
 */
export function audioLanguageLabels(tracks: ReadonlyArray<LanguageTrack> | undefined): string[] {
  return collectLanguageLabels(
    (tracks ?? []).flatMap((track) => {
      const languages = track.languages?.filter((language) => language?.trim());
      return languages && languages.length > 0 ? languages : [track.language?.trim()];
    }),
  );
}

/** Subtitle language badges for a version row, from the same helper as audio. */
export function subtitleLanguageLabels(
  tracks: ReadonlyArray<{ language?: string }> | undefined,
): string[] {
  return collectLanguageLabels((tracks ?? []).map((track) => track.language ?? ""));
}

/** The version fields a quality summary reads. Both version shapes satisfy it. */
export interface QualitySummarySource {
  file_path?: string;
  resolution?: string;
  codec_video?: string;
  codec_audio?: string;
  container?: string;
  file_name?: string;
  edition_raw?: string;
  hdr?: boolean;
  video_tracks?: VideoRangeTrack[];
}

/**
 * The one-line quality summary a version row leads with, shared by every
 * version list. It joins resolution, a source hint, the video codec, the
 * dynamic range, and the audio codec, falling back to the container for
 * ebook-style files, and labels the just-in-time "More results…" action.
 */
export function buildQualitySummary(version: QualitySummarySource): string {
  if (version.file_path) {
    try {
      const parsed = new URL(version.file_path, "http://silo.local");
      if (parsed.searchParams.get("results") === "all" && !parsed.searchParams.has("result")) {
        return "More results…";
      }
    } catch {
      // Fall through to the regular media quality summary for malformed paths.
    }
  }
  const parts: string[] = [];

  if (version.resolution) parts.push(version.resolution);

  const textToScan = [version.file_name, version.edition_raw].filter(Boolean).join(" ");
  const sourceHint = textToScan ? extractSourceHint(textToScan) : null;
  if (sourceHint) parts.push(sourceHint);

  if (version.codec_video) parts.push(version.codec_video.toUpperCase());
  const rangeLabel = videoRangeLabel(version);
  if (rangeLabel) parts.push(rangeLabel);
  if (version.codec_audio) parts.push(mapAudioLabel(version.codec_audio));
  // Audio languages are rendered as badges in the UI.
  // "virtual" is internal plumbing, not a user-facing codec; leaving it out
  // lets the row fall back to its release identity instead of a bare "VIRTUAL".
  if (parts.length === 0 && version.container && version.container.toLowerCase() !== "virtual") {
    parts.push(version.container.toUpperCase());
  }

  return parts.join(" · ");
}

interface ShortVersionAudioTrack extends LanguageTrack {
  codec?: string;
  profile?: string;
  title?: string;
  embedded_title?: string;
  channels?: number;
}

export interface ShortVersionLabelSource {
  season_number?: number | null;
  episode_number?: number | null;
  edition_raw?: string;
  release_name?: string;
  release_group?: string;
  file_name?: string;
  resolution?: string;
  codec_video?: string;
  codec_audio?: string;
  container?: string;
  file_size?: number;
  audio_channels?: number;
  hdr?: boolean;
  video_tracks?: VideoRangeTrack[];
  audio_tracks?: ReadonlyArray<ShortVersionAudioTrack>;
}

/** The container/file format shown at the end of a short version label. */
function shortFileFormat(source: ShortVersionLabelSource): string {
  const container = source.container?.trim();
  if (container && container.toLowerCase() !== "virtual") {
    return container.toUpperCase();
  }
  const fileName = source.file_name?.trim() ?? "";
  const extension = fileName.match(/\.([A-Za-z0-9]{2,5})(?:$|[?#])/)?.[1];
  return extension ? extension.toUpperCase() : "";
}

function shortChannelLayout(channels?: number): string {
  if (channels === 8) return "7.1";
  if (channels === 6) return "5.1";
  if (channels === 2) return "2.0";
  return "";
}

let reverseLanguageNameCache: Map<string, string> | undefined;

/** Resolves a full language name ("Japanese") to an ISO 639-1 code ("ja"). */
function reverseLanguageName(value?: string | null): string {
  const name = value?.trim().toLowerCase();
  if (!name) return "";
  if (!reverseLanguageNameCache) {
    reverseLanguageNameCache = new Map();
    for (let first = 97; first <= 122; first += 1) {
      for (let second = 97; second <= 122; second += 1) {
        const code = String.fromCharCode(first, second);
        const display = englishLanguageName(code);
        if (display && !reverseLanguageNameCache.has(display.toLowerCase())) {
          reverseLanguageNameCache.set(display.toLowerCase(), code);
        }
      }
    }
  }
  return reverseLanguageNameCache.get(name) ?? "";
}

/** Compact ISO language tag ("En", "Fr") for a track language or name. */
function shortLanguageCode(value?: string | null): string {
  const raw = value?.trim();
  if (!raw || LANGUAGE_PLACEHOLDERS.has(raw.toLowerCase())) return "";
  const normalized =
    normalizeLanguageCode(raw) ||
    normalizeLanguageCode(formatLanguageName(raw)) ||
    reverseLanguageName(raw) ||
    reverseLanguageName(formatLanguageName(raw));
  if (!normalized) return "";
  return normalized.charAt(0).toUpperCase() + normalized.slice(1).toLowerCase();
}

/** Audio language tags in track order, skipping generic MULTI/DUAL markers. */
function shortAudioLanguageCodes(
  tracks: ReadonlyArray<ShortVersionAudioTrack> | undefined,
): string[] {
  const codes: string[] = [];
  for (const track of tracks ?? []) {
    const languages = track.languages?.filter((language) => language?.trim()) ?? [];
    const values = languages.length > 0 ? languages : [track.language];
    for (const value of values) {
      const trimmed = value?.trim();
      if (!trimmed) continue;
      if (/^(multi|dual)\b/i.test(formatLanguageName(trimmed))) continue;
      const code = shortLanguageCode(trimmed);
      if (code && !codes.includes(code)) codes.push(code);
    }
  }
  return codes;
}

/** The primary audio codec plus its channel layout, with Atmos when known. */
function shortAudioFormat(source: ShortVersionLabelSource, scan: string): string {
  const tracks = source.audio_tracks ?? [];
  const codec = source.codec_audio?.trim() || "";
  const track =
    (codec
      ? tracks.find((candidate) => candidate.codec?.trim().toLowerCase() === codec.toLowerCase())
      : undefined) ?? tracks.find((candidate) => candidate.codec?.trim());
  const primaryCodec = codec || track?.codec?.trim() || "";
  const scanAtmos = /\bATMOS\b/i.test(scan);
  if (!primaryCodec && !scanAtmos) return "";
  let label = primaryCodec
    ? mapAudioLabel(
        primaryCodec,
        (track ? audioTrackAtmosEvidence(track) : "") || (scanAtmos ? "Atmos" : undefined),
      )
    : "Atmos";
  if (scanAtmos && !/atmos/i.test(label)) {
    label = label ? `${label} Atmos` : "Atmos";
  }
  return [label, shortChannelLayout(track?.channels ?? source.audio_channels)]
    .filter(Boolean)
    .join(" ");
}

/**
 * Display-only short label for AltMount-style virtual releases, e.g.
 * "⚡ ALT-4K - MULTI En/Fr - FLUX - DV HDR - EAC3 5.1 - MKV - 16.5 GB".
 * Internal identity and the stored raw label are untouched: callers keep the
 * raw text for tooltips/details and render this compact form in version lists.
 * Returns undefined for rows that are not AltMount-shaped releases, so ordinary
 * edition labels render unchanged.
 */
export function shortVersionLabel(source: ShortVersionLabelSource): string | undefined {
  const raw = source.edition_raw ?? "";
  const scan = [raw, source.release_name ?? "", source.file_name ?? ""].join(" ");
  const isAltMount = /altmount/i.test(raw);
  if (!isAltMount && !source.release_group?.trim()) {
    return undefined;
  }
  const resText = `${source.resolution ?? ""} ${scan}`;
  const vertical = Number(resText.match(/\b(\d{3,4})p\b/i)?.[1] ?? NaN);
  const namedTier = Number.isFinite(vertical)
    ? vertical >= 2000
      ? isAltMount
        ? "ALT-4K"
        : "4K"
      : vertical >= 900
        ? isAltMount
          ? "ALT-FHD"
          : "FHD"
        : vertical >= 600
          ? isAltMount
            ? "ALT-HD"
            : "HD"
          : isAltMount
            ? "ALT-SD"
            : "SD"
    : isAltMount
      ? "ALT"
      : undefined;
  const tier = namedTier ?? source.resolution;
  const trackLabels = audioLanguageLabels(source.audio_tracks);
  const languages = shortAudioLanguageCodes(source.audio_tracks);
  const scanFrench = /\b(?:TRUE)?FRE(?:NCH)?\b|\bVF[FI]?\b/i.test(scan);
  if (scanFrench && !languages.includes("Fr")) {
    languages.push("Fr");
  }
  const isMulti =
    languages.length > 1 ||
    trackLabels.some((label) => /^(multi|dual)\b/i.test(label)) ||
    /\bMULTI\b|\bDUAL\b/i.test(scan);
  const audioLanguages = [isMulti ? "MULTI" : "", languages.join("/")].filter(Boolean).join(" ");
  let group = source.release_group?.trim();
  if (!group) {
    // Provider candidates often carry the release name only inside the raw
    // display label (file_name holds the internal result handle), so look for
    // a trailing "-GROUP" token across the release name, raw label, then file
    // name. A multi-line AltMount label keeps the release line in its middle.
    for (const text of [source.release_name, raw, source.file_name]) {
      if (!text) continue;
      const tokens = text
        .split(/[\s.]+/)
        .map((part) => part.trim())
        .filter(Boolean);
      for (let i = tokens.length - 1; i >= 0; i--) {
        const match = tokens[i]?.match(/-([A-Za-z0-9]+)$/);
        if (match?.[1]) {
          group = match[1];
          break;
        }
      }
      if (group) break;
    }
  }
  const range = videoRangeLabel(source);
  const quality = range || (source.hdr ? "HDR" : source.codec_video?.toUpperCase());
  const repack = /\bREPACK\b/i.test(scan) ? "REPACK" : /\bPROPER\b/i.test(scan) ? "PROPER" : "";
  const episodeMatch = scan.match(/\bS(\d{1,2})E(\d{1,3})\b/i);
  const episodeCode =
    source.season_number != null && source.episode_number != null
      ? `S${String(source.season_number).padStart(2, "0")}E${String(source.episode_number).padStart(2, "0")}`
      : episodeMatch
        ? `S${(episodeMatch[1] ?? "").padStart(2, "0")}E${(episodeMatch[2] ?? "").padStart(2, "0")}`
        : "";
  const cached = /^\s*⚡\s*cached\b/i.test(raw) ? "⚡ " : "";
  const format = shortFileFormat(source);
  const audioFormat = shortAudioFormat(source, scan);
  const size = formatFileSize(source.file_size);
  return (
    cached +
    [tier, episodeCode, audioLanguages, group, repack, quality, audioFormat, format, size]
      .filter(Boolean)
      .join(" - ")
  );
}

/** The version fields a detail line reads. Both version shapes satisfy it. */
export type VersionDetailSource = ShortVersionLabelSource;

/**
 * The release + structured size + source hint line a version row shows below
 * the summary. The release name leads; `edition_raw` is the fallback for rows
 * scanned before `release_name` existed. Shared so the in-player menu and the
 * item-page picker read identically, including their empty-detail fallback.
 */
export function buildVersionDetailLine(version: VersionDetailSource): string {
  const short = shortVersionLabel(version);
  return formatVersionDetail({
    label: short ?? sanitizeVersionLabel(version.release_name || version.edition_raw),
    // The short label already carries the size in GB; keep the structured size
    // only for the raw-label fallback so the detail line never repeats it.
    fileSize: short ? undefined : version.file_size,
    scanText: [version.file_name, version.edition_raw, version.release_name]
      .filter(Boolean)
      .join(" "),
  });
}

/** True when a version's custom-format score should render a badge. */
export function hasFormatScore(score?: number): score is number {
  return typeof score === "number" && score !== 0;
}

/** The version fields the Radarr-style release presentation reads. Both version shapes satisfy it. */
export interface ReleasePresentationSource {
  matched_formats?: string[];
  release_group?: string;
  resolution?: string;
  codec_video?: string;
  codec_audio?: string;
  file_name?: string;
  edition_raw?: string;
  hdr?: boolean;
  video_tracks?: VideoRangeTrack[];
  effective_audio_track_index?: number;
  audio_channels?: number;
  audio_tracks?: ReadonlyArray<{ channels?: number }>;
}

/** Channels for the release line: the structured top-level count when the
 *  payload carries one, else the effective (default) audio track, else the
 *  first track that reports channels. */
function releaseAudioChannels(version: ReleasePresentationSource): number | undefined {
  if (version.audio_channels != null) return version.audio_channels;
  const tracks = version.audio_tracks ?? [];
  const effective = version.effective_audio_track_index;
  if (effective != null && effective >= 0 && effective < tracks.length) {
    const channels = tracks[effective]?.channels;
    if (channels != null) return channels;
  }
  return tracks.find((track) => track.channels != null)?.channels;
}

/**
 * The Radarr-style release line a scored version row leads with, shared by the
 * item-page version list and the in-player version menu:
 * `[<matched formats>][<quality full>][<video range>][<audio codec>
 * <channels>][<video codec>]-<release group>`, eliding empty pieces (so no
 * dangling brackets or hyphen). Only a scored release candidate — one the
 * server matched custom formats on — gets the line; anything else (unscored
 * and local rows) returns "" and the caller falls back to the current quality
 * summary.
 */
export function buildReleasePresentation(version: ReleasePresentationSource): string {
  const formats = (version.matched_formats ?? []).map((name) => name.trim()).filter(Boolean);
  if (formats.length === 0) {
    return "";
  }
  const group = version.release_group?.trim() ?? "";

  const tokens: string[] = [`[${formats.join(", ")}]`];

  const scanText = [version.file_name, version.edition_raw].filter(Boolean).join(" ");
  const sourceHint = scanText ? extractSourceHint(scanText) : null;
  const quality = [version.resolution, sourceHint].filter(Boolean).join(" ");
  if (quality) {
    tokens.push(`[${quality}]`);
  }

  const rangeLabel = videoRangeLabel(version);
  if (rangeLabel) {
    tokens.push(`[${rangeLabel}]`);
  }

  const audioCodec = version.codec_audio ? mapAudioLabel(version.codec_audio) : "";
  const audio = [audioCodec, formatChannels(releaseAudioChannels(version))]
    .filter(Boolean)
    .join(" ");
  if (audio) {
    tokens.push(`[${audio}]`);
  }

  if (version.codec_video) {
    tokens.push(`[${version.codec_video.toUpperCase()}]`);
  }

  const line = tokens.join("");
  return group ? `${line}-${group}` : line;
}

/** The ★ badge text for a custom-format score. */
export function formatScoreBadgeLabel(score: number): string {
  return `★ ${score}`;
}

/** The tooltip a format-score badge shows, naming the profile when ranked. */
export function formatScoreTitle(score: number, profileLabel?: string | null): string {
  return `Format score ${score}${profileLabel ? ` · ${profileLabel}` : ""}`;
}

/** Compact, deduplicated audio language list ("Multi/French") or null. */
export function audioLanguageSummary(tracks: VersionAudioTrack[] | undefined): string | null {
  const languages = tracks?.flatMap((track) =>
    track.languages?.length ? track.languages : [track.language],
  );
  const labels = collectLanguageLabels(languages ?? []);
  return labels.length > 0 ? labels.join("/") : null;
}

/** Compact, deduplicated subtitle language list ("English/French") or null. */
export function subtitleLanguageSummary(tracks: VersionSubtitleTrack[] | undefined): string | null {
  const labels = collectLanguageLabels(tracks?.map((track) => track.language) ?? []);
  return labels.length > 0 ? labels.join("/") : null;
}

/**
 * The quality-profile label a virtual candidate was ranked under, taken from
 * its `?profile=` selector. Null for local files and any URI without one (the
 * server then ranks under its default order).
 */
export function profileLabelFromFilePath(filePath?: string): string | null {
  if (!filePath) return null;
  try {
    const parsed = new URL(filePath, "http://silo.local");
    const label = parsed.searchParams.get("profile")?.trim();
    return label ? label : null;
  } catch {
    return null;
  }
}

interface VirtualRankingPayload {
  profile_label?: unknown;
  source?: unknown;
  criteria?: unknown;
}

/**
 * Resolves the ranking in effect for a version list. Prefers the server's
 * `virtual_ranking` payload (`{profile_label, source, criteria}`) when it is
 * present; until that field lands, falls back to the profile label carried by
 * the candidates' `?profile=` selector with the server's default order.
 */
export function serverRankingFromVersions(
  versions: readonly { file_path?: string; virtual_ranking?: unknown }[],
): ServerVersionRanking {
  for (const version of versions) {
    const payload = version.virtual_ranking as VirtualRankingPayload | undefined;
    if (!payload || typeof payload !== "object") continue;
    return {
      profileLabel:
        typeof payload.profile_label === "string" && payload.profile_label.trim()
          ? payload.profile_label.trim()
          : null,
      criteria: normalizeSortCriteria(payload.criteria),
      source: typeof payload.source === "string" ? payload.source : null,
      fromPayload: true,
    };
  }
  const profileLabel =
    versions
      .map((version) => profileLabelFromFilePath(version.file_path))
      .find((label): label is string => Boolean(label)) ?? null;
  return { profileLabel, criteria: [], source: null, fromPayload: false };
}

/** True for zero-storage catalog entries backed by a virtual:// provider URI. */
export function isVirtualFileVersion(version: { container?: string; file_path?: string }): boolean {
  return (
    version.container === "virtual" ||
    Boolean(version.file_path?.toLowerCase().startsWith("virtual://"))
  );
}

/** Turns a release-style name ("Movie.2023.2160p.Remux-GRP") into a readable
 *  line ("Movie 2023 2160p Remux GRP"). */
export function prettifyReleaseName(releaseName?: string): string {
  if (!releaseName) return "";
  return releaseName.replace(/[._]+/g, " ").replace(/\s+/g, " ").trim();
}

/**
 * Removes catalog/provider plumbing that must never be a user-visible label: a
 * `virtual://…` URI, a `?result=`/`?results=` provider picker token, and a bare
 * `tt######` external id. A version row's identity is its release name and
 * quality summary, not the internal handle the store keys it by.
 */
export function sanitizeVersionLabel(text?: string): string {
  if (!text) return "";
  return text
    .replace(/\bvirtual:\/\/\S+/gi, " ")
    .replace(/\bresults?=[^\s&·|]+/gi, " ")
    .replace(/\btt\d{5,}\b/gi, " ")
    .replace(/[?&]+/g, " ")
    .replace(/\s+/g, " ")
    .trim();
}

/**
 * The release/size line a version row shows, shared by the item-page picker and
 * the in-player version menu so both carry the same information.
 *
 * `label` is the row's chosen release/file label; its embedded size is dropped
 * when the structured `fileSize` is known (the canonical value), and kept when
 * it is the only size evidence. `scanText` is scanned for a source hint
 * (Remux/WEB-DL/...). Bitrate and other attributes are untouched.
 */
export function formatVersionDetail({
  label,
  fileSize,
  scanText,
}: {
  label?: string;
  fileSize?: number;
  scanText?: string;
}): string {
  const parts: string[] = [];
  const size = formatFileSize(fileSize);
  const releaseName = prettifyReleaseName(
    size ? stripReleaseSizeToken(label ?? "") : (label ?? ""),
  );
  if (releaseName) parts.push(releaseName);
  if (size) parts.push(size);
  const hint = scanText ? extractSourceHint(scanText) : null;
  if (hint) parts.push(hint);
  return parts.join(" · ");
}

// Four-digit years, excluding a "1920x1080"-style resolution token. Used only
// to detect a year that would otherwise repeat in the same row.
const YEAR_TOKEN = /\b((?:19|20)\d{2})\b(?!x)/g;

function releaseYears(text?: string): string[] {
  if (!text) return [];
  return [...new Set(text.match(YEAR_TOKEN) ?? [])];
}

function stripYears(text: string, years: readonly string[]): string {
  if (!text || years.length === 0) return text;
  let out = text;
  for (const year of years) {
    out = out.replace(new RegExp(`[._\\- ]*\\b${year}\\b[._\\- ]*`, "g"), " ");
  }
  return out.replace(/\s{2,}/g, " ").trim();
}

/**
 * The fallback title the Media Info dialog shows when a version has no quality
 * summary. It is the file name with the parts that already appear on the
 * detail line removed: the embedded size when the structured `fileSize` is
 * known, and a year that is also on the detail line. When the file name holds
 * the only size evidence, it is kept verbatim (and left unprettified so a
 * decimal size like "9.31GB" is not mangled by the dot-to-space prettifier).
 */
export function buildVersionFallbackTitle(
  fileName: string | undefined,
  { fileSize, detailLine }: { fileSize?: number; detailLine?: string },
): string {
  const sanitized = sanitizeVersionLabel(fileName);
  if (!sanitized) return "";
  const hasStructuredSize = formatFileSize(fileSize).length > 0;
  let label = hasStructuredSize ? stripReleaseSizeToken(sanitized) : sanitized;
  const duplicateYears = releaseYears(detailLine);
  if (duplicateYears.length > 0) {
    label = stripYears(label, duplicateYears);
  }
  const stillHasSize = /\b\d+(?:\.\d+)?\s*(?:TB|GB|MB)\b/i.test(label);
  return stillHasSize ? label.trim() : prettifyReleaseName(label);
}

/**
 * Atmos evidence for the audio stream a version's codec_audio describes. The
 * scanner takes codec_audio from the first audio stream, so the first track's
 * profile and titles apply when its codec agrees.
 */
export function versionAudioAtmosEvidence(version: FileVersion): string | undefined {
  const first = version.audio_tracks?.[0];
  if (!first?.codec || !version.codec_audio) return undefined;
  return first.codec.toLowerCase() === version.codec_audio.toLowerCase()
    ? audioTrackAtmosEvidence(first)
    : undefined;
}

export function formatPageCount(pages?: number): string {
  if (!pages || pages <= 0) return "";
  return `${pages.toLocaleString()} ${pages === 1 ? "page" : "pages"}`;
}

export function formatAddedAt(value?: string): string {
  if (!value) return "";
  const date = new Date(value);
  if (Number.isNaN(date.getTime())) return "";
  return new Intl.DateTimeFormat("en-US", {
    dateStyle: "medium",
    timeStyle: "short",
  }).format(date);
}

export function formatLanguageName(language?: string): string {
  if (!language) return "";

  const trimmed = language.trim();
  const normalized = trimmed.toLowerCase();
  if (!normalized) return "";

  const standardizedName = englishLanguageName(trimmed);
  if (standardizedName) return standardizedName;

  if (normalized.length > 3) {
    return trimmed
      .split(/[\s_-]+/)
      .filter(Boolean)
      .map((part) => part[0]?.toUpperCase() + part.slice(1).toLowerCase())
      .join(" ");
  }
  return getLanguageName(trimmed);
}

const SOURCE_HINT_PATTERNS: Array<{ pattern: RegExp; canonical: string }> = [
  { pattern: /\bremux\b/i, canonical: "Remux" },
  { pattern: /\bweb-dl\b/i, canonical: "WEB-DL" },
  { pattern: /\bwebrip\b/i, canonical: "WEBRip" },
  { pattern: /\bbluray\b/i, canonical: "BluRay" },
  { pattern: /\bbdrip\b/i, canonical: "BDRip" },
  { pattern: /\bhdtv\b/i, canonical: "HDTV" },
  { pattern: /\bdvdrip\b/i, canonical: "DVDRip" },
];

export function extractSourceHint(fileName: string): string | null {
  for (const { pattern, canonical } of SOURCE_HINT_PATTERNS) {
    if (pattern.test(fileName)) return canonical;
  }
  return null;
}

export function metadataLine(parts: Array<string | undefined | false>): string {
  return parts.filter(Boolean).join(" \u00B7 ");
}

export function videoTitle(track: VersionVideoTrack): string {
  return (
    track.title ||
    [track.width && track.height ? `${track.width}x${track.height}` : "", track.codec]
      .filter(Boolean)
      .join(" ") ||
    "Video"
  );
}

export function audioTitle(track: VersionAudioTrack): string {
  return (
    track.title ||
    track.embedded_title ||
    [track.language, track.codec, formatChannels(track.channels)].filter(Boolean).join(" ") ||
    "Audio"
  );
}

export function subtitleTitle(track: VersionSubtitleTrack): string {
  const language = formatLanguageName(track.language);
  const title = track.title || track.embedded_title || track.codec || "Subtitle";

  const languageLower = language.toLowerCase();
  const titleLower = title.toLowerCase();

  if (language && title && !titleLower.includes(languageLower)) {
    return `${language} - ${title}`;
  }

  return title || language;
}

export function compactVideoMeta(track: VersionVideoTrack): string {
  return metadataLine([
    track.profile,
    track.aspect_ratio,
    track.frame_rate ? `${track.frame_rate} fps` : "",
    formatBitrate(track.bitrate),
    track.bit_depth ? `${track.bit_depth}-bit` : "",
    track.video_range,
    track.dolby_vision,
    track.color_space,
    track.interlaced ? "Interlaced" : "",
  ]);
}

export function compactAudioMeta(track: VersionAudioTrack): string {
  return metadataLine([
    track.layout,
    formatBitrate(track.bitrate),
    formatSampleRate(track.sample_rate),
    track.bit_depth ? `${track.bit_depth}-bit` : "",
  ]);
}

export function compactSubtitleMeta(track: VersionSubtitleTrack): string {
  return metadataLine([
    track.external ? "External" : "Embedded",
    track.forced ? "Forced" : "",
    track.hearing_impaired ? "HI" : "",
    track.default ? "Default" : "",
    track.resolution,
  ]);
}
