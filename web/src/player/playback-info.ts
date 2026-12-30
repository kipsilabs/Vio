import {
  audioTrackHasAtmos,
  audioTrackLabel,
  dolbyVisionLabel,
  formatBitrate,
  formatCodecLabel,
  formatFileSize,
  formatMbpsFromKbps,
  formatSampleRate,
  mentionsAtmos,
} from "@/lib/mediaFormat";
import { videoRangeLabel } from "@/lib/videoRange";
import type { DiskBufferContents } from "./diskBuffer";
import type { BrowserEngineOutput } from "./engine";
import type { DeliveryV3, PlanV3 } from "./protocol-v3";
import {
  QUALITY_ORIGINAL_V3,
  normalizeQualityPreferenceV3,
  TRANSFORMATION_AUDIO_TO_AAC_V3,
  TRANSFORMATION_VIDEO_TO_H264_V3,
} from "./protocol-v3";
import type { PlayerAudioTrack, PlayerFileVersion, PlayerVideoTrack, QualityOption } from "./types";
import { formatDecimal } from "@/lib/numberFormat";
import { formatTime } from "./utils/formatTime";

/** `t`, or a component's `useT()` result. */
type Translate = (id: MessageKey, values?: TextValues) => string;

export interface RuntimePlaybackStats {
  playerWidth?: number;
  playerHeight?: number;
  videoWidth?: number;
  videoHeight?: number;
  droppedFrames?: number | null;
  corruptedFrames?: number | null;
  /** Player time. */
  currentTime?: number;
}

export interface PlaybackInfoRow {
  label: string;
  value: string;
}

export interface PlaybackInfoSection {
  title: string;
  rows: PlaybackInfoRow[];
}

interface BuildPlaybackInfoSectionsInput {
  streamUrl: string;
  plan: PlanV3;
  currentSourceVersion?: PlayerFileVersion;
  requestedVersion?: PlayerFileVersion;
  runtimeStats: RuntimePlaybackStats;
  /** True while the browser decode engine plays the stream instead of the media element. */
  browserEngine?: boolean;
  browserOutput?: BrowserEngineOutput;
  diskBuffered?: DiskBufferContents | null;
}

export function buildPlaybackInfoSections({
  streamUrl,
  plan,
  currentSourceVersion,
  requestedVersion,
  runtimeStats,
  browserEngine = false,
  browserOutput,
  diskBuffered,
}: BuildPlaybackInfoSectionsInput): PlaybackInfoSection[] {
  const videoTrack = currentSourceVersion ? pickVideoTrack(currentSourceVersion) : undefined;
  const audioTrack = currentSourceVersion ? pickAudioTrack(currentSourceVersion) : undefined;
  const requestedSource =
    requestedVersion &&
    currentSourceVersion &&
    requestedVersion.file_id !== currentSourceVersion.file_id
      ? formatRequestedSourceVersion(requestedVersion)
      : null;

  return [
    {
      title: "Player",
      rows: [
        {
          label: t("web.player.info.player"),
          value: browserEngine
            ? t("web.player.info.playerBrowserDecoder")
            : t("web.player.info.playerHtmlVideo"),
        },
        ...(browserOutput
          ? [
              {
                label: t("web.player.info.videoRangeType"),
                value: browserOutput.dynamicRange.toUpperCase(),
              },
              ...(browserOutput.audioChannels
                ? [
                    {
                      label: t("web.player.info.audioCodec"),
                      value: `PCM ${browserOutput.audioChannels === 8 ? "7.1" : browserOutput.audioChannels === 6 ? "5.1" : "2.0"}`,
                    },
                  ]
                : []),
            ]
          : []),
        { label: t("web.player.info.playMethod"), value: formatDelivery(plan.delivery) },
        { label: t("web.player.info.protocol"), value: formatProtocol(streamUrl) },
        { label: t("web.player.info.streamType"), value: formatStreamType(plan) },
        ...(diskBuffered
          ? [
              {
                label: t("web.player.info.diskBuffer"),
                value: formatDiskBuffer(diskBuffered, runtimeStats.currentTime ?? 0),
              },
            ]
          : []),
        ...(requestedSource
          ? [{ label: t("web.player.info.autoSwitchedFrom"), value: requestedSource }]
          : []),
      ],
    },
    {
      title: "Video Info",
      rows: [
        {
          label: "Player dimensions",
          value: formatDimensions(runtimeStats.playerWidth, runtimeStats.playerHeight),
        },
        {
          label: "Video resolution",
          value: formatDimensions(runtimeStats.videoWidth, runtimeStats.videoHeight),
        },
        {
          label: "Dropped frames",
          value: formatFrameCount(runtimeStats.droppedFrames),
        },
        {
          label: "Corrupted frames",
          value: formatFrameCount(runtimeStats.corruptedFrames),
        },
      ],
    },
    {
      title: "Playback Stream Info",
      rows: [
        {
          label: "Video codec",
          value: formatDeliveredVideoCodec(plan),
        },
        {
          label: "Audio codec",
          value: formatDeliveredAudioCodec(plan),
        },
      ],
    },
    {
      title: "Current Source File",
      rows: [
        {
          label: "Container",
          value: displayValue(currentSourceVersion?.container),
        },
        {
          label: "Size",
          value: formatFileSize(currentSourceVersion?.file_size, {
            iecUnits: true,
            fallback: "—",
          }),
        },
        {
          label: "Bitrate",
          value: formatMbpsFromKbps(currentSourceVersion?.bitrate),
        },
        {
          label: "Video codec",
          value: formatOriginalVideoCodec(currentSourceVersion, videoTrack),
        },
        {
          label: "Video bitrate",
          value: formatMbpsFromKbps(videoTrack?.bitrate),
        },
        {
          label: "Video range type",
          value: formatVideoRangeType(currentSourceVersion, videoTrack),
        },
        {
          label: "Color range",
          value: formatColorRange(videoTrack?.color_range),
        },
        {
          label: "Audio codec",
          value: formatOriginalAudioCodec(currentSourceVersion, audioTrack),
        },
        {
          label: "Audio bitrate",
          value: formatBitrate(audioTrack?.bitrate, "—"),
        },
        {
          label: "Audio channels",
          value: formatAudioChannels(currentSourceVersion, audioTrack),
        },
        {
          label: "Audio sample rate",
          value: formatSampleRate(audioTrack?.sample_rate, "—"),
        },
      ],
    },
  ];
}

/**
 * Turns the plan's quality ladder into menu entries.
 *
 * The server owns the ladder: this maps its fixed rungs onto the menu's shape.
 * `id` is the rung's own label, which is what a `quality_change` replan sends
 * back. The `auto` entry is prepended locally because it is a *preference*,
 * not a rung, and it is also how the viewer returns to the source: Auto plays
 * the original file whenever the device and connection can carry it. Older
 * servers still list that source as an "original" entry, which is dropped
 * here.
 */
export function qualityOptionsFromPlanV3(plan: PlanV3): QualityOption[] {
  const rungs = plan.available_qualities
    .filter((quality) => quality.label !== QUALITY_ORIGINAL_V3)
    .map((quality) => ({
      id: quality.label,
      label: quality.display_name || quality.label,
      sublabel: formatQualityBitrate(quality.bitrate_kbps),
      resolution: quality.height ? `${quality.height}p` : "",
      bitrateKbps: quality.bitrate_kbps ?? 0,
    }));

  // Without a fixed rung there is nothing to choose, so there is no menu —
  // audio-only plans and clients without HLS land here.
  if (rungs.length === 0) {
    return [];
  }

  return [
    {
      id: "auto",
      label: plan.bandwidth_limit ? "Auto · limited after buffering" : "Auto",
      sublabel: "",
      resolution: "",
      bitrateKbps: 0,
    },
    ...rungs,
  ];
}

/**
 * The menu entry the current plan delivers. An auto preference lights Auto.
 * Any other preference lights the entry the server names as the plan's
 * `active_quality`, or none when the plan delivers no entry on this menu, so
 * Auto stays selectable.
 *
 * `active_quality` is authoritative and is the only path a current server
 * takes. `delivered` and `source` are a fallback for older bridge servers that
 * do not publish `active_quality` yet: see `inferActiveQualityOptionId`.
 */
export function resolveActiveQualityOptionId(
  options: QualityOption[],
  preference: string,
  activeQuality?: string,
  delivered?: EffectiveRecipeV3,
  source?: Pick<SourceDescriptorV3, "height" | "bitrate_kbps">,
): string | null {
  if (options.length === 0) return null;
  if (normalizeQualityPreferenceV3(preference) === "auto") return "auto";
  // Primary path: the server names the delivered rung.
  if (activeQuality) {
    return options.find((option) => option.id === activeQuality)?.id ?? null;
  }
  // Fallback path: an older server does not publish `active_quality`. Infer
  // the lit rung from the delivered recipe and the source it came from. This
  // never runs when the server names a rung, so there is one source of truth.
  return inferActiveQualityOptionId(options, preference, delivered, source);
}

// The server's bitrate ladder classes (bitrateLadder), smallest first.
const LADDER_CLASS_BOXES = [
  { width: 854, height: 480 },
  { width: 960, height: 540 },
  { width: 1280, height: 720 },
  { width: 1920, height: 1080 },
  { width: 3840, height: 2160 },
] as const;

/**
 * The ladder class an encoded frame belongs to: the smallest class box that
 * holds it, as the server's ladderClassForSize decides. A 1280x688 encode is
 * 720p and a 1920x800 scope encode is 1080p.
 */
function ladderClassHeight(width?: number, height?: number): number | null {
  if (!isPositive(height)) return null;
  const box = LADDER_CLASS_BOXES.find(
    (candidate) => height <= candidate.height && (!isPositive(width) || width <= candidate.width),
  );
  // A frame larger than every box is in the largest class.
  return box?.height ?? 2160;
}

/**
 * The menu rung that encodes at a ladder class's Medium bitrate. The 540p
 * class, which a low bitrate cap can choose, has no menu rung.
 */
function classMediumRungId(classHeight: number): string | null {
  switch (classHeight) {
    case 480:
      return "480p";
    case 540:
      return null;
    default:
      return `${classHeight}p-medium`;
  }
}

/**
 * FALLBACK-ONLY recipe inference for plans from servers that do not publish
 * `active_quality`. A plain 2160p/1080p/720p preference uses the ladder's
 * Medium bitrate; when that resolution cap is at or above the source, no rung
 * is lit because the source plays as-is (Auto is the source-preserving choice
 * on current servers). A reduced delivered bitrate or frame reveals a cap that
 * forced a lower class.
 */
function inferActiveQualityOptionId(
  options: QualityOption[],
  preference: string,
  delivered?: EffectiveRecipeV3,
  source?: Pick<SourceDescriptorV3, "height" | "bitrate_kbps">,
): string | null {
  // No evidence to infer from: the caller has no recipe for this plan, so leave
  // the menu unlit exactly as a plan without a named entry does today.
  if (!delivered && !source) return null;

  // A sole rung is effective regardless of the saved preference. Keep the
  // preference unchanged so it applies again when more qualities are available.
  if (options.length === 1) return options[0]!.id;

  const normalized = normalizeQualityPreferenceV3(preference).toLowerCase();
  const exact = options.find((option) => option.id.toLowerCase() === normalized);
  if (exact) return exact.id;

  const aliasHeight = qualityPreferenceHeight(normalized);
  if (aliasHeight === null) return null;

  const sourceHeight = source?.height;
  const sourceKbps = source?.bitrate_kbps;
  const deliveredKbps = delivered?.bitrate_kbps;
  const deliveredHeight = delivered?.height;
  // A smaller delivered frame shows a reduction even when the source bitrate
  // is unknown.
  const capped =
    (isPositive(deliveredKbps) && isPositive(sourceKbps) && deliveredKbps < sourceKbps) ||
    (isPositive(deliveredHeight) && isPositive(sourceHeight) && deliveredHeight < sourceHeight);
  // No Original row on this menu (upstream retires it): a source inside the cap
  // plays as-is, so no rung is lit.
  if (!capped && isPositive(sourceHeight) && sourceHeight <= aliasHeight) return null;

  // Otherwise the planner encodes at the Medium bitrate of a ladder class: the
  // preferred one, or a lower one a bitrate cap chose. The delivered frame
  // names the class; without it, assume the preferred one.
  const classHeight = ladderClassHeight(delivered?.width, delivered?.height) ?? aliasHeight;
  const rungId = classMediumRungId(classHeight);
  return options.find((option) => option.id === rungId)?.id ?? null;
}

/**
 * The label for a plain resolution preference ("1080p", "4K") when it plays
 * the source as-is and no menu row is lit; null for any other preference.
 */
export function plainResolutionLabel(preference: string): string | null {
  const height = qualityPreferenceHeight(normalizeQualityPreferenceV3(preference).toLowerCase());
  if (height === null) return null;
  return height === 2160 ? "4K" : `${height}p`;
}

/**
 * The next quality rung below what the viewer receives now, for a viewer whose
 * connection cannot keep up. The step is from the lower of the lit rung's
 * bitrate and the delivered one, since a cap can encode a lit rung below its
 * listed rate. With neither, a copy delivery steps to the top transcode rung.
 */
export function lowerQualityOption(
  options: QualityOption[],
  preference: string,
  activeQuality?: string,
  deliveredBitrateKbps?: number,
): QualityOption | null {
  const rungs = options
    .filter((option) => option.id !== "auto" && option.bitrateKbps > 0)
    .sort((a, b) => b.bitrateKbps - a.bitrateKbps);
  const activeId = resolveActiveQualityOptionId(options, preference, activeQuality);
  const active = rungs.find((option) => option.id === activeId);
  const ceiling = Math.min(
    active?.bitrateKbps ?? Infinity,
    isPositive(deliveredBitrateKbps) ? deliveredBitrateKbps : Infinity,
  );
  return rungs.find((option) => option.bitrateKbps < ceiling) ?? null;
}

function qualityPreferenceHeight(preference: string): number | null {
  switch (preference) {
    case "2160p":
    case "4k":
    case "uhd":
      return 2160;
    case "1080p":
    case "fhd":
      return 1080;
    case "720p":
    case "hd":
      return 720;
    case "480p":
    case "sd":
      return 480;
    default:
      return null;
  }
}

// Quality-menu bitrate label: Mbps with collapsed integers ("8 Mbps", not
// "8.0 Mbps") — a deliberately different display policy than the canonical
// formatBitrate/formatMbpsFromKbps in @/lib/mediaFormat.
function formatQualityBitrate(kbps?: number): string {
  if (!isPositive(kbps)) return "";
  if (kbps >= 1000) {
    const mbps = kbps / 1000;
    return mbps % 1 === 0 ? `${mbps} Mbps` : `${mbps.toFixed(1)} Mbps`;
  }
  return `${kbps} kbps`;
}

function formatRequestedSourceVersion(version: PlayerFileVersion): string {
  const parts = [
    version.resolution?.trim(),
    formatCodecLabel(version.codec_video),
    videoRangeLabel(version) || null,
  ].filter(Boolean);
  return parts.join(" ");
}

/**
 * Names the route the server chose. The plan's `delivery` is the only input:
 * whether video was re-encoded is a server decision, not something to infer
 * from codec strings.
 */
export function formatDelivery(delivery: DeliveryV3): string {
  switch (delivery) {
    case "original_http":
      return "Direct Play";
    case "server_remux_progressive":
    case "server_remux_hls":
      return "Direct Streaming";
    case "server_transcode_hls":
      return "Transcode";
  }
}

export function formatProtocol(streamUrl: string): string {
  try {
    const base = typeof window !== "undefined" ? window.location.href : "http://localhost";
    return new URL(streamUrl, base).protocol.replace(":", "");
  } catch {
    return "—";
  }
}

export function formatStreamType(plan: PlanV3): string {
  return plan.stream.protocol === "hls" ? "HLS" : "Progressive";
}

export function formatDimensions(width?: number, height?: number): string {
  if (!isPositive(width) || !isPositive(height)) {
    return "—";
  }
  return `${Math.round(width)}x${Math.round(height)}`;
}

export function formatFrameCount(value?: number | null): string {
  if (!Number.isFinite(value) || value == null || value < 0) {
    return "—";
  }
  return String(Math.round(value));
}

/**
 * What is on the wire for video, and how it got there.
 *
 * The codec comes from the plan's effective recipe and the qualifier from its
 * transformation list — the server states outright whether it re-encoded, so
 * nothing here compares codec strings to guess.
 */
export function formatDeliveredVideoCodec(plan: PlanV3): string {
  const base = formatCodecLabel(plan.effective_recipe.video_codec);
  if (base === "—") return base;
  if (plan.delivery === "original_http") return `${base} (direct)`;
  const transcoded = planTransforms(plan, TRANSFORMATION_VIDEO_TO_H264_V3);
  return `${base} (${transcoded ? "transcoded" : "copy"})`;
}

export function formatDeliveredAudioCodec(plan: PlanV3): string {
  const base = formatCodecLabel(plan.effective_recipe.audio_codec);
  if (base === "—") return base;
  if (plan.delivery === "original_http") return `${base} (direct)`;
  const transcoded = planTransforms(plan, TRANSFORMATION_AUDIO_TO_AAC_V3);
  return `${base} (${transcoded ? "transcoded" : "copy"})`;
}

function planTransforms(plan: PlanV3, name: string): boolean {
  return plan.transformations.some(
    (transformation) => transformation.executor === "server" && transformation.name === name,
  );
}

export function formatOriginalVideoCodec(
  version?: PlayerFileVersion,
  track?: PlayerVideoTrack,
): string {
  const codec = formatCodecLabel(track?.codec || version?.codec_video);
  if (codec === "—") {
    return "—";
  }
  return [codec, track?.profile].filter(Boolean).join(" ");
}

export function formatVideoRangeType(
  version?: PlayerFileVersion,
  track?: PlayerVideoTrack,
): string {
  if (track?.dolby_vision) {
    const dolbyVision = dolbyVisionLabel(track.dolby_vision);
    return track.video_range ? `${dolbyVision} (${track.video_range})` : dolbyVision;
  }
  if (track?.video_range) {
    return track.video_range;
  }
  if (version) {
    return videoRangeLabel(version) || "SDR";
  }
  return "—";
}

export function formatColorRange(value?: string): string {
  switch (value?.trim().toLowerCase()) {
    case "tv":
      return "Limited (tv)";
    case "pc":
      return "Full (pc)";
    case "unknown":
      return "Unknown";
    default:
      return "—";
  }
}

export function formatOriginalAudioCodec(
  version?: PlayerFileVersion,
  track?: PlayerAudioTrack,
): string {
  const title = track?.title || track?.embedded_title;
  // An Atmos track whose title does not say so, such as the codec's long
  // name the scanner gives an untagged track, shows its family label.
  if (track?.codec && audioTrackHasAtmos(track) && !mentionsAtmos(title)) {
    return audioTrackLabel(track);
  }
  if (title) {
    return title;
  }
  return formatCodecLabel(track?.codec || version?.codec_audio);
}

export function formatAudioChannels(version?: PlayerFileVersion, track?: PlayerAudioTrack): string {
  const channels = track?.channels ?? version?.audio_channels;
  return isPositive(channels) ? String(channels) : "—";
}

function pickVideoTrack(version: PlayerFileVersion): PlayerVideoTrack | undefined {
  return version.video_tracks?.[0];
}

function pickAudioTrack(version: PlayerFileVersion): PlayerAudioTrack | undefined {
  return version.audio_tracks?.find((track) => track.default) ?? version.audio_tracks?.[0];
}

function displayValue(value?: string): string {
  return value && value.trim() ? value : "—";
}

function isPositive(value?: number): value is number {
  return Number.isFinite(value) && value != null && value > 0;
}

function formatDiskBuffer({ bytes, ranges }: DiskBufferContents, currentTime: number): string {
  const current = ranges.find(([start, end]) => start <= currentTime && currentTime < end);
  return t("web.player.info.diskBufferValue", {
    size: formatFileSize(bytes),
    time: formatTime(current ? current[1] - currentTime : 0),
  });
}
