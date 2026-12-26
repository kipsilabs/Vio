import type { ReactNode } from "react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, cleanup, renderHook, waitFor } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

import { v2Problem } from "@/api/v2/problems.test-support";
import { SETTING_KEYS } from "@/lib/settingsContract";
import { storage } from "@/utils/storage";
import {
  settingsCapabilitiesSupportKey,
  type SettingIdentity,
  useClearSettingValue,
  useEffectiveSettings,
  useSetSettingValue,
  useSettingValue,
  useSettingsCapabilities,
  useStoredSettingValues,
} from "./settingValues";

const v2Mock = vi.hoisted(() => vi.fn().mockResolvedValue(undefined));
vi.mock("@/api/v2/request", async () => {
  const actual = await vi.importActual<typeof import("@/api/v2/request")>("@/api/v2/request");
  return { ...actual, v2: v2Mock };
});

// The effective read is profile-scoped: the server answers it only for the
// profile the request names, so the suites below act as a signed-in profile.
beforeEach(() => storage.set(storage.KEYS.PROFILE_ID, "profile-1"));
afterEach(() => storage.remove(storage.KEYS.PROFILE_ID));

function wrapper({ children }: { children: ReactNode }) {
  const queryClient = new QueryClient({
    defaultOptions: { queries: { retry: false }, mutations: { retry: false } },
  });
  return <QueryClientProvider client={queryClient}>{children}</QueryClientProvider>;
}

describe("settings capability gates", () => {
  const revisionFive = {
    api_version: 1,
    manifest_revision: 5,
    contract_etag: "revision-five",
    supports_batched_effective: true,
    supports_idempotent_writes: true,
  };

  it("requires a compatible API and the definition's introduced revision", () => {
    expect(settingsCapabilitiesSupportKey(undefined, SETTING_KEYS.NAV_PRIMARY_MENU)).toBe(false);
    expect(
      settingsCapabilitiesSupportKey(
        { ...revisionFive, api_version: 2 },
        SETTING_KEYS.NAV_PRIMARY_MENU,
      ),
    ).toBe(false);
    expect(
      settingsCapabilitiesSupportKey(
        { ...revisionFive, manifest_revision: 4 },
        SETTING_KEYS.NAV_PRIMARY_MENU,
      ),
    ).toBe(false);
    expect(settingsCapabilitiesSupportKey(revisionFive, SETTING_KEYS.NAV_PRIMARY_MENU)).toBe(true);
  });
});

describe("effective settings batching", () => {
  afterEach(() => {
    cleanup();
    v2Mock.mockReset().mockResolvedValue(undefined);
  });

  const effectiveCalls = () =>
    v2Mock.mock.calls.filter(
      ([operation]) => operation === "GET /api/v2/settings/values/effective",
    );

  it("shares one all-keys read across default-context callers", async () => {
    v2Mock.mockResolvedValue({ items: [] });
    const { result } = renderHook(
      () => ({
        theme: useSettingValue(SETTING_KEYS.UI_THEME),
        quality: useSettingValue(SETTING_KEYS.PLAYBACK_PREFERRED_QUALITY),
      }),
      { wrapper },
    );
    await waitFor(() => expect(result.current.theme.isSuccess).toBe(true));
    await waitFor(() => expect(result.current.quality.isSuccess).toBe(true));

    // Two hooks with different key subsets, one request. The subset is not sent:
    // the default context asks for the whole remote set so every shell read
    // shares this entry.
    expect(effectiveCalls()).toHaveLength(1);
    expect(effectiveCalls()[0]![1].query.keys).toBeUndefined();
  });

  it("keeps a content-context read on its own keyed request", async () => {
    v2Mock.mockResolvedValue({ items: [] });
    const { result } = renderHook(
      () =>
        useEffectiveSettings({
          keys: [SETTING_KEYS.UI_THEME],
          libraryIds: [3],
          seriesIds: ["tv:1"],
        }),
      { wrapper },
    );
    await waitFor(() => expect(result.current.isSuccess).toBe(true));

    const request = effectiveCalls()[0]!;
    expect(request[1].query.keys).toEqual([SETTING_KEYS.UI_THEME]);
    expect(request[1].query.library_ids).toEqual(["3"]);
    expect(request[1].query.series_ids).toEqual(["tv:1"]);
  });

  it("fails every read that shared a failed request", async () => {
    v2Mock.mockImplementation((operation: string) =>
      operation === "GET /api/v2/settings/values/effective"
        ? Promise.reject(new Error("offline"))
        : Promise.resolve(undefined),
    );

    const { result } = renderHook(
      () => ({
        titleArt: useSettingValue(SETTING_KEYS.UI_TITLE_ART),
        hdr: useSettingValue(SETTING_KEYS.PLAYER_HDR_ENABLED),
      }),
      { wrapper },
    );

    await waitFor(() =>
      expect(result.current.titleArt.isError && result.current.hdr.isError).toBe(true),
    );
    expect(v2Mock).toHaveBeenCalledTimes(1);
  });
});

describe("effective reads before a profile is chosen", () => {
  afterEach(() => {
    cleanup();
    v2Mock.mockReset();
    v2Mock.mockResolvedValue(undefined);
  });

  it("waits for a profile instead of sending a read the server refuses", async () => {
    storage.remove(storage.KEYS.PROFILE_ID);
    v2Mock.mockResolvedValue({
      items: [{ key: SETTING_KEYS.PLAYBACK_AUTO_SKIP_RECAP, source: "default", value: false }],
    });

    const { result, rerender } = renderHook(
      () => useEffectiveSettings({ keys: [SETTING_KEYS.PLAYBACK_AUTO_SKIP_RECAP] }),
      { wrapper },
    );
    // Signed in, no profile yet: the sole-profile bootstrap or "Who's
    // watching?" picks one a moment later.
    expect(result.current.fetchStatus).toBe("idle");
    // Keyed reads go out from a zero-delay batch timer; let it run first.
    await act(() => new Promise((resolve) => setTimeout(resolve, 0)));
    expect(v2Mock).not.toHaveBeenCalled();

    storage.set(storage.KEYS.PROFILE_ID, "profile-1");
    rerender();

    await waitFor(() => expect(result.current.isSuccess).toBe(true));
    expect(v2Mock).toHaveBeenCalledTimes(1);
  });
});

describe("effective reads before a profile is chosen", () => {
  afterEach(() => {
    cleanup();
    v2Mock.mockReset();
    v2Mock.mockResolvedValue(undefined);
  });

  it("waits for a profile instead of sending a read the server refuses", async () => {
    storage.remove(storage.KEYS.PROFILE_ID);
    v2Mock.mockResolvedValue({
      items: [{ key: SETTING_KEYS.PLAYBACK_AUTO_SKIP_RECAP, source: "default", value: false }],
    });

    const { result, rerender } = renderHook(
      () => useEffectiveSettings({ keys: [SETTING_KEYS.PLAYBACK_AUTO_SKIP_RECAP] }),
      { wrapper },
    );
    // Signed in, no profile yet: the sole-profile bootstrap or "Who's
    // watching?" picks one a moment later.
    expect(result.current.fetchStatus).toBe("idle");
    // Keyed reads go out from a zero-delay batch timer; let it run first.
    await act(() => new Promise((resolve) => setTimeout(resolve, 0)));
    expect(v2Mock).not.toHaveBeenCalled();

    storage.set(storage.KEYS.PROFILE_ID, "profile-1");
    rerender();

    await waitFor(() => expect(result.current.isSuccess).toBe(true));
    expect(v2Mock).toHaveBeenCalledTimes(1);
  });
});
