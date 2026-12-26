// @vitest-environment jsdom

import { act, renderHook } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

import { setAccessToken, setProfileId, setProfileToken } from "@/api/client";
import type { AdminDashboardLayoutResponse } from "@/api/types";
import {
  DASHBOARD_LAYOUT_SAVE_DEBOUNCE_MS,
  dashboardLayoutStorageKey,
  useDashboardLayout,
} from "./useDashboardLayout";

const ADMIN_USER_ID = 1;

const mocks = vi.hoisted(() => ({
  query: {
    data: undefined as (AdminDashboardLayoutResponse & { etag: string }) | undefined,
    isSuccess: false,
  },
  save: vi.fn(),
  reset: vi.fn(),
  userId: 1,
}));

vi.mock("@/hooks/queries/admin/dashboardLayout", async (importOriginal) => {
  const actual = await importOriginal<typeof import("@/hooks/queries/admin/dashboardLayout")>();
  const mutateCaptured = (
    intent: import("@/hooks/queries/admin/dashboardLayout").DashboardLayoutSaveIntent,
  ) => mocks.save(intent.layout);
  return {
    ...actual,
    useAdminDashboardLayout: () => mocks.query,
    useSaveAdminDashboardLayout: () => ({ mutate: mocks.save, mutateCaptured }),
    useResetAdminDashboardLayout: () => ({ mutate: mocks.reset }),
  };
});

// The layout cache is keyed by the signed-in account, so every test needs an
// authenticated user; `mocks.userId` is the account the hook sees.
vi.mock("@/hooks/useAuth", () => ({
  useAuth: () => ({ user: { id: mocks.userId } }),
}));

function storageKey(userId: number = mocks.userId): string {
  return dashboardLayoutStorageKey(userId);
}

function serverLayout(entries: unknown, updatedAt = "2026-08-26T10:00:00Z") {
  mocks.query = {
    data: { etag: '"layout-1"', layout: { version: 1, entries }, updated_at: updatedAt },
    isSuccess: true,
  };
}

function writeStored(entries: unknown, userId?: number) {
  window.localStorage.setItem(storageKey(userId), JSON.stringify({ version: 1, entries }));
}

beforeEach(() => {
  window.localStorage.clear();
  setAccessToken("synthetic-admin");
  setProfileId("profile-a");
  setProfileToken("pin-a");
  mocks.userId = ADMIN_USER_ID;
  mocks.query = { data: undefined, isSuccess: false };
  mocks.save.mockReset();
  mocks.reset.mockReset();
});

afterEach(() => {
  vi.useRealTimers();
});

describe("useDashboardLayout", () => {
  it("falls back to the default layout on corrupt JSON", () => {
    window.localStorage.setItem(storageKey(), "{not json");

    const { result } = renderHook(() => useDashboardLayout());

    expect(result.current.entries).toEqual(DEFAULT_LAYOUT);
  });

  it.each([
    {
      name: "drops unknown widget ids on load",
      stored: [
        { id: "libraries", span: 7 },
        { id: "not-a-widget", span: 6 },
        { id: "users", span: 5 },
      ],
      expected: [
        { id: "libraries", span: 7, rows: 4 },
        { id: "users", span: 5, rows: 4 },
      ],
    },
    {
      name: "clamps spans to the widget's [minSpan, maxSpan] on load",
      stored: [
        { id: "stat-movies", span: 1, rows: 1 }, // min 2
        { id: "now-playing", span: 40, rows: 4 }, // max 12
        { id: "users", span: "wide", rows: 4 }, // non-numeric -> defaultSpan
      ],
      expected: [
        { id: "stat-movies", span: 2, rows: 1 },
        { id: "now-playing", span: 12, rows: 4 },
        { id: "users", span: 5, rows: 4 },
      ],
    },
    // Every layout saved before two-axis resizing shipped is missing `rows`; the
    // widget's default height is what those admins were already looking at.
    {
      name: "gives entries without rows the widget's default height",
      stored: [
        { id: "libraries", span: 7 },
        { id: "watch-providers", span: 9 },
        { id: "stat-movies", span: 3 },
      ],
      expected: [
        { id: "libraries", span: 7, rows: 4 },
        { id: "watch-providers", span: 9, rows: 1 },
        { id: "stat-movies", span: 3, rows: 1 },
      ],
    },
    // "trakt-sync" became "watch-providers" once the widget covered every watch
    // provider. A layout stored under the old id is the admin's arrangement, so
    // it resolves to the replacement rather than being dropped as unknown.
    {
      name: "resolves a renamed widget id to its replacement",
      stored: [
        { id: "libraries", span: 7, rows: 4 },
        { id: "trakt-sync", span: 9, rows: 1 },
      ],
      expected: [
        { id: "libraries", span: 7, rows: 4 },
        { id: "watch-providers", span: 9, rows: 1 },
      ],
    },
    // A document holding both ids must not render the widget twice: dedupe keys
    // off the resolved widget, not the stored string.
    {
      name: "collapses a renamed id and its replacement into one entry",
      stored: [
        { id: "trakt-sync", span: 9, rows: 1 },
        { id: "watch-providers", span: 12, rows: 2 },
      ],
      expected: [{ id: "watch-providers", span: 9, rows: 1 }],
    },
    // Windows arrived after the first layouts were saved, so an entry without
    // one is the common case rather than a corrupt one.
    {
      name: "fills in the widget's default window and leaves unranged widgets alone",
      stored: [
        { id: "egress-24h", span: 6, rows: 3 },
        { id: "top-titles", span: 6, rows: 3 },
        { id: "users", span: 5, rows: 4 },
      ],
      expected: [
        { id: "egress-24h", span: 6, rows: 3, range: "day" },
        { id: "top-titles", span: 6, rows: 3, range: "week" },
        { id: "users", span: 5, rows: 4 },
      ],
    },
    {
      name: "keeps a stored window the widget allows",
      stored: [
        { id: "egress-24h", span: 6, rows: 3, range: "month" },
        { id: "top-titles", span: 6, rows: 3, range: "day" },
      ],
      expected: [
        { id: "egress-24h", span: 6, rows: 3, range: "month" },
        { id: "top-titles", span: 6, rows: 3, range: "day" },
      ],
    },
  ])("$name", ({ stored, expected }) => {
    writeStored(stored);

    const { result } = renderHook(() => useDashboardLayout());

    expect(result.current.entries).toEqual(expected);
  });

  // The leaderboards do not offer an hour, and an unranged widget must not
  // start carrying a window because one was stored for it.
  it("replaces a window the widget does not offer and drops one it cannot use", () => {
    writeStored([
      { id: "top-profiles", span: 6, rows: 3, range: "hour" },
      { id: "egress-24h", span: 6, rows: 3, range: "fortnight" },
      { id: "concurrent-streams-24h", span: 6, rows: 3, range: 7 },
      { id: "users", span: 5, rows: 4, range: "month" },
    ]);

    const { result } = renderHook(() => useDashboardLayout());

    expect(result.current.entries).toEqual([
      { id: "top-profiles", span: 6, rows: 3, range: "week" },
      { id: "egress-24h", span: 6, rows: 3, range: "day" },
      { id: "concurrent-streams-24h", span: 6, rows: 3, range: "day" },
      { id: "users", span: 5, rows: 4 },
    ]);
    expect(result.current.entries[3]).not.toHaveProperty("range");
  });

  // The Egress Total/Nodes switch is a viewing choice like the window, so it
  // must come back after a reload; a value this build does not know is dropped.
  // Picking a window is an everyday viewing action, not an arrangement one.

  it.each([
    {
      name: "addWidget appends with the default span and rows and persists",
      stored: [{ id: "libraries", span: 7, rows: 4 }],
      beforeId: undefined,
      expected: [
        { id: "libraries", span: 7, rows: 4 },
        { id: "now-playing", span: 12, rows: 3 },
      ],
    },
    {
      name: "addWidget with a beforeId inserts in front of that entry and persists",
      stored: [
        { id: "libraries", span: 7, rows: 4 },
        { id: "users", span: 5, rows: 4 },
      ],
      beforeId: "users" as WidgetId,
      expected: [
        { id: "libraries", span: 7, rows: 4 },
        { id: "now-playing", span: 12, rows: 3 },
        { id: "users", span: 5, rows: 4 },
      ],
    },
  ])("$name", ({ stored, beforeId, expected }) => {
    writeStored(stored);
    const { result } = renderHook(() => useDashboardLayout());

    act(() => {
      result.current.addWidget("now-playing", beforeId);
    });

    expect(result.current.entries).toEqual(expected);
    expect(readStored().entries).toEqual(expected);
  });

  // The drop anchor may have been removed between the drag starting and the
  // drop landing; the add still happens rather than vanishing.
  it.each([
    {
      name: "moveWidget inserts before the target and persists",
      stored: [
        { id: "libraries", span: 7, rows: 4 },
        { id: "users", span: 5, rows: 4 },
        { id: "recent-activity", span: 12, rows: 4 },
      ],
      move: ["recent-activity", "users"] as const,
      expected: ["libraries", "recent-activity", "users"],
    },
    {
      name: "moveWidget with a null beforeId moves to the end",
      stored: [
        { id: "libraries", span: 7, rows: 4 },
        { id: "users", span: 5, rows: 4 },
      ],
      move: ["libraries", null] as const,
      expected: ["users", "libraries"],
    },
  ])("$name", ({ stored, move, expected }) => {
    writeStored(stored);
    const { result } = renderHook(() => useDashboardLayout());

    act(() => {
      result.current.moveWidget(move[0], move[1]);
    });

    expect(result.current.entries.map((entry) => entry.id)).toEqual(expected);
    expect(readStored().entries.map((entry) => entry.id)).toEqual(expected);
  });

  it("round-trips a customized layout through localStorage", () => {
    const first = renderHook(() => useDashboardLayout());
    act(() => {
      first.result.current.removeWidget("stat-shows");
      first.result.current.resizeWidget("libraries", { span: 12 });
      first.result.current.resizeWidget("users", { span: 8, rows: 6 });
      first.result.current.moveWidget("recent-activity", "now-playing");
    });
    const saved = first.result.current.entries;
    first.unmount();

    const second = renderHook(() => useDashboardLayout());
    expect(second.result.current.entries).toEqual(saved);
    expect(second.result.current.entries).toContainEqual({
      id: "users",
      span: 8,
      rows: 6,
    });
    expect(second.result.current.hiddenWidgets.map((w) => w.id)).toEqual(
      hiddenWidgetIds("stat-shows"),
    );
  });
});

describe("useDashboardLayout server persistence", () => {
  it("adopts the server layout and mirrors it to localStorage", () => {
    writeStored([{ id: "users", span: 5, rows: 4 }]);
    serverLayout([
      { id: "libraries", span: 7, rows: 6 },
      { id: "now-playing", span: 12, rows: 2 },
    ]);

    const { result } = renderHook(() => useDashboardLayout());

    const expected = [
      { id: "libraries", span: 7, rows: 6 },
      { id: "now-playing", span: 12, rows: 2 },
    ];
    expect(result.current.entries).toEqual(expected);
    expect(readStored().entries).toEqual(expected);
    expect(mocks.save).not.toHaveBeenCalled();
  });

  it("sanitizes the adopted server layout", () => {
    serverLayout([
      { id: "not-a-widget", span: 6, rows: 3 },
      { id: "users", span: 99, rows: 99 },
      { id: "users", span: 4, rows: 4 },
    ]);

    const { result } = renderHook(() => useDashboardLayout());

    expect(result.current.entries).toEqual([{ id: "users", span: 8, rows: 8 }]);
  });

  it("keeps the local layout when the server document is not a v1 layout", () => {
    writeStored([{ id: "users", span: 5, rows: 4 }]);
    mocks.query = {
      data: {
        etag: '"layout-1"',
        layout: { version: 99, entries: [] },
        updated_at: "2026-08-26T10:00:00Z",
      },
      isSuccess: true,
    };

    const { result } = renderHook(() => useDashboardLayout());

    expect(result.current.entries).toEqual([{ id: "users", span: 5, rows: 4 }]);
  });

  it("migrates a local-only layout to the server exactly once", () => {
    writeStored([{ id: "users", span: 5, rows: 6 }]);
    serverNoLayout();

    const { result, rerender } = renderHook(() => useDashboardLayout());

    expect(mocks.save).toHaveBeenCalledTimes(1);
    expect(mocks.save).toHaveBeenCalledWith({
      version: 1,
      entries: [{ id: "users", span: 5, rows: 6 }],
    });

    rerender();
    expect(mocks.save).toHaveBeenCalledTimes(1);
    expect(result.current.entries).toEqual([{ id: "users", span: 5, rows: 6 }]);
  });

  it("does not migrate when the browser has no stored layout", () => {
    serverNoLayout();

    const { result } = renderHook(() => useDashboardLayout());

    expect(mocks.save).not.toHaveBeenCalled();
    expect(result.current.entries).toEqual(DEFAULT_LAYOUT);
  });

  it("does not adopt a server layout over an edit made while the query was in flight", () => {
    const { result, rerender } = renderHook(() => useDashboardLayout());

    act(() => {
      result.current.removeWidget("users");
    });
    const edited = result.current.entries;

    serverLayout([{ id: "libraries", span: 7, rows: 4 }]);
    rerender();

    expect(result.current.entries).toEqual(edited);
  });

  it("debounces mutations into a single save of the full layout", () => {
// A tab close or navigation inside the debounce window would otherwise drop the
// edit, and the next visit would adopt the older server copy over it.
it.each(["the page is hidden", "the dashboard closes"])(
  "sends a queued save at once when %s",
  (leave) => {
    vi.useFakeTimers();
    const saved = { id: "egress-24h", span: 6, rows: 3, range: "day" };
    writeStored([saved]);
    serverLayout([saved]);
    const { result, unmount } = renderHook(() => useDashboardLayout());
    act(() => result.current.setWidgetRange("egress-24h", "week"));
    expect(mocks.save).not.toHaveBeenCalled();

    act(() => {
      if (leave === "the page is hidden") window.dispatchEvent(new Event("pagehide"));
      else unmount();
    });

    expect(mocks.save).toHaveBeenCalledExactlyOnceWith({
      version: 1,
      entries: [{ ...saved, range: "week" }],
    });
  },
);

describe("useDashboardLayout account scoping", () => {
  const OTHER_ADMIN_USER_ID = 2;

  // Impersonation can swap the account while the dashboard stays mounted; the
  // hook must drop the old account's state — including any queued save, which
  // would otherwise upload the old arrangement under the new account — and
  // become adoptable again for the new account's server layout.
  it("resets to the new account's layout when the user changes while mounted", () => {
    vi.useFakeTimers();
    writeStored([{ id: "users", span: 4, rows: 4 }], OTHER_ADMIN_USER_ID);

    const { result, rerender } = renderHook(() => useDashboardLayout());
    act(() => {
      result.current.resizeWidget("users", { span: 8 });
    });

    mocks.userId = OTHER_ADMIN_USER_ID;
    rerender();

    expect(result.current.entries.find((entry) => entry.id === "users")).toMatchObject({
      span: 4,
      rows: 4,
    });
    act(() => {
      vi.advanceTimersByTime(DASHBOARD_LAYOUT_SAVE_DEBOUNCE_MS + 1);
    });
    expect(mocks.save).not.toHaveBeenCalled();

    // The new account's server layout is still adoptable after the switch.
    serverLayout([{ id: "users", span: 6, rows: 5 }]);
    rerender();
    expect(result.current.entries.find((entry) => entry.id === "users")).toMatchObject({
      span: 6,
      rows: 5,
    });
  });
});
