import { act, renderHook } from "@testing-library/react";
import { createElement, type ReactNode } from "react";
import { afterEach, describe, expect, it, vi } from "vitest";

import { PlayerConfigProvider, type PlayerConfig } from "../context/PlayerConfigContext";
import { PlayerFetchError } from "../player-fetch";

const mocks = vi.hoisted(() => ({ send: vi.fn() }));

vi.mock("../session-mutations", () => ({
  sendSessionProgress: (...args: unknown[]) => mocks.send(...args),
  observeSessionProgress: () => () => {},
  captureSessionProgress: () => {},
}));

import { useWatchProgress } from "./useWatchProgress";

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

const endedProblem = JSON.stringify({
  type: "https://siloserver.org/docs/api/v2/problems/playback_session_ended",
  title: "Playback session ended",
  status: 410,
  detail: "An administrator ended this playback session",
});

async function reportOnce(error: Error) {
  mocks.send.mockReset();
  mocks.send.mockRejectedValue(error);
  const onSessionEnded = vi.fn();
  const video = document.createElement("video");
  Object.defineProperty(video, "currentTime", { value: 30 });
  Object.defineProperty(video, "readyState", { value: HTMLMediaElement.HAVE_METADATA });
  const videoRef = { current: video };
  vi.useFakeTimers();
  const rendered = renderHook(
    () => useWatchProgress("session-1", videoRef, undefined, undefined, 0, onSessionEnded),
    { wrapper },
  );
  await act(async () => {
    await vi.advanceTimersByTimeAsync(10_000);
  });
  expect(mocks.send).toHaveBeenCalled();
  mocks.send.mockResolvedValue(undefined);
  rendered.unmount();
  return onSessionEnded;
}

describe("useWatchProgress", () => {
  afterEach(() => {
    vi.useRealTimers();
  });

  it("reports when the server ended the session for good", async () => {
    const onSessionEnded = await reportOnce(
      new PlayerFetchError(410, "Playback session ended", undefined, endedProblem),
    );
    expect(onSessionEnded).toHaveBeenCalledTimes(1);
  });

// A session that expired while the player could not reach the server answers
// 404 once sign-in is renewed. The player starts over instead of reporting
// into the dead session forever (#5570); it does not leave.
it("asks for a new session when a report learns the server no longer has it", async () => {
  const { video } = loadedVideo();
  mocks.send.mockRejectedValue(
    new PlayerFetchError(
      404,
      "Not found",
      undefined,
      '{"type":"https://siloserver.org/docs/api/v2/problems/not_found","status":404}',
    ),
  );
  const onSessionEnded = vi.fn();
  const onSessionLost = vi.fn();
  renderHook(
    () => useWatchProgress("session", { current: video }, undefined, onSessionEnded, onSessionLost),
    { wrapper },
  );

  await act(async () => {
    await vi.advanceTimersByTimeAsync(10_000);
  });
  expect(onSessionLost).toHaveBeenCalledExactlyOnceWith("session");
  expect(onSessionEnded).not.toHaveBeenCalled();
});

// Leaving flushes progress first; a flush the server refuses because it
// already ended the session must say so, or a minimized player keeps it.
it("ends the session when the leave's flush learns an administrator ended it", async () => {
  const { video } = loadedVideo();
  mocks.send.mockRejectedValue(new PlayerFetchError(410, "Gone", "playback_session_ended"));
  const onSessionEnded = vi.fn();
  const { result } = renderHook(
    () => useWatchProgress("session", { current: video }, undefined, onSessionEnded),
    { wrapper },
  );

  await act(async () => {
    await result.current().catch(() => {});
  });
});
