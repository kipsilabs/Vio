import { act, cleanup, fireEvent, render, screen, waitFor } from "@testing-library/react";
import { createElement, type ReactNode } from "react";
import { afterEach, beforeEach, describe, expect, it, onTestFinished, vi } from "vitest";

import { PlayerConfigProvider, type PlayerConfig } from "../context/PlayerConfigContext";
import { useKeyboardShortcuts } from "../hooks/useKeyboardShortcuts";
import type { AcceptedProgressReport } from "../hooks/useWatchProgress";
import type { WatchTogetherRoomConnectionResult } from "../hooks/useWatchTogetherRoomConnection";
import { fixturePlanV3 } from "../protocol-v3.fixtures";
import type {
  PlaybackRealtimeCommandEnvelope,
  PlaybackRealtimeEventEnvelope,
} from "../realtime-protocol";
import type {
  PlayerLiveOverlayState,
  PlayerPlaybackTransport,
  PlayerSubtitleInfo,
  VideoFitMode,
} from "../types";
import { ChannelBar } from "@/components/tv/ChannelBar";
import { VideoPlayer } from "./VideoPlayer";
import { PROGRESSIVE_REMUX_SEEK_NO_BYTES_MS } from "./VideoPlayer";

const realtimeOptions = vi.hoisted(() => ({
  current: null as null | {
    onEvent?: (event: PlaybackRealtimeEventEnvelope) => void;
    onCommand: (command: PlaybackRealtimeCommandEnvelope) => Promise<void> | void;
  },
}));
const controls = vi.hoisted(() => ({
  current: null as null | {
    currentTime: number;
    playing: boolean;
    duration: number;
    onSeek: (seconds: number) => void;
    playing?: boolean;
    onPlayPause?: () => void;
    activeSubtitleIndex: number | null;
    subtitleTracks: PlayerSubtitleInfo[];
    visible: boolean;
    onSkip?: { back: () => void; forward: () => void };
    skipSeconds?: { back: number; forward: number };
    onSurfaceTap?: (event: React.MouseEvent<HTMLElement>) => void;
    isFullscreen?: boolean;
    onFullscreenToggle?: () => void;
    videoFit?: VideoFitMode;
    onVideoFitToggle?: () => void;
    onSubtitleJobAccepted?: (jobId: string, resultSubtitleId?: string) => void;
    onMutedChange?: (muted: boolean) => void;
    onVolumeChange?: (volume: number) => void;
    playbackSpeed?: number;
    onPlaybackSpeedChange?: (rate: number) => void;
    onTogglePiP?: () => void;
    liveEdge?: number;
    versionLocked?: boolean;
    onSwitchVersion?: (fileId: number) => void;
    playerConfig?: unknown;
    subtitleSync?: unknown;
  },
}));
const playerV2Mock = vi.hoisted(() => vi.fn());
vi.mock("../player-v2", () => ({ playerV2: playerV2Mock }));
const playerSeek = vi.hoisted(() => vi.fn());
const subtitleTimeline = vi.hoisted(() => ({
  textOffsetSeconds: null as number | null,
  assOffsetSeconds: null as number | null,
  liveCues: [] as Array<{ text: string }>,
  liveKey: null as string | null,
  streamGeneration: 0,
  cueRevision: 0,
  assCueRevision: 0,
  setLoadState: null as null | ((state: string) => void),
}));
const toastError = vi.hoisted(() => vi.fn());
const toastInfo = vi.hoisted(() => vi.fn());
const hlsJS = vi.hoisted(() => ({
  supported: false,
  constructed: vi.fn(),
  startLoad: vi.fn(),
  stopLoad: vi.fn(),
  loadSource: vi.fn(),
  latest: null as null | {
    emit: (event: string, data: unknown) => void;
    config: { startPosition?: number };
    url?: string;
    recoverMediaError: () => void;
  },
  // Seconds buffered past the playhead, as hls.js measures them.
  forwardBufferSeconds: 0,
  // Bodies the fenced-playlist base loader answers, one per fetch. A test that
  // drives the real gate pushes playlists that keep naming the fenced token.
  playlists: [] as string[],
  // URLs the base loader was actually asked for. The fenced wrappers sit above
  // it, so a URL missing here was answered from the ledger without a request.
  requests: [] as string[],
}));

vi.mock("sonner", () => ({
  toast: { error: toastError, info: toastInfo, success: vi.fn(), message: vi.fn() },
}));

vi.mock("../hooks/usePlaybackRealtime", () => ({
  usePlaybackRealtime: vi.fn((options) => {
    realtimeOptions.current = options;
    return { connectionState: "connected" };
  }),
}));
// One flush function for every render, as the hook's is.
const flushWatchProgress = vi.hoisted(() => vi.fn(async () => undefined));
const progressSession = vi.hoisted(() => vi.fn<(sessionId: string | null) => void>());
const reportNow = vi.hoisted(() => vi.fn<() => Promise<AcceptedProgressReport>>());
// The callback the player hands the hook, which the hook calls when the server accepts a report.
const reportAccepted = vi.hoisted(() => ({
  current: undefined as undefined | ((report: AcceptedProgressReport) => void),
}));
// The callback the hook calls with a pause's number when the video pauses.
const pauseBegan = vi.hoisted(() => ({
  current: undefined as undefined | ((pauseId: number) => void),
}));
vi.mock("../hooks/useWatchProgress", () => ({
  useWatchProgress: (
    sessionId: string | null,
    _video: unknown,
    _streamOrigin: unknown,
    _onSessionEnded: unknown,
    _onSessionLost: unknown,
    onReportAccepted?: (report: AcceptedProgressReport) => void,
    onPauseBegan?: (pauseId: number) => void,
  ) => {
    progressSession(sessionId);
    reportAccepted.current = onReportAccepted;
    pauseBegan.current = onPauseBegan;
    return { flushProgress: flushWatchProgress, reportCurrentProgress: reportNow };
  },
}));
// Opted into per test: plans whose original the browser engine plays.
const engineRoute = vi.hoisted(() => ({ chosen: false, refused: false }));
vi.mock("../engine/routing", async (importOriginal) => {
  const actual = await importOriginal<typeof import("../engine/routing")>();
  return {
    ...actual,
    resolveOriginalPlaybackRoute: (
      ...args: Parameters<typeof actual.resolveOriginalPlaybackRoute>
    ) =>
      engineRoute.refused
        ? {
            kind: "unsupported",
            failure: { classification: actual.ENGINE_UNSUPPORTED_SOURCE, message: "refused" },
          }
        : engineRoute.chosen
          ? { kind: "engine", source: {} }
          : actual.resolveOriginalPlaybackRoute(...args),
  };
});
const attachBrowserEngine = vi.hoisted(() =>
  vi.fn((_options: Parameters<typeof import("../engine").attachBrowserEngine>[0]) => ({
    destroy: vi.fn(),
  })),
);
vi.mock("../engine", () => ({ attachBrowserEngine }));
const releasedMedia = vi.hoisted(() => vi.fn());
const sourceLoads = vi.hoisted(() => vi.fn());
vi.mock("../bandwidth-probe", async (importOriginal) => {
  const actual = await importOriginal<typeof import("../bandwidth-probe")>();
  return {
    ...actual,
    sourceLoadStarted: () => {
      sourceLoads();
      return actual.sourceLoadStarted();
    },
    mediaElementReleased: (element: HTMLMediaElement) => {
      releasedMedia(element, element.isConnected);
      actual.mediaElementReleased(element);
    },
  };
});
vi.mock("../hooks/useKeyboardShortcuts", () => ({ useKeyboardShortcuts: vi.fn() }));
// The server's Watch Companion capability, set by the test that wants the panel.
const companionCapability = vi.hoisted(() => ({
  current: undefined as
    | undefined
    | { state: string; allowed: boolean; recaps?: boolean; ask?: boolean },
}));
// The answer to a question, for the test that asks one. Every other request goes out as it would.
const askReply = vi.hoisted(() => ({ current: undefined as unknown }));
vi.mock("@/api/v2/request", async (importOriginal) => {
  const actual = await importOriginal<typeof import("@/api/v2/request")>();
  const send = actual.v2 as (operation: string, args: unknown) => Promise<unknown>;
  return {
    ...actual,
    v2: (operation: string, args: unknown) =>
      operation === "POST /api/v2/watch/{id}/companion/ask"
        ? Promise.resolve(askReply.current)
        : send(operation, args),
  };
});
// Where the recaps stand, and the requests the player sends for them.
const companionRecaps = vi.hoisted(() => ({
  read: undefined as unknown,
  request: vi.fn<(request: { kind: string }) => Promise<unknown>>(),
  refetch: vi.fn(),
}));
vi.mock("../companion/useWatchCompanion", async (importOriginal) => ({
  ...(await importOriginal<typeof import("../companion/useWatchCompanion")>()),
  useWatchCompanionCapability: () => ({ data: companionCapability.current }),
  // A read that has finished on this visit: recaps wait for one (see useCompanion).
  useWatchCompanionRead: () => ({
    data: companionRecaps.read,
    refetch: companionRecaps.refetch,
    isFetchedAfterMount: true,
    isError: false,
  }),
  useJustSaid: () => ({ data: undefined }),
  requestRecap: companionRecaps.request,
}));
vi.mock("../hooks/useRemuxSeeking", () => ({
  useRemuxSeeking: () => ({ handleSeek: playerSeek }),
}));
vi.mock("../hooks/useSubtitleTracks", () => ({
  useSubtitleTracks: (...args: unknown[]) => {
    subtitleTimeline.textOffsetSeconds = args[3] as number;
    subtitleTimeline.liveCues = args[7] as Array<{ text: string }>;
    subtitleTimeline.liveKey = args[8] as string | null;
    subtitleTimeline.streamGeneration = args[9] as number;
    subtitleTimeline.setLoadState = args[10] as (state: string) => void;
    subtitleTimeline.cueRevision = args[13] as number;
    return [];
  },
}));
vi.mock("../hooks/useASSSubtitles", () => ({
  useASSSubtitles: (...args: unknown[]) => {
    subtitleTimeline.assOffsetSeconds = args[4] as number;
    subtitleTimeline.assCueRevision = args[11] as number;
    return { isActive: false };
  },
}));
// The delay is the profile's saved offset; plain state stands in for the query.
vi.mock("../hooks/useSubtitleDelay", async () => {
  const { useState } = await import("react");
  return { useSubtitleDelay: () => useState(0) };
});
vi.mock("../hooks/useSubtitleAppearance", () => ({
  useSubtitleAppearance: () => ({
    settings: { position: "bottom", fontSize: "large" },
    containerStyle: {},
    cueStyle: {},
  }),
}));
vi.mock("../hooks/useSubtitleLayout", () => ({
  useSubtitleLayout: () => ({ positionStyle: {}, fontScale: 1 }),
}));
vi.mock("hls.js", () => ({
  default: class MockHls {
    static Events = {
      ERROR: "error",
      MANIFEST_PARSED: "manifestParsed",
      MEDIA_ENDED: "mediaEnded",
      BUFFER_APPENDED: "bufferAppended",
      FRAG_LOADING: "fragLoading",
      FRAG_LOADED: "fragLoaded",
      FRAG_BUFFERED: "fragBuffered",
      BUFFER_EOS: "bufferEos",
    };
    static ErrorTypes = { NETWORK_ERROR: "networkError", MEDIA_ERROR: "mediaError" };
    static ErrorDetails = {
      MANIFEST_LOAD_ERROR: "manifestLoadError",
      MANIFEST_LOAD_TIMEOUT: "manifestLoadTimeOut",
      MANIFEST_PARSING_ERROR: "manifestParsingError",
      FRAG_LOAD_ERROR: "fragLoadError",
      BUFFER_SEEK_OVER_HOLE: "bufferSeekOverHole",
    };
    static isSupported = () => hlsJS.supported;

    handlers = new Map<string, (event: string, data: unknown) => void>();
    startLoad = hlsJS.startLoad;
    stopLoad = hlsJS.stopLoad;
    loadSource = hlsJS.loadSource;

    bufferedToEnd = false;
    maxBufferLength: number;

    constructor(config?: { maxBufferLength?: number }) {
      hlsJS.constructed(config);
      hlsJS.latest = this;
      this.maxBufferLength = config?.maxBufferLength ?? 30;
    }
    abort() {}
    destroy() {}
    getCacheAge() {
      return null;
    }
    getResponseHeader() {
      return null;
    }
  }
  return {
    default: class MockHls {
      static Events = {
        ERROR: "error",
        MANIFEST_PARSED: "manifestParsed",
        MEDIA_ENDED: "mediaEnded",
        BUFFER_APPENDED: "bufferAppended",
        FRAG_LOADING: "fragLoading",
        FRAG_LOADED: "fragLoaded",
        FRAG_BUFFERED: "fragBuffered",
        BUFFER_EOS: "bufferEos",
      };
      static ErrorTypes = { NETWORK_ERROR: "networkError", MEDIA_ERROR: "mediaError" };
      static ErrorDetails = {
        MANIFEST_LOAD_ERROR: "manifestLoadError",
        MANIFEST_LOAD_TIMEOUT: "manifestLoadTimeOut",
        MANIFEST_PARSING_ERROR: "manifestParsingError",
        FRAG_LOAD_ERROR: "fragLoadError",
        BUFFER_SEEK_OVER_HOLE: "bufferSeekOverHole",
      };
      static isSupported = () => hlsJS.supported;
      static DefaultConfig = { loader: MockPlaylistLoader };

      handlers = new Map<string, (event: string, data: unknown) => void>();
      startLoad = hlsJS.startLoad;
      stopLoad = hlsJS.stopLoad;
      loadSource = hlsJS.loadSource;
      recoverMediaError = vi.fn();

      bufferedToEnd = false;
      maxBufferLength: number;
      config: { startPosition?: number };
      url?: string;

      constructor(config?: { maxBufferLength?: number; startPosition?: number }) {
        hlsJS.constructed(config);
        hlsJS.latest = this;
        this.maxBufferLength = config?.maxBufferLength ?? 30;
        this.config = { ...config };
      }

      get mainForwardBufferInfo() {
        return { len: hlsJS.forwardBufferSeconds };
      }

      on(event: string, handler: (event: string, data: unknown) => void) {
        this.handlers.set(event, handler);
      }
      emit(event: string, data: unknown) {
        this.handlers.get(event)?.(event, data);
      }
      attachMedia() {}
      destroy() {}
    },
  };
});
vi.mock("./PlayerControls", () => ({
  SKIP_BACK_SECONDS: 10,
  SKIP_FORWARD_SECONDS: 30,
  PlayerControls: vi.fn(
    (props: {
      currentTime: number;
      playing: boolean;
      duration: number;
      onSeek: (seconds: number) => void;
      activeSubtitleIndex: number | null;
      subtitleTracks: PlayerSubtitleInfo[];
      visible: boolean;
      onSurfaceTap?: (event: React.MouseEvent<HTMLElement>) => void;
      isFullscreen?: boolean;
      onFullscreenToggle?: () => void;
      videoFit?: VideoFitMode;
      onVideoFitToggle?: () => void;
      companionButton?: React.ReactNode;
    }) => {
      controls.current = props;
      // The Watch Companion button is the only part of the bar a test here presses.
      return props.companionButton ?? null;
    },
  ),
}));

const playerConfig: PlayerConfig = {
  apiBaseUrl: "/api/v1",
  getAccessToken: () => "token",
  getProfileId: () => "profile-1",
  getDeviceId: () => "test-device",
  getProfileToken: () => null,
};

function wrapper({ children }: { children: ReactNode }) {
  return createElement(PlayerConfigProvider, { config: playerConfig, children });
}

const directPlan = fixturePlanV3({
  delivery: "original_http",
  stream: {
    url: "/stream/session-1",
    protocol: "http_progressive",
    headers: {},
    header_refresh: "none",
  },
});

function playerProps(overrides: Partial<Parameters<typeof VideoPlayer>[0]> = {}) {
  return {
    title: "Test movie",
    streamUrl: "/api/v1/stream/session-1?token=token",
    plan: directPlan,
    planRevision: 1,
    sessionId: "session-1",
    activeFileId: 7,
    subtitleUrls: [] as PlayerSubtitleInfo[],
    initialPosition: 0,
    intro: null,
    credits: null,
    qualityPreference: "original",
    onExit: vi.fn(),
    seekIntervals: { back: 10, forward: 30 },
    ...overrides,
  };
}

function renderPlayer(overrides: Partial<Parameters<typeof VideoPlayer>[0]> = {}) {
  const props = playerProps(overrides);
  const rendered = render(createElement(VideoPlayer, props), { wrapper });
  return {
    ...rendered,
    rerenderPlayer(next: Partial<Parameters<typeof VideoPlayer>[0]>) {
      rendered.rerender(createElement(VideoPlayer, { ...props, ...next }));
    },
  };
}

function planInvalidatedCommand(
  payload: Record<string, unknown> = {
    reason: "video_copy_unsafe",
    plan_id: directPlan.plan_id,
  },
): PlaybackRealtimeCommandEnvelope {
  return {
    type: "command",
    command_id: "cmd-invalidate-1",
    session_id: "session-1",
    name: "plan_invalidated",
    deadline_ms: 8_000,
    payload,
  };
}

/**
 * Fires the `timeupdate` of a source that has data for its position. jsdom
 * keeps readyState at HAVE_NOTHING, where the player ignores the event as the
 * one a transport teardown queues.
 */
function fireFrameTimeUpdate(video: HTMLVideoElement) {
  const own = Object.getOwnPropertyDescriptor(video, "readyState");
  Object.defineProperty(video, "readyState", {
    configurable: true,
    value: Math.max(video.readyState, HTMLMediaElement.HAVE_CURRENT_DATA),
  });
  fireEvent.timeUpdate(video);
  if (own) Object.defineProperty(video, "readyState", own);
  else Reflect.deleteProperty(video, "readyState");
}

/**
 * Records every write to the element's clock. jsdom has no media pipeline, so
 * a seek never fires `seeking`; counting the writes is how a test sees the one
 * seek a transport start issues.
 */
function countClockWrites(video: HTMLVideoElement): number[] {
  const writes: number[] = [];
  let current = video.currentTime;
  Object.defineProperty(video, "currentTime", {
    configurable: true,
    get: () => current,
    set: (next: number) => {
      current = next;
      writes.push(next);
    },
  });
  return writes;
}

function setMediaError(video: HTMLVideoElement, message: string, code = 3) {
  Object.defineProperty(video, "error", {
    configurable: true,
    value: { code, message },
  });
}

function roomConnection(
  overrides: Partial<WatchTogetherRoomConnectionResult> = {},
): WatchTogetherRoomConnectionResult {
  return {
    connectionState: "connected",
    room: {
      room_id: "room-1",
      phase: "playing",
      playback_state: "playing",
      selection_mode: "host_pick",
      selection_revision: 1,
      code: "ABC123",
      guest_control_policy: "host_only",
      is_paused: false,
      anchor_position_seconds: 100,
      anchor_updated_at: new Date().toISOString(),
      generation: 1,
      member_count: 2,
      host_connected: true,
      self_role: "guest",
      self_can_control_transport: false,
      self_can_manage_room: false,
      self_ignore_wait: false,
      attached_session_id: "session-1",
    },
    suggestions: [],
    closedReason: null,
    replacementReason: null,
    rejoinRoom: vi.fn(),
    transportCommand: null,
    serverTimeOffsetMs: 0,
    sendRoomMessage: vi.fn(() => ({ ok: true })),
    updatePolicy: vi.fn(async () => null),
    selectItem: vi.fn(async () => null),
    fallbackSource: vi.fn(async () => null),
    closeRoom: vi.fn(async () => {}),
    createSuggestion: vi.fn(async () => {}),
    deleteSuggestion: vi.fn(async () => {}),
    vote: vi.fn(async () => {}),
    unvote: vi.fn(async () => {}),
    promoteSuggestion: vi.fn(async () => null),
    stageItem: vi.fn(async () => null),
    startPlayback: vi.fn(async () => null),
    stopPlayback: vi.fn(async () => null),
    updateSelectionMode: vi.fn(async () => null),
    setLobbyReady: vi.fn(() => ({ ok: true })),
    ...overrides,
  };
}

function roomPlayCommand(overrides: Record<string, unknown> = {}) {
  return {
    command_id: "room-command-1",
    session_id: "session-1",
    selection_revision: 1,
    action: "play" as const,
    position_seconds: 100,
    execute_at: new Date().toISOString(),
    issued_at: new Date().toISOString(),
    playback_state: "playing" as const,
    ...overrides,
  };
}

const reconnectingMessage = "Reconnecting to room. Controls are temporarily unavailable.";

/**
 * Makes jsdom's paused element report data ahead of the playhead, as a player
 * whose media has loaded does. A room play waits for this before it starts.
 */
function markReady(video: HTMLVideoElement) {
  Object.defineProperty(video, "readyState", {
    configurable: true,
    value: HTMLMediaElement.HAVE_FUTURE_DATA,
  });
}

/** Makes jsdom's element report playback with data ahead of the playhead. */
function markPlaying(video: HTMLVideoElement) {
  Object.defineProperty(video, "paused", { configurable: true, value: false });
  Object.defineProperty(video, "readyState", {
    configurable: true,
    value: HTMLMediaElement.HAVE_FUTURE_DATA,
  });
}

describe("VideoPlayer room catch-up", () => {
  beforeEach(() => {
    vi.useFakeTimers();
    vi.setSystemTime(new Date("2026-09-01T12:00:00Z"));
    playerSeek.mockClear();
    vi.spyOn(HTMLMediaElement.prototype, "play").mockResolvedValue(undefined);
    vi.spyOn(HTMLMediaElement.prototype, "pause").mockImplementation(() => {});
    vi.spyOn(HTMLMediaElement.prototype, "load").mockImplementation(() => {});
  });

  afterEach(() => {
    cleanup();
    vi.restoreAllMocks();
    vi.useRealTimers();
  });

  function setup(localPosition: number, timelineOffset = 0, canSeekAnywhere = false) {
    const connection = roomConnection();
    const onReanchorSeek = vi.fn(() => true);
    const rendered = renderPlayer({
      plan: fixturePlanV3({
        ...directPlan,
        delivery: "server_remux_progressive",
        timeline: {
          ...directPlan.timeline,
          timeline_offset_seconds: timelineOffset,
          can_seek_anywhere: canSeekAnywhere,
        },
      }),
      shouldAutoPlay: false,
      watchTogetherRoomId: "room-1",
      watchTogetherConnection: connection,
      onReanchorSeek,
    });
    const video = rendered.container.querySelector("video")!;
    video.currentTime = localPosition - timelineOffset;
    fireFrameTimeUpdate(video);
    markReady(video);
    const command = roomPlayCommand();
    // A room correction to `position` that executes now.
    const correct = async (commandId: string, position = 100) => {
      rendered.rerenderPlayer({
        watchTogetherConnection: {
          ...connection,
          transportCommand: {
            ...command,
            command_id: commandId,
            position_seconds: position,
            execute_at: new Date().toISOString(),
          },
        },
      });
      await act(() => vi.advanceTimersByTimeAsync(0));
    };
    return { ...rendered, connection, video, command, onReanchorSeek, correct };
  }

  it("applies the explicit guest seek grant and revocation without moving locally", async () => {
    const { connection, video, rerenderPlayer } = setup(20);
    const guest = {
      ...connection.room!,
      self_can_control_transport: true,
      guest_control_policy: "guest_play_pause" as const,
    };
    const seek = (target: number, self_can_seek?: boolean) => {
      rerenderPlayer({
        watchTogetherConnection: { ...connection, room: { ...guest, self_can_seek } },
      });
      act(() => {
        controls.current!.onSeek(target);
      });
    };
    await act(async () => vi.advanceTimersByTimeAsync(0));
    seek(21);
    seek(22, true);
    seek(23, false);
    const requests = vi
      .mocked(connection.sendRoomMessage)
      .mock.calls.map(([m]) => m)
      .filter((m) => m.type === "transport_request");
    expect(requests.map((m) => m.position_seconds)).toEqual([22]);
    expect(video.currentTime).toBe(20);
  });

  async function setupPreparedPlayback(
    position = 0,
    overrides: Partial<Parameters<typeof VideoPlayer>[0]> = {},
  ) {
    progressSession.mockClear();
    const connection = roomConnection({
      transportCommand: roomPlayCommand({ position_seconds: position }),
    });
    const { container, rerenderPlayer } = renderPlayer({
      watchTogetherRoomId: "room-1",
      watchTogetherConnection: connection,
      partyPrepared: true,
      ...overrides,
    });
    const video = container.querySelector("video")!;
    markReady(video);
    fireFrameTimeUpdate(video);
    await act(async () => vi.advanceTimersByTimeAsync(20));
    const activations = () =>
      vi.mocked(connection.sendRoomMessage).mock.calls.filter(([m]) => m.type === "party_started");
    return { video, activations, connection, rerenderPlayer };
  }

  it("ignores the old stream while a late room start is reanchoring", async () => {
    let finishReanchor: (ok: boolean) => void = () => {};
    const onReanchorSeek = vi.fn(
      () =>
        new Promise<boolean>((resolve) => {
          finishReanchor = resolve;
        }),
    );
    const plan = fixturePlanV3({
      ...directPlan,
      delivery: "server_remux_progressive",
      timeline: { ...directPlan.timeline, can_seek_anywhere: false },
    });
    const { video, activations, rerenderPlayer } = await setupPreparedPlayback(6, {
      plan,
      onReanchorSeek,
    });
    expect(onReanchorSeek).toHaveBeenCalledExactlyOnceWith(6);
    Object.defineProperty(video, "paused", { configurable: true, value: false });
    fireEvent.playing(video);
    video.currentTime = 0.25;
    fireFrameTimeUpdate(video);
    expect(activations()).toHaveLength(0);

    // The outgoing clock can pass through the target's settle tolerance
    // while the server is still building the replacement.
    rerenderPlayer({ replanning: true });
    for (const seconds of [5.25, 5.5, 5.75]) {
      video.currentTime = seconds;
      fireFrameTimeUpdate(video);
    }
    expect(activations()).toHaveLength(0);
    expect(progressSession).not.toHaveBeenCalledWith("session-1");

    await act(async () => finishReanchor(true));
    video.currentTime = 0;
    rerenderPlayer({
      planRevision: 2,
      plan: fixturePlanV3({
        ...plan,
        timeline: { ...plan.timeline, timeline_offset_seconds: 6, player_start_seconds: 0 },
      }),
    });
    fireEvent.playing(video);
    fireFrameTimeUpdate(video);
    expect(activations()).toHaveLength(0);
    video.currentTime = 0.25;
    fireFrameTimeUpdate(video);
    expect(activations()).toEqual([[{ type: "party_started", session_id: "session-1" }]]);
    expect(progressSession).toHaveBeenLastCalledWith("session-1");
  });

  it("activates a preparation once, only on advancing playback after the room command", async () => {
    const { video, activations } = await setupPreparedPlayback();
    expect(activations()).toHaveLength(0);
    Object.defineProperty(video, "paused", { configurable: true, value: false });
    // A late join's seek emits timeupdate before the first playing event.
    fireEvent.seeking(video);
    video.currentTime = 2.85;
    fireFrameTimeUpdate(video);
    fireEvent.seeked(video);
    expect(activations()).toHaveLength(0);
    fireEvent.playing(video);
    video.currentTime = 3.1;
    fireFrameTimeUpdate(video);
    video.currentTime = 3.4;
    fireFrameTimeUpdate(video);
    expect(activations()).toEqual([[{ type: "party_started", session_id: "session-1" }]]);
  });

  it("starts a member whose media loads after the room's play from where the room is then", async () => {
    const { connection, video, command, rerenderPlayer } = setup(98.5, 80);
    const play = vi.mocked(HTMLMediaElement.prototype.play);
    // Still loading when the play runs: nothing to position or start yet.
    Object.defineProperty(video, "readyState", {
      configurable: true,
      value: HTMLMediaElement.HAVE_NOTHING,
    });
    rerenderPlayer({
      watchTogetherConnection: {
        ...connection,
        transportCommand: { ...command, execute_at: new Date(Date.now() - 1_000).toISOString() },
      },
    });
    await act(() => vi.advanceTimersByTimeAsync(0));
    expect(play).not.toHaveBeenCalled();
    expect(playerSeek).not.toHaveBeenCalled();

    // A clock update re-runs the room effect for the same command meanwhile;
    // it must neither run the play again nor lose it.
    rerenderPlayer({
      watchTogetherConnection: {
        ...connection,
        serverTimeOffsetMs: 0.5,
        transportCommand: { ...command, execute_at: new Date(Date.now() - 1_000).toISOString() },
      },
    });

    // The media arrives 2 s later. The room is at 103 by then, 4.5 s ahead.
    await act(() => vi.advanceTimersByTimeAsync(2_000));
    expect(play).not.toHaveBeenCalled();
    Object.defineProperty(video, "seekable", {
      configurable: true,
      value: { length: 1, start: () => 0, end: () => 30 },
    });
    markReady(video);
    await act(async () => fireEvent.canPlay(video));

    expect(playerSeek).toHaveBeenCalledOnce();
    expect(playerSeek.mock.calls[0]?.[0]).toBeCloseTo(23, 2);
    expect(play).toHaveBeenCalledOnce();
    expect(video.playbackRate).toBe(1);
  });

  it("sends no position reports while a room play waits for the member's media", async () => {
    const { connection, video, command, rerenderPlayer } = setup(100);
    const messages = vi.mocked(connection.sendRoomMessage);
    Object.defineProperty(video, "readyState", {
      configurable: true,
      value: HTMLMediaElement.HAVE_NOTHING,
    });
    rerenderPlayer({ watchTogetherConnection: { ...connection, transportCommand: command } });
    messages.mockClear();
    await act(() => vi.advanceTimersByTimeAsync(4_000));
    expect(messages).not.toHaveBeenCalledWith(expect.objectContaining({ type: "state_report" }));
  });

  it("runs one correction rebuild at a time and aims the next ahead by its startup", async () => {
    const { video, onReanchorSeek, correct } = setup(90);
    await correct("correction-1");
    expect(onReanchorSeek).toHaveBeenCalledTimes(1);
    expect(onReanchorSeek).toHaveBeenLastCalledWith(100, expect.any(Boolean));

    // A correction while the rebuilt stream is still starting keeps playing.
    await act(() => vi.advanceTimersByTimeAsync(2_000));
    await correct("correction-2");
    expect(onReanchorSeek).toHaveBeenCalledTimes(1);

    // The rebuild plays four seconds after it started.
    await act(() => vi.advanceTimersByTimeAsync(2_000));
    Object.defineProperty(video, "paused", { configurable: true, value: false });
    Object.defineProperty(video, "readyState", { configurable: true, value: 3 });
    video.currentTime = 100;
    fireEvent.timeUpdate(video);

    // The next rebuild waits out the backoff, then aims ahead by that startup.
    await act(() => vi.advanceTimersByTimeAsync(5_000));
    await correct("correction-3", 120);
    expect(onReanchorSeek).toHaveBeenCalledTimes(1);

    await act(() => vi.advanceTimersByTimeAsync(5_000));
    await correct("correction-4", 125);
    expect(onReanchorSeek).toHaveBeenCalledTimes(2);
    expect(onReanchorSeek).toHaveBeenLastCalledWith(129, expect.any(Boolean));
  });

  it("paces corrections that must load unbuffered media on a seekable stream", async () => {
    const { video, correct } = setup(90, 0, true);
    // A stream the element reports as seekable: its own range, not the plan's
    // can_seek_anywhere claim, is what makes the target local.
    Object.defineProperty(video, "seekable", {
      configurable: true,
      value: { length: 1, start: () => 0, end: () => 10_000 } as unknown as TimeRanges,
    });
    await correct("correction-1", 100);
    expect(playerSeek).toHaveBeenCalledTimes(1);

    // The first load is still running; chasing the room again would only
    // restart it.
    await act(() => vi.advanceTimersByTimeAsync(2_000));
    await correct("correction-2", 110);
    expect(playerSeek).toHaveBeenCalledTimes(1);

    // Buffered media is reached at once, whatever the budget: the
    // buffer-first seek applies it locally without a remux seek call.
    Object.defineProperty(video, "buffered", {
      configurable: true,
      value: { length: 1, start: () => 0, end: () => 200 } as unknown as TimeRanges,
    });
    await correct("correction-3", 120);
    expect(playerSeek).toHaveBeenCalledTimes(1);
    expect(video.currentTime).toBe(120);
  });

  it("does not settle a correction reload on an unrelated stream swap", async () => {
    const { video, onReanchorSeek, correct } = setup(90);
    // The reanchor is still being replanned.
    onReanchorSeek.mockImplementation(() => new Promise<boolean>(() => {}) as unknown as boolean);
    await correct("correction-1", 100);
    expect(onReanchorSeek).toHaveBeenCalledTimes(1);

    // Another stream loads and plays at the target, but it is not the reload.
    await act(() => vi.advanceTimersByTimeAsync(4_000));
    Object.defineProperty(video, "paused", { configurable: true, value: false });
    Object.defineProperty(video, "readyState", { configurable: true, value: 3 });
    fireEvent.loadStart(video);
    fireEvent.seeking(video);
    video.currentTime = 100;
    fireEvent.timeUpdate(video);

    // Had it settled, the backoff would have allowed another reload by now.
    await act(() => vi.advanceTimersByTimeAsync(11_000));
    await correct("correction-2", 115);
    expect(onReanchorSeek).toHaveBeenCalledTimes(1);
  });

  it("ignores a stale reload's completion when a newer reload aims at the same position", async () => {
    const { video, onReanchorSeek, correct } = setup(90);
    const resolvers: Array<(accepted: boolean) => void> = [];
    onReanchorSeek.mockImplementation(
      () => new Promise<boolean>((resolve) => resolvers.push(resolve)) as unknown as boolean,
    );
    await correct("correction-1", 100);
    // The first reload goes stale, and a new one aims at the same position.
    await act(() => vi.advanceTimersByTimeAsync(31_000));
    await correct("correction-2", 100);
    expect(onReanchorSeek).toHaveBeenCalledTimes(2);

    // The first reload's replan completes late; it must not count as the second's load.
    await act(async () => resolvers[0]!(true));
    await act(() => vi.advanceTimersByTimeAsync(2_000));
    Object.defineProperty(video, "paused", { configurable: true, value: false });
    Object.defineProperty(video, "readyState", { configurable: true, value: 3 });
    video.currentTime = 100;
    fireEvent.timeUpdate(video);

    // Had the second reload landed, its 20 s backoff would have ended.
    await act(() => vi.advanceTimersByTimeAsync(21_000));
    await correct("correction-3", 150);
    expect(onReanchorSeek).toHaveBeenCalledTimes(2);
  });

  it("starts reload pacing over when the viewer picks another quality", async () => {
    const { connection, command, rerenderPlayer, onReanchorSeek } = setup(90);
    const onQualitySelect = vi.fn();
    const correct = async (commandId: string) => {
      rerenderPlayer({
        onQualitySelect,
        watchTogetherConnection: {
          ...connection,
          transportCommand: {
            ...command,
            command_id: commandId,
            position_seconds: 100,
            execute_at: new Date().toISOString(),
          },
        },
      });
      await act(() => vi.advanceTimersByTimeAsync(0));
    };
    await correct("correction-1");
    await act(() => vi.advanceTimersByTimeAsync(2_000));
    await correct("correction-2");
    expect(onReanchorSeek).toHaveBeenCalledTimes(1);

    const selectQuality = (controls.current as unknown as { onQualitySelect: (id: string) => void })
      .onQualitySelect;
    act(() => selectQuality("720p"));
    expect(onQualitySelect).toHaveBeenCalledWith(
      "720p",
      expect.any(Number),
      undefined,
      expect.any(Function),
    );
    await correct("correction-3");
    expect(onReanchorSeek).toHaveBeenCalledTimes(2);
  });

  it("offers a lower quality after repeated stalls", async () => {
    const { connection, video, rerenderPlayer } = setup(100);
    const onQualitySelect = vi.fn();
    rerenderPlayer({
      watchTogetherConnection: connection,
      onQualitySelect,
      plan: fixturePlanV3({
        ...directPlan,
        delivery: "server_remux_progressive",
        timeline: { ...directPlan.timeline, can_seek_anywhere: false },
        available_qualities: [
          { label: "original", height: 2160, bitrate_kbps: 40_000, preserves_source: true },
          { label: "1080p-medium", height: 1080, bitrate_kbps: 6000, preserves_source: false },
        ],
      }),
    });
    const stall = async () => {
      Object.defineProperty(video, "readyState", { configurable: true, value: 2 });
      fireEvent.waiting(video);
      await act(() => vi.advanceTimersByTimeAsync(2_000));
      Object.defineProperty(video, "readyState", { configurable: true, value: 3 });
      fireEvent.canPlay(video);
    };
    await stall();
    expect(screen.queryByRole("button", { name: "Lower quality" })).not.toBeInTheDocument();
    await stall();
    await act(async () => fireEvent.click(screen.getByRole("button", { name: "Lower quality" })));
    expect(onQualitySelect).toHaveBeenCalledWith(
      "1080p-medium",
      expect.any(Number),
      undefined,
      undefined,
    );
  });

  it("chooses the lower quality from the ladder shown when the viewer accepts", async () => {
    const { connection, video, rerenderPlayer } = setup(100);
    const onQualitySelect = vi.fn();
    const planWith = (qualities: ReturnType<typeof fixturePlanV3>["available_qualities"]) =>
      fixturePlanV3({
        ...directPlan,
        delivery: "server_remux_progressive",
        timeline: { ...directPlan.timeline, can_seek_anywhere: false },
        available_qualities: qualities,
      });
    rerenderPlayer({
      watchTogetherConnection: connection,
      onQualitySelect,
      plan: planWith([
        { label: "original", height: 2160, bitrate_kbps: 40_000, preserves_source: true },
        { label: "1080p-medium", height: 1080, bitrate_kbps: 6000, preserves_source: false },
        { label: "720p", height: 720, bitrate_kbps: 3000, preserves_source: false },
      ]),
    });
    for (let stall = 0; stall < 2; stall++) {
      Object.defineProperty(video, "readyState", { configurable: true, value: 2 });
      fireEvent.waiting(video);
      await act(() => vi.advanceTimersByTimeAsync(2_000));
      Object.defineProperty(video, "readyState", { configurable: true, value: 3 });
      fireEvent.canPlay(video);
    }
    // A replan drops 1080p from the ladder while the offer shows.
    rerenderPlayer({
      watchTogetherConnection: connection,
      onQualitySelect,
      plan: planWith([
        { label: "original", height: 2160, bitrate_kbps: 40_000, preserves_source: true },
        { label: "720p", height: 720, bitrate_kbps: 3000, preserves_source: false },
      ]),
    });
    await act(async () => fireEvent.click(screen.getByRole("button", { name: "Lower quality" })));
    expect(onQualitySelect).toHaveBeenCalledWith("720p", expect.any(Number), undefined, undefined);
  });

  it("withdraws the lower-quality offer when a replan leaves no lower quality", async () => {
    const { connection, video, rerenderPlayer } = setup(100);
    const planWith = (qualities: ReturnType<typeof fixturePlanV3>["available_qualities"]) =>
      fixturePlanV3({
        ...directPlan,
        delivery: "server_remux_progressive",
        timeline: { ...directPlan.timeline, can_seek_anywhere: false },
        available_qualities: qualities,
      });
    const original = {
      label: "original",
      height: 2160,
      bitrate_kbps: 40_000,
      preserves_source: true,
    };
    rerenderPlayer({
      watchTogetherConnection: connection,
      plan: planWith([
        original,
        { label: "1080p-medium", height: 1080, bitrate_kbps: 6000, preserves_source: false },
      ]),
    });
    for (let stall = 0; stall < 2; stall++) {
      Object.defineProperty(video, "readyState", { configurable: true, value: 2 });
      fireEvent.waiting(video);
      await act(() => vi.advanceTimersByTimeAsync(2_000));
      Object.defineProperty(video, "readyState", { configurable: true, value: 3 });
      fireEvent.canPlay(video);
    }
    expect(screen.getByRole("button", { name: "Lower quality" })).toBeInTheDocument();

    rerenderPlayer({ watchTogetherConnection: connection, plan: planWith([original]) });
    expect(screen.queryByRole("button", { name: "Lower quality" })).not.toBeInTheDocument();
  });

  it("withdraws the lower-quality offer when the viewer picks another quality", async () => {
    const { connection, video, rerenderPlayer } = setup(100);
    const plan = fixturePlanV3({
      ...directPlan,
      delivery: "server_remux_progressive",
      timeline: { ...directPlan.timeline, can_seek_anywhere: false },
      available_qualities: [
        { label: "original", height: 2160, bitrate_kbps: 40_000, preserves_source: true },
        { label: "1080p-medium", height: 1080, bitrate_kbps: 6000, preserves_source: false },
        { label: "720p", height: 720, bitrate_kbps: 3000, preserves_source: false },
      ],
    });
    rerenderPlayer({ watchTogetherConnection: connection, plan });
    for (let stall = 0; stall < 2; stall++) {
      Object.defineProperty(video, "readyState", { configurable: true, value: 2 });
      fireEvent.waiting(video);
      await act(() => vi.advanceTimersByTimeAsync(2_000));
      Object.defineProperty(video, "readyState", { configurable: true, value: 3 });
      fireEvent.canPlay(video);
    }
    expect(screen.getByRole("button", { name: "Lower quality" })).toBeInTheDocument();

    // The offer was computed for Original; after choosing 720p it would raise quality.
    rerenderPlayer({ watchTogetherConnection: connection, plan, qualityPreference: "720p" });
    expect(screen.queryByRole("button", { name: "Lower quality" })).not.toBeInTheDocument();
  });

  it("repeats readiness on the state tick while the room waits", async () => {
    const { connection, video, command, rerenderPlayer } = setup(100);
    Object.defineProperty(video, "readyState", { configurable: true, value: 3 });
    rerenderPlayer({
      watchTogetherConnection: {
        ...connection,
        room: { ...connection.room!, playback_state: "waiting" as const },
        transportCommand: {
          ...command,
          action: "pause" as const,
          playback_state: "waiting" as const,
        },
      },
    });
    await act(() => vi.advanceTimersByTimeAsync(0));
    vi.mocked(connection.sendRoomMessage).mockClear();
    await act(() => vi.advanceTimersByTimeAsync(1_000));
    const reports = vi
      .mocked(connection.sendRoomMessage)
      .mock.calls.filter(([m]) => m.type === "state_report");
    expect(reports.length).toBeGreaterThanOrEqual(1);
    expect(reports[0]?.[0]).toEqual({
      type: "state_report",
      session_id: "session-1",
      command_id: command.command_id,
      position_seconds: 100,
      is_paused: true,
      is_ready: true,
    });
  });

  it.each(["readiness reset", "new command"])(
    "stops readiness retries after the server acknowledges this member and resumes on %s",
    async (reset) => {
      const { connection, video, command, rerenderPlayer } = setup(100);
      Object.defineProperty(video, "readyState", { configurable: true, value: 3 });
      const members = [
        {
          user_id: 1,
          profile_id: "guest",
          display_name: "Guest",
          is_host: false,
          is_self: true,
          connected: true,
          is_ready: false,
        },
        {
          user_id: 2,
          profile_id: "host",
          display_name: "Host",
          is_host: true,
          is_self: false,
          connected: true,
          is_ready: false,
        },
      ];
      const waitingConnection = {
        ...connection,
        room: { ...connection.room!, playback_state: "waiting" as const, members },
        transportCommand: {
          ...command,
          action: "pause" as const,
          playback_state: "waiting" as const,
        },
      };
      rerenderPlayer({ watchTogetherConnection: waitingConnection });
      await act(() => vi.advanceTimersByTimeAsync(0));
      const messages = vi.mocked(connection.sendRoomMessage);
      messages.mockClear();
      await act(() => vi.advanceTimersByTimeAsync(1_000));
      expect(messages).toHaveBeenCalledWith(
        expect.objectContaining({ type: "state_report", is_ready: true }),
      );

      // The peer is still loading, but our own readiness has reached the server.
      rerenderPlayer({
        watchTogetherConnection: {
          ...waitingConnection,
          room: {
            ...waitingConnection.room,
            members: members.map((member) => ({ ...member, is_ready: member.is_self })),
          },
        },
      });
      messages.mockClear();
      fireEvent.canPlay(video);
      await act(() => vi.advanceTimersByTimeAsync(1_500));
      expect(messages).not.toHaveBeenCalledWith(expect.objectContaining({ is_ready: true }));
      expect(messages).not.toHaveBeenCalledWith(expect.objectContaining({ type: "ready" }));
      // A routine report names the command it reflects, so the server can
      // take it without waiting out that command's settle window.
      expect(messages).toHaveBeenCalledWith({
        type: "state_report",
        session_id: "session-1",
        command_id: command.command_id,
        position_seconds: 100,
        is_paused: true,
      });

      // The server clears readiness in its snapshot before dispatching a new command.
      rerenderPlayer({ watchTogetherConnection: waitingConnection });
      const nextCommand =
        reset === "new command"
          ? {
              ...waitingConnection.transportCommand,
              command_id: "room-command-2",
              execute_at: new Date().toISOString(),
            }
          : waitingConnection.transportCommand;
      rerenderPlayer({
        watchTogetherConnection: { ...waitingConnection, transportCommand: nextCommand },
      });
      await act(() => vi.advanceTimersByTimeAsync(0));
      fireEvent.canPlay(video);
      expect(messages).toHaveBeenCalledWith(
        expect.objectContaining({ type: "ready", command_id: nextCommand.command_id }),
      );
      messages.mockClear();
      await act(() => vi.advanceTimersByTimeAsync(500));
      expect(messages).toHaveBeenCalledWith(
        expect.objectContaining({
          type: "state_report",
          is_ready: true,
          command_id: nextCommand.command_id,
        }),
      );
    },
  );

  it("waits for execution even when a pending seek already matches the media position", async () => {
    const { connection, video, command, rerenderPlayer } = setup(100);
    Object.defineProperty(video, "readyState", { configurable: true, value: 3 });
    rerenderPlayer({
      watchTogetherConnection: {
        ...connection,
        room: { ...connection.room!, playback_state: "waiting" },
        transportCommand: {
          ...command,
          action: "seek",
          playback_state: "waiting",
          execute_at: new Date(Date.now() + 500).toISOString(),
        },
      },
    });
    fireEvent.canPlay(video);
    expect(connection.sendRoomMessage).not.toHaveBeenCalledWith(
      expect.objectContaining({ type: "ready" }),
    );
    await act(() => vi.advanceTimersByTimeAsync(500));
    expect(connection.sendRoomMessage).toHaveBeenCalledWith({
      type: "ready",
      session_id: "session-1",
      command_id: command.command_id,
      position_seconds: 100,
      is_paused: true,
    });
  });

  it("acknowledges a buffering pause at the actual media position and retries a failed send", async () => {
    // Within the hard-seek bound a pause does not rebuild the stream.
    const { connection, video, command, rerenderPlayer, onReanchorSeek } = setup(96);
    Object.defineProperty(video, "readyState", { configurable: true, value: 3 });
    vi.mocked(connection.sendRoomMessage).mockReturnValueOnce({ ok: false });
    rerenderPlayer({
      watchTogetherConnection: {
        ...connection,
        room: { ...connection.room!, playback_state: "waiting" },
        transportCommand: { ...command, action: "pause", playback_state: "waiting" },
      },
    });
    await act(() => vi.advanceTimersByTimeAsync(0));
    fireEvent.canPlay(video);
    expect(onReanchorSeek).not.toHaveBeenCalled();
    const ready = vi
      .mocked(connection.sendRoomMessage)
      .mock.calls.filter(([m]) => m.type === "ready");
    expect(ready).toHaveLength(2);
    expect(ready[1]?.[0]).toEqual({
      type: "ready",
      session_id: "session-1",
      command_id: command.command_id,
      position_seconds: 96,
      is_paused: true,
    });
  });

  it("restores the actual position when a seek replan fails", async () => {
    const { connection, video, command, rerenderPlayer } = setup(100);
    const commandedConnection = {
      ...connection,
      transportCommand: { ...command, action: "seek" as const, position_seconds: 1500 },
    };
    rerenderPlayer({ watchTogetherConnection: commandedConnection });
    await act(() => vi.advanceTimersByTimeAsync(0));
    expect(controls.current!.currentTime).toBe(1500);

    rerenderPlayer({ watchTogetherConnection: commandedConnection, replanning: true });
    rerenderPlayer({
      watchTogetherConnection: commandedConnection,
      replanning: false,
      replanError: "The seek failed.",
    });
    expect(controls.current!.currentTime).toBe(100);
    video.currentTime = 101;
    fireEvent.timeUpdate(video);
    expect(controls.current!.currentTime).toBe(101);
  });

  it.each([0, 80])(
    "chooses the advancing play position with a %ss timeline offset",
    async (timelineOffset) => {
      const { connection, video, command, rerenderPlayer, onReanchorSeek } = setup(
        100.5,
        timelineOffset,
      );
      markPlaying(video);
      command.execute_at = new Date(Date.now() - 1_000).toISOString();
      rerenderPlayer({ watchTogetherConnection: { ...connection, transportCommand: command } });
      await act(() => vi.advanceTimersByTimeAsync(0));

      // The room is now at 101, so this member must speed up, not slow down.
      expect(video.playbackRate).toBeGreaterThan(1);
      expect(onReanchorSeek).not.toHaveBeenCalled();
      expect(playerSeek).not.toHaveBeenCalled();

      // The room is at 103 two seconds later; still behind it, the nudge continues.
      video.currentTime = 102.5 - timelineOffset;
      await act(() => vi.advanceTimersByTimeAsync(2_000));
      expect(video.playbackRate).toBeGreaterThan(1);
      // Within the settle bound of the room (103.5 now) it ends.
      video.currentTime = 103.45 - timelineOffset;
      await act(() => vi.advanceTimersByTimeAsync(500));
      expect(video.playbackRate).toBe(1);
    },
  );

  it.each([true, false])(
    "reanchors to the advancing play position beyond the hard-seek bound (playing: %s)",
    async (playing) => {
      const { connection, video, command, rerenderPlayer, onReanchorSeek } = setup(99);
      if (playing) markPlaying(video);
      command.execute_at = new Date(Date.now() - 6_000).toISOString();
      rerenderPlayer({ watchTogetherConnection: { ...connection, transportCommand: command } });
      await act(() => vi.advanceTimersByTimeAsync(0));

      expect(onReanchorSeek).toHaveBeenCalledWith(106, expect.any(Boolean));
      expect(video.playbackRate).toBe(1);
    },
  );

  it.each([4, 1.5])(
    "joins a stopped viewer %ss off an unseekable target at 1x without a rebuild",
    async (drift) => {
      const { connection, video, command, rerenderPlayer, onReanchorSeek } = setup(100 - drift);
      rerenderPlayer({ watchTogetherConnection: { ...connection, transportCommand: command } });
      await act(() => vi.advanceTimersByTimeAsync(0));

      expect(onReanchorSeek).not.toHaveBeenCalled();
      expect(video.play).toHaveBeenCalledOnce();
      expect(video.playbackRate).toBe(1);
    },
  );

  it.each([2000, 7000])(
    "recalculates catch-up after autoplay is blocked for %sms",
    async (delayMs) => {
      const { connection, video, command, rerenderPlayer, onReanchorSeek } = setup(101);
      vi.mocked(video.play).mockRejectedValueOnce(
        new DOMException("Autoplay blocked", "NotAllowedError"),
      );
      rerenderPlayer({ watchTogetherConnection: { ...connection, transportCommand: command } });
      await act(() => vi.advanceTimersByTimeAsync(0));

      expect(video.playbackRate).toBe(1);
      vi.setSystemTime(Date.now() + delayMs);
      await act(async () => fireEvent.click(screen.getByRole("button", { name: "Join playback" })));

      // The viewer starts at 1x either way; residual drift is the drift loop's.
      expect(video.playbackRate).toBe(1);
      if (delayMs === 2000) {
        expect(onReanchorSeek).not.toHaveBeenCalled();
      } else {
        expect(onReanchorSeek).toHaveBeenCalledWith(107, expect.any(Boolean));
      }
    },
  );

  it("retries a play aborted by a transport swap instead of asking for a click", async () => {
    const { connection, video, command, rerenderPlayer } = setup(101);
    vi.mocked(video.play).mockRejectedValueOnce(
      new DOMException("The play() request was interrupted", "AbortError"),
    );
    Object.defineProperty(video, "paused", { configurable: true, value: true });
    rerenderPlayer({ watchTogetherConnection: { ...connection, transportCommand: command } });
    await act(() => vi.advanceTimersByTimeAsync(0));
    expect(screen.queryByRole("button", { name: "Join playback" })).not.toBeInTheDocument();
    await act(() => vi.advanceTimersByTimeAsync(400));
    expect(video.play).toHaveBeenCalledTimes(2);
    expect(screen.queryByRole("button", { name: "Join playback" })).not.toBeInTheDocument();
  });

  it("resets catch-up when the manual autoplay retry also fails", async () => {
    const { connection, video, command, rerenderPlayer } = setup(101);
    vi.mocked(video.play).mockRejectedValue(
      new DOMException("Autoplay blocked", "NotAllowedError"),
    );
    rerenderPlayer({ watchTogetherConnection: { ...connection, transportCommand: command } });
    await act(() => vi.advanceTimersByTimeAsync(0));
    vi.setSystemTime(Date.now() + 2000);
    await act(async () => fireEvent.click(screen.getByRole("button", { name: "Join playback" })));
    expect(video.playbackRate).toBe(1);
  });

  it("keeps the autoplay retry usable after a clock offset update", async () => {
    const { connection, video, command, rerenderPlayer } = setup(101);
    vi.mocked(video.play).mockRejectedValueOnce(
      new DOMException("Autoplay blocked", "NotAllowedError"),
    );
    const commandedConnection = { ...connection, transportCommand: command };
    rerenderPlayer({ watchTogetherConnection: commandedConnection });
    await act(() => vi.advanceTimersByTimeAsync(0));
    rerenderPlayer({
      watchTogetherConnection: { ...commandedConnection, serverTimeOffsetMs: 10 },
    });
    await act(async () => fireEvent.click(screen.getByRole("button", { name: "Join playback" })));
    expect(video.play).toHaveBeenCalledTimes(2);
  });

  it.each(["disconnected", "closed"])(
    "abandons an optimistic seek when the room is %s",
    async (state) => {
      const { connection, video, command, rerenderPlayer, onReanchorSeek } = setup(100);
      connection.room = { ...connection.room!, self_can_manage_room: true };
      rerenderPlayer({ watchTogetherConnection: connection });
      act(() => controls.current!.onSeek(1500));
      expect(controls.current!.currentTime).toBe(1500);
      const commandedConnection = {
        ...connection,
        transportCommand: {
          ...command,
          action: "seek" as const,
          position_seconds: 1500,
          execute_at: new Date(Date.now() + 500).toISOString(),
        },
      };
      rerenderPlayer({ watchTogetherConnection: commandedConnection });
      rerenderPlayer({
        watchTogetherConnection: {
          ...commandedConnection,
          ...(state === "disconnected"
            ? { connectionState: "disconnected" as const }
            : { closedReason: "host_left" }),
        },
      });
      expect(controls.current!.currentTime).toBe(100);
      await act(() => vi.advanceTimersByTimeAsync(500));
      expect(onReanchorSeek).not.toHaveBeenCalled();
      video.currentTime = 101;
      fireEvent.timeUpdate(video);
      expect(controls.current!.currentTime).toBe(101);
    },
  );

  it.each(["play", "pause", "seek"] as const)(
    "keeps a seekable late %s command in the current stream",
    async (action) => {
      const { connection, video, command, rerenderPlayer, onReanchorSeek } = setup(98.5, 80);
      Object.defineProperty(video, "seekable", {
        configurable: true,
        value: { length: 1, start: () => 0, end: () => 30 },
      });
      rerenderPlayer({
        watchTogetherConnection: {
          ...connection,
          transportCommand: {
            ...command,
            action,
            playback_state:
              action === "play" ? "playing" : action === "pause" ? "paused" : "waiting",
            execute_at: new Date(Date.now() - 1_000).toISOString(),
          },
        },
      });
      await act(() => vi.advanceTimersByTimeAsync(0));

      // Only a playing room advances past the command's position.
      expect(playerSeek).toHaveBeenCalledWith(action === "play" ? 21 : 20);
      expect(onReanchorSeek).not.toHaveBeenCalled();
      expect(video.playbackRate).toBe(1);
    },
  );

  it("resets an active catch-up when the connection ends", async () => {
    const { connection, video, command, rerenderPlayer } = setup(99);
    markPlaying(video);
    const commandedConnection = { ...connection, transportCommand: command };
    rerenderPlayer({ watchTogetherConnection: commandedConnection });
    await act(() => vi.advanceTimersByTimeAsync(0));
    expect(video.playbackRate).toBeGreaterThan(1);

    rerenderPlayer({
      watchTogetherConnection: { ...commandedConnection, connectionState: "disconnected" },
    });
    expect(video.playbackRate).toBe(1);
  });

  it("cancels a scheduled catch-up when the room disconnects", async () => {
    const { connection, video, command, rerenderPlayer } = setup(99);
    command.execute_at = new Date(Date.now() + 500).toISOString();
    const commandedConnection = { ...connection, transportCommand: command };
    rerenderPlayer({ watchTogetherConnection: commandedConnection });
    rerenderPlayer({
      watchTogetherConnection: { ...commandedConnection, connectionState: "disconnected" },
    });
    await act(() => vi.advanceTimersByTimeAsync(500));

    expect(video.playbackRate).toBe(1);
    expect(video.play).not.toHaveBeenCalled();
  });

  it.each(["play", "pause", "seek"] as const)(
    "reschedules a pending %s after clock correction without replaying it",
    async (action) => {
      const { connection, video, command, rerenderPlayer, onReanchorSeek } = setup(100);
      Object.defineProperty(video, "seekable", {
        configurable: true,
        value: { length: 1, start: () => 0, end: () => 2000 },
      });
      const commandedConnection = {
        ...connection,
        transportCommand: {
          ...command,
          action,
          position_seconds: 1500,
          execute_at: new Date(Date.now() + 500).toISOString(),
        },
      };
      rerenderPlayer({ watchTogetherConnection: commandedConnection });
      await act(() => vi.advanceTimersByTimeAsync(100));
      rerenderPlayer({
        watchTogetherConnection: { ...commandedConnection, serverTimeOffsetMs: 10 },
      });
      await act(() => vi.advanceTimersByTimeAsync(389));
      expect(playerSeek).not.toHaveBeenCalled();
      await act(() => vi.advanceTimersByTimeAsync(1));
      expect(playerSeek).toHaveBeenCalledExactlyOnceWith(1500);
      expect(onReanchorSeek).not.toHaveBeenCalled();
      expect(action === "play" ? video.play : video.pause).toHaveBeenCalledOnce();

      rerenderPlayer({
        watchTogetherConnection: { ...commandedConnection, serverTimeOffsetMs: 20 },
      });
      await act(() => vi.advanceTimersByTimeAsync(500));
      expect(playerSeek).toHaveBeenCalledOnce();
      expect(action === "play" ? video.play : video.pause).toHaveBeenCalledOnce();
    },
  );

  it("replaces a rescheduled command when a newer command arrives", async () => {
    const { connection, command, rerenderPlayer, onReanchorSeek } = setup(100);
    const commandedConnection = {
      ...connection,
      transportCommand: {
        ...command,
        action: "seek" as const,
        position_seconds: 1500,
        execute_at: new Date(Date.now() + 500).toISOString(),
      },
    };
    rerenderPlayer({ watchTogetherConnection: commandedConnection });
    rerenderPlayer({
      watchTogetherConnection: { ...commandedConnection, serverTimeOffsetMs: 10 },
    });
    rerenderPlayer({
      watchTogetherConnection: {
        ...commandedConnection,
        transportCommand: {
          ...commandedConnection.transportCommand,
          command_id: "room-command-2",
          position_seconds: 2000,
        },
      },
    });
    await act(() => vi.advanceTimersByTimeAsync(500));
    expect(onReanchorSeek).toHaveBeenCalledExactlyOnceWith(2000, expect.any(Boolean));
  });

  it("ends catch-up when playback pauses outside a room transport command", async () => {
    const { connection, video, command, rerenderPlayer } = setup(101);
    markPlaying(video);
    rerenderPlayer({ watchTogetherConnection: { ...connection, transportCommand: command } });
    await act(() => vi.advanceTimersByTimeAsync(0));
    expect(video.playbackRate).toBeLessThan(1);

    fireEvent.pause(video);
    expect(video.playbackRate).toBe(1);
  });

  it("nudges a playing viewer toward a buffered target instead of seeking", async () => {
    const { connection, video, command, rerenderPlayer, onReanchorSeek } = setup(98, 80);
    markPlaying(video);
    Object.defineProperty(video, "seekable", {
      configurable: true,
      value: { length: 1, start: () => 0, end: () => 30 },
    });
    Object.defineProperty(video, "buffered", {
      configurable: true,
      value: { length: 1, start: () => 0, end: () => 30 },
    });
    rerenderPlayer({ watchTogetherConnection: { ...connection, transportCommand: command } });
    await act(() => vi.advanceTimersByTimeAsync(0));

    expect(video.playbackRate).toBe(1.04);
    expect(playerSeek).not.toHaveBeenCalled();
    expect(onReanchorSeek).not.toHaveBeenCalled();
  });

  it("corrects drift that builds after a command by rate alone", async () => {
    const { connection, video, command, rerenderPlayer, onReanchorSeek } = setup(100);
    markPlaying(video);
    rerenderPlayer({ watchTogetherConnection: { ...connection, transportCommand: command } });
    await act(() => vi.advanceTimersByTimeAsync(0));
    expect(video.playbackRate).toBe(1);

    // The element stalls in place while the room advances. Right after the
    // command the loop leaves playback alone.
    await act(() => vi.advanceTimersByTimeAsync(500));
    expect(video.playbackRate).toBe(1);
    await act(() => vi.advanceTimersByTimeAsync(500));
    expect(video.playbackRate).toBe(1.04);

    // Far beyond the hard-seek bound the loop still only nudges; seeking is
    // left to the server's correction command.
    await act(() => vi.advanceTimersByTimeAsync(10_000));
    expect(video.playbackRate).toBe(1.04);
    expect(playerSeek).not.toHaveBeenCalled();
    expect(onReanchorSeek).not.toHaveBeenCalled();
  });

  it.each(["stalls", "seeks", "the room pauses"])(
    "returns a loop nudge to 1x without resuming when playback %s",
    async (change) => {
      const { connection, video, command, rerenderPlayer } = setup(100);
      markPlaying(video);
      const commandedConnection = { ...connection, transportCommand: command };
      rerenderPlayer({ watchTogetherConnection: commandedConnection });
      await act(() => vi.advanceTimersByTimeAsync(1_000));
      expect(video.playbackRate).toBe(1.04);
      const plays = vi.mocked(video.play).mock.calls.length;

      if (change === "stalls") {
        Object.defineProperty(video, "readyState", {
          configurable: true,
          value: HTMLMediaElement.HAVE_CURRENT_DATA,
        });
      } else if (change === "seeks") {
        Object.defineProperty(video, "seeking", { configurable: true, value: true });
      } else {
        rerenderPlayer({
          watchTogetherConnection: {
            ...commandedConnection,
            room: { ...commandedConnection.room!, playback_state: "paused", is_paused: true },
          },
        });
      }
      await act(() => vi.advanceTimersByTimeAsync(500));
      expect(video.playbackRate).toBe(1);
      expect(video.play).toHaveBeenCalledTimes(plays);
    },
  );

  it.each([3600, 3599.8])(
    "leaves an ended element ended when the room plays at %s",
    async (position) => {
      const { connection, video, command, rerenderPlayer, onReanchorSeek } = setup(3600);
      Object.defineProperty(video, "duration", { configurable: true, value: 3600 });
      Object.defineProperty(video, "ended", { configurable: true, value: true });
      rerenderPlayer({
        watchTogetherConnection: {
          ...connection,
          transportCommand: { ...command, position_seconds: position },
        },
      });
      await act(() => vi.advanceTimersByTimeAsync(2_000));
      // play() would start the media over from the beginning.
      expect(video.play).not.toHaveBeenCalled();
      expect(playerSeek).not.toHaveBeenCalled();
      expect(onReanchorSeek).not.toHaveBeenCalled();
    },
  );

  it("seeks an ended element to a room still short of the end before playing", async () => {
    const { connection, video, command, rerenderPlayer, onReanchorSeek } = setup(3600);
    Object.defineProperty(video, "duration", { configurable: true, value: 3600 });
    Object.defineProperty(video, "ended", { configurable: true, value: true });
    rerenderPlayer({
      watchTogetherConnection: {
        ...connection,
        transportCommand: { ...command, position_seconds: 3599.5 },
      },
    });
    await act(() => vi.advanceTimersByTimeAsync(0));
    expect(onReanchorSeek).toHaveBeenCalledExactlyOnceWith(3599.5, expect.any(Boolean));
    expect(video.play).toHaveBeenCalledOnce();
  });

  it("seeks an element whose stream window ended before the movie to the room", async () => {
    const { connection, video, command, rerenderPlayer, onReanchorSeek } = setup(1800);
    Object.defineProperty(video, "duration", { configurable: true, value: 1800 });
    Object.defineProperty(video, "ended", { configurable: true, value: true });
    rerenderPlayer({
      duration: 7200,
      watchTogetherConnection: {
        ...connection,
        transportCommand: { ...command, position_seconds: 2000 },
      },
    });
    await act(() => vi.advanceTimersByTimeAsync(0));
    // The window ended, not the movie: the room is still playing it.
    expect(onReanchorSeek).toHaveBeenCalledExactlyOnceWith(2000, expect.any(Boolean));
    expect(video.play).toHaveBeenCalledOnce();
  });

  it("leaves an element that ended during playback to the room", async () => {
    const { connection, video, command, rerenderPlayer, onReanchorSeek } = setup(100);
    markPlaying(video);
    rerenderPlayer({ watchTogetherConnection: { ...connection, transportCommand: command } });
    await act(() => vi.advanceTimersByTimeAsync(0));
    Object.defineProperty(video, "ended", { configurable: true, value: true });
    await act(() => vi.advanceTimersByTimeAsync(3_000));
    expect(video.playbackRate).toBe(1);
    expect(playerSeek).not.toHaveBeenCalled();
    expect(onReanchorSeek).not.toHaveBeenCalled();
  });

  it("keeps correcting drift through a wall-clock jump", async () => {
    const { connection, video, command, rerenderPlayer } = setup(100);
    markPlaying(video);
    const commanded = { ...connection, transportCommand: command };
    rerenderPlayer({ watchTogetherConnection: commanded });
    await act(() => vi.advanceTimersByTimeAsync(0));
    // The local clock steps back a minute; the re-estimated server offset
    // follows it, so the room position itself is unchanged.
    vi.setSystemTime(Date.now() - 60_000);
    rerenderPlayer({ watchTogetherConnection: { ...commanded, serverTimeOffsetMs: 60_000 } });
    await act(() => vi.advanceTimersByTimeAsync(1_000));
    expect(video.playbackRate).toBe(1.04);
  });

  it("names a command in routine reports only once its seek has landed", async () => {
    const { connection, video, command, rerenderPlayer } = setup(90);
    markPlaying(video);
    Object.defineProperty(video, "seekable", {
      configurable: true,
      value: { length: 1, start: () => 0, end: () => 200 },
    });
    const reports = () =>
      vi
        .mocked(connection.sendRoomMessage)
        .mock.calls.map(([message]) => message)
        .filter((message) => message.type === "state_report");
    rerenderPlayer({ watchTogetherConnection: { ...connection, transportCommand: command } });
    await act(() => vi.advanceTimersByTimeAsync(0));
    expect(playerSeek).toHaveBeenCalledExactlyOnceWith(100);
    // The correction's media is still loading; the old stream plays on.
    await act(() => vi.advanceTimersByTimeAsync(1_500));
    expect(reports().at(-1)).toMatchObject({ position_seconds: 90 });
    expect(reports().at(-1)).not.toHaveProperty("command_id");
    video.currentTime = 100;
    fireFrameTimeUpdate(video);
    await act(() => vi.advanceTimersByTimeAsync(1_500));
    expect(reports().at(-1)).toMatchObject({ command_id: command.command_id });
  });

  it("names the last applied command in routine state reports", async () => {
    const { connection, video, command, rerenderPlayer } = setup(100);
    markPlaying(video);
    const reports = () =>
      vi
        .mocked(connection.sendRoomMessage)
        .mock.calls.map(([message]) => message)
        .filter((message) => message.type === "state_report");
    await act(() => vi.advanceTimersByTimeAsync(1_500));
    expect(reports().at(-1)).not.toHaveProperty("command_id");

    rerenderPlayer({ watchTogetherConnection: { ...connection, transportCommand: command } });
    await act(() => vi.advanceTimersByTimeAsync(1_500));
    expect(reports().at(-1)).toMatchObject({ command_id: command.command_id });
  });

  it("keeps the rate until a received command executes", async () => {
    const { connection, video, command, rerenderPlayer } = setup(98);
    markPlaying(video);
    const commandedConnection = { ...connection, transportCommand: command };
    rerenderPlayer({ watchTogetherConnection: commandedConnection });
    await act(() => vi.advanceTimersByTimeAsync(0));
    expect(video.playbackRate).toBe(1.04);

    // Like the server, the snapshot announcing the pause arrives with it.
    rerenderPlayer({
      watchTogetherConnection: {
        ...commandedConnection,
        room: { ...commandedConnection.room!, playback_state: "paused", is_paused: true },
        transportCommand: {
          ...command,
          command_id: "room-command-2",
          action: "pause",
          playback_state: "paused",
          position_seconds: 103,
          execute_at: new Date(Date.now() + 2_000).toISOString(),
        },
      },
    });
    await act(() => vi.advanceTimersByTimeAsync(1_999));
    expect(video.playbackRate).toBe(1.04);
    expect(video.pause).not.toHaveBeenCalled();
    await act(() => vi.advanceTimersByTimeAsync(1));
    expect(video.pause).toHaveBeenCalledOnce();
    expect(video.playbackRate).toBe(1);
  });
});

describe("VideoPlayer room correction reloads", () => {
  beforeEach(() => {
    vi.useFakeTimers();
    vi.setSystemTime(new Date("2026-09-01T12:00:00Z"));
    playerSeek.mockClear();
    vi.spyOn(HTMLMediaElement.prototype, "play").mockResolvedValue(undefined);
    vi.spyOn(HTMLMediaElement.prototype, "pause").mockImplementation(() => {});
    vi.spyOn(HTMLMediaElement.prototype, "load").mockImplementation(() => {});
  });

  afterEach(() => {
    cleanup();
    vi.restoreAllMocks();
    vi.useRealTimers();
  });

  const ranges = (start: number, end: number) => ({
    length: 1,
    start: () => start,
    end: () => end,
  });

  function setup(localPosition: number) {
    const connection = roomConnection();
    const onReanchorSeek = vi.fn(() => true);
    const rendered = renderPlayer({
      plan: fixturePlanV3({
        ...directPlan,
        delivery: "server_remux_progressive",
        timeline: { ...directPlan.timeline, timeline_offset_seconds: 0, can_seek_anywhere: false },
      }),
      shouldAutoPlay: false,
      watchTogetherRoomId: "room-1",
      watchTogetherConnection: connection,
      onReanchorSeek,
    });
    const video = rendered.container.querySelector("video")!;
    video.currentTime = localPosition;
    fireFrameTimeUpdate(video);
    markReady(video);
    const command = (id: string, overrides: Record<string, unknown> = {}) =>
      roomPlayCommand({ command_id: id, ...overrides });
    return { ...rendered, connection, video, command, onReanchorSeek };
  }

  /** Starts a correction reload to 100 in the current stream that never lands. */
  async function startUnlandedReload() {
    const rendered = setup(90);
    const { connection, video, command, rerenderPlayer } = rendered;
    markPlaying(video);
    Object.defineProperty(video, "seekable", { configurable: true, value: ranges(0, 200) });
    Object.defineProperty(video, "buffered", { configurable: true, value: ranges(85, 95) });
    rerenderPlayer({ watchTogetherConnection: { ...connection, transportCommand: command("c1") } });
    await act(() => vi.advanceTimersByTimeAsync(0));
    expect(playerSeek).toHaveBeenCalledExactlyOnceWith(100);
    // The seek settles short of the reload's landing window.
    video.currentTime = 99.2;
    fireFrameTimeUpdate(video);
    expect(video.playbackRate).toBe(1);
    return rendered;
  }

  it("waits for a reload, then resumes drift correction once it goes stale", async () => {
    const { video } = await startUnlandedReload();
    await act(() => vi.advanceTimersByTimeAsync(29_500));
    // The room has moved on, but the loop waits for the reload to land.
    expect(video.playbackRate).toBe(1);
    await act(() => vi.advanceTimersByTimeAsync(1_000));
    expect(video.playbackRate).toBe(1.04);
    expect(playerSeek).toHaveBeenCalledOnce();
  });

  it("starts a replacement reload right after a stale one expires", async () => {
    const { connection, command, rerenderPlayer } = await startUnlandedReload();
    // The loop expires the reload once it is stale.
    await act(() => vi.advanceTimersByTimeAsync(30_500));
    rerenderPlayer({
      watchTogetherConnection: {
        ...connection,
        transportCommand: command("c2", { position_seconds: 140 }),
      },
    });
    await act(() => vi.advanceTimersByTimeAsync(0));
    // No backoff holds the viewer behind: the correction loads at once.
    expect(playerSeek).toHaveBeenCalledTimes(2);
    expect(playerSeek).toHaveBeenLastCalledWith(140);
  });

  it("drops a reload that a room pause replaces", async () => {
    const { connection, video, command, rerenderPlayer } = await startUnlandedReload();
    const paused = { ...connection.room!, playback_state: "paused" as const, is_paused: true };
    rerenderPlayer({
      watchTogetherConnection: {
        ...connection,
        room: paused,
        transportCommand: command("c2", {
          action: "pause",
          playback_state: "paused",
          position_seconds: 99.5,
        }),
      },
    });
    await act(() => vi.advanceTimersByTimeAsync(1_000));
    rerenderPlayer({
      watchTogetherConnection: {
        ...connection,
        transportCommand: command("c3", { position_seconds: 99.2 }),
      },
    });
    await act(() => vi.advanceTimersByTimeAsync(0));
    expect(video.playbackRate).toBe(1);
    // The room plays on from 99.2 while this element stays put. With the old
    // reload forgotten, the loop corrects it after its usual settle.
    await act(() => vi.advanceTimersByTimeAsync(1_000));
    expect(video.playbackRate).toBe(1.04);
  });

  it("does not rebuild again for a pause that lands on a rebuild still loading", async () => {
    const { connection, command, rerenderPlayer, onReanchorSeek } = setup(90);
    rerenderPlayer({ watchTogetherConnection: { ...connection, transportCommand: command("c1") } });
    await act(() => vi.advanceTimersByTimeAsync(0));
    expect(onReanchorSeek).toHaveBeenCalledExactlyOnceWith(100, expect.any(Boolean));

    const paused = { ...connection.room!, playback_state: "paused" as const, is_paused: true };
    rerenderPlayer({
      watchTogetherConnection: {
        ...connection,
        room: paused,
        transportCommand: command("c2", {
          action: "pause",
          playback_state: "paused",
          position_seconds: 100.5,
        }),
      },
    });
    await act(() => vi.advanceTimersByTimeAsync(0));
    expect(onReanchorSeek).toHaveBeenCalledOnce();

    // A pause somewhere else still moves there.
    rerenderPlayer({
      watchTogetherConnection: {
        ...connection,
        room: paused,
        transportCommand: command("c3", {
          action: "pause",
          playback_state: "paused",
          position_seconds: 300,
        }),
      },
    });
    await act(() => vi.advanceTimersByTimeAsync(0));
    expect(onReanchorSeek).toHaveBeenLastCalledWith(300, expect.any(Boolean));
  });
});

describe("VideoPlayer room sync without pitch-kept rate changes", () => {
  beforeEach(() => {
    vi.useFakeTimers();
    vi.setSystemTime(new Date("2026-09-01T12:00:00Z"));
    playerSeek.mockClear();
    attachBrowserEngine.mockClear();
    vi.spyOn(HTMLMediaElement.prototype, "play").mockResolvedValue(undefined);
    vi.spyOn(HTMLMediaElement.prototype, "pause").mockImplementation(() => {});
    vi.spyOn(HTMLMediaElement.prototype, "load").mockImplementation(() => {});
    engineRoute.chosen = true;
  });

  afterEach(() => {
    engineRoute.chosen = false;
    cleanup();
    vi.restoreAllMocks();
    vi.useRealTimers();
  });

  async function setup(localPosition: number) {
    const connection = roomConnection();
    const rendered = renderPlayer({
      shouldAutoPlay: false,
      watchTogetherRoomId: "room-1",
      watchTogetherConnection: connection,
      browserEngine: {
        containers: ["mkv"],
        videoCodecs: ["h264"],
        audioCodecs: ["aac"],
        hdr: false,
      },
    });
    await act(() => vi.advanceTimersByTimeAsync(0));
    expect(attachBrowserEngine).toHaveBeenCalled();
    const video = rendered.container.querySelector("video")!;
    markPlaying(video);
    Object.defineProperty(video, "seekable", {
      configurable: true,
      value: { length: 1, start: () => 0, end: () => 3_000 },
    });
    video.currentTime = localPosition;
    const command = {
      command_id: "room-command-1",
      session_id: "session-1",
      selection_revision: 1,
      action: "play" as const,
      position_seconds: 100,
      execute_at: new Date().toISOString(),
      issued_at: new Date().toISOString(),
      playback_state: "playing" as const,
    };
    return { ...rendered, connection, video, command };
  }

  it("seeks a play correction in place instead of nudging", async () => {
    const { connection, video, command, rerenderPlayer } = await setup(98);
    // Reachable in place but not buffered: still a direct seek.
    Object.defineProperty(video, "buffered", {
      configurable: true,
      value: { length: 1, start: () => 90, end: () => 99 },
    });
    rerenderPlayer({ watchTogetherConnection: { ...connection, transportCommand: command } });
    await act(() => vi.advanceTimersByTimeAsync(0));
    expect(playerSeek).toHaveBeenCalledExactlyOnceWith(100);
    expect(video.playbackRate).toBe(1);

    // Another correction right away is not held back by reload pacing.
    video.currentTime = 98;
    fireFrameTimeUpdate(video);
    rerenderPlayer({
      watchTogetherConnection: {
        ...connection,
        transportCommand: { ...command, command_id: "room-command-2", position_seconds: 103 },
      },
    });
    await act(() => vi.advanceTimersByTimeAsync(0));
    expect(playerSeek).toHaveBeenLastCalledWith(103);
  });

  it("leaves drift up to a second alone, then seeks from the loop", async () => {
    const { connection, video, command, rerenderPlayer } = await setup(99.2);
    rerenderPlayer({ watchTogetherConnection: { ...connection, transportCommand: command } });
    await act(() => vi.advanceTimersByTimeAsync(0));
    expect(playerSeek).not.toHaveBeenCalled();

    // One second later the room is at 101 and the element has not moved.
    await act(() => vi.advanceTimersByTimeAsync(1_000));
    expect(playerSeek).toHaveBeenCalledExactlyOnceWith(101);
    expect(video.playbackRate).toBe(1);
  });

  it("aims ahead of a slow seek instead of chasing the room", async () => {
    const { connection, video, command, rerenderPlayer } = await setup(97);
    // The engine's clock stands still for the two seconds a seek takes, then
    // lands where it was aimed; otherwise it plays at 1x.
    const seekMs = 2_000;
    let seek: { target: number; remainingMs: number } | null = null;
    const setSeeking = (value: boolean) =>
      Object.defineProperty(video, "seeking", { configurable: true, value });
    playerSeek.mockImplementation((nativeSeconds: number) => {
      seek = { target: nativeSeconds, remainingMs: seekMs };
      setSeeking(true);
    });
    const play = async (totalMs: number) => {
      for (let elapsed = 0; elapsed < totalMs; elapsed += 100) {
        await act(() => vi.advanceTimersByTimeAsync(100));
        const running = seek as { target: number; remainingMs: number } | null;
        if (running === null) {
          video.currentTime += 0.1;
          continue;
        }
        running.remainingMs -= 100;
        if (running.remainingMs > 0) continue;
        seek = null;
        video.currentTime = running.target;
        setSeeking(false);
        fireEvent.seeked(video);
        fireFrameTimeUpdate(video);
      }
    };

    rerenderPlayer({ watchTogetherConnection: { ...connection, transportCommand: command } });
    await act(() => vi.advanceTimersByTimeAsync(0));
    expect(playerSeek).toHaveBeenCalledExactlyOnceWith(100);
    await play(20_000);

    // The first seek lands two seconds short; the next aims that far ahead
    // and lands with the room. Aimed at the room alone, every seek would land
    // short and the loop would seek again every few seconds.
    expect(playerSeek).toHaveBeenCalledTimes(2);
    const roomPosition = 100 + 20;
    expect(Math.abs(roomPosition - video.currentTime)).toBeLessThan(1);
  });
});

describe("VideoPlayer playback speed", () => {
  beforeEach(() => {
    playerSeek.mockClear();
    vi.spyOn(HTMLMediaElement.prototype, "play").mockResolvedValue(undefined);
    vi.spyOn(HTMLMediaElement.prototype, "pause").mockImplementation(() => {});
    vi.spyOn(HTMLMediaElement.prototype, "load").mockImplementation(() => {});
  });

  afterEach(() => {
    cleanup();
    vi.restoreAllMocks();
  });

  it("keeps the chosen speed through a pause and a seek", () => {
    const { container } = renderPlayer({ shouldAutoPlay: false });
    const video = container.querySelector("video")!;

    act(() => controls.current!.onPlaybackSpeedChange!(1.5));
    expect(controls.current!.playbackSpeed).toBe(1.5);
    expect(video.playbackRate).toBe(1.5);
    // A media reload resets playbackRate to defaultPlaybackRate.
    expect(video.defaultPlaybackRate).toBe(1.5);

    fireEvent.pause(video);
    expect(video.playbackRate).toBe(1.5);

    act(() => controls.current!.onSeek(50));
    expect(video.playbackRate).toBe(1.5);
  });

  it("restores the viewer's speed after leaving a Watch Party", () => {
    const { container, rerenderPlayer } = renderPlayer({ shouldAutoPlay: false });
    const video = container.querySelector("video")!;
    act(() => controls.current!.onPlaybackSpeedChange!(1.5));

    const connection = roomConnection();
    rerenderPlayer({ watchTogetherRoomId: "room-1", watchTogetherConnection: connection });
    expect(controls.current!.onPlaybackSpeedChange).toBeUndefined();
    expect(video.playbackRate).toBe(1);

    rerenderPlayer({
      watchTogetherRoomId: "room-1",
      watchTogetherConnection: { ...connection, closedReason: "ended" },
    });
    expect(controls.current!.onPlaybackSpeedChange).toBeDefined();
    expect(video.playbackRate).toBe(1.5);
  });
});

describe("VideoPlayer plan failure recovery", () => {
  beforeEach(() => {
    realtimeOptions.current = null;
    controls.current = null;
    subtitleTimeline.textOffsetSeconds = null;
    subtitleTimeline.assOffsetSeconds = null;
    hlsJS.supported = false;
    hlsJS.constructed.mockClear();
    toastError.mockClear();
    playerSeek.mockClear();
    vi.spyOn(HTMLMediaElement.prototype, "play").mockResolvedValue(undefined);
    vi.spyOn(HTMLMediaElement.prototype, "pause").mockImplementation(() => {});
    vi.spyOn(HTMLMediaElement.prototype, "load").mockImplementation(() => {});
  });

  afterEach(() => {
    cleanup();
    vi.restoreAllMocks();
  });

  it("uses profile intervals for controls and detached transport, and updates without restarting", async () => {
    const ready = vi.fn();
    const { container, rerenderPlayer } = renderPlayer({
      shouldAutoPlay: false,
      plan: { ...directPlan, source: { ...directPlan.source, duration_seconds: 1000 } },
      seekIntervals: { back: 15, forward: 60 },
      onPlaybackTransportReady: ready,
    });
    const video = container.querySelector("video")!;
    // The element reaching a seek target settles it, as a real timeupdate would.
    const settleAt = (seconds: number) => {
      Object.defineProperty(video, "currentTime", { configurable: true, value: seconds });
      fireEvent.timeUpdate(video);
    };
    Object.defineProperty(video, "readyState", { configurable: true, value: 3 });
    settleAt(100);
    fireEvent.canPlay(video);
    await waitFor(() => expect(controls.current?.skipSeconds?.forward).toBe(60));
    act(() => controls.current?.onSkip?.back());
    expect(playerSeek).toHaveBeenLastCalledWith(85);
    settleAt(85);
    act(() => ready.mock.lastCall![0].skipForward());
    expect(playerSeek).toHaveBeenLastCalledWith(145);
    settleAt(145);
    const callsBeforeTick = ready.mock.calls.length;
    fireEvent.timeUpdate(video);
    expect(ready.mock.calls.length).toBe(callsBeforeTick);
    const load = vi.mocked(HTMLMediaElement.prototype.load);
    load.mockClear();
    rerenderPlayer({ seekIntervals: { back: 5, forward: 90 } });
    // An interval change neither reloads media nor re-publishes the transport.
    expect(ready.mock.calls.length).toBe(callsBeforeTick);
    act(() => controls.current?.onSkip?.forward());
    expect(playerSeek).toHaveBeenLastCalledWith(235);
    expect(load).not.toHaveBeenCalled();
    settleAt(235);
    settleAt(998);
    act(() => ready.mock.lastCall![0].skipForward());
    expect(playerSeek).toHaveBeenLastCalledWith(1000);
    settleAt(1000);
    settleAt(2);
    act(() => ready.mock.lastCall![0].skipBack());
    expect(playerSeek).toHaveBeenLastCalledWith(0);
  });

  it("does not send the previous file's duplicate subtitle index to a new session", () => {
    const onSubtitleTrackChange = vi.fn();
    const track = (index: number, language: string): PlayerSubtitleInfo => ({
      index,
      language,
      label: language,
      codec: "subrip",
      source: "embedded",
      url: `/stream/subtitles/${index}.vtt`,
    });
    const plan = (file: number, index: number) =>
      fixturePlanV3({
        ...directPlan,
        effective_media_file_id: file,
        plan_id: `plan:${file}`,
        selected_tracks: {
          ...directPlan.selected_tracks,
          subtitle: { id: `file:${file}:subtitle:${index}`, index },
        },
      });
    const { rerenderPlayer } = renderPlayer({
      plan: plan(7, 1),
      subtitleUrls: [track(0, "en"), track(1, "en")],
      subtitleMode: "always",
      preferredSubtitleTrackSignature: {
        source: "embedded",
        language: "en",
        label: "en",
        codec: "subrip",
      },
      onSubtitleTrackChange,
    });
    expect(controls.current?.activeSubtitleIndex).toBe(1);
    rerenderPlayer({
      sessionId: "session-2",
      activeFileId: 8,
      plan: plan(8, 0),
      planRevision: 2,
      subtitleUrls: [track(0, "en"), track(1, "fr")],
    });
    expect(controls.current?.activeSubtitleIndex).toBe(0);
    expect(onSubtitleTrackChange).not.toHaveBeenCalled();
  });

  // Deleting a stored subtitle moves the later ones down an ordinal. A pick
  // still waiting for its replan names the old ordinal, which the next plan
  // gives another track.
  it("moves a pending stored-subtitle pick to its ordinal in the next plan", async () => {
    const onSubtitleTrackChange = vi.fn();
    const stored = (index: number, id: number, language: string): PlayerSubtitleInfo => ({
      index,
      media_file_id: 7,
      track_id: `file:7:subtitle:${index}`,
      language,
      codec: "srt",
      label: language,
      source: "downloaded",
      stored_subtitle_id: id,
      sync_key: `stored-${id}`,
      url: `/stream/session-1/subtitles/${index}.vtt`,
    });
    const video = container.querySelector("video")!;
    Object.defineProperty(video, "readyState", { configurable: true, value: 3 });
    Object.defineProperty(video, "currentTime", { configurable: true, value: 100 });
    fireEvent.canPlay(video);
    await waitFor(() => expect(ready).toHaveBeenCalled());
    // Two quick taps before the element catches up: 100 → 160 → 220, not 160 twice.
    act(() => ready.mock.lastCall![0].skipForward());
    act(() => ready.mock.lastCall![0].skipForward());
    expect(playerSeek).toHaveBeenLastCalledWith(220);
    // A scrub far ahead followed by a skip extends the scrub.
    act(() => ready.mock.lastCall![0].seekTo(700));
    act(() => ready.mock.lastCall![0].skipBack());
    expect(playerSeek).toHaveBeenLastCalledWith(685);
  });

  it("returns relative skips to the media clock after a reanchor fails", () => {
    const ready = vi.fn();
    // The replan is still in flight when it fails.
    const reanchor = vi.fn((_seconds: number) => new Promise<boolean>(() => {}));
    const { container, rerenderPlayer } = renderPlayer({
      shouldAutoPlay: false,
      plan: {
        ...directPlan,
        timeline: { ...directPlan.timeline, can_seek_anywhere: false },
      },
      onPlaybackTransportReady: ready,
      onReanchorSeek: reanchor,
    });
    const video = container.querySelector("video")!;
    fireEvent.loadedMetadata(video);
    Object.defineProperty(video, "currentTime", { configurable: true, value: 100 });
    Object.defineProperty(video, "seekable", {
      configurable: true,
      value: { length: 1, start: () => 0, end: () => 110 },
    });
    const transport = ready.mock.lastCall![0];
    act(() => transport.skipForward());
    expect(reanchor).toHaveBeenLastCalledWith(130, expect.any(Boolean));
    rerenderPlayer({ replanning: true });
    rerenderPlayer({ replanning: false, replanError: "Reanchor request failed." });
    act(() => transport.skipBack());
    expect(playerSeek).toHaveBeenLastCalledWith(90);
    expect(reanchor).toHaveBeenCalledTimes(1);
  });

  it("returns relative skips to the media clock when a replan refuses a reanchor", async () => {
    const ready = vi.fn();
    const replans: Array<(accepted: boolean) => void> = [];
    const reanchor = vi.fn(
      (_seconds: number) => new Promise<boolean>((resolve) => replans.push(resolve)),
    );
    const { container } = renderPlayer({
      shouldAutoPlay: false,
      plan: {
        ...directPlan,
        timeline: { ...directPlan.timeline, can_seek_anywhere: false },
      },
      onPlaybackTransportReady: ready,
      onReanchorSeek: reanchor,
    });
    const video = container.querySelector("video")!;
    fireEvent.loadedMetadata(video);
    Object.defineProperty(video, "currentTime", { configurable: true, value: 100 });
    Object.defineProperty(video, "seekable", {
      configurable: true,
      value: { length: 1, start: () => 0, end: () => 110 },
    });
    const transport = ready.mock.lastCall![0];
    act(() => transport.skipForward());
    act(() => transport.skipForward());
    expect(reanchor).toHaveBeenLastCalledWith(160, expect.any(Boolean));
    // The superseded replan resolving false must not drop the newer target.
    await act(async () => replans[0]!(false));
    act(() => transport.skipBack());
    expect(playerSeek).not.toHaveBeenCalled();
    expect(reanchor).toHaveBeenLastCalledWith(150, expect.any(Boolean));
    // Refusing the current target releases it without a replan error.
    await act(async () => replans[2]!(false));
    act(() => transport.skipBack());
    expect(playerSeek).toHaveBeenLastCalledWith(90);
    expect(reanchor).toHaveBeenCalledTimes(3);
  });

  it("keeps rejected local seeks out of the next skip origin", () => {
    const ready = vi.fn();
    const { container } = renderPlayer({
      shouldAutoPlay: false,
      plan: {
        ...directPlan,
        timeline: { ...directPlan.timeline, can_seek_anywhere: false },
      },
      onPlaybackTransportReady: ready,
    });
    const video = container.querySelector("video")!;
    fireEvent.loadedMetadata(video);
    Object.defineProperty(video, "currentTime", { configurable: true, value: 100 });
    Object.defineProperty(video, "seekable", {
      configurable: true,
      value: { length: 1, start: () => 0, end: () => 200 },
    });
    const transport = ready.mock.lastCall![0];
    act(() => transport.seekTo(500));
    act(() => transport.skipForward());
    expect(playerSeek).toHaveBeenLastCalledWith(130);
    act(() => transport.seekTo(500));
    act(() => transport.skipForward());
    expect(playerSeek.mock.calls).toEqual([[130], [160]]);
  });

  it("chains accepted room requests while rejected requests preserve the pending target", () => {
    const ready = vi.fn();
    const sendRoomMessage = vi.fn((_message: Record<string, unknown>) => ({ ok: true }));
    const { container } = renderPlayer({
      shouldAutoPlay: false,
      onPlaybackTransportReady: ready,
      watchTogetherConnection: roomConnection({
        room: {
          ...roomConnection().room!,
          playback_state: "paused",
          is_paused: true,
          member_count: 1,
          self_role: "host",
          self_can_control_transport: true,
          self_can_manage_room: true,
        },
        sendRoomMessage,
      }),
    });
    const video = container.querySelector("video")!;
    fireEvent.loadedMetadata(video);
    Object.defineProperty(video, "currentTime", { configurable: true, value: 100 });
    const transport = ready.mock.lastCall![0];
    sendRoomMessage.mockClear();
    sendRoomMessage.mockReturnValueOnce({ ok: false });
    act(() => transport.skipForward());
    act(() => transport.skipForward());
    act(() => transport.skipForward());
    sendRoomMessage.mockReturnValueOnce({ ok: false });
    act(() => transport.seekTo(500));
    act(() => transport.skipBack());
    expect(sendRoomMessage.mock.calls.map(([message]) => message)).toEqual(
      [130, 130, 160, 500, 150].map((position_seconds) => ({
        type: "transport_request",
        action: "seek",
        position_seconds,
        is_paused: true,
      })),
    );
    expect(playerSeek).not.toHaveBeenCalled();
    expect(video.currentTime).toBe(100);
  });

  it("reanchors configured skips on the media timeline across a remux window boundary", () => {
    const ready = vi.fn();
    const reanchor = vi.fn((_seconds: number) => new Promise<boolean>(() => {}));
    const { container } = renderPlayer({
      shouldAutoPlay: false,
      plan: {
        ...directPlan,
        timeline: {
          ...directPlan.timeline,
          timeline_offset_seconds: 400,
          can_seek_anywhere: false,
        },
      },
      seekIntervals: { back: 15, forward: 60 },
      onPlaybackTransportReady: ready,
      onReanchorSeek: reanchor,
    });
    const video = container.querySelector("video")!;
    fireEvent.loadedMetadata(video);
    Object.defineProperty(video, "currentTime", { configurable: true, value: 10 });
    act(() => ready.mock.lastCall![0].skipBack());
    expect(reanchor).toHaveBeenLastCalledWith(395, expect.any(Boolean));
    // The reanchor is still being replanned: the next skip continues from its
    // target rather than from the element, which still sits at media time 410.
    act(() => controls.current?.onSkip?.forward());
    expect(reanchor).toHaveBeenLastCalledWith(455, expect.any(Boolean));
  });

  it("toggles play on a mouse single click and fullscreen on a double click", async () => {
    vi.useFakeTimers();
    const pause = vi.spyOn(HTMLMediaElement.prototype, "pause").mockImplementation(() => {});
    const play = vi.mocked(HTMLMediaElement.prototype.play);
    try {
      const { container } = renderPlayer({ shouldAutoPlay: false });
      const video = container.querySelector("video");
      if (!video) throw new Error("expected video element");
      Object.defineProperty(video, "readyState", { configurable: true, value: 3 });
      Object.defineProperty(video, "paused", { configurable: true, value: false });
      fireEvent.canPlay(video);
      await vi.waitFor(() => expect(controls.current?.onSurfaceTap).toBeTypeOf("function"));

      const playerContainer = video.parentElement;
      if (!playerContainer) throw new Error("expected player container");
      const requestFullscreen = vi.fn().mockResolvedValue(undefined);
      Object.defineProperty(playerContainer, "requestFullscreen", {
        configurable: true,
        value: requestFullscreen,
      });

      fireEvent.click(video);
      expect(pause).not.toHaveBeenCalled();
      act(() => vi.advanceTimersByTime(250));
      expect(pause).toHaveBeenCalledOnce();
      expect(requestFullscreen).not.toHaveBeenCalled();

      fireEvent.click(video, { detail: 1 });
      fireEvent.click(video, { detail: 2 });
      expect(requestFullscreen).toHaveBeenCalledOnce();
      act(() => vi.advanceTimersByTime(250));
      expect(pause).toHaveBeenCalledOnce();

      // Two rapid clicks the browser does not count as a double (detail 1
      // both times, e.g. far apart) toggle play/pause once and never enter
      // fullscreen.
      fireEvent.click(video, { detail: 1 });
      fireEvent.click(video, { detail: 1 });
      act(() => vi.advanceTimersByTime(250));
      expect(requestFullscreen).toHaveBeenCalledOnce();
      expect(pause).toHaveBeenCalledTimes(2);

      // A double click slower than our window but recognized by the browser
      // (event.detail === 2) reverts the play/pause that already fired,
      // regardless of how long the OS double-click interval is, and toggles
      // fullscreen.
      fireEvent.click(video, { detail: 1 });
      act(() => vi.advanceTimersByTime(250));
      expect(pause).toHaveBeenCalledTimes(3);
      expect(play).not.toHaveBeenCalled();
      act(() => vi.advanceTimersByTime(5_000));
      fireEvent.click(video, { detail: 2 });
      expect(requestFullscreen).toHaveBeenCalledTimes(2);
      expect(pause).toHaveBeenCalledTimes(3);
      expect(play).toHaveBeenCalledOnce();

      // The third click of a triple click is ignored.
      fireEvent.click(video, { detail: 3 });
      act(() => vi.advanceTimersByTime(250));
      expect(requestFullscreen).toHaveBeenCalledTimes(2);
      expect(pause).toHaveBeenCalledTimes(3);
      expect(play).toHaveBeenCalledOnce();
    } finally {
      vi.useRealTimers();
    }
  });

  it("toggles controls on a coarse-pointer single tap and seeks on a left double tap", async () => {
    vi.useFakeTimers();
    vi.stubGlobal(
      "matchMedia",
      vi.fn(() => ({
        matches: true,
        media: "(pointer: coarse)",
        onchange: null,
        addEventListener: vi.fn(),
        removeEventListener: vi.fn(),
        addListener: vi.fn(),
        removeListener: vi.fn(),
        dispatchEvent: vi.fn(),
      })),
    );
    try {
      const { container } = renderPlayer({
        shouldAutoPlay: false,
        seekIntervals: { back: 15, forward: 60 },
      });
      const video = container.querySelector("video");
      if (!video) throw new Error("expected video element");
      Object.defineProperty(video, "readyState", { configurable: true, value: 3 });
      Object.defineProperty(video, "currentTime", { configurable: true, value: 50 });
      fireEvent.canPlay(video);
      await vi.waitFor(() => expect(controls.current?.onSurfaceTap).toBeTypeOf("function"));

      act(() =>
        controls.current?.onSurfaceTap?.({
          clientX: 200,
          currentTarget: { getBoundingClientRect: () => ({ left: 0, width: 390 }) },
        } as unknown as React.MouseEvent<HTMLElement>),
      );
      act(() => vi.advanceTimersByTime(250));
      expect(controls.current?.visible).toBe(false);

      const leftTap = {
        clientX: 20,
        currentTarget: { getBoundingClientRect: () => ({ left: 0, width: 390 }) },
      } as unknown as React.MouseEvent<HTMLElement>;
      act(() => {
        controls.current?.onSurfaceTap?.(leftTap);
        controls.current?.onSurfaceTap?.(leftTap);
      });
      expect(playerSeek).toHaveBeenCalledWith(35);
    } finally {
      vi.useRealTimers();
      vi.unstubAllGlobals();
    }
  });

  it("loads a replacement transport without resuming paused playback", async () => {
    const play = vi.mocked(HTMLMediaElement.prototype.play);
    const { container } = renderPlayer({ shouldAutoPlay: false });
    const video = container.querySelector("video");
    if (!video) throw new Error("expected video element");

    await waitFor(() => expect(video.src).toContain("/api/v1/stream/session-1"));
    Object.defineProperty(video, "readyState", { configurable: true, value: 3 });
    fireEvent.canPlay(video);
    expect(play).not.toHaveBeenCalled();
  });

  it("does not report a startup timeout while HLS is intentionally paused", () => {
    vi.useFakeTimers();
    try {
      const onPlanFailure = vi.fn();
      const hlsPlan = fixturePlanV3({
        delivery: "server_remux_hls",
        stream: {
          url: "/stream/session-1/master.m3u8",
          protocol: "hls",
          headers: {},
          header_refresh: "none",
        },
      });
      const { container } = renderPlayer({
        plan: hlsPlan,
        shouldAutoPlay: false,
        onPlanFailure,
      });
      const video = container.querySelector("video");
      if (!video) throw new Error("expected video element");

      Object.defineProperty(video, "readyState", { configurable: true, value: 3 });
      fireEvent.canPlay(video);
      act(() => vi.advanceTimersByTime(STARTUP_TIMEOUT_MS));

      expect(HTMLMediaElement.prototype.play).not.toHaveBeenCalled();
      expect(onPlanFailure).not.toHaveBeenCalled();
    } finally {
      vi.useRealTimers();
    }
  });

  // A fragment that answers 200 and is fetched again without buffering is the
  // transport discarding bytes, and the load-failure ladder never sees it. One
  // production plan refetched `seg_00000.ts` 199 times while the start showed no
  // frame, so those reloads have to spend the same startup budget.
  it("spends the startup segment budget on a fragment that reloads without buffering", async () => {
    hlsJS.supported = true;
    try {
      const onPlanFailure = vi.fn();
      const hlsPlan = fixturePlanV3({
        delivery: "server_transcode_hls",
        stream: {
          url: "/playback/transcode/session-1/master.m3u8",
          protocol: "hls",
          headers: {},
          header_refresh: "none",
        },
        effective_recipe: { video_codec: "h264", audio_codec: "aac" },
      });
      renderPlayer({ plan: hlsPlan, onPlanFailure });
      await waitFor(() => expect(hlsJS.latest).not.toBeNull());
      const hls = hlsJS.latest;
      if (!hls) throw new Error("expected an hls.js instance");
      const frag = {
        type: "main",
        sn: 0,
        url: "/playback/transcode/session-1/segment/seg_00000.ts",
        stats: { loaded: 1_103_936, loading: { first: 1, end: 2 } },
      };

      // Every response is a complete 200 segment; only the buffer never grows.
      for (let attempt = 0; attempt < 40 && onPlanFailure.mock.calls.length === 0; attempt += 1) {
        act(() => hls.emit("fragLoaded", { frag }));
      }

      expect(onPlanFailure).toHaveBeenCalledOnce();
      expect(onPlanFailure.mock.calls[0]?.[0]).toMatchObject({ classification: "network_error" });
    } finally {
      hlsJS.supported = false;
    }
  });

  // A transport whose media begins after the playhead has no data at the
  // requested position. The element stays at HAVE_METADATA, so the readiness
  // gate never starts it and hls.js refetches fragments that cannot land at 0.
  // A source whose audio starts before its first video frame produces exactly
  // that after the remux, so the player has to move onto the media it has.
  it("starts from the first buffered media when the transport begins after the playhead", async () => {
    hlsJS.supported = true;
    try {
      const hlsPlan = fixturePlanV3({
        delivery: "server_transcode_hls",
        stream: {
          url: "/playback/transcode/session-1/master.m3u8",
          protocol: "hls",
          headers: {},
          header_refresh: "none",
        },
      });
      const { container } = renderPlayer({ plan: hlsPlan });
      await waitFor(() => expect(hlsJS.latest).not.toBeNull());
      const hls = hlsJS.latest;
      if (!hls) throw new Error("expected an hls.js instance");
      const video = container.querySelector("video");
      if (!video) throw new Error("expected video element");
      Object.defineProperty(video, "buffered", {
        configurable: true,
        value: { length: 1, start: () => 2.85, end: () => 10.75 },
      });

      act(() => hls.emit("bufferAppended", { parent: "main" }));

      expect(video.currentTime).toBeCloseTo(2.85);
    } finally {
      hlsJS.supported = false;
    }
  });

  // The startup deadline is the session's contract: a start that never showed a
  // frame must end the route ladder rather than replan again. Under
  // quality:auto the ladder used to adopt a fresh transport every 60 s and only
  // answered "No playable version found" at 186 s.
  it("surfaces the retryable error at the startup deadline instead of replanning", async () => {
    vi.useFakeTimers();
    try {
      const onPlanFailure = vi.fn();
      const onRestartPlayback = vi.fn();
      const { container } = renderPlayer({ onPlanFailure, onRestartPlayback });
      await act(async () => vi.advanceTimersByTimeAsync(0));
      const video = container.querySelector("video");
      if (!video) throw new Error("expected video element");
      expect(video.src).toContain("/api/v1/stream/session-1");

      act(() => vi.advanceTimersByTime(STARTUP_TIMEOUT_MS));
      expect(onPlanFailure).not.toHaveBeenCalled();
      expect(screen.getByText("Playback failed. Please try again.")).toBeInTheDocument();
      expect(screen.getByRole("button", { name: "Try again" })).toBeInTheDocument();
    } finally {
      vi.useRealTimers();
    }
  });

  it("surfaces a refused replan only for the transport-dead plan revision", async () => {
    const onPlanFailure = vi.fn();
    const { container, rerenderPlayer } = renderPlayer({ onPlanFailure });
    const video = container.querySelector("video");
    if (!video) throw new Error("expected video element");

    setMediaError(video, "decoder failed");
    fireEvent.error(video);
    expect(onPlanFailure).toHaveBeenCalledOnce();

    rerenderPlayer({ replanError: "Recovery was refused." });
    expect(await screen.findByText("Recovery was refused.")).toBeInTheDocument();

    const nextPlan = fixturePlanV3({
      ...directPlan,
      plan_id: "plan:2222222222222222",
      plan_attempt_key: "v3:2222222222222222",
    });
    rerenderPlayer({ plan: nextPlan, planRevision: 2, replanError: null });
    await waitFor(() =>
      expect(screen.queryByText("Recovery was refused.")).not.toBeInTheDocument(),
    );

    rerenderPlayer({ plan: nextPlan, planRevision: 2, replanError: "Unrelated replan error." });
    await act(async () => Promise.resolve());
    expect(screen.queryByText("Unrelated replan error.")).not.toBeInTheDocument();
  });

  it("re-arms the plan failure guard after a transient recovery request failure", async () => {
    const onPlanFailure = vi.fn();
    const { container, rerenderPlayer } = renderPlayer({ onPlanFailure });
    const video = container.querySelector("video");
    if (!video) throw new Error("expected video element");

    setMediaError(video, "decoder failed");
    fireEvent.error(video);
    expect(onPlanFailure).toHaveBeenCalledOnce();

    rerenderPlayer({ replanError: "Temporary recovery failure." });
    await screen.findByText("Temporary recovery failure.");

    fireEvent.error(video);
    expect(onPlanFailure).toHaveBeenCalledTimes(2);
  });

  it("replans off a plan the server invalidated", async () => {
    const onPlanInvalidated = vi.fn().mockResolvedValue(true);
    renderPlayer({ onPlanInvalidated });
    const onCommand = realtimeOptions.current?.onCommand;
    if (!onCommand) throw new Error("expected the realtime command handler");

    await act(async () => {
      await onCommand(planInvalidatedCommand());
    });

    expect(onPlanInvalidated).toHaveBeenCalledWith(directPlan.plan_id, "video_copy_unsafe", 0);
  });

  // A rejected result is the server's cue to stop the session, which is what
  // lets the client's own recovery mint a fresh attempt against the persisted
  // verdict. Swallowing the failure here would leave the copy route playing.
  it("rejects the invalidation command when no replacement plan is adopted", async () => {
    const onPlanInvalidated = vi.fn().mockResolvedValue(false);
    renderPlayer({ onPlanInvalidated });
    const onCommand = realtimeOptions.current?.onCommand;
    if (!onCommand) throw new Error("expected the realtime command handler");

    await expect(onCommand(planInvalidatedCommand())).rejects.toThrow(
      "plan_invalidation_replan_failed",
    );
  });

  it("rejects an invalidation command that names no plan", async () => {
    const onPlanInvalidated = vi.fn().mockResolvedValue(true);
    renderPlayer({ onPlanInvalidated });
    const onCommand = realtimeOptions.current?.onCommand;
    if (!onCommand) throw new Error("expected the realtime command handler");

    await expect(
      onCommand(planInvalidatedCommand({ reason: "video_copy_unsafe" })),
    ).rejects.toThrow("invalid_plan_invalidated_payload");
    expect(onPlanInvalidated).not.toHaveBeenCalled();
  });

  it("does not retry an auto-selected subtitle after its replan is refused", async () => {
    const onSubtitleTrackChange = vi.fn();
    const sidecarTrack: PlayerSubtitleInfo = {
      index: 2,
      media_file_id: 7,
      track_id: "file:7:subtitle:2",
      language: "en",
      codec: "srt",
      label: "English",
      source: "external",
      url: "/stream/session-1/subtitles/2.vtt",
    };
    const { rerenderPlayer } = renderPlayer({
      subtitleUrls: [sidecarTrack],
      subtitleMode: "always",
      preferredSubtitleLanguage: "en",
      onSubtitleTrackChange,
    });

    await waitFor(() => expect(onSubtitleTrackChange).toHaveBeenCalledOnce());
    expect(onSubtitleTrackChange).toHaveBeenCalledWith(2, 0, expect.objectContaining({ index: 2 }));

    rerenderPlayer({ replanError: "Silo could not apply the subtitle selection." });

    await waitFor(() => expect(controls.current?.activeSubtitleIndex).toBeNull());
    expect(onSubtitleTrackChange).toHaveBeenCalledOnce();

    const nextPlan = fixturePlanV3({
      ...directPlan,
      plan_id: "plan:next-session",
      plan_attempt_key: "v3:next-session",
      session_id: "session-2",
    });
    rerenderPlayer({ sessionId: "session-2", plan: nextPlan, replanError: null });

    await waitFor(() => expect(controls.current?.activeSubtitleIndex).toBe(2));
    expect(onSubtitleTrackChange).toHaveBeenCalledTimes(2);
    expect(onSubtitleTrackChange).toHaveBeenLastCalledWith(
      2,
      0,
      expect.objectContaining({ index: 2 }),
    );
  });

  // A sync request built from the player's stale "off" would turn the restored
  // subtitle off on the server, and the auto-selection would then turn it on again.
  it("adopts a subtitle a version change dropped and brought back without replanning", async () => {
    const onSubtitleTrackChange = vi.fn();
    const sidecarTrack: PlayerSubtitleInfo = {
      index: 0,
      media_file_id: 7,
      track_id: "file:7:subtitle:0",
      language: "en",
      codec: "srt",
      label: "English",
      source: "external",
      url: "/stream/session-1/subtitles/0.vtt",
    };
    const withSubtitle = (planId: string) =>
      fixturePlanV3({
        ...directPlan,
        plan_id: planId,
        selected_tracks: { ...directPlan.selected_tracks, subtitle: { id: "", index: 0 } },
      });
    const { rerenderPlayer } = renderPlayer({
      plan: withSubtitle("plan:2160p"),
      subtitleUrls: [sidecarTrack],
      subtitleMode: "always",
      preferredSubtitleLanguage: "en",
      onSubtitleTrackChange,
    });
    await waitFor(() => expect(controls.current?.activeSubtitleIndex).toBe(0));

    // A fallback version without subtitles, then back to the first.
    rerenderPlayer({
      plan: fixturePlanV3({ ...directPlan, plan_id: "plan:1080p" }),
      planRevision: 2,
      subtitleUrls: [],
    });
    await waitFor(() => expect(controls.current?.activeSubtitleIndex).toBeNull());
    rerenderPlayer({ plan: withSubtitle("plan:2160p-again"), planRevision: 3 });

    await waitFor(() => expect(controls.current?.activeSubtitleIndex).toBe(0));
    await act(async () => Promise.resolve());
    expect(onSubtitleTrackChange).not.toHaveBeenCalled();
  });
});

describe("VideoPlayer source timeline", () => {
  beforeEach(() => {
    realtimeOptions.current = null;
    controls.current = null;
    subtitleTimeline.textOffsetSeconds = null;
    subtitleTimeline.assOffsetSeconds = null;
    hlsJS.supported = false;
    hlsJS.constructed.mockClear();
    vi.spyOn(HTMLMediaElement.prototype, "play").mockResolvedValue(undefined);
    vi.spyOn(HTMLMediaElement.prototype, "pause").mockImplementation(() => {});
    vi.spyOn(HTMLMediaElement.prototype, "load").mockImplementation(() => {});
    vi.spyOn(HTMLMediaElement.prototype, "canPlayType").mockImplementation((mime) =>
      mime === "application/vnd.apple.mpegurl" ? "probably" : "",
    );
  });

  afterEach(() => {
    cleanup();
    vi.unstubAllGlobals();
    vi.restoreAllMocks();
  });

  describe("a seek made while a quality change is fetched", () => {
    // The plan starts the new stream where the quality change was asked for.
    const plan = fixturePlanV3({
      delivery: "server_remux_hls",
      stream: {
        url: "/playback/transcode/session-1/master.m3u8",
        protocol: "hls",
        headers: {},
        header_refresh: "none",
      },
      timeline: {
        source_start_seconds: 42,
        player_start_seconds: 7,
        stream_origin_seconds: 35,
        timeline_offset_seconds: 0,
        can_seek_anywhere: true,
        seek_restoration: "player_position",
      },
    });
    const { container, rerenderPlayer } = renderPlayer({ plan, initialPosition: 42 });
    const video = container.querySelector("video");
    if (!video) throw new Error("expected video element");
    await waitFor(() => expect(video.src).toContain("/api/v1/stream/session-1"));
    fireEvent.loadedMetadata(video);
    fireEvent.playing(video);

    // A quality change replans the session; the controls stay usable while the
    // new transport loads, and the viewer seeks before its metadata arrives.
    rerenderPlayer({ plan, planRevision: 2, streamUrl: "/api/v1/stream/session-1?revision=2" });
    await waitFor(() => expect(video.src).toContain("revision=2"));
    act(() => {
      controls.current!.onSeek(300);
    });
    fireEvent.loadedMetadata(video);

    expect(video.currentTime).toBe(300);
  });

  // A replan of a transcoded session anchors the replacement generation at the
  // live position and publishes that anchor as the transport's clock zero
  // (`stream_origin`/`timeline_offset`), with `player_start` the remainder past
  // it. A seek the viewer makes while that replan is still being fetched is not
  // part of the plan: the plan starts behind them. The stream that replaces the
  // seek's plan must start at the seek, or the target is lost and playback
  // restarts at the plan's origin.
  describe("a seek made while a replan is fetched", () => {
    // Source 94 at the clock zero: segment 47 of a 2 s playlist.
    const anchoredPlan = fixturePlanV3({
      delivery: "server_transcode_hls",
      stream: {
        url: "/playback/transcode/session-1/master.m3u8",
        protocol: "hls",
        headers: {},
        header_refresh: "none",
      },
      timeline: {
        source_start_seconds: 94,
        player_start_seconds: 0,
        stream_origin_seconds: 94,
        timeline_offset_seconds: 94,
        can_seek_anywhere: false,
        seek_restoration: "source_position",
      },
    });

    // A complete VOD playlist makes the whole runtime seekable even though only
    // the produced window is buffered; the client seeks it natively and the
    // segment layer produces (or restarts for) the target.
    const seekableWindow = (video: HTMLVideoElement, end: number) =>
      Object.defineProperty(video, "seekable", {
        configurable: true,
        value: { length: 1, start: () => 0, end: () => end },
      });

    async function seekDuringReplan(plan = anchoredPlan) {
      const rendered = renderPlayer({ plan });
      const video = rendered.container.querySelector("video");
      if (!video) throw new Error("expected video element");
      await waitFor(() =>
        expect(video.src !== "" || hlsJS.constructed.mock.calls.length > 0).toBe(true),
      );
      fireEvent.loadedMetadata(video);
      fireFrameTimeUpdate(video);
      fireEvent.playing(video);
      // The replan is in flight; the viewer seeks to 690 s of media while the
      // old generation still plays.
      rendered.rerenderPlayer({ plan, replanning: true });
      seekableWindow(video, 6900);
      act(() => {
        controls.current!.onSeek(690);
      });
      return { ...rendered, video };
    }

    // An original file whose metadata has not loaded: the seek waits for the
    // metadata handler instead of reaching the element.
    const originalPlan = fixturePlanV3({
      delivery: "original_http",
      stream: {
        url: "/playback/transcode/session-1/master.m3u8",
        protocol: "hls",
        headers: {},
        header_refresh: "none",
      },
      effective_recipe: {
        video_codec: "hevc",
        audio_codec: "eac3",
        dynamic_range: "dolby_vision",
      },
    );

    // A copy remux starts at the keyframe before where the change was asked for
    // and reaches nothing outside what it has produced.
    const remuxPlan = fixturePlanV3({
      ...plan,
      delivery: "server_remux_hls",
      timeline: {
        source_start_seconds: 42,
        stream_origin_seconds: 35,
        player_start_seconds: 7,
        timeline_offset_seconds: 0,
        can_seek_anywhere: false,
        seek_restoration: "source_position",
      },
    });
    const { container } = renderPlayer({ plan, initialPosition: 42 });
    const video = container.querySelector("video");
    if (!video) throw new Error("expected video element");

    await waitFor(() => expect(video.src).toContain("/api/v1/stream/session-1"));
    fireEvent.loadedMetadata(video);

    expect(video.currentTime).toBe(7);
    expect(hlsJS.constructed).not.toHaveBeenCalled();
  });

  it("uses hls.js for Dolby Vision in Chromium even when native HLS is advertised", async () => {
    hlsJS.supported = true;
    vi.stubGlobal("navigator", {
      ...navigator,
      userAgent:
        "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 Chrome/151.0.0.0 Safari/537.36",
    });
    const plan = fixturePlanV3({
      delivery: "server_remux_hls",
      stream: {
        url: "/playback/transcode/session-1/master.m3u8",
        protocol: "hls",
        headers: {},
        header_refresh: "none",
      },
      effective_recipe: {
        video_codec: "hevc",
        audio_codec: "aac",
        dynamic_range: "dolby_vision",
      },
    });

    it("starts the browser decoder that takes over the original at the seek", async () => {
      engineRoute.chosen = true;
      attachBrowserEngine.mockClear();
      const browserEngine = {
        containers: ["mkv"],
        videoCodecs: ["h264"],
        hdrVideoCodecs: [],
        audioCodecs: ["aac"],
        hdr: false,
      };
      try {
        const { rerenderPlayer } = await seekDuringReplan({ browserEngine });
        rerenderPlayer({
          plan: originalPlan,
          replanning: false,
          planRevision: 2,
          streamUrl: "/api/v1/stream/session-1?revision=2",
        });

        await waitFor(() => expect(attachBrowserEngine).toHaveBeenCalledOnce());
        expect(attachBrowserEngine.mock.calls[0]![0].source.startSeconds).toBe(30);
      } finally {
        engineRoute.chosen = false;
      }
    });
  });
});

describe("VideoPlayer lost connection", () => {
  beforeEach(() => {
    realtimeOptions.current = null;
    controls.current = null;
    hlsJS.supported = false;
    hlsJS.constructed.mockClear();
    hlsJS.startLoad.mockClear();
    hlsJS.stopLoad.mockClear();
    hlsJS.loadSource.mockClear();
    hlsJS.latest = null;
    vi.spyOn(HTMLMediaElement.prototype, "play").mockResolvedValue(undefined);
    vi.spyOn(HTMLMediaElement.prototype, "pause").mockImplementation(() => {});
    vi.spyOn(HTMLMediaElement.prototype, "load").mockImplementation(() => {});
  });

  afterEach(() => {
    cleanup();
    vi.unstubAllGlobals();
    vi.restoreAllMocks();
  });

  it("follows playback when hls.js skips a gap at the requested seek", async () => {
    hlsJS.supported = true;
    vi.spyOn(HTMLMediaElement.prototype, "canPlayType").mockReturnValue("");
    const plan = fixturePlanV3({
      timeline: { ...fixturePlanV3().timeline, timeline_offset_seconds: 100 },
    });
    const { container } = renderPlayer({ plan });
    await waitFor(() => expect(hlsJS.latest).not.toBeNull());
    const video = container.querySelector("video")!;
    markReady(video);
    const skipHole = (start: number, end: number, len: number, nextStart: number) => {
      video.currentTime = nextStart + 0.1;
      hlsJS.latest!.emit("error", {
        type: "mediaError",
        details: "bufferSeekOverHole",
        fatal: false,
        bufferInfo: { start, end, len, nextStart },
      });
      fireEvent.seeked(video);
    };

    act(() => controls.current!.onSeek(112));
    act(() => skipHole(4, 4, 0, 6));
    expect(controls.current!.currentTime).toBe(112);

    act(() => skipHole(12, 12, 0, 14));
    expect(controls.current!.currentTime).toBeCloseTo(114.1);

    // The next seek lands just inside a buffered range. The gap skip
    // and seeked event can both arrive before the next render.
    act(() => {
      controls.current!.onSeek(112.18);
      skipHole(0, 12.2, 0.02, 14);
    });
    video.currentTime = 20;
    fireFrameTimeUpdate(video);
    expect(controls.current!.currentTime).toBe(120);
    act(() => controls.current!.onSkip!.back());
    expect(video.currentTime).toBe(10);
  });

  it("loads the manifest again after a fatal manifest error, then reports the route failed", async () => {
    hlsJS.supported = true;
    vi.spyOn(HTMLMediaElement.prototype, "canPlayType").mockReturnValue("");
    const onPlanFailure = vi.fn();
    const url = "/playback/transcode/session-1/master.m3u8";
    const plan = fixturePlanV3({
      stream: { url, protocol: "hls", headers: {}, header_refresh: "none" },
    });
    renderPlayer({ plan, onPlanFailure });
    await waitFor(() => expect(hlsJS.latest).not.toBeNull());
    expect(hlsJS.loadSource).toHaveBeenCalledOnce();

    // hls.js does not request a failed manifest again on startLoad(), so the
    // recovery has to load the source again for the second failure to come.
    const fatalManifestError = { fatal: true, type: "networkError", details: "manifestLoadError" };
    vi.spyOn(Date, "now").mockReturnValue(10_000);
    act(() => hlsJS.latest?.emit("error", fatalManifestError));
    await waitFor(() => expect(hlsJS.loadSource).toHaveBeenCalledTimes(2), { timeout: 3_000 });
    expect(hlsJS.loadSource.mock.calls[1]).toEqual(hlsJS.loadSource.mock.calls[0]);
    expect(hlsJS.startLoad).not.toHaveBeenCalled();
    expect(onPlanFailure).not.toHaveBeenCalled();

    // The reload's own failure is a second failure of the manifest, so the
    // startup guard has nothing left and the route is reported.
    vi.spyOn(Date, "now").mockReturnValue(20_000);
    act(() => hlsJS.latest?.emit("error", fatalManifestError));
    expect(onPlanFailure).toHaveBeenCalledOnce();
    expect(onPlanFailure.mock.calls[0]?.[0]).toMatchObject({ classification: "startup_timeout" });
  });
  /** The element's playhead, readiness, and one buffered range from 0. */
  function setElementBuffer(
    video: HTMLVideoElement,
    {
      currentTime,
      bufferedEnd,
      readyState,
    }: { currentTime: number; bufferedEnd: number; readyState: number },
  ) {
    Object.defineProperty(video, "currentTime", {
      configurable: true,
      writable: true,
      value: currentTime,
    });
    Object.defineProperty(video, "readyState", { configurable: true, value: readyState });
    Object.defineProperty(video, "buffered", {
      configurable: true,
      value: { length: 1, start: () => 0, end: () => bufferedEnd } as unknown as TimeRanges,
    });
  }

  it("gives a replacement HLS transport that never played its startup recovery", async () => {
    hlsJS.supported = true;
    vi.spyOn(HTMLMediaElement.prototype, "canPlayType").mockReturnValue("");
    const onConnectionLost = vi.fn();
    const onPlanFailure = vi.fn();
    // Direct play has been running; a quality change moves it to a transcode
    // on a node this browser cannot reach.
    const { container, rerenderPlayer } = renderPlayer({ onConnectionLost, onPlanFailure });
    const video = container.querySelector("video");
    if (!video) throw new Error("expected video element");
    fireFrameTimeUpdate(video);

    const hlsPlan = fixturePlanV3({
      plan_id: "plan:2222222222222222",
      plan_attempt_key: "v3:2222222222222222",
      stream: {
        url: "/playback/transcode/session-1/master.m3u8",
        protocol: "hls",
        headers: {},
        header_refresh: "none",
      },
    });
    rerenderPlayer({ plan: hlsPlan, planRevision: 2 });
    await waitFor(() => expect(hlsJS.latest).not.toBeNull());

    setElementBuffer(video, { currentTime: 10, bufferedEnd: 70, readyState: readyStateAtError });
    act(() =>
      hlsJS.latest?.emit("error", { fatal: true, type: "networkError", details: "fragLoadError" }),
    );
    return { video, rerenderPlayer };
  }

  it("plays out what hls.js buffered before handing the loss to the reconnect", async () => {
    const onConnectionLost = vi.fn();
    const { video } = await drainingHlsStream({ onConnectionLost });
    vi.useFakeTimers({ toFake: ["setTimeout", "clearTimeout"] });
    expect(onConnectionLost).not.toHaveBeenCalled();

    // A stall with media still ahead, such as a seek inside the buffer, that
    // plays on again.
    setElementBuffer(video, {
      currentTime: 40,
      bufferedEnd: 70,
      readyState: HTMLMediaElement.HAVE_METADATA,
    });
    fireEvent.waiting(video);
    await act(async () => {
      await vi.advanceTimersByTimeAsync(1_000);
    });
    setElementBuffer(video, {
      currentTime: 41,
      bufferedEnd: 70,
      readyState: HTMLMediaElement.HAVE_ENOUGH_DATA,
    });
    await act(async () => {
      await vi.advanceTimersByTimeAsync(2_000);
    });
    expect(onConnectionLost).not.toHaveBeenCalled();

    // The buffer runs out.
    setElementBuffer(video, {
      currentTime: 70,
      bufferedEnd: 70,
      readyState: HTMLMediaElement.HAVE_CURRENT_DATA,
    });
    fireEvent.waiting(video);
    await act(async () => {
      await vi.advanceTimersByTimeAsync(2_000);
    });
    expect(onConnectionLost).toHaveBeenCalledExactlyOnceWith(70, true);
  });

  it("reconnects at an unbuffered seek target inside the window of a draining HLS stream", async () => {
    const onConnectionLost = vi.fn();
    const onReanchorSeek = vi.fn();
    const onSeek = vi.fn();
    const { video } = await drainingHlsStream({ onConnectionLost, onReanchorSeek, onSeek });
    Object.defineProperty(video, "paused", { configurable: true, value: true });
    fireEvent.pause(video);
    expect(onConnectionLost).not.toHaveBeenCalled();

    act(() => controls.current?.onSeek(1_200));

    expect(onReanchorSeek).not.toHaveBeenCalled();
    // A change queued behind the replan in flight resumes at the target too.
    expect(onSeek).toHaveBeenCalledExactlyOnceWith(1_200);
    expect(onConnectionLost).toHaveBeenCalledExactlyOnceWith(1_200, false);
  });

  it.each([
    { reanchored: false, reconnectsAt: [1_200, true] },
    { reanchored: true, reconnectsAt: null },
  ])(
    "reanchors a draining HLS stream's seek outside the window first (reanchored: $reanchored)",
    async ({ reanchored, reconnectsAt }) => {
      const onConnectionLost = vi.fn();
      const onReanchorSeek = vi.fn(() => Promise.resolve(reanchored));
      await drainingHlsStream({ onConnectionLost, onReanchorSeek }, false);

      await act(async () => {
        await controls.current?.onSeek(1_200);
      });

      expect(onReanchorSeek).toHaveBeenCalledExactlyOnceWith(1_200);
      if (reconnectsAt) expect(onConnectionLost).toHaveBeenCalledExactlyOnceWith(...reconnectsAt);
      else expect(onConnectionLost).not.toHaveBeenCalled();
    },
  );
});

describe("VideoPlayer blocked autoplay", () => {
  beforeEach(() => {
    hlsJS.supported = false;
    hlsJS.latest = null;
    vi.spyOn(HTMLMediaElement.prototype, "play").mockResolvedValue(undefined);
    vi.spyOn(HTMLMediaElement.prototype, "pause").mockImplementation(() => {});
    vi.spyOn(HTMLMediaElement.prototype, "load").mockImplementation(() => {});
    Object.defineProperty(navigator, "userActivation", {
      configurable: true,
      value: { hasBeenActive: false },
    });
  });

  afterEach(() => {
    cleanup();
    Reflect.deleteProperty(navigator, "userActivation");
    vi.restoreAllMocks();
  });

  function bufferedAhead(video: HTMLVideoElement, seconds: number) {
    Object.defineProperty(video, "buffered", {
      configurable: true,
      value: { length: 1, start: () => 0, end: () => seconds },
    });
  }

  it("offers a tap to play when the browser refuses the start", async () => {
    const play = vi.mocked(HTMLMediaElement.prototype.play);
    play.mockRejectedValueOnce(new DOMException("Autoplay blocked", "NotAllowedError"));
    const { container } = renderPlayer();
    const video = container.querySelector("video");
    if (!video) throw new Error("expected video element");
    await waitFor(() => expect(video.src).toContain("/api/v1/stream/session-1"));

    Object.defineProperty(video, "readyState", {
      configurable: true,
      value: HTMLMediaElement.HAVE_FUTURE_DATA,
    });
    bufferedAhead(video, 121);
    await act(async () => fireEvent.canPlay(video));

    expect(play).toHaveBeenCalledOnce();
    const tapToPlay = screen.getByRole("button", { name: "Tap to play" });
    // The loading cover is gone: the player waits for the viewer, not data.
    expect(screen.queryByRole("status", { name: "Loading video" })).not.toBeInTheDocument();

    play.mockResolvedValue(undefined);
    await act(async () => fireEvent.click(tapToPlay));

    expect(play).toHaveBeenCalledTimes(2);
    expect(screen.queryByRole("button", { name: "Tap to play" })).not.toBeInTheDocument();
  });

  it("offers a tap when a ready player never ran autoplay at all", async () => {
    // The measured dead end: readyState 4 with 121 s buffered, no gesture in
    // the page's history, and nothing ever called play().
    const play = vi.mocked(HTMLMediaElement.prototype.play);
    const { container } = renderPlayer();
    const video = container.querySelector("video");
    if (!video) throw new Error("expected video element");
    await waitFor(() => expect(video.src).toContain("/api/v1/stream/session-1"));

    Object.defineProperty(video, "readyState", {
      configurable: true,
      value: HTMLMediaElement.HAVE_ENOUGH_DATA,
    });
    bufferedAhead(video, 121);
    await act(async () => fireEvent.progress(video));

    expect(play).not.toHaveBeenCalled();
    expect(screen.getByRole("button", { name: "Tap to play" })).toBeInTheDocument();
    expect(screen.queryByRole("status", { name: "Loading video" })).not.toBeInTheDocument();

    await act(async () => fireEvent.click(screen.getByRole("button", { name: "Tap to play" })));
    expect(play).toHaveBeenCalledOnce();
  });
});

describe("VideoPlayer when the server ended the session", () => {
  it("leaves the player and says why instead of showing a lost connection", async () => {
    toastInfo.mockClear();
    const onExit = vi.fn();
    renderPlayer({ onExit, connectionStatus: "ended" });
    await waitFor(() => expect(onExit).toHaveBeenCalledTimes(1), { timeout: 3_000 });
    expect(toastInfo).toHaveBeenCalledWith("An administrator ended this playback session.");
    expect(screen.queryByText("Retry")).toBeNull();
  });
});

// The host defers what follows an episode until the viewer's Next Up choice
// resolves. A seek back into the file during that wait ends the episode there,
// so the player reports the end as no longer current and holds a refused one.
describe("VideoPlayer episode end during a seek", () => {
  afterEach(() => {
    cleanup();
    hlsJS.supported = false;
    hlsJS.latest = null;
    vi.restoreAllMocks();
  });

  it.each(["accepted", "refused", "queued"])(
    "suspends episode end during a seek (%s)",
    async (outcome) => {
      hlsJS.supported = true;
      vi.spyOn(HTMLMediaElement.prototype, "canPlayType").mockReturnValue("");
      const onEnded = vi.fn();
      const onPlaybackStateChange = vi.fn();
      let finishSeek!: (ok: boolean) => void;
      const onReanchorSeek = vi.fn(
        () =>
          new Promise<boolean>((resolve) => {
            finishSeek = resolve;
          }),
      );
      const { container, rerenderPlayer } = renderPlayer({
        plan: fixturePlanV3({
          stream: { ...directPlan.stream, protocol: "hls", url: "/stream/master.m3u8" },
          timeline: { ...directPlan.timeline, can_seek_anywhere: false },
        }),
        replanning: outcome === "queued",
        onReanchorSeek,
        onPlaybackStateChange,
        onEnded,
      });
      const video = container.querySelector("video")!;
      await waitFor(() => expect(hlsJS.latest).not.toBeNull());
      const original = hlsJS.latest!;
      act(() => original.emit("mediaEnded", { stalled: true }));
      expect(onPlaybackStateChange).toHaveBeenLastCalledWith(
        expect.objectContaining({ ended: true }),
      );

      act(() => {
        controls.current?.onSeek(30);
      });
      expect(onReanchorSeek).toHaveBeenCalledWith(30, expect.anything());
      expect(onPlaybackStateChange).toHaveBeenLastCalledWith(
        expect.objectContaining({ ended: false }),
      );
      fireEvent.ended(video);
      expect(onEnded).toHaveBeenCalledOnce();
      await act(async () => finishSeek(outcome === "accepted"));
      if (outcome !== "refused") {
        // Acceptance can precede the transport switch. The old stream can
        // still report its end through HLS or the element in that gap.
        fireEvent.ended(video);
        expect(onEnded).toHaveBeenCalledOnce();
        rerenderPlayer({ replanning: false, planRevision: 2 });
        await waitFor(() => expect(hlsJS.latest).not.toBe(original));
        expect(onEnded).toHaveBeenCalledOnce();
        fireEvent.ended(video);
        expect(onEnded).toHaveBeenCalledTimes(2);
        act(() => hlsJS.latest?.emit("mediaEnded", { stalled: true }));
      }
      expect(onEnded).toHaveBeenCalledTimes(2);
      expect(onPlaybackStateChange).toHaveBeenLastCalledWith(
        expect.objectContaining({ ended: true }),
      );
    },
  );
});

describe("VideoPlayer buffering pill", () => {
  beforeEach(() => {
    vi.useFakeTimers();
    vi.spyOn(HTMLMediaElement.prototype, "play").mockResolvedValue(undefined);
    vi.spyOn(HTMLMediaElement.prototype, "pause").mockImplementation(() => {});
    vi.spyOn(HTMLMediaElement.prototype, "load").mockImplementation(() => {});
  });

  afterEach(() => {
    cleanup();
    vi.useRealTimers();
    vi.restoreAllMocks();
  });

  it("waits behind a segment skip and shows once it ends", async () => {
    const { video } = askPlayer({ recap: { start: 25, end: 60 } });
    video.currentTime = 30;
    fireFrameTimeUpdate(video);
    await act(async () => Promise.resolve());
    expect(screen.getByRole("button", { name: "Skip Recap" })).toBeInTheDocument();

    // A long stall during the recap: the prompt waits behind its skip.
    fireEvent.waiting(video);
    act(() => vi.advanceTimersByTime(7_000));
    expect(screen.queryByRole("button", { name: "Lower quality" })).toBeNull();

    video.currentTime = 61;
    fireFrameTimeUpdate(video);
    await act(async () => Promise.resolve());
    act(() => vi.advanceTimersByTime(200));
    expect(screen.queryByRole("button", { name: "Skip Recap" })).toBeNull();
    expect(screen.getByRole("button", { name: "Lower quality" })).toBeInTheDocument();
    expect(screen.getByRole("button", { name: "Keep quality" })).toBeInTheDocument();
  });

  it("keeps a prompt's timer while the player is minimized", async () => {
    const { video, rerenderPlayer } = askPlayer();
    fireEvent.waiting(video);
    act(() => vi.advanceTimersByTime(7_000));
    expect(screen.getByRole("button", { name: "Lower quality" })).toBeInTheDocument();

    // Minimized past the 15-second timer, the prompt waits instead of expiring.
    rerenderPlayer({ displayMode: "detached" });
    act(() => vi.advanceTimersByTime(20_000));
    rerenderPlayer({ displayMode: "foreground" });
    act(() => vi.advanceTimersByTime(200));
    expect(screen.getByRole("button", { name: "Lower quality" })).toBeInTheDocument();
    act(() => vi.advanceTimersByTime(15_000));
    expect(screen.queryByRole("button", { name: "Lower quality" })).toBeNull();
  });

  function askPlayer(overrides: Partial<Parameters<typeof VideoPlayer>[0]> = {}) {
    const rendered = renderPlayer({
      bufferingMode: "ask",
      qualityPreference: "auto",
      plan: fixturePlanV3({
        ...directPlan,
        available_qualities: [
          { label: "original", preserves_source: true, bitrate_kbps: 20_000 },
          { label: "1080p-high", preserves_source: false, height: 1080, bitrate_kbps: 10_000 },
        ],
        source: { ...directPlan.source, bitrate_kbps: 20_000 },
      }),
      ...overrides,
    });
    const video = rendered.container.querySelector("video");
    if (!video) throw new Error("expected video element");
    fireEvent.loadedMetadata(video);
    markPlaying(video);
    fireEvent.playing(video);
    act(() => vi.advanceTimersByTime(20_000));
    return { ...rendered, video };
  }

  function setVisibility(state: "visible" | "hidden") {
    Object.defineProperty(document, "visibilityState", { value: state, configurable: true });
    act(() => {
      document.dispatchEvent(new Event("visibilitychange"));
    });
  }

  it("keeps a prompt's timer while the tab is hidden", () => {
    const { video } = askPlayer();
    fireEvent.waiting(video);
    act(() => vi.advanceTimersByTime(7_000));
    expect(screen.getByRole("button", { name: "Lower quality" })).toBeInTheDocument();
    try {
      setVisibility("hidden");
      act(() => vi.advanceTimersByTime(20_000));
      setVisibility("visible");
      act(() => vi.advanceTimersByTime(200));
      expect(screen.getByRole("button", { name: "Lower quality" })).toBeInTheDocument();
    } finally {
      setVisibility("visible");
    }
  });

  it("leaves Back to the reconnect overlay that covers the pill", () => {
    const rendered = askPlayer();
    fireEvent.waiting(rendered.video);
    act(() => vi.advanceTimersByTime(7_000));
    expect(screen.getByRole("button", { name: "Lower quality" })).toBeInTheDocument();
    rendered.rerenderPlayer({ connectionStatus: "reconnecting" });
    fireEvent.keyDown(document, { key: "Escape" });
    rendered.rerenderPlayer({ connectionStatus: "connected" });
    // Back did not answer the prompt as Keep quality.
    expect(screen.getByRole("button", { name: "Lower quality" })).toBeInTheDocument();
  });

  it("leaves Enter on a focused Keep quality to its own click", () => {
    const onQualitySelect = vi.fn();
    const { video } = askPlayer({ onQualitySelect });
    fireEvent.waiting(video);
    act(() => vi.advanceTimersByTime(7_000));
    const keep = screen.getByRole("button", { name: "Keep quality" });
    keep.focus();
    expect(fireEvent.keyDown(keep, { key: "Enter" })).toBe(true);
    expect(screen.getByRole("button", { name: "Lower quality" })).toBeInTheDocument();
    fireEvent.click(keep);
    expect(screen.queryByRole("button", { name: "Lower quality" })).toBeNull();
    expect(onQualitySelect).not.toHaveBeenCalled();
  });

  /** Picks a quality from the menu; returns what the session tells of it. */
  function pickQuality(onQualitySelect: ReturnType<typeof vi.fn>, id: string) {
    const qualityControls = controls.current as unknown as {
      onQualitySelect: (id: string) => void;
    };
    act(() => qualityControls.onQualitySelect(id));
    const onAdopt = onQualitySelect.mock.calls.at(-1)?.[3] as
      | ((planRevision?: number) => void)
      | undefined;
    return (planRevision?: number) => act(() => onAdopt?.(planRevision));
  }

  // D12: the pill goes as the viewer picks another quality.
  it("ignores a pick of the quality already playing, and hides the pill when another is picked", () => {
    const onQualitySelect = vi.fn();
    const { video } = askPlayer({ onQualitySelect });
    fireEvent.waiting(video);
    act(() => vi.advanceTimersByTime(7_000));
    expect(screen.getByRole("button", { name: "Lower quality" })).toBeInTheDocument();
    pickQuality(onQualitySelect, "auto");
    expect(onQualitySelect).not.toHaveBeenCalled();
    expect(screen.getByRole("button", { name: "Lower quality" })).toBeInTheDocument();
    pickQuality(onQualitySelect, "1080p-high");
    expect(onQualitySelect).toHaveBeenCalledWith(
      "1080p-high",
      expect.any(Number),
      undefined,
      expect.any(Function),
    );
    expect(screen.queryByRole("button", { name: "Lower quality" })).toBeNull();
  });

  // D12/D16: a version switch counts like a quality pick.
  it("hides the pill when the viewer switches version, and keeps the answer if the switch adopts nothing", () => {
    const onSwitchVersion = vi.fn();
    const { video } = askPlayer({ onSwitchVersion });
    fireEvent.waiting(video);
    act(() => vi.advanceTimersByTime(7_000));
    fireEvent.click(screen.getByRole("button", { name: "Keep quality" }));
    fireEvent.playing(video);
    act(() => vi.advanceTimersByTime(20_000));
    fireEvent.waiting(video);
    act(() => vi.advanceTimersByTime(7_000));
    expect(screen.queryByRole("button", { name: "Lower quality" })).toBeNull();
    const switchControls = controls.current as unknown as {
      onSwitchVersion: (fileId: number) => void;
    };
    act(() => switchControls.onSwitchVersion(99));
    const onAdopt = onSwitchVersion.mock.calls.at(-1)?.[2] as (planRevision?: number) => void;
    act(() => onAdopt(undefined));

    // Still answered: the next long stall asks nothing.
    fireEvent.playing(video);
    act(() => vi.advanceTimersByTime(20_000));
    fireEvent.waiting(video);
    act(() => vi.advanceTimersByTime(7_000));
    expect(screen.queryByRole("button", { name: "Lower quality" })).toBeNull();
  });

  it("keeps a newer pick pending when the pick it replaced is refused", () => {
    const onQualitySelect = vi.fn();
    const { video } = askPlayer({ onQualitySelect });
    fireEvent.waiting(video);
    act(() => vi.advanceTimersByTime(7_000));
    const refuseFirst = pickQuality(onQualitySelect, "1080p-high");
    const refuseSecond = pickQuality(onQualitySelect, "original");
    // The first pick, replaced, settles as refused: the second still holds.
    refuseFirst(undefined);
    act(() => vi.advanceTimersByTime(1_000));
    expect(screen.queryByRole("button", { name: "Lower quality" })).toBeNull();
    // Once the second is refused too, the long stall in progress asks at once.
    refuseSecond(undefined);
    expect(screen.getByRole("button", { name: "Lower quality" })).toBeInTheDocument();
  });

  it("keeps the step-down estimate when the session refuses a quality pick", () => {
    const onQualitySelect = vi.fn();
    const onKeptEstimate = vi.fn();
    const { video } = askPlayer({ onQualitySelect, onKeptEstimate });
    fireEvent.waiting(video);
    act(() => vi.advanceTimersByTime(7_000));
    fireEvent.click(screen.getByRole("button", { name: "Lower quality" }));
    expect(onKeptEstimate).toHaveBeenLastCalledWith(expect.any(Number));
    const reports = onKeptEstimate.mock.calls.length;

    pickQuality(onQualitySelect, "1080p-high")(undefined);
    expect(onKeptEstimate).toHaveBeenCalledTimes(reports);
  });

  it("starts over when the cap its replans send changes", () => {
    const rendered = askPlayer({ bandwidthCapKbps: null });
    fireEvent.waiting(rendered.video);
    act(() => vi.advanceTimersByTime(7_000));
    expect(screen.getByRole("button", { name: "Lower quality" })).toBeInTheDocument();
    // The link turned metered, and the cellular cap applies from now on.
    rendered.rerenderPlayer({ bandwidthCapKbps: 4_000 });
    act(() => vi.advanceTimersByTime(200));
    expect(screen.queryByRole("button", { name: "Lower quality" })).toBeNull();
  });

  it("treats a wait with no data arriving as an outage until data comes back", () => {
    const { video } = askPlayer();
    // Too little ahead of the playhead to be the renderer's wait.
    let end = 0.2;
    Object.defineProperty(video, "buffered", {
      configurable: true,
      get: () => ({ length: 1, start: () => 0, end: () => end }),
    });
    // The browser received nothing for its idle time.
    fireEvent(video, new Event("stalled"));
    fireEvent.waiting(video);
    act(() => vi.advanceTimersByTime(4_000));
    // The browser decoder's once-a-second progress brings no data, so the
    // outage goes on: no stall is timed from here.
    fireEvent(video, new Event("progress"));
    act(() => vi.advanceTimersByTime(6_200));
    expect(screen.queryByRole("button", { name: "Lower quality" })).toBeNull();
    // Data arrives again but too slowly: from now it is a stall.
    end = 0.4;
    fireEvent(video, new Event("progress"));
    act(() => vi.advanceTimersByTime(6_200));
    expect(screen.getByRole("button", { name: "Lower quality" })).toBeInTheDocument();
  });

  it("keeps an offline outage going after the device is back online until data arrives", () => {
    const { video } = askPlayer();
    let end = 0.2;
    Object.defineProperty(video, "buffered", {
      configurable: true,
      get: () => ({ length: 1, start: () => 0, end: () => end }),
    });
    let online = false;
    vi.spyOn(navigator, "onLine", "get").mockImplementation(() => online);
    act(() => {
      window.dispatchEvent(new Event("offline"));
    });
    fireEvent.waiting(video);
    // Offline for longer than a failure's outage window.
    act(() => vi.advanceTimersByTime(20_000));
    // The network is back, but no media data has arrived yet.
    online = true;
    act(() => {
      window.dispatchEvent(new Event("online"));
    });
    act(() => vi.advanceTimersByTime(6_200));
    expect(screen.queryByRole("button", { name: "Lower quality" })).toBeNull();
    end = 0.4;
    fireEvent(video, new Event("progress"));
    act(() => vi.advanceTimersByTime(6_200));
    expect(screen.getByRole("button", { name: "Lower quality" })).toBeInTheDocument();
  });

  it("shows the buffering notice for five seconds", async () => {
    const { video } = askPlayer({
      bufferingMode: "always",
      plan: fixturePlanV3({
        ...directPlan,
        available_qualities: [{ label: "original", preserves_source: true, bitrate_kbps: 20_000 }],
        source: { ...directPlan.source, bitrate_kbps: 20_000 },
      }),
    });
    fireEvent.waiting(video);
    act(() => vi.advanceTimersByTime(6_100));
    expect(screen.getByText("Can't lower quality for this video")).toBeInTheDocument();
    act(() => vi.advanceTimersByTime(4_800));
    expect(screen.getByText("Can't lower quality for this video")).toBeInTheDocument();
    act(() => vi.advanceTimersByTime(300));
    expect(screen.queryByText("Can't lower quality for this video")).toBeNull();
  });
});

describe("VideoPlayer hls.js request timeouts", () => {
  beforeEach(() => {
    vi.useFakeTimers();
    vi.spyOn(HTMLMediaElement.prototype, "play").mockResolvedValue(undefined);
    vi.spyOn(HTMLMediaElement.prototype, "pause").mockImplementation(() => {});
    vi.spyOn(HTMLMediaElement.prototype, "load").mockImplementation(() => {});
    vi.spyOn(HTMLMediaElement.prototype, "canPlayType").mockReturnValue("");
  });

  afterEach(() => {
    cleanup();
    vi.useRealTimers();
    vi.restoreAllMocks();
    hlsJS.supported = false;
    hlsJS.latest = null;
  });

  /** A main fragment hls.js is loading, receiving `kbps` until `silence`. */
  function loadingFragment(kbps = 8) {
    // hls.js fills in a loading fragment's stats as its data arrives.
    const first = performance.now();
    let receiving = true;
    let loaded = 0;
    const stats = {
      aborted: false,
      loading: { start: first, first, end: 0 },
      get loaded() {
        if (receiving) loaded = Math.floor(((performance.now() - first) * kbps) / 8);
        return loaded;
      },
    };
    act(() => hlsJS.latest?.emit("fragLoading", { frag: { type: "main", stats } }));
    return () => {
      receiving = false;
    };
  }

  /**
   * A player that has played, met `beforeWait` and is waiting, with too
   * little buffered to be the renderer's wait. Its media keeps receiving data
   * slowly, through hls.js fragments (at `kbps`) or the browser engine's
   * reads, until `silentFor` ms before the wait; `setEnd` moves the end of
   * the buffered media.
   */
  async function waitingAfter({
    beforeWait = () => {},
    transport = "hls.js",
    silentFor,
    kbps,
    props,
  }: {
    beforeWait?: () => void;
    transport?: "hls.js" | "engine";
    silentFor?: number;
    kbps?: number;
    props?: Partial<Parameters<typeof VideoPlayer>[0]>;
  } = {}) {
    const qualities = {
      available_qualities: [
        { label: "original", preserves_source: true, bitrate_kbps: 20_000 },
        { label: "1080p-high", preserves_source: false, height: 1080, bitrate_kbps: 10_000 },
      ],
      source: { ...directPlan.source, bitrate_kbps: 20_000 },
    };
    if (transport === "engine") {
      attachBrowserEngine.mockClear();
      engineRoute.chosen = true;
      onTestFinished(() => {
        engineRoute.chosen = false;
      });
    } else hlsJS.supported = true;
    const rendered = renderPlayer({
      bufferingMode: "ask",
      qualityPreference: "auto",
      ...props,
      ...(transport === "engine"
        ? {
            plan: fixturePlanV3({
              ...qualities,
              delivery: "original_http",
              stream: directPlan.stream,
            }),
            browserEngine: {
              containers: ["mkv"],
              videoCodecs: ["h264"],
              audioCodecs: ["aac"],
              hdr: false,
            },
          }
        : {
            plan: fixturePlanV3({
              ...qualities,
              stream: {
                url: "/playback/transcode/session-1/master.m3u8",
                protocol: "hls",
                headers: {},
                header_refresh: "none",
              },
            }),
          }),
    });
    await act(async () => vi.advanceTimersByTimeAsync(0));
    const video = rendered.container.querySelector("video");
    if (!video) throw new Error("expected a video element");
    let end = 0.2;
    Object.defineProperty(video, "buffered", {
      configurable: true,
      get: () => ({ length: 1, start: () => 0, end: () => end }),
    });
    let silence: () => void;
    if (transport === "engine") {
      const { onMediaData } = attachBrowserEngine.mock.calls.at(-1)![0];
      let receiving = true;
      setInterval(() => {
        const at = Math.floor(performance.now());
        if (receiving) onMediaData?.(0, at, 0, at);
      }, 250);
      silence = () => {
        receiving = false;
      };
    } else silence = loadingFragment(kbps);
    markPlaying(video);
    fireEvent.playing(video);
    act(() => vi.advanceTimersByTime(20_000));
    if (silentFor !== undefined) {
      silence();
      act(() => vi.advanceTimersByTime(silentFor));
    }
    act(beforeWait);
    fireEvent.waiting(video);
    return {
      video,
      setEnd: (value: number) => {
        end = value;
      },
    };
  }
  const waitingAfterError = (error: Record<string, unknown>) =>
    waitingAfter({
      beforeWait: () =>
        hlsJS.latest?.emit("error", { type: "networkError", fatal: false, ...error }),
    });
  const prompt = () => screen.queryByRole("button", { name: "Lower quality" });
  async function stallAfterError(error: Record<string, unknown>) {
    await waitingAfterError(error);
    act(() => vi.advanceTimersByTime(7_000));
    return prompt();
  }
  // An outage holds the prompt back; a stall on a slow link shows it.
  it.each<[string, Record<string, unknown>, boolean]>([
    [
      "a timeout with no data received",
      { details: "fragLoadTimeOut", stats: { loaded: 0 } },
      false,
    ],
    [
      "a timeout on a request that was still receiving",
      { details: "fragLoadTimeOut", stats: { loaded: 2_000_000 } },
      true,
    ],
    ["a failed subtitle playlist", { details: "subtitleTrackLoadError" }, true],
    ["a failed subtitle segment", { details: "fragLoadError", frag: { type: "subtitle" } }, true],
  ])("after %s, prompts: %s", async (_name, error, prompts) => {
    expect((await stallAfterError(error)) !== null).toBe(prompts);
  });

  // C3: a lowering says what the plan's media arrived at, except after the
  // browser changed networks while the plan played.
  it.each<[string, boolean, number | undefined]>([
    ["carries", false, 2_000],
    ["leaves out after a network change", true, undefined],
  ])("a lowering %s the plan's measured throughput", async (_name, networkChanged, kbps) => {
    const onQualitySelect = vi.fn();
    const { setEnd } = await waitingAfter({
      kbps: 2_000,
      props: { onQualitySelect },
      beforeWait: () => {
        if (!networkChanged) return;
        window.dispatchEvent(new Event("offline"));
        window.dispatchEvent(new Event("online"));
      },
    });
    // Media arriving ends the outage a network change begins.
    setEnd(0.4);
    act(() => hlsJS.latest?.emit("bufferAppended", { parent: "main" }));
    act(() => vi.advanceTimersByTime(7_000));
    fireEvent.click(prompt()!);
    expect(
      onQualitySelect.mock.calls.map(([, , request]) => request.observed_throughput_kbps),
    ).toEqual([kbps]);
  });

  // N6: the player applies a resume position before the first frame, and the
  // seek that fires must not end the plan's slow start (D5/D10 addendum). The
  // lowering resumes from the resume position, not the element's 0. The
  // start's media arrives slowly: before the first frame, a wait prompts only
  // with that evidence (C12).
  it("keeps timing a resumed start's wait through the player's own resume seek", async () => {
    hlsJS.supported = true;
    const onQualitySelect = vi.fn();
    const rendered = renderPlayer({
      onQualitySelect,
      bufferingMode: "ask",
      qualityPreference: "auto",
      plan: fixturePlanV3({
        timeline: { ...directPlan.timeline, player_start_seconds: 1300 },
        stream: {
          url: "/playback/transcode/session-1/master.m3u8",
          protocol: "hls",
          headers: {},
          header_refresh: "none",
        },
        available_qualities: [
          { label: "original", preserves_source: true, bitrate_kbps: 20_000 },
          { label: "1080p-high", preserves_source: false, height: 1080, bitrate_kbps: 10_000 },
        ],
        source: { ...directPlan.source, bitrate_kbps: 20_000 },
      }),
    });
    await act(async () => vi.advanceTimersByTimeAsync(0));
    const video = rendered.container.querySelector("video");
    if (!video) throw new Error("expected video element");
    loadingFragment(2_000);
    // Metadata arrives and the player seeks to the resume position; nothing plays.
    fireEvent.loadedMetadata(video);
    fireEvent.seeking(video);
    fireEvent.waiting(video);
    act(() => vi.advanceTimersByTime(16_200));
    fireEvent.click(prompt()!);
    expect(onQualitySelect.mock.calls.map(([, position]) => position)).toEqual([1300]);
  });

  // C1: a wait is an outage once no media data has arrived for 4 s on the
  // engine's progressive reads, or for 15 s on hls.js segments, which the
  // server holds silent while it makes them. A shorter silence, or data that
  // keeps arriving however slowly, leaves a stall that counts.
  it.each<[string, boolean, "hls.js" | "engine", number | undefined]>([
    ["hls.js segments that go silent as the wait begins", true, "hls.js", 0],
    ["hls.js segments silent for 16 s when the wait begins", false, "hls.js", 16_000],
    ["engine reads that keep receiving", true, "engine", undefined],
    ["engine reads that go silent as the wait begins", false, "engine", 0],
  ])("8 s into a wait on %s, prompts: %s", async (_name, prompts, transport, silentFor) => {
    await waitingAfter({ transport, silentFor });
    act(() => vi.advanceTimersByTime(8_000));
    expect(prompt() !== null).toBe(prompts);
  });

  // C9: on Auto in the always mode, a plan that misses the player's own start
  // deadline lowers as a long stall would, when its media was measured arriving
  // more slowly than it plays. A first start's wait is timed as a stall and
  // lowers sooner, so this is mostly a replacement's, whose load is a source
  // reload: here one that receives data at `kbps` and never starts. It fails
  // at the same quality when its link is silent (an outage), when its media
  // arrives at its bitrate, when its buffer filled (the renderer's wait), when
  // nothing is lower, or when the session refuses the lowering. The
  // controller's tests cover the other cases that keep the failure.
  const original = { label: "original", preserves_source: true, bitrate_kbps: 20_000 };
  const high = { label: "1080p-high", preserves_source: false, bitrate_kbps: 10_000 };
  const low = { label: "720p", preserves_source: false, bitrate_kbps: 4_000 };
  it.each<{
    name: string;
    rungs?: AvailableQualityV3[];
    refused?: boolean;
    /** The rate the replacement's media arrives at; 0 for a silent link. */
    kbps?: number;
    /** Seconds buffered past the playhead while it waits. */
    buffered?: number;
    lowers?: boolean;
  }>([
    { name: "lowers with a lower rung", lowers: true },
    { name: "fails when the session refuses the lowering", refused: true },
    { name: "fails with nothing lower", rungs: [original, high] },
    { name: "fails on a silent link", kbps: 0 },
    { name: "fails when its media arrives at its bitrate", kbps: 10_000 },
    { name: "fails when its buffer fills but it never plays", buffered: 6 },
  ])(
    "on Auto, a replacement that misses its start deadline $name",
    async ({
      rungs = [original, high, low],
      refused = false,
      kbps = 2_000,
      buffered = 0,
      lowers = false,
    }) => {
      hlsJS.supported = true;
      const onPlanFailure = vi.fn((_failure: unknown, _position?: number) => true);
      const onQualitySelect = vi.fn(
        (
          _label: string,
          _position: number,
          _request?: unknown,
          onAdopt?: (revision?: number, sent?: boolean) => void,
        ) => {
          if (refused) onAdopt?.(undefined, false);
        },
      );
      const hlsPlan = (overrides: Partial<PlanV3> = {}) =>
        fixturePlanV3({
          stream: {
            url: "/playback/transcode/session-1/master.m3u8",
            protocol: "hls",
            headers: {},
            header_refresh: "none",
          },
          available_qualities: rungs,
          source: { ...directPlan.source, bitrate_kbps: 20_000 },
          ...overrides,
        });
      const { container, rerenderPlayer } = renderPlayer({
        bufferingMode: "always",
        qualityPreference: "auto",
        onPlanFailure,
        onQualitySelect,
        plan: hlsPlan(),
      });
      await act(async () => vi.advanceTimersByTimeAsync(0));
      const video = container.querySelector("video");
      if (!video) throw new Error("expected a video element");
      markPlaying(video);
      fireEvent.playing(video);
      // A 1080p plan replaces the one that played, and its element waits
      // paused for data.
      Object.defineProperty(video, "paused", { configurable: true, value: true });
      Object.defineProperty(video, "readyState", {
        configurable: true,
        value: HTMLMediaElement.HAVE_NOTHING,
      });
      rerenderPlayer({
        planRevision: 2,
        plan: hlsPlan({
          active_quality: "1080p-high",
          effective_recipe: { video_codec: "h264", audio_codec: "aac", bitrate_kbps: 10_000 },
        }),
      });
      await act(async () => vi.advanceTimersByTimeAsync(0));
      let bufferedEnd = buffered;
      Object.defineProperty(video, "buffered", {
        configurable: true,
        get: () => ({ length: 1, start: () => 0, end: () => bufferedEnd }),
      });
      // The deadline resets the element, emptying it, before it reports.
      vi.mocked(HTMLMediaElement.prototype.load).mockImplementation(() => {
        bufferedEnd = 0;
      });
      if (kbps > 0) loadingFragment(kbps);
      act(() => vi.advanceTimersByTime(STARTUP_TIMEOUT_MS));
      expect(onQualitySelect.mock.calls.map(([, , request]) => request)).toEqual(
        lowers || refused
          ? [
              {
                operation: "quality_change",
                quality_preference: "auto",
                bandwidth_estimate_kbps: 7_000,
                bandwidth_estimate_source: "observed_rebuffer",
                observed_throughput_kbps: kbps,
              },
            ]
          : [],
      );
      expect(onPlanFailure).toHaveBeenCalledTimes(lowers ? 0 : 1);
    },
  );

  it("ends the outage when hls.js appends media without a progress event", async () => {
    const { setEnd } = await waitingAfterError({ details: "fragLoadError" });
    act(() => vi.advanceTimersByTime(2_000));
    setEnd(0.4);
    act(() => hlsJS.latest?.emit("bufferAppended", { parent: "main" }));
    act(() => vi.advanceTimersByTime(6_200));
    expect(prompt()).not.toBeNull();
  });

  it("does not end an outage on a timer while no data arrives", async () => {
    const { video, setEnd } = await waitingAfterError({ details: "fragLoadError" });
    act(() => vi.advanceTimersByTime(30_000));
    expect(prompt()).toBeNull();
    setEnd(0.4);
    fireEvent(video, new Event("progress"));
    act(() => vi.advanceTimersByTime(6_200));
    expect(prompt()).not.toBeNull();
  });
});

describe("VideoPlayer playback throughput", () => {
  afterEach(() => {
    cleanup();
    vi.restoreAllMocks();
    hlsJS.supported = false;
    hlsJS.latest = null;
  });

  async function summaryAfterFragments(
    fragments: {
      loaded: number;
      loading: { start: number; first: number; end: number };
      type?: string;
    }[],
    whilePlaying?: () => void,
  ) {
    hlsJS.supported = true;
    vi.spyOn(HTMLMediaElement.prototype, "canPlayType").mockReturnValue("");
    const onBufferingSummary = vi.fn();
    const plan = fixturePlanV3({
      stream: {
        url: "/playback/transcode/session-1/master.m3u8",
        protocol: "hls",
        headers: {},
        header_refresh: "none",
      },
    });
    const { unmount } = renderPlayer({ plan, onBufferingSummary });
    await waitFor(() => expect(hlsJS.latest).not.toBeNull());
    for (const { type = "main", ...stats } of fragments)
      act(() => hlsJS.latest?.emit("fragLoaded", { frag: { type, stats } }));
    if (whilePlaying) act(whilePlaying);
    unmount();
    expect(onBufferingSummary).toHaveBeenCalled();
    return onBufferingSummary.mock.calls.at(-1)![1] as Record<string, unknown>;
  }

  it.each<[string, Parameters<typeof summaryAfterFragments>[0], number | undefined]>([
    [
      // A 4 MB burst in 300 ms is left out; 3 MB over 1.2 s of transfer
      // counts, without the wait for its first byte.
      "the rate long fragments arrived at",
      [
        { loaded: 4_000_000, loading: { start: 0, first: 50, end: 350 } },
        { loaded: 3_000_000, loading: { start: 900, first: 1000, end: 2200 } },
      ],
      20_000,
    ],
    [
      // A separate audio rendition loads beside the video; subtitles do not count.
      "overlapping video and audio receiving time once",
      [
        { loaded: 3_000_000, loading: { start: 0, first: 0, end: 1200 } },
        { loaded: 1_000_000, loading: { start: 200, first: 200, end: 1400 }, type: "audio" },
        { loaded: 900_000, loading: { start: 2000, first: 2000, end: 3500 }, type: "subtitle" },
      ],
      22_857,
    ],
    [
      "nothing when every fragment arrived in under a second",
      [
        { loaded: 4_000_000, loading: { start: 0, first: 50, end: 850 } },
        { loaded: 4_000_000, loading: { start: 1000, first: 1050, end: 1850 } },
      ],
      undefined,
    ],
  ])("reports %s with the plan summary", async (_name, fragments, kbps) => {
    expect((await summaryAfterFragments(fragments)).throughput_kbps).toBe(kbps);
  });

  it("reports the rate the browser engine's reads received data at", async () => {
    attachBrowserEngine.mockClear();
    engineRoute.chosen = true;
    onTestFinished(() => {
      engineRoute.chosen = false;
    });
    const onBufferingSummary = vi.fn();
    const { unmount } = renderPlayer({
      onBufferingSummary,
      browserEngine: {
        containers: ["mkv"],
        videoCodecs: ["h264"],
        audioCodecs: ["aac"],
        hdr: false,
      },
    });
    await waitFor(() => expect(attachBrowserEngine).toHaveBeenCalled());
    const { onMediaData } = attachBrowserEngine.mock.calls.at(-1)![0];
    // The header read is too short to count; the two long reads overlap for
    // half a second, which counts once.
    act(() => {
      onMediaData?.(0, 200_000, 0, 300);
      onMediaData?.(1, 2_000_000, 1000, 2000);
      onMediaData?.(2, 1_000_000, 1500, 2500);
    });
    unmount();
    expect(onBufferingSummary.mock.calls.at(-1)![1]).toMatchObject({ throughput_kbps: 16_000 });
  });

  // D1: the server files a sample under the connection that delivers it.
  it("reports no throughput when the network changed while the plan played", async () => {
    const summary = await summaryAfterFragments(
      [{ loaded: 3_000_000, loading: { start: 900, first: 1000, end: 2200 } }],
      () => {
        window.dispatchEvent(new Event("offline"));
        window.dispatchEvent(new Event("online"));
      },
    );
    expect(summary).not.toHaveProperty("throughput_kbps");
  });
});

// H7: a removed element's media events never reach the document, where the
// speed test watches for media.
describe("VideoPlayer speed test media hold", () => {
  beforeEach(() => {
    vi.spyOn(HTMLMediaElement.prototype, "play").mockResolvedValue(undefined);
    vi.spyOn(HTMLMediaElement.prototype, "pause").mockImplementation(() => {});
    vi.spyOn(HTMLMediaElement.prototype, "load").mockImplementation(() => {});
  });

  afterEach(() => {
    cleanup();
    hlsJS.supported = false;
    hlsJS.latest = null;
    vi.restoreAllMocks();
  });

  it("releases its element's media hold when the player goes away", () => {
    const { container, unmount } = renderPlayer();
    const video = container.querySelector("video");
    releasedMedia.mockClear();
    unmount();
    expect(releasedMedia).toHaveBeenCalledWith(video, false);
  });

  /** The tab's shared media lock, as other tabs see it. */
  function heldLocks() {
    const held: string[] = [];
    const locks = {
      request: async (name: string, _options: unknown, callback: () => Promise<unknown>) => {
        held.push(name);
        try {
          return await callback();
        } finally {
          held.splice(held.indexOf(name), 1);
        }
      },
    };
    Object.defineProperty(navigator, "locks", { configurable: true, value: locks });
    onTestFinished(() => {
      Reflect.deleteProperty(navigator, "locks");
    });
    return held;
  }

  function settlePaused(video: HTMLVideoElement) {
    Object.defineProperty(video, "readyState", { configurable: true, value: 3 });
    fireEvent.canPlay(video);
  }

  // A source that loads and stays paused, as when autoplay is refused or a
  // track changes while paused, holds tests off only while it still loads.
  it("holds speed tests off until a paused hls.js source has filled its buffer", async () => {
    vi.spyOn(HTMLMediaElement.prototype, "canPlayType").mockReturnValue("");
    hlsJS.supported = true;
    hlsJS.forwardBufferSeconds = 10;
    onTestFinished(() => {
      hlsJS.supported = false;
      hlsJS.latest = null;
    });
    const held = heldLocks();
    const { container } = renderPlayer({
      shouldAutoPlay: false,
      plan: fixturePlanV3({
        delivery: "server_remux_hls",
        stream: {
          url: "/stream/session-1/master.m3u8",
          protocol: "hls",
          headers: {},
          header_refresh: "none",
        },
      }),
    });
    const video = container.querySelector("video")!;
    await waitFor(() => expect(hlsJS.latest).not.toBeNull());
    settlePaused(video);
    act(() => hlsJS.latest?.emit("fragBuffered", {}));
    expect(held).toEqual(["silo-media-active"]);

    hlsJS.forwardBufferSeconds = 120;
    act(() => hlsJS.latest?.emit("fragBuffered", {}));
    await waitFor(() => expect(held).toEqual([]));
  });

  it("holds speed tests off until a paused element stops fetching its source", async () => {
    const held = heldLocks();
    const { container } = renderPlayer({ shouldAutoPlay: false });
    const video = container.querySelector("video")!;
    await waitFor(() => expect(video.src).toContain("/api/v1/stream/session-1"));
    Object.defineProperty(video, "networkState", {
      configurable: true,
      value: HTMLMediaElement.NETWORK_LOADING,
    });
    settlePaused(video);
    expect(held).toEqual(["silo-media-active"]);

    Object.defineProperty(video, "networkState", {
      configurable: true,
      value: HTMLMediaElement.NETWORK_IDLE,
    });
    fireEvent(video, new Event("suspend"));
    await waitFor(() => expect(held).toEqual([]));
  });

  // The browser decoder reads only what it decodes, which stops while paused.
  it("lets speed tests run once a paused browser-decoder source can play", async () => {
    attachBrowserEngine.mockClear();
    engineRoute.chosen = true;
    onTestFinished(() => {
      engineRoute.chosen = false;
    });
    const held = heldLocks();
    const { container } = renderPlayer({
      shouldAutoPlay: false,
      browserEngine: {
        containers: ["mkv"],
        videoCodecs: ["h264"],
        audioCodecs: ["aac"],
        hdr: false,
      },
    });
    const video = container.querySelector("video")!;
    await waitFor(() => expect(attachBrowserEngine).toHaveBeenCalled());
    expect(held).toEqual(["silo-media-active"]);

    settlePaused(video);
    await waitFor(() => expect(held).toEqual([]));
  });

  // A replan's source loads paused, like a start's, and holds tests off too.
  it("holds speed tests off while each new source loads", async () => {
    const { container, rerenderPlayer } = renderPlayer();
    const video = container.querySelector("video");
    if (!video) throw new Error("expected video element");
    await waitFor(() => expect(video.src).toContain("/api/v1/stream/session-1"));
    sourceLoads.mockClear();
    rerenderPlayer({ planRevision: 2 });
    expect(sourceLoads).toHaveBeenCalledTimes(1);
  });
});

describe("VideoPlayer transport identity", () => {
  beforeEach(() => {
    hlsJS.supported = true;
    hlsJS.constructed.mockClear();
    hlsJS.startLoad.mockClear();
    hlsJS.stopLoad.mockClear();
    hlsJS.loadSource.mockClear();
    hlsJS.latest = null;
    vi.spyOn(HTMLMediaElement.prototype, "play").mockResolvedValue(undefined);
    vi.spyOn(HTMLMediaElement.prototype, "pause").mockImplementation(() => {});
    vi.spyOn(HTMLMediaElement.prototype, "load").mockImplementation(() => {});
  });

  afterEach(() => {
    cleanup();
    hlsJS.supported = false;
    hlsJS.latest = null;
    vi.restoreAllMocks();
  });

  it.each(["accepted", "refused", "queued"])(
    "suspends episode end during a seek (%s)",
    async (outcome) => {
      hlsJS.supported = true;
      vi.spyOn(HTMLMediaElement.prototype, "canPlayType").mockReturnValue("");
      const onEnded = vi.fn();
      const onPlaybackStateChange = vi.fn();
      let finishSeek!: (ok: boolean) => void;
      const onReanchorSeek = vi.fn(
        () =>
          new Promise<boolean>((resolve) => {
            finishSeek = resolve;
          }),
      );
      const { container, rerenderPlayer } = renderPlayer({
        plan: fixturePlanV3({
          stream: { ...directPlan.stream, protocol: "hls", url: "/stream/master.m3u8" },
          timeline: { ...directPlan.timeline, can_seek_anywhere: false },
        }),
        replanning: outcome === "queued",
        onReanchorSeek,
        onPlaybackStateChange,
        onEnded,
      });
      const video = container.querySelector("video")!;
      await waitFor(() => expect(hlsJS.latest).not.toBeNull());
      const original = hlsJS.latest!;
      act(() => original.emit("mediaEnded", { stalled: true }));
      expect(onPlaybackStateChange).toHaveBeenLastCalledWith(
        expect.objectContaining({ ended: true }),
      );

      act(() => {
        controls.current?.onSeek(30);
      });
      expect(onReanchorSeek).toHaveBeenCalledWith(30);
      expect(onPlaybackStateChange).toHaveBeenLastCalledWith(
        expect.objectContaining({ ended: false }),
      );
      fireEvent.ended(video);
      expect(onEnded).toHaveBeenCalledOnce();
      await act(async () => finishSeek(outcome === "accepted"));
      if (outcome !== "refused") {
        // Acceptance can precede the transport switch. The old stream can
        // still report its end through HLS or the element in that gap.
        fireEvent.ended(video);
        expect(onEnded).toHaveBeenCalledOnce();
        rerenderPlayer({ replanning: false, planRevision: 2 });
        await waitFor(() => expect(hlsJS.latest).not.toBe(original));
        expect(onEnded).toHaveBeenCalledOnce();
        fireEvent.ended(video);
        expect(onEnded).toHaveBeenCalledTimes(2);
        act(() => hlsJS.latest?.emit("mediaEnded", { stalled: true }));
      }
      expect(onEnded).toHaveBeenCalledTimes(2);
      expect(onPlaybackStateChange).toHaveBeenLastCalledWith(
        expect.objectContaining({ ended: true }),
      );
    },
  );

  // The server ends the session while a minimize is still finishing: the
  // minimized player must still leave once the minimize is done.
  it("leaves when the session ends while the player is minimizing", async () => {
    let finishMinimize: () => void = () => {};
    const onMinimize = vi.fn(
      () =>
        new Promise<void>((resolve) => {
          finishMinimize = resolve;
        }),
    );
    const onExit = vi.fn();
    const { getByRole, rerenderPlayer } = renderPlayer({ onMinimize, onExit });

    // A `track_change` on the running stream: the session adopted a new plan
    // revision, but the A/V transport is the same one and the server rewrote
    // the plan's start to the live playhead. Reloading would refetch a manifest
    // the element is already playing.
    rerenderPlayer({
      plan: fixturePlanV3({
        ...directPlan,
        plan_id: "plan:2222222222222222",
        plan_attempt_key: "v3:2222222222222222",
        timeline: { ...directPlan.timeline, player_start_seconds: 42 },
      }),
      planRevision: 2,
      transportRevision: 1,
    });

    expect(video.getAttribute("src")).toBe(src);
    expect(removeAttr).not.toHaveBeenCalledWith("src");
    expect(load).not.toHaveBeenCalled();
  });

  // Three other leaves can arrive while a minimize holds the leave guard. Each
  // must still leave the minimized player once the minimize is done (#5253).
});

describe("VideoPlayer recap auto-skip", () => {
  const recap = { start: 100, end: 160 };
  // The player reports each seek it takes to its host through onSeek.
  const onSeek = vi.fn();

  beforeEach(() => {
    onSeek.mockClear();
    controls.current = null;
    hlsJS.supported = false;
    vi.spyOn(HTMLMediaElement.prototype, "play").mockResolvedValue(undefined);
    vi.spyOn(HTMLMediaElement.prototype, "pause").mockImplementation(() => {});
    vi.spyOn(HTMLMediaElement.prototype, "load").mockImplementation(() => {});
  });

  afterEach(() => {
    cleanup();
    vi.unstubAllGlobals();
    vi.restoreAllMocks();
  });

  // Plays a file with auto-skip recap on until its first frame, then moves the
  // playhead to `at` and reports it, as playback does. A seek the player makes
  // is reported to `onSeek`.
  async function playTo(at: number, overrides: Partial<Parameters<typeof VideoPlayer>[0]> = {}) {
    const rendered = renderPlayer({ recap, autoSkipRecap: true, onSeek, ...overrides });
    const video = rendered.container.querySelector("video")!;
    await waitFor(() => expect(video.src).not.toBe(""));
    fireEvent.loadedMetadata(video);
    fireFrameTimeUpdate(video);
    fireEvent.playing(video);
    onSeek.mockClear();
    video.currentTime = at;
    fireFrameTimeUpdate(video);
    return video;
  }

  it("skips a recap that playback runs into", async () => {
    await playTo(101);

    expect(onSeek).toHaveBeenCalledExactlyOnceWith(recap.end);
  });

  it("does not skip the recap a jumped-to line is in, though the jump starts before it", async () => {
    // The jump starts two seconds before the line, as Play does, and the line
    // is in the recap: playback runs into the recap and stays in it.
    const video = await playTo(98, { initialPosition: 98, lineSeconds: 100.5, lineFileId: 7 });
    video.currentTime = 101;
    fireFrameTimeUpdate(video);

    expect(onSeek).not.toHaveBeenCalled();
  });

  it("skips the recap of another version than the one the jumped-to line is in", async () => {
    await playTo(101, { lineSeconds: 100.5, lineFileId: 1, activeFileId: 2 });

    expect(onSeek).toHaveBeenCalledExactlyOnceWith(recap.end);
  });

  it("still skips a recap that the jumped-to line is not in", async () => {
    await playTo(101, { initialPosition: 20, lineSeconds: 22, lineFileId: 7 });

    expect(onSeek).toHaveBeenCalledExactlyOnceWith(recap.end);
  });
});

describe("VideoPlayer intro auto-skip", () => {
  const intro = { start: 100, end: 160 };
  // The player reports each seek it takes to its host through onSeek.
  const onSeek = vi.fn();

  beforeEach(() => {
    onSeek.mockClear();
    controls.current = null;
    hlsJS.supported = false;
    vi.spyOn(HTMLMediaElement.prototype, "play").mockResolvedValue(undefined);
    vi.spyOn(HTMLMediaElement.prototype, "pause").mockImplementation(() => {});
    vi.spyOn(HTMLMediaElement.prototype, "load").mockImplementation(() => {});
  });

  afterEach(() => {
    cleanup();
    vi.unstubAllGlobals();
    vi.restoreAllMocks();
  });

  // Plays a file whose profile skips intros on its own until the first frame,
  // then moves the playhead to `at` and reports it, as playback does.
  async function playTo(at: number, overrides: Partial<Parameters<typeof VideoPlayer>[0]> = {}) {
    const rendered = renderPlayer({ intro, introSkipMode: "always", onSeek, ...overrides });
    const video = rendered.container.querySelector("video")!;
    await waitFor(() => expect(video.src).not.toBe(""));
    fireEvent.loadedMetadata(video);
    fireFrameTimeUpdate(video);
    fireEvent.playing(video);
    onSeek.mockClear();
    video.currentTime = at;
    fireFrameTimeUpdate(video);
  }

  it("skips an intro that playback runs into", async () => {
    await playTo(101);

    expect(onSeek).toHaveBeenCalledExactlyOnceWith(intro.end);
  });

  it("does not skip the intro a jumped-to line is in", async () => {
    await playTo(101, { lineSeconds: 100.5, lineFileId: 7 });

    expect(onSeek).not.toHaveBeenCalled();
  });
});

describe("VideoPlayer Watch Companion", () => {
  beforeEach(() => {
    vi.useFakeTimers();
    vi.setSystemTime(new Date("2026-09-01T12:00:00Z"));
    controls.current = null;
    companionCapability.current = { state: "available", allowed: true };
    vi.spyOn(HTMLMediaElement.prototype, "play").mockResolvedValue(undefined);
    vi.spyOn(HTMLMediaElement.prototype, "pause").mockImplementation(() => {});
    vi.spyOn(HTMLMediaElement.prototype, "load").mockImplementation(() => {});
  });

  afterEach(() => {
    cleanup();
    companionCapability.current = undefined;
    vi.restoreAllMocks();
    vi.useRealTimers();
  });

  // The player keeps its controls up while a menu is open, and a menu is any
  // role="menu" inside it. The panel stays in the player while closed, so a
  // closed panel that read as a menu would pin the controls over the picture.
  it("hides the controls after three seconds of play with the panel mounted and closed", async () => {
    const { container } = renderPlayer({ companionContentId: "movie:1" });
    const video = container.querySelector("video")!;
    Object.defineProperty(video, "paused", { configurable: true, value: false });
    fireEvent.play(video);
    await act(() => vi.advanceTimersByTimeAsync(0));
    expect(container.querySelector("#watch-companion-panel")).not.toBeNull();
    expect(controls.current?.visible).toBe(true);

    await act(() => vi.advanceTimersByTimeAsync(3_000));

    expect(controls.current?.visible).toBe(false);
  });

  // A remote's Back, Escape among them, closes the open panel and goes no further: the player's
  // own Back, which leaves, answers the next press. The shortcut hook here is the real one. The
  // press comes from a control outside the panel: jsdom does not redraw between two listeners of
  // one press as a browser does, so a press from inside the panel would show nothing here. The
  // control bar is mocked, so a button added to the player stands for one of its controls.
  it.each(["Escape", "Backspace", "GoBack"])(
    "closes the open panel on %s and leaves the player only on the next press",
    async (key) => {
      const actual = await vi.importActual<typeof import("../hooks/useKeyboardShortcuts")>(
        "../hooks/useKeyboardShortcuts",
      );
      vi.mocked(useKeyboardShortcuts).mockImplementation(actual.useKeyboardShortcuts);
      onTestFinished(() => void vi.mocked(useKeyboardShortcuts).mockReset());
      const onExit = vi.fn();
      const { container } = renderPlayer({ companionContentId: "movie:1", onExit });
      await act(() => vi.advanceTimersByTimeAsync(0));
      const button = screen.getByRole("button", { name: "Open Watch Companion" });
      const control = document.createElement("button");
      container.querySelector(".player-container")!.append(control);
      fireEvent.click(button);
      expect(screen.queryByRole("dialog"), "the panel once opened").not.toBeNull();
      control.focus();
      vi.mocked(HTMLMediaElement.prototype.pause).mockClear();

      fireEvent.keyDown(control, { key });
      await act(() => vi.advanceTimersByTimeAsync(2_000));

      expect(onExit, `${key} with the panel open leaves the player`).not.toHaveBeenCalled();
      expect(screen.queryByRole("dialog"), `the panel after ${key}`).toBeNull();
      expect(HTMLMediaElement.prototype.pause, `pauses on ${key}`).not.toHaveBeenCalled();
      expect(document.activeElement, `focus after ${key}`).toBe(button);

      fireEvent.keyDown(button, { key });
      await act(() => vi.advanceTimersByTimeAsync(2_000));

      expect(onExit, `the next ${key}, with the panel closed`).toHaveBeenCalledOnce();
    },
  );

  // The Watch Party card sits where the panel's title and close button are, and its
  // height depends on who is in the room: while the panel is open the card stands aside.
  it("hides the Watch Party card while the panel is open", async () => {
    const { container } = renderPlayer({
      companionContentId: "movie:1",
      watchTogetherRoomId: "room-1",
      watchTogetherConnection: roomConnection(),
    });
    const video = container.querySelector("video")!;
    Object.defineProperty(video, "paused", { configurable: true, value: false });
    fireEvent.play(video);
    await act(() => vi.advanceTimersByTimeAsync(0));
    const card = screen.getByText("Watch Party").closest("[aria-hidden]")!;
    expect(controls.current?.visible, "the controls before the panel opens").toBe(true);
    expect(card.getAttribute("aria-hidden"), "the card before the panel opens").toBe("false");

    // The button is already drawn; a findBy query polls on the faked clock and would hang.
    fireEvent.click(screen.getByRole("button", { name: "Open Watch Companion" }));

    expect(card.getAttribute("aria-hidden"), "the card while the panel is open").toBe("true");
  });

  // The way back holds the file and the moment the question was asked at.
  it("goes back to the file and moment the question was asked at", () => {
    const onStartPlayback = vi.fn();
    renderPlayer({
      returnTarget: {
        contentId: "episode:s02e06",
        fileId: 48213,
        seconds: 1213,
        season: 2,
        episode: 6,
      },
      onStartPlayback,
    });

    fireEvent.click(screen.getByRole("button", { name: "Back to S2 · E6 · 20:13" }));

    expect(onStartPlayback.mock.calls, "the start the Back chip asks for").toEqual([
      [
        {
          contentId: "episode:s02e06",
          fileId: 48213,
          versionPicked: true,
          startSeconds: 1213,
          lineSeconds: 1213,
        },
      ],
    ]);
  });

  // Ask's Replay starts two seconds before its line, at 0:19. A recap that ends before the line is
  // still skipped, which is nobody's seek, and an intro that holds the line is left to play. An
  // intro that starts after the line is skipped as playback reaches it.
  it.each([
    {
      marker: "recap",
      overrides: { recap: { start: 0, end: 20 }, autoSkipRecap: true },
      playsOn: [],
      seeks: [19, 20],
    },
    {
      marker: "intro",
      overrides: { intro: { start: 15, end: 25 }, introSkipMode: "always" as const },
      playsOn: [],
      seeks: [19],
    },
    {
      marker: "intro after the line",
      overrides: { intro: { start: 23, end: 28 }, introSkipMode: "always" as const },
      playsOn: [19, 20, 21, 22, 23],
      seeks: [19, 28],
    },
  ])("keeps Ask's answer when its Replay runs into the $marker", async (row) => {
    const { marker, overrides, playsOn, seeks } = row;
    companionCapability.current = { state: "available", allowed: true, ask: true };
    companionRecaps.read = {
      previously: { state: "empty", reason: "nothing_earlier" },
      last_season: { state: "empty", reason: "not_a_premiere" },
      chip_hidden: true,
      earlier_available: false,
    };
    reportNow.mockResolvedValue({
      sessionId: "session-1",
      position: 30.4,
      isPaused: false,
      pauseId: 0,
    });
    askReply.current = {
      state: "ready",
      answer: "Oren lied to protect Sana [1].",
      coverage: { episodes_read: 1, episodes_total: 1, partial: false, playing_subtitles: "ready" },
      sources: [
        {
          n: 1,
          file_id: "7",
          content_id: "episode:1",
          season: 1,
          episode: 2,
          start_seconds: 21,
          text: "Say it was me.",
        },
      ],
    };
    playerSeek.mockClear();
    const { container } = renderPlayer({
      companionContentId: "episode:1",
      playbackAttemptId: "attempt-1",
      initialPosition: 30,
      ...overrides,
    });
    const video = container.querySelector("video")!;
    await act(() => vi.advanceTimersByTimeAsync(0));
    fireEvent.loadedMetadata(video);
    video.currentTime = 30;
    fireFrameTimeUpdate(video);
    fireEvent.playing(video);
    fireEvent.click(screen.getByRole("button", { name: "Open Watch Companion" }));
    fireEvent.click(screen.getByRole("tab", { name: "Ask" }));
    fireEvent.change(screen.getByRole("textbox", { name: "Ask about what happened" }), {
      target: { value: "Why did Oren lie?" },
    });
    fireEvent.click(screen.getByRole("button", { name: "Send question" }));
    await act(() => vi.advanceTimersByTimeAsync(0));
    playerSeek.mockClear();

    fireEvent.click(screen.getByRole("button", { name: "Replay from 0:19: “Say it was me.”" }));
    await act(() => vi.advanceTimersByTimeAsync(0));
    for (const seconds of playsOn) {
      video.currentTime = seconds;
      fireFrameTimeUpdate(video);
    }

    expect(
      playerSeek.mock.calls.map(([seconds]) => seconds),
      `the seeks of a Replay into the ${marker}`,
    ).toEqual(seeks);
    expect(
      screen.queryByText(/Oren lied to protect Sana/),
      `the answer after a Replay into the ${marker}`,
    ).not.toBeNull();
    companionRecaps.read = undefined;
  });

  describe("start of play", () => {
    const notStarted = {
      previously: { state: "not_started" },
      last_season: { state: "empty", reason: "not_a_premiere" },
      chip_hidden: false,
      earlier_available: false,
    };

    beforeEach(() => {
      companionCapability.current = { state: "available", allowed: true, recaps: true };
      companionRecaps.read = notStarted;
      companionRecaps.request.mockReset().mockResolvedValue({ state: "preparing" });
      companionRecaps.refetch.mockReset();
      reportAccepted.current = undefined;
    });

    afterEach(() => {
      companionRecaps.read = undefined;
    });

    function previouslyRequests() {
      return companionRecaps.request.mock.calls.filter(
        ([request]) => request.kind === "previously",
      );
    }

    function acceptReportOfPlay() {
      act(() => {
        reportAccepted.current?.({
          sessionId: "session-1",
          position: 12,
          isPaused: false,
          pauseId: 0,
        });
      });
    }

    it("sends no request until the server accepts a report of play, then sends one", async () => {
      renderPlayer({ companionContentId: "episode:1", playbackAttemptId: "attempt-1" });
      await act(() => vi.advanceTimersByTimeAsync(0));

      expect(reportAccepted.current, "the player hands the report hook its callback").toBeTypeOf(
        "function",
      );
      expect(previouslyRequests(), "before the server accepted a report of play").toHaveLength(0);

      acceptReportOfPlay();
      await act(() => vi.advanceTimersByTimeAsync(0));

      expect(previouslyRequests(), "after the server accepted a report of play").toEqual([
        [
          expect.objectContaining({
            contentId: "episode:1",
            fileId: 7,
            attemptId: "attempt-1",
            kind: "previously",
          }),
        ],
      ]);
    });

    it("sends no second request after a seek, a re-render or another accepted report", async () => {
      const { container, rerenderPlayer } = renderPlayer({
        companionContentId: "episode:1",
        playbackAttemptId: "attempt-1",
      });
      acceptReportOfPlay();
      await act(() => vi.advanceTimersByTimeAsync(0));
      expect(previouslyRequests(), "after the first accepted report").toHaveLength(1);

      const video = container.querySelector("video")!;
      video.currentTime = 600;
      fireEvent.seeked(video);
      rerenderPlayer({});
      acceptReportOfPlay();
      companionRecaps.read = { ...notStarted };
      rerenderPlayer({});
      await act(() => vi.advanceTimersByTimeAsync(0));

      expect(previouslyRequests(), "after a seek, a re-render and a second report").toHaveLength(1);
    });

    // A skip pill is what the viewer is asked about at that moment: the chip waits.
    it("hides the start chip while a skip pill shows", async () => {
      companionRecaps.read = {
        ...notStarted,
        previously: {
          state: "ready",
          bullets: [
            { text: "Mara found the letter.", episode: { id: "episode:0", season: 1, number: 2 } },
          ],
        },
      };
      const { container } = renderPlayer({
        companionContentId: "episode:1",
        playbackAttemptId: "attempt-1",
        recap: { start: 100, end: 160 },
        autoSkipRecap: false,
      });
      const video = container.querySelector("video")!;
      await act(() => vi.advanceTimersByTimeAsync(0));
      fireEvent.loadedMetadata(video);
      fireFrameTimeUpdate(video);
      fireEvent.playing(video);
      acceptReportOfPlay();
      expect(
        screen.queryByRole("button", { name: /recap\.$/ }),
        "the chip before a skip pill",
      ).not.toBeNull();

      video.currentTime = 110;
      fireFrameTimeUpdate(video);

      expect(
        screen.queryByRole("button", { name: /recap\.$/ }),
        "the chip while a skip pill shows",
      ).toBeNull();
    });
  });

  describe("pause", () => {
    const readForPause = {
      previously: { state: "empty", reason: "nothing_earlier" },
      last_season: { state: "empty", reason: "not_a_premiere" },
      so_far: { state: "not_started" },
      chip_hidden: true,
      earlier_available: false,
    };

    beforeEach(() => {
      companionCapability.current = { state: "available", allowed: true, recaps: true };
      companionRecaps.read = readForPause;
      companionRecaps.request.mockReset().mockResolvedValue({ state: "preparing" });
      companionRecaps.refetch.mockReset();
      reportAccepted.current = undefined;
    });

    afterEach(() => {
      companionRecaps.read = undefined;
    });

    function soFarRequests() {
      return companionRecaps.request.mock.calls.filter(([request]) => request.kind === "so_far");
    }

    function setPaused(video: HTMLVideoElement, paused: boolean) {
      Object.defineProperty(video, "paused", { configurable: true, value: paused });
      if (paused) fireEvent.pause(video);
      else fireEvent.play(video);
    }

    it("sends no request for So far until the server accepts the report of the pause, then sends one", async () => {
      const { container } = renderPlayer({
        companionContentId: "episode:1",
        playbackAttemptId: "attempt-1",
      });
      const video = container.querySelector("video")!;
      await act(() => vi.advanceTimersByTimeAsync(0));
      act(() => {
        reportAccepted.current?.({
          sessionId: "session-1",
          position: 1210,
          isPaused: false,
          pauseId: 0,
        });
      });
      setPaused(video, false);
      setPaused(video, true);
      // The hook numbers the pause as the video pauses, before it sends the pause's report.
      act(() => {
        pauseBegan.current?.(1);
      });

      await act(() => vi.advanceTimersByTimeAsync(2_000));

      expect(soFarRequests(), "requests before the pause report was accepted").toHaveLength(0);

      act(() => {
        reportAccepted.current?.({
          sessionId: "session-1",
          position: 1213,
          isPaused: true,
          pauseId: 1,
        });
      });
      await act(() => vi.advanceTimersByTimeAsync(0));

      expect(soFarRequests(), "the request after the pause report was accepted").toEqual([
        [
          expect.objectContaining({
            contentId: "episode:1",
            fileId: 7,
            attemptId: "attempt-1",
            kind: "so_far",
            atSeconds: 1213,
          }),
        ],
      ]);
    });
  });
});

describe("VideoPlayer on a tuned channel", () => {
  // The channel is ten minutes into a one-hour file.
  const LIVE = 600;
  const plan = fixturePlanV3({
    delivery: "server_transcode_hls",
    stream: {
      url: "/playback/transcode/session-1/master.m3u8",
      protocol: "hls",
      headers: {},
      header_refresh: "none",
    },
    timeline: {
      source_start_seconds: 0,
      player_start_seconds: 0,
      stream_origin_seconds: 0,
      timeline_offset_seconds: 0,
      can_seek_anywhere: true,
      seek_restoration: "player_position",
    },
  });
  const mediaKeys = new Map<string, () => void>();

  beforeEach(() => {
    realtimeOptions.current = null;
    controls.current = null;
    hlsJS.supported = false;
    mediaKeys.clear();
    vi.spyOn(HTMLMediaElement.prototype, "play").mockResolvedValue(undefined);
    vi.spyOn(HTMLMediaElement.prototype, "pause").mockImplementation(() => {});
    vi.spyOn(HTMLMediaElement.prototype, "load").mockImplementation(() => {});
    vi.spyOn(HTMLMediaElement.prototype, "canPlayType").mockImplementation((mime) =>
      mime === "application/vnd.apple.mpegurl" ? "probably" : "",
    );
    vi.stubGlobal("navigator", {
      ...navigator,
      mediaSession: {
        setActionHandler: (action: string, handler: (() => void) | null) => {
          if (handler) mediaKeys.set(action, handler);
          else mediaKeys.delete(action);
        },
      },
    });
  });

  afterEach(() => {
    cleanup();
    vi.unstubAllGlobals();
    vi.restoreAllMocks();
  });

  /** A playing channel, and each way a seek can be asked for. */
  async function playingChannel(overrides: Partial<Parameters<typeof VideoPlayer>[0]> = {}) {
    let transport: PlayerPlaybackTransport | null = null;
    const rendered = renderPlayer({
      plan,
      duration: 3600,
      live: { livePosition: () => LIVE },
      onPlaybackTransportReady: (next) => {
        transport = next;
      },
      ...overrides,
    });
    const video = rendered.container.querySelector("video")!;
    await waitFor(() => expect(video.src).not.toBe(""));
    fireEvent.loadedMetadata(video);
    fireFrameTimeUpdate(video);
    fireEvent.playing(video);
    /** Puts the viewer at `seconds`, as a finished seek leaves them. */
    const settleAt = (seconds: number) => {
      act(() => controls.current!.onSeek(seconds));
      fireEvent.seeked(video);
      fireFrameTimeUpdate(video);
    };
    return { ...rendered, video, settleAt, transport: () => transport! };
  }

  const remoteSeek = (position: number) =>
    act(async () => {
      await realtimeOptions.current!.onCommand({
        type: "command",
        command_id: "remote-seek",
        session_id: "session-1",
        name: "seek",
        payload: { position },
      });
    });

  it("stops the scrub bar and a chapter jump at the channel's position", async () => {
    const { video } = await playingChannel();

    // Both reach the player through the controls' seek.
    act(() => controls.current!.onSeek(900));

    expect(video.currentTime).toBe(LIVE);
  });

  it("stops a skip forward at the channel's position, from the controls, the keyboard and the media keys", async () => {
    const { video, settleAt } = await playingChannel();
    const keyboard = vi.mocked(useKeyboardShortcuts).mock.lastCall![3];

    for (const skipForward of [
      () => controls.current!.onSkip!.forward(),
      () => keyboard.forward(),
      () => mediaKeys.get("seekforward")!(),
    ]) {
      // Ten seconds behind the channel; a skip is thirty.
      settleAt(LIVE - 10);
      expect(video.currentTime).toBe(LIVE - 10);
      act(skipForward);
      expect(video.currentTime).toBe(LIVE);
    }
  });

  it("stops a seek the host page asks for at the channel's position", async () => {
    const { video, settleAt, transport } = await playingChannel();

    act(() => transport().seekTo(2000));
    expect(video.currentTime).toBe(LIVE);

    settleAt(LIVE - 10);
    act(() => transport().seekBy(500));
    expect(video.currentTime).toBe(LIVE);
  });

  it("stops a remote session's seek command at the channel's position", async () => {
    const { video } = await playingChannel();

    await remoteSeek(1800);

    expect(video.currentTime).toBe(LIVE);
  });

  it("lets every one of them rewind", async () => {
    const { video, transport } = await playingChannel();
    const keyboard = vi.mocked(useKeyboardShortcuts).mock.lastCall![3];

    act(() => controls.current!.onSeek(400));
    expect(video.currentTime).toBe(400);
    fireEvent.seeked(video);
    fireFrameTimeUpdate(video);
    act(() => keyboard.back());
    expect(video.currentTime).toBe(390);
    act(() => transport().seekTo(200));
    expect(video.currentTime).toBe(200);
    await remoteSeek(120);
    expect(video.currentTime).toBe(120);
  });

  it("does not limit a library title's seeks", async () => {
    const { video } = await playingChannel({ live: undefined });

    await remoteSeek(1800);
    expect(video.currentTime).toBe(1800);
    act(() => controls.current!.onSeek(900));
    expect(video.currentTime).toBe(900);
  });

  it("offers no way to add, generate or re-time a subtitle of the library file", async () => {
    await playingChannel();
    // The subtitle menu offers those only with these two.
    expect(controls.current!.playerConfig).toBeUndefined();
    expect(controls.current!.subtitleSync).toBeUndefined();

    cleanup();
    await playingChannel({ live: undefined });
    expect(controls.current!.playerConfig).toBeDefined();
    expect(controls.current!.subtitleSync).toBeDefined();
  });

  it("hands a lost connection to the channel instead of offering to go back", async () => {
    const onPlaybackFailed = vi.fn();
    const { rerenderPlayer, queryByRole } = await playingChannel({
      live: { livePosition: () => LIVE, onPlaybackFailed },
    });

    rerenderPlayer({
      plan,
      duration: 3600,
      live: { livePosition: () => LIVE, onPlaybackFailed },
      connectionStatus: "lost",
    });

    await waitFor(() =>
      expect(onPlaybackFailed).toHaveBeenCalledExactlyOnceWith({ transient: true }),
    );
    expect(queryByRole("button", { name: "Go Back" })).toBeNull();
    expect(queryByRole("button", { name: "Try Again" })).toBeNull();
  });

  it("hands a refused replan to the channel with the server's word on trying again", async () => {
    const onPlaybackFailed = vi.fn();
    const onPlanFailure = vi.fn();
    const live = { livePosition: () => LIVE, onPlaybackFailed };
    const { video, queryByText, rerenderPlayer } = await playingChannel({ live, onPlanFailure });

    // The stream breaks, and the plan that would replace it is refused: the
    // library player would show the refusal with "Go Back".
    setMediaError(video, "decode failed");
    fireEvent.error(video);
    expect(onPlanFailure).toHaveBeenCalled();
    rerenderPlayer({
      plan,
      duration: 3600,
      live,
      onPlanFailure,
      replanError: "The library's storage is not reachable.",
      replanErrorTransient: true,
    });

    await waitFor(() =>
      expect(onPlaybackFailed).toHaveBeenCalledExactlyOnceWith({ transient: true }),
    );
    expect(queryByText("The library's storage is not reachable.")).toBeNull();
  });

  it("tells the channel when the browser will not start the picture without a press", async () => {
    vi.mocked(HTMLMediaElement.prototype.play).mockRejectedValue(
      new DOMException("play() failed because the user didn't interact", "NotAllowedError"),
    );
    const renderOverlay = vi.fn((_state: PlayerLiveOverlayState) => null);
    const rendered = renderPlayer({
      plan,
      duration: 3600,
      live: { livePosition: () => LIVE, renderOverlay },
    });
    const video = rendered.container.querySelector("video")!;
    await waitFor(() => expect(video.src).not.toBe(""));
    Object.defineProperty(video, "readyState", {
      configurable: true,
      value: HTMLMediaElement.HAVE_ENOUGH_DATA,
    });
    fireEvent.loadedMetadata(video);
    fireEvent.canPlay(video);

    // The player gives the start a few tries before it settles paused.
    await waitFor(
      () => expect(renderOverlay.mock.lastCall?.[0]).toMatchObject({ playBlocked: true }),
      { timeout: 4000 },
    );

    // The viewer's press starts it, and the prompt goes.
    fireEvent.playing(video);
    await waitFor(() =>
      expect(renderOverlay.mock.lastCall?.[0]).toMatchObject({ playBlocked: false }),
    );
  });

  it("hides its controls after a click in the last channel's bar and a key to change channel", async () => {
    const bar = { onUp: () => {}, onExit: () => {} };
    const last = render(createElement(ChannelBar, bar));
    const next = last.getByRole("button", { name: "Next channel" });
    fireEvent.pointerDown(next);
    act(() => next.focus());
    // From here on the browser shows the clicked button's focus ring.
    fireEvent.keyDown(next, { key: "PageUp" });
    last.unmount();

    vi.useFakeTimers({ shouldAdvanceTime: true });
    const { video } = await playingChannel({
      live: { livePosition: () => LIVE, renderOverlay: () => createElement(ChannelBar, bar) },
    });
    Object.defineProperty(video, "paused", { configurable: true, value: false });
    fireEvent.play(video);
    await act(() => vi.advanceTimersByTimeAsync(3_500));
    expect(controls.current!.visible).toBe(false);
    vi.useRealTimers();
  });

  it("marks the channel's position on the seek bar and offers nothing a channel lacks", async () => {
    const onMinimize = vi.fn();
    const { getByRole, queryByRole } = await playingChannel({
      onMinimize,
      onSwitchVersion: vi.fn(),
    });

    expect(controls.current!.liveEdge).toBe(LIVE);
    // A channel owns its source file without putting the viewer in a party.
    expect(controls.current!.versionLocked).toBe(false);
    expect(controls.current!.onSwitchVersion).toBeUndefined();
    expect(controls.current!.onPlaybackSpeedChange).toBeUndefined();
    expect(controls.current!.onTogglePiP).toBeUndefined();
    // Minimize would leave the channel and stop it; only Exit is offered.
    expect(queryByRole("button", { name: "Minimize player" })).toBeNull();
    expect(getByRole("button", { name: "Exit" })).toBeInTheDocument();
  });
});
