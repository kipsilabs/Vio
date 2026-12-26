import type { SubtitleDynamicRange } from "@/lib/subtitleBrightness";
import { useLayoutEffect, useRef, useState, type MouseEvent, type ReactNode } from "react";
import {
  Info,
  ListVideo,
  Maximize,
  Minimize,
  MoreHorizontal,
  Pause,
  PictureInPicture2,
  Play,
  RotateCcw,
  RotateCw,
  Scaling,
  SkipBack,
  SkipForward,
  Tags,
  AudioLines,
} from "lucide-react";
import { CircleButton } from "./CircleButton";
import { SeekBar } from "./SeekBar";
import { formatTime } from "../utils/formatTime";
import { VolumeControl } from "./VolumeControl";
import { QualityMenu } from "./QualityMenu";
import { SubtitleMenu } from "./SubtitleMenu";
import { AudioTrackMenu } from "./AudioTrackMenu";
import { ChaptersMenu } from "./ChaptersMenu";
import type {
  MarkerKind,
  MarkerRegionView,
  PlayerAudioTrack,
  PlayerChapter,
  PlayerIndexerRelease,
  PlayerSubtitleInfo,
  QualityOption,
  VideoFitMode,
} from "../types";
import type { PlayerTrickplay } from "../trickplay";
import type { VersionInfo } from "./QualityMenu";
import type { EffectiveRecipeV3, SourceDescriptorV3 } from "../protocol-v3";
import type { PlayerConfig } from "../context/PlayerConfigContext";
import type { SubtitleSync } from "../hooks/useSubtitleSync";
import { useCoarsePointer } from "../hooks/useCoarsePointer";
import { PlayerMenuSurface } from "./PlayerMenuSurface";

interface PlayerControlsProps {
  /** The profile's rewind/fast-forward intervals, shown on the transport buttons. */
  skipSeconds: { back: number; forward: number };
  /** Directional skips; the player owns the timeline math (offsets, pending seeks). */
  onSkip: { back: () => void; forward: () => void };
  // Visibility
  visible: boolean;
  // Video state
  playing: boolean;
  currentTime: number;
  duration: number;
  buffered: TimeRanges | null;
  // Seek bar markers
  chapters?: PlayerChapter[];
  regions?: MarkerRegionView[];
  /** Where a tuned channel is, in seconds; marked on the seek bar. */
  liveEdge?: number;
  // Seek bar previews
  trickplay?: PlayerTrickplay | null;
  trickplayUpdatedAt?: number;
  onTrickplayError?: () => void;
  // Marker editing
  editing?: boolean;
  activeEditKind?: MarkerKind | null;
  onRegionEdgeChange?: (kind: MarkerKind, edge: "start" | "end", seconds: number) => void;
  markerEditAvailable?: boolean;
  markerEditActive?: boolean;
  onToggleMarkerEdit?: () => void;
  volume: number;
  muted: boolean;
  isFullscreen: boolean;
  videoFit: VideoFitMode;
  onVideoFitToggle: () => void;
  // Subtitles
  subtitleTracks: PlayerSubtitleInfo[];
  activeSubtitleIndex: number | null;
  onSubtitleSelect: (index: number | null) => void;
  subtitleDelayMs: number;
  onSubtitleDelayChange: (ms: number) => void;
  /** True while the server's subtitle inventory is declared, not probed. */
  subtitleInventoryProvisional?: boolean;
  /** True while deferred track enumeration is still running. */
  inventoryPending?: boolean;
  /** True when track discovery terminally failed or timed out. */
  inventoryFailed?: boolean;
  /**
   * Re-runs track discovery for both menus after a stalled or failed
   * provisional inventory. Absent means the menu only restarts its own
   * discovery window.
   */
  onRetryInventory?: () => void;
  preferredSubtitleLanguage?: string | null;
  mediaFileId?: number;
  playerConfig?: PlayerConfig;
  onRefreshSubtitles?: () => void;
  onSubtitleJobAccepted?: (jobId: string, resultSubtitleId?: string) => void;
  sessionId?: string;
  getSubtitleStartPosition?: () => number;
  subtitleSync?: SubtitleSync;
  // Audio
  audioTracks: PlayerAudioTrack[];
  /** The applied row, or null when no row matched the committed selection. */
  activeAudioIndex: number | null;
  onAudioSelect?: (index: number, currentPosition: number) => void;
  /**
   * True while a replace or replan is in flight and the on-screen track
   * inventory still belongs to the outgoing plan. Keeps the audio and subtitle
   * menus shut so a pick cannot be read off that stale inventory.
   */
  trackMenusLocked?: boolean;
  /** True while the server's audio inventory is declared, not probed. */
  audioInventoryProvisional?: boolean;
  // Quality
  qualityOptions: QualityOption[];
  activeQualityId: string;
  /** The plan's `active_quality`, the menu entry it delivers. */
  activeQuality?: string;
  /** Fallback inputs for servers that do not publish `active_quality`. */
  deliveredRecipe?: EffectiveRecipeV3;
  playbackSource?: Pick<SourceDescriptorV3, "height" | "bitrate_kbps">;
  isTranscoding: boolean;
  qualityError: string | null;
  onQualitySelect: (id: string) => void;
  // Version switching
  versions?: VersionInfo[];
  /** Releases on the indexers that are not downloaded on the provider yet. */
  indexerReleases?: PlayerIndexerRelease[];
  /** The item id, so the menu can request an indexer release. */
  contentId?: string;
  versionLocked?: boolean;
  onSwitchVersion?: (fileId: number) => void;
  /** Arms automatic version fallback from the version menu's Auto row. */
  onSelectAutoVersion?: () => void;
  /** Whether automatic version fallback is currently armed. */
  autoFallback?: boolean;
  onRefreshVersions?: () => Promise<void>;
  onCancelRefresh?: () => Promise<void> | void;
  // Speed. Omitted while something else owns the rate (a Watch Party room).
  playbackSpeed?: number;
  onPlaybackSpeedChange?: (rate: number) => void;
  // PiP
  onTogglePiP?: () => void;
  // Playback info
  showPlaybackInfo: boolean;
  onTogglePlaybackInfo: () => void;
  // Episode navigation
  hasPrevEpisode?: boolean;
  hasNextEpisode?: boolean;
  onPrevEpisode?: () => void;
  onNextEpisode?: () => void;
  // Title strip
  title?: string;
  subtitleLabel?: string;
  /**
   * A tuned channel's own header: drawn at the head of the bottom controls,
   * in place of the title wherever a layout would draw one.
   */
  liveHeader?: ReactNode;
  liveAction?: ReactNode;
  /** The IANA zone clock times are shown in; the device's when not given. */
  clockTimeZone?: string;
  /** That zone in a few letters, written after a clock time. */
  clockTimeZoneLabel?: string;
  // Callbacks
  onPlayPause: () => void;
  onSeek: (seconds: number) => void;
  onVolumeChange: (volume: number) => void;
  onMutedChange: (muted: boolean) => void;
  /** Absent when fullscreen cannot work, such as engine playback on iPhone. */
  onFullscreenToggle?: () => void;
  onSurfaceTap?: (event: MouseEvent<HTMLElement>) => void;
  /** The Watch Companion button; absent when the companion is not available. */
  companionButton?: ReactNode;
}

/**
 * Below this width (in rem, so large text counts) the utility rail no longer
 * fits beside the transport: secondary controls move into More and the
 * transport moves over the picture.
 */
const FULL_LAYOUT_MIN_REM = 64;

/**
 * Below this width (in rem) a bottom row holding the Companion button has no
 * room for the transport, which then moves over the picture. Without the button
 * player-hud.css makes that move below 48rem.
 */
const COMPANION_ROW_MIN_REM = 56;

/** .hud-transport-btn's width. */
const TRANSPORT_BUTTON_REM = 3;
/** The docked transport's sizings, largest first; play is .hud-play-btn(--large). */
const DOCK_TRANSPORT_SIZINGS = [
  { large: true, playRem: 4.5, gapRem: 1.25, gapClass: "gap-5" },
  { large: false, playRem: 3.75, gapRem: 0.75, gapClass: "gap-3" },
  { large: false, playRem: 3.75, gapRem: 0.375, gapClass: "gap-1.5" },
] as const;

export function PlayerControls({
  skipSeconds,
  onSkip,
  visible,
  playing,
  currentTime,
  duration,
  buffered,
  chapters,
  regions,
  liveEdge,
  trickplay,
  trickplayUpdatedAt,
  onTrickplayError,
  editing,
  activeEditKind,
  onRegionEdgeChange,
  markerEditAvailable = false,
  markerEditActive = false,
  onToggleMarkerEdit,
  volume,
  muted,
  isFullscreen,
  videoFit,
  onVideoFitToggle,
  subtitleTracks,
  activeSubtitleIndex,
  onSubtitleSelect,
  subtitleDelayMs,
  onSubtitleDelayChange,
  subtitleInventoryProvisional = false,
  inventoryPending = false,
  inventoryFailed = false,
  onRetryInventory,
  preferredSubtitleLanguage,
  mediaFileId,
  playerConfig,
  onRefreshSubtitles,
  onSubtitleJobAccepted,
  sessionId,
  getSubtitleStartPosition,
  subtitleSync,
  audioTracks,
  activeAudioIndex,
  onAudioSelect,
  trackMenusLocked = false,
  audioInventoryProvisional = false,
  qualityOptions,
  activeQualityId,
  activeQuality,
  deliveredRecipe,
  playbackSource,
  isTranscoding,
  qualityError,
  onQualitySelect,
  versions,
  indexerReleases,
  contentId,
  versionLocked,
  onSwitchVersion,
  onSelectAutoVersion,
  autoFallback,
  onRefreshVersions,
  onCancelRefresh,
  playbackSpeed,
  onPlaybackSpeedChange,
  onTogglePiP,
  showPlaybackInfo,
  onTogglePlaybackInfo,
  hasPrevEpisode = false,
  hasNextEpisode = false,
  onPrevEpisode,
  onNextEpisode,
  title,
  subtitleLabel,
  liveHeader,
  liveAction,
  clockTimeZone,
  clockTimeZoneLabel,
  onPlayPause,
  onSeek,
  onVolumeChange,
  onMutedChange,
  onFullscreenToggle,
  onSurfaceTap,
  companionButton,
}: PlayerControlsProps) {
  const isCoarsePointer = useCoarsePointer();
  const controlsRef = useRef<HTMLDivElement>(null);
  const [narrowPlayer, setNarrowPlayer] = useState(false);
  const compactControls = isCoarsePointer || narrowPlayer;
  const companionCrowded =
    Boolean(companionButton) && size.width > 0 && size.width < COMPANION_ROW_MIN_REM * size.rem;
  // The finish time follows the bar while it is dragged.
  const [scrubTime, setScrubTime] = useState<number | null>(null);
  const endsAt = usePlayerEndTime(
    scrubTime ?? currentTime,
    duration,
    playbackSpeed ?? 1,
    visible,
    clockTimeZone,
    clockTimeZoneLabel,
  );

  useLayoutEffect(() => {
    const element = controlsRef.current;
    if (!element || typeof ResizeObserver === "undefined") return;
    const measure = () => setNarrowPlayer(element.clientWidth < 1536);
    measure();
    const observer = new ResizeObserver(measure);
    observer.observe(element);
    return () => observer.disconnect();
  }, []);
  const [overflowOpen, setOverflowOpen] = useState(false);
  const [audioOpen, setAudioOpen] = useState(false);
  const [chaptersOpen, setChaptersOpen] = useState(false);
  // Discard compact menus when switching layouts so they cannot reappear
  // after a resize or fullscreen round trip.
  if (!compactControls && (overflowOpen || audioOpen || chaptersOpen)) {
    setOverflowOpen(false);
    setAudioOpen(false);
    setChaptersOpen(false);
  }
  const handleSkipBack = onSkip.back;
  const handleSkipForward = onSkip.forward;
  // When playing any episode in a series (even the first or last), reserve
  // both prev/next slots so the cluster remains symmetric around the play
  // button. Movies (no episode nav at all) skip the slots entirely.
  const showEpisodeSlots = hasPrevEpisode || hasNextEpisode;
  // The upright-phone dock's transport row cannot wrap or shrink, so it takes
  // the largest sizing that fits across the player (less the dock's 1rem
  // sides): the large play button with wide gaps, then standard sizes, then
  // tight gaps.
  const dockSlots = showEpisodeSlots ? 5 : 3;
  const dockSizing =
    DOCK_TRANSPORT_SIZINGS.find(
      ({ playRem, gapRem }) =>
        ((dockSlots - 1) * (TRANSPORT_BUTTON_REM + gapRem) + playRem + 2) * size.rem <= size.width,
    ) ?? DOCK_TRANSPORT_SIZINGS[DOCK_TRANSPORT_SIZINGS.length - 1]!;
  const pipAvailable = Boolean(onTogglePiP) && document.pictureInPictureEnabled;

  const activeChapterIndex = findActiveChapterIndex(chapters ?? [], currentTime);
  const chapterTitle =
    chapters && chapters.length > 1 && activeChapterIndex >= 0
      ? chapters[activeChapterIndex]?.title
      : undefined;
  // A channel's header says what is playing; the title block keeps the times.
  const titleProps = liveHeader ? { endsAt } : { title, subtitleLabel, chapterTitle, endsAt };
  const remaining = Math.max(0, duration - currentTime);

  // A phone held upright letterboxes the picture into a band mid-screen. The
  // HUD then gathers around that band: the title just above it and the
  // controls, transport included, just below it.
  const dock =
    isCoarsePointer && videoFit === "contain"
      ? portraitDock(size.width, size.height, videoAspect, size.rem)
      : null;
  const dockTop = dock ? dock.pictureBottom + 0.75 * size.rem : null;
  const portraitTitleBottom = dock ? size.height - dock.pictureTop + 0.75 * size.rem : null;

  // A phone on its side: the title shares the control row, so the dock stays
  // short enough for the transport to sit at the screen's vertical centre.
  const landscapeTouch = isCoarsePointer && dockTop === null && size.width > size.height;

  // A short touch player (landscape phone, large text) has no room above the
  // dock for the floating transport; it joins the dock's control row instead.
  const inlineTransport =
    isCoarsePointer &&
    dockTop === null &&
    size.dock > 0 &&
    size.height - 4 * size.rem - size.dock < 5.5 * size.rem;

  // The floating touch transport centres on the screen when it clears both
  // the top bar (4rem) and the dock; otherwise it centres in the gap between.
  const halfTransport = 1.875 * size.rem;
  const transportCentred =
    size.height / 2 - halfTransport >= 4 * size.rem &&
    size.height / 2 + halfTransport + 0.5 * size.rem <= size.height - size.dock;

  // A centred cluster reserves both episode slots so play stays on the
  // centreline; a left-aligned row shows only the buttons that apply.
  const transport = (large: boolean, reserveSlots = true) => (
    <>
      {showEpisodeSlots ? (
        hasPrevEpisode ? (
          <TransportButton label={t("web.player.controls.previousEpisode")} onClick={onPrevEpisode}>
            <SkipBack fill="currentColor" strokeWidth={0} />
          </TransportButton>
        ) : reserveSlots ? (
          <span aria-hidden="true" className="hud-transport-btn" />
        ) : null
      ) : null}
      <TransportButton
        label={t("web.player.controls.skipBack", { count: skipSeconds.back })}
        onClick={onSkip.back}
      >
        <SkipGlyph direction="back" seconds={skipSeconds.back} />
      </TransportButton>
      <button
        type="button"
        className={`hud-play-btn ${large ? "hud-play-btn--large" : ""}`}
        aria-label={playing ? t("web.player.controls.pause") : t("web.player.controls.play")}
        onClick={onPlayPause}
      >
        {playing ? (
          <Pause fill="currentColor" strokeWidth={0} />
        ) : (
          <Play className="translate-x-[0.0625rem]" fill="currentColor" strokeWidth={0} />
        )}
      </button>
      <TransportButton
        label={t("web.player.controls.skipForward", { count: skipSeconds.forward })}
        onClick={onSkip.forward}
      >
        <SkipGlyph direction="forward" seconds={skipSeconds.forward} />
      </TransportButton>
      {showEpisodeSlots ? (
        hasNextEpisode ? (
          <TransportButton label={t("web.player.controls.nextEpisode")} onClick={onNextEpisode}>
            <SkipForward fill="currentColor" strokeWidth={0} />
          </TransportButton>
        ) : reserveSlots ? (
          <span aria-hidden="true" className="hud-transport-btn" />
        ) : null
      ) : null}
    </>
  );

  const subtitleMenu = (
    <SubtitleMenu
      tracks={subtitleTracks}
      activeDynamicRange={activeDynamicRange}
      preferredSubtitleLanguage={preferredSubtitleLanguage}
      activeIndex={activeSubtitleIndex}
      onSelect={onSubtitleSelect}
      delayMs={subtitleDelayMs}
      onDelayChange={onSubtitleDelayChange}
      mediaFileId={mediaFileId}
      playerConfig={playerConfig}
      onRefreshSubtitles={onRefreshSubtitles}
      onSubtitleJobAccepted={onSubtitleJobAccepted}
      sessionId={sessionId}
      getSubtitleStartPosition={getSubtitleStartPosition}
      subtitleSync={subtitleSync}
      audioTracks={audioTracks}
    />
  );
  const qualityMenu = (
    <QualityMenu
      options={qualityOptions}
      activeId={activeQualityId}
      activeQuality={activeQuality}
      isTranscoding={isTranscoding}
      error={qualityError}
      onSelect={onQualitySelect}
      versions={versions}
      versionLocked={versionLocked}
      onSwitchVersion={onSwitchVersion}
      playbackSpeed={playbackSpeed}
      onPlaybackSpeedChange={onPlaybackSpeedChange}
    />
  );
  const fullscreenButton = onFullscreenToggle ? (
    <button
      type="button"
      className="hud-icon-btn"
      onClick={onFullscreenToggle}
      aria-label={
        isFullscreen ? t("web.player.controls.exitFullscreen") : t("web.player.controls.fullscreen")
      }
      title={
        isFullscreen
          ? t("web.player.controls.exitFullscreenShortcut")
          : t("web.player.controls.fullscreenShortcut")
      }
    >
      {isFullscreen ? <Minimize /> : <Maximize />}
    </button>
  ) : null;

  return (
    <div
      ref={controlsRef}
      data-compact={compactControls}
      data-touch={isCoarsePointer}
      data-companion-crowded={companionCrowded}
      className={`player-controls hud absolute inset-0 z-10 transition-opacity duration-300 ${
        visible ? "opacity-100" : "pointer-events-none opacity-0"
      }`}
      onClick={onSurfaceTap ?? onPlayPause}
    >
      {/* Gradient scrim — darkens the bottom of the frame just enough that
          white controls stay legible without washing out the picture. */}
      <div className="player-scrim pointer-events-none absolute inset-0" />

      {/* Touch transport cluster. pointer-events pass through the empty area
          so surface taps still toggle controls / double-tap-seek; only the
          cluster itself is interactive. */}
      {compactControls && (
        <div className="player-compact-transport pointer-events-none absolute inset-0 z-10 flex items-center justify-center px-[max(0.75rem,env(safe-area-inset-left))]">
          <div
            className={`flex items-center gap-2 ${visible ? "pointer-events-auto" : ""}`}
            onClick={(event) => event.stopPropagation()}
          >
            {showEpisodeSlots ? (
              hasPrevEpisode ? (
                <CircleButton
                  size="md"
                  variant="secondary"
                  ariaLabel="Previous episode"
                  onClick={onPrevEpisode}
                >
                  <SkipBack className="h-5 w-5" fill="currentColor" />
                </CircleButton>
              ) : (
                <ClusterSlotSpacer size="md" />
              )
            ) : null}
            <CircleButton
              size="md"
              variant="secondary"
              ariaLabel={`Back ${skipSeconds.back} seconds`}
              onClick={handleSkipBack}
            >
              <SkipIcon direction="back" seconds={skipSeconds.back} />
            </CircleButton>
            <button
              type="button"
              className="flex h-16 w-16 shrink-0 items-center justify-center rounded-full bg-white text-black shadow-xl focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-white"
              aria-label={playing ? "Pause" : "Play"}
              onClick={onPlayPause}
            >
              {playing ? (
                <Pause className="h-7 w-7" fill="currentColor" strokeWidth={0} />
              ) : (
                <Play className="ml-1 h-7 w-7" fill="currentColor" strokeWidth={0} />
              )}
            </button>
            <CircleButton
              size="md"
              variant="secondary"
              ariaLabel={`Forward ${skipSeconds.forward} seconds`}
              onClick={handleSkipForward}
            >
              <SkipIcon direction="forward" seconds={skipSeconds.forward} />
            </CircleButton>
            {showEpisodeSlots ? (
              hasNextEpisode ? (
                <CircleButton
                  size="md"
                  variant="secondary"
                  ariaLabel="Next episode"
                  onClick={onNextEpisode}
                >
                  <SkipForward className="h-5 w-5" fill="currentColor" />
                </CircleButton>
              ) : (
                <ClusterSlotSpacer size="md" />
              )
            ) : null}
          </div>
        </div>
      )}

      {portraitTitleBottom !== null && !liveHeader ? (
        <div
          className="hud-portrait-title pointer-events-none absolute inset-x-0 z-10 flex px-[max(1.25rem,env(safe-area-inset-left))]"
          style={{ bottom: portraitTitleBottom }}
        >
          <TitleBlock {...titleProps} />
        </div>
      ) : null}

      <div
        className="player-hud player-rise absolute inset-x-0 bottom-0 z-10 px-[max(0.75rem,env(safe-area-inset-left))] pt-4 pb-[max(0.75rem,env(safe-area-inset-bottom))] sm:px-[max(1.5rem,env(safe-area-inset-left))] sm:pr-[max(1.5rem,env(safe-area-inset-right))] sm:pb-[max(1.25rem,env(safe-area-inset-bottom))]"
        onClick={(e) => e.stopPropagation()}
      >
        {liveHeader ? <div className="mb-2 min-w-0 px-1">{liveHeader}</div> : null}
        {/* On touch the title gets its own line; the row below is all controls. */}
        {isCoarsePointer && dockTop === null && !landscapeTouch && !liveHeader ? (
          <div className="hud-touch-title mb-1 flex px-1">
            <TitleBlock {...titleProps} />
          </div>
        ) : null}
        {/* Timeline, left to right in every language. Compact layouts flank the
            bar with elapsed and remaining time; the full layout's times sit
            with the title under it. */}
        <div dir="ltr" className="flex items-center gap-2 sm:gap-3">
          {compactControls ? (
            <span className="hud-time text-end">{formatTime(currentTime)}</span>
          ) : null}
          <div className="min-w-0 flex-1">
            <SeekBar
              currentTime={currentTime}
              duration={duration}
              buffered={buffered}
              chapters={chapters}
              regions={regions}
              liveEdge={liveEdge}
              trickplay={trickplay}
              trickplayUpdatedAt={trickplayUpdatedAt}
              onTrickplayError={onTrickplayError}
              editing={editing}
              activeEditKind={activeEditKind}
              onRegionEdgeChange={onRegionEdgeChange}
              onSeek={onSeek}
              onSkip={onSkip}
              onScrubTimeChange={setScrubTime}
            />
          </div>
          {compactControls && !liveAction ? (
            <span className="hud-time">
              <span className="sr-only">
                {t("web.player.controls.remainingTimeLabel", { time: formatTime(remaining) })}
              </span>
              <span aria-hidden="true">
                {t("web.player.controls.remainingTime", { time: formatTime(remaining) })}
              </span>
            </span>
          ) : null}
          {liveAction}
        </div>

        {dockTop !== null ? (
          <div dir="ltr" className={`mt-2 flex items-center justify-center ${dockSizing.gapClass}`}>
            {transport(dockSizing.large)}
          </div>
        ) : null}

        {compactControls ? (
          <div className="player-compact-row mt-2 flex min-w-0 items-center gap-2">
            <div className="player-compact-metadata flex min-w-0 flex-1 flex-col gap-0.5">
              {title ? (
                <div
                  className="truncate text-[15px] leading-tight font-semibold tracking-tight text-white"
                  title={title}
                >
                  {title}
                </div>
              ) : null}
              <div className="font-mono text-[11px] tracking-[0.12em] text-white/75 tabular-nums">
                {formatTime(currentTime)}
                <span className="mx-1 text-white/30">/</span>
                {formatTime(duration)}
              </div>
            ) : isCoarsePointer && !landscapeTouch ? (
              dockTop === null ? (
                <span className="flex-1" />
              ) : null
            ) : (
              <TitleBlock {...titleProps} />
            )}
            {subtitleMenu}
            {companionButton}
            {qualityMenu}
            <button
              type="button"
              className="player-utility-btn"
              aria-label="More player options"
              aria-expanded={overflowOpen}
              aria-haspopup="menu"
              onClick={() => setOverflowOpen(true)}
            >
              <MoreHorizontal className="h-5 w-5" />
            </button>
            {onFullscreenToggle && (
              <button
                type="button"
                className="player-utility-btn"
                onClick={onFullscreenToggle}
                aria-label={isFullscreen ? "Exit fullscreen" : "Fullscreen"}
              >
                {isFullscreen ? (
                  <Minimize className="h-[18px] w-[18px]" />
                ) : (
                  <Maximize className="h-[18px] w-[18px]" />
                )}
              </button>
            )}
          </div>
        ) : (
          <div className="mt-2 grid grid-cols-[minmax(0,1fr)_auto_minmax(0,1fr)] items-center gap-5">
            {/* ─── Left: Title / episode / time ─── */}
            <div className="flex min-w-0 flex-col gap-0.5">
              {title ? (
                <div
                  className="truncate text-[15px] leading-tight font-semibold tracking-tight text-white sm:text-base"
                  title={title}
                >
                  {title}
                </div>
              ) : null}
              <div className="flex items-center gap-2 text-[10px] leading-tight text-white/55 uppercase">
                {subtitleLabel ? (
                  <>
                    <span
                      className="truncate tracking-[0.22em]"
                      style={{ maxWidth: "38ch" }}
                      title={subtitleLabel}
                    >
                      {subtitleLabel}
                    </span>
                    <span className="text-white/25">·</span>
                  </>
                ) : null}
                <span className="shrink-0 font-mono text-[11px] tracking-[0.12em] whitespace-nowrap text-white/75 normal-case tabular-nums">
                  {formatTime(currentTime)}
                  <span className="mx-1 text-white/30">/</span>
                  {formatTime(duration)}
                </span>
              </div>
            </div>

            {/* ─── Center: Main playback cluster ─── */}
            {/* When ANY episode navigation exists (series context), both the
              prev and next slots are reserved so the play button stays
              exactly on the cluster's centerline even at the first or last
              episode. For movies the slots are omitted entirely, leaving a
              symmetric 3-button cluster that's also perfectly centered. */}
            <div className="flex items-center justify-center gap-2 sm:gap-3">
              {showEpisodeSlots ? (
                hasPrevEpisode ? (
                  <CircleButton
                    size="sm"
                    variant="secondary"
                    ariaLabel="Previous episode"
                    onClick={onPrevEpisode}
                  >
                    <SkipBack className="h-[18px] w-[18px]" fill="currentColor" />
                  </CircleButton>
                ) : (
                  <ClusterSlotSpacer size="sm" />
                )
              ) : null}

              <CircleButton
                size="sm"
                variant="secondary"
                ariaLabel={`Back ${skipSeconds.back} seconds`}
                onClick={handleSkipBack}
              >
                <SkipIcon direction="back" seconds={skipSeconds.back} />
              </CircleButton>

              <CircleButton
                size="md"
                variant="primary"
                ariaLabel={playing ? "Pause" : "Play"}
                onClick={onPlayPause}
                data-paused={!playing}
              >
                {playing ? (
                  <Pause className="h-6 w-6" strokeWidth={0} fill="currentColor" />
                ) : (
                  <Play className="ml-[2px] h-6 w-6" strokeWidth={0} fill="currentColor" />
                )}
              </CircleButton>

              <CircleButton
                size="sm"
                variant="secondary"
                ariaLabel={`Forward ${skipSeconds.forward} seconds`}
                onClick={handleSkipForward}
              >
                <SkipIcon direction="forward" seconds={skipSeconds.forward} />
              </CircleButton>

              {showEpisodeSlots ? (
                hasNextEpisode ? (
                  <CircleButton
                    size="sm"
                    variant="secondary"
                    ariaLabel="Next episode"
                    onClick={onNextEpisode}
                  >
                    <SkipForward className="h-[18px] w-[18px]" fill="currentColor" />
                  </CircleButton>
                ) : (
                  <ClusterSlotSpacer size="sm" />
                )
              ) : null}
            </div>

            {/* ─── Right: Utility rail ─── */}
            <div className="flex items-center justify-end gap-0.5">
              <div className="shrink-0">
                <VolumeControl
                  volume={volume}
                  muted={muted}
                  onVolumeChange={onVolumeChange}
                  onMutedChange={onMutedChange}
                />
              </div>

              <div className="player-hud-divider mx-1" />

              {onAudioSelect && (
                <AudioTrackMenu
                  tracks={audioTracks}
                  activeIndex={appliedAudioIndex}
                  onSelect={onAudioSelect}
                  currentPosition={currentTime}
                  locked={trackMenusLocked}
                  provisional={audioInventoryProvisional}
                  pending={inventoryPending}
                  failed={inventoryFailed}
                  onRetryDiscovery={onRetryInventory}
                />
              )}

              <ChaptersMenu chapters={chapters ?? []} currentTime={currentTime} onSeek={onSeek} />
              {companionButton}
              <span aria-hidden="true" className="mx-1.5 h-6 w-px bg-white/15" />
              {qualityMenu}
              <MoreMenu
                open={overflowOpen}
                onOpenChange={setOverflowOpen}
                pipAvailable={pipAvailable}
                onTogglePiP={onTogglePiP}
                videoFit={videoFit}
                onVideoFitToggle={onVideoFitToggle}
                showPlaybackInfo={showPlaybackInfo}
                onTogglePlaybackInfo={onTogglePlaybackInfo}
                markerEditAvailable={markerEditAvailable}
                markerEditActive={markerEditActive}
                onToggleMarkerEdit={onToggleMarkerEdit}
                onReportProblem={onReportProblem}
              />

              <QualityMenu
                options={qualityOptions}
                activeId={activeQualityId}
                activeQuality={activeQuality}
                deliveredRecipe={deliveredRecipe}
                source={playbackSource}
                isTranscoding={isTranscoding}
                error={qualityError}
                onSelect={onQualitySelect}
                versions={versions}
                indexerReleases={indexerReleases}
                contentId={contentId}
                versionLocked={versionLocked}
                onSwitchVersion={onSwitchVersion}
                onSelectAutoVersion={onSelectAutoVersion}
                autoFallback={autoFallback}
                onRefreshVersions={onRefreshVersions}
                onCancelRefresh={onCancelRefresh}
                playbackSpeed={playbackSpeed}
                onPlaybackSpeedChange={onPlaybackSpeedChange}
              />

              {markerEditAvailable && onToggleMarkerEdit && (
                <button
                  type="button"
                  className="player-utility-btn"
                  onClick={onToggleMarkerEdit}
                  aria-label="Edit markers"
                  aria-pressed={markerEditActive}
                  title="Edit markers"
                  data-active={markerEditActive ? "true" : "false"}
                >
                  <Tags className="h-[18px] w-[18px]" />
                </button>
              )}

              <button
                type="button"
                className="player-utility-btn"
                onClick={onTogglePlaybackInfo}
                aria-label="Playback info"
                data-active={showPlaybackInfo ? "true" : "false"}
              >
                <Info className="h-[18px] w-[18px]" />
              </button>

              {onTogglePiP && document.pictureInPictureEnabled && (
                <button
                  type="button"
                  className="player-utility-btn"
                  onClick={onTogglePiP}
                  aria-label="Picture in Picture (P)"
                  title="Picture in Picture (P)"
                >
                  <PictureInPicture2 className="h-[18px] w-[18px]" />
                </button>
              )}

              <button
                type="button"
                className="player-utility-btn"
                onClick={onVideoFitToggle}
                aria-label="Fill screen"
                aria-pressed={videoFit === "cover"}
                title="Fill screen"
                data-active={videoFit === "cover" ? "true" : "false"}
              >
                <Scaling className="h-[18px] w-[18px]" />
              </button>

              {onFullscreenToggle && (
                <button
                  type="button"
                  className="player-utility-btn"
                  onClick={onFullscreenToggle}
                  aria-label={isFullscreen ? "Exit fullscreen" : "Fullscreen"}
                >
                  {isFullscreen ? (
                    <Minimize className="h-[18px] w-[18px]" />
                  ) : (
                    <Maximize className="h-[18px] w-[18px]" />
                  )}
                </button>
              )}
            </div>
          </div>
        )}
      </div>

      {compactControls && overflowOpen && !isCoarsePointer && (
        <button
          type="button"
          className="absolute inset-0 z-40"
          aria-label="Close menu"
          onClick={(event) => {
            event.stopPropagation();
            setOverflowOpen(false);
          }}
        />
      )}
      {compactControls && overflowOpen && (
        <PlayerMenuSurface className="player-overflow-menu" onClose={() => setOverflowOpen(false)}>
          <div className="py-1">
            {!isCoarsePointer && (
              <div className="flex items-center justify-between border-b border-white/10 px-5 py-3 text-sm text-white/80">
                <span>Volume</span>
                <VolumeControl
                  volume={volume}
                  muted={muted}
                  onVolumeChange={onVolumeChange}
                  onMutedChange={onMutedChange}
                />
              </div>
            )}
            {(chapters?.length ?? 0) > 0 && (
              <OverflowAction
                icon={<ListVideo className="h-5 w-5" />}
                label="Chapters"
                onClick={() => {
                  setOverflowOpen(false);
                  setChaptersOpen(true);
                }}
              />
            )}
            <OverflowAction
              icon={<Info className="h-5 w-5" />}
              label="Playback info"
              active={showPlaybackInfo}
              onClick={() => {
                onTogglePlaybackInfo();
                setOverflowOpen(false);
              }}
            />
            {onTogglePiP && document.pictureInPictureEnabled && (
              <OverflowAction
                icon={<PictureInPicture2 className="h-5 w-5" />}
                label="Picture in Picture"
                onClick={() => {
                  onTogglePiP();
                  setOverflowOpen(false);
                }}
              />
            )}
            <OverflowAction
              icon={<Scaling className="h-5 w-5" />}
              label="Fill screen"
              active={videoFit === "cover"}
              onClick={() => {
                onVideoFitToggle();
                setOverflowOpen(false);
              }}
            />
            {markerEditAvailable && onToggleMarkerEdit && (
              <OverflowAction
                icon={<Tags className="h-5 w-5" />}
                label="Edit markers"
                active={markerEditActive}
                onClick={() => {
                  onToggleMarkerEdit();
                  setOverflowOpen(false);
                }}
              />
            )}
          </div>
        </PlayerMenuSurface>
      )}
      {compactControls && onAudioSelect && (
        <AudioTrackMenu
          tracks={audioTracks}
          activeIndex={appliedAudioIndex}
          onSelect={onAudioSelect}
          currentPosition={currentTime}
          open={audioOpen}
          onOpenChange={setAudioOpen}
          hideTrigger
          locked={trackMenusLocked}
          provisional={audioInventoryProvisional}
          pending={inventoryPending}
          failed={inventoryFailed}
          onRetryDiscovery={onRetryInventory}
        />
      )}
      {compactControls && (
        <ChaptersMenu
          chapters={chapters ?? []}
          currentTime={currentTime}
          onSeek={onSeek}
          open={chaptersOpen}
          onOpenChange={setChaptersOpen}
          hideTrigger
        />
      )}
    </div>
  );
}

function OverflowAction({
  icon,
  label,
  active = false,
  disabled = false,
  onClick,
}: {
  icon: ReactNode;
  label: string;
  active?: boolean;
  disabled?: boolean;
  onClick: () => void;
}) {
  return (
    <button
      role="menuitem"
      type="button"
      disabled={disabled}
      className={`flex min-h-12 w-full items-center gap-3 px-5 py-3 text-left text-sm disabled:cursor-not-allowed disabled:opacity-40 ${active ? "bg-white/10 text-white" : "text-white/80"}`}
      onClick={onClick}
    >
      {icon}
      <span>{label}</span>
    </button>
  );
}

/* ─────────────────────────────────────────────────────────────────────
   Internal building blocks
   ───────────────────────────────────────────────────────────────────── */

/** Invisible placeholder that reserves the exact footprint of a CircleButton
 *  so the playback cluster stays symmetric when a neighboring episode isn't
 *  available (first/last episode in a series). */
function ClusterSlotSpacer({ size }: { size: "sm" | "md" }) {
  const sizing = size === "md" ? "h-12 w-12 sm:h-14 sm:w-14" : "h-10 w-10 sm:h-11 sm:w-11";
  return <div aria-hidden="true" className={sizing} />;
}

/** Curved arrow with the skip-seconds number centered in the loop. */
function SkipIcon({ direction, seconds }: { direction: "back" | "forward"; seconds: number }) {
  const Arrow = direction === "back" ? RotateCcw : RotateCw;
  return (
    <span className="relative flex h-7 w-7 items-center justify-center">
      <Arrow className="h-7 w-7" strokeWidth={1.6} />
      <span className="absolute inset-0 flex items-center justify-center pb-[1px] text-[8.5px] font-semibold tracking-tight tabular-nums">
        {seconds}
      </span>
    </span>
  );
}
