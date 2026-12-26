import { act, renderHook, waitFor } from "@testing-library/react";
import { createElement, type ReactNode } from "react";
import { afterEach, describe, expect, it, vi } from "vitest";

import { forgetBandwidthEstimate, recordObservedBandwidthLimitKbps } from "../bandwidth-probe";
import { PlayerConfigProvider, type PlayerConfig } from "../context/PlayerConfigContext";
import { buildReplanRequestV3, VIDEO_CLIENT_FEATURES_V3 } from "../playback-session-wire-v3";
import {
  fixtureClientCapabilitiesV3,
  fixtureClientPlaybackContextV3,
  fixturePlanV3,
  fixtureSubtitleInventoryItemV3,
} from "../protocol-v3.fixtures";
import { resetSessionMutations } from "../session-mutations";
import { resetCodecDetectionForTests } from "./useCodecDetection";
import {
  RECONNECT_BASE_DELAY_MS,
  RECONNECT_MAX_ATTEMPTS,
  RECONNECT_MAX_DELAY_MS,
  REPLAN_DEADLINE_MS,
  reconnectDelayMs,
  usePlaybackSession,
} from "./usePlaybackSession";

// These hook tests exercise plan adoption and replacement against a transport
// boundary. The v2 start/replan helpers are covered by their own tests; here
// they forward to the same fetch stubs under the v2 base.
vi.mock("../start-v2", () => ({
  startPlaybackV2: async (config: PlayerConfig, body: unknown) => {
    const { playerFetch } = await import("../player-fetch");
    const { registerSessionMutations } = await import("../session-mutations");
    const decision = await playerFetch<import("../protocol-v3").DecisionResponseV3>(
      { ...config, apiBaseUrl: "/api/v2" },
      "/playback/start",
      { method: "POST", body: JSON.stringify(body) },
    );
    const sessionId = decision.playback_plan?.session_id ?? decision.session_id;
    if (decision.playback_plan && sessionId) registerSessionMutations(sessionId, "installation");
    return decision;
  },
}));
vi.mock("../lifecycle-v2", () => ({
  replanV2: async (config: PlayerConfig, sessionId: string, body: unknown) => {
    const { playerFetch } = await import("../player-fetch");
    return playerFetch({ ...config, apiBaseUrl: "/api/v2" }, `/playback/${sessionId}/replan`, {
      method: "POST",
      body: JSON.stringify(body),
    });
  },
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

function jsonResponse(body: unknown, init: ResponseInit = {}) {
  return new Response(JSON.stringify(body), {
    status: 200,
    headers: { "Content-Type": "application/json" },
    ...init,
  });
}

afterEach(() => {
  resetCodecDetectionForTests();
  resetSessionMutations();
  forgetBandwidthEstimate();
  vi.restoreAllMocks();
  vi.unstubAllGlobals();
});

const replanBase = {
  plan: fixturePlanV3(),
  playbackAttemptId: "attempt-0123456789",
  replanRequestId: "replan-0123456789",
  planAttemptId: "plan-attempt-0123456789",
  qualityPreference: "auto",
  positionSeconds: 120,
  attemptedPlanKeys: [],
  attemptCount: 1,
  clientCapabilities: fixtureClientCapabilitiesV3(),
  clientPlaybackContext: fixtureClientPlaybackContextV3(),
};

describe("buildReplanRequestV3", () => {
  it("echoes the plan's identity so the server can detect a stale plan", () => {
    expect(buildReplanRequestV3({ ...replanBase, operation: "track_change" })).toMatchObject({
      protocol_version: 3,
      operation: "track_change",
      failed_plan_id: "plan:0123456789abcdef",
      plan_attempt_key: "v3:0123456789abcdef",
      position_seconds: 120,
    });
  });

  // A replan that sends `client_features` replaces the negotiated list, so a
  // replan which advertised less than the start did would silently withdraw the
  // promise the server gates the invalidation command on — including the
  // reconciliation capability.
  it("re-advertises the same features a start negotiated", () => {
    expect(
      buildReplanRequestV3({
        ...replanBase,
        operation: "failure_recovery",
        extraClientFeatures: VIDEO_CLIENT_FEATURES_V3,
      }).client_features,
    ).toEqual([
      "playback_plan_v3",
      "plan_invalidated_v1",
      "marker_thumbnails_v1",
      "paused_timeout_v1",
      "multipart_item_timeline_v1",
    ]);
  });

  it("clears the subtitle selection when the subtitle override is null", () => {
    const plan = fixturePlanV3({
      selected_tracks: {
        audio: { id: "file:7:audio:0", index: 0 },
        subtitle: { id: "file:7:subtitle:2", index: 2 },
      },
    });

    const body = buildReplanRequestV3({
      ...replanBase,
      plan,
      operation: "track_change",
      subtitle: null,
    });

    expect(body.selected_tracks).not.toHaveProperty("subtitle");
    expect(body.selected_tracks.audio).toEqual({ id: "file:7:audio:0", index: 0 });
  });

  it("carries the loop guard and the failure classification on a recovery", () => {
    const body = buildReplanRequestV3({
      ...replanBase,
      operation: "failure_recovery",
      attemptedPlanKeys: ["v3:aaaaaaaaaaaaaaaa"],
      attemptCount: 2,
      failure: { classification: "decoder_error", message: "no decoder" },
    });

    expect(body).toMatchObject({
      operation: "failure_recovery",
      attempted_plan_keys: ["v3:aaaaaaaaaaaaaaaa"],
      attempt_count: 2,
      failure: { classification: "decoder_error", message: "no decoder" },
    });
  });
});

describe("usePlaybackSession version selection", () => {
  function stubStartBodies() {
    const startBodies: Array<Record<string, unknown>> = [];
    const fetchMock = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const url = String(input);
      if (url.endsWith("/playback/start")) {
        const body = JSON.parse(String(init?.body)) as Record<string, unknown>;
        startBodies.push(body);
        return jsonResponse(
          {
            protocol_version: 3,
            server_features: ["playback_plan_v3"],
            outcome: "playable",
            session_id: "session-1",
            playback_plan: fixturePlanV3({
              requested_media_file_id: (body.file_id as number) ?? 7,
            }),
          },
          { status: 201 },
        );
      }
      if (url.endsWith("/playback/route-events")) return new Response(null, { status: 202 });
      if (init?.method === "DELETE") return new Response(null, { status: 204 });
      throw new Error(`Unexpected request: ${url}`);
    });
    vi.stubGlobal("fetch", fetchMock);
    return startBodies;
  }

  it("tells the server to start the viewer's pick and leaves Auto disarmed", async () => {
    const startBodies = stubStartBodies();

    const { result, unmount } = renderHook(
      () =>
        usePlaybackSession(
          "request-1",
          [],
          [],
          7,
          0,
          false,
          "auto",
          null,
          undefined,
          null,
          undefined,
          undefined,
          true,
        ),
      { wrapper },
    );

    await waitFor(() => expect(result.current.plan).not.toBeNull());
    expect(startBodies[0]).toMatchObject({ file_id: 7, file_selection: "explicit" });
    // The version menu reads this: an explicit pick must not show Auto checked.
    expect(result.current.autoFallback).toBe(false);

    unmount();
  });

  it("keeps Auto checked and the selection server-owned for an Auto start", async () => {
    const startBodies = stubStartBodies();

    const { result, unmount } = renderHook(
      () => usePlaybackSession("request-1", [], [], 7, 0, false, "auto"),
      { wrapper },
    );

    await waitFor(() => expect(result.current.plan).not.toBeNull());
    expect(startBodies[0]).toMatchObject({ file_id: 7, file_selection: "auto" });
    expect(result.current.autoFallback).toBe(true);

    unmount();
  });

  // An explicit pick takes away the server's licence to substitute, so a
  // refusal has to reach the viewer as a refusal: the error card is what
  // points them at the version list.
  it("surfaces a refused explicit start instead of substituting", async () => {
    const startBodies: Array<Record<string, unknown>> = [];
    const fetchMock = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const url = String(input);
      if (url.endsWith("/playback/start")) {
        startBodies.push(JSON.parse(String(init?.body)) as Record<string, unknown>);
        return jsonResponse({
          protocol_version: 3,
          server_features: ["playback_plan_v3"],
          outcome: "terminal",
          session_id: "session-1",
          terminal: { reason: "no_alternate_version", message: "", retryable: true },
        });
      }
      if (url.endsWith("/playback/route-events")) return new Response(null, { status: 202 });
      if (init?.method === "DELETE") return new Response(null, { status: 204 });
      throw new Error(`Unexpected request: ${url}`);
    });
    vi.stubGlobal("fetch", fetchMock);

    const { result, unmount } = renderHook(
      () =>
        usePlaybackSession(
          "request-1",
          [],
          [],
          7,
          0,
          false,
          "auto",
          null,
          undefined,
          null,
          undefined,
          undefined,
          true,
        ),
      { wrapper },
    );

    await waitFor(() => expect(result.current.error).toBeTruthy());
    expect(result.current.error).toContain("Try another version");
    // No silent second attempt: the refusal is the answer.
    expect(startBodies).toHaveLength(1);
    expect(result.current.errorReason).toBe("no_alternate_version");

    unmount();
  });
});

describe("usePlaybackSession quality changes", () => {
  it("rolls back a rejected quality and keeps it out of later replans", async () => {
    const plan = fixturePlanV3();
    let replanCount = 0;
    const fetchMock = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const url = String(input);
      if (url.endsWith("/playback/start")) {
        return jsonResponse(
          {
            protocol_version: 3,
            server_features: ["playback_plan_v3"],
            outcome: "playable",
            session_id: "session-1",
            playback_plan: plan,
          },
          { status: 201 },
        );
      }
      if (url.endsWith("/playback/session-1/replan")) {
        replanCount += 1;
        if (replanCount === 1) {
          return jsonResponse({ message: "temporary failure" }, { status: 500 });
        }
        return jsonResponse({
          protocol_version: 3,
          server_features: ["playback_plan_v3"],
          outcome: "playable",
          session_id: "session-1",
          playback_plan: fixturePlanV3({
            plan_id: "plan:fedcba9876543210",
            plan_attempt_key: "v3:fedcba9876543210",
          }),
        });
      }
      if (url.endsWith("/playback/route-events")) {
        return new Response(null, { status: 202 });
      }
      if (init?.method === "DELETE") {
        return jsonResponse({ outcome: "stopped" });
      }
      throw new Error(`Unexpected request: ${url}`);
    });
    vi.stubGlobal("fetch", fetchMock);
    const { result, unmount } = renderHook(
      () => usePlaybackSession("request-1", [], [], 7, 0, false, "original"),
      { wrapper },
    );

    await waitFor(() => expect(result.current.plan).not.toBeNull());
    expect(result.current.qualityPreference).toBe("original");

    act(() => result.current.changeQuality("720p", 120));
    await waitFor(() => {
      expect(result.current.replanning).toBe(false);
      expect(result.current.qualityPreference).toBe("original");
      expect(result.current.error).toBeTruthy();
    });

    act(() => {
      // Deliberately not awaited: these tests drive the replan manually so the
      // promise must not block `act` on a queued/in-flight replan.
      void result.current.refreshSubtitles(120);
    });
    await waitFor(() => expect(replanCount).toBe(2));

    const replanBodies = fetchMock.mock.calls
      .filter(([url]) => String(url).endsWith("/playback/session-1/replan"))
      .map(([, init]) => JSON.parse(String(init?.body)) as { quality_preference: string });
    expect(replanBodies.map((body) => body.quality_preference)).toEqual(["720p", "original"]);

    const startBody = JSON.parse(
      String(
        fetchMock.mock.calls.find(([url]) => String(url).endsWith("/playback/start"))?.[1]?.body,
      ),
    ) as Record<string, unknown>;
    expect(startBody.quality_preference).toBe("auto");

    unmount();
  });

  it("replans Auto with the lower estimate a stall step-down recorded", async () => {
    const plan = fixturePlanV3();
    const fetchMock = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const url = String(input);
      if (url.endsWith("/playback/start")) {
        return jsonResponse(
          {
            protocol_version: 3,
            server_features: ["playback_plan_v3"],
            outcome: "playable",
            session_id: "session-1",
            playback_plan: plan,
          },
          { status: 201 },
        );
      }
      if (url.endsWith("/playback/session-1/replan")) {
        return jsonResponse({
          protocol_version: 3,
          server_features: ["playback_plan_v3"],
          outcome: "playable",
          session_id: "session-1",
          playback_plan: fixturePlanV3({
            plan_id: "plan:fedcba9876543210",
            plan_attempt_key: "v3:fedcba9876543210",
          }),
        });
      }
      if (url.endsWith("/playback/route-events")) {
        return new Response(null, { status: 202 });
      }
      if (init?.method === "DELETE") {
        return jsonResponse({ outcome: "stopped" });
      }
      throw new Error(`Unexpected request: ${url}`);
    });
    vi.stubGlobal("fetch", fetchMock);
    const bodiesTo = (suffix: string) =>
      fetchMock.mock.calls
        .filter(([url]) => String(url).endsWith(suffix))
        .map(([, init]) => JSON.parse(String(init?.body)) as Record<string, unknown>);

    // The viewer's saved maximum is 8 Mbps.
    const { result, unmount } = renderHook(
      () => usePlaybackSession("request-1", [], [], 7, 0, false, "auto", 8_000),
      { wrapper },
    );
    await waitFor(() => expect(result.current.plan).not.toBeNull());
    // Nothing was measured yet, so Auto starts without an estimate.
    expect(bodiesTo("/playback/start")[0]).not.toHaveProperty("bandwidth_estimate_kbps");
    expect(bodiesTo("/playback/start")[0]?.bandwidth_cap_kbps).toBe(8_000);

    // What VideoPlayer does when Auto keeps stalling: record the lower
    // estimate, then replan Auto.
    recordObservedBandwidthLimitKbps(4_200);
    act(() => result.current.changeQuality("auto", 120));
    await waitFor(() => expect(bodiesTo("/playback/session-1/replan")).toHaveLength(1));
    expect(bodiesTo("/playback/session-1/replan")[0]).toMatchObject({
      operation: "quality_change",
      quality_preference: "auto",
      bandwidth_estimate_kbps: 4_200,
      bandwidth_cap_kbps: 8_000,
    });
    await waitFor(() => expect(result.current.replanning).toBe(false));

    // The cap stays the viewer's own saved maximum on a fixed quality too.
    act(() => result.current.changeQuality("720p", 130));
    await waitFor(() => expect(bodiesTo("/playback/session-1/replan")).toHaveLength(2));
    expect(bodiesTo("/playback/session-1/replan")[1]).toMatchObject({
      quality_preference: "720p",
      bandwidth_cap_kbps: 8_000,
    });

    unmount();
  });

  it("replans active playback when the network tier changes cap or quality", async () => {
    let planCount = 0;
    const fetchMock = sessionFetch(() => {
      planCount += 1;
      return jsonResponse(
        playable(
          "session-1",
          fixturePlanV3({
            plan_id: `plan:tier-${planCount}`,
            plan_attempt_key: `v3:tier-${planCount}`,
          }),
        ),
      );
    }, fixturePlanV3());
    vi.stubGlobal("fetch", fetchMock);
    const bodiesTo = (suffix: string) =>
      fetchMock.mock.calls
        .filter(([url]) => String(url).endsWith(suffix))
        .map(([, init]) => JSON.parse(String(init?.body)) as Record<string, unknown>);

    const { result, rerender, unmount } = renderHook(
      ({
        quality,
        cap,
        tier,
      }: {
        quality: string;
        cap: number | null;
        tier: "unmetered" | "metered" | "low_data";
      }) =>
        usePlaybackSession(
          "request-1",
          [],
          [],
          7,
          0,
          false,
          quality,
          cap,
          undefined,
          undefined,
          undefined,
          undefined,
          true,
          "always",
          false,
          tier,
        ),
      {
        wrapper,
        initialProps: {
          quality: "auto",
          cap: 10_000 as number | null,
          tier: "metered" as "unmetered" | "metered" | "low_data",
        },
      },
    );
    await waitFor(() => expect(result.current.plan).not.toBeNull());
    expect(bodiesTo("/playback/start")[0]?.bandwidth_cap_kbps).toBe(10_000);

    // Settings resolving on the same tier must not trigger a replan.
    rerender({ quality: "auto", cap: 12_000, tier: "metered" });
    await Promise.resolve();
    expect(bodiesTo("/playback/session-1/replan")).toHaveLength(0);

    // Enabling Data Saver lowers the active cap from 10 Mbps to 2 Mbps.
    rerender({ quality: "auto", cap: 2_000, tier: "low_data" });
    await waitFor(() => expect(bodiesTo("/playback/session-1/replan")).toHaveLength(1));
    expect(bodiesTo("/playback/session-1/replan")[0]).toMatchObject({
      operation: "quality_change",
      quality_preference: "auto",
      bandwidth_cap_kbps: 2_000,
    });
    await waitFor(() => expect(result.current.replanning).toBe(false));

    // A manual quality pick stays in place while a later tier change updates the cap.
    act(() => result.current.changeQuality("720p", 90));
    await waitFor(() => expect(bodiesTo("/playback/session-1/replan")).toHaveLength(2));
    await waitFor(() => expect(result.current.replanning).toBe(false));

    rerender({ quality: "auto", cap: null, tier: "unmetered" });
    await waitFor(() => expect(bodiesTo("/playback/session-1/replan")).toHaveLength(3));
    expect(bodiesTo("/playback/session-1/replan")[2]).toMatchObject({
      operation: "quality_change",
      quality_preference: "720p",
    });
    expect(bodiesTo("/playback/session-1/replan")[2]).not.toHaveProperty("bandwidth_cap_kbps");

    unmount();
  });

  it("preserves a queued track pick when the network tier changes during an in-flight replan", async () => {
    let resolveFirstReplan!: (response: Response) => void;
    let replanCount = 0;
    const fetchMock = sessionFetch(() => {
      replanCount += 1;
      if (replanCount === 1) {
        return new Promise<Response>((resolve) => {
          resolveFirstReplan = resolve;
        });
      }
      return jsonResponse(
        playable(
          "session-1",
          fixturePlanV3({
            plan_id: `plan:track-tier-${replanCount}`,
            plan_attempt_key: `v3:track-tier-${replanCount}`,
          }),
        ),
      );
    }, fixturePlanV3());
    vi.stubGlobal("fetch", fetchMock);
    const bodiesTo = (suffix: string) =>
      fetchMock.mock.calls
        .filter(([url]) => String(url).endsWith(suffix))
        .map(([, init]) => JSON.parse(String(init?.body)) as Record<string, unknown>);

    const { result, rerender, unmount } = renderHook(
      ({ cap, tier }: { cap: number | null; tier: "unmetered" | "metered" | "low_data" }) =>
        usePlaybackSession(
          "request-1",
          [],
          [],
          7,
          0,
          false,
          "auto",
          cap,
          undefined,
          undefined,
          undefined,
          undefined,
          true,
          "always",
          false,
          tier,
        ),
      {
        wrapper,
        initialProps: {
          cap: 10_000 as number | null,
          tier: "metered" as "unmetered" | "metered" | "low_data",
        },
      },
    );
    await waitFor(() => expect(result.current.plan).not.toBeNull());

    // Start an audio switch, then queue a subtitle switch behind it.
    act(() => result.current.switchAudioTrack(1, 30));
    await waitFor(() => expect(bodiesTo("/playback/session-1/replan")).toHaveLength(1));
    act(() => result.current.changeSubtitleTrack(2, 30));

    // Toggle Data Saver while the first replan is still in flight.
    rerender({ cap: 2_000, tier: "low_data" });

    // Resolving the first replan must dispatch the queued subtitle pick with the new 2 Mbps cap.
    act(() =>
      resolveFirstReplan(
        jsonResponse(
          playable(
            "session-1",
            fixturePlanV3({
              plan_id: "plan:track-tier-1",
              plan_attempt_key: "v3:track-tier-1",
            }),
          ),
        ),
      ),
    );
    await waitFor(() => expect(bodiesTo("/playback/session-1/replan")).toHaveLength(3));
    expect(bodiesTo("/playback/session-1/replan")[1]).toMatchObject({
      operation: "track_change",
      bandwidth_cap_kbps: 2_000,
      selected_tracks: { subtitle: { id: "", index: 2 } },
    });
    expect(bodiesTo("/playback/session-1/replan")[2]).toMatchObject({
      operation: "quality_change",
      bandwidth_cap_kbps: 2_000,
    });

    unmount();
  });

  it("retires the over-cap session when a stricter Data Saver replan is refused", async () => {
    const fetchMock = sessionFetch(
      () =>
        jsonResponse({
          protocol_version: 3,
          server_features: ["playback_plan_v3", "output_change_v1"],
          outcome: "transcoding_disabled",
          playback_plan: null,
          terminal: {
            reason: "transcoding_disabled",
            message: "Transcoding is disabled on this server.",
            retryable: false,
          },
        }),
      fixturePlanV3(),
    );
    vi.stubGlobal("fetch", fetchMock);

    const { result, rerender, unmount } = renderHook(
      ({ cap, tier }: { cap: number | null; tier: "unmetered" | "metered" | "low_data" }) =>
        usePlaybackSession(
          "request-1",
          [],
          [],
          7,
          0,
          false,
          "auto",
          cap,
          undefined,
          undefined,
          undefined,
          undefined,
          true,
          "always",
          false,
          tier,
        ),
      {
        wrapper,
        initialProps: {
          cap: 10_000 as number | null,
          tier: "metered" as "unmetered" | "metered" | "low_data",
        },
      },
    );
    await waitFor(() => expect(result.current.plan).not.toBeNull());

    rerender({ cap: 2_000, tier: "low_data" });
    await waitFor(() => expect(result.current.errorReason).toBe("transcoding_disabled"));
    expect(result.current.plan).toBeNull();
    expect(result.current.streamUrl).toBeNull();

    unmount();
  });
});

describe("usePlaybackSession initial bitmap subtitles", () => {
  it("retries a refused bitmap subtitle start without subtitles", async () => {
    const fallbackPlan = fixturePlanV3({ session_id: "session-2" });
    const startBodies: Array<Record<string, unknown>> = [];
    let replanCount = 0;
    const fetchMock = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const url = String(input);
      if (url.endsWith("/playback/start")) {
        startBodies.push(JSON.parse(String(init?.body)) as Record<string, unknown>);
        if (startBodies.length === 1) {
          return jsonResponse({
            protocol_version: 3,
            server_features: ["playback_plan_v3"],
            outcome: "terminal",
            session_id: "session-1",
            terminal: {
              reason: "hdr_transcode_unsupported",
              message: "Enable HDR transcoding to use this subtitle.",
            },
          });
        }
        return jsonResponse(
          {
            protocol_version: 3,
            server_features: ["playback_plan_v3"],
            outcome: "playable",
            session_id: "session-2",
            playback_plan: fallbackPlan,
          },
          { status: 201 },
        );
      }
      if (url.endsWith("/playback/session-2/replan")) {
        replanCount += 1;
        return jsonResponse({
          protocol_version: 3,
          server_features: ["playback_plan_v3"],
          outcome: "playable",
          session_id: "session-2",
          playback_plan: fixturePlanV3({
            session_id: "session-2",
            plan_id: `plan:replan-${replanCount}`,
          }),
        });
      }
      if (url.endsWith("/playback/route-events")) return new Response(null, { status: 202 });
      if (init?.method === "DELETE") return jsonResponse({ outcome: "stopped" });
      throw new Error(`Unexpected request: ${url}`);
    });
    vi.stubGlobal("fetch", fetchMock);

    const { result, unmount } = renderHook(
      () =>
        usePlaybackSession(
          "request-1",
          [],
          [],
          7,
          0,
          false,
          "auto",
          null,
          undefined,
          null,
          { 7: 0 },
          { 7: 0 },
        ),
      { wrapper },
    );

    await waitFor(() => expect(result.current.plan?.plan_id).toBe(fallbackPlan.plan_id));
    expect(startBodies).toHaveLength(2);
    expect(startBodies[0]).toMatchObject({ subtitle_track_index: 0 });
    expect(startBodies[1]).not.toHaveProperty("subtitle_track_index");
    expect(startBodies[0]?.playback_attempt_id).not.toBe(startBodies[1]?.playback_attempt_id);
    expect(result.current.planRevision).toBe(1);
    expect(result.current.error).toBeNull();
    expect(result.current.initialSubtitleErrorTitle).toBe("This HDR format can't be converted");
    expect(result.current.initialSubtitleError).toContain("dynamic range can't be converted");

    act(() => result.current.changeQuality("1080p", 30));
    await waitFor(() => expect(result.current.plan?.plan_id).toBe("plan:replan-1"));
    expect(result.current.initialSubtitleError).toContain("dynamic range can't be converted");

    act(() => result.current.changeSubtitleTrack(0, 45));
    await waitFor(() => expect(result.current.plan?.plan_id).toBe("plan:replan-2"));
    expect(result.current.initialSubtitleErrorTitle).toBeNull();
    expect(result.current.initialSubtitleError).toBeNull();
    unmount();
  });
});

describe("usePlaybackSession output capability changes", () => {
  function outputProbe(initialHDR: boolean) {
    let hdr = initialHDR;
    const listeners = new Set<() => void>();
    const query = {
      get matches() {
        return hdr;
      },
      addEventListener: (_: string, listener: () => void) => listeners.add(listener),
      removeEventListener: (_: string, listener: () => void) => listeners.delete(listener),
    };
    vi.stubGlobal("matchMedia", () => query);
    // Decode answers are probed independently of the media query, so move the
    // simulated decoder along with the output this fixture switches between.
    vi.spyOn(HTMLMediaElement.prototype, "canPlayType").mockImplementation((mime) =>
      hdr && mime === 'video/mp4; codecs="dvh1.08.06"' ? "probably" : "",
    );
    return (nextHDR: boolean) => {
      hdr = nextHDR;
      for (const listener of listeners) listener();
    };
  }

  it("replans an active HDR route with its tracks and paused state after moving to SDR", async () => {
    const setHDR = outputProbe(true);
    const audio = { id: "file:7:audio:1", index: 1 };
    const subtitle = { id: "file:7:subtitle:2", index: 2 };
    const initialPlan = fixturePlanV3({
      session_id: "session-hdr",
      selected_tracks: { audio, subtitle },
    });
    const replanBodies: Array<{
      operation: string;
      position_seconds: number;
      selected_tracks: { audio?: typeof audio; subtitle?: typeof subtitle };
      client_capabilities: { hdr: boolean };
    }> = [];
    let startCount = 0;
    const fetchMock = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const url = String(input);
      if (url.endsWith("/playback/start")) {
        startCount += 1;
        return jsonResponse({
          protocol_version: 3,
          server_features: ["playback_plan_v3", "output_change_v1"],
          outcome: "playable",
          session_id: "session-hdr",
          playback_plan: initialPlan,
        });
      }
      if (url.endsWith("/playback/session-hdr/replan")) {
        replanBodies.push(JSON.parse(String(init?.body)) as (typeof replanBodies)[number]);
        return jsonResponse({
          protocol_version: 3,
          server_features: ["playback_plan_v3", "output_change_v1"],
          outcome: "playable",
          session_id: "session-hdr",
          playback_plan: fixturePlanV3({
            session_id: "session-hdr",
            plan_id: "plan:outputchanged001",
            plan_attempt_key: "v3:outputchanged001",
            selected_tracks: { audio, subtitle },
          }),
        });
      }
      if (url.endsWith("/playback/route-events")) return new Response(null, { status: 202 });
      if (init?.method === "DELETE") return jsonResponse({ outcome: "stopped" });
      throw new Error(`Unexpected request: ${url}`);
    });
    vi.stubGlobal("fetch", fetchMock);

    const { result, unmount } = renderHook(
      () => usePlaybackSession("request-1", [], [], 7, 0, false, "auto"),
      { wrapper },
    );
    await waitFor(() => expect(result.current.sessionId).toBe("session-hdr"));
    act(() => {
      result.current.updatePlaybackState(300, true);
      result.current.updatePlaybackState(321, false);
    });

    act(() => setHDR(false));

    await waitFor(() => expect(result.current.plan?.plan_id).toBe("plan:outputchanged001"));
    expect(startCount).toBe(1);
    expect(replanBodies).toHaveLength(1);
    expect(replanBodies[0]).toMatchObject({
      operation: "output_change",
      position_seconds: 321,
      selected_tracks: { audio, subtitle },
      client_capabilities: { hdr: false },
    });
    expect(result.current.sessionId).toBe("session-hdr");
    expect(result.current.shouldAutoPlay).toBe(false);
    unmount();
  });

  it("uses the latest capabilities when an output change queues behind another replan", async () => {
    const setHDR = outputProbe(true);
    let resolveFirstReplan: ((response: Response) => void) | undefined;
    const firstReplanResponse = new Promise<Response>((resolve) => {
      resolveFirstReplan = resolve;
    });
    const replanBodies: Array<{
      operation: string;
      position_seconds: number;
      client_capabilities: { hdr: boolean };
    }> = [];
    const fetchMock = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const url = String(input);
      if (url.endsWith("/playback/start")) {
        return jsonResponse({
          protocol_version: 3,
          server_features: ["playback_plan_v3", "output_change_v1"],
          outcome: "playable",
          session_id: "session-hdr",
          playback_plan: fixturePlanV3({ session_id: "session-hdr" }),
        });
      }
      if (url.endsWith("/playback/session-hdr/replan")) {
        replanBodies.push(JSON.parse(String(init?.body)) as (typeof replanBodies)[number]);
        if (replanBodies.length === 1) return firstReplanResponse;
        return jsonResponse({
          protocol_version: 3,
          server_features: ["playback_plan_v3", "output_change_v1"],
          outcome: "playable",
          session_id: "session-hdr",
          playback_plan: fixturePlanV3({
            session_id: "session-hdr",
            plan_id: "plan:queuedoutput0001",
            plan_attempt_key: "v3:queuedoutput0001",
          }),
        });
      }
      if (url.endsWith("/playback/route-events")) return new Response(null, { status: 202 });
      if (init?.method === "DELETE") return jsonResponse({ outcome: "stopped" });
      throw new Error(`Unexpected request: ${url}`);
    });
    vi.stubGlobal("fetch", fetchMock);

    const { result, unmount } = renderHook(
      () => usePlaybackSession("request-1", [], [], 7, 0, false, "auto"),
      { wrapper },
    );
    await waitFor(() => expect(result.current.sessionId).toBe("session-hdr"));

    act(() => {
      // Deliberately not awaited: these tests drive the replan manually so the
      // promise must not block `act` on a queued/in-flight replan.
      void result.current.refreshSubtitles(120);
    });
    await waitFor(() => expect(replanBodies).toHaveLength(1));
    act(() => setHDR(false));
    act(() => {
      void result.current.reanchorSeek(555);
    });
    expect(replanBodies).toHaveLength(1);

    await act(async () => {
      resolveFirstReplan?.(
        jsonResponse({
          protocol_version: 3,
          server_features: ["playback_plan_v3", "output_change_v1"],
          outcome: "playable",
          session_id: "session-hdr",
          playback_plan: fixturePlanV3({
            session_id: "session-hdr",
            plan_id: "plan:trackrefresh0001",
            plan_attempt_key: "v3:trackrefresh0001",
          }),
        }),
      );
      await firstReplanResponse;
    });

    await waitFor(() => expect(replanBodies).toHaveLength(2));
    expect(replanBodies[1]).toMatchObject({
      operation: "output_change",
      position_seconds: 555,
      client_capabilities: { hdr: false },
    });
    unmount();
  });

  it("keeps the active plan when an output refresh request fails", async () => {
    const setHDR = outputProbe(true);
    const stoppedSessions: string[] = [];
    const fetchMock = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const url = String(input);
      if (url.endsWith("/playback/start")) {
        return jsonResponse({
          protocol_version: 3,
          server_features: ["playback_plan_v3", "output_change_v1"],
          outcome: "playable",
          session_id: "session-hdr",
          playback_plan: fixturePlanV3({ session_id: "session-hdr" }),
        });
      }
      if (url.endsWith("/playback/session-hdr/replan")) {
        return jsonResponse({ error: "temporary failure" }, { status: 503 });
      }
      if (url.endsWith("/playback/route-events")) return new Response(null, { status: 202 });
      if (init?.method === "DELETE") {
        stoppedSessions.push(url);
        return jsonResponse({ outcome: "stopped" });
      }
      throw new Error(`Unexpected request: ${url}`);
    });
    vi.stubGlobal("fetch", fetchMock);

    const { result, unmount } = renderHook(
      () => usePlaybackSession("request-1", [], [], 7, 0, false, "auto"),
      { wrapper },
    );
    await waitFor(() => expect(result.current.sessionId).toBe("session-hdr"));
    const activePlan = result.current.plan;

    act(() => setHDR(false));

    await waitFor(() => expect(result.current.replanning).toBe(false));
    expect(result.current.plan).toBe(activePlan);
    expect(result.current.sessionId).toBe("session-hdr");
    expect(result.current.error).toBeNull();
    expect(stoppedSessions).toEqual([]);
    unmount();
  });

  it("resumes a queued quality change at a seek made while it waited", async () => {
    let resolveFirstReplan: ((response: Response) => void) | undefined;
    const firstReplanResponse = new Promise<Response>((resolve) => {
      resolveFirstReplan = resolve;
    });
    const replanBodies: Array<{ quality_preference: string; position_seconds: number }> = [];
    const fetchMock = sessionFetch((init) => {
      replanBodies.push(JSON.parse(String(init?.body)) as (typeof replanBodies)[number]);
      if (replanBodies.length === 1) return firstReplanResponse;
      return jsonResponse(playable("session-1"));
    });
    vi.stubGlobal("fetch", fetchMock);

    const { result, unmount } = renderSession();
    await waitFor(() => expect(result.current.sessionId).toBe("session-1"));

    act(() => result.current.changeQuality("720p", 120));
    await waitFor(() => expect(replanBodies).toHaveLength(1));
    act(() => result.current.changeQuality("480p", 121));
    act(() => result.current.reportSeek(30));

    await act(async () => {
      resolveFirstReplan?.(jsonResponse(playable("session-1")));
      await firstReplanResponse;
    });

    await waitFor(() => expect(replanBodies).toHaveLength(2));
    expect(replanBodies[1]).toMatchObject({ quality_preference: "480p", position_seconds: 30 });
    unmount();
  });
});

describe("usePlaybackSession replay revision", () => {
  it("bumps only when a new session starts at the beginning", async () => {
    let sessionCount = 0;
    const fetchMock = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const url = String(input);
      if (url.endsWith("/playback/start")) {
        const body = JSON.parse(String(init?.body)) as { start_position?: number };
        sessionCount += 1;
        const position = body.start_position ?? 0;
        return jsonResponse(
          {
            protocol_version: 3,
            server_features: ["playback_plan_v3"],
            outcome: "playable",
            session_id: `session-${sessionCount}`,
            playback_plan: fixturePlanV3({
              session_id: `session-${sessionCount}`,
              timeline: { ...fixturePlanV3().timeline, player_start_seconds: position },
            }),
          },
          { status: 201 },
        );
      }
      if (url.endsWith("/playback/route-events")) return new Response(null, { status: 202 });
      if (init?.method === "DELETE") return jsonResponse({ outcome: "stopped" });
      throw new Error(`Unexpected request: ${url}`);
    });
    vi.stubGlobal("fetch", fetchMock);

    const { result, rerender, unmount } = renderHook(
      ({
        requestKey,
        initialPosition,
        forceInitialPosition,
      }: {
        requestKey: string;
        initialPosition: number;
        forceInitialPosition: boolean;
      }) =>
        usePlaybackSession(requestKey, [], [], 7, initialPosition, forceInitialPosition, "auto"),
      {
        wrapper,
        initialProps: {
          requestKey: "episode-1",
          initialPosition: 120,
          forceInitialPosition: false,
        },
      },
    );
    await waitFor(() => expect(result.current.sessionId).toBe("session-1"));
    expect(result.current.replayRevision).toBe(0);

    // A resume at a non-zero position is a continuation, not a replay.
    rerender({ requestKey: "episode-2", initialPosition: 240, forceInitialPosition: false });
    await waitFor(() => expect(result.current.sessionId).toBe("session-2"));
    expect(result.current.replayRevision).toBe(0);

    // A new session at the beginning is a replay.
    rerender({ requestKey: "episode-3", initialPosition: 0, forceInitialPosition: true });
    await waitFor(() => expect(result.current.sessionId).toBe("session-3"));
    expect(result.current.replayRevision).toBe(1);

    unmount();
  });
});

describe("usePlaybackSession version switches", () => {
  it("clears and stops the previous session when a replacement start request fails", async () => {
    const startBodies: Array<{ playback_attempt_id: string; start_position?: number }> = [];
    const stoppedSessions: string[] = [];
    const fetchMock = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const url = String(input);
      if (url.endsWith("/playback/start")) {
        const body = JSON.parse(String(init?.body)) as {
          playback_attempt_id: string;
          start_position?: number;
        };
        startBodies.push(body);
        if (startBodies.length === 2) {
          return jsonResponse(
            { error: "internal_error", message: "replacement failed" },
            { status: 500 },
          );
        }
        return jsonResponse(
          {
            protocol_version: 3,
            server_features: ["playback_plan_v3"],
            outcome: "playable",
            session_id: "session-1",
            playback_plan: fixturePlanV3(),
          },
          { status: 201 },
        );
      }
      if (url.endsWith("/playback/route-events")) return new Response(null, { status: 202 });
      if (init?.method === "DELETE") {
        stoppedSessions.push(url);
        return jsonResponse({ outcome: "stopped" });
      }
      throw new Error(`Unexpected request: ${url}`);
    });
    vi.stubGlobal("fetch", fetchMock);

    const { result, unmount } = renderHook(
      () => usePlaybackSession("request-1", [], [], 7, 0, false, "auto"),
      { wrapper },
    );
    await waitFor(() => expect(result.current.plan).not.toBeNull());

    act(() => result.current.switchVersion(99, 0));
    await waitFor(() => expect(startBodies).toHaveLength(2));
    await waitFor(() => expect(result.current.sessionId).toBeNull());
    const originalStart = startBodies[0];
    const replacementStart = startBodies[1];
    if (!originalStart || !replacementStart) throw new Error("expected two start requests");
    expect(replacementStart.start_position).toBe(0);
    expect(replacementStart.playback_attempt_id).not.toBe(originalStart.playback_attempt_id);
    expect(result.current.plan).toBeNull();
    expect(result.current.streamUrl).toBeNull();
    expect(result.current.sessionId).toBeNull();
    expect(result.current.error).toContain("could not start playback");
    expect(stoppedSessions).toEqual(["/api/v2/playback/session-1"]);

    unmount();
  });

  it("sets pendingSwitchFileId optimistically and clears it when the new plan lands", async () => {
    const startBodies: Array<{ file_id: number }> = [];
    const fetchMock = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const url = String(input);
      if (url.endsWith("/playback/start")) {
        const body = JSON.parse(String(init?.body)) as { file_id: number };
        startBodies.push(body);
        return jsonResponse(
          {
            protocol_version: 3,
            server_features: ["playback_plan_v3"],
            outcome: "playable",
            session_id: `session-${startBodies.length}`,
            playback_plan: fixturePlanV3({
              session_id: `session-${startBodies.length}`,
              plan_id: `plan:switch-${startBodies.length}`,
              requested_media_file_id: body.file_id,
              effective_media_file_id: body.file_id,
            }),
          },
          { status: 201 },
        );
      }
      if (url.endsWith("/playback/route-events")) return new Response(null, { status: 202 });
      if (init?.method === "DELETE") return new Response(null, { status: 204 });
      throw new Error(`Unexpected request: ${url}`);
    });
    vi.stubGlobal("fetch", fetchMock);

    const { result, unmount } = renderHook(
      () => usePlaybackSession("request-1", [], [], 7, 0, false, "auto"),
      { wrapper },
    );
    await waitFor(() => expect(result.current.plan).not.toBeNull());
    expect(result.current.pendingSwitchFileId).toBeNull();

    act(() => result.current.switchVersion(99, 0));
    // Set synchronously, before the replacement plan lands.
    expect(result.current.pendingSwitchFileId).toBe(99);
    expect(result.current.replacing).toBe(true);

    await waitFor(() => expect(result.current.mediaFileId).toBe(99));
    expect(result.current.pendingSwitchFileId).toBeNull();
    expect(result.current.replacing).toBe(false);
    expect(startBodies.map((body) => body.file_id)).toEqual([7, 99]);

    unmount();
  });

  it("carries the current audio track identity into a version-switch start", async () => {
    const startBodies: Array<Record<string, unknown>> = [];
    const fetchMock = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const url = String(input);
      if (url.endsWith("/playback/start")) {
        const body = JSON.parse(String(init?.body)) as Record<string, unknown>;
        startBodies.push(body);
        return jsonResponse(
          {
            protocol_version: 3,
            server_features: ["playback_plan_v3"],
            outcome: "playable",
            session_id: `session-${startBodies.length}`,
            playback_plan: fixturePlanV3({
              session_id: `session-${startBodies.length}`,
              plan_id: `plan:switch-${startBodies.length}`,
              requested_media_file_id: (body.file_id as number) ?? 7,
              effective_media_file_id: (body.file_id as number) ?? 7,
            }),
          },
          { status: 201 },
        );
      }
      if (url.endsWith("/playback/route-events")) return new Response(null, { status: 202 });
      if (init?.method === "DELETE") return new Response(null, { status: 204 });
      throw new Error(`Unexpected request: ${url}`);
    });
    vi.stubGlobal("fetch", fetchMock);

    const { result, unmount } = renderHook(
      () => usePlaybackSession("request-1", [], [], 7, 0, false, "auto", null, undefined, 2),
      { wrapper },
    );
    await waitFor(() => expect(result.current.plan).not.toBeNull());
    // The initial start sends the mount-time audio ordinal.
    expect(startBodies[0]).toMatchObject({ file_id: 7, audio_track_index: 2 });

    act(() => result.current.switchVersion(99, 120));
    await waitFor(() => expect(startBodies).toHaveLength(2));
    const replacement = startBodies[1]!;
    expect(replacement.file_id).toBe(99);
    // The replacement start carries the current plan's file-bound audio identity
    // (remapped by family server-side) and drops the mount-time ordinal, which
    // is meaningless for the new file, in favor of the carried identity.
    expect(replacement.carried_audio_track_id).toBe("file:7:audio:0");
    expect(replacement).not.toHaveProperty("audio_track_index");

    unmount();
  });

  it("marks a version-switch start as an explicit file selection", async () => {
    const startBodies: Array<Record<string, unknown>> = [];
    const fetchMock = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const url = String(input);
      if (url.endsWith("/playback/start")) {
        const body = JSON.parse(String(init?.body)) as Record<string, unknown>;
        startBodies.push(body);
        return jsonResponse(
          {
            protocol_version: 3,
            server_features: ["playback_plan_v3"],
            outcome: "playable",
            session_id: `session-${startBodies.length}`,
            playback_plan: fixturePlanV3({
              session_id: `session-${startBodies.length}`,
              plan_id: `plan:switch-${startBodies.length}`,
              requested_media_file_id: (body.file_id as number) ?? 7,
              effective_media_file_id: (body.file_id as number) ?? 7,
            }),
          },
          { status: 201 },
        );
      }
      if (url.endsWith("/playback/route-events")) return new Response(null, { status: 202 });
      if (init?.method === "DELETE") return new Response(null, { status: 204 });
      throw new Error(`Unexpected request: ${url}`);
    });
    vi.stubGlobal("fetch", fetchMock);

    const { result, unmount } = renderHook(
      () => usePlaybackSession("request-1", [], [], 7, 0, false, "auto"),
      { wrapper },
    );
    await waitFor(() => expect(result.current.plan).not.toBeNull());
    // The auto-selected initial start declares the server-owned choice.
    expect(startBodies[0]).toMatchObject({ file_id: 7, file_selection: "auto" });

    act(() => result.current.switchVersion(99, 0));
    await waitFor(() => expect(startBodies).toHaveLength(2));
    // A version switch is always an explicit user action.
    expect(startBodies[1]).toMatchObject({ file_id: 99, file_selection: "explicit" });

    unmount();
  });

  it("bumps transportRevision when a version switch collapses to the playing effective file", async () => {
    // A collapsed virtual row: the server resolves the newly requested catalog
    // row (99) to the same concrete candidate (7) the outgoing plan already
    // plays, so effective_media_file_id and stream.url are unchanged. The
    // requested identity still changed, which means the mounted element holds
    // the old session's stream; the transport revision must bump so the player
    // tears it down and re-attaches.
    const startBodies: Array<Record<string, unknown>> = [];
    const fetchMock = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const url = String(input);
      if (url.endsWith("/playback/start")) {
        const body = JSON.parse(String(init?.body)) as Record<string, unknown>;
        startBodies.push(body);
        const requested = (body.file_id as number) ?? 7;
        return jsonResponse(
          {
            protocol_version: 3,
            server_features: ["playback_plan_v3"],
            outcome: "playable",
            session_id: `session-${startBodies.length}`,
            playback_plan: fixturePlanV3({
              session_id: `session-${startBodies.length}`,
              plan_id: `plan:switch-${startBodies.length}`,
              requested_media_file_id: requested,
              // The collapsed row resolves to the already-playing candidate.
              effective_media_file_id: 7,
            }),
          },
          { status: 201 },
        );
      }
      if (url.endsWith("/playback/route-events")) return new Response(null, { status: 202 });
      if (init?.method === "DELETE") return new Response(null, { status: 204 });
      throw new Error(`Unexpected request: ${url}`);
    });
    vi.stubGlobal("fetch", fetchMock);

    const { result, unmount } = renderHook(
      () => usePlaybackSession("request-1", [], [], 7, 0, false, "auto"),
      { wrapper },
    );
    await waitFor(() => expect(result.current.plan).not.toBeNull());
    expect(result.current.transportRevision).toBe(1);

    act(() => result.current.switchVersion(99, 0));
    await waitFor(() => expect(result.current.plan?.requested_media_file_id).toBe(99));

    expect(result.current.planRevision).toBe(2);
    expect(result.current.mediaFileId).toBe(7);
    expect(result.current.transportRevision).toBe(2);

    unmount();
  });

  it("coalesces a rapid second version click to the latest target", async () => {
    const startBodies: Array<{ file_id: number; start_position?: number }> = [];
    let releaseFirstSwitch: ((response: Response) => void) | undefined;
    const firstSwitchResponse = new Promise<Response>((resolve) => {
      releaseFirstSwitch = resolve;
    });
    const fetchMock = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const url = String(input);
      if (url.endsWith("/playback/start")) {
        const body = JSON.parse(String(init?.body)) as { file_id: number; start_position?: number };
        startBodies.push(body);
        if (startBodies.length === 2) {
          // Hold the first switch open so the second click lands while it is
          // still in flight.
          return firstSwitchResponse;
        }
        return jsonResponse(
          {
            protocol_version: 3,
            server_features: ["playback_plan_v3"],
            outcome: "playable",
            session_id: `session-${startBodies.length}`,
            playback_plan: fixturePlanV3({
              session_id: `session-${startBodies.length}`,
              plan_id: `plan:switch-${startBodies.length}`,
              requested_media_file_id: body.file_id,
              effective_media_file_id: body.file_id,
            }),
          },
          { status: 201 },
        );
      }
      if (url.endsWith("/playback/route-events")) return new Response(null, { status: 202 });
      if (init?.method === "DELETE") return new Response(null, { status: 204 });
      throw new Error(`Unexpected request: ${url}`);
    });
    vi.stubGlobal("fetch", fetchMock);

    const { result, unmount } = renderHook(
      () => usePlaybackSession("request-1", [], [], 7, 0, false, "auto"),
      { wrapper },
    );
    await waitFor(() => expect(result.current.plan).not.toBeNull());

    act(() => result.current.switchVersion(99, 15));
    await waitFor(() => expect(startBodies).toHaveLength(2));
    // The second click lands while the first switch is still in flight.
    act(() => result.current.switchVersion(123, 347));
    expect(startBodies).toHaveLength(2);
    expect(result.current.pendingSwitchFileId).toBe(123);

    await act(async () => {
      releaseFirstSwitch?.(
        jsonResponse({
          protocol_version: 3,
          server_features: ["playback_plan_v3"],
          outcome: "playable",
          session_id: "session-2",
          playback_plan: fixturePlanV3({
            session_id: "session-2",
            plan_id: "plan:switch-2",
            requested_media_file_id: 99,
            effective_media_file_id: 99,
          }),
        }),
      );
      await firstSwitchResponse;
    });

    // The coalesced switch to the latest target runs immediately after.
    await waitFor(() => expect(startBodies).toHaveLength(3));
    expect(startBodies.map((body) => body.file_id)).toEqual([7, 99, 123]);
    // The first switch seeks to where its click was; the chained one must use
    // the live position at second-click time, not the first click's closure
    // position (15).
    expect(startBodies[1]?.start_position).toBe(15);
    expect(startBodies[2]?.start_position).toBe(347);
    await waitFor(() => expect(result.current.mediaFileId).toBe(123));
    expect(result.current.pendingSwitchFileId).toBeNull();

    unmount();
  });

  it("refuses replans issued while a version switch is in flight", async () => {
    const startBodies: Array<{ file_id: number }> = [];
    const replanBodies: Array<{ operation: string }> = [];
    let releaseSwitch: ((response: Response) => void) | undefined;
    const switchResponse = new Promise<Response>((resolve) => {
      releaseSwitch = resolve;
    });
    const fetchMock = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const url = String(input);
      if (url.endsWith("/playback/start")) {
        const body = JSON.parse(String(init?.body)) as { file_id: number };
        startBodies.push(body);
        if (startBodies.length === 2) {
          // Hold the switch open so replans land while it is rebuilding the
          // session.
          return switchResponse;
        }
        return jsonResponse(
          {
            protocol_version: 3,
            server_features: ["playback_plan_v3"],
            outcome: "playable",
            session_id: "session-1",
            playback_plan: fixturePlanV3(),
          },
          { status: 201 },
        );
      }
      if (url.endsWith("/replan")) {
        replanBodies.push(JSON.parse(String(init?.body)) as { operation: string });
        return jsonResponse({
          protocol_version: 3,
          server_features: ["playback_plan_v3"],
          outcome: "playable",
          session_id: "session-2",
          playback_plan: fixturePlanV3({
            session_id: "session-2",
            plan_id: "plan:switch-2",
            plan_attempt_key: "v3:switch-2",
            requested_media_file_id: 99,
            effective_media_file_id: 99,
          }),
        });
      }
      if (url.endsWith("/playback/route-events")) return new Response(null, { status: 202 });
      if (init?.method === "DELETE") return new Response(null, { status: 204 });
      throw new Error(`Unexpected request: ${url}`);
    });
    vi.stubGlobal("fetch", fetchMock);

    const { result, unmount } = renderHook(
      () => usePlaybackSession("request-1", [], [], 7, 0, false, "auto"),
      { wrapper },
    );
    await waitFor(() => expect(result.current.plan).not.toBeNull());

    act(() => result.current.switchVersion(99, 0));
    await waitFor(() => expect(startBodies).toHaveLength(2));
    expect(result.current.replacing).toBe(true);

    // A stale render, the realtime channel and the output-capability effect
    // can all try to replan while the switch is rebuilding the session. Each
    // would be built from the outgoing plan but stamped with the sequence the
    // switch just took, so its response could overwrite the replacement plan.
    // All must be refused.
    act(() => {
      result.current.switchAudioTrack(2, 120);
      result.current.changeQuality("1080p", 130);
      void result.current.reanchorSeek(140);
    });
    expect(replanBodies).toEqual([]);

    await act(async () => {
      releaseSwitch?.(
        jsonResponse({
          protocol_version: 3,
          server_features: ["playback_plan_v3"],
          outcome: "playable",
          session_id: "session-2",
          playback_plan: fixturePlanV3({
            session_id: "session-2",
            plan_id: "plan:switch-2",
            plan_attempt_key: "v3:switch-2",
            requested_media_file_id: 99,
            effective_media_file_id: 99,
            stream: { ...fixturePlanV3().stream, url: "/stream/session-2/master.m3u8" },
            source: { ...fixturePlanV3().source, media_file_id: 99 },
          }),
        }),
      );
      await switchResponse;
    });

    await waitFor(() => expect(result.current.mediaFileId).toBe(99));
    expect(result.current.plan?.plan_id).toBe("plan:switch-2");
    // The refused seek replays against the settled replacement plan, and the
    // held audio pick is re-resolved against it instead of being discarded.
    // The quality intent is not a track pick and stays dropped.
    await waitFor(() => expect(replanBodies).toHaveLength(2));
    expect(replanBodies[0]).toMatchObject({ operation: "seek_reanchor", position_seconds: 140 });
    expect(replanBodies[1]).toMatchObject({ operation: "track_change" });

    // Once the switch settles the fence lifts and replans flow again.
    act(() => {
      void result.current.reanchorSeek(150);
    });
    await waitFor(() => expect(replanBodies).toHaveLength(3));

    unmount();
  });

  it("drops a mid-switch seek when its switch fails", async () => {
    const replanBodies: Array<Record<string, unknown>> = [];
    let startCount = 0;
    let releaseSwitch: ((response: Response) => void) | null = null;
    const fetchMock = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const url = String(input);
      if (url.endsWith("/playback/start")) {
        startCount += 1;
        if (startCount === 1) {
          return jsonResponse(
            {
              protocol_version: 3,
              server_features: ["playback_plan_v3"],
              outcome: "playable",
              session_id: "session-1",
              playback_plan: fixturePlanV3(),
            },
            { status: 201 },
          );
        }
        // Hold the version switch open so the seek lands while it is
        // demonstrably pending, then fail it on release.
        return new Promise<Response>((resolve) => {
          releaseSwitch = resolve;
        });
      }
      if (url.endsWith("/replan")) {
        replanBodies.push(JSON.parse(String(init?.body)) as Record<string, unknown>);
        return jsonResponse({
          protocol_version: 3,
          server_features: ["playback_plan_v3"],
          outcome: "playable",
          session_id: "session-1",
          playback_plan: fixturePlanV3(),
        });
      }
      if (url.endsWith("/playback/route-events")) return new Response(null, { status: 202 });
      if (init?.method === "DELETE") return new Response(null, { status: 204 });
      throw new Error(`Unexpected request: ${url}`);
    });
    vi.stubGlobal("fetch", fetchMock);

    const { result, unmount } = renderHook(
      () => usePlaybackSession("request-1", [], [], 7, 0, false, "auto"),
      { wrapper },
    );
    await waitFor(() => expect(result.current.plan).not.toBeNull());

    act(() => {
      void (async () => {
        await result.current.switchVersion(99, 0);
      })();
    });
    // The second start is in flight — the switch is demonstrably pending.
    await waitFor(() => expect(startCount).toBe(2));
    expect(result.current.replacing).toBe(true);
    // The seek lands while switchingRef owns the session, so it is
    // remembered rather than issued.
    act(() => {
      void result.current.reanchorSeek(140);
    });
    expect(replanBodies.filter((b) => b.operation === "seek_reanchor")).toHaveLength(0);
    // Fail the switch: the remembered seek must be discarded with it.
    await act(async () => {
      releaseSwitch!(
        jsonResponse(
          {
            protocol_version: 3,
            server_features: ["playback_plan_v3"],
            outcome: "terminal",
            session_id: null,
            terminal: { reason: "source_unavailable", message: "gone", retryable: false },
          },
          { status: 200 },
        ),
      );
    });
    await waitFor(() => expect(result.current.error).not.toBeNull());
    // The failed switch retires its session and surfaces an error; the
    // remembered seek must not replan against whatever lands next.
    expect(replanBodies.filter((b) => b.operation === "seek_reanchor")).toHaveLength(0);
    unmount();
  });

  it("ignores a stale declared push in the same tick as a verified one", async () => {
    const verifiedTracks = [
      { codec: "eac3", channels: 6, layout: "5.1", language: "eng", default: true },
    ];
    const declaredTracks = [
      { codec: "eac3", channels: 6, layout: "5.1", language: "eng", default: true },
      { codec: "ac3", channels: 6, layout: "5.1", language: "spa", default: false },
    ];
    const fetchMock = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const url = String(input);
      if (url.endsWith("/playback/start")) {
        return jsonResponse(
          {
            protocol_version: 3,
            server_features: ["playback_plan_v3"],
            outcome: "playable",
            session_id: "session-1",
            playback_plan: fixturePlanV3({
              inventory_status: "declared",
              audio_tracks: declaredTracks,
            }),
          },
          { status: 201 },
        );
      }
      if (url.endsWith("/playback/route-events")) return new Response(null, { status: 202 });
      if (init?.method === "DELETE") return new Response(null, { status: 204 });
      throw new Error(`Unexpected request: ${url}`);
    });
    vi.stubGlobal("fetch", fetchMock);

    const { result, unmount } = renderHook(
      () => usePlaybackSession("request-1", [], [], 7, 0, false, "auto"),
      { wrapper },
    );
    await waitFor(() => expect(result.current.plan).not.toBeNull());
    expect(result.current.audioInventoryProvisional).toBe(true);

    // Verified and declared pushes arriving in the same tick — before React
    // renders — must still leave the verified list in place.
    act(() => {
      result.current.applyCommittedSource(
        { effectiveMediaFileId: 7, effectiveVirtualUri: null, inventoryStatus: "verified" },
        verifiedTracks,
      );
      result.current.applyCommittedSource(
        { effectiveMediaFileId: 7, effectiveVirtualUri: null, inventoryStatus: "declared" },
        declaredTracks,
      );
    });

    expect(result.current.planAudioTracks).toEqual(verifiedTracks);
    expect(result.current.audioInventoryProvisional).toBe(false);
    unmount();
  });

  it("keeps declared inventory usable after a same-file candidate rotation", async () => {
    const candidateA = [
      { codec: "eac3", channels: 6, layout: "5.1", language: "eng", default: true },
    ];
    const candidateB = [
      { codec: "ac3", channels: 6, layout: "5.1", language: "spa", default: true },
    ];
    const fetchMock = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const url = String(input);
      if (url.endsWith("/playback/start")) {
        return jsonResponse(
          {
            protocol_version: 3,
            server_features: ["playback_plan_v3"],
            outcome: "playable",
            session_id: "session-1",
            playback_plan: fixturePlanV3({
              inventory_status: "verified",
              inventory_provenance: "verified",
              audio_tracks: candidateA,
              effective_virtual_uri: "virtual://movie/x?result=A",
            }),
          },
          { status: 201 },
        );
      }
      if (url.endsWith("/playback/route-events")) return new Response(null, { status: 202 });
      if (init?.method === "DELETE") return new Response(null, { status: 204 });
      throw new Error(`Unexpected request: ${url}`);
    });
    vi.stubGlobal("fetch", fetchMock);

    const { result, unmount } = renderHook(
      () => usePlaybackSession("request-1", [], [], 7, 0, false, "auto"),
      { wrapper },
    );
    await waitFor(() => expect(result.current.plan).not.toBeNull());
    expect(result.current.audioInventoryProvisional).toBe(false);

    // The serve layer rotates to candidate B under the same file id. Verified
    // evidence for A must not suppress B's declared inventory.
    act(() =>
      result.current.applyCommittedSource(
        {
          effectiveMediaFileId: 7,
          effectiveVirtualUri: "virtual://movie/x?result=B",
          inventoryStatus: "declared",
        },
        candidateB,
      ),
    );
    expect(result.current.planAudioTracks).toEqual(candidateB);
    expect(result.current.audioInventoryProvisional).toBe(true);
    unmount();
  });

  it("stamps a verified subtitle anchor with the payload identity across rotation", async () => {
    const subtitleA: SubtitleInventoryItemV3 = {
      track_id: "file:7:subtitle:0",
      combined_index: 0,
      source: "embedded",
      codec: "subrip",
      language: "eng",
      forced: false,
      default: false,
      hearing_impaired: false,
      delivery: "sidecar",
      url: "/stream/session-1/subtitles/0.vtt?file_id=7",
    };
    const subtitleB = {
      ...subtitleA,
      track_id: "file:7:subtitle:9",
      combined_index: 9,
      language: "spa",
    };
    const fetchMock = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const url = String(input);
      if (url.endsWith("/playback/start")) {
        return jsonResponse(
          {
            protocol_version: 3,
            server_features: ["playback_plan_v3"],
            outcome: "playable",
            session_id: "session-1",
            playback_plan: fixturePlanV3({
              inventory_status: "declared",
              effective_virtual_uri: "virtual://movie/x?result=A",
              subtitle: { mode: "off", inventory: [] },
            }),
          },
          { status: 201 },
        );
      }
      if (url.endsWith("/playback/route-events")) return new Response(null, { status: 202 });
      if (init?.method === "DELETE") return new Response(null, { status: 204 });
      throw new Error(`Unexpected request: ${url}`);
    });
    vi.stubGlobal("fetch", fetchMock);

    const { result, unmount } = renderHook(
      () => usePlaybackSession("request-1", [], [], 7, 0, false, "auto"),
      { wrapper },
    );
    await waitFor(() => expect(result.current.plan).not.toBeNull());

    // Rotation to B plus verified B inventory (audio + subtitle) in one
    // tick, then a stale declared B push in the same tick: the subtitle
    // anchor must carry B's URI so the stale push is suppressed, not applied.
    // A serve-layer rotation first arrives as a source commit, then its
    // verified inventory follows on the same socket.
    act(() => {
      result.current.applyCommittedSource(
        {
          effectiveMediaFileId: 7,
          effectiveVirtualUri: "virtual://movie/x?result=B",
          inventoryStatus: "declared",
        },
        [],
      );
      result.current.applyInventoryUpdate({
        session_id: "session-1",
        inventory_revision: "inv:b-verified",
        inventory_status: "verified",
        effective_media_file_id: 7,
        effective_virtual_uri: "virtual://movie/x?result=B",
        audio_tracks: [
          { codec: "ac3", channels: 6, layout: "5.1", language: "spa", default: true },
        ],
        subtitle_inventory: [subtitleB],
      });
      result.current.applyInventoryUpdate({
        session_id: "session-1",
        inventory_revision: "inv:b-declared-stale",
        inventory_status: "declared",
        effective_media_file_id: 7,
        effective_virtual_uri: "virtual://movie/x?result=B",
        audio_tracks: [],
        subtitle_inventory: [subtitleA],
      });
    });

    expect(result.current.effectiveVirtualUri).toBe("virtual://movie/x?result=B");
    expect(result.current.subtitleUrls).toHaveLength(1);
    expect(result.current.subtitleUrls[0]?.language).toBe("spa");
    expect(result.current.subtitleInventoryProvisional).toBe(false);
    expect(result.current.audioInventoryProvisional).toBe(false);
    unmount();
  });

  it("populates the track menus from an offered release without moving the transport", async () => {
    const offeredAudio = [
      { codec: "eac3", channels: 6, layout: "5.1", language: "eng", default: true },
    ];
    const offeredSubtitle: SubtitleInventoryItemV3 = {
      track_id: "file:7:subtitle:4",
      combined_index: 4,
      source: "embedded",
      codec: "subrip",
      language: "eng",
      forced: false,
      default: false,
      hearing_impaired: false,
      delivery: "sidecar",
      url: "/stream/session-1/subtitles/4.vtt?file_id=7",
    };
    let replanCalls = 0;
    const fetchMock = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const url = String(input);
      if (url.endsWith("/playback/start")) {
        return jsonResponse(
          {
            protocol_version: 3,
            server_features: ["playback_plan_v3"],
            outcome: "playable",
            session_id: "session-1",
            playback_plan: fixturePlanV3({
              inventory_status: "declared",
              effective_virtual_uri: "virtual://movie/x?result=8376",
              audio_tracks: [],
              subtitle: { mode: "off", inventory: [] },
            }),
          },
          { status: 201 },
        );
      }
      if (url.endsWith("/replan")) {
        replanCalls += 1;
        throw new Error("an offered-release fold must not replan");
      }
      if (url.endsWith("/playback/route-events")) return new Response(null, { status: 202 });
      if (init?.method === "DELETE") return new Response(null, { status: 204 });
      throw new Error(`Unexpected request: ${url}`);
    });
    vi.stubGlobal("fetch", fetchMock);

    const { result, unmount } = renderHook(
      () => usePlaybackSession("request-1", [], [], 7, 0, false, "auto"),
      { wrapper },
    );
    await waitFor(() => expect(result.current.plan).not.toBeNull());
    const transportBefore = result.current.transportRevision;
    const planRevisionBefore = result.current.planRevision;
    const sessionBefore = result.current.sessionId;
    expect(result.current.planAudioTracks).toEqual([]);

    // The pinned candidate vanished: the server offers the row's current
    // listing as display data keyed on the row, not on the playing candidate.
    act(() =>
      result.current.applyInventoryUpdate({
        session_id: "session-1",
        inventory_revision: "inv:offered-7398",
        inventory_status: "verified",
        effective_media_file_id: 7,
        offered_virtual_uri: "virtual://movie/x?result=7398",
        audio_tracks: offeredAudio,
        subtitle_inventory: [offeredSubtitle],
      }),
    );

    // The menus show what the row offers now...
    expect(result.current.planAudioTracks).toEqual(offeredAudio);
    expect(result.current.subtitleUrls).toHaveLength(1);
    expect(result.current.subtitleUrls[0]?.language).toBe("eng");
    expect(result.current.audioInventoryProvisional).toBe(false);
    expect(result.current.subtitleInventoryProvisional).toBe(false);
    // ...while the transport, session and revisions never move.
    expect(result.current.effectiveVirtualUri).toBe("virtual://movie/x?result=8376");
    expect(result.current.mediaFileId).toBe(7);
    expect(result.current.transportRevision).toBe(transportBefore);
    expect(result.current.planRevision).toBe(planRevisionBefore);
    expect(result.current.sessionId).toBe(sessionBefore);
    expect(replanCalls).toBe(0);
    unmount();
  });

  it("starts the offered release with the picked audio identity", async () => {
    const offeredAudio = [
      {
        codec: "eac3",
        channels: 6,
        layout: "5.1",
        language: "eng",
        default: true,
        track_id: "file:7:audio:0",
      },
    ];
    const startBodies: Array<Record<string, unknown>> = [];
    let replanCalls = 0;
    const fetchMock = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const url = String(input);
      if (url.endsWith("/playback/start")) {
        const body = JSON.parse(String(init?.body)) as Record<string, unknown>;
        startBodies.push(body);
        const offeredStart = startBodies.length > 1;
        return jsonResponse(
          {
            protocol_version: 3,
            server_features: ["playback_plan_v3"],
            outcome: "playable",
            session_id: offeredStart ? "session-2" : "session-1",
            playback_plan: fixturePlanV3({
              session_id: offeredStart ? "session-2" : "session-1",
              inventory_status: "declared",
              effective_virtual_uri: offeredStart
                ? "virtual://movie/x?result=7398"
                : "virtual://movie/x?result=8376",
              audio_tracks: offeredStart ? offeredAudio : [],
              selected_tracks: { audio: { id: "file:7:audio:0", index: 0 } },
              subtitle: { mode: "off", inventory: [] },
            }),
          },
          { status: 201 },
        );
      }
      if (url.endsWith("/replan")) {
        replanCalls += 1;
        throw new Error("an offered-release track pick must not send a generic recovery");
      }
      if (url.endsWith("/playback/route-events")) return new Response(null, { status: 202 });
      if (init?.method === "DELETE") return new Response(null, { status: 204 });
      throw new Error(`Unexpected request: ${url}`);
    });
    vi.stubGlobal("fetch", fetchMock);

    const { result, unmount } = renderHook(
      () => usePlaybackSession("request-1", [], [], 7, 0, false, "auto"),
      { wrapper },
    );
    await waitFor(() => expect(result.current.plan).not.toBeNull());

    act(() =>
      result.current.applyInventoryUpdate({
        session_id: "session-1",
        inventory_revision: "inv:offered-7398",
        inventory_status: "verified",
        effective_media_file_id: 7,
        offered_virtual_uri: "virtual://movie/x?result=7398",
        audio_tracks: offeredAudio,
        subtitle_inventory: [],
      }),
    );
    act(() => result.current.switchAudioTrack(0, 42));

    await waitFor(() => expect(startBodies).toHaveLength(2));
    // The pick belongs to a release the transport is not playing. The start
    // names the row, asks for a fresh link, carries the position, and carries
    // the offered track identity — a generic recovery names none of those.
    expect(startBodies[1]).toMatchObject({
      file_id: 7,
      start_position: 42,
      file_selection: "auto",
      offered_virtual_uri: "virtual://movie/x?result=7398",
      force_relink: true,
      carried_audio_track_id: "file:7:audio:0",
    });
    expect(replanCalls).toBe(0);
    await waitFor(() =>
      expect(result.current.effectiveVirtualUri).toBe("virtual://movie/x?result=7398"),
    );
    unmount();
  });

  it("restores live inventory when a previously folded revision retires an offer", async () => {
    const liveAudio = [
      {
        codec: "aac",
        channels: 2,
        layout: "stereo",
        language: "eng",
        default: true,
        track_id: "file:7:audio:0",
      },
      {
        codec: "eac3",
        channels: 6,
        layout: "5.1",
        language: "fra",
        default: false,
        track_id: "file:7:audio:1",
      },
    ];
    const offeredAudio = [
      {
        codec: "eac3",
        channels: 6,
        layout: "5.1",
        language: "deu",
        default: true,
        track_id: "file:7:audio:0",
      },
    ];
    let startCalls = 0;
    const replanBodies: Array<Record<string, unknown>> = [];
    vi.stubGlobal(
      "fetch",
      vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
        const url = String(input);
        if (url.endsWith("/playback/start")) {
          startCalls += 1;
          return jsonResponse(
            {
              protocol_version: 3,
              server_features: ["playback_plan_v3"],
              outcome: "playable",
              session_id: "session-1",
              playback_plan: fixturePlanV3({
                effective_virtual_uri: "virtual://movie/x?result=A",
                audio_tracks: liveAudio,
                selected_tracks: { audio: { id: "file:7:audio:0", index: 0 } },
                inventory_status: "declared",
              }),
            },
            { status: 201 },
          );
        }
        if (url.endsWith("/playback/session-1/replan")) {
          replanBodies.push(JSON.parse(String(init?.body)) as Record<string, unknown>);
          return jsonResponse({
            protocol_version: 3,
            server_features: ["playback_plan_v3"],
            outcome: "playable",
            session_id: "session-1",
            playback_plan: fixturePlanV3({
              plan_id: "plan:live-recovered",
              plan_attempt_key: "v3:live-recovered",
              effective_virtual_uri: "virtual://movie/x?result=A",
              audio_tracks: liveAudio,
              selected_tracks: { audio: { id: "file:7:audio:1", index: 1 } },
            }),
          });
        }
        if (url.endsWith("/playback/route-events")) return new Response(null, { status: 202 });
        if (init?.method === "DELETE") return new Response(null, { status: 204 });
        throw new Error(`Unexpected request: ${url}`);
      }),
    );

    const { result, unmount } = renderHook(
      () => usePlaybackSession("request-1", [], [], 7, 0, false, "auto"),
      { wrapper },
    );
    await waitFor(() => expect(result.current.plan).not.toBeNull());

    // Fold the live inventory first, then replace it with an offer. The later
    // packet repeats the already-folded live revision: retirement must still
    // restore the live tracks instead of clearing only the offer marker and
    // returning at the revision gate.
    act(() =>
      result.current.applyInventoryUpdate({
        session_id: "session-1",
        inventory_revision: "inv:live-A",
        inventory_status: "verified",
        effective_media_file_id: 7,
        effective_virtual_uri: "virtual://movie/x?result=A",
        audio_tracks: liveAudio,
        subtitle_inventory: [],
      }),
    );
    act(() =>
      result.current.applyInventoryUpdate({
        session_id: "session-1",
        inventory_revision: "inv:offered-C",
        inventory_status: "verified",
        effective_media_file_id: 7,
        offered_virtual_uri: "virtual://movie/x?result=C",
        audio_tracks: offeredAudio,
        subtitle_inventory: [],
      }),
    );
    expect(result.current.planAudioTracks).toEqual(offeredAudio);

    act(() =>
      result.current.applyInventoryUpdate({
        session_id: "session-1",
        inventory_revision: "inv:live-A",
        inventory_status: "verified",
        effective_media_file_id: 7,
        effective_virtual_uri: "virtual://movie/x?result=A",
        audio_tracks: liveAudio,
        subtitle_inventory: [],
      }),
    );
    expect(result.current.planAudioTracks).toEqual(liveAudio);
    // The switch carries the viewer's click position. A progress sample from
    // before the click must not move the replacement back to it.
    act(() => result.current.updatePlaybackState(4, true));
    act(() => result.current.switchAudioTrack(1, 10));
    await waitFor(() => expect(replanBodies).toHaveLength(1));
    expect(replanBodies[0]).toMatchObject({
      operation: "track_change",
      position_seconds: 10,
      selected_tracks: { audio: { id: "file:7:audio:1", index: 1 } },
    });
    expect(startCalls).toBe(1);
    unmount();
  });

  it("carries an offered subtitle identity and expresses subtitles off on restart", async () => {
    const offeredAudio = [
      {
        codec: "eac3",
        channels: 6,
        layout: "5.1",
        language: "eng",
        default: true,
        track_id: "file:7:audio:0",
      },
    ];
    const offeredSubtitle = fixtureSubtitleInventoryItemV3({
      track_id: "file:7:subtitle:4",
      combined_index: 4,
      language: "eng",
      label: "English",
      url: "/stream/session-1/subtitles/4.vtt?file_id=7",
    });
    const startBodies: Array<Record<string, unknown>> = [];
    const fetchMock = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const url = String(input);
      if (url.endsWith("/playback/start")) {
        const body = JSON.parse(String(init?.body)) as Record<string, unknown>;
        startBodies.push(body);
        const session = `session-${startBodies.length}`;
        return jsonResponse(
          {
            protocol_version: 3,
            server_features: ["playback_plan_v3"],
            outcome: "playable",
            session_id: session,
            playback_plan: fixturePlanV3({
              session_id: session,
              inventory_status: "declared",
              effective_virtual_uri:
                startBodies.length === 1
                  ? "virtual://movie/x?result=8376"
                  : "virtual://movie/x?result=7398",
              audio_tracks: startBodies.length === 1 ? [] : offeredAudio,
              selected_tracks: { audio: { id: "file:7:audio:0", index: 0 } },
              subtitle: { mode: "off", inventory: [] },
            }),
          },
          { status: 201 },
        );
      }
      if (url.endsWith("/playback/route-events")) return new Response(null, { status: 202 });
      if (init?.method === "DELETE") return new Response(null, { status: 204 });
      throw new Error(`Unexpected request: ${url}`);
    });
    vi.stubGlobal("fetch", fetchMock);

    const { result, unmount } = renderHook(
      () => usePlaybackSession("request-1", [], [], 7, 0, false, "auto"),
      { wrapper },
    );
    await waitFor(() => expect(result.current.plan).not.toBeNull());

    act(() =>
      result.current.applyInventoryUpdate({
        session_id: "session-1",
        inventory_revision: "inv:offered-sub-1",
        inventory_status: "verified",
        effective_media_file_id: 7,
        offered_virtual_uri: "virtual://movie/x?result=7398",
        audio_tracks: offeredAudio,
        subtitle_inventory: [offeredSubtitle],
      }),
    );
    act(() => result.current.changeSubtitleTrack(4, 30));
    await waitFor(() => expect(startBodies).toHaveLength(2));
    expect(startBodies[1]).toMatchObject({
      file_id: 7,
      start_position: 30,
      file_selection: "auto",
      offered_virtual_uri: "virtual://movie/x?result=7398",
      force_relink: true,
      carried_audio_track_id: "file:7:audio:0",
      subtitle_track_index: 4,
      subtitle_track_id: "file:7:subtitle:4",
    });

    await waitFor(() => expect(result.current.sessionId).toBe("session-2"));
    act(() =>
      result.current.applyInventoryUpdate({
        session_id: "session-2",
        inventory_revision: "inv:offered-sub-2",
        inventory_status: "verified",
        effective_media_file_id: 7,
        offered_virtual_uri: "virtual://movie/x?result=9999",
        audio_tracks: offeredAudio,
        subtitle_inventory: [offeredSubtitle],
      }),
    );
    act(() => result.current.changeSubtitleTrack(null, 35));
    await waitFor(() => expect(startBodies).toHaveLength(3));
    expect(startBodies[2]).toMatchObject({
      file_id: 7,
      start_position: 35,
      offered_virtual_uri: "virtual://movie/x?result=9999",
      carried_audio_track_id: "file:7:audio:0",
    });
    expect(startBodies[2]).not.toHaveProperty("subtitle_track_index");
    expect(startBodies[2]).not.toHaveProperty("subtitle_track_id");
    unmount();
  });

  it("keeps the offered candidate through the bitmap-subtitle fallback", async () => {
    const offeredAudio = [
      {
        codec: "eac3",
        channels: 6,
        layout: "5.1",
        language: "eng",
        default: true,
        track_id: "file:7:audio:0",
      },
    ];
    const offeredBitmap = fixtureSubtitleInventoryItemV3({
      track_id: "file:7:subtitle:4",
      combined_index: 4,
      codec: "pgs",
      delivery: "burn_in_only",
      url: undefined,
    });
    const startBodies: Array<Record<string, unknown>> = [];
    const fetchMock = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const url = String(input);
      if (url.endsWith("/playback/start")) {
        const body = JSON.parse(String(init?.body)) as Record<string, unknown>;
        startBodies.push(body);
        if (startBodies.length === 1) {
          return jsonResponse(
            {
              protocol_version: 3,
              server_features: ["playback_plan_v3"],
              outcome: "playable",
              session_id: "session-1",
              playback_plan: fixturePlanV3({
                effective_virtual_uri: "virtual://movie/x?result=A",
                audio_tracks: offeredAudio,
                subtitle: { mode: "off", inventory: [] },
              }),
            },
            { status: 201 },
          );
        }
        if (startBodies.length === 2) {
          return jsonResponse({
            protocol_version: 3,
            server_features: ["playback_plan_v3"],
            outcome: "adaptation_unavailable",
            terminal: {
              reason: "subtitle_conversion_unsupported",
              message: "The selected subtitle cannot be burned in.",
              retryable: false,
            },
          });
        }
        return jsonResponse({
          protocol_version: 3,
          server_features: ["playback_plan_v3"],
          outcome: "playable",
          session_id: "session-2",
          playback_plan: fixturePlanV3({
            session_id: "session-2",
            effective_virtual_uri: "virtual://movie/x?result=7398",
            audio_tracks: offeredAudio,
            selected_tracks: { audio: { id: "file:7:audio:0", index: 0 } },
            subtitle: { mode: "off", inventory: [] },
          }),
        });
      }
      if (url.endsWith("/playback/route-events")) return new Response(null, { status: 202 });
      if (init?.method === "DELETE") return new Response(null, { status: 204 });
      throw new Error(`Unexpected request: ${url}`);
    });
    vi.stubGlobal("fetch", fetchMock);

    const { result, unmount } = renderHook(
      () => usePlaybackSession("request-1", [], [], 7, 0, false, "auto"),
      { wrapper },
    );
    await waitFor(() => expect(result.current.plan).not.toBeNull());
    act(() =>
      result.current.applyInventoryUpdate({
        session_id: "session-1",
        inventory_revision: "inv:offered-bitmap",
        inventory_status: "verified",
        effective_media_file_id: 7,
        offered_virtual_uri: "virtual://movie/x?result=7398",
        audio_tracks: offeredAudio,
        subtitle_inventory: [offeredBitmap],
      }),
    );
    act(() => result.current.changeSubtitleTrack(4, 30));
    await waitFor(() => expect(startBodies).toHaveLength(3));
    expect(startBodies[1]).toMatchObject({
      file_id: 7,
      offered_virtual_uri: "virtual://movie/x?result=7398",
      subtitle_track_index: 4,
      subtitle_track_id: "file:7:subtitle:4",
    });
    // The subtitle-free retry still belongs to the offered candidate.
    expect(startBodies[2]).toMatchObject({
      file_id: 7,
      offered_virtual_uri: "virtual://movie/x?result=7398",
    });
    expect(startBodies[2]).not.toHaveProperty("subtitle_track_index");
    expect(startBodies[2]).not.toHaveProperty("subtitle_track_id");
    unmount();
  });

  it("does not run the bitmap fallback for an unavailable offered candidate", async () => {
    const offeredAudio = [
      {
        codec: "eac3",
        channels: 6,
        layout: "5.1",
        language: "eng",
        default: true,
        track_id: "file:7:audio:0",
      },
    ];
    const offeredBitmap = fixtureSubtitleInventoryItemV3({
      track_id: "file:7:subtitle:4",
      combined_index: 4,
      codec: "pgs",
      delivery: "burn_in_only",
      url: undefined,
    });
    let starts = 0;
    const fetchMock = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const url = String(input);
      if (url.endsWith("/playback/start")) {
        starts += 1;
        if (starts === 1) {
          return jsonResponse(
            {
              protocol_version: 3,
              server_features: ["playback_plan_v3"],
              outcome: "playable",
              session_id: "session-1",
              playback_plan: fixturePlanV3({
                effective_virtual_uri: "virtual://movie/x?result=A",
                audio_tracks: offeredAudio,
                subtitle: { mode: "off", inventory: [] },
              }),
            },
            { status: 201 },
          );
        }
        return jsonResponse({
          protocol_version: 3,
          server_features: ["playback_plan_v3"],
          outcome: "adaptation_unavailable",
          terminal: {
            reason: "offered_release_unavailable",
            message: "The offered release is no longer available.",
            retryable: true,
          },
        });
      }
      if (url.endsWith("/playback/route-events")) return new Response(null, { status: 202 });
      if (init?.method === "DELETE") return new Response(null, { status: 204 });
      throw new Error(`Unexpected request: ${url}`);
    });
    vi.stubGlobal("fetch", fetchMock);
    const { result, unmount } = renderHook(
      () => usePlaybackSession("request-1", [], [], 7, 0, false, "auto"),
      { wrapper },
    );
    await waitFor(() => expect(result.current.plan).not.toBeNull());
    act(() =>
      result.current.applyInventoryUpdate({
        session_id: "session-1",
        inventory_revision: "inv:offered-bitmap-unavailable",
        inventory_status: "verified",
        effective_media_file_id: 7,
        offered_virtual_uri: "virtual://movie/x?result=7398",
        audio_tracks: offeredAudio,
        subtitle_inventory: [offeredBitmap],
      }),
    );
    act(() => result.current.changeSubtitleTrack(4, 30));
    await waitFor(() => expect(starts).toBe(2));
    await new Promise((resolve) => setTimeout(resolve, 20));
    expect(starts).toBe(2);
    unmount();
  });

  it("folds a mid-switch seek into a chained switch without a competing replan", async () => {
    const startBodies: Array<{ file_id: number; start_position?: number }> = [];
    const replanBodies: Array<Record<string, unknown>> = [];
    const releases: Array<(response: Response) => void> = [];
    const switchGate = (resolve: (response: Response) => void) => {
      releases.push(resolve);
    };
    let switchCount = 0;
    const fetchMock = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const url = String(input);
      if (url.endsWith("/playback/start")) {
        const body = JSON.parse(String(init?.body)) as { file_id: number; start_position?: number };
        startBodies.push(body);
        if (startBodies.length >= 2) {
          switchCount += 1;
          const gate = new Promise<Response>(switchGate);
          if (switchCount === 1) {
            // Hold the first switch open: queue a chained switch and seeks.
            return gate;
          }
          return gate;
        }
        return jsonResponse(
          {
            protocol_version: 3,
            server_features: ["playback_plan_v3"],
            outcome: "playable",
            session_id: "session-1",
            playback_plan: fixturePlanV3(),
          },
          { status: 201 },
        );
      }
      if (url.endsWith("/replan")) {
        replanBodies.push(JSON.parse(String(init?.body)) as Record<string, unknown>);
        return jsonResponse({
          protocol_version: 3,
          server_features: ["playback_plan_v3"],
          outcome: "playable",
          session_id: "session-2",
          playback_plan: fixturePlanV3({
            session_id: "session-2",
            plan_id: "plan:switch-99",
            plan_attempt_key: "v3:switch-99",
            requested_media_file_id: 99,
            effective_media_file_id: 99,
          }),
        });
      }
      if (url.endsWith("/playback/route-events")) return new Response(null, { status: 202 });
      if (init?.method === "DELETE") return new Response(null, { status: 204 });
      throw new Error(`Unexpected request: ${url}`);
    });
    vi.stubGlobal("fetch", fetchMock);

    const { result, unmount } = renderHook(
      () => usePlaybackSession("request-1", [], [], 7, 0, false, "auto"),
      { wrapper },
    );
    await waitFor(() => expect(result.current.plan).not.toBeNull());

    // First switch to 98 stays pending; queue a chained switch to 99 while a
    // seek lands mid-flight.
    act(() => result.current.switchVersion(98, 0));
    await waitFor(() => expect(startBodies).toHaveLength(2));
    act(() => {
      result.current.switchVersion(99, 300);
      void result.current.reanchorSeek(140);
      void result.current.reanchorSeek(150);
    });

    // Release the first switch: a fresh latest-wins target replaces the old
    // queued one, so the chained switch must start at the remembered 150.
    await act(async () => {
      releases[0]!(
        jsonResponse(
          {
            protocol_version: 3,
            server_features: ["playback_plan_v3"],
            outcome: "playable",
            session_id: "session-2",
            playback_plan: fixturePlanV3({
              session_id: "session-2",
              plan_id: "plan:switch-98",
              plan_attempt_key: "v3:switch-98",
              requested_media_file_id: 98,
              effective_media_file_id: 98,
            }),
          },
          { status: 201 },
        ),
      );
    });
    await waitFor(() => expect(startBodies).toHaveLength(3));
    // The chained switch carries the latest remembered seek, not the older
    // queued switch position.
    expect(startBodies[2]).toMatchObject({ file_id: 99, start_position: 150 });
    // Settle the chained switch, then prove no competing replan raced it:
    // the fold replaces the replan, it does not precede one.
    await act(async () => {
      releases[1]!(
        jsonResponse(
          {
            protocol_version: 3,
            server_features: ["playback_plan_v3"],
            outcome: "playable",
            session_id: "session-3",
            playback_plan: fixturePlanV3({
              session_id: "session-3",
              plan_id: "plan:switch-99",
              plan_attempt_key: "v3:switch-99",
              requested_media_file_id: 99,
              effective_media_file_id: 99,
            }),
          },
          { status: 201 },
        ),
      );
    });
    await waitFor(() => expect(result.current.mediaFileId).toBe(99));
    // The chained switch settled with replacing cleared; any racing replay
    // would have issued a replan by now.
    await waitFor(() => expect(result.current.replacing).toBe(false));
    expect(replanBodies).toHaveLength(0);
    unmount();
  });

  it("ignores a committed source rotation while a version switch is replacing", async () => {
    const planAudioTracks = [
      { codec: "eac3", channels: 6, layout: "5.1", language: "eng", default: true },
      { codec: "ac3", channels: 6, layout: "5.1", language: "spa", default: false },
    ];
    const startBodies: Array<{ file_id: number }> = [];
    let releaseSwitch: ((response: Response) => void) | undefined;
    const switchResponse = new Promise<Response>((resolve) => {
      releaseSwitch = resolve;
    });
    const fetchMock = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const url = String(input);
      if (url.endsWith("/playback/start")) {
        const body = JSON.parse(String(init?.body)) as { file_id: number };
        startBodies.push(body);
        if (startBodies.length === 2) {
          // Hold the switch open so the rotation lands while it rebuilds.
          return switchResponse;
        }
        return jsonResponse(
          {
            protocol_version: 3,
            server_features: ["playback_plan_v3"],
            outcome: "playable",
            session_id: "session-1",
            playback_plan: fixturePlanV3({
              effective_media_file_id: 7,
              effective_virtual_uri: "virtual://movie/x?result=A",
              audio_tracks: planAudioTracks,
            }),
          },
          { status: 201 },
        );
      }
      if (url.endsWith("/playback/route-events")) return new Response(null, { status: 202 });
      if (init?.method === "DELETE") return new Response(null, { status: 204 });
      throw new Error(`Unexpected request: ${url}`);
    });
    vi.stubGlobal("fetch", fetchMock);

    const { result, unmount } = renderHook(
      () => usePlaybackSession("request-1", [], [], 7, 0, false, "auto"),
      { wrapper },
    );
    await waitFor(() => expect(result.current.plan).not.toBeNull());

    act(() => result.current.switchVersion(99, 0));
    await waitFor(() => expect(startBodies).toHaveLength(2));
    expect(result.current.replacing).toBe(true);

    // The outgoing transport rotates to another release while the switch is
    // still in flight. Its identity and inventory must not be written under the
    // pending switch.
    act(() =>
      result.current.applyCommittedSource(
        {
          effectiveMediaFileId: 8,
          effectiveVirtualUri: "virtual://movie/x?result=B",
          inventoryStatus: "declared",
        },
        [{ codec: "eac3", channels: 6, layout: "5.1", language: "deu", default: true }],
      ),
    );

    expect(result.current.mediaFileId).toBe(7);
    expect(result.current.effectiveVirtualUri).toBe("virtual://movie/x?result=A");
    expect(result.current.planAudioTracks).toEqual(planAudioTracks);

    await act(async () => {
      releaseSwitch?.(
        jsonResponse({
          protocol_version: 3,
          server_features: ["playback_plan_v3"],
          outcome: "playable",
          session_id: "session-2",
          playback_plan: fixturePlanV3({
            session_id: "session-2",
            plan_id: "plan:switch-2",
            plan_attempt_key: "v3:switch-2",
            requested_media_file_id: 99,
            effective_media_file_id: 99,
            audio_tracks: [],
          }),
        }),
      );
      await switchResponse;
    });

    // The switch's replacement plan is the authority once it lands.
    await waitFor(() => expect(result.current.mediaFileId).toBe(99));
    expect(result.current.effectiveVirtualUri).toBeNull();
    expect(result.current.planAudioTracks).toEqual([]);

    unmount();
  });

  it("seeks a chained switch from the live playhead after a rotation", async () => {
    const startBodies: Array<{ file_id: number; start_position?: number }> = [];
    let releaseFirstSwitch: ((response: Response) => void) | undefined;
    const firstSwitchResponse = new Promise<Response>((resolve) => {
      releaseFirstSwitch = resolve;
    });
    const fetchMock = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const url = String(input);
      if (url.endsWith("/playback/start")) {
        const body = JSON.parse(String(init?.body)) as { file_id: number; start_position?: number };
        startBodies.push(body);
        if (startBodies.length === 2) return firstSwitchResponse;
        return jsonResponse(
          {
            protocol_version: 3,
            server_features: ["playback_plan_v3"],
            outcome: "playable",
            session_id: `session-${startBodies.length}`,
            playback_plan: fixturePlanV3({
              session_id: `session-${startBodies.length}`,
              plan_id: `plan:switch-${startBodies.length}`,
              requested_media_file_id: body.file_id,
              effective_media_file_id: body.file_id,
            }),
          },
          { status: 201 },
        );
      }
      if (url.endsWith("/playback/route-events")) return new Response(null, { status: 202 });
      if (init?.method === "DELETE") return new Response(null, { status: 204 });
      throw new Error(`Unexpected request: ${url}`);
    });
    vi.stubGlobal("fetch", fetchMock);

    const { result, unmount } = renderHook(
      () => usePlaybackSession("request-1", [], [], 7, 0, false, "auto"),
      { wrapper },
    );
    await waitFor(() => expect(result.current.plan).not.toBeNull());

    act(() => result.current.switchVersion(99, 15));
    await waitFor(() => expect(startBodies).toHaveLength(2));
    // A second click queues a chained switch with the live position at click
    // time.
    act(() => result.current.switchVersion(123, 347));
    expect(startBodies).toHaveLength(2);

    // A rotation arrives while the first switch is in flight: the queued
    // position was captured against the outgoing timeline and must be dropped.
    act(() =>
      result.current.applyCommittedSource(
        { effectiveMediaFileId: 8, effectiveVirtualUri: null, inventoryStatus: "declared" },
        [],
      ),
    );

    await act(async () => {
      releaseFirstSwitch?.(
        jsonResponse({
          protocol_version: 3,
          server_features: ["playback_plan_v3"],
          outcome: "playable",
          session_id: "session-2",
          playback_plan: fixturePlanV3({
            session_id: "session-2",
            plan_id: "plan:switch-2",
            requested_media_file_id: 99,
            effective_media_file_id: 99,
            // The server starts the replacement stream at the live playhead.
            timeline: { ...fixturePlanV3().timeline, source_start_seconds: 500 },
          }),
        }),
      );
      await firstSwitchResponse;
    });

    await waitFor(() => expect(startBodies).toHaveLength(3));
    expect(startBodies.map((body) => body.file_id)).toEqual([7, 99, 123]);
    // The stale captured position (347) was discarded; the chained switch uses
    // the live playhead seeded by the replacement plan.
    expect(startBodies[2]?.start_position).toBe(500);

    unmount();
  });

  it("carries a mid-session Auto re-arm onto the next failure recovery", async () => {
    const replanBodies: Array<Record<string, unknown>> = [];
    const fetchMock = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const url = String(input);
      if (url.endsWith("/playback/start")) {
        return jsonResponse(
          {
            protocol_version: 3,
            server_features: ["playback_plan_v3"],
            outcome: "playable",
            session_id: "session-1",
            playback_plan: fixturePlanV3({ session_id: "session-1" }),
          },
          { status: 201 },
        );
      }
      if (url.endsWith("/playback/session-1/replan")) {
        replanBodies.push(JSON.parse(String(init?.body)) as Record<string, unknown>);
        return jsonResponse({
          protocol_version: 3,
          server_features: ["playback_plan_v3"],
          outcome: "playable",
          session_id: "session-1",
          playback_plan: fixturePlanV3({
            session_id: "session-1",
            plan_id: "plan:auto-replan-1",
            plan_attempt_key: "v3:autoreplan0001",
          }),
        });
      }
      if (url.endsWith("/playback/route-events")) return new Response(null, { status: 202 });
      if (init?.method === "DELETE") return new Response(null, { status: 204 });
      throw new Error(`Unexpected request: ${url}`);
    });
    vi.stubGlobal("fetch", fetchMock);

    // Started on an explicit pick, so the session begins with Auto disarmed.
    const { result, unmount } = renderHook(
      () =>
        usePlaybackSession(
          "request-1",
          [],
          [],
          7,
          0,
          false,
          "auto",
          null,
          undefined,
          null,
          undefined,
          undefined,
          true,
        ),
      { wrapper },
    );
    await waitFor(() => expect(result.current.plan).not.toBeNull());
    expect(result.current.autoFallback).toBe(false);

    // Re-arming Auto while a plan is live has no start request to carry the
    // intent, so the next replan must state it or a dead-source recovery stays
    // pinned to the explicit pick while the menu shows Auto.
    act(() => result.current.selectAutoVersion());
    expect(result.current.autoFallback).toBe(true);

    act(() => result.current.recoverFromFailure({ classification: "decoder_failure" }, 120));
    await waitFor(() => expect(replanBodies).toHaveLength(1));
    expect(replanBodies[0]).toMatchObject({
      operation: "failure_recovery",
      auto_fallback: true,
    });

    unmount();
  });
});

describe("usePlaybackSession replans", () => {
  it("coalesces reanchor seeks behind an in-flight replan and keeps the latest position", async () => {
    const initialPlan = fixturePlanV3();
    const firstReplannedPlan = fixturePlanV3({
      plan_id: "plan:1111111111111111",
      plan_attempt_key: "v3:1111111111111111",
    });
    let resolveFirstReplan: ((response: Response) => void) | undefined;
    const firstReplanResponse = new Promise<Response>((resolve) => {
      resolveFirstReplan = resolve;
    });
    const replanBodies: Array<{ operation: string; position_seconds: number }> = [];
    const fetchMock = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const url = String(input);
      if (url.endsWith("/playback/start")) {
        return jsonResponse(
          {
            protocol_version: 3,
            server_features: ["playback_plan_v3"],
            outcome: "playable",
            session_id: "session-1",
            playback_plan: initialPlan,
          },
          { status: 201 },
        );
      }
      if (url.endsWith("/playback/session-1/replan")) {
        replanBodies.push(
          JSON.parse(String(init?.body)) as { operation: string; position_seconds: number },
        );
        if (replanBodies.length === 1) return firstReplanResponse;
        return jsonResponse({
          protocol_version: 3,
          server_features: ["playback_plan_v3"],
          outcome: "playable",
          session_id: "session-1",
          playback_plan: fixturePlanV3({
            plan_id: "plan:2222222222222222",
            plan_attempt_key: "v3:2222222222222222",
          }),
        });
      }
      if (url.endsWith("/playback/route-events")) {
        return new Response(null, { status: 202 });
      }
      if (init?.method === "DELETE") {
        return jsonResponse({ outcome: "stopped" });
      }
      throw new Error(`Unexpected request: ${url}`);
    });
    vi.stubGlobal("fetch", fetchMock);

    const { result, unmount } = renderHook(
      () => usePlaybackSession("request-1", [], [], 7, 0, false, "auto"),
      { wrapper },
    );
    await waitFor(() => expect(result.current.plan).not.toBeNull());

    act(() => {
      // Deliberately not awaited: these tests drive the replan manually so the
      // promise must not block `act` on a queued/in-flight replan.
      void result.current.refreshSubtitles(120);
    });
    await waitFor(() => expect(replanBodies).toHaveLength(1));

    act(() => {
      void result.current.reanchorSeek(300);
      void result.current.reanchorSeek(450);
    });
    expect(replanBodies).toHaveLength(1);

    await act(async () => {
      resolveFirstReplan?.(
        jsonResponse({
          protocol_version: 3,
          server_features: ["playback_plan_v3"],
          outcome: "playable",
          session_id: "session-1",
          playback_plan: firstReplannedPlan,
        }),
      );
      await firstReplanResponse;
    });

    await waitFor(() => expect(replanBodies).toHaveLength(2));
    expect(
      replanBodies.map(({ operation, position_seconds }) => ({ operation, position_seconds })),
    ).toEqual([
      { operation: "track_change", position_seconds: 120 },
      { operation: "seek_reanchor", position_seconds: 450 },
    ]);

    unmount();
  });

  it("re-issues an audio pick made during a seek reanchor against the new ordinals", async () => {
    const initialPlan = fixturePlanV3({
      audio_tracks: [
        {
          codec: "eac3",
          channels: 6,
          layout: "5.1",
          language: "eng",
          default: true,
          track_id: "file:7:audio:0",
          selection_index: 0,
        },
        {
          codec: "ac3",
          channels: 2,
          layout: "stereo",
          language: "spa",
          default: false,
          track_id: "file:7:audio:1",
          selection_index: 1,
        },
      ],
    });
    let resolveSeek: ((response: Response) => void) | undefined;
    const seekResponse = new Promise<Response>((resolve) => {
      resolveSeek = resolve;
    });
    const replanBodies: Array<Record<string, unknown>> = [];
    vi.stubGlobal(
      "fetch",
      vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
        const url = String(input);
        if (url.endsWith("/playback/start")) {
          return jsonResponse(
            {
              protocol_version: 3,
              server_features: ["playback_plan_v3"],
              outcome: "playable",
              session_id: "session-1",
              playback_plan: initialPlan,
            },
            { status: 201 },
          );
        }
        if (url.endsWith("/playback/session-1/replan")) {
          replanBodies.push(JSON.parse(String(init?.body)) as Record<string, unknown>);
          if (replanBodies.length === 1) return seekResponse;
          return jsonResponse({
            protocol_version: 3,
            server_features: ["playback_plan_v3"],
            outcome: "playable",
            session_id: "session-1",
            playback_plan: fixturePlanV3({
              plan_id: "plan:after-seek-0001",
              plan_attempt_key: "v3:after-seek-0001",
              audio_tracks: [
                {
                  codec: "ac3",
                  channels: 2,
                  layout: "stereo",
                  language: "spa",
                  default: true,
                  track_id: "file:7:audio:0",
                  selection_index: 0,
                },
                {
                  codec: "eac3",
                  channels: 6,
                  layout: "5.1",
                  language: "eng",
                  default: false,
                  track_id: "file:7:audio:1",
                  selection_index: 1,
                },
              ],
            }),
          });
        }
        if (url.endsWith("/playback/route-events")) return new Response(null, { status: 202 });
        if (init?.method === "DELETE") return new Response(null, { status: 204 });
        throw new Error(`Unexpected request: ${url}`);
      }),
    );

    const { result, unmount } = renderHook(
      () => usePlaybackSession("request-1", [], [], 7, 0, false, "auto"),
      { wrapper },
    );
    await waitFor(() => expect(result.current.plan).not.toBeNull());

    act(() => {
      void result.current.reanchorSeek(400);
    });
    await waitFor(() => expect(replanBodies).toHaveLength(1));

    // The viewer picks Spanish while the reanchor is in flight.
    act(() => result.current.switchAudioTrack(1, 400));
    expect(replanBodies).toHaveLength(1);

    await act(async () => {
      resolveSeek?.(
        jsonResponse({
          protocol_version: 3,
          server_features: ["playback_plan_v3"],
          outcome: "playable",
          session_id: "session-1",
          playback_plan: fixturePlanV3({
            plan_id: "plan:after-seek-0001",
            plan_attempt_key: "v3:after-seek-0001",
            audio_tracks: [
              {
                codec: "ac3",
                channels: 2,
                layout: "stereo",
                language: "spa",
                default: true,
                track_id: "file:7:audio:0",
                selection_index: 0,
              },
              {
                codec: "eac3",
                channels: 6,
                layout: "5.1",
                language: "eng",
                default: false,
                track_id: "file:7:audio:1",
                selection_index: 1,
              },
            ],
          }),
        }),
      );
      await seekResponse;
    });

    await waitFor(() => expect(replanBodies).toHaveLength(2));
    expect(replanBodies[1]).toMatchObject({
      operation: "track_change",
      selected_tracks: { audio: { id: "file:7:audio:0", index: 0 } },
    });

    unmount();
  });

  it("re-issues a queued track change against the replacement plan", async () => {
    const initialPlan = fixturePlanV3();
    const replannedPlan = fixturePlanV3({
      plan_id: "plan:2222222222222222",
      plan_attempt_key: "v3:2222222222222222",
    });
    let resolveFirstReplan: ((response: Response) => void) | undefined;
    const firstReplanResponse = new Promise<Response>((resolve) => {
      resolveFirstReplan = resolve;
    });
    const replanBodies: Array<Record<string, unknown>> = [];
    const fetchMock = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const url = String(input);
      if (url.endsWith("/playback/start")) {
        return jsonResponse(
          {
            protocol_version: 3,
            server_features: ["playback_plan_v3"],
            outcome: "playable",
            session_id: "session-1",
            playback_plan: initialPlan,
          },
          { status: 201 },
        );
      }
      if (url.endsWith("/playback/session-1/replan")) {
        replanBodies.push(JSON.parse(String(init?.body)) as Record<string, unknown>);
        return firstReplanResponse;
      }
      if (url.endsWith("/playback/route-events")) return new Response(null, { status: 202 });
      if (init?.method === "DELETE") return new Response(null, { status: 204 });
      throw new Error(`Unexpected request: ${url}`);
    });
    vi.stubGlobal("fetch", fetchMock);

    const { result, unmount } = renderHook(
      () => usePlaybackSession("request-1", [], [], 7, 0, false, "auto"),
      { wrapper },
    );
    await waitFor(() => expect(result.current.plan).not.toBeNull());

    act(() => {
      // In flight, and it will replace the plan the queued audio change is
      // built from.
      void result.current.refreshSubtitles(120);
    });
    await waitFor(() => expect(replanBodies).toHaveLength(1));

    // The pick is re-resolved against the replacement plan's inventory rather
    // than replayed with the outgoing plan's ordinal or silently dropped.
    act(() => result.current.switchAudioTrack(2, 130));
    expect(replanBodies).toHaveLength(1);

    await act(async () => {
      resolveFirstReplan?.(
        jsonResponse({
          protocol_version: 3,
          server_features: ["playback_plan_v3"],
          outcome: "playable",
          session_id: "session-1",
          playback_plan: replannedPlan,
        }),
      );
      await firstReplanResponse;
    });

    await waitFor(() => expect(result.current.plan?.plan_id).toBe("plan:2222222222222222"));
    await waitFor(() => expect(replanBodies).toHaveLength(2));
    expect(replanBodies[1]).toMatchObject({ operation: "track_change" });

    unmount();
  });

  it("re-resolves a queued subtitle pick when the replacement inventory reuses its ordinal", async () => {
    const english = fixtureSubtitleInventoryItemV3({
      track_id: "file:7:subtitle:0",
      combined_index: 0,
      source: "external",
      codec: "srt",
      language: "eng",
      label: "English",
      url: "/stream/session-1/subtitles/0.vtt?file_id=7",
    });
    const french = fixtureSubtitleInventoryItemV3({
      track_id: "file:7:subtitle:1",
      combined_index: 1,
      source: "external",
      codec: "srt",
      language: "fra",
      label: "French",
      url: "/stream/session-1/subtitles/1.vtt?file_id=7",
    });
    const initialPlan = fixturePlanV3({
      subtitle: { mode: "off", inventory: [english, french] },
    });
    // The replacement reuses the ordinal-derived ids in the opposite slots:
    // file:7:subtitle:0 now names French, so trusting the captured id would
    // replay the click as the wrong language.
    const replannedPlan = fixturePlanV3({
      plan_id: "plan:subtitle-swap-01",
      plan_attempt_key: "v3:subtitle-swap-01",
      subtitle: {
        mode: "off",
        inventory: [
          { ...french, track_id: "file:7:subtitle:0", combined_index: 0 },
          { ...english, track_id: "file:7:subtitle:1", combined_index: 1 },
        ],
      },
    });
    const replanBodies: Array<Record<string, unknown>> = [];
    let resolveFirstReplan: ((response: Response) => void) | undefined;
    const firstReplanResponse = new Promise<Response>((resolve) => {
      resolveFirstReplan = resolve;
    });
    const fetchMock = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const url = String(input);
      if (url.endsWith("/playback/start")) {
        return jsonResponse(
          {
            protocol_version: 3,
            server_features: ["playback_plan_v3"],
            outcome: "playable",
            session_id: "session-1",
            playback_plan: initialPlan,
          },
          { status: 201 },
        );
      }
      if (url.endsWith("/playback/session-1/replan")) {
        replanBodies.push(JSON.parse(String(init?.body)) as Record<string, unknown>);
        if (replanBodies.length === 1) return firstReplanResponse;
        return jsonResponse({
          protocol_version: 3,
          server_features: ["playback_plan_v3"],
          outcome: "playable",
          session_id: "session-1",
          playback_plan: replannedPlan,
        });
      }
      if (url.endsWith("/playback/route-events")) return new Response(null, { status: 202 });
      if (init?.method === "DELETE") return new Response(null, { status: 204 });
      throw new Error(`Unexpected request: ${url}`);
    });
    vi.stubGlobal("fetch", fetchMock);

    const { result, unmount } = renderHook(
      () => usePlaybackSession("request-1", [], [], 7, 0, false, "auto"),
      { wrapper },
    );
    await waitFor(() => expect(result.current.plan).not.toBeNull());
    expect(result.current.subtitleUrls.map((track) => track.language)).toEqual(["eng", "fra"]);

    act(() => {
      void result.current.refreshSubtitles(120);
    });
    await waitFor(() => expect(replanBodies).toHaveLength(1));

    // The viewer clicks English while the replacement plan is in flight.
    act(() => result.current.changeSubtitleTrack(0, 130));
    expect(replanBodies).toHaveLength(1);

    await act(async () => {
      resolveFirstReplan?.(
        jsonResponse({
          protocol_version: 3,
          server_features: ["playback_plan_v3"],
          outcome: "playable",
          session_id: "session-1",
          playback_plan: replannedPlan,
        }),
      );
      await firstReplanResponse;
    });

    await waitFor(() => expect(result.current.plan?.plan_id).toBe("plan:subtitle-swap-01"));
    await waitFor(() => expect(replanBodies).toHaveLength(2));
    expect(replanBodies[1]).toMatchObject({
      operation: "track_change",
      selected_tracks: { subtitle: { id: "file:7:subtitle:1", index: 1 } },
    });

    unmount();
  });

  it("keeps the clicked watch-detail fallback subtitle when the deferred inventory reorders its slots", async () => {
    const english = fixtureSubtitleInventoryItemV3({
      track_id: "file:7:subtitle:0",
      combined_index: 0,
      source: "external",
      codec: "srt",
      language: "eng",
      label: "English",
      url: "/stream/session-1/subtitles/0.vtt?file_id=7",
    });
    const french = fixtureSubtitleInventoryItemV3({
      track_id: "file:7:subtitle:1",
      combined_index: 1,
      source: "external",
      codec: "srt",
      language: "fra",
      label: "French",
      url: "/stream/session-1/subtitles/1.vtt?file_id=7",
    });
    // The probe is deferred, so the session publishes no inventory and the
    // menu is showing the watch detail's own rows.
    const initialPlan = fixturePlanV3({
      subtitle: { mode: "off", inventory: [] },
    });
    // The verified inventory arrives with the ordinals swapped: slot 0 is now
    // French, so the ordinal the click was made at names another language.
    const replannedPlan = fixturePlanV3({
      plan_id: "plan:fallback-subtitle-swap-01",
      plan_attempt_key: "v3:fallback-subtitle-swap-01",
      subtitle: {
        mode: "off",
        inventory: [
          { ...french, track_id: "file:7:subtitle:0", combined_index: 0 },
          { ...english, track_id: "file:7:subtitle:1", combined_index: 1 },
        ],
      },
    });
    const replanBodies: Array<Record<string, unknown>> = [];
    let resolveFirstReplan: ((response: Response) => void) | undefined;
    const firstReplanResponse = new Promise<Response>((resolve) => {
      resolveFirstReplan = resolve;
    });
    const fetchMock = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const url = String(input);
      if (url.endsWith("/playback/start")) {
        return jsonResponse(
          {
            protocol_version: 3,
            server_features: ["playback_plan_v3"],
            outcome: "playable",
            session_id: "session-1",
            playback_plan: initialPlan,
          },
          { status: 201 },
        );
      }
      if (url.endsWith("/playback/session-1/replan")) {
        replanBodies.push(JSON.parse(String(init?.body)) as Record<string, unknown>);
        if (replanBodies.length === 1) return firstReplanResponse;
        return jsonResponse({
          protocol_version: 3,
          server_features: ["playback_plan_v3"],
          outcome: "playable",
          session_id: "session-1",
          playback_plan: replannedPlan,
        });
      }
      if (url.endsWith("/playback/route-events")) return new Response(null, { status: 202 });
      if (init?.method === "DELETE") return new Response(null, { status: 204 });
      throw new Error(`Unexpected request: ${url}`);
    });
    vi.stubGlobal("fetch", fetchMock);

    const { result, unmount } = renderHook(
      () => usePlaybackSession("request-1", [], [], 7, 0, false, "auto"),
      { wrapper },
    );
    await waitFor(() => expect(result.current.plan).not.toBeNull());
    expect(result.current.subtitleUrls).toEqual([]);

    act(() => {
      void result.current.refreshSubtitles(120);
    });
    await waitFor(() => expect(replanBodies).toHaveLength(1));

    // The viewer clicks the English row the menu is showing. It has no session
    // track to look up, so the click has to carry the displayed row itself.
    const displayedEnglish: PlayerSubtitleInfo = {
      index: 0,
      media_file_id: 7,
      language: "eng",
      codec: "srt",
      label: "English",
      source: "external",
      url: "",
    };
    act(() => result.current.changeSubtitleTrack(0, 130, displayedEnglish));
    expect(replanBodies).toHaveLength(1);

    await act(async () => {
      resolveFirstReplan?.(
        jsonResponse({
          protocol_version: 3,
          server_features: ["playback_plan_v3"],
          outcome: "playable",
          session_id: "session-1",
          playback_plan: replannedPlan,
        }),
      );
      await firstReplanResponse;
    });

    await waitFor(() =>
      expect(result.current.plan?.plan_id).toBe("plan:fallback-subtitle-swap-01"),
    );
    await waitFor(() => expect(replanBodies).toHaveLength(2));
    expect(replanBodies[1]).toMatchObject({
      operation: "track_change",
      selected_tracks: { subtitle: { id: "file:7:subtitle:1", index: 1 } },
    });

    unmount();
  });

  it("surfaces a queued pick the refreshed plan still cannot reconcile after a rotation", async () => {
    const initialPlan = fixturePlanV3({
      audio_tracks: [
        { codec: "eac3", channels: 6, layout: "5.1", language: "eng", default: true },
        { codec: "ac3", channels: 6, layout: "5.1", language: "spa", default: false },
      ],
    });
    let releaseReplan: ((response: Response) => void) | undefined;
    const heldReplan = new Promise<Response>((resolve) => {
      releaseReplan = resolve;
    });
    const replanBodies: Array<Record<string, unknown>> = [];
    const fetchMock = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const url = String(input);
      if (url.endsWith("/playback/start")) {
        return jsonResponse(
          {
            protocol_version: 3,
            server_features: ["playback_plan_v3"],
            outcome: "playable",
            session_id: "session-1",
            playback_plan: initialPlan,
          },
          { status: 201 },
        );
      }
      if (url.endsWith("/playback/session-1/replan")) {
        replanBodies.push(JSON.parse(String(init?.body)) as Record<string, unknown>);
        return heldReplan;
      }
      if (url.endsWith("/playback/route-events")) return new Response(null, { status: 202 });
      if (init?.method === "DELETE") return new Response(null, { status: 204 });
      throw new Error(`Unexpected request: ${url}`);
    });
    vi.stubGlobal("fetch", fetchMock);

    const { result, unmount } = renderHook(
      () => usePlaybackSession("request-1", [], [], 7, 0, false, "auto"),
      { wrapper },
    );
    await waitFor(() => expect(result.current.plan).not.toBeNull());

    act(() => {
      void result.current.refreshSubtitles(120);
    });
    await waitFor(() => expect(replanBodies).toHaveLength(1));

    // Queue a plan-bound audio change (its ordinal was resolved off the plan's
    // menu), then let a serve-layer rotation move the effective file while the
    // replan is still in flight. The rotation observes the same adoption
    // barrier as an inventory push, so it is held rather than folded under the
    // pending replan.
    act(() => result.current.switchAudioTrack(1, 130));
    expect(replanBodies).toHaveLength(1);
    act(() =>
      result.current.applyCommittedSource(
        { effectiveMediaFileId: 8, effectiveVirtualUri: null, inventoryStatus: "declared" },
        [],
      ),
    );
    expect(result.current.mediaFileId).toBe(7);

    // The in-flight replan is refused without replacing the plan, so on settle
    // the held rotation folds (the plan was not replaced). The pick's ordinal
    // belongs to the outgoing file, so it asks for one plan refresh against the
    // rotated source; when that is refused too, it surfaces instead of
    // disappearing with a marker that still points at the old row.
    await act(async () => {
      releaseReplan?.(
        jsonResponse({
          protocol_version: 3,
          server_features: ["playback_plan_v3"],
          outcome: "adaptation_unavailable",
          terminal: {
            reason: "video_conversion_unsupported",
            message: "No executor can transcode this source.",
            retryable: false,
          },
        }),
      );
      await heldReplan;
    });

    await waitFor(() => expect(result.current.mediaFileId).toBe(8));
    await waitFor(() => expect(replanBodies).toHaveLength(2));
    expect(replanBodies[1]).toMatchObject({
      operation: "track_change",
      selected_tracks: { audio: { id: "", index: 1 } },
    });
    expect(result.current.plan?.plan_id).toBe("plan:0123456789abcdef");

    unmount();
  });

  it("surfaces an error after the failure-recovery cap is exhausted", async () => {
    let replanCount = 0;
    const fetchMock = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const url = String(input);
      if (url.endsWith("/playback/start")) {
        return jsonResponse(
          {
            protocol_version: 3,
            server_features: ["playback_plan_v3"],
            outcome: "playable",
            session_id: "session-1",
            playback_plan: fixturePlanV3(),
          },
          { status: 201 },
        );
      }
      if (url.endsWith("/playback/session-1/replan")) {
        replanCount += 1;
        return jsonResponse({
          protocol_version: 3,
          server_features: ["playback_plan_v3"],
          outcome: "playable",
          session_id: "session-1",
          playback_plan: fixturePlanV3(),
        });
      }
      if (url.endsWith("/playback/route-events")) {
        return new Response(null, { status: 202 });
      }
      if (init?.method === "DELETE") {
        return jsonResponse({ outcome: "stopped" });
      }
      throw new Error(`Unexpected request: ${url}`);
    });
    vi.stubGlobal("fetch", fetchMock);

    const { result, unmount } = renderHook(
      () => usePlaybackSession("request-1", [], [], 7, 0, false, "auto"),
      { wrapper },
    );
    await waitFor(() => expect(result.current.planRevision).toBe(1));

    for (let attempt = 0; attempt < 8; attempt += 1) {
      act(() => {
        result.current.recoverFromFailure({ classification: "decoder_error" }, 120 + attempt);
      });
      await waitFor(() => expect(result.current.planRevision).toBe(attempt + 2));
      // Every recovery prepares a fresh server generation even when the plan is
      // transport-identical (the A/V-byte heuristic cannot see regeneration),
      // so the transport revision must bump alongside the plan revision.
      expect(result.current.transportRevision).toBe(attempt + 2);
    }

    act(() => {
      result.current.recoverFromFailure({ classification: "decoder_error" }, 200);
    });
    await waitFor(() => {
      expect(result.current.errorTitle).toBe("Playback failed");
      expect(result.current.error).toBe("Playback failed after repeated recovery attempts.");
    });
    expect(replanCount).toBe(8);

    unmount();
  });

  it("subtitle track_change with a transport-identical plan does not bump transportRevision", async () => {
    const initialPlan = fixturePlanV3();
    const subtitlePlan = fixturePlanV3({
      plan_id: "plan:2222222222222222",
      plan_attempt_key: "v3:2222222222222222",
      subtitle: {
        mode: "render",
        track_id: "file:7:subtitle:0",
        inventory: [],
      },
    });
    const replanBodies: Array<Record<string, unknown>> = [];
    const fetchMock = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const url = String(input);
      if (url.endsWith("/playback/start")) {
        return jsonResponse(
          {
            protocol_version: 3,
            server_features: ["playback_plan_v3"],
            outcome: "playable",
            session_id: "session-1",
            playback_plan: initialPlan,
          },
          { status: 201 },
        );
      }
      if (url.endsWith("/playback/session-1/replan")) {
        replanBodies.push(JSON.parse(String(init?.body)) as Record<string, unknown>);
        return jsonResponse({
          protocol_version: 3,
          server_features: ["playback_plan_v3"],
          outcome: "playable",
          session_id: "session-1",
          playback_plan: subtitlePlan,
        });
      }
      if (url.endsWith("/playback/route-events")) {
        return new Response(null, { status: 202 });
      }
      if (init?.method === "DELETE") {
        return new Response(null, { status: 204 });
      }
      throw new Error(`Unexpected request: ${url}`);
    });
    vi.stubGlobal("fetch", fetchMock);

    const { result, unmount } = renderHook(
      () => usePlaybackSession("request-1", [], [], 7, 0, false, "auto"),
      { wrapper },
    );
    await waitFor(() => expect(result.current.plan).not.toBeNull());
    expect(result.current.planRevision).toBe(1);
    expect(result.current.transportRevision).toBe(1);

    act(() => result.current.changeSubtitleTrack(0, 45));
    await waitFor(() => expect(result.current.plan?.plan_id).toBe("plan:2222222222222222"));
    expect(replanBodies[0]?.operation).toBe("track_change");
    expect(result.current.planRevision).toBe(2);
    // The replan only changed the subtitle artifact; the A/V transport bytes
    // are identical, so the player must keep the mounted element.
    expect(result.current.transportRevision).toBe(1);

    unmount();
  });

  it("keeps transportRevision when a track_change lands on the same A/V transport", async () => {
    const audioRows = [
      {
        codec: "aac",
        channels: 2,
        layout: "stereo",
        language: "eng",
        default: true,
        track_id: "file:7:audio:0",
        selection_index: 0,
      },
      {
        codec: "ac3",
        channels: 6,
        layout: "5.1",
        language: "spa",
        default: false,
        track_id: "file:7:audio:1",
        selection_index: 1,
      },
    ];
    const initialPlan = fixturePlanV3({
      audio_tracks: audioRows,
      selected_tracks: { audio: { id: "file:7:audio:0", index: 0 } },
    });
    // The server answered the pick with the track that was already playing and
    // kept the running generation: only the plan's own start followed the
    // request position.
    const unchangedPlan = fixturePlanV3({
      audio_tracks: audioRows,
      selected_tracks: { audio: { id: "file:7:audio:0", index: 0 } },
      plan_id: "plan:5555555555555555",
      plan_attempt_key: "v3:5555555555555555",
      timeline: { ...initialPlan.timeline, player_start_seconds: 90 },
    });
    const fetchMock = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const url = String(input);
      if (url.endsWith("/playback/start")) {
        return jsonResponse(
          {
            protocol_version: 3,
            server_features: ["playback_plan_v3"],
            outcome: "playable",
            session_id: "session-1",
            playback_plan: initialPlan,
          },
          { status: 201 },
        );
      }
      if (url.endsWith("/playback/session-1/replan")) {
        return jsonResponse({
          protocol_version: 3,
          server_features: ["playback_plan_v3"],
          outcome: "playable",
          session_id: "session-1",
          playback_plan: unchangedPlan,
        });
      }
      if (url.endsWith("/playback/route-events")) return new Response(null, { status: 202 });
      if (init?.method === "DELETE") return new Response(null, { status: 204 });
      throw new Error(`Unexpected request: ${url}`);
    });
    vi.stubGlobal("fetch", fetchMock);

    const { result, unmount } = renderHook(
      () => usePlaybackSession("request-1", [], [], 7, 0, false, "auto"),
      { wrapper },
    );
    await waitFor(() => expect(result.current.plan).not.toBeNull());
    expect(result.current.transportRevision).toBe(1);

    act(() => result.current.switchAudioTrack(1, 90));
    await waitFor(() => expect(result.current.plan?.plan_id).toBe("plan:5555555555555555"));
    expect(result.current.planRevision).toBe(2);
    // Same stream, same selected track: the player must keep the element.
    expect(result.current.transportRevision).toBe(1);

    unmount();
  });

  it("bumps transportRevision when a track_change moves the audio selection", async () => {
    const audioRows = [
      {
        codec: "aac",
        channels: 2,
        layout: "stereo",
        language: "eng",
        default: true,
        track_id: "file:7:audio:0",
        selection_index: 0,
      },
      {
        codec: "ac3",
        channels: 6,
        layout: "5.1",
        language: "spa",
        default: false,
        track_id: "file:7:audio:1",
        selection_index: 1,
      },
    ];
    const initialPlan = fixturePlanV3({
      audio_tracks: audioRows,
      selected_tracks: { audio: { id: "file:7:audio:0", index: 0 } },
    });
    // The server restarts the generation behind the same session-scoped URL to
    // mux another audio stream, so the bytes the element holds are now stale.
    const switchedPlan = fixturePlanV3({
      audio_tracks: audioRows,
      selected_tracks: { audio: { id: "file:7:audio:1", index: 1 } },
      plan_id: "plan:6666666666666666",
      plan_attempt_key: "v3:6666666666666666",
    });
    const fetchMock = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const url = String(input);
      if (url.endsWith("/playback/start")) {
        return jsonResponse(
          {
            protocol_version: 3,
            server_features: ["playback_plan_v3"],
            outcome: "playable",
            session_id: "session-1",
            playback_plan: initialPlan,
          },
          { status: 201 },
        );
      }
      if (url.endsWith("/playback/session-1/replan")) {
        return jsonResponse({
          protocol_version: 3,
          server_features: ["playback_plan_v3"],
          outcome: "playable",
          session_id: "session-1",
          playback_plan: switchedPlan,
        });
      }
      if (url.endsWith("/playback/route-events")) return new Response(null, { status: 202 });
      if (init?.method === "DELETE") return new Response(null, { status: 204 });
      throw new Error(`Unexpected request: ${url}`);
    });
    vi.stubGlobal("fetch", fetchMock);

    const { result, unmount } = renderHook(
      () => usePlaybackSession("request-1", [], [], 7, 0, false, "auto"),
      { wrapper },
    );
    await waitFor(() => expect(result.current.plan).not.toBeNull());
    expect(result.current.transportRevision).toBe(1);

    act(() => result.current.switchAudioTrack(1, 30));
    await waitFor(() => expect(result.current.plan?.plan_id).toBe("plan:6666666666666666"));
    expect(result.current.transportRevision).toBe(2);

    unmount();
  });
});

describe("usePlaybackSession held track picks", () => {
  const audioRows = [
    { codec: "aac", channels: 2, layout: "stereo", language: "eng", default: true },
    { codec: "ac3", channels: 6, layout: "5.1", language: "spa", default: false },
  ];
  const identifiedAudioRows = [
    { ...audioRows[0]!, track_id: "file:7:audio:0", selection_index: 0 },
    { ...audioRows[1]!, track_id: "file:7:audio:1", selection_index: 1 },
  ];

  function playablePlan(plan: ReturnType<typeof fixturePlanV3>, sessionId = "session-1") {
    return jsonResponse(
      {
        protocol_version: 3,
        server_features: ["playback_plan_v3"],
        outcome: "playable",
        session_id: sessionId,
        playback_plan: plan,
      },
      { status: 201 },
    );
  }

  function refusedReplan() {
    return jsonResponse({
      protocol_version: 3,
      server_features: ["playback_plan_v3"],
      outcome: "adaptation_unavailable",
      session_id: "session-1",
      terminal: {
        reason: "video_conversion_unsupported",
        message: "No executor can transcode this source.",
        retryable: false,
      },
    });
  }

  it("drops a pick held for the previous request when the viewer opens another title", async () => {
    const firstPlan = fixturePlanV3({
      audio_tracks: identifiedAudioRows,
      selected_tracks: { audio: { id: "file:7:audio:0", index: 0 } },
    });
    const secondPlan = fixturePlanV3({
      plan_id: "plan:secondrequest00001",
      plan_attempt_key: "v3:secondrequest00001",
      session_id: "session-2",
      audio_tracks: identifiedAudioRows,
      selected_tracks: { audio: { id: "file:8:audio:0", index: 0 } },
    });
    let releaseRefresh: ((response: Response) => void) | undefined;
    const heldRefresh = new Promise<Response>((resolve) => {
      releaseRefresh = resolve;
    });
    const replanUrls: string[] = [];
    vi.stubGlobal(
      "fetch",
      vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
        const url = String(input);
        if (url.endsWith("/playback/start")) {
          const body = JSON.parse(String(init?.body)) as { file_id: number };
          return body.file_id === 8
            ? playablePlan(secondPlan, "session-2")
            : playablePlan(firstPlan);
        }
        if (url.endsWith("/replan")) {
          replanUrls.push(url);
          return heldRefresh;
        }
        if (url.endsWith("/playback/route-events")) return new Response(null, { status: 202 });
        if (init?.method === "DELETE") return new Response(null, { status: 204 });
        throw new Error(`Unexpected request: ${url}`);
      }),
    );

    const { result, rerender, unmount } = renderHook(
      ({ requestKey, fileId }: { requestKey: string; fileId: number }) =>
        usePlaybackSession(requestKey, [], [], fileId, 0, false, "auto"),
      { wrapper, initialProps: { requestKey: "request-1", fileId: 7 } },
    );
    await waitFor(() => expect(result.current.plan?.session_id).toBe("session-1"));

    // A replan owns the lane, so the audio pick is held rather than sent.
    act(() => void result.current.refreshSubtitles(100));
    await waitFor(() => expect(replanUrls).toHaveLength(1));
    act(() => result.current.switchAudioTrack(1, 110));

    // The viewer opens another title before the held replan settles.
    rerender({ requestKey: "request-2", fileId: 8 });
    await waitFor(() => expect(result.current.plan?.session_id).toBe("session-2"));

    await act(async () => {
      releaseRefresh?.(refusedReplan());
      await heldRefresh;
    });

    // The pick belonged to request-1's session; replaying it against the new
    // session would switch a track the viewer never picked for this title.
    expect(replanUrls.some((url) => url.includes("session-2"))).toBe(false);
    expect(result.current.trackSelectionNotice).toBeNull();
    expect(result.current.audioTrackIndex).toBe(0);

    unmount();
  });

  it("refreshes a provisional plan once before applying a same-source pick", async () => {
    const declaredPlan = fixturePlanV3({
      inventory_status: "declared",
      inventory_provenance: "declared",
      audio_tracks: identifiedAudioRows,
      selected_tracks: { audio: { id: "file:7:audio:0", index: 0 } },
    });
    const probedFrench = {
      codec: "aac",
      channels: 2,
      layout: "stereo",
      language: "fra",
      default: false,
    };
    const frenchRow = {
      ...probedFrench,
      track_id: "file:7:audio:2",
      selection_index: 2,
    };
    const verifiedPlan = fixturePlanV3({
      plan_id: "plan:probe000000000001",
      plan_attempt_key: "v3:probe000000000001",
      inventory_status: "verified",
      inventory_provenance: "verified",
      audio_tracks: [...identifiedAudioRows, frenchRow],
      selected_tracks: { audio: { id: "file:7:audio:0", index: 0 } },
    });
    const appliedPlan = fixturePlanV3({
      plan_id: "plan:probe000000000002",
      plan_attempt_key: "v3:probe000000000002",
      inventory_status: "verified",
      inventory_provenance: "verified",
      audio_tracks: [...identifiedAudioRows, frenchRow],
      selected_tracks: { audio: { id: "file:7:audio:2", index: 2 } },
    });
    const replanBodies: Array<Record<string, unknown>> = [];
    vi.stubGlobal(
      "fetch",
      vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
        const url = String(input);
        if (url.endsWith("/playback/start")) return playablePlan(declaredPlan);
        if (url.endsWith("/playback/session-1/replan")) {
          replanBodies.push(JSON.parse(String(init?.body)) as Record<string, unknown>);
          return jsonResponse({
            protocol_version: 3,
            server_features: ["playback_plan_v3"],
            outcome: "playable",
            session_id: "session-1",
            playback_plan: replanBodies.length === 1 ? verifiedPlan : appliedPlan,
          });
        }
        if (url.endsWith("/playback/route-events")) return new Response(null, { status: 202 });
        if (init?.method === "DELETE") return new Response(null, { status: 204 });
        throw new Error(`Unexpected request: ${url}`);
      }),
    );

    const { result, unmount } = renderHook(
      () => usePlaybackSession("request-1", [], [], 7, 0, false, "auto"),
      { wrapper },
    );
    await waitFor(() => expect(result.current.plan?.plan_id).toBe(declaredPlan.plan_id));
    // The probe has published catalog rows the declared plan does not name.
    act(() => result.current.applyAudioInventory([audioRows[0]!, audioRows[1]!, probedFrench], 7));
    expect(result.current.planAudioTracks).toHaveLength(3);

    act(() => result.current.switchAudioTrack(2, 100));

    await waitFor(() => expect(replanBodies).toHaveLength(2));
    // The first replan is the bounded refresh: it carries the current
    // selection, not the clicked row the declared plan cannot name.
    expect(replanBodies[0]).toMatchObject({
      operation: "track_change",
      selected_tracks: { audio: { id: "file:7:audio:0", index: 0 } },
    });
    // The verified inventory landed, so the second replan applies the pick.
    expect(replanBodies[1]).toMatchObject({
      operation: "track_change",
      selected_tracks: { audio: { id: "file:7:audio:2", index: 2 } },
    });
    expect(result.current.trackSelectionNotice).toBeNull();
    expect(result.current.audioTrackIndex).toBe(2);

    unmount();
  });

  it("clears the track notice when the request changes", async () => {
    const firstPlan = fixturePlanV3({
      audio_tracks: identifiedAudioRows,
      selected_tracks: { audio: { id: "file:7:audio:0", index: 0 } },
    });
    const secondPlan = fixturePlanV3({
      plan_id: "plan:secondnotice000001",
      plan_attempt_key: "v3:secondnotice000001",
      session_id: "session-2",
      audio_tracks: identifiedAudioRows,
      selected_tracks: { audio: { id: "file:8:audio:0", index: 0 } },
    });
    let releaseStart: ((response: Response) => void) | undefined;
    const heldStart = new Promise<Response>((resolve) => {
      releaseStart = resolve;
    });
    vi.stubGlobal(
      "fetch",
      vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
        const url = String(input);
        if (url.endsWith("/playback/start")) {
          const body = JSON.parse(String(init?.body)) as { file_id: number };
          return body.file_id === 8 ? heldStart : playablePlan(firstPlan);
        }
        if (url.endsWith("/playback/route-events")) return new Response(null, { status: 202 });
        if (init?.method === "DELETE") return new Response(null, { status: 204 });
        throw new Error(`Unexpected request: ${url}`);
      }),
    );

    const { result, rerender, unmount } = renderHook(
      ({ requestKey, fileId }: { requestKey: string; fileId: number }) =>
        usePlaybackSession(requestKey, [], [], fileId, 0, false, "auto"),
      { wrapper, initialProps: { requestKey: "request-1", fileId: 7 } },
    );
    await waitFor(() => expect(result.current.plan?.session_id).toBe("session-1"));

    act(() => result.current.switchAudioTrack(5, 30));
    expect(result.current.trackSelectionNotice?.message).toContain("audio track");

    // The notice belongs to the outgoing request; it must clear immediately
    // rather than waiting for the replacement plan to adopt.
    rerender({ requestKey: "request-2", fileId: 8 });
    await waitFor(() => expect(result.current.trackSelectionNotice).toBeNull());

    await act(async () => {
      releaseStart?.(playablePlan(secondPlan, "session-2"));
      await heldStart;
    });
    await waitFor(() => expect(result.current.plan?.session_id).toBe("session-2"));
    expect(result.current.trackSelectionNotice).toBeNull();

    unmount();
  });

  it("clears the track notice when a later track change is adopted", async () => {
    const firstPlan = fixturePlanV3({
      audio_tracks: identifiedAudioRows,
      selected_tracks: { audio: { id: "file:7:audio:0", index: 0 } },
    });
    const adoptedPlan = fixturePlanV3({
      plan_id: "plan:adoptednotice00001",
      plan_attempt_key: "v3:adoptednotice00001",
      audio_tracks: identifiedAudioRows,
      selected_tracks: { audio: { id: "file:7:audio:1", index: 1 } },
    });
    vi.stubGlobal(
      "fetch",
      vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
        const url = String(input);
        if (url.endsWith("/playback/start")) return playablePlan(firstPlan);
        if (url.endsWith("/playback/session-1/replan")) {
          return jsonResponse({
            protocol_version: 3,
            server_features: ["playback_plan_v3"],
            outcome: "playable",
            session_id: "session-1",
            playback_plan: adoptedPlan,
          });
        }
        if (url.endsWith("/playback/route-events")) return new Response(null, { status: 202 });
        if (init?.method === "DELETE") return new Response(null, { status: 204 });
        throw new Error(`Unexpected request: ${url}`);
      }),
    );

    const { result, unmount } = renderHook(
      () => usePlaybackSession("request-1", [], [], 7, 0, false, "auto"),
      { wrapper },
    );
    await waitFor(() => expect(result.current.plan?.session_id).toBe("session-1"));

    act(() => result.current.switchAudioTrack(5, 30));
    expect(result.current.trackSelectionNotice).not.toBeNull();

    act(() => result.current.switchAudioTrack(1, 40));
    await waitFor(() => expect(result.current.plan?.plan_id).toBe(adoptedPlan.plan_id));
    expect(result.current.trackSelectionNotice).toBeNull();

    unmount();

    // A remount starts from a clean session and does not replay the notice.
    const remounted = renderHook(
      () => usePlaybackSession("request-1", [], [], 7, 0, false, "auto"),
      { wrapper },
    );
    await waitFor(() => expect(remounted.result.current.plan?.session_id).toBe("session-1"));
    expect(remounted.result.current.trackSelectionNotice).toBeNull();
    remounted.unmount();
  });

  it("surfaces a queued pick after the one refresh instead of refreshing on a second source move", async () => {
    const probedFrench = {
      codec: "aac",
      channels: 2,
      layout: "stereo",
      language: "fra",
      default: false,
    };
    const initialPlan = fixturePlanV3({
      inventory_status: "verified",
      inventory_provenance: "verified",
      audio_tracks: identifiedAudioRows,
      selected_tracks: { audio: { id: "file:7:audio:0", index: 0 } },
    });
    const replanBodies: Array<Record<string, unknown>> = [];
    const deferreds: Array<{ promise: Promise<Response>; resolve: (response: Response) => void }> =
      [];
    vi.stubGlobal(
      "fetch",
      vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
        const url = String(input);
        if (url.endsWith("/playback/start")) return playablePlan(initialPlan);
        if (url.endsWith("/playback/session-1/replan")) {
          replanBodies.push(JSON.parse(String(init?.body)) as Record<string, unknown>);
          let resolve!: (response: Response) => void;
          const promise = new Promise<Response>((done) => {
            resolve = done;
          });
          deferreds.push({ promise, resolve });
          return promise;
        }
        if (url.endsWith("/playback/route-events")) return new Response(null, { status: 202 });
        if (init?.method === "DELETE") return new Response(null, { status: 204 });
        throw new Error(`Unexpected request: ${url}`);
      }),
    );

    const { result, unmount } = renderHook(
      () => usePlaybackSession("request-1", [], [], 7, 0, false, "auto"),
      { wrapper },
    );
    await waitFor(() => expect(result.current.plan?.session_id).toBe("session-1"));
    // The probed menu carries a row the verified plan does not name, so the
    // click is held rather than resolvable.
    act(() => result.current.applyAudioInventory([audioRows[0]!, audioRows[1]!, probedFrench], 7));

    act(() => void result.current.refreshSubtitles(100));
    await waitFor(() => expect(replanBodies).toHaveLength(1));

    act(() => result.current.switchAudioTrack(2, 130));
    act(() =>
      result.current.applyCommittedSource(
        { effectiveMediaFileId: 8, effectiveVirtualUri: null, inventoryStatus: "declared" },
        [],
      ),
    );

    // The refusal does not replace the plan, so the rotation folds and the
    // held pick asks for its one refresh.
    await act(async () => {
      deferreds[0]?.resolve(refusedReplan());
      await deferreds[0]?.promise;
    });
    await waitFor(() => expect(replanBodies).toHaveLength(2));
    await waitFor(() => expect(result.current.mediaFileId).toBe(8));

    // A second rotation arrives while that refresh is in flight.
    act(() =>
      result.current.applyCommittedSource(
        { effectiveMediaFileId: 9, effectiveVirtualUri: null, inventoryStatus: "declared" },
        [],
      ),
    );
    await act(async () => {
      deferreds[1]?.resolve(refusedReplan());
      await deferreds[1]?.promise;
    });

    await waitFor(() => expect(result.current.mediaFileId).toBe(9));
    // The refresh budget is spent: the pick surfaces instead of replanning
    // against another stale ordinal.
    await waitFor(() =>
      expect(result.current.trackSelectionNotice?.message).toContain("audio track"),
    );
    expect(replanBodies).toHaveLength(2);

    unmount();
  });

  it("drops a queued subtitle pick whose inventory has no unambiguous counterpart", async () => {
    const englishFallback: PlayerSubtitleInfo = {
      index: 0,
      media_file_id: 7,
      track_id: "file:7:subtitle:0",
      language: "eng",
      codec: "srt",
      label: "English",
      source: "external",
      url: "",
    };
    const twin = (combinedIndex: number) =>
      fixtureSubtitleInventoryItemV3({
        track_id: `file:7:subtitle:${combinedIndex}`,
        combined_index: combinedIndex,
        source: "external",
        codec: "srt",
        language: "eng",
        label: "English",
        url: `/stream/session-1/subtitles/${combinedIndex}.vtt?file_id=7`,
      });
    const initialPlan = fixturePlanV3({ subtitle: { mode: "off", inventory: [] } });
    const twinPlan = fixturePlanV3({
      plan_id: "plan:subtwins0000000001",
      plan_attempt_key: "v3:subtwins0000000001",
      subtitle: { mode: "off", inventory: [twin(0), twin(1)] },
    });
    const replanBodies: Array<Record<string, unknown>> = [];
    let releaseReplan: ((response: Response) => void) | undefined;
    const heldReplan = new Promise<Response>((resolve) => {
      releaseReplan = resolve;
    });
    vi.stubGlobal(
      "fetch",
      vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
        const url = String(input);
        if (url.endsWith("/playback/start")) return playablePlan(initialPlan);
        if (url.endsWith("/playback/session-1/replan")) {
          replanBodies.push(JSON.parse(String(init?.body)) as Record<string, unknown>);
          if (replanBodies.length === 1) return heldReplan;
          return jsonResponse({
            protocol_version: 3,
            server_features: ["playback_plan_v3"],
            outcome: "playable",
            session_id: "session-1",
            playback_plan: twinPlan,
          });
        }
        if (url.endsWith("/playback/route-events")) return new Response(null, { status: 202 });
        if (init?.method === "DELETE") return new Response(null, { status: 204 });
        throw new Error(`Unexpected request: ${url}`);
      }),
    );

    const { result, unmount } = renderHook(
      () => usePlaybackSession("request-1", [], [], 7, 0, false, "auto"),
      { wrapper },
    );
    await waitFor(() => expect(result.current.plan?.session_id).toBe("session-1"));

    act(() => void result.current.refreshSubtitles(100));
    await waitFor(() => expect(replanBodies).toHaveLength(1));
    // The click is made against the deferred inventory while the replacement
    // plan is still in flight, so it travels with the clicked fallback row.
    act(() => result.current.changeSubtitleTrack(0, 130, englishFallback));

    await act(async () => {
      releaseReplan?.(
        jsonResponse({
          protocol_version: 3,
          server_features: ["playback_plan_v3"],
          outcome: "playable",
          session_id: "session-1",
          playback_plan: twinPlan,
        }),
      );
      await heldReplan;
    });

    // The replacement inventory names two distinct tracks with the same
    // descriptor, so the captured row cannot be reconciled without guessing.
    await waitFor(() => expect(result.current.plan?.plan_id).toBe(twinPlan.plan_id));
    await waitFor(() =>
      expect(result.current.trackSelectionNotice?.message).toContain("subtitle track"),
    );
    expect(replanBodies).toHaveLength(1);

    unmount();
  });

  it("treats a selection_unavailable subtitle answer as terminal for that pick", async () => {
    const english = fixtureSubtitleInventoryItemV3({
      track_id: "file:7:subtitle:0",
      combined_index: 0,
      source: "external",
      codec: "srt",
      language: "eng",
      label: "English",
      url: "/stream/session-1/subtitles/0.vtt?file_id=7",
    });
    const french = fixtureSubtitleInventoryItemV3({
      track_id: "file:7:subtitle:1",
      combined_index: 1,
      source: "external",
      codec: "srt",
      language: "fra",
      label: "French",
      url: "/stream/session-1/subtitles/1.vtt?file_id=7",
    });
    const initialPlan = fixturePlanV3({
      subtitle: { mode: "off", inventory: [english, french] },
    });
    const rejectedPlan = fixturePlanV3({
      plan_id: "plan:subreject000000001",
      plan_attempt_key: "v3:subreject000000001",
      subtitle: { mode: "off", inventory: [english, french] },
      claims: {
        video: { hdr10: false, hdr10_plus: false, hlg: false, dolby_vision: false },
        audio: { codec: "aac", passthrough: false, atmos_preserved: false },
        subtitles: {
          ass_styling_preserved: false,
          bitmap_overlay: false,
          bitmap_sidecar: false,
          reason: "selection_unavailable",
        },
      },
      degradation_warnings: [
        { code: "subtitle_track_unavailable", message: "The selected subtitle is unavailable." },
      ],
    });
    const replanBodies: Array<Record<string, unknown>> = [];
    const fetchMock = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const url = String(input);
      if (url.endsWith("/playback/start")) {
        return jsonResponse(
          {
            protocol_version: 3,
            server_features: ["playback_plan_v3"],
            outcome: "playable",
            session_id: "session-1",
            playback_plan: initialPlan,
          },
          { status: 201 },
        );
      }
      if (url.endsWith("/playback/session-1/replan")) {
        replanBodies.push(JSON.parse(String(init?.body)) as Record<string, unknown>);
        return jsonResponse({
          protocol_version: 3,
          server_features: ["playback_plan_v3"],
          outcome: "playable",
          session_id: "session-1",
          playback_plan: rejectedPlan,
        });
      }
      if (url.endsWith("/playback/route-events")) return new Response(null, { status: 202 });
      if (init?.method === "DELETE") return new Response(null, { status: 204 });
      throw new Error(`Unexpected request: ${url}`);
    });
    vi.stubGlobal("fetch", fetchMock);

    const { result, unmount } = renderHook(
      () => usePlaybackSession("request-1", [], [], 7, 0, false, "auto"),
      { wrapper },
    );
    await waitFor(() => expect(result.current.plan?.session_id).toBe("session-1"));

    act(() => result.current.changeSubtitleTrack(1, 45));
    await waitFor(() => expect(replanBodies).toHaveLength(1));
    // The answer is a rejection, not a successful subtitles-off change.
    await waitFor(() =>
      expect(result.current.trackSelectionNotice?.message).toContain("subtitle track"),
    );

    // Replaying the same pick against the same inventory is terminal: the
    // client stops instead of sending the request the server already answered.
    act(() => result.current.changeSubtitleTrack(1, 45));
    await waitFor(() => expect(replanBodies).toHaveLength(1));
    expect(replanBodies).toHaveLength(1);

    unmount();
  });

  it("holds a subtitle pick through a pending inventory that a replan dropped from the plan", async () => {
    const englishFallback: PlayerSubtitleInfo = {
      index: 0,
      media_file_id: 7,
      track_id: "file:7:subtitle:0",
      language: "eng",
      codec: "srt",
      label: "English",
      source: "external",
      url: "",
    };
    const englishItem = fixtureSubtitleInventoryItemV3({
      track_id: "file:7:subtitle:0",
      combined_index: 0,
      source: "external",
      codec: "srt",
      language: "eng",
      label: "English",
      url: "/stream/session-1/subtitles/0.vtt?file_id=7",
    });
    const initialPlan = fixturePlanV3({
      subtitle: { mode: "off", inventory: [] },
      inventory_status: "declared",
      inventory_provenance: "pending",
      tracks_pending: true,
    });
    // A replan built before the deferred probe lands can omit the explicit
    // pending marker while still serving declared, empty metadata (older server
    // or any replan path that drops the flag). The client must still treat the
    // ordinal space as unestablished and wait for the verified push.
    const replannedWithoutPending = fixturePlanV3({
      plan_id: "plan:replan-dropped-pending",
      plan_attempt_key: "v3:replan-dropped-pending",
      subtitle: { mode: "off", inventory: [] },
      inventory_status: "declared",
    });
    const verifiedPlan = fixturePlanV3({
      plan_id: "plan:verified-subtitles",
      plan_attempt_key: "v3:verified-subtitles",
      subtitle: { mode: "off", inventory: [englishItem] },
      inventory_status: "verified",
      inventory_provenance: "verified",
    });
    const replanBodies: Array<Record<string, unknown>> = [];
    const fetchMock = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const url = String(input);
      if (url.endsWith("/playback/start")) {
        return jsonResponse(
          {
            protocol_version: 3,
            server_features: ["playback_plan_v3", "deferred_track_inventory_v1"],
            outcome: "playable",
            session_id: "session-1",
            playback_plan: initialPlan,
          },
          { status: 201 },
        );
      }
      if (url.endsWith("/playback/session-1/replan")) {
        replanBodies.push(JSON.parse(String(init?.body)) as Record<string, unknown>);
        return jsonResponse({
          protocol_version: 3,
          server_features: ["playback_plan_v3"],
          outcome: "playable",
          session_id: "session-1",
          playback_plan: replanBodies.length === 1 ? replannedWithoutPending : verifiedPlan,
        });
      }
      if (url.endsWith("/playback/route-events")) return new Response(null, { status: 202 });
      if (init?.method === "DELETE") return new Response(null, { status: 204 });
      throw new Error(`Unexpected request: ${url}`);
    });
    vi.stubGlobal("fetch", fetchMock);

    const { result, unmount } = renderHook(
      () => usePlaybackSession("request-1", [], [], 7, 0, false, "auto"),
      { wrapper },
    );
    await waitFor(() => expect(result.current.plan?.session_id).toBe("session-1"));

    act(() => {
      void result.current.refreshSubtitles(30);
    });
    await waitFor(() => expect(result.current.plan?.plan_id).toBe(replannedWithoutPending.plan_id));
    expect(replanBodies).toHaveLength(1);

    act(() => result.current.changeSubtitleTrack(0, 45, englishFallback));
    expect(replanBodies).toHaveLength(1);
    expect(result.current.trackSelectionNotice).toBeNull();

    act(() =>
      result.current.applyInventoryUpdate({
        session_id: "session-1",
        inventory_status: "verified",
        inventory_revision: "inv:verified-subtitles",
        effective_media_file_id: 7,
        audio_tracks: initialPlan.audio_tracks ?? [],
        subtitle_inventory: [englishItem],
      }),
    );

    await waitFor(() => expect(replanBodies).toHaveLength(2));
    expect(replanBodies[1]).toMatchObject({
      operation: "track_change",
      selected_tracks: { subtitle: { id: "file:7:subtitle:0", index: 0 } },
    });
    expect(result.current.trackSelectionNotice).toBeNull();
    expect(result.current.subtitleInventoryProvisional).toBe(false);

    unmount();
  });

  it("replays a held pick without a captured row at its exact ordinal", async () => {
    const initialPlan = fixturePlanV3({
      audio_tracks: [audioRows[0]!],
      selected_tracks: { audio: { id: "", index: 0 } },
    });
    const replacementPlan = fixturePlanV3({
      plan_id: "plan:idlessordinal00001",
      plan_attempt_key: "v3:idlessordinal00001",
      audio_tracks: audioRows,
      selected_tracks: { audio: { id: "", index: 0 } },
    });
    const replanBodies: Array<Record<string, unknown>> = [];
    vi.stubGlobal(
      "fetch",
      vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
        const url = String(input);
        if (url.endsWith("/playback/start")) return playablePlan(initialPlan);
        if (url.endsWith("/playback/session-1/replan")) {
          replanBodies.push(JSON.parse(String(init?.body)) as Record<string, unknown>);
          return jsonResponse({
            protocol_version: 3,
            server_features: ["playback_plan_v3"],
            outcome: "playable",
            session_id: "session-1",
            playback_plan: replacementPlan,
          });
        }
        if (url.endsWith("/playback/route-events")) return new Response(null, { status: 202 });
        if (init?.method === "DELETE") return new Response(null, { status: 204 });
        throw new Error(`Unexpected request: ${url}`);
      }),
    );

    const { result, unmount } = renderHook(
      () => usePlaybackSession("request-1", [], [], 7, 0, false, "auto"),
      { wrapper },
    );
    await waitFor(() => expect(result.current.plan?.session_id).toBe("session-1"));

    act(() => void result.current.refreshSubtitles(100));
    await waitFor(() => expect(replanBodies).toHaveLength(1));
    // The menu has one row, so the click at index 1 carries no captured row.
    act(() => result.current.switchAudioTrack(1, 130));

    await waitFor(() => expect(replanBodies).toHaveLength(2));
    // An id-less plan has only the ordinal channel; the held click's exact
    // slot is the fallback instead of a drop.
    expect(replanBodies[1]).toMatchObject({
      operation: "track_change",
      selected_tracks: { audio: { id: "", index: 1 } },
    });
    expect(result.current.trackSelectionNotice).toBeNull();

    unmount();
  });

  it("sends an empty-plan audio pick without spending the refresh budget", async () => {
    const initialPlan = fixturePlanV3({
      audio_tracks: [],
      inventory_status: "declared",
      inventory_provenance: "declared",
      tracks_pending: true,
      selected_tracks: { audio: { id: "", index: 0 } },
    });
    const replanBodies: Array<Record<string, unknown>> = [];
    vi.stubGlobal(
      "fetch",
      vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
        const url = String(input);
        if (url.endsWith("/playback/start")) return playablePlan(initialPlan);
        if (url.endsWith("/playback/session-1/replan")) {
          replanBodies.push(JSON.parse(String(init?.body)) as Record<string, unknown>);
          return jsonResponse({
            protocol_version: 3,
            server_features: ["playback_plan_v3"],
            outcome: "playable",
            session_id: "session-1",
            playback_plan: fixturePlanV3({ audio_tracks: audioRows }),
          });
        }
        if (url.endsWith("/playback/route-events")) return new Response(null, { status: 202 });
        if (init?.method === "DELETE") return new Response(null, { status: 204 });
        throw new Error(`Unexpected request: ${url}`);
      }),
    );

    const { result, unmount } = renderHook(
      () => usePlaybackSession("request-1", [], [], 7, 0, false, "auto"),
      { wrapper },
    );
    await waitFor(() => expect(result.current.plan?.session_id).toBe("session-1"));
    act(() => result.current.applyAudioInventory(audioRows, 7));

    act(() => result.current.switchAudioTrack(1, 90));

    await waitFor(() => expect(replanBodies).toHaveLength(1));
    // The plan publishes no inventory, so the ordinal is the only channel the
    // server has; the pick goes straight out rather than refreshing first.
    expect(replanBodies[0]).toMatchObject({
      operation: "track_change",
      selected_tracks: { audio: { id: "", index: 1 } },
    });
    expect(result.current.trackSelectionNotice).toBeNull();

    unmount();
  });
});

describe("usePlaybackSession dead-session recovery", () => {
  // A plan the viewer has selections on, so the rebuild can be checked to carry
  // them rather than falling back to server defaults.
  const selectedPlan = (sessionId: string, mediaFileId = 7) =>
    fixturePlanV3({
      session_id: sessionId,
      requested_media_file_id: mediaFileId,
      effective_media_file_id: mediaFileId,
      selected_tracks: {
        audio: { id: "file:7:audio:1", index: 1 },
        subtitle: { id: "file:7:subtitle:2", index: 2 },
      },
    });

  it("rebuilds a reaped session once at the live position and selections", async () => {
    const startBodies: Array<Record<string, unknown>> = [];
    const fetchMock = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const url = String(input);
      if (url.endsWith("/playback/start")) {
        startBodies.push(JSON.parse(String(init?.body)) as Record<string, unknown>);
        const sessionId = startBodies.length === 1 ? "session-1" : "session-2";
        return jsonResponse(
          {
            protocol_version: 3,
            server_features: ["playback_plan_v3"],
            outcome: "playable",
            session_id: sessionId,
            playback_plan: selectedPlan(sessionId),
          },
          { status: 201 },
        );
      }
      if (url.endsWith("/playback/session-1/replan")) {
        return jsonResponse(
          { error: "playback_session_not_found", message: "Playback session not found" },
          { status: 404 },
        );
      }
      if (url.endsWith("/playback/route-events")) {
        return new Response(null, { status: 202 });
      }
      if (init?.method === "DELETE") {
        return jsonResponse({ outcome: "stopped" });
      }
      throw new Error(`Unexpected request: ${url}`);
    });
    vi.stubGlobal("fetch", fetchMock);

    const { result, unmount } = renderHook(
      () => usePlaybackSession("request-1", [], [], 7, 0, false, "auto"),
      { wrapper },
    );
    await waitFor(() => expect(result.current.plan).not.toBeNull());

    // The viewer pauses at 321s, then the server reaps the session under them.
    act(() => {
      result.current.updatePlaybackState(300, true);
      result.current.updatePlaybackState(321, false);
    });

    await act(async () => {
      await result.current.reanchorSeek(321);
    });

    await waitFor(() => expect(result.current.plan?.session_id).toBe("session-2"));
    expect(startBodies).toHaveLength(2);
    const rebuild = startBodies[1]!;
    expect(rebuild.file_id).toBe(7);
    expect(rebuild.start_position).toBe(321);
    expect(rebuild.carried_audio_track_id).toBe("file:7:audio:1");
    expect(rebuild.subtitle_track_index).toBe(2);
    // The dead plan no longer owns the player, and no error dead-ends it.
    expect(result.current.error).toBeNull();
    // Play/pause state survives the rebuild.
    expect(result.current.shouldAutoPlay).toBe(false);

    // One reaped session gets exactly one rebuild: flushing further turns must
    // not produce a third start.
    await act(async () => {
      await Promise.resolve();
    });
    expect(startBodies).toHaveLength(2);

    unmount();
  });

  it("rebuilds a reaped version-switch session with its explicit selection", async () => {
    const startBodies: Array<Record<string, unknown>> = [];
    const fetchMock = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const url = String(input);
      if (url.endsWith("/playback/start")) {
        const body = JSON.parse(String(init?.body)) as Record<string, unknown>;
        startBodies.push(body);
        const sessionId = `session-${startBodies.length}`;
        return jsonResponse(
          {
            protocol_version: 3,
            server_features: ["playback_plan_v3"],
            outcome: "playable",
            session_id: sessionId,
            playback_plan: selectedPlan(sessionId, (body.file_id as number) ?? 7),
          },
          { status: 201 },
        );
      }
      if (url.includes("/replan")) {
        return jsonResponse(
          { error: "playback_session_not_found", message: "Playback session not found" },
          { status: 404 },
        );
      }
      if (url.endsWith("/playback/route-events")) {
        return new Response(null, { status: 202 });
      }
      if (init?.method === "DELETE") {
        return jsonResponse({ outcome: "stopped" });
      }
      throw new Error(`Unexpected request: ${url}`);
    });
    vi.stubGlobal("fetch", fetchMock);

    const { result, unmount } = renderHook(
      () => usePlaybackSession("request-1", [], [], 7, 0, false, "auto"),
      { wrapper },
    );
    await waitFor(() => expect(result.current.plan).not.toBeNull());
    // The auto-selected initial start declares the server-owned choice.
    expect(startBodies[0]).toMatchObject({ file_id: 7, file_selection: "auto" });

    // A version switch starts explicit; the viewer picked version B.
    act(() => result.current.switchVersion(99, 120));
    await waitFor(() => expect(result.current.plan?.requested_media_file_id).toBe(99));
    expect(startBodies[1]).toMatchObject({ file_id: 99, file_selection: "explicit" });

    // B is reaped under the viewer. The rebuild must carry the switch's
    // explicit selection, not revert to the mount-time auto choice; otherwise
    // the server may silently substitute another edition for B.
    await act(async () => {
      await result.current.reanchorSeek(150);
    });
    await waitFor(() => expect(startBodies).toHaveLength(3));

    const rebuild = startBodies[2]!;
    expect(rebuild.file_id).toBe(99);
    expect(rebuild.file_selection).toBe("explicit");
    expect(result.current.error).toBeNull();

    unmount();
  });

  it("does not rebuild the same dead session twice", async () => {
    const startBodies: Array<Record<string, unknown>> = [];
    const fetchMock = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const url = String(input);
      if (url.endsWith("/playback/start")) {
        startBodies.push(JSON.parse(String(init?.body)) as Record<string, unknown>);
        // The replacement start re-mints the same session id, so the second
        // refusal names the session already rebuilt.
        return jsonResponse(
          {
            protocol_version: 3,
            server_features: ["playback_plan_v3"],
            outcome: "playable",
            session_id: "session-1",
            playback_plan: fixturePlanV3({ session_id: "session-1" }),
          },
          { status: 201 },
        );
      }
      if (url.endsWith("/playback/session-1/replan")) {
        return jsonResponse(
          { error: "playback_session_not_found", message: "Playback session not found" },
          { status: 404 },
        );
      }
      if (url.endsWith("/playback/route-events")) {
        return new Response(null, { status: 202 });
      }
      if (init?.method === "DELETE") {
        return jsonResponse({ outcome: "stopped" });
      }
      throw new Error(`Unexpected request: ${url}`);
    });
    vi.stubGlobal("fetch", fetchMock);

    const { result, unmount } = renderHook(
      () => usePlaybackSession("request-1", [], [], 7, 0, false, "auto"),
      { wrapper },
    );
    await waitFor(() => expect(result.current.plan).not.toBeNull());

    await act(async () => {
      await result.current.reanchorSeek(300);
    });
    await waitFor(() => expect(startBodies).toHaveLength(2));

    // A second refusal for the session already rebuilt surfaces its copy
    // instead of starting a third time.
    await act(async () => {
      await result.current.reanchorSeek(600);
    });
    await waitFor(() =>
      expect(result.current.error).toBe(
        "This playback session is no longer active. Start it again to keep watching.",
      ),
    );
    expect(startBodies).toHaveLength(2);

    unmount();
  });
});

describe("usePlaybackSession seek reanchor autoplay", () => {
  it("keeps the replacement playing when the old transport pauses before adoption", async () => {
    let releaseReplan: ((response: Response) => void) | null = null;
    const fetchMock = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const url = String(input);
      if (url.endsWith("/playback/start")) {
        return jsonResponse({
          protocol_version: 3,
          server_features: ["playback_plan_v3"],
          outcome: "playable",
          session_id: "session-1",
          playback_plan: fixturePlanV3({ session_id: "session-1" }),
        });
      }
      if (url.endsWith("/playback/session-1/replan")) {
        return new Promise<Response>((resolve) => {
          releaseReplan = resolve;
        });
      }
      if (url.endsWith("/playback/route-events")) return new Response(null, { status: 202 });
      if (init?.method === "DELETE") return jsonResponse({ outcome: "stopped" });
      throw new Error(`Unexpected request: ${url}`);
    });
    vi.stubGlobal("fetch", fetchMock);

    const { result, unmount } = renderHook(
      () => usePlaybackSession("request-1", [], [], 7, 0, false, "auto"),
      { wrapper },
    );
    await waitFor(() => expect(result.current.plan).not.toBeNull());

    // The viewer is playing; the reanchor is answered after the old transport
    // has already been torn down and reported the pause that teardown forces.
    act(() => {
      result.current.updatePlaybackState(120, true);
      result.current.reportFirstFrame();
    });
    expect(result.current.shouldAutoPlay).toBe(true);

    let seek: Promise<boolean> | undefined;
    act(() => {
      seek = result.current.reanchorSeek(900);
    });
    await waitFor(() => expect(releaseReplan).not.toBeNull());
    act(() => result.current.updatePlaybackState(120, false));

    await act(async () => {
      releaseReplan!(
        jsonResponse({
          protocol_version: 3,
          server_features: ["playback_plan_v3"],
          outcome: "playable",
          session_id: "session-1",
          playback_plan: fixturePlanV3({
            session_id: "session-1",
            plan_id: "plan:seek-autoplay0001",
            plan_attempt_key: "v3:seek-autoplay0001",
            stream: {
              ...fixturePlanV3().stream,
              url: "/stream/session-1?seek=900",
            },
            timeline: {
              ...fixturePlanV3().timeline,
              source_start_seconds: 900,
              player_start_seconds: 0,
              stream_origin_seconds: 900,
              timeline_offset_seconds: 900,
            },
          }),
        }),
      );
      await seek;
    });

    // The teardown's pause is not the viewer's intent: the replacement must
    // autoplay, or the viewer gets a frozen frame that claims to be playing.
    expect(result.current.shouldAutoPlay).toBe(true);
    unmount();
  });

  it("keeps autoplay through a rapid backward seek sequence", async () => {
    let releaseReplan: ((response: Response) => void) | null = null;
    const fetchMock = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const url = String(input);
      if (url.endsWith("/playback/start")) {
        return jsonResponse({
          protocol_version: 3,
          server_features: ["playback_plan_v3"],
          outcome: "playable",
          session_id: "session-1",
          playback_plan: fixturePlanV3({ session_id: "session-1" }),
        });
      }
      if (url.endsWith("/playback/session-1/replan")) {
        return new Promise<Response>((resolve) => {
          releaseReplan = resolve;
        });
      }
      if (url.endsWith("/playback/route-events")) return new Response(null, { status: 202 });
      if (init?.method === "DELETE") return jsonResponse({ outcome: "stopped" });
      throw new Error(`Unexpected request: ${url}`);
    });
    vi.stubGlobal("fetch", fetchMock);

    const { result, unmount } = renderHook(
      () => usePlaybackSession("request-1", [], [], 7, 0, false, "auto"),
      { wrapper },
    );
    await waitFor(() => expect(result.current.plan).not.toBeNull());
    act(() => {
      result.current.updatePlaybackState(700, true);
      result.current.reportFirstFrame();
    });

    const targets = [690, 680, 670, 660, 650, 640];
    for (const [index, target] of targets.entries()) {
      let seek: Promise<boolean> | undefined;
      act(() => {
        seek = result.current.reanchorSeek(target, true);
      });
      await waitFor(() => expect(releaseReplan).not.toBeNull());
      // Each replacement pauses the element while it loads. That is not the
      // viewer pausing, and must not become the next plan's autoplay intent.
      act(() => result.current.updatePlaybackState(target, false));
      await act(async () => {
        releaseReplan!(
          jsonResponse({
            protocol_version: 3,
            server_features: ["playback_plan_v3"],
            outcome: "playable",
            session_id: "session-1",
            playback_plan: fixturePlanV3({
              session_id: "session-1",
              plan_id: `plan:rapid-seek-${index}`,
              plan_attempt_key: `v3:rapid-seek-${index}`,
              timeline: {
                ...fixturePlanV3().timeline,
                source_start_seconds: target,
                player_start_seconds: 0,
                stream_origin_seconds: target,
                timeline_offset_seconds: target,
              },
            }),
          }),
        );
        await seek;
      });
      releaseReplan = null;
      expect(result.current.shouldAutoPlay).toBe(true);
    }

    unmount();
  });
});

describe("usePlaybackSession refused seek retry", () => {
  const audioPlan = () =>
    fixturePlanV3({
      session_id: "session-1",
      audio_tracks: [
        {
          track_id: "file:7:audio:0",
          selection_index: 0,
          index: 0,
          codec: "aac",
          channels: 2,
          language: "eng",
          default: true,
        },
        {
          track_id: "file:7:audio:1",
          selection_index: 1,
          index: 1,
          codec: "aac",
          channels: 2,
          language: "jpn",
          default: false,
        },
      ],
      selected_tracks: { audio: { id: "file:7:audio:0", index: 0 } },
    });

  it("keeps the retry card instead of dispatching a queued track change", async () => {
    let releaseSeek: ((response: Response) => void) | null = null;
    const replanBodies: Array<Record<string, unknown>> = [];
    const fetchMock = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const url = String(input);
      if (url.endsWith("/playback/start")) {
        return jsonResponse({
          protocol_version: 3,
          server_features: ["playback_plan_v3"],
          outcome: "playable",
          session_id: "session-1",
          playback_plan: audioPlan(),
        });
      }
      if (url.endsWith("/playback/session-1/replan")) {
        replanBodies.push(JSON.parse(String(init?.body)) as Record<string, unknown>);
        return new Promise<Response>((resolve) => {
          releaseSeek = resolve;
        });
      }
      if (url.endsWith("/playback/route-events")) return new Response(null, { status: 202 });
      if (init?.method === "DELETE") return jsonResponse({ outcome: "stopped" });
      throw new Error(`Unexpected request: ${url}`);
    });
    vi.stubGlobal("fetch", fetchMock);

    const { result, unmount } = renderHook(
      () => usePlaybackSession("request-1", [], [], 7, 0, false, "auto"),
      { wrapper },
    );
    await waitFor(() => expect(result.current.plan).not.toBeNull());
    act(() => {
      result.current.updatePlaybackState(120, true);
      result.current.reportFirstFrame();
    });

    let seek: Promise<boolean> | undefined;
    act(() => {
      seek = result.current.reanchorSeek(900, true);
    });
    await waitFor(() => expect(releaseSeek).not.toBeNull());

    // A track pick made while the seek is in flight is queued behind it. On a
    // degraded source it can otherwise fire the moment the seek is refused and
    // replace the retry card with a 30s transport hold.
    act(() => result.current.switchAudioTrack(1, 120));

    await act(async () => {
      releaseSeek!(
        jsonResponse({
          protocol_version: 3,
          server_features: ["playback_plan_v3"],
          outcome: "terminal",
          session_id: "session-1",
          terminal: {
            reason: "transcode_start_failed",
            message: "failed to resolve remux seek position",
            retryable: true,
          },
        }),
      );
      await seek;
    });

    await waitFor(() => expect(result.current.errorReason).toBe("transcode_start_failed"));
    expect(result.current.errorRetryable).toBe(true);
    expect(replanBodies.filter((body) => body.operation === "track_change")).toHaveLength(0);

    // The same holds for the automatic default-audio reconcile: acknowledging
    // the invalidation must not hide the viewer's only retry.
    expect(
      await result.current.invalidatePlan(
        result.current.plan!.plan_id,
        "default_audio_reconciliation",
        120,
      ),
    ).toBe(true);
    expect(replanBodies.filter((body) => body.operation === "track_change")).toHaveLength(0);
    expect(result.current.errorReason).toBe("transcode_start_failed");
    expect(result.current.errorRetryable).toBe(true);

    unmount();
  });
});

describe("usePlaybackSession seek reanchor evidence recovery", () => {
  const SEEK_EVIDENCE_MESSAGE =
    "The frozen playback source could not be reopened; start a new playback attempt.";

  // A plan the viewer has selections on, so the rebuild can be checked to carry
  // them rather than falling back to server defaults.
  const selectedPlan = (sessionId: string) =>
    fixturePlanV3({
      session_id: sessionId,
      stream: {
        url: `/stream/${sessionId}/master.m3u8`,
        protocol: "hls",
        mime_type: "application/vnd.apple.mpegurl",
        headers: {},
        header_refresh: "none",
      },
      requested_media_file_id: 7,
      effective_media_file_id: 7,
      effective_virtual_uri: "virtual://movie/x?result=8376",
      selected_tracks: {
        audio: { id: "file:7:audio:1", index: 1 },
        subtitle: { id: "file:7:subtitle:2", index: 2 },
      },
    });

  const seekEvidenceTerminal = (sessionId: string) => ({
    protocol_version: 3,
    server_features: ["playback_plan_v3"],
    outcome: "adaptation_unavailable",
    session_id: sessionId,
    terminal: {
      reason: "seek_reanchor_evidence_unavailable",
      message: SEEK_EVIDENCE_MESSAGE,
      retryable: true,
    },
  });

  // Records the start bodies and answers every start with the next session in
  // the chain, so a rebuild is visible as a second start.
  function startChainMock(
    startBodies: Array<Record<string, unknown>>,
    replan: (sessionId: string, body: Record<string, unknown>) => unknown,
    deletes: string[] = [],
    planFor: (sessionId: string) => ReturnType<typeof fixturePlanV3> = selectedPlan,
  ) {
    return vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const url = String(input);
      if (url.endsWith("/playback/start")) {
        startBodies.push(JSON.parse(String(init?.body)) as Record<string, unknown>);
        const sessionId = `session-${startBodies.length}`;
        return jsonResponse(
          {
            protocol_version: 3,
            server_features: ["playback_plan_v3"],
            outcome: "playable",
            session_id: sessionId,
            playback_plan: planFor(sessionId),
          },
          { status: 201 },
        );
      }
      const replanMatch = /\/playback\/([^/]+)\/replan$/.exec(url);
      if (replanMatch) {
        const body = JSON.parse(String(init?.body)) as Record<string, unknown>;
        return jsonResponse(replan(replanMatch[1]!, body));
      }
      if (url.endsWith("/playback/route-events")) return new Response(null, { status: 202 });
      if (init?.method === "DELETE") {
        deletes.push(url);
        return jsonResponse({ outcome: "stopped" });
      }
      throw new Error(`Unexpected request: ${url}`);
    });
  }

  it("keeps the session and surfaces the retryable card when the frozen source cannot be reopened", async () => {
    const startBodies: Array<Record<string, unknown>> = [];
    const replanBodies: Array<Record<string, unknown>> = [];
    const deletes: string[] = [];
    vi.stubGlobal(
      "fetch",
      startChainMock(
        startBodies,
        (sessionId, body) => {
          replanBodies.push(body);
          return seekEvidenceTerminal(sessionId);
        },
        deletes,
      ),
    );

    const { result, unmount } = renderHook(
      () => usePlaybackSession("request-1", [], [], 7, 0, false, "auto"),
      { wrapper },
    );
    await waitFor(() => expect(result.current.plan).not.toBeNull());
    expect(result.current.plan?.session_id).toBe("session-1");

    // The row's pinned candidate vanished and the server offers its current
    // listing as display data; a rebuild must keep naming that candidate.
    act(() =>
      result.current.applyInventoryUpdate({
        session_id: "session-1",
        inventory_revision: "inv:offered-7398",
        inventory_status: "verified",
        effective_media_file_id: 7,
        offered_virtual_uri: "virtual://movie/x?result=7398",
        audio_tracks: [
          {
            codec: "eac3",
            channels: 6,
            layout: "5.1",
            language: "eng",
            default: true,
            track_id: "file:7:audio:1",
          },
        ],
        subtitle_inventory: [],
      }),
    );

    let accepted = true;
    await act(async () => {
      accepted = await result.current.reanchorSeek(918.161458);
    });

    // A provider read failure is a retryable condition, not a verdict on the
    // session. The plan stays on screen behind the card, and nothing DELETEs
    // the session: the source may reopen on the next attempt.
    expect(accepted).toBe(false);
    await waitFor(() => expect(result.current.error).toBe(SEEK_EVIDENCE_MESSAGE));
    expect(result.current.errorReason).toBe("seek_reanchor_evidence_unavailable");
    expect(result.current.errorRetryable).toBe(true);
    expect(result.current.plan?.session_id).toBe("session-1");
    expect(replanBodies).toHaveLength(1);
    expect(replanBodies[0]).toMatchObject({ operation: "seek_reanchor" });
    expect(startBodies).toHaveLength(1);
    expect(deletes).toEqual([]);

    // The player restores the pre-seek position while the card is up. That
    // report must not overwrite the viewer's refused target: the retry starts
    // where they asked to go, not where the card put the controls back.
    act(() => result.current.updatePlaybackState(32.172995, false));

    // The card's Try again is a fresh start; the provider has recovered, so it
    // plays at the seek target with the viewer's tracks and offered release.
    // The pause the card reported above is not the viewer's intent.
    act(() => result.current.restartPlayback(true));
    await waitFor(() => expect(result.current.plan?.session_id).toBe("session-2"));

    expect(startBodies).toHaveLength(2);
    expect(startBodies[1]).toMatchObject({
      file_id: 7,
      file_selection: "auto",
      start_position: 918.161458,
      carried_audio_track_id: "file:7:audio:1",
      subtitle_track_index: 2,
    });
    // A fresh start re-resolves the source; it is not a relink retry.
    expect(startBodies[1]?.force_relink).toBeUndefined();
    expect(result.current.error).toBeNull();
    // The replacement plays: the retry card's pause does not carry over.
    expect(result.current.shouldAutoPlay).toBe(true);
    // Only the viewer's retry replaces the session, and the retry does not
    // issue another reanchor: the refused target was consumed by the start.
    expect(replanBodies).toHaveLength(1);
    expect(deletes).toEqual(["/api/v2/playback/session-1"]);

    unmount();
  });

  it("does not restart for another seek terminal reason", async () => {
    const startBodies: Array<Record<string, unknown>> = [];
    vi.stubGlobal(
      "fetch",
      startChainMock(startBodies, (sessionId) => ({
        protocol_version: 3,
        server_features: ["playback_plan_v3"],
        outcome: "terminal",
        session_id: sessionId,
        terminal: {
          reason: "session_expired",
          message: "This playback session is no longer active.",
          retryable: false,
        },
      })),
    );

    const { result, unmount } = renderHook(
      () => usePlaybackSession("request-1", [], [], 7, 0, false, "auto"),
      { wrapper },
    );
    await waitFor(() => expect(result.current.plan).not.toBeNull());

    await act(async () => {
      expect(await result.current.reanchorSeek(1234)).toBe(false);
    });

    await waitFor(() => expect(result.current.error).toBeTruthy());
    expect(result.current.errorReason).toBe("session_expired");
    expect(startBodies).toHaveLength(1);

    unmount();
  });

  it("does not restart for the seek terminal on another operation", async () => {
    const startBodies: Array<Record<string, unknown>> = [];
    vi.stubGlobal(
      "fetch",
      startChainMock(startBodies, (sessionId) => seekEvidenceTerminal(sessionId)),
    );

    const { result, unmount } = renderHook(
      () => usePlaybackSession("request-1", [], [], 7, 0, false, "auto"),
      { wrapper },
    );
    await waitFor(() => expect(result.current.plan).not.toBeNull());

    await act(async () => {
      expect(await result.current.refreshSubtitles(100)).toBe(false);
    });

    await waitFor(() =>
      expect(result.current.errorReason).toBe("seek_reanchor_evidence_unavailable"),
    );
    expect(result.current.errorRetryable).toBe(true);
    // Only a failed `seek_reanchor` authorizes the rebuild.
    expect(startBodies).toHaveLength(1);

    unmount();
  });

  // A retryable seek refusal keeps the plan and shows the same card for every
  // terminal the server marks retryable. The card's target is the seek the
  // viewer asked for, whatever the server's copy says, so each of them must
  // start the fresh session there rather than at the restored pre-seek position.
  it.each([
    "seek_reanchor_evidence_unavailable",
    "seek_reanchor_recipe_unavailable",
    "transcode_start_failed",
    "capacity_unavailable",
  ])("retries %s at the refused seek target", async (reason) => {
    const startBodies: Array<Record<string, unknown>> = [];
    vi.stubGlobal(
      "fetch",
      startChainMock(startBodies, (sessionId) => ({
        protocol_version: 3,
        server_features: ["playback_plan_v3"],
        outcome: "adaptation_unavailable",
        session_id: sessionId,
        terminal: {
          reason,
          message: "The seek could not be started.",
          retryable: true,
        },
      })),
    );

    const { result, unmount } = renderHook(
      () => usePlaybackSession("request-1", [], [], 7, 0, false, "auto"),
      { wrapper },
    );
    await waitFor(() => expect(result.current.plan).not.toBeNull());

    await act(async () => {
      expect(await result.current.reanchorSeek(918.161458)).toBe(false);
    });
    await waitFor(() => expect(result.current.errorReason).toBe(reason));
    expect(result.current.errorRetryable).toBe(true);

    // The player puts the controls back where the seek started.
    act(() => result.current.updatePlaybackState(32.172995, false));

    act(() => result.current.restartPlayback());
    await waitFor(() => expect(result.current.plan?.session_id).toBe("session-2"));

    expect(startBodies).toHaveLength(2);
    expect(startBodies[1]?.start_position).toBe(918.161458);

    unmount();
  });

  // A seek fence can stop the transport before the server answers. Whether the
  // server calls its refusal retryable or not, the client is left with no
  // generation to play; the card must offer the fresh start at the seek target
  // rather than a dead player. A fresh start is a different request from the
  // replan the server refused, so its retryable flag does not apply to it.
  it("retries a non-retryable seek terminal at the refused target", async () => {
    const startBodies: Array<Record<string, unknown>> = [];
    const deletes: string[] = [];
    vi.stubGlobal(
      "fetch",
      startChainMock(
        startBodies,
        (sessionId) => ({
          protocol_version: 3,
          server_features: ["playback_plan_v3"],
          outcome: "terminal",
          session_id: sessionId,
          terminal: {
            reason: "transcode_start_failed",
            message: "The successor generation never produced a manifest.",
            retryable: false,
          },
        }),
        deletes,
      ),
    );

    const { result, unmount } = renderHook(
      () => usePlaybackSession("request-1", [], [], 7, 0, false, "auto"),
      { wrapper },
    );
    await waitFor(() => expect(result.current.plan).not.toBeNull());

    await act(async () => {
      expect(await result.current.reanchorSeek(918.161458)).toBe(false);
    });
    await waitFor(() => expect(result.current.errorReason).toBe("transcode_start_failed"));
    // The card is actionable even though the server said the replan itself was
    // not worth retrying.
    expect(result.current.errorRetryable).toBe(true);
    expect(result.current.plan?.session_id).toBe("session-1");

    // The player puts the controls back where the seek started.
    act(() => result.current.updatePlaybackState(32.172995, false));

    act(() => result.current.restartPlayback());
    await waitFor(() => expect(result.current.plan?.session_id).toBe("session-2"));

    expect(startBodies).toHaveLength(2);
    expect(startBodies[1]?.start_position).toBe(918.161458);
    expect(deletes).toEqual(["/api/v2/playback/session-1"]);

    unmount();
  });

  it("refuses the retry when the version changed after the seek was refused", async () => {
    const startBodies: Array<Record<string, unknown>> = [];
    const deletes: string[] = [];
    vi.stubGlobal(
      "fetch",
      startChainMock(
        startBodies,
        (sessionId) => seekEvidenceTerminal(sessionId),
        deletes,
        (sessionId) =>
          fixturePlanV3({
            session_id: sessionId,
            requested_media_file_id: 7,
            effective_media_file_id: 7,
          }),
      ),
    );

    const { result, unmount } = renderHook(
      () => usePlaybackSession("request-1", [], [], 7, 0, false, "auto"),
      { wrapper },
    );
    await waitFor(() => expect(result.current.plan).not.toBeNull());

    await act(async () => {
      expect(await result.current.reanchorSeek(918.161458)).toBe(false);
    });
    await waitFor(() =>
      expect(result.current.errorReason).toBe("seek_reanchor_evidence_unavailable"),
    );

    // The session now names a different file for the same item. The target was
    // measured on the old version, so the retry must not carry it across.
    act(() => result.current.applyCommittedSource({ effectiveMediaFileId: 99 }, []));
    act(() => result.current.restartPlayback());

    expect(startBodies).toHaveLength(1);
    expect(deletes).toEqual([]);
    expect(result.current.errorReason).toBe("seek_retry_target_unavailable");

    unmount();
  });

  it("refuses the retry when the source moved after the seek was refused", async () => {
    const startBodies: Array<Record<string, unknown>> = [];
    const deletes: string[] = [];
    vi.stubGlobal(
      "fetch",
      startChainMock(startBodies, (sessionId) => seekEvidenceTerminal(sessionId), deletes),
    );

    const { result, unmount } = renderHook(
      () => usePlaybackSession("request-1", [], [], 7, 0, false, "auto"),
      { wrapper },
    );
    await waitFor(() => expect(result.current.plan).not.toBeNull());

    await act(async () => {
      expect(await result.current.reanchorSeek(918.161458)).toBe(false);
    });
    await waitFor(() =>
      expect(result.current.errorReason).toBe("seek_reanchor_evidence_unavailable"),
    );

    // A serve-layer rotation moves the live candidate without adopting a new
    // plan. The target was measured on the outgoing source, so the retry must
    // not send it to the new one.
    act(() =>
      result.current.applyCommittedSource(
        {
          effectiveMediaFileId: 99,
          effectiveVirtualUri: "virtual://movie/x?result=9999",
        },
        [],
      ),
    );
    act(() => result.current.restartPlayback());

    expect(startBodies).toHaveLength(1);
    expect(deletes).toEqual([]);
    expect(result.current.errorReason).toBe("seek_retry_target_unavailable");
    expect(result.current.errorRetryable).toBe(false);
    expect(result.current.error).toMatch(/source changed/i);

    unmount();
  });
});

describe("usePlaybackSession server-invalidated plans", () => {
  function invalidationFetchMock(replanBodies: Array<Record<string, unknown>>, replan: unknown) {
    return vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const url = String(input);
      if (url.endsWith("/playback/start")) {
        return jsonResponse(
          {
            protocol_version: 3,
            server_features: ["playback_plan_v3"],
            outcome: "playable",
            session_id: "session-1",
            playback_plan: fixturePlanV3(),
          },
          { status: 201 },
        );
      }
      if (url.endsWith("/playback/session-1/replan")) {
        replanBodies.push(JSON.parse(String(init?.body)) as Record<string, unknown>);
        return jsonResponse(replan);
      }
      if (url.endsWith("/playback/route-events")) {
        return new Response(null, { status: 202 });
      }
      if (init?.method === "DELETE") {
        return jsonResponse({ outcome: "stopped" });
      }
      throw new Error(`Unexpected request: ${url}`);
    });
  }

  it("recovers off the invalidated plan and excludes its attempt key", async () => {
    const replanBodies: Array<Record<string, unknown>> = [];
    vi.stubGlobal(
      "fetch",
      invalidationFetchMock(replanBodies, {
        protocol_version: 3,
        server_features: ["playback_plan_v3"],
        outcome: "playable",
        session_id: "session-1",
        playback_plan: fixturePlanV3({
          plan_id: "plan:2222222222222222",
          plan_attempt_key: "v3:2222222222222222",
          delivery: "server_transcode_hls",
        }),
      }),
    );

    const { result, unmount } = renderHook(
      () => usePlaybackSession("request-1", [], [], 7, 0, false, "auto"),
      { wrapper },
    );
    await waitFor(() => expect(result.current.plan?.plan_id).toBe("plan:0123456789abcdef"));

    let outcome: boolean | undefined;
    await act(async () => {
      outcome = await result.current.invalidatePlan(
        "plan:0123456789abcdef",
        "video_copy_unsafe",
        450,
      );
    });

    // The server only pushes the command to a session that promised to handle
    // it, so the promise has to be on the wire for any of this to be reachable.
    const startCall = vi
      .mocked(fetch)
      .mock.calls.find(([url]) => String(url).endsWith("/playback/start"));
    const startBody = JSON.parse(String(startCall?.[1]?.body)) as { client_features: string[] };
    expect(startBody.client_features).toContain("plan_invalidated_v1");

    expect(outcome).toBe(true);
    expect(replanBodies).toHaveLength(1);
    expect(replanBodies[0]).toMatchObject({
      operation: "failure_recovery",
      failed_plan_id: "plan:0123456789abcdef",
      position_seconds: 450,
      // The invalidated route is excluded by key, so the replacement plan
      // cannot be the same copy route the server just disqualified.
      attempted_plan_keys: ["v3:0123456789abcdef"],
      failure: { classification: "video_copy_unsafe" },
    });
    await waitFor(() => expect(result.current.plan?.plan_id).toBe("plan:2222222222222222"));

    unmount();
  });

  // Cold-start default-audio reconciliation is not a route failure: the recipe
  // plays the wrong audio stream, not the wrong bytes. Replanning as
  // `failure_recovery` would fold the healthy route's attempt key into
  // `attempted_plan_keys` and force a worse route (or a failure) onto a session
  // that was playing fine.
  it("replans off a default-audio correction without failure semantics", async () => {
    const replanBodies: Array<Record<string, unknown>> = [];
    vi.stubGlobal(
      "fetch",
      invalidationFetchMock(replanBodies, {
        protocol_version: 3,
        server_features: ["playback_plan_v3"],
        outcome: "playable",
        session_id: "session-1",
        playback_plan: fixturePlanV3({
          plan_id: "plan:2222222222222222",
          plan_attempt_key: "v3:2222222222222222",
        }),
      }),
    );

    const { result, unmount } = renderHook(
      () => usePlaybackSession("request-1", [], [], 7, 0, false, "auto"),
      { wrapper },
    );
    await waitFor(() => expect(result.current.plan?.plan_id).toBe("plan:0123456789abcdef"));
    // The viewer is watching, then pauses: the replacement replan must carry the
    // position across the correction and leave the transport paused.
    act(() => {
      result.current.updatePlaybackState(300, true);
      result.current.updatePlaybackState(450, false);
    });

    let outcome: boolean | undefined;
    await act(async () => {
      outcome = await result.current.invalidatePlan(
        "plan:0123456789abcdef",
        PLAN_INVALIDATED_DEFAULT_AUDIO_RECONCILIATION,
        450,
      );
    });

    expect(outcome).toBe(true);
    expect(replanBodies).toHaveLength(1);
    const body = replanBodies[0]!;
    expect(body.operation).toBe("track_change");
    expect(body.position_seconds).toBe(450);
    // The reason goes back on the wire verbatim so the server can match this
    // replan against the decision it is still holding, instead of inferring the
    // pairing from the operation and the absent failure.
    expect(body.answers_plan_invalidation).toBe(PLAN_INVALIDATED_DEFAULT_AUDIO_RECONCILIATION);
    // No failure payload: the server rejects one on a track_change, and the
    // classification would indict a route that never failed.
    expect(body).not.toHaveProperty("failure");
    // Nothing failed, so the route that is playing stays eligible — the loop
    // guard resets rather than excluding the plan it is replacing.
    expect(body.attempted_plan_keys).toEqual([]);
    // The echoed selection is the withdrawn plan's own, unchanged: the client
    // chose no audio and carries none of the correction's identity. The server
    // overwrites it from the decision it persisted for this plan (§6.1.1), so
    // the client must not assert anything about the corrected index here.
    expect(body.selected_tracks).toMatchObject({
      audio: fixturePlanV3().selected_tracks.audio,
    });
    await waitFor(() => expect(result.current.plan?.plan_id).toBe("plan:2222222222222222"));
    // Pause state is untouched: the adopted plan reports the transport's own
    // paused state rather than autoplaying over the viewer's pause.
    expect(result.current.shouldAutoPlay).toBe(false);

    unmount();
  });

  // The deferred-inventory adoption: a cold virtual start commits a plan from
  // declared audio metadata, the probe reorders the inventory so the preferred
  // track lands at the same POSITIONAL index, and the verified revision then
  // arrives. Both menus fill in without a client replan; the server withdraws
  // the stale recipe and the client's replacement replan adopts the corrected
  // plan. The replacement is transport-different even though the positional
  // `selected_tracks.audio.index` is unchanged, because the executable stream
  // ordinal moved — the element must reload, or the already-rebuilt session
  // stream (which now muxes the corrected audio) is never read and playback
  // stays silent until a stop/resume.
  // The in-place adoption invariant: the deferred probe's real lists land
  // while the cold-start plan is still provisional, and a later plan adoption
  // (an output/quality refresh built before the probe persisted) must not
  // regress the menus to the stale declared list. Nothing replans for the
  // adoption, nothing reloads, and what is already playing keeps playing.
  it("keeps the real deferred inventory in place when a later provisional plan is adopted", async () => {
    const declaredAudio = [
      { index: 1, language: "eng", codec: "aac", channels: 2, layout: "stereo", default: true },
      { index: 3, language: "spa", codec: "eac3", channels: 6, layout: "5.1", default: false },
    ];
    // The probe found the preferred spa stream first in the verified order.
    const verifiedAudio = [
      { index: 3, language: "spa", codec: "eac3", channels: 6, layout: "5.1", default: true },
      { index: 1, language: "eng", codec: "aac", channels: 2, layout: "stereo", default: false },
    ];
    const declaredPlan = fixturePlanV3({
      inventory_status: "declared",
      inventory_provenance: "pending",
      tracks_pending: true,
      audio_tracks: declaredAudio,
      selected_tracks: { audio: { id: "file:7:audio:0", index: 0 } },
    });
    // A replan built before the probe persisted: provisional again, carrying
    // the stale declared list rather than the real one.
    const provisionalPlan = fixturePlanV3({
      plan_id: "plan:2222222222222222",
      plan_attempt_key: "v3:2222222222222222",
      inventory_status: "declared",
      inventory_provenance: "pending",
      tracks_pending: true,
      audio_tracks: declaredAudio,
      selected_tracks: { audio: { id: "file:7:audio:0", index: 0 } },
    });
    const verifiedSubtitle = {
      track_id: "file:7:subtitle:0",
      combined_index: 0,
      source: "embedded" as const,
      codec: "subrip",
      language: "eng",
      forced: false,
      default: false,
      hearing_impaired: false,
      delivery: "sidecar" as const,
      url: "/stream/session-1/subtitles/0.vtt?file_id=7",
    };
    const replanBodies: Array<Record<string, unknown>> = [];
    vi.stubGlobal(
      "fetch",
      vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
        const url = String(input);
        if (url.endsWith("/playback/start")) {
          return jsonResponse(
            {
              protocol_version: 3,
              server_features: ["playback_plan_v3"],
              outcome: "playable",
              session_id: "session-1",
              playback_plan: declaredPlan,
            },
            { status: 201 },
          );
        }
        if (url.endsWith("/playback/session-1/replan")) {
          replanBodies.push(JSON.parse(String(init?.body)) as Record<string, unknown>);
          return jsonResponse({
            protocol_version: 3,
            server_features: ["playback_plan_v3"],
            outcome: "playable",
            session_id: "session-1",
            playback_plan: provisionalPlan,
          });
        }
        if (url.endsWith("/playback/route-events")) {
          return new Response(null, { status: 202 });
        }
        if (init?.method === "DELETE") {
          return new Response(null, { status: 204 });
        }
        throw new Error(`Unexpected request: ${url}`);
      }),
    );

    const { result, unmount } = renderHook(
      () => usePlaybackSession("request-1", [], [], 7, 0, false, "auto"),
      { wrapper },
    );
    await waitFor(() => expect(result.current.plan?.plan_id).toBe("plan:0123456789abcdef"));
    expect(result.current.audioInventoryProvisional).toBe(true);
    expect(result.current.transportRevision).toBe(1);

    // The verified revision lands while the provisional plan is still playing:
    // both menus fill in without a client replan and without a stream reload.
    act(() =>
      result.current.applyInventoryUpdate({
        session_id: "session-1",
        inventory_revision: "inv:1",
        inventory_status: "verified",
        effective_media_file_id: 7,
        audio_tracks: verifiedAudio,
        subtitle_inventory: [verifiedSubtitle],
      }),
    );
    expect(replanBodies).toHaveLength(0);
    expect(result.current.audioInventoryProvisional).toBe(false);
    expect(result.current.planAudioTracks).toEqual(verifiedAudio);
    expect(result.current.subtitleUrls).toHaveLength(1);

    // A later provisional plan is adopted (vehicle: an ordinary track change).
    // The real lists must survive it in place; the stream does not reload.
    await act(async () => {
      result.current.switchAudioTrack(1, 450);
    });
    await waitFor(() => expect(result.current.plan?.plan_id).toBe("plan:2222222222222222"));
    expect(replanBodies).toHaveLength(1);
    expect(result.current.planAudioTracks).toEqual(verifiedAudio);
    expect(result.current.audioInventoryProvisional).toBe(false);
    expect(result.current.subtitleUrls).toHaveLength(1);
    expect(result.current.transportRevision).toBe(1);

    unmount();
  });

  // The generic path is what a genuine route failure depends on, and it must not
  // have widened to swallow every reason while the audio path was carved out.
  it("keeps failure_recovery semantics for any other invalidation reason", async () => {
    const replanBodies: Array<Record<string, unknown>> = [];
    vi.stubGlobal(
      "fetch",
      invalidationFetchMock(replanBodies, {
        protocol_version: 3,
        server_features: ["playback_plan_v3"],
        outcome: "playable",
        session_id: "session-1",
        playback_plan: fixturePlanV3({
          plan_id: "plan:3333333333333333",
          plan_attempt_key: "v3:3333333333333333",
        }),
      }),
    );

    const { result, unmount } = renderHook(
      () => usePlaybackSession("request-1", [], [], 7, 0, false, "auto"),
      { wrapper },
    );
    await waitFor(() => expect(result.current.plan?.plan_id).toBe("plan:0123456789abcdef"));

    let outcome: boolean | undefined;
    await act(async () => {
      outcome = await result.current.invalidatePlan(
        "plan:0123456789abcdef",
        "video_copy_unsafe",
        200,
      );
    });

    expect(outcome).toBe(true);
    expect(replanBodies[0]).toMatchObject({
      operation: "failure_recovery",
      failed_plan_id: "plan:0123456789abcdef",
      position_seconds: 200,
      attempted_plan_keys: ["v3:0123456789abcdef"],
      failure: { classification: "video_copy_unsafe" },
    });
    // A route failure carries its own evidence in `failure`; echoing a reason
    // here would claim the server asked for a non-failure correction it never
    // sent, and the server correlates on it.
    expect(replanBodies[0]).not.toHaveProperty("answers_plan_invalidation");

    unmount();
  });

  // An unrecognized reason is a route verdict this client cannot interpret, so
  // it recovers exactly as before rather than guessing at a non-failure path.
  it("keeps failure_recovery semantics for an unrecognized reason", async () => {
    const replanBodies: Array<Record<string, unknown>> = [];
    vi.stubGlobal(
      "fetch",
      invalidationFetchMock(replanBodies, {
        protocol_version: 3,
        server_features: ["playback_plan_v3"],
        outcome: "playable",
        session_id: "session-1",
        playback_plan: fixturePlanV3({
          plan_id: "plan:4444444444444444",
          plan_attempt_key: "v3:4444444444444444",
        }),
      }),
    );

    const { result, unmount } = renderHook(
      () => usePlaybackSession("request-1", [], [], 7, 0, false, "auto"),
      { wrapper },
    );
    await waitFor(() => expect(result.current.plan?.plan_id).toBe("plan:0123456789abcdef"));

    let outcome: boolean | undefined;
    await act(async () => {
      outcome = await result.current.invalidatePlan(
        "plan:0123456789abcdef",
        "some_reason_from_a_newer_server",
        90,
      );
    });

    expect(outcome).toBe(true);
    expect(replanBodies[0]).toMatchObject({
      operation: "failure_recovery",
      position_seconds: 90,
      attempted_plan_keys: ["v3:0123456789abcdef"],
      failure: { classification: "some_reason_from_a_newer_server" },
    });

    unmount();
  });

  // The correlation field is scoped to the reconciliation path because it is a
  // claim about a pending server decision. A quality change, a subtitle change
  // and an inventory refresh are viewer intents with no withdrawal to answer,
  // and one of them happens to share the reconciliation's `track_change`
  // operation — which is exactly why the field cannot be inferred from the
  // operation alone.
  it("sends no answered-invalidation reason on viewer-initiated replans", async () => {
    const replanBodies: Array<Record<string, unknown>> = [];
    vi.stubGlobal(
      "fetch",
      invalidationFetchMock(replanBodies, {
        protocol_version: 3,
        server_features: ["playback_plan_v3"],
        outcome: "playable",
        session_id: "session-1",
        playback_plan: fixturePlanV3(),
      }),
    );

    const { result, unmount } = renderHook(
      () => usePlaybackSession("request-1", [], [], 7, 0, false, "original"),
      { wrapper },
    );
    await waitFor(() => expect(result.current.plan?.plan_id).toBe("plan:0123456789abcdef"));

    await act(async () => {
      result.current.changeQuality("720p", 120);
    });
    await waitFor(() => expect(replanBodies).toHaveLength(1));

    await act(async () => {
      result.current.changeSubtitleTrack(0, 200);
    });
    await waitFor(() => expect(replanBodies).toHaveLength(2));

    await act(async () => {
      await result.current.refreshSubtitles(300);
    });
    await waitFor(() => expect(replanBodies).toHaveLength(3));

    expect(replanBodies.map((body) => body.operation)).toEqual([
      "quality_change",
      "track_change",
      "track_change",
    ]);
    for (const body of replanBodies) {
      expect(body).not.toHaveProperty("answers_plan_invalidation");
    }

    unmount();
  });

  // The server decides whether to send the reconciliation withdrawal by reading
  // the advertised features, so both the capability and the promise it belongs
  // to have to be on every request that can carry one — start and replan alike,
  // because a replan replaces the negotiated list.
  it("advertises the reconciliation capability on start and replan", async () => {
    const replanBodies: Array<Record<string, unknown>> = [];
    vi.stubGlobal(
      "fetch",
      invalidationFetchMock(replanBodies, {
        protocol_version: 3,
        server_features: ["playback_plan_v3"],
        outcome: "playable",
        session_id: "session-1",
        playback_plan: fixturePlanV3({ plan_id: "plan:2222222222222222" }),
      }),
    );

    const { result, unmount } = renderHook(
      () => usePlaybackSession("request-1", [], [], 7, 0, false, "auto"),
      { wrapper },
    );
    await waitFor(() => expect(result.current.plan?.plan_id).toBe("plan:0123456789abcdef"));

    await act(async () => {
      await result.current.invalidatePlan(
        "plan:0123456789abcdef",
        PLAN_INVALIDATED_DEFAULT_AUDIO_RECONCILIATION,
        450,
      );
    });
    expect(replanBodies).toHaveLength(1);

    const startCall = vi
      .mocked(fetch)
      .mock.calls.find(([url]) => String(url).endsWith("/playback/start"));
    const startBody = JSON.parse(String(startCall?.[1]?.body)) as { client_features: string[] };
    for (const features of [startBody.client_features, replanBodies[0]!.client_features]) {
      expect(features).toContain("default_audio_reconcile_response_v1");
      // Genuine route-failure invalidations still depend on the older token.
      expect(features).toContain("plan_invalidated_v1");
    }

    unmount();
  });

  it("does nothing for a plan the session already moved past", async () => {
    const replanBodies: Array<Record<string, unknown>> = [];
    vi.stubGlobal("fetch", invalidationFetchMock(replanBodies, {}));

    const { result, unmount } = renderHook(
      () => usePlaybackSession("request-1", [], [], 7, 0, false, "auto"),
      { wrapper },
    );
    await waitFor(() => expect(result.current.plan?.plan_id).toBe("plan:0123456789abcdef"));

    let outcome: boolean | undefined;
    await act(async () => {
      outcome = await result.current.invalidatePlan("plan:superseded", "video_copy_unsafe", 12);
    });

    // Reported as handled: the invalidated route is already gone, and replanning
    // would evict a plan the server never complained about.
    expect(outcome).toBe(true);
    expect(replanBodies).toHaveLength(0);

    unmount();
  });

  function deferred<T>() {
    let resolve!: (value: T) => void;
    const promise = new Promise<T>((settle) => {
      resolve = settle;
    });
    return { promise, resolve };
  }

  /**
   * A start and a replan whose response is held open, so a test can act while
   * the client has a decision in flight — the state the server is always in
   * when it pushes an invalidation: it commits the replacement plan and starts
   * the copy-safety scan behind it before the response is on the wire.
   */
  function gatedReplanFetchMock(
    replanBodies: Array<Record<string, unknown>>,
    replans: unknown[],
    gate: Promise<void>,
  ) {
    return vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const url = String(input);
      if (url.endsWith("/playback/start")) {
        return jsonResponse(
          {
            protocol_version: 3,
            server_features: ["playback_plan_v3"],
            outcome: "playable",
            session_id: "session-1",
            playback_plan: fixturePlanV3(),
          },
          { status: 201 },
        );
      }
      if (url.endsWith("/playback/session-1/replan")) {
        replanBodies.push(JSON.parse(String(init?.body)) as Record<string, unknown>);
        if (replanBodies.length === 1) await gate;
        return jsonResponse(replans.shift());
      }
      if (url.endsWith("/playback/route-events")) {
        return new Response(null, { status: 202 });
      }
      if (init?.method === "DELETE") {
        return jsonResponse({ outcome: "stopped" });
      }
      throw new Error(`Unexpected request: ${url}`);
    });
  }

  function playableDecision(plan: ReturnType<typeof fixturePlanV3>) {
    return {
      protocol_version: 3,
      server_features: ["playback_plan_v3"],
      outcome: "playable",
      session_id: "session-1",
      playback_plan: plan,
    };
  }

  // The server commits the replacement plan and starts the scan behind it
  // before the client can read the response, so the invalidation can name a
  // plan this client has not adopted yet. Deciding against the plan on screen
  // would complete the command as a no-op and then let the pending response
  // install the very route the server withdrew.
  it("waits out an in-flight replan and recovers off the plan it adopts", async () => {
    const replanBodies: Array<Record<string, unknown>> = [];
    const gate = deferred<void>();
    vi.stubGlobal(
      "fetch",
      gatedReplanFetchMock(
        replanBodies,
        [
          playableDecision(
            fixturePlanV3({
              plan_id: "plan:2222222222222222",
              plan_attempt_key: "v3:2222222222222222",
            }),
          ),
          playableDecision(
            fixturePlanV3({
              plan_id: "plan:3333333333333333",
              plan_attempt_key: "v3:3333333333333333",
              delivery: "server_transcode_hls",
            }),
          ),
        ],
        gate.promise,
      ),
    );

    const { result, unmount } = renderHook(
      () => usePlaybackSession("request-1", [], [], 7, 0, false, "auto"),
      { wrapper },
    );
    await waitFor(() => expect(result.current.plan?.plan_id).toBe("plan:0123456789abcdef"));

    act(() => {
      result.current.changeQuality("720p", 100);
    });
    await waitFor(() => expect(replanBodies).toHaveLength(1));

    let invalidation: Promise<boolean> | undefined;
    act(() => {
      invalidation = result.current.invalidatePlan(
        "plan:2222222222222222",
        "video_copy_unsafe",
        100,
      );
    });
    // Nothing may be decided yet: the plan the command names is still in the
    // response the client has not read.
    expect(replanBodies).toHaveLength(1);

    let outcome: boolean | undefined;
    await act(async () => {
      gate.resolve();
      outcome = await invalidation;
    });

    expect(outcome).toBe(true);
    expect(replanBodies).toHaveLength(2);
    expect(replanBodies[1]).toMatchObject({
      operation: "failure_recovery",
      failed_plan_id: "plan:2222222222222222",
      // The plan that was invalidated mid-adoption is the one excluded, not the
      // one that was on screen when the command arrived.
      attempted_plan_keys: ["v3:2222222222222222"],
      failure: { classification: "video_copy_unsafe" },
    });
    await waitFor(() => expect(result.current.plan?.plan_id).toBe("plan:3333333333333333"));

    unmount();
  });

  // The mirror image: the client really did move past the invalidated plan
  // while the command was in flight. Waiting must not turn that into a replan —
  // it would evict a route the server never complained about.
  it("stays a no-op for a plan the in-flight replan replaced", async () => {
    const replanBodies: Array<Record<string, unknown>> = [];
    const gate = deferred<void>();
    vi.stubGlobal(
      "fetch",
      gatedReplanFetchMock(
        replanBodies,
        [
          playableDecision(
            fixturePlanV3({
              plan_id: "plan:2222222222222222",
              plan_attempt_key: "v3:2222222222222222",
            }),
          ),
        ],
        gate.promise,
      ),
    );

    const { result, unmount } = renderHook(
      () => usePlaybackSession("request-1", [], [], 7, 0, false, "auto"),
      { wrapper },
    );
    await waitFor(() => expect(result.current.plan?.plan_id).toBe("plan:0123456789abcdef"));

    act(() => {
      result.current.changeQuality("720p", 100);
    });
    await waitFor(() => expect(replanBodies).toHaveLength(1));

    let invalidation: Promise<boolean> | undefined;
    act(() => {
      invalidation = result.current.invalidatePlan(
        "plan:0123456789abcdef",
        "video_copy_unsafe",
        100,
      );
    });

    let outcome: boolean | undefined;
    await act(async () => {
      gate.resolve();
      outcome = await invalidation;
    });

    // Reported as handled, with no second replan: the invalidated route is gone.
    expect(outcome).toBe(true);
    expect(replanBodies).toHaveLength(1);
    expect(result.current.plan?.plan_id).toBe("plan:2222222222222222");

    unmount();
  });
});

describe("usePlaybackSession mid-stream reconnect", () => {
  type Body = Record<string, unknown>;

  function playable(sessionId: string, plan = fixturePlanV3({ session_id: sessionId })) {
    return {
      protocol_version: 3,
      server_features: ["playback_plan_v3"],
      outcome: "playable",
      session_id: sessionId,
      playback_plan: plan,
    };
  }

  /**
   * Serves the first start, then hands every replan (and any later start) to
   * the test. A reply that throws stands in for a server that cannot be
   * reached: `fetch` rejects with a TypeError.
   */
  function reconnectHarness(options: {
    replan: () => Response | Promise<Response>;
    restart?: (body: Body) => Response | Promise<Response>;
    initialPlan?: ReturnType<typeof fixturePlanV3>;
  }) {
    const startBodies: Body[] = [];
    const replanBodies: Body[] = [];
    const stopped: string[] = [];
    vi.stubGlobal(
      "fetch",
      vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
        const url = String(input);
        if (url.endsWith("/playback/start")) {
          const body = JSON.parse(String(init?.body)) as Body;
          startBodies.push(body);
          if (startBodies.length > 1 && options.restart) return options.restart(body);
          return jsonResponse(playable("session-1", options.initialPlan), { status: 201 });
        }
        if (url.endsWith("/replan")) {
          replanBodies.push(JSON.parse(String(init?.body)) as Body);
          return options.replan();
        }
        if (url.endsWith("/playback/route-events")) return new Response(null, { status: 202 });
        if (init?.method === "DELETE") {
          stopped.push(url);
          return jsonResponse({ outcome: "stopped" });
        }
        throw new Error(`Unexpected request: ${url}`);
      }),
    );
    return { startBodies, replanBodies, stopped };
  }

  const unreachable = (): Response => {
    throw new TypeError("Failed to fetch");
  };

  async function startPlaying() {
    const rendered = renderHook(
      () => usePlaybackSession("request-1", [], [], 7, 0, false, "auto"),
      { wrapper },
    );
    await waitFor(() => expect(rendered.result.current.planRevision).toBe(1));
    // The stream played: a network failure from here on is a lost connection.
    act(() => rendered.result.current.updatePlaybackState(100, true));
    // RTL's waitFor polls on real timers; from here the test drives time.
    vi.useFakeTimers({ toFake: ["setTimeout", "clearTimeout", "Date"] });
    return rendered;
  }

  async function advance(ms: number) {
    await act(async () => {
      await vi.advanceTimersByTimeAsync(ms);
    });
  }

  afterEach(() => {
    vi.useRealTimers();
  });

  it("waits for the server and resumes the same route at the saved position", async () => {
    let serverUp = false;
    const harness = reconnectHarness({
      replan: () =>
        serverUp
          ? jsonResponse(
              playable(
                "session-1",
                fixturePlanV3({
                  plan_id: "plan:1111111111111111",
                  timeline: { ...fixturePlanV3().timeline, player_start_seconds: 120 },
                }),
              ),
            )
          : unreachable(),
    });
    const { result, unmount } = await startPlaying();

    act(() => result.current.recoverConnection(120, true));
    expect(result.current.connectionStatus).toBe("reconnecting");
    // The player pauses while the server is away; the adopted plan must not
    // inherit that pause.
    act(() => result.current.updatePlaybackState(120, false));

    await advance(RECONNECT_BASE_DELAY_MS);
    expect(harness.replanBodies).toHaveLength(1);
    expect(result.current.connectionStatus).toBe("reconnecting");
    expect(result.current.error).toBeNull();
    expect(result.current.planRevision).toBe(1);

    serverUp = true;
    await advance(reconnectDelayMs(1));
    expect(harness.replanBodies).toHaveLength(2);
    expect(result.current.connectionStatus).toBe("connected");
    expect(result.current.planRevision).toBe(2);
    expect(result.current.plan?.plan_id).toBe("plan:1111111111111111");
    expect(result.current.initialPosition).toBe(120);
    expect(result.current.shouldAutoPlay).toBe(true);
    expect(result.current.sessionId).toBe("session-1");

    // The connection failed, not the route: the request keeps it eligible.
    const body = harness.replanBodies[1];
    expect(body?.operation).toBe("track_change");
    expect(body?.position_seconds).toBe(120);
    expect(body?.attempted_plan_keys).toEqual([]);
    expect(body?.failure).toBeUndefined();
    expect(harness.startBodies).toHaveLength(1);
    expect(harness.stopped).toEqual([]);

    // Nothing else is scheduled once playback is back.
    await advance(RECONNECT_MAX_DELAY_MS * 2);
    expect(harness.replanBodies).toHaveLength(2);

    unmount();
  });

  it("reopens a progressive remux on the same route and keeps the routes that failed", async () => {
    const enginePlan = fixturePlanV3({
      delivery: "original_http",
      plan_attempt_key: "v3:engine000000000",
    });
    const remuxPlan = fixturePlanV3({
      plan_id: "plan:2222222222222222",
      delivery: "server_remux_progressive",
      plan_attempt_key: "v3:remux0000000000",
      stream: { ...fixturePlanV3().stream, url: "/stream/session-1/remux?seek=100" },
    });
    const harness = reconnectHarness({
      initialPlan: enginePlan,
      // Recovery moves to the remux; the server answers a reanchor with the
      // same plan, reopened at the position.
      replan: () => jsonResponse(playable("session-1", remuxPlan)),
    });
    const { result, unmount } = await startPlaying();

    act(() =>
      result.current.recoverFromFailure({ classification: "browser_engine_startup_timeout" }, 100),
    );
    await advance(0);
    expect(result.current.plan?.delivery).toBe("server_remux_progressive");

    act(() => result.current.recoverConnection(120, true));
    await advance(RECONNECT_BASE_DELAY_MS);

    // A no-op track_change would replan the route and could return the
    // engine plan that already failed.
    expect(harness.replanBodies[1]?.operation).toBe("seek_reanchor");
    expect(harness.replanBodies[1]?.position_seconds).toBe(120);
    expect(result.current.connectionStatus).toBe("connected");
    expect(result.current.plan?.plan_id).toBe(remuxPlan.plan_id);

    // The reconnect kept the attempt's history: a later recovery still
    // excludes the engine plan.
    act(() => result.current.recoverFromFailure({ classification: "decoder_error" }, 125));
    await advance(0);
    expect(harness.replanBodies[2]?.operation).toBe("failure_recovery");
    expect(harness.replanBodies[2]?.attempted_plan_keys).toEqual([
      "v3:engine000000000",
      "v3:remux0000000000",
    ]);

    unmount();
  });

  describe("a progressive remux that drops again after its reopen", () => {
    // Playback started at 0. The reconnect reopens the remux on the keyframe
    // at 2.002 before the drop at 2.8.
    const remuxPlan = fixturePlanV3({
      plan_id: "plan:3333333333333333",
      delivery: "server_remux_progressive",
      plan_attempt_key: "v3:remux1111111111",
      timeline: { ...fixturePlanV3().timeline, stream_origin_seconds: 0, player_start_seconds: 0 },
    });
    const reopenedPlan = fixturePlanV3({
      plan_id: "plan:5555555555555555",
      delivery: "server_remux_progressive",
      plan_attempt_key: "v3:remux1111111111",
      stream: { ...fixturePlanV3().stream, url: "/stream/session-1/remux?seek=2.8" },
      timeline: {
        ...fixturePlanV3().timeline,
        stream_origin_seconds: 2.002,
        player_start_seconds: 0.798,
      },
    });
    const hlsPlan = fixturePlanV3({
      plan_id: "plan:4444444444444444",
      delivery: "server_remux_hls",
      plan_attempt_key: "v3:hls00000000000",
    });

    async function dropAndReopen(
      secondDropAt: number,
      {
        recovery = () => jsonResponse(playable("session-1", hlsPlan)),
        afterRecovery = () => jsonResponse(playable("session-1", reopenedPlan)),
        restart,
        playing = true,
        played = true,
        beforeDrop,
      }: {
        recovery?: () => Response;
        afterRecovery?: () => Response;
        restart?: () => Response;
        playing?: boolean;
        /** False: the streams showed frames but never played. */
        played?: boolean;
        beforeDrop?: (session: UsePlaybackSessionResult) => void;
      } = {},
    ) {
      const harness = reconnectHarness({
        initialPlan: remuxPlan,
        // A reanchor reopens the remux until a recovery excludes it. That
        // recovery gets `recovery`, and replans after it `afterRecovery`.
        replan: () => {
          const bodies = harness.replanBodies;
          const recoveryAt = bodies.findIndex((body) => body.operation === "failure_recovery");
          if (recoveryAt < 0) return jsonResponse(playable("session-1", reopenedPlan));
          return recoveryAt === bodies.length - 1 ? recovery() : afterRecovery();
        },
        restart,
      });
      const rendered = await startPlaying(played);
      act(() => rendered.result.current.recoverConnection(2.8, played));
      await advance(RECONNECT_BASE_DELAY_MS);
      expect(harness.replanBodies[0]?.operation).toBe("seek_reanchor");
      expect(rendered.result.current.connectionStatus).toBe("connected");

      // The reopened stream plays, and the element is reported paused before
      // the drop: by Chromium, or by the viewer when `playing` is false.
      act(() => {
        rendered.result.current.reportFirstFrame();
        rendered.result.current.updatePlaybackState(2.8, played);
        beforeDrop?.(rendered.result.current);
        rendered.result.current.updatePlaybackState(secondDropAt, false);
      });
      act(() => rendered.result.current.recoverConnection(secondDropAt, playing));
      act(() => rendered.result.current.updatePlaybackState(secondDropAt, false));
      await advance(reconnectDelayMs(1));
      return { harness, ...rendered };
    }

    it("reports the route failed when it drops at the same point", async () => {
      const { harness, result, unmount } = await dropAndReopen(2.8);

      const body = harness.replanBodies[1];
      expect(body?.operation).toBe("failure_recovery");
      expect(body?.position_seconds).toBe(2.8);
      expect(body?.failure).toMatchObject({ classification: FAILURE_PROGRESSIVE_DROP_REPEATED });
      expect(body?.attempted_plan_keys).toEqual(["v3:remux1111111111"]);
      expect(result.current.connectionStatus).toBe("connected");
      expect(result.current.plan?.delivery).toBe("server_remux_hls");
      expect(result.current.shouldAutoPlay).toBe(true);

      unmount();
    });

    it("reopens it again when it played on past the previous drop", async () => {
      const { harness, result, unmount } = await dropAndReopen(9);

      expect(harness.replanBodies[1]?.operation).toBe("seek_reanchor");
      expect(harness.replanBodies[1]?.failure).toBeUndefined();
      expect(result.current.plan?.delivery).toBe("server_remux_progressive");

      unmount();
    });
  });

  it("starts a new session at the saved position when the old one did not survive a restart", async () => {
    const harness = reconnectHarness({
      replan: () =>
        jsonResponse(
          { error: "playback_session_not_found", message: "Playback session not found" },
          { status: 404 },
        ),
      restart: () => jsonResponse(playable("session-2"), { status: 201 }),
    });
    const { result, unmount } = await startPlaying();

    act(() => result.current.recoverConnection(240, false));
    await advance(RECONNECT_BASE_DELAY_MS);

    expect(harness.replanBodies).toHaveLength(1);
    expect(harness.startBodies).toHaveLength(2);
    const restart = harness.startBodies[1];
    expect(restart?.start_position).toBe(240);
    expect(restart?.file_id).toBe(7);
    expect(restart?.audio_track_index).toBe(0);
    expect(restart?.playback_attempt_id).not.toBe(harness.startBodies[0]?.playback_attempt_id);
    expect(result.current.sessionId).toBe("session-2");
    expect(result.current.connectionStatus).toBe("connected");
    // The viewer had paused before the drop, so playback stays paused.
    expect(result.current.shouldAutoPlay).toBe(false);
    expect(harness.stopped).toEqual(["/api/v2/playback/session-1"]);

    unmount();
  });

  // A progress report can find the session gone after the hook adopted another
  // one, or while a version switch that retired it is still starting. Neither
  // may start a reconnect of its own.
  it("ignores a lost session reported for a session already replaced", async () => {
    const harness = reconnectHarness({
      replan: () =>
        jsonResponse(
          { error: "not_found", message: "Playback session not found" },
          { status: 404 },
        ),
    });
    const { result, unmount } = await startPlaying();

    act(() => {
      expect(result.current.recoverConnection(240, false, "replaced-session")).toBe(false);
    });
    await advance(RECONNECT_BASE_DELAY_MS);

    expect(harness.replanBodies).toHaveLength(0);
    expect(harness.startBodies).toHaveLength(1);
    expect(result.current.connectionStatus).toBe("connected");

    unmount();
  });

  it("leaves a lost session to the replan already in flight for it", async () => {
    let answerReplan: (response: Response) => void = () => {};
    const harness = reconnectHarness({
      replan: () =>
        new Promise<Response>((resolve) => {
          answerReplan = resolve;
        }),
    });
    const { result, unmount } = await startPlaying();

    act(() => {
      result.current.changeQuality("720p", 100);
    });
    act(() => {
      expect(result.current.recoverConnection(240, false, result.current.sessionId ?? "")).toBe(
        false,
      );
    });
    await advance(RECONNECT_BASE_DELAY_MS * 4);

    expect(harness.replanBodies).toHaveLength(1);
    expect(harness.startBodies).toHaveLength(1);
    expect(result.current.connectionStatus).toBe("connected");

    answerReplan(
      jsonResponse({ error: "not_found", message: "Playback session not found" }, { status: 404 }),
    );
    unmount();
  });

  it("ends instead of starting a new session when an administrator ended the session", async () => {
    const harness = reconnectHarness({
      replan: () =>
        jsonResponse(
          {
            type: "https://siloserver.org/docs/api/v2/problems/playback_session_ended",
            title: "Playback session ended",
            status: 410,
            detail: "An administrator ended this playback session",
          },
          { status: 410 },
        ),
      restart: () => jsonResponse(playable("session-2"), { status: 201 }),
    });
    const { result, unmount } = await startPlaying();

    act(() => result.current.recoverConnection(240, true));
    await advance(RECONNECT_BASE_DELAY_MS);

    expect(harness.replanBodies).toHaveLength(1);
    expect(harness.startBodies).toHaveLength(1);
    expect(result.current.connectionStatus).toBe("ended");
    expect(result.current.sessionId).toBe("session-1");

    // Nothing retries an ended session.
    await advance(RECONNECT_MAX_DELAY_MS * 2);
    expect(harness.replanBodies).toHaveLength(1);
    expect(harness.startBodies).toHaveLength(1);

    unmount();
  });

  it("starts a new session when the server's installation changed", async () => {
    let restarts = 0;
    const harness = reconnectHarness({
      // A replan always carries the old session's installation, so the
      // server refuses it every time.
      replan: () =>
        jsonResponse(
          { error: "installation_changed", message: "Playback installation changed" },
          { status: 409 },
        ),
      // The first start still used cached capabilities; the start helper
      // drops them on this refusal, so the next start succeeds.
      restart: () => {
        restarts += 1;
        return restarts === 1
          ? jsonResponse(
              { error: "installation_changed", message: "Playback installation changed" },
              { status: 409 },
            )
          : jsonResponse(playable("session-2"), { status: 201 });
      },
    });
    const { result, unmount } = await startPlaying();

    act(() => result.current.recoverConnection(150, true));
    await advance(RECONNECT_BASE_DELAY_MS);
    expect(harness.replanBodies).toHaveLength(1);
    expect(harness.startBodies).toHaveLength(2);
    expect(result.current.connectionStatus).toBe("reconnecting");

    await advance(reconnectDelayMs(1));
    expect(harness.startBodies).toHaveLength(3);
    expect(harness.startBodies[2]?.start_position).toBe(150);
    expect(result.current.sessionId).toBe("session-2");
    expect(result.current.connectionStatus).toBe("connected");

    unmount();
  });

  it("restarts with the subtitle the viewer had on", async () => {
    const harness = reconnectHarness({
      initialPlan: fixturePlanV3({
        selected_tracks: {
          audio: { id: "file:7:audio:1", index: 1 },
          subtitle: { id: "file:7:subtitle:0", index: 0 },
        },
        subtitle: { mode: "render", inventory: [fixtureSubtitleInventoryItemV3()] },
      }),
      replan: () => jsonResponse({ error: "playback_session_not_found" }, { status: 404 }),
      restart: () => jsonResponse(playable("session-2"), { status: 201 }),
    });
    const { result, unmount } = await startPlaying();

    act(() => result.current.recoverConnection(90, true));
    await advance(RECONNECT_BASE_DELAY_MS);

    expect(result.current.sessionId).toBe("session-2");
    expect(harness.startBodies[1]?.subtitle_track_index).toBe(0);
    expect(harness.startBodies[1]?.audio_track_index).toBe(1);

    unmount();
  });

  it("backs off, gives up with a retry, and recovers when the viewer tries again", async () => {
    let serverUp = false;
    const harness = reconnectHarness({
      replan: () => (serverUp ? jsonResponse(playable("session-1")) : unreachable()),
    });
    const { result, unmount } = await startPlaying();

    act(() => result.current.recoverConnection(300, true));
    // Reporting again while a cycle runs does not start a second one.
    act(() => result.current.recoverConnection(310, true));

    let elapsed = 0;
    for (let attempt = 0; attempt < RECONNECT_MAX_ATTEMPTS; attempt += 1) {
      await advance(reconnectDelayMs(attempt) - 1);
      expect(harness.replanBodies).toHaveLength(attempt);
      await advance(1);
      expect(harness.replanBodies).toHaveLength(attempt + 1);
      elapsed += reconnectDelayMs(attempt);
    }
    expect(elapsed).toBeLessThanOrEqual(150_000);
    expect(harness.replanBodies.every((body) => body.position_seconds === 300)).toBe(true);

    expect(result.current.connectionStatus).toBe("lost");
    expect(result.current.connectionErrorTitle).toBe("Connection lost");
    expect(result.current.connectionError).toContain("try again");
    expect(result.current.connectionError).not.toContain("start playback");
    // The stream that played is kept so the viewer can retry from it.
    expect(result.current.plan).not.toBeNull();
    expect(result.current.error).toBeNull();

    await advance(RECONNECT_MAX_DELAY_MS * 4);
    expect(harness.replanBodies).toHaveLength(RECONNECT_MAX_ATTEMPTS);

    serverUp = true;
    act(() => result.current.retryConnection());
    expect(result.current.connectionStatus).toBe("reconnecting");
    await advance(0);
    expect(harness.replanBodies).toHaveLength(RECONNECT_MAX_ATTEMPTS + 1);
    expect(harness.replanBodies.at(-1)?.position_seconds).toBe(300);
    expect(result.current.connectionStatus).toBe("connected");
    expect(result.current.planRevision).toBe(2);

    unmount();
  });

  it("reconnects when recovering a broken stream cannot reach the server", async () => {
    let serverUp = false;
    const harness = reconnectHarness({
      replan: () => (serverUp ? jsonResponse(playable("session-1")) : unreachable()),
    });
    const { result, unmount } = await startPlaying();

    act(() => result.current.recoverFromFailure({ classification: "decoder_error" }, 75));
    await advance(0);
    expect(harness.replanBodies[0]?.operation).toBe("failure_recovery");
    expect(result.current.connectionStatus).toBe("reconnecting");
    expect(result.current.error).toBeNull();

    // Transport failures while reconnecting do not start route recovery.
    act(() => result.current.recoverFromFailure({ classification: "decoder_error" }, 75));
    await advance(0);
    expect(harness.replanBodies).toHaveLength(1);

    serverUp = true;
    await advance(RECONNECT_BASE_DELAY_MS);
    expect(harness.replanBodies[1]?.operation).toBe("track_change");
    expect(harness.replanBodies[1]?.position_seconds).toBe(75);
    expect(result.current.connectionStatus).toBe("connected");

    unmount();
  });
});

async function startSession() {
  const hook = renderHook(() => usePlaybackSession("request-1", [], [], 7, 0, false, "auto"), {
    wrapper,
  });
  await waitFor(() => expect(hook.result.current.planRevision).toBe(1));
  return hook;
}

/** Records every request body, optionally holding the first replan until release. */
function recordingServer({ holdFirstReplan = false, holdSecondStart = false } = {}) {
  const plan = fixturePlanV3({ session_id: "session-1" });
  const decision = (planId: string) =>
    jsonResponse({
      protocol_version: 3,
      server_features: ["playback_plan_v3", "buffering_quality_v1"],
      outcome: "playable",
      session_id: "session-1",
      playback_plan: { ...plan, plan_id: planId, plan_attempt_key: `v3:${planId}` },
    });
  let release: (() => void) | undefined;
  const held = new Promise<Response>((resolve) => {
    release = () => resolve(decision("plan:held0001"));
  });
  let releaseStart: ((refused?: boolean) => void) | undefined;
  const heldStart = new Promise<Response>((resolve) => {
    releaseStart = (refused) =>
      resolve(
        refused
          ? jsonResponse({
              protocol_version: 3,
              server_features: ["playback_plan_v3", "buffering_quality_v1"],
              outcome: "adaptation_unavailable",
              session_id: "session-1",
            })
          : decision("plan:start0002"),
      );
  });
  const fetchMock = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
    const url = String(input);
    if (url.endsWith("/playback/start")) {
      const count = fetchMock.mock.calls.filter(([u]) =>
        String(u).endsWith("/playback/start"),
      ).length;
      return holdSecondStart && count === 2 ? heldStart : decision(plan.plan_id);
    }
    if (url.endsWith("/replan")) {
      const count = fetchMock.mock.calls.filter(([u]) => String(u).endsWith("/replan")).length;
      return holdFirstReplan && count === 1 ? held : decision(`plan:next000${count}`);
    }
    if (url.endsWith("/playback/route-events")) return new Response(null, { status: 202 });
    if (init?.method === "DELETE") return jsonResponse({ outcome: "stopped" });
    throw new Error(`Unexpected request: ${url}`);
  });
  vi.stubGlobal("fetch", fetchMock);
  const bodiesTo = (suffix: string) =>
    fetchMock.mock.calls
      .filter(([url]) => String(url).endsWith(suffix))
      .map(([, init]) => JSON.parse(String(init?.body)) as Record<string, unknown>);
  return {
    bodiesTo,
    release: () => release?.(),
    releaseStart: (refused?: boolean) => releaseStart?.(refused),
  };
}

const lowering = {
  operation: "quality_change",
  quality_preference: "auto",
  bandwidth_estimate_kbps: 44100,
  bandwidth_estimate_source: "observed_rebuffer",
} as const;
const restore = {
  operation: "quality_change",
  quality_preference: "auto",
  learned_limit: "clear",
} as const;

it("refuses a lowering while another replan is in flight, and sends a Restore after it", async () => {
  const server = recordingServer({ holdFirstReplan: true });
  const { result, unmount } = await startSession();
  act(() => result.current.changeSubtitleTrack(null, 120));
  await waitFor(() => expect(server.bodiesTo("/replan")).toHaveLength(1));

  // The lowering is not queued: the controller hears it was never sent.
  const lowered = vi.fn();
  act(() => result.current.changeQuality("auto", 121, lowering, lowered));
  expect(lowered).toHaveBeenCalledWith(undefined, false);

  const restored = vi.fn();
  act(() => result.current.changeQuality("auto", 122, restore, restored));
  await act(async () => server.release());
  await waitFor(() => expect(server.bodiesTo("/replan")).toHaveLength(2));
  expect(server.bodiesTo("/replan")[1]).toMatchObject({
    operation: "quality_change",
    learned_limit: "clear",
  });
  expect(server.bodiesTo("/replan")[1]).not.toHaveProperty("bandwidth_estimate_kbps");
  await waitFor(() => expect(restored).toHaveBeenCalledWith(3));
  unmount();
});

// S3: Auto under any budget may swap in a lower-bitrate sibling version, so a
// file the viewer chose, or a Watch Party's, starts with alternates refused.
it.each([
  {
    name: "a version picked before Play",
    party: false,
    picked: true,
    switchTo: null,
    sent: [false],
  },
  { name: "a version switch", party: false, picked: false, switchTo: 99, sent: [undefined, false] },
])("pins the file of $name", async ({ party, picked, switchTo, sent }) => {
  const server = recordingServer();
  const { result, unmount } = renderHook(
    () =>
      usePlaybackSession(
        "request-1",
        [],
        [],
        7,
        0,
        false,
        "auto",
        undefined,
        undefined,
        undefined,
        undefined,
        undefined,
        !party,
        "always",
        picked,
      ),
    { wrapper },
  );
  await waitFor(() => expect(result.current.planRevision).toBe(1));
  if (switchTo !== null) act(() => result.current.switchVersion(switchTo, 120));
  await waitFor(() => expect(server.bodiesTo("/playback/start")).toHaveLength(sent.length));
  expect(server.bodiesTo("/playback/start").map((body) => body.allow_alternate_versions)).toEqual(
    sent,
  );
  unmount();
});

describe("usePlaybackSession announced subtitle tracks", () => {
  const stored = (index: number, id: number, language: string) =>
    fixtureSubtitleInventoryItemV3({
      track_id: `file:7:subtitle:${index}`,
      combined_index: index,
      source: "downloaded",
      language,
      label: language,
      stored_subtitle_id: id,
      url: `/stream/session-1/subtitles/${index}.vtt?file_id=7&downloaded_subtitle_id=${id}`,
    });

  // The plan lists stored subtitles 1 (en) and 2 (es) at ordinals 0 and 1.
  // When a stored subtitle is deleted the server's later ordinals shift down,
  // so an announced track can land on an ordinal this plan gives another
  // stored subtitle. Only an append or a re-announcement of the same stored
  // subtitle may be folded in; anything else means the plan is stale.
  it.each([
    { name: "appends a new track", track: stored(2, 3, "fr"), folds: true },
    { name: "replaces a re-announced track", track: stored(1, 2, "es"), folds: true },
    {
      name: "refetches when a different stored track holds the ordinal",
      track: stored(1, 3, "fr"),
      folds: false,
    },
    {
      name: "refetches when the announced track would leave a gap",
      track: stored(3, 3, "fr"),
      folds: false,
    },
  ])("$name", async ({ track, folds }) => {
    const initial = [stored(0, 1, "en"), stored(1, 2, "es")];
    const selected = { id: "file:7:subtitle:1", index: 1 };
    const replanBodies: Array<Record<string, unknown>> = [];
    vi.stubGlobal(
      "fetch",
      sessionFetch(
        (init) => {
          replanBodies.push(JSON.parse(String(init?.body)) as Record<string, unknown>);
          return new Promise<Response>(() => {});
        },
        fixturePlanV3({
          subtitle: { mode: "render", inventory: initial },
          selected_tracks: { ...fixturePlanV3().selected_tracks, subtitle: selected },
        }),
      ),
    );
    const { result, unmount } = renderSession();
    await waitFor(() => expect(result.current.plan).not.toBeNull());

    act(() => result.current.applySubtitleTrack(track));

    const inventory = result.current.plan?.subtitle.inventory ?? [];
    if (folds) {
      expect(inventory.find((item) => item.combined_index === track.combined_index)).toEqual(track);
      expect(replanBodies).toEqual([]);
    } else {
      expect(inventory).toEqual(initial);
      await waitFor(() => expect(replanBodies).toHaveLength(1));
      // The refetch carries the viewer's subtitle over; the server keeps it
      // on the same stored subtitle.
      expect(replanBodies[0]).toMatchObject({
        operation: "track_change",
        selected_tracks: { subtitle: selected },
      });
    }
    unmount();
  });

  // A conflicting announcement refetches the plan, and the viewer picks from
  // the menu before it lands. The menu still lists en (stored 1) at 0 and es
  // (stored 2) at 1; the refetch shows en deleted, es at 0 and fr (stored 3)
  // at 1. A finished translation is picked at its server ordinal instead, and
  // names its stored subtitle.
  it.each([
    {
      name: "moves a menu pick made during a refetch to its ordinal",
      storedId: undefined,
      want: 0,
    },
    { name: "keeps a pick that names its stored subtitle", storedId: 3, want: 1 },
  ])("$name", async ({ storedId, want }) => {
    const initial = [stored(0, 1, "en"), stored(1, 2, "es")];
    const refreshed = fixturePlanV3({
      plan_id: "plan:refreshedinv0002",
      plan_attempt_key: "v3:refreshedinv0002",
      subtitle: { mode: "render", inventory: [stored(0, 2, "es"), stored(1, 3, "fr")] },
    });
    let resolveRefresh: ((response: Response) => void) | undefined;
    const refreshResponse = new Promise<Response>((resolve) => {
      resolveRefresh = resolve;
    });
    const replanBodies: Array<Record<string, unknown>> = [];
    vi.stubGlobal(
      "fetch",
      sessionFetch(
        (init) => {
          replanBodies.push(JSON.parse(String(init?.body)) as Record<string, unknown>);
          return replanBodies.length === 1 ? refreshResponse : new Promise<Response>(() => {});
        },
        fixturePlanV3({ subtitle: { mode: "render", inventory: initial } }),
      ),
    );
    const { result, unmount } = renderSession();
    await waitFor(() => expect(result.current.plan).not.toBeNull());

    act(() => result.current.applySubtitleTrack(stored(1, 3, "fr")));
    await waitFor(() => expect(replanBodies).toHaveLength(1));
    act(() => result.current.changeSubtitleTrack(1, 31, storedId));
    await act(async () => {
      resolveRefresh?.(jsonResponse(playable("session-1", refreshed)));
      await refreshResponse;
    });

    await waitFor(() => expect(replanBodies).toHaveLength(2));
    expect(replanBodies[1]).toMatchObject({
      operation: "track_change",
      selected_tracks: { subtitle: { index: want } },
    });
    unmount();
  });
});

describe("usePlaybackSession page unload", () => {
  function pagehide(persisted: boolean) {
    const event = new Event("pagehide");
    Object.defineProperty(event, "persisted", { value: persisted });
    window.dispatchEvent(event);
  }

  // The season-card route leaves `fileId` unset and its resume hint can point at
  // the collapsed episode row (23_517) rather than the concrete candidate
  // (23_519) that actually owns the tracks.
  const neutralRow = version({
    file_id: 23_517,
    file_path: "virtual://series/tt0434665/17/1",
  });
});

describe("usePlaybackSession subtitle changes on the original file", () => {
  const original = (overrides: Partial<PlanV3> = {}) =>
    fixturePlanV3({
      delivery: "original_http",
      stream: {
        url: "/stream/session-1?st=first",
        protocol: "http_progressive",
        container: "mp4",
        mime_type: "video/mp4",
        headers: {},
        header_refresh: "none",
      },
      subtitle: { mode: "off", inventory: [] },
      ...overrides,
    });
  const subtitle = { id: "file:7:subtitle:0", index: 0 };

  // The server answers a subtitle pick on the playing file with a new plan: a
  // newly signed token and a start where the viewer was. A subtitle the player
  // draws keeps the stream the element plays. A stream that failed, while the
  // pick was in flight or before it with its recovery refused, is gone, so the
  // answer replaces it instead.
  it.each([
    { name: "keeps the stream for a subtitle the player draws", failed: "never" },
    { name: "opens a new stream when the playing one failed meanwhile", failed: "meanwhile" },
    { name: "opens a new stream when the playing one failed before", failed: "before" },
  ] as const)("$name", async ({ failed }) => {
    const answer = original({
      plan_id: "plan:next",
      plan_attempt_key: "v3:next",
      stream: { ...original().stream, url: "/stream/session-1?st=second" },
      timeline: { ...original().timeline, source_start_seconds: 45, player_start_seconds: 45 },
      selected_tracks: { ...original().selected_tracks, subtitle },
      subtitle: { mode: "render", inventory: [] },
    });
    let answerPick: ((response: Response) => void) | undefined;
    const replanBodies: Array<{ operation: string }> = [];
    vi.stubGlobal(
      "fetch",
      vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
        const url = String(input);
        if (url.endsWith("/playback/start")) {
          startBodies.push(JSON.parse(String(init?.body)) as Record<string, unknown>);
          return jsonResponse(
            {
              protocol_version: 3,
              server_features: ["playback_plan_v3"],
              outcome: "playable",
              session_id: "session-1",
              playback_plan: fixturePlanV3(),
            },
            { status: 201 },
          );
        }
        if (url.endsWith("/playback/route-events")) return new Response(null, { status: 202 });
        if (init?.method === "DELETE") return jsonResponse({ outcome: "stopped" });
        throw new Error(`Unexpected request: ${url}`);
      }),
    );
    return startBodies;
  }

  it("does not request a neutral virtual row named only by the resume hint", async () => {
    const startBodies = captureStarts();
    const { result, unmount } = renderHook(
      () =>
        usePlaybackSession(
          "request-1",
          [neutralRow, concreteRow],
          [],
          undefined,
          0,
          false,
          "auto",
          null,
          { lastFileId: neutralRow.file_id },
          null,
          undefined,
          undefined,
          false,
          false,
          true,
          "auto",
        ),
      { wrapper },
    );

    await waitFor(() => expect(result.current.planRevision).toBe(1));
    expect(startBodies).toHaveLength(1);
    expect(startBodies[0]?.file_id).toBe(concreteRow.file_id);

    unmount();
  });

  it("keeps an explicit preferred file authoritative even when it is neutral", async () => {
    const startBodies = captureStarts();
    const { result, unmount } = renderHook(
      () =>
        usePlaybackSession(
          "request-1",
          [neutralRow, concreteRow],
          [],
          neutralRow.file_id,
          0,
          false,
          "auto",
          null,
          { lastFileId: concreteRow.file_id },
          null,
          undefined,
          undefined,
          true,
          false,
          true,
          "always",
        ),
      { wrapper },
    );

    await waitFor(() => expect(result.current.planRevision).toBe(1));
    expect(startBodies).toHaveLength(1);
    expect(startBodies[0]?.file_id).toBe(neutralRow.file_id);

    unmount();
  });

  it("switches to a subtitle-bearing candidate in the resumed edition, not another edition", async () => {
    const resumedWithoutSubtitles = version({
      file_id: 23_520,
      file_path: "virtual://series/show/1/1?result=a",
      edition_key: "theatrical",
      resolution: "2160p",
      codec_video: "hevc",
      codec_audio: "eac3",
      subtitle_tracks: [],
    });
    const sameEditionWithSubtitles = version({
      file_id: 23_521,
      file_path: "virtual://series/show/1/1?result=b",
      edition_key: "theatrical",
      resolution: "1080p",
      codec_video: "h264",
      codec_audio: "aac",
      subtitle_tracks: [{ index: 0, language: "eng" }],
    });
    const otherEditionWithSubtitles = version({
      file_id: 23_522,
      file_path: "virtual://series/show/1/1?result=c",
      edition_key: "director",
      resolution: "1080p",
      codec_video: "h264",
      codec_audio: "aac",
      subtitle_tracks: [{ index: 0, language: "eng" }],
    });
    const startBodies = captureStarts();
    const { result, unmount } = renderHook(
      () =>
        usePlaybackSession(
          "request-1",
          [resumedWithoutSubtitles, sameEditionWithSubtitles, otherEditionWithSubtitles],
          [],
          undefined,
          0,
          false,
          "auto",
          null,
          { lastFileId: resumedWithoutSubtitles.file_id, lastEditionKey: "theatrical" },
          null,
          undefined,
          undefined,
          false,
          false,
          true,
          "auto",
        ),
      { wrapper },
    );

    await waitFor(() => expect(result.current.planRevision).toBe(1));
    expect(startBodies[0]?.file_id).toBe(sameEditionWithSubtitles.file_id);

    unmount();
  });
});

describe("usePlaybackSession track change guards", () => {
  const planAudioTracks = [
    {
      codec: "aac",
      channels: 2,
      layout: "stereo",
      language: "eng",
      default: true,
      track_id: "file:7:audio:0",
    },
    {
      codec: "eac3",
      channels: 6,
      layout: "5.1",
      language: "fra",
      default: false,
      track_id: "file:7:audio:1",
    },
  ];

  function guardHarness(plan = fixturePlanV3()) {
    const replanBodies: Array<{
      selected_tracks?: {
        audio?: Record<string, unknown>;
        subtitle?: Record<string, unknown>;
      };
    }> = [];
    vi.stubGlobal(
      "fetch",
      vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
        const url = String(input);
        if (url.endsWith("/playback/start")) {
          return jsonResponse(
            {
              protocol_version: 3,
              server_features: ["playback_plan_v3"],
              outcome: "playable",
              session_id: "session-1",
              playback_plan: plan,
            },
            { status: 201 },
          );
        }
        if (url.endsWith("/playback/session-1/replan")) {
          replanBodies.push(JSON.parse(String(init?.body)) as (typeof replanBodies)[number]);
          return jsonResponse({
            protocol_version: 3,
            server_features: ["playback_plan_v3"],
            outcome: "playable",
            session_id: "session-1",
            playback_plan: fixturePlanV3({
              plan_id: "plan:2222222222222222",
              plan_attempt_key: "v3:2222222222222222",
              audio_tracks: plan.audio_tracks,
              subtitle: plan.subtitle,
            }),
          });
        }
        if (url.endsWith("/playback/route-events")) return new Response(null, { status: 202 });
        if (init?.method === "DELETE") return new Response(null, { status: 204 });
        throw new Error(`Unexpected request: ${url}`);
      }),
    );
    return replanBodies;
  }

  it("ignores an audio ordinal the plan does not publish", async () => {
    const plan = fixturePlanV3({
      audio_tracks: planAudioTracks,
      selected_tracks: { audio: { id: "file:7:audio:0", index: 0 } },
    });
    const replanBodies = guardHarness(plan);
    const { result, unmount } = renderHook(
      () => usePlaybackSession("request-1", [], [], 7, 0, false, "auto"),
      { wrapper },
    );
    await waitFor(() => expect(result.current.plan?.plan_id).toBe(plan.plan_id));

    act(() => result.current.switchAudioTrack(5, 30));
    expect(replanBodies).toHaveLength(0);
    expect(result.current.replanning).toBe(false);
    expect(result.current.trackSelectionNotice?.message).toContain("audio track");

    // A published ordinal still changes the track.
    act(() => result.current.switchAudioTrack(1, 31));
    await waitFor(() => expect(replanBodies).toHaveLength(1));
    expect(replanBodies[0]?.selected_tracks?.audio).toMatchObject({
      id: "file:7:audio:1",
      index: 1,
    });

    unmount();
  });

  it("ignores a subtitle ordinal the plan does not publish", async () => {
    const published = fixtureSubtitleInventoryItemV3({
      track_id: "file:7:subtitle:0",
      combined_index: 0,
      language: "eng",
    });
    const plan = fixturePlanV3({
      subtitle: { mode: "render", track_id: published.track_id, inventory: [published] },
    });
    const replanBodies = guardHarness(plan);
    const { result, unmount } = renderHook(
      () => usePlaybackSession("request-1", [], [], 7, 0, false, "auto"),
      { wrapper },
    );
    await waitFor(() => expect(result.current.plan?.plan_id).toBe(plan.plan_id));

    act(() => result.current.changeSubtitleTrack(4, 30));
    expect(replanBodies).toHaveLength(0);
    expect(result.current.replanning).toBe(false);
    expect(result.current.trackSelectionNotice?.message).toContain("subtitle track");

    // The published ordinal is sent with its identity, not a bare index.
    act(() => result.current.changeSubtitleTrack(0, 31));
    await waitFor(() => expect(replanBodies).toHaveLength(1));
    expect(replanBodies[0]?.selected_tracks?.subtitle).toMatchObject({
      id: "file:7:subtitle:0",
      index: 0,
    });

    unmount();
  });

  it("reconciles a stale subtitle slot by language instead of sending its ordinal", async () => {
    const outgoing = fixtureSubtitleInventoryItemV3({
      track_id: "file:7:subtitle:4",
      combined_index: 4,
      language: "eng",
      label: "English",
    });
    const incoming = fixtureSubtitleInventoryItemV3({
      track_id: "file:7:subtitle:7",
      combined_index: 7,
      language: "eng",
      label: "English",
    });
    const plan = fixturePlanV3({
      subtitle: { mode: "render", track_id: outgoing.track_id, inventory: [outgoing] },
    });
    const replanBodies = guardHarness(plan);
    const { result, unmount } = renderHook(
      () => usePlaybackSession("request-1", [], [], 7, 0, false, "auto"),
      { wrapper },
    );
    await waitFor(() => expect(result.current.plan?.plan_id).toBe(plan.plan_id));

    // The verified push replaces the plan's inventory in the same tick the
    // viewer's click still names the outgoing menu slot (4). The pick is the
    // same English track, now at ordinal 7, so that is what the replan asks
    // for; ordinal 4 no longer exists in the plan.
    act(() => {
      result.current.applyInventoryUpdate({
        session_id: "session-1",
        inventory_revision: "inv:subtitle-moved",
        inventory_status: "verified",
        effective_media_file_id: 7,
        audio_tracks: planAudioTracks,
        subtitle_inventory: [incoming],
      });
      result.current.changeSubtitleTrack(4, 40);
    });

    await waitFor(() => expect(replanBodies).toHaveLength(1));
    expect(replanBodies[0]?.selected_tracks?.subtitle).toMatchObject({
      id: "file:7:subtitle:7",
      index: 7,
    });

    unmount();
  });

  it("reconciles a stale subtitle slot by identity when the plan reorders ordinals", async () => {
    const english = fixtureSubtitleInventoryItemV3({
      track_id: "file:7:subtitle:0",
      combined_index: 0,
      language: "eng",
      label: "English",
    });
    const french = fixtureSubtitleInventoryItemV3({
      track_id: "file:7:subtitle:1",
      combined_index: 1,
      language: "fra",
      label: "French",
    });
    const plan = fixturePlanV3({
      subtitle: { mode: "render", track_id: english.track_id, inventory: [english, french] },
    });
    const replanBodies = guardHarness(plan);
    const { result, unmount } = renderHook(
      () => usePlaybackSession("request-1", [], [], 7, 0, false, "auto"),
      { wrapper },
    );
    await waitFor(() => expect(result.current.plan?.plan_id).toBe(plan.plan_id));

    // The verified revision swaps the ordinal order: French is now 0 and
    // English is 1. The click still names the displayed English slot (0), so
    // the plan ordinal would select French. The picked track's identity wins.
    act(() => {
      result.current.applyInventoryUpdate({
        session_id: "session-1",
        inventory_revision: "inv:subtitle-reordered",
        inventory_status: "verified",
        effective_media_file_id: 7,
        audio_tracks: planAudioTracks,
        subtitle_inventory: [
          { ...french, combined_index: 0 },
          { ...english, combined_index: 1 },
        ],
      });
      result.current.changeSubtitleTrack(0, 40);
    });

    await waitFor(() => expect(replanBodies).toHaveLength(1));
    expect(replanBodies[0]?.selected_tracks?.subtitle).toMatchObject({
      id: "file:7:subtitle:0",
      index: 1,
    });

    unmount();
  });

  it("reconciles a stale subtitle slot without track ids by language", async () => {
    const english = fixtureSubtitleInventoryItemV3({
      track_id: "",
      combined_index: 0,
      language: "eng",
      label: "English",
    });
    const french = fixtureSubtitleInventoryItemV3({
      track_id: "",
      combined_index: 1,
      language: "fra",
      label: "French",
    });
    const plan = fixturePlanV3({
      subtitle: { mode: "render", inventory: [english, french] },
    });
    const replanBodies = guardHarness(plan);
    const { result, unmount } = renderHook(
      () => usePlaybackSession("request-1", [], [], 7, 0, false, "auto"),
      { wrapper },
    );
    await waitFor(() => expect(result.current.plan?.plan_id).toBe(plan.plan_id));

    // The menu publishes no stable ids, so the pick is named only by its slot:
    // slot 0 is English. The verified revision moves French to 0, and only the
    // language reconciliation can still find the track the viewer clicked.
    act(() => {
      result.current.applyInventoryUpdate({
        session_id: "session-1",
        inventory_revision: "inv:subtitle-reordered-no-ids",
        inventory_status: "verified",
        effective_media_file_id: 7,
        audio_tracks: planAudioTracks,
        subtitle_inventory: [
          { ...french, track_id: "file:7:subtitle:1", combined_index: 0 },
          { ...english, track_id: "file:7:subtitle:0", combined_index: 1 },
        ],
      });
      result.current.changeSubtitleTrack(0, 40);
    });

    await waitFor(() => expect(replanBodies).toHaveLength(1));
    expect(replanBodies[0]?.selected_tracks?.subtitle).toMatchObject({
      id: "file:7:subtitle:0",
      index: 1,
    });

    unmount();
  });

  it("ignores a stale subtitle slot with no counterpart even when the ordinal exists", async () => {
    const japanese = fixtureSubtitleInventoryItemV3({
      track_id: "file:7:subtitle:2",
      combined_index: 0,
      language: "jpn",
      label: "Japanese",
    });
    const english = fixtureSubtitleInventoryItemV3({
      track_id: "file:7:subtitle:0",
      combined_index: 1,
      language: "eng",
      label: "English",
    });
    const french = fixtureSubtitleInventoryItemV3({
      track_id: "file:7:subtitle:1",
      combined_index: 2,
      language: "fra",
      label: "French",
    });
    const plan = fixturePlanV3({
      subtitle: { mode: "render", track_id: japanese.track_id, inventory: [japanese, english] },
    });
    const replanBodies = guardHarness(plan);
    const { result, unmount } = renderHook(
      () => usePlaybackSession("request-1", [], [], 7, 0, false, "auto"),
      { wrapper },
    );
    await waitFor(() => expect(result.current.plan?.plan_id).toBe(plan.plan_id));

    // The viewer clicked the displayed Japanese slot (0). The revision no
    // longer carries Japanese, and slot 0 now names English: sending the stale
    // ordinal would silently switch language, so the pick is surfaced.
    act(() => {
      result.current.applyInventoryUpdate({
        session_id: "session-1",
        inventory_revision: "inv:subtitle-dropped",
        inventory_status: "verified",
        effective_media_file_id: 7,
        audio_tracks: planAudioTracks,
        subtitle_inventory: [
          { ...english, combined_index: 0 },
          { ...french, combined_index: 1 },
        ],
      });
      result.current.changeSubtitleTrack(0, 40);
    });

    expect(replanBodies).toHaveLength(0);
    expect(result.current.replanning).toBe(false);
    expect(result.current.trackSelectionNotice?.message).toContain("subtitle track");

    unmount();
  });
});

describe("usePlaybackSession terminal refusals", () => {
  it("retires a broken plan and surfaces a retryable error card on adaptation_unavailable", async () => {
    let starts = 0;
    let replans = 0;
    const fetchMock = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const url = String(input);
      if (url.endsWith("/playback/start")) {
        starts += 1;
        return jsonResponse(
          {
            protocol_version: 3,
            server_features: ["playback_plan_v3"],
            outcome: "playable",
            session_id: "session-1",
            playback_plan: fixturePlanV3(),
          },
          { status: 201 },
        );
      }
      if (url.endsWith("/playback/session-1/replan")) {
        replans += 1;
        return jsonResponse({
          protocol_version: 3,
          server_features: ["playback_plan_v3"],
          outcome: "adaptation_unavailable",
          terminal: {
            reason: "adaptation_unavailable",
            message: "No validated playback route is available for this source and output route.",
            retryable: false,
          },
        });
      }
      if (url.endsWith("/playback/route-events")) return new Response(null, { status: 202 });
      if (init?.method === "DELETE") return new Response(null, { status: 204 });
      throw new Error(`Unexpected request: ${url}`);
    });
    vi.stubGlobal("fetch", fetchMock);

    const { result, unmount } = renderHook(
      () => usePlaybackSession("request-1", [], [], 7, 0, false, "auto"),
      { wrapper },
    );
    await waitFor(() => expect(result.current.plan).not.toBeNull());

    act(() => {
      result.current.recoverFromFailure({ classification: "decoder_error" }, 30);
    });

    // The broken transport stays broken: a refusal that names no playable
    // adaptation leaves nothing to render, so the player must stop showing a
    // spinner over a plan the server cannot serve.
    await waitFor(() => expect(result.current.errorTitle).toBe("No playable version found"));
    expect(result.current.plan).toBeNull();
    expect(result.current.loading).toBe(false);
    expect(result.current.errorReason).toBe("adaptation_unavailable");
    expect(replans).toBe(1);

    // Retry is a fresh start, not a replan against the broken route.
    act(() => result.current.retryStart());
    await waitFor(() => expect(result.current.plan).not.toBeNull());
    expect(starts).toBe(2);

    unmount();
  });

  it("keeps the playing plan when a quality change is refused with adaptation_unavailable", async () => {
    const fetchMock = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const url = String(input);
      if (url.endsWith("/playback/start")) {
        return jsonResponse(
          {
            protocol_version: 3,
            server_features: ["playback_plan_v3"],
            outcome: "playable",
            session_id: "session-1",
            playback_plan: fixturePlanV3(),
          },
          { status: 201 },
        );
      }
      if (url.endsWith("/playback/session-1/replan")) {
        return jsonResponse({
          protocol_version: 3,
          server_features: ["playback_plan_v3"],
          outcome: "adaptation_unavailable",
          terminal: {
            reason: "adaptation_unavailable",
            message: "No validated playback route is available for this source and output route.",
            retryable: false,
          },
        });
      }
      if (url.endsWith("/playback/route-events")) return new Response(null, { status: 202 });
      if (init?.method === "DELETE") return new Response(null, { status: 204 });
      throw new Error(`Unexpected request: ${url}`);
    });
    vi.stubGlobal("fetch", fetchMock);

    const { result, unmount } = renderHook(
      () => usePlaybackSession("request-1", [], [], 7, 0, false, "auto"),
      { wrapper },
    );
    await waitFor(() => expect(result.current.plan).not.toBeNull());

    act(() => result.current.changeQuality("720p", 30));
    await waitFor(() => expect(result.current.errorReason).toBe("adaptation_unavailable"));

    // A refused quality change is not a failed transport: the old stream is
    // still the viewer's, so only the refusal surfaces (the menu owns the copy).
    expect(result.current.plan).not.toBeNull();
    expect(result.current.errorTitle).toBe("No playable version found");

    unmount();
  });

  it("enters the session-gone state and restarts with a fresh start", async () => {
    const startBodies: Array<Record<string, unknown>> = [];
    const replanBodies: Array<Record<string, unknown>> = [];
    const fetchMock = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const url = String(input);
      if (url.endsWith("/playback/start")) {
        startBodies.push(JSON.parse(String(init?.body)) as Record<string, unknown>);
        const sessionId = `session-${startBodies.length}`;
        return jsonResponse(
          {
            protocol_version: 3,
            server_features: ["playback_plan_v3"],
            outcome: "playable",
            session_id: sessionId,
            playback_plan: fixturePlanV3({ session_id: sessionId }),
          },
          { status: 201 },
        );
      }
      const replanMatch = /\/playback\/([^/]+)\/replan$/.exec(url);
      if (replanMatch) {
        replanBodies.push(JSON.parse(String(init?.body)) as Record<string, unknown>);
        return jsonResponse({
          protocol_version: 3,
          server_features: ["playback_plan_v3"],
          outcome: "playable",
          session_id: replanMatch[1]!,
          playback_plan: fixturePlanV3({ session_id: replanMatch[1]! }),
        });
      }
      if (url.endsWith("/playback/route-events")) return new Response(null, { status: 202 });
      if (init?.method === "DELETE") return new Response(null, { status: 204 });
      throw new Error(`Unexpected request: ${url}`);
    });
    vi.stubGlobal("fetch", fetchMock);

    const { result, unmount } = renderHook(
      () => usePlaybackSession("request-1", [], [], 7, 0, false, "auto"),
      { wrapper },
    );
    await waitFor(() => expect(result.current.plan?.session_id).toBe("session-1"));
    act(() => result.current.updatePlaybackState(120, true));

    // A control-ticket mint (or a stream/subtitle fetch) proved the session is
    // gone. No replan may be issued against the dead id.
    act(() => result.current.markSessionGone());
    expect(result.current.connectionStatus).toBe("gone");
    expect(result.current.connectionErrorTitle).toBe("Playback session expired");

    act(() => result.current.restartPlayback());
    await waitFor(() => expect(result.current.plan?.session_id).toBe("session-2"));
    expect(result.current.connectionStatus).toBe("connected");
    expect(replanBodies).toHaveLength(0);
    expect(startBodies).toHaveLength(2);
    // The restart resumes where the viewer was, not at the request's origin.
    expect(startBodies[1]).toMatchObject({ start_position: 120 });

    unmount();
  });
});

// A virtual release can rotate under a plan. The server then answers the plan's
// subtitle window with `subtitle_source_changed` (409) because the ordinal named
// a layout that release no longer has. A plain replan returns the rotated
// inventory but keeps the server's carried selection, which is often still the
// dead ordinal: production re-selected ordinal 0 three times and ended on
// "Subtitles couldn't load". The refresh must move the selection onto a track the
// rotated inventory actually publishes.
describe("refreshSubtitles after a source rotation", () => {
  const pgs = (index: number, language: string, trackId: string) =>
    fixtureSubtitleInventoryItemV3({
      track_id: trackId,
      combined_index: index,
      codec: "hdmv_pgs_subtitle",
      language,
      label: language === "eng" ? "English" : "French",
      url: `/stream/session-1/subtitles/${index}.sup?file_id=7`,
    });

  /** A session whose selected subtitle is `english` at ordinal 0. */
  function mountWithSelection(english: SubtitleInventoryItemV3) {
    const replanBodies: Array<Record<string, unknown>> = [];
    const plan = () =>
      fixturePlanV3({
        subtitle: { mode: "render", inventory: [english] },
        selected_tracks: {
          audio: { id: "file:7:audio:0", index: 0 },
          subtitle: { id: english.track_id, index: english.combined_index },
        },
      });
    // Successive replan answers, consumed in order.
    const answers: Array<() => Response> = [];
    vi.stubGlobal(
      "fetch",
      vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
        const url = String(input);
        if (url.endsWith("/playback/start")) {
          return jsonResponse(
            {
              protocol_version: 3,
              server_features: ["playback_plan_v3"],
              outcome: "playable",
              session_id: "session-1",
              playback_plan: plan(),
            },
            { status: 201 },
          );
        }
        if (url.endsWith("/playback/session-1/replan")) {
          replanBodies.push(JSON.parse(String(init?.body)) as Record<string, unknown>);
          const answer = answers.shift();
          if (!answer) throw new Error("unexpected replan");
          return answer();
        }
        if (url.endsWith("/playback/route-events")) return new Response(null, { status: 202 });
        if (init?.method === "DELETE") return jsonResponse({ outcome: "stopped" });
        throw new Error(`Unexpected request: ${url}`);
      }),
    );
    return { replanBodies, answers, plan };
  }

  function planResponse(inventory: SubtitleInventoryItemV3[], selectedIndex: number) {
    return jsonResponse({
      protocol_version: 3,
      server_features: ["playback_plan_v3"],
      outcome: "playable",
      session_id: "session-1",
      playback_plan: fixturePlanV3({
        plan_id: "plan:rotated",
        plan_attempt_key: "v3:rotated",
        subtitle: { mode: "render", inventory },
        selected_tracks: {
          audio: { id: "file:7:audio:0", index: 0 },
          subtitle: {
            id: inventory[selectedIndex]?.track_id ?? "",
            index: selectedIndex,
          },
        },
      }),
    });
  }

  it("re-selects the same language and class when the rotated inventory moved it", async () => {
    const english = pgs(0, "eng", "file:7:subtitle:0");
    const { replanBodies, answers } = mountWithSelection(english);
    const { result, unmount } = renderHook(
      () => usePlaybackSession("request-rotated", [], [], 7, 0, false, "auto"),
      { wrapper },
    );
    await waitFor(() => expect(result.current.plan).not.toBeNull());

    // The rotated release publishes French at ordinal 0 and English at 1.
    const rotated = [pgs(0, "fra", "file:7:subtitle:9"), pgs(1, "eng", "file:7:subtitle:8")];
    answers.push(() => planResponse(rotated, 0));
    answers.push(() => planResponse(rotated, 1));

    await act(async () => {
      expect(await result.current.refreshSubtitles(120)).toBe(true);
    });

    expect(replanBodies).toHaveLength(2);
    expect(replanBodies[1]).toMatchObject({
      operation: "track_change",
      selected_tracks: { subtitle: { id: "file:7:subtitle:8", index: 1 } },
    });
    expect(result.current.plan?.selected_tracks.subtitle?.index).toBe(1);

    unmount();
  });

  it("falls back to any track of the same class when the language is gone", async () => {
    const english = pgs(0, "eng", "file:7:subtitle:0");
    const { replanBodies, answers } = mountWithSelection(english);
    const { result, unmount } = renderHook(
      () => usePlaybackSession("request-rotated", [], [], 7, 0, false, "auto"),
      { wrapper },
    );
    await waitFor(() => expect(result.current.plan).not.toBeNull());

    const frenchOnly = [pgs(0, "fra", "file:7:subtitle:9")];
    answers.push(() => planResponse(frenchOnly, 0));
    answers.push(() => planResponse(frenchOnly, 0));

    await act(async () => {
      expect(await result.current.refreshSubtitles(120)).toBe(true);
    });

    expect(replanBodies).toHaveLength(2);
    expect(replanBodies[1]).toMatchObject({
      operation: "track_change",
      selected_tracks: { subtitle: { id: "file:7:subtitle:9", index: 0 } },
    });

    unmount();
  });

  it("reports a genuine failure when the rotated release has no track of the class", async () => {
    const english = pgs(0, "eng", "file:7:subtitle:0");
    const { replanBodies, answers } = mountWithSelection(english);
    const { result, unmount } = renderHook(
      () => usePlaybackSession("request-rotated", [], [], 7, 0, false, "auto"),
      { wrapper },
    );
    await waitFor(() => expect(result.current.plan).not.toBeNull());

    const textOnly = [
      fixtureSubtitleInventoryItemV3({
        track_id: "file:7:subtitle:4",
        combined_index: 4,
        codec: "subrip",
        language: "eng",
      }),
    ];
    answers.push(() => planResponse(textOnly, 0));

    await act(async () => {
      expect(await result.current.refreshSubtitles(120)).toBe(false);
    });

    // No second pick: the plan's own failure is the honest answer, and replaying
    // the dead ordinal would only earn the same 409.
    expect(replanBodies).toHaveLength(1);

    unmount();
  });

  it("leaves an unchanged selection alone after an ordinary refresh", async () => {
    const english = pgs(0, "eng", "file:7:subtitle:0");
    const { replanBodies, answers } = mountWithSelection(english);
    const { result, unmount } = renderHook(
      () => usePlaybackSession("request-rotated", [], [], 7, 0, false, "auto"),
      { wrapper },
    );
    await waitFor(() => expect(result.current.plan).not.toBeNull());

    answers.push(() => planResponse([english, pgs(1, "fra", "file:7:subtitle:1")], 0));

    await act(async () => {
      expect(await result.current.refreshSubtitles(120)).toBe(true);
    });

    expect(replanBodies).toHaveLength(1);

    unmount();
  });
});

describe("a tuned TV channel", () => {
  it("starts as a tv play at the channel's position, on the tuned file, with client-owned progress", async () => {
    const fetchMock = sessionFetch(() => jsonResponse(playable("session-1")));
    vi.stubGlobal("fetch", fetchMock);
    // The channel moved on between the tune and the start.
    const livePosition = vi.fn(() => 2057.5);

    const { result, unmount } = renderHook(
      () =>
        usePlaybackSession(
          "tv:channel:program:1",
          [],
          [],
          4217,
          0,
          true,
          "auto",
          null,
          undefined,
          null,
          undefined,
          undefined,
          false,
          "always",
          true,
          undefined,
          { livePosition },
        ),
      { wrapper },
    );
    await waitFor(() => expect(result.current.plan).not.toBeNull());

    const startBody = JSON.parse(
      String(
        fetchMock.mock.calls.find(([url]) => String(url).endsWith("/playback/start"))?.[1]?.body,
      ),
    ) as Record<string, unknown>;
    expect(startBody).toMatchObject({
      file_id: 4217,
      origin: "tv",
      progress_persistence: "client",
      allow_alternate_versions: false,
      start_position: 2057.5,
    });

    unmount();
  });

  // What the channel's page needs to choose between "try again shortly" and
  // "wait for the next program".
  it.each([
    [
      "a file that is gone",
      () => jsonResponse({ type: "not_found", detail: "Media file not found." }, { status: 404 }),
      { reason: null, transient: false },
    ],
    [
      "a server error",
      () => jsonResponse({ error: "temporary failure" }, { status: 503 }),
      { reason: null, transient: true },
    ],
    [
      "a source no route can play",
      () =>
        jsonResponse({
          protocol_version: 3,
          server_features: ["playback_plan_v3"],
          outcome: "adaptation_unavailable",
          playback_plan: null,
          terminal: {
            reason: "adaptation_unavailable",
            message: "No playable route.",
            retryable: false,
          },
        }),
      { reason: "adaptation_unavailable", transient: false },
    ],
  ])(
    "says whether a start that failed on %s may pass by itself",
    async (_name, answer, expected) => {
      const fetchMock = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
        const url = String(input);
        if (url.endsWith("/playback/start")) return answer();
        if (url.endsWith("/playback/route-events")) return new Response(null, { status: 202 });
        if (init?.method === "DELETE") return jsonResponse({ outcome: "stopped" });
        throw new Error(`Unexpected request: ${url}`);
      });
      vi.stubGlobal("fetch", fetchMock);

      const { result, unmount } = renderHook(
        () =>
          usePlaybackSession(
            "tv:channel:program:1",
            [],
            [],
            4217,
            0,
            true,
            "auto",
            null,
            undefined,
            null,
            undefined,
            undefined,
            false,
            "always",
            true,
            undefined,
            { livePosition: () => 120 },
          ),
        { wrapper },
      );
      await waitFor(() => expect(result.current.error).not.toBeNull());

      expect(result.current.plan).toBeNull();
      expect(result.current.errorReason ?? null).toBe(expected.reason);
      expect(result.current.errorTransient).toBe(expected.transient);
      // One start: the page decides when the next one is.
      expect(
        fetchMock.mock.calls.filter(([url]) => String(url).endsWith("/playback/start")),
      ).toHaveLength(1);

      unmount();
    },
  );

  it("starts a lost session again as the same tv play, never as a library one", async () => {
    const startBodies: Record<string, unknown>[] = [];
    vi.stubGlobal(
      "fetch",
      vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
        const url = String(input);
        if (url.endsWith("/playback/start")) {
          startBodies.push(JSON.parse(String(init?.body)) as Record<string, unknown>);
          return jsonResponse(playable(`session-${startBodies.length}`), { status: 201 });
        }
        // The server restarted: it no longer has the session.
        if (url.endsWith("/replan")) {
          return jsonResponse({ type: "not_found", detail: "No such session." }, { status: 404 });
        }
        if (url.endsWith("/playback/route-events")) return new Response(null, { status: 202 });
        if (init?.method === "DELETE") return jsonResponse({ outcome: "stopped" });
        throw new Error(`Unexpected request: ${url}`);
      }),
    );
    const { result, unmount } = renderHook(
      () =>
        usePlaybackSession(
          "tv:channel:program:1",
          [],
          [],
          4217,
          0,
          true,
          "auto",
          null,
          undefined,
          null,
          undefined,
          undefined,
          false,
          "always",
          true,
          undefined,
          { livePosition: () => 2057.5 },
        ),
      { wrapper },
    );
    await waitFor(() => expect(result.current.plan).not.toBeNull());
    act(() => result.current.updatePlaybackState(2100, true));

    act(() => result.current.recoverConnection(2100, true));

    await waitFor(() => expect(startBodies).toHaveLength(2), { timeout: 5000 });
    // A renewal that dropped any of these would write a resume point for the
    // library title, or let the server swap in another version.
    expect(startBodies[1]).toMatchObject({
      origin: "tv",
      progress_persistence: "client",
      allow_alternate_versions: false,
    });
    await waitFor(() => expect(result.current.connectionStatus).toBe("connected"));

    unmount();
  });

  it("sends no origin for a library play", async () => {
    const fetchMock = sessionFetch(() => jsonResponse(playable("session-1")));
    vi.stubGlobal("fetch", fetchMock);

    const { result, unmount } = renderSession();
    await waitFor(() => expect(result.current.plan).not.toBeNull());

    const startBody = JSON.parse(
      String(
        fetchMock.mock.calls.find(([url]) => String(url).endsWith("/playback/start"))?.[1]?.body,
      ),
    ) as Record<string, unknown>;
    expect(startBody).not.toHaveProperty("origin");
    expect(startBody).not.toHaveProperty("progress_persistence");

    unmount();
  });
});

it("keeps the prepared room session when the command releases the countdown", async () => {
  const fetch = sessionFetch(() => {
    throw new Error("unexpected replan");
  });
  vi.stubGlobal("fetch", fetch);
  const preparation = { room_id: "room", transition_id: "episode-5" };
  const view = renderHook(
    ({ pending }) =>
      usePlaybackSession(
        "room-5",
        [],
        [],
        7,
        0,
        true,
        "auto",
        undefined,
        undefined,
        undefined,
        undefined,
        undefined,
        false,
        "always",
        false,
        undefined,
        undefined,
        pending ? preparation : undefined,
      ),
    { wrapper, initialProps: { pending: true } },
  );
  await waitFor(() => expect(view.result.current.sessionId).toBe("session-1"));
  view.rerender({ pending: false });
  await act(async () => Promise.resolve());
  const starts = fetch.mock.calls.filter(([url]) => String(url).endsWith("/playback/start"));
  expect(starts).toHaveLength(1);
  expect(JSON.parse(String(starts[0]![1]?.body))).toMatchObject({
    watch_party_preparation: preparation,
    allow_alternate_versions: false,
    start_position: 0,
  });
  view.unmount();
});
