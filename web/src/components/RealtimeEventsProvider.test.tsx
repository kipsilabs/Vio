import { tasteSeedItemsKey } from "@/hooks/queries/tasteSeed";
import { useCreateHistoryImportRun, useHistoryImportRun } from "@/hooks/queries/history-import";
import { useAdminHistoryImportRuns } from "@/hooks/queries/admin/history-import-admin";
import { adminImportScope } from "@/api/v2/adminHistoryImports";
import { adminSessionsKey } from "@/api/v2/adminSessionsCache";
import { v2Problem } from "@/api/v2/problems.test-support";
import { adminStatsKey } from "@/hooks/queries/admin/stats";
import { adminDownloadPreparationsKey } from "@/api/v2/adminDownloadPreparations";
import { makePreparation, makePreparationList } from "@/test/downloadPreparations";
import {
  captureProfileRequestContext,
  setAccessToken,
  setProfileId,
  setProfileToken,
} from "@/api/client";
import type { ReactNode } from "react";
import {
  useEventChannel,
  useRealtimeConnectionState,
  useRealtimeEvents,
  useRealtimeEventsActions,
  type RealtimeEventsActionsContextValue,
} from "./realtimeEventsContext";
import { QueryClient, QueryClientProvider, useQuery } from "@tanstack/react-query";
import { act, cleanup, render, renderHook } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import {
  adminKeys,
  catalogKeys,
  collectionKeys,
  historyImportKeys,
  itemKeys,
  libraryKeys,
  mediaSurfaceKeys,
  requestKeys,
  sectionKeys,
  watchCompanionKeys,
} from "@/hooks/queries/keys";
import {
  ADMIN_STATS_REFRESH_GAP_MS,
  buildEventsUrl,
  EVENTS_ACCESS_CHANGED_CLOSE_CODE,
  EVENTS_AUTHORITY_UNAVAILABLE_CLOSE_CODE,
  EVENTS_CREDENTIAL_INVALID_CLOSE_CODE,
  HIDDEN_EVENTS_SOCKET_GRACE_MS,
  RealtimeEventsProvider,
} from "./RealtimeEventsProvider";

const mockState = vi.hoisted(() => ({
  user: {
    id: 1,
    username: "admin",
    email: "admin@example.com",
    role: "admin",
    permissions: [],
    download_allowed: true,
  },
  pageActivity: {
    isVisible: true,
    isFocused: true,
    isFrozen: false,
    canPollDashboard: true,
    canApplyRealtimeUpdates: true,
  },
  profile: null as { id: string; has_pin: boolean } | null,
  pathname: "/",
  refreshAccount: vi.fn(async () => {}),
}));

vi.mock("@/hooks/useAuth", () => {
  const useAuth = () => ({
    user: mockState.user,
    profile: mockState.profile,
    refreshAccount: mockState.refreshAccount,
  });
  return { useAuth, useOptionalAuth: useAuth };
});

vi.mock("@/hooks/usePageActivity", () => ({
  usePageActivity: () => mockState.pageActivity,
}));

vi.mock("react-router", () => ({
  useLocation: () => ({ pathname: mockState.pathname }),
}));

class FakeWebSocket {
  static CONNECTING = 0;
  static OPEN = 1;
  static CLOSED = 3;
  static instances: FakeWebSocket[] = [];

  onopen: (() => void) | null = null;
  onmessage: ((event: MessageEvent) => void) | null = null;
  onerror: (() => void) | null = null;
  onclose: ((event: CloseEvent) => void) | null = null;
  readyState = FakeWebSocket.CONNECTING;

  constructor(
    public url: string,
    public protocols?: string[],
  ) {
    FakeWebSocket.instances.push(this);
  }

  send() {}

  close() {
    this.readyState = FakeWebSocket.CLOSED;
  }

  emitClose(code = 1006) {
    this.readyState = FakeWebSocket.CLOSED;
    this.onclose?.({ code } as CloseEvent);
  }

  emitMessage(message: unknown) {
    this.onmessage?.({ data: JSON.stringify(message) } as MessageEvent);
  }
}

// Renders the provider and lets its first socket open; `rerender` re-renders the same tree.
async function renderProvider(queryClient: QueryClient, children: ReactNode = <div />) {
  const tree = () => (
    <QueryClientProvider client={queryClient}>
      <RealtimeEventsProvider>{children}</RealtimeEventsProvider>
    </QueryClientProvider>
  );
  const view = render(tree());
  await act(async () => {});
  return { view, rerender: () => view.rerender(tree()) };
}

function Observe({
  queryKey,
  queryFn,
  staleTime = Infinity,
}: {
  queryKey: readonly unknown[];
  queryFn: () => Promise<unknown>;
  staleTime?: number;
}) {
  useQuery<unknown>({ queryKey, queryFn, staleTime });
  return null;
}

describe("RealtimeEventsProvider", () => {
  beforeEach(() => {
    setAccessToken("session-access");
    setProfileId(null);
    setProfileToken(null);
    mockState.profile = null;
    vi.stubGlobal(
      "fetch",
      vi.fn().mockImplementation(
        async () =>
          new Response(
            JSON.stringify({
              ticket: "a".repeat(43),
              protocol: "silo.events.v2",
              expires_in: 30,
              max_connection_seconds: 300,
            }),
            { headers: { "Content-Type": "application/json" } },
          ),
      ),
    );
    FakeWebSocket.instances = [];
    mockState.refreshAccount.mockClear();
    vi.useFakeTimers();
    vi.stubGlobal("WebSocket", FakeWebSocket);
    mockState.pageActivity = {
      isVisible: true,
      isFocused: true,
      isFrozen: false,
      canPollDashboard: true,
      canApplyRealtimeUpdates: true,
    };
    mockState.pathname = "/";
  });

  afterEach(() => {
    cleanup();
    vi.useRealTimers();
    vi.unstubAllGlobals();
  });

  describe("waiting on an admin job", () => {
    // Serves the job read from `states`, one per poll, repeating the last;
    // `null` answers 503. Every other request gets the socket ticket.
    function serveJob(id: string, states: (string | null)[]) {
      const ticket = vi.mocked(fetch).getMockImplementation()!;
      let reads = 0;
      vi.mocked(fetch).mockImplementation(async (input, init) => {
        if (!String(input).endsWith(`/api/v2/admin/jobs/${id}`)) return ticket(input, init);
        const state = states[Math.min(reads++, states.length - 1)];
        if (state === null) {
          return new Response(
            JSON.stringify({ type: "about:blank", title: "Service Unavailable", status: 503 }),
            { status: 503, headers: { "Content-Type": "application/problem+json" } },
          );
        }
        return new Response(
          JSON.stringify({ id, kind: "item_refresh", state, created_at: "2026-11-15T00:00:00Z" }),
          { headers: { "Content-Type": "application/json" } },
        );
      });
      return () => reads;
    }

    async function renderJobWaiter() {
      const queryClient = new QueryClient();
      const view = renderHook(() => useRealtimeEvents(), {
        wrapper: ({ children }: { children: ReactNode }) => (
          <QueryClientProvider client={queryClient}>
            <RealtimeEventsProvider>{children}</RealtimeEventsProvider>
          </QueryClientProvider>
        ),
      });
      await act(async () => {});
      return view;
    }

    // Resolves with the job, or with the error the wait rejected with.
    function settle(wait: Promise<unknown>) {
      return wait.then(
        (job) => ({ job }),
        (error: unknown) => ({ error }),
      );
    }

    it("keeps polling through a failed read until the job finishes", async () => {
      const reads = serveJob("job-1", ["running", null, "running", "succeeded"]);
      const { result } = await renderJobWaiter();

      const settled = settle(result.current.awaitAdminJob("job-1"));
      await act(async () => {
        await vi.advanceTimersByTimeAsync(10_000);
      });

      await expect(settled).resolves.toMatchObject({ job: { id: "job-1", status: "completed" } });
      expect(reads()).toBe(4);
    });

    it("stops waiting once another account signs in", async () => {
      const reads = serveJob("job-3", ["running", "running", "succeeded"]);
      const { result } = await renderJobWaiter();

      const settled = settle(result.current.awaitAdminJob("job-3"));
      await act(async () => {
        await vi.advanceTimersByTimeAsync(1_500);
      });
      setAccessToken("other-account");
      await act(async () => {
        await vi.advanceTimersByTimeAsync(10_000);
      });

      await expect(settled).resolves.toMatchObject({
        error: expect.objectContaining({ name: "StaleApiRequestContextError" }),
      });
      expect(reads()).toBe(2);
    });
  });

  it("reconnects on same-profile PIN replacement and rejects old socket frames", async () => {
    setProfileId("profile-1");
    mockState.profile = { id: "profile-1", has_pin: false };
    const queryClient = new QueryClient();
    const detailKey = catalogKeys.itemDetail("movie-1");
    queryClient.setQueryData(detailKey, { content_id: "movie-1", type: "movie" });
    const { view, rerender } = await renderProvider(queryClient);
    expect(FakeWebSocket.instances).toHaveLength(1);
    const oldSocket = FakeWebSocket.instances[0]!;
    expect(oldSocket.protocols).toEqual(["silo.events.v2", `silo.ticket.${"a".repeat(43)}`]);
    // Preserve a queued callback even after cleanup removes the socket handler.
    const oldMessage = oldSocket.onmessage!;
    await act(async () => {
      setProfileToken("replacement-pin-proof");
      mockState.profile = { id: "profile-1", has_pin: true };
      rerender();
    });
    expect(oldSocket.readyState).toBe(FakeWebSocket.CLOSED);
    expect(FakeWebSocket.instances).toHaveLength(2);
    const mintCalls = vi
      .mocked(fetch)
      .mock.calls.filter(([url]) => String(url).endsWith("/api/v2/events/ws-ticket"));
    expect(mintCalls).toHaveLength(2);
    expect(new Headers(mintCalls[1]![1]?.headers).get("X-Profile-Token")).toBe(
      "replacement-pin-proof",
    );
    const event = {
      type: "event",
      channel: "user_state",
      event: "favorite.updated",
      data: {
        profile_id: "profile-1",
        content_id: "movie-1",
        change: "favorite",
        is_favorite: true,
      },
    };
    await act(async () => {
      oldMessage({ data: JSON.stringify(event) } as MessageEvent);
      oldSocket.emitClose();
      vi.advanceTimersByTime(1_000);
    });
    expect(queryClient.getQueryData(detailKey)).not.toHaveProperty("user_state");
    expect(FakeWebSocket.instances).toHaveLength(2);
    await act(async () => {
      FakeWebSocket.instances[1]!.emitMessage(event);
    });
    expect(queryClient.getQueryData(detailKey)).toMatchObject({
      user_state: { is_favorite: true },
    });
    view.unmount();
    setProfileId(null);
    setProfileToken(null);
  });

  // Reading the stats recounts the whole library, which takes seconds on a
  // large one, and both events repeat for as long as something plays.
  it("does not re-read the admin stats on playback events, only on a sessions snapshot", async () => {
    setProfileId("primary");
    mockState.profile = { id: "primary", has_pin: false };
    mockState.pathname = "/admin";
    mockState.pageActivity.canPollDashboard = false;
    const authority = captureProfileRequestContext()!;
    const currentKey = adminSessionsKey(authority);
    const otherKey = adminSessionsKey({ ...authority, profileId: "other" });
    const queryClient = new QueryClient();
    for (const key of [currentKey, otherKey, adminKeys.sessions()])
      queryClient.setQueryData(key, []);
    await renderProvider(queryClient);
    await act(async () => {
      FakeWebSocket.instances[0]!.emitMessage({
        type: "snapshot",
        channel: "sessions",
        data: [{ id: "running" }],
      });
    });
    expect(queryClient.getQueryData(currentKey)).toEqual([]);
    expect(queryClient.getQueryState(currentKey)?.isInvalidated).toBe(true);
    expect(queryClient.getQueryState(otherKey)?.isInvalidated).toBe(false);
    expect(queryClient.getQueryState(adminKeys.sessions())?.isInvalidated).toBe(false);
  });

  it("coalesces session events on a movie page and stops refreshing when events stop", async () => {
    setProfileId("primary");
    mockState.profile = { id: "primary", has_pin: false };
    mockState.pathname = "/item/movie-1";
    const queryClient = new QueryClient();
    const key = adminSessionsKey(captureProfileRequestContext());
    const load = vi.fn(async () => []);
    queryClient.setQueryData(key, []);
    const { view } = await renderProvider(queryClient, <Observe queryKey={key} queryFn={load} />);
    const emit = () =>
      FakeWebSocket.instances[0]!.emitMessage({
        type: "event",
        channel: "sessions",
        event: "sessions.replaced",
        data: [],
      });
    for (let i = 0; i < 3; i++)
      await act(async () => {
        emit();
      });
    expect(load).toHaveBeenCalledTimes(1);
    await act(async () => {
      await vi.advanceTimersByTimeAsync(5_000);
    });
    expect(load).toHaveBeenCalledTimes(2);
    await act(async () => {
      await vi.advanceTimersByTimeAsync(30_000);
    });
    expect(load).toHaveBeenCalledTimes(2);

    await act(async () => {
      emit();
    });
    await act(async () => {
      emit();
    });
    expect(load).toHaveBeenCalledTimes(3);
    view.unmount();
    await act(async () => {
      await vi.advanceTimersByTimeAsync(10_000);
    });
    expect(load).toHaveBeenCalledTimes(3);
  });

  // Reading the stats recounts the whole library, which takes seconds on a
  // large one, and both events repeat for as long as something plays.
  it("does not re-read the admin stats on playback events, only on a sessions snapshot", async () => {
    setProfileId("primary");
    mockState.profile = { id: "primary", has_pin: false };
    mockState.pathname = "/admin";
    const queryClient = new QueryClient();
    const authority = captureProfileRequestContext()!;
    const sessionsKey = adminSessionsKey(authority);
    const statsKey = adminStatsKey(authority);
    const loadSessions = vi.fn(async () => []);
    const loadStats = vi.fn(async () => ({ total_files: 2 }));
    queryClient.setQueryData(sessionsKey, []);
    queryClient.setQueryData(statsKey, { total_files: 1 });
    await renderProvider(
      queryClient,
      <>
        <Observe queryKey={sessionsKey} queryFn={loadSessions} />
        <Observe queryKey={statsKey} queryFn={loadStats} />
      </>,
    );
    const socket = FakeWebSocket.instances[0]!;

    await act(async () => {
      socket.emitMessage({
        type: "event",
        channel: "sessions",
        event: "sessions.replaced",
        data: null,
      });
    });
    await act(async () => {
      socket.emitMessage({
        type: "event",
        channel: "user_state",
        event: "user_state.changed",
        data: { profile_id: "primary", content_id: "movie-1", change: "progress" },
      });
    });
    await act(async () => {
      await vi.advanceTimersByTimeAsync(10_000);
    });
    expect(loadSessions).toHaveBeenCalledTimes(1);
    expect(loadStats).not.toHaveBeenCalled();

    // A (re)subscription may follow missed catalog events.
    await act(async () => {
      socket.emitMessage({ type: "snapshot", channel: "sessions", data: null });
    });
    await act(async () => {
      await vi.advanceTimersByTimeAsync(5_000);
    });
    expect(loadSessions).toHaveBeenCalledTimes(2);
    expect(loadStats).toHaveBeenCalledTimes(1);
  });

  // A scan or metadata refresh sends catalog events for as long as it runs. A
  // read per sweep would start recounts faster than a large library answers.
  it("spaces the admin stats reads of a catalog event stream, but not a library deletion's", async () => {
    setProfileId("primary");
    mockState.profile = { id: "primary", has_pin: false };
    mockState.pathname = "/admin";
    const queryClient = new QueryClient();
    const statsKey = adminStatsKey(captureProfileRequestContext()!);
    const reads: number[] = [];
    const loadStats = async () => {
      reads.push(Date.now());
      await new Promise((resolve) => setTimeout(resolve, 5_000));
      return { total_files: reads.length };
    };
    queryClient.setQueryData(statsKey, { total_files: 0 });
    await renderProvider(queryClient, <Observe queryKey={statsKey} queryFn={loadStats} />);
    const advance = (ms: number) => act(async () => void (await vi.advanceTimersByTimeAsync(ms)));
    const emit = (channel: string, event: string, data: unknown) =>
      act(async () =>
        FakeWebSocket.instances[0]!.emitMessage({ type: "event", channel, event, data }),
      );
    const catalogEvent = () =>
      emit("catalog", "catalog.item.changed", { library_id: 3, content_id: "movie-1" });

    let lastEventAt = 0;
    for (let sent = 0; sent < 20; sent += 1) {
      lastEventAt = Date.now();
      await catalogEvent();
      await advance(2_000);
    }
    await advance(40_000);
    // At once, once more while the events continue, and after the last one.
    expect(reads).toHaveLength(3);
    expect(reads[1]! - reads[0]!).toBeGreaterThanOrEqual(ADMIN_STATS_REFRESH_GAP_MS);
    expect(reads[2]!).toBeGreaterThan(lastEventAt);

    await catalogEvent();
    expect(reads).toHaveLength(3);
    await emit("jobs", "job.completed", {
      id: "delete-1",
      job_type: "delete_library",
      status: "completed",
      requested_at: "2026-01-01T00:00:00Z",
    });
    expect(reads).toHaveLength(4);
  });

  it("patches preparation progress in place and re-reads the list on other changes", async () => {
    setProfileId("primary");
    mockState.profile = { id: "primary", has_pin: false };
    mockState.pathname = "/admin/activity";
    const queryClient = new QueryClient();
    const authority = captureProfileRequestContext()!;
    const sessionsKey = adminSessionsKey(authority);
    const statsKey = adminStatsKey(authority);
    const loadSessions = vi.fn(async () => []);
    const loadStats = vi.fn(async () => ({ total_files: 2 }));
    queryClient.setQueryData(sessionsKey, []);
    queryClient.setQueryData(statsKey, { total_files: 1 });
    await renderProvider(
      queryClient,
      <>
        <Observe queryKey={sessionsKey} queryFn={loadSessions} />
        <Observe queryKey={statsKey} queryFn={loadStats} />
      </>,
    );
    const socket = FakeWebSocket.instances[0]!;

    await act(async () => {
      socket.emitMessage({
        type: "event",
        channel: "sessions",
        event: "sessions.replaced",
        data: null,
      });
    });
    await act(async () => {
      socket.emitMessage({
        type: "event",
        channel: "user_state",
        event: "user_state.changed",
        data: { profile_id: "primary", content_id: "movie-1", change: "progress" },
      });
    });
    await act(async () => {
      await vi.advanceTimersByTimeAsync(10_000);
    });
    expect(loadSessions).toHaveBeenCalledTimes(1);
    expect(loadStats).not.toHaveBeenCalled();

    // A (re)subscription may follow missed catalog events.
    await act(async () => {
      socket.emitMessage({ type: "snapshot", channel: "sessions", data: null });
    });
    await act(async () => {
      await vi.advanceTimersByTimeAsync(5_000);
    });
    expect(loadSessions).toHaveBeenCalledTimes(2);
    expect(loadStats).toHaveBeenCalledTimes(1);
  });

  // A scan or metadata refresh sends catalog events for as long as it runs. A
  // read per sweep would start recounts faster than a large library answers.
  it("spaces the admin stats reads of a catalog event stream, but not a library deletion's", async () => {
    setProfileId("primary");
    mockState.profile = { id: "primary", has_pin: false };
    mockState.pathname = "/admin";
    mockState.pageActivity.isFocused = false;
    mockState.pageActivity.canPollDashboard = false;
    const client = new QueryClient({
      defaultOptions: { queries: { refetchOnWindowFocus: false } },
    });
    const task = { key: "refresh_metadata", state: "running", progress: 10 };
    const finishedTask = { ...task, state: "idle", progress: 0 };
    const load = vi.fn(async () => [finishedTask]);
    client.setQueryData(adminKeys.tasks(), [task]);
    await renderProvider(client, <Observe queryKey={adminKeys.tasks()} queryFn={load} />);
    await act(async () => {
      FakeWebSocket.instances[0]!.emitMessage({
        type: "event",
        channel: "tasks",
        event: "task.updated",
        data: finishedTask,
      });
    });
    expect(load).toHaveBeenCalledTimes(1);
    expect(client.getQueryData(adminKeys.tasks())).toEqual([finishedTask]);
  });

  it("defers broad catch-up refetches until foreground playback exits", async () => {
    const queryClient = new QueryClient({
      defaultOptions: {
        queries: { retry: false },
        mutations: { retry: false },
      },
    });
    const refetchQueries = vi.spyOn(queryClient, "refetchQueries").mockResolvedValue(undefined);
    mockState.pathname = "/watch/movie-1";
    const { rerender } = await renderProvider(queryClient);
    expect(FakeWebSocket.instances).toHaveLength(1);
    const firstSocket = FakeWebSocket.instances[0]!;

    await act(async () => {
      mockState.pageActivity = {
        ...mockState.pageActivity,
        isVisible: false,
        canApplyRealtimeUpdates: false,
      };
      rerender();
    });
    await act(async () => {
      vi.advanceTimersByTime(HIDDEN_EVENTS_SOCKET_GRACE_MS);
    });

    expect(firstSocket.readyState).toBe(FakeWebSocket.CLOSED);
    await act(async () => {
      mockState.pageActivity = {
        ...mockState.pageActivity,
        isVisible: true,
        canApplyRealtimeUpdates: true,
      };
      rerender();
    });

    expect(FakeWebSocket.instances).toHaveLength(2);
    expect(refetchQueries).not.toHaveBeenCalled();
    expect(mockState.refreshAccount).not.toHaveBeenCalled();

    await act(async () => {
      mockState.pathname = "/item/movie-1";
      rerender();
    });

    // An access change made while the socket was down sends no
    // access_changed, so the catch-up re-reads the account too.
    expect(mockState.refreshAccount).toHaveBeenCalledTimes(1);
    expect(refetchQueries).toHaveBeenCalledTimes(1);
    expect(refetchQueries).toHaveBeenCalledWith({
      type: "active",
      predicate: expect.any(Function),
    });
  });

  it("excludes terminal 404 item details from the broad catch-up refetch", async () => {
    const queryClient = new QueryClient({
      defaultOptions: {
        queries: { retry: false },
        mutations: { retry: false },
      },
    });
    const refetchQueries = vi.spyOn(queryClient, "refetchQueries").mockResolvedValue(undefined);
    mockState.pathname = "/item/movie-1";
    const provider = () => (
      <QueryClientProvider client={queryClient}>
        <RealtimeEventsProvider>
          <div />
        </RealtimeEventsProvider>
      </QueryClientProvider>
    );

    const view = render(provider());

    await act(async () => {
      mockState.pageActivity = {
        ...mockState.pageActivity,
        isVisible: false,
        canApplyRealtimeUpdates: false,
      };
      view.rerender(provider());
    });
    // A return inside the socket grace period keeps the cache current; stay
    // hidden past it so this return has a catch-up to inspect.
    await act(async () => {
      vi.advanceTimersByTime(HIDDEN_EVENTS_SOCKET_GRACE_MS);
    });

    await act(async () => {
      mockState.pageActivity = {
        ...mockState.pageActivity,
        isVisible: true,
        canApplyRealtimeUpdates: true,
      };
      view.rerender(provider());
    });

    const predicate = refetchQueries.mock.calls[0]?.[0]?.predicate as
      | ((query: {
          queryKey: readonly unknown[];
          state?: { status?: string; error?: unknown };
        }) => boolean)
      | undefined;
    expect(predicate).toBeDefined();

    expect(
      predicate?.({
        queryKey: catalogKeys.itemDetail("movie-tmdb-1083381"),
        state: { status: "error", error: v2Problem(404, "not_found", "Not Found") },
      }),
    ).toBe(false);
    expect(
      predicate?.({
        queryKey: catalogKeys.itemDetail("movie-1"),
        state: { status: "success" },
      }),
    ).toBe(true);
  });

  it("preserves cached watched state when a favorite-only event arrives", async () => {
    const queryClient = new QueryClient();
    const statsKey = adminStatsKey(captureProfileRequestContext()!);
    const reads: number[] = [];
    const loadStats = async () => {
      reads.push(Date.now());
      await new Promise((resolve) => setTimeout(resolve, 5_000));
      return { total_files: reads.length };
    };
    queryClient.setQueryData(statsKey, { total_files: 0 });
    await renderProvider(queryClient, <Observe queryKey={statsKey} queryFn={loadStats} />);
    const advance = (ms: number) => act(async () => void (await vi.advanceTimersByTimeAsync(ms)));
    const emit = (channel: string, event: string, data: unknown) =>
      act(async () =>
        FakeWebSocket.instances[0]!.emitMessage({ type: "event", channel, event, data }),
      );
    const catalogEvent = () =>
      emit("catalog", "catalog.item.changed", { library_id: 3, content_id: "movie-1" });

    let lastEventAt = 0;
    for (let sent = 0; sent < 20; sent += 1) {
      lastEventAt = Date.now();
      await catalogEvent();
      await advance(2_000);
    }
    await advance(40_000);
    // At once, once more while the events continue, and after the last one.
    expect(reads).toHaveLength(3);
    expect(reads[1]! - reads[0]!).toBeGreaterThanOrEqual(ADMIN_STATS_REFRESH_GAP_MS);
    expect(reads[2]!).toBeGreaterThan(lastEventAt);

    await catalogEvent();
    expect(reads).toHaveLength(3);
    await emit("jobs", "job.completed", {
      id: "delete-1",
      job_type: "delete_library",
      status: "completed",
      requested_at: "2026-01-01T00:00:00Z",
    });
    expect(reads).toHaveLength(4);
  });

  it("drops a closed player's cached watch detail when progress changes elsewhere", async () => {
    const queryClient = new QueryClient();
    const watchKey = itemKeys.watchDetail("movie-1");
    const otherKey = itemKeys.watchDetail("movie-2");
    queryClient.setQueryData(watchKey, {
      content_id: "movie-1",
      user_data: { position_seconds: 600 },
    });
    queryClient.setQueryData(otherKey, {
      content_id: "movie-2",
      user_data: { position_seconds: 60 },
    });

    await renderProvider(queryClient);
    await act(async () => {
      FakeWebSocket.instances[0]?.emitMessage({
        type: "event",
        channel: "user_state",
        event: "user_state.changed",
        data: { profile_id: "profile-1", content_id: "movie-1", change: "progress" },
      });
    });

    // Dropped at once: a play started now would use its resume position.
    expect(queryClient.getQueryData(watchKey)).toBeUndefined();
    expect(queryClient.getQueryData(otherKey)).toBeDefined();
  });

  it("coalesces ordinary progress events for several titles into one Home refresh", async () => {
    setProfileId("profile-1");
    mockState.profile = { id: "profile-1", has_pin: false };
    const queryClient = new QueryClient();
    const homeRow = sectionKeys.homeItems("continue-watching");
    const refreshSignal = mediaSurfaceKeys.refreshSignal();
    queryClient.setQueryData(homeRow, { items: [] });
    const picker = tasteSeedItemsKey(captureProfileRequestContext());
    queryClient.setQueryData(picker, { pages: [] });
    render(
      <QueryClientProvider client={queryClient}>
        <RealtimeEventsProvider>
          <div />
        </RealtimeEventsProvider>
      </QueryClientProvider>,
    );
    await act(async () => {});

    await act(async () => {
      for (const contentId of ["movie-1", "movie-2", "movie-3"]) {
        FakeWebSocket.instances[0]?.emitMessage({
          type: "event",
          channel: "user_state",
          event: "user_state.changed",
          data: { profile_id: "profile-1", content_id: contentId, change: "progress" },
        });
      }
      await vi.advanceTimersByTimeAsync(29_000);
    });
    expect(queryClient.getQueryData(refreshSignal)).toBeUndefined();
    expect(queryClient.getQueryState(homeRow)?.isInvalidated).toBe(false);

    await act(async () => {
      await vi.advanceTimersByTimeAsync(2_000);
    });
    expect(queryClient.getQueryData(refreshSignal)).toBe(1);
    expect(queryClient.getQueryState(homeRow)?.isInvalidated).toBe(true);
    // A playback tick must not restart every page of the favorites picker.
    expect(queryClient.getQueryState(picker)?.isInvalidated).toBe(false);
  });

  it.each([
    ["personal", "completed"],
    ["admin", "completed"],
    ["admin", "running"],
  ])("keeps the first %s detail read in sync with a %s event", async (view, status) => {
    setProfileId("primary");
    mockState.profile = { id: "primary", has_pin: false };
    const client = new QueryClient();
    const run = {
      id: "run",
      user_id: 1,
      profile_id: "primary",
      status: "running",
      fetched: 25,
      terminal: false,
      cancelable: view === "admin",
    };
    const scope = adminImportScope();
    const wire = { ...run, user_id: "1" };
    if (view === "personal") client.setQueryData([...historyImportKeys.runs(), scope], [run]);
    await renderProvider(client);
    const ticket = vi.mocked(fetch).getMockImplementation()!;
    vi.mocked(fetch).mockImplementation(async (input, init) => {
      if (String(input).endsWith("/runs/run")) {
        FakeWebSocket.instances[0]!.emitMessage({
          type: "event",
          channel: "history_import",
          event: status === "completed" ? "history_import.completed" : "history_import.updated",
          data: { ...run, status, fetched: 50 },
        });
        return Response.json(wire, { headers: { "Retry-After": "2" } });
      }
      if (String(input).includes("/history-imports/runs")) return Response.json({ items: [wire] });
      return ticket(input, init);
    });
    const wrapper = ({ children }: { children: ReactNode }) => (
      <QueryClientProvider client={client}>{children}</QueryClientProvider>
    );
    const { result } = renderHook(
      view === "personal"
        ? () => useHistoryImportRun("run").data
        : () => useAdminHistoryImportRuns().data?.[0],
      { wrapper },
    );
    await act(async () => {
      await vi.advanceTimersByTimeAsync(1);
    });
    expect(result.current).toMatchObject({
      status,
      terminal: status === "completed",
      cancelable: status === "running",
      fetched: 50,
      retryAfterMs: 2000,
    });
  });

  it("applies import progress only to the current authority's known run", async () => {
    setProfileId("primary");
    mockState.profile = { id: "primary", has_pin: false };
    const client = new QueryClient();
    const key = historyImportKeys.run("run");
    const current = [...key, adminImportScope()];
    const other = [...key, "another-session"];
    const run = {
      id: "run",
      user_id: 1,
      profile_id: "primary",
      status: "running",
      fetched: 25,
      terminal: false,
      cancelable: false,
      retryAfterMs: 2000,
      location: "/api/v2/history-imports/runs/run",
    };
    client.setQueryData(current, run);
    const history = [...historyImportKeys.runs(), adminImportScope()];
    client.setQueryData(history, [run]);
    client.setQueryData(other, run);
    await renderProvider(client);
    await act(async () => {
      FakeWebSocket.instances[0]!.emitMessage({
        type: "event",
        channel: "history_import",
        event: "history_import.completed",
        data: {
          id: "run",
          user_id: 1,
          profile_id: "primary",
          status: "completed",
          fetched: 50,
          warnings: null,
          unmatched_samples: null,
        },
      });
    });
    expect(client.getQueryData(current)).toEqual({
      ...run,
      status: "completed",
      fetched: 50,
      terminal: true,
      warnings: [],
      unmatched_samples: [],
    });
    expect(client.getQueryData(other)).toEqual(run);
    expect(client.getQueryData(history)).toEqual([client.getQueryData(current)]);
    expect(client.getQueryData(key)).toBeUndefined();
    expect(
      client.getQueryData([...adminKeys.historyImportAdminRun("run"), adminImportScope()]),
    ).toBeUndefined();
  });

  it("keeps completion before the start response identifies a new run", async () => {
    setProfileId("primary");
    mockState.profile = { id: "primary", has_pin: false };
    const client = new QueryClient();
    await renderProvider(client);
    const { result } = renderHook(() => useCreateHistoryImportRun(), {
      wrapper: ({ children }) => (
        <QueryClientProvider client={client}>{children}</QueryClientProvider>
      ),
    });
    const key = [...historyImportKeys.run("new"), adminImportScope()];
    const run = { id: "new", user_id: 1, profile_id: "primary" };
    const location = "/api/v2/history-imports/runs/new";
    vi.mocked(fetch).mockImplementationOnce(async () => {
      FakeWebSocket.instances[0]!.emitMessage({
        type: "event",
        channel: "history_import",
        event: "history_import.completed",
        data: { ...run, status: "completed", fetched: 50 },
      });
      expect(client.getQueryData(key)).toBeUndefined();
      return Response.json(
        { ...run, user_id: "1", status: "queued", fetched: 0, terminal: false },
        { status: 202, headers: { Location: location } },
      );
    });
    await act(async () => {
      await result.current.mutateAsync({ profile_id: "primary", source: "plex" });
    });
    expect(client.getQueryData(key)).toMatchObject({
      status: "completed",
      terminal: true,
      fetched: 50,
      location,
    });
  });

  it("still polls the personal monitor while stale progress keeps arriving", async () => {
    setProfileId("primary");
    mockState.profile = { id: "primary", has_pin: false };
    const client = new QueryClient({ defaultOptions: { queries: { staleTime: 120000 } } });
    const run = {
      id: "run",
      user_id: 1,
      profile_id: "primary",
      status: "running",
      fetched: 50,
      terminal: false,
      retryAfterMs: 2000,
    };
    const key = [...historyImportKeys.run("run"), adminImportScope()];
    client.setQueryData(key, run);
    await renderProvider(client);
    const ticket = vi.mocked(fetch).getMockImplementation()!;
    vi.mocked(fetch).mockImplementation(async (input, init) =>
      String(input).endsWith("/runs/run")
        ? Response.json({ ...run, user_id: "1", status: "completed", terminal: true })
        : ticket(input, init),
    );
    renderHook(() => useHistoryImportRun("run"), {
      wrapper: ({ children }) => (
        <QueryClientProvider client={client}>{children}</QueryClientProvider>
      ),
    });
    await act(async () => {
      for (const fetched of [20, 30, 40]) {
        await vi.advanceTimersByTimeAsync(600);
        FakeWebSocket.instances[0]!.emitMessage({
          type: "event",
          channel: "history_import",
          event: "history_import.updated",
          data: { ...run, fetched },
        });
      }
      await vi.advanceTimersByTimeAsync(201);
    });
    expect(client.getQueryData(key)).toMatchObject({ status: "completed" });
  });

  it("polls a sibling import even while progress events keep arriving", async () => {
    setProfileId("primary");
    mockState.profile = { id: "primary", has_pin: false };
    const client = new QueryClient();
    const scope = adminImportScope();
    const run = {
      id: "run",
      user_id: 2,
      profile_id: "child",
      status: "running",
      terminal: false,
      fetched: 25,
      retryAfterMs: 2000,
    };
    const sibling = { ...run, id: "sibling" };
    client.setQueryData([...adminKeys.historyImportAdminRun(run.id), scope], run);
    client.setQueryData([...adminKeys.historyImportAdminRuns({}), scope], {
      pages: [{ items: [run, sibling] }],
      pageParams: [undefined],
    });
    function Runs() {
      const { data } = useAdminHistoryImportRuns();
      return (
        <div>
          {data?.[0]?.fetched} {data?.[1]?.status}
        </div>
      );
    }
    const { view } = await renderProvider(client, <Runs />);
    const ticket = vi.mocked(fetch).getMockImplementation()!;
    vi.mocked(fetch).mockImplementation(async (input, init) =>
      String(input).includes("/admin/history-imports/runs")
        ? Response.json({
            items: [
              { ...run, fetched: 28, terminal: true, status: "completed" },
              { ...sibling, terminal: true, status: "cancelled" },
            ],
          })
        : ticket(input, init),
    );
    for (const fetched of [26, 27, 28]) {
      await act(async () => {
        await vi.advanceTimersByTimeAsync(800);
        FakeWebSocket.instances[0]!.emitMessage({
          type: "event",
          channel: "history_import",
          event: "history_import.updated",
          data: { ...run, fetched },
        });
        await vi.advanceTimersByTimeAsync(1);
      });
      expect(view.container.textContent).toBe(fetched + " running");
    }
    await act(async () => {
      await vi.advanceTimersByTimeAsync(500);
    });
    expect(view.container.textContent).toBe("28 cancelled");
  });

  it("updates matching admin import rows and detail without losing monitor metadata", async () => {
    setProfileId("primary");
    mockState.profile = { id: "primary", has_pin: false };
    const client = new QueryClient();
    const scope = adminImportScope();
    const detail = [...adminKeys.historyImportAdminRun("run"), scope];
    const list = adminKeys.historyImportAdminRuns({ source_id: 1 });
    const run = {
      id: "run",
      user_id: 2,
      profile_id: "child",
      status: "running",
      fetched: 25,
      terminal: false,
      cancelable: true,
      played_since: "2026-01-01",
      retryAfterMs: 2000,
    };
    const pages = { pages: [{ items: [] }, { items: [run] }], pageParams: [undefined, "next"] };
    client.setQueryData(detail, run);
    client.setQueryData([...list, scope], pages);
    client.setQueryData([...list, "other"], pages);
    const { result } = renderHook(() => useAdminHistoryImportRuns(1), {
      wrapper: ({ children }) => (
        <QueryClientProvider client={client}>{children}</QueryClientProvider>
      ),
    });
    await renderProvider(client);
    await act(async () => {
      FakeWebSocket.instances[0]!.emitMessage({
        type: "event",
        channel: "history_import",
        event: "history_import.cancelled",
        data: {
          id: "run",
          user_id: 2,
          profile_id: "child",
          status: "cancelled",
          fetched: 50,
          error_message: "cancelled",
        },
      });
    });
    const updated = {
      ...run,
      status: "cancelled",
      fetched: 50,
      terminal: true,
      cancelable: false,
      warnings: [],
      unmatched_samples: [],
    };
    expect(client.getQueryData(detail)).toEqual(updated);
    await act(async () => {
      await vi.advanceTimersByTimeAsync(1);
    });
    expect(result.current.data).toEqual([updated]);
    expect(client.getQueryData([...list, "other"])).toEqual(pages);
  });

  it("preserves an admin requeue and cancellation capability on late running events", async () => {
    setProfileId("primary");
    mockState.profile = { id: "primary", has_pin: false };
    const client = new QueryClient();
    const key = [...adminKeys.historyImportAdminRun("run"), adminImportScope()];
    const run = {
      id: "run",
      user_id: 2,
      profile_id: "child",
      started_at: "2026-01-01T00:00:00Z",
      fetched: 25,
      terminal: false,
      cancelable: true,
    };
    await renderProvider(client);
    for (const status of ["queued", "canceling"]) {
      client.setQueryData(key, { ...run, status });
      await act(async () => {
        FakeWebSocket.instances[0]!.emitMessage({
          type: "event",
          channel: "history_import",
          event: "history_import.updated",
          data: { ...run, status: "running" },
        });
      });
      expect.soft(client.getQueryData(key)).toMatchObject({ status, cancelable: true });
    }
  });

  it("does not roll back import progress, cancellation or a terminal result on late events", async () => {
    setProfileId("primary");
    mockState.profile = { id: "primary", has_pin: false };
    const client = new QueryClient();
    const key = [...historyImportKeys.run("run"), adminImportScope()];
    const run = {
      id: "run",
      user_id: 1,
      profile_id: "primary",
      status: "running",
      fetched: 25,
      terminal: false,
      cancelable: false,
    };
    client.setQueryData(key, run);
    await renderProvider(client);
    const emit = async (status: string, fetched: number) =>
      act(async () => {
        FakeWebSocket.instances[0]!.emitMessage({
          type: "event",
          channel: "history_import",
          event: "history_import.updated",
          data: { ...run, status, fetched },
        });
      });
    await emit("running", 50);
    await emit("running", 25);
    expect(client.getQueryData(key)).toMatchObject({ status: "running", fetched: 50 });
    client.setQueryData(key, { ...run, status: "canceling" });
    await emit("running", 50);
    expect(client.getQueryData(key)).toMatchObject({
      status: "canceling",
      fetched: 50,
      cancelable: false,
    });
    await emit("completed", 75);
    await emit("running", 75);
    expect(client.getQueryData(key)).toMatchObject({
      status: "completed",
      terminal: true,
      fetched: 75,
    });
  });

  it("applies import progress only to the current authority's known run", async () => {
    setProfileId("primary");
    mockState.profile = { id: "primary", has_pin: false };
    const client = new QueryClient();
    const key = historyImportKeys.run("run");
    const current = [...key, adminImportScope()];
    const other = [...key, "another-session"];
    const run = {
      id: "run",
      user_id: 1,
      profile_id: "primary",
      status: "running",
      fetched: 25,
      terminal: false,
      cancelable: false,
      retryAfterMs: 2000,
      location: "/api/v2/history-imports/runs/run",
    };
    client.setQueryData(current, run);
    const history = [...historyImportKeys.runs(), adminImportScope()];
    client.setQueryData(history, [run]);
    client.setQueryData(other, run);
    await renderProvider(client);
    await act(async () => {
      FakeWebSocket.instances[0]!.emitMessage({
        type: "event",
        channel: "history_import",
        event: "history_import.completed",
        data: {
          id: "run",
          user_id: 1,
          profile_id: "primary",
          status: "completed",
          fetched: 50,
          warnings: null,
          unmatched_samples: null,
        },
      });
    });
    expect(client.getQueryData(current)).toEqual({
      ...run,
      status: "completed",
      fetched: 50,
      terminal: true,
      warnings: [],
      unmatched_samples: [],
    });
    expect(client.getQueryData(other)).toEqual(run);
    expect(client.getQueryData(history)).toEqual([client.getQueryData(current)]);
    expect(client.getQueryData(key)).toBeUndefined();
    expect(
      client.getQueryData([...adminKeys.historyImportAdminRun("run"), adminImportScope()]),
    ).toBeUndefined();
  });

  it("does not roll back import progress, cancellation or a terminal result on late events", async () => {
    setProfileId("primary");
    mockState.profile = { id: "primary", has_pin: false };
    const client = new QueryClient();
    const key = [...historyImportKeys.run("run"), adminImportScope()];
    const run = {
      id: "run",
      user_id: 1,
      profile_id: "primary",
      status: "running",
      fetched: 25,
      terminal: false,
      cancelable: false,
    };
    client.setQueryData(key, run);
    await renderProvider(client);
    const emit = async (status: string, fetched: number) =>
      act(async () => {
        FakeWebSocket.instances[0]!.emitMessage({
          type: "event",
          channel: "history_import",
          event: "history_import.updated",
          data: { ...run, status, fetched },
        });
      });
    await emit("running", 50);
    await emit("running", 25);
    expect(client.getQueryData(key)).toMatchObject({ status: "running", fetched: 50 });
    client.setQueryData(key, { ...run, status: "canceling" });
    await emit("running", 50);
    expect(client.getQueryData(key)).toMatchObject({
      status: "canceling",
      fetched: 50,
      cancelable: false,
    });
    await emit("completed", 75);
    await emit("running", 75);
    expect(client.getQueryData(key)).toMatchObject({
      status: "completed",
      terminal: true,
      fetched: 75,
    });
  });

  describe("hidden page", () => {
    const catchUp = { type: "active", predicate: expect.any(Function) };

    function setPage({ visible, frozen = false }: { visible: boolean; frozen?: boolean }) {
      mockState.pageActivity = {
        ...mockState.pageActivity,
        isVisible: visible,
        isFrozen: frozen,
        canPollDashboard: visible && !frozen && mockState.pageActivity.isFocused,
        canApplyRealtimeUpdates: visible && !frozen,
      };
    }

    // Mounts the provider; `show` flips page visibility and re-renders.
    async function mount(queryClient = new QueryClient()) {
      const refetchQueries = vi.spyOn(queryClient, "refetchQueries").mockResolvedValue(undefined);
      const { rerender } = await renderProvider(queryClient);
      const show = (visible: boolean, frozen = false) =>
        act(async () => {
          setPage({ visible, frozen });
          rerender();
        });
      return { refetchQueries, rerender, show };
    }

    it("closes the socket after the grace period and catches up once on return", async () => {
      const { refetchQueries, show } = await mount();
      const socket = FakeWebSocket.instances[0]!;
      const hiddenAt = Date.now();

      await show(false);
      await act(async () => {
        vi.advanceTimersByTime(HIDDEN_EVENTS_SOCKET_GRACE_MS);
      });
      expect(socket.readyState).toBe(FakeWebSocket.CLOSED);
      // Leave the clock behind so only the closed socket can ask for the catch-up.
      vi.setSystemTime(hiddenAt);

      await show(true);
      expect(FakeWebSocket.instances).toHaveLength(2);
      expect(refetchQueries).toHaveBeenCalledTimes(1);
      expect(refetchQueries).toHaveBeenCalledWith(catchUp);
      expect(mockState.refreshAccount).toHaveBeenCalledTimes(1);
    });

    it("catches up on return when the socket drops while the tab is hidden", async () => {
      const { refetchQueries, show } = await mount();

      await show(false);
      await act(async () => {
        FakeWebSocket.instances[0]!.emitClose();
        vi.advanceTimersByTime(1_000);
      });
      // The usual reconnect still runs during the grace period.
      expect(FakeWebSocket.instances).toHaveLength(2);
      expect(refetchQueries).not.toHaveBeenCalled();

      await show(true);
      expect(refetchQueries).toHaveBeenCalledTimes(1);
      expect(refetchQueries).toHaveBeenCalledWith(catchUp);
      expect(FakeWebSocket.instances).toHaveLength(2);
    });

    it("drops a pending catch-up when the account signs out while hidden", async () => {
      const signedInUser = mockState.user;
      const { refetchQueries, rerender, show } = await mount();
      try {
        await show(false);
        await act(async () => {
          vi.advanceTimersByTime(HIDDEN_EVENTS_SOCKET_GRACE_MS);
        });
        await act(async () => {
          (mockState as { user: unknown }).user = null;
          rerender();
        });
        await show(true);
        await act(async () => {
          mockState.user = signedInUser;
          rerender();
        });
        expect(refetchQueries).not.toHaveBeenCalled();
        expect(mockState.refreshAccount).not.toHaveBeenCalled();
      } finally {
        mockState.user = signedInUser;
      }
    });
  });

  describe("access changes", () => {
    const libraries = libraryKeys.user("none");
    const detail = catalogKeys.itemDetail("movie-1");
    const collections = collectionKeys.list();
    const requests = requestKeys.status();

    async function renderWithAccessData() {
      const queryClient = new QueryClient();
      for (const key of [libraries, detail, collections, requests]) {
        queryClient.setQueryData(key, {});
      }
      await renderProvider(queryClient);
      return queryClient;
    }

    function invalidated(queryClient: QueryClient) {
      return [libraries, detail, collections, requests].map(
        (key) => queryClient.getQueryState(key)?.isInvalidated,
      );
    }

    it.each([
      ["the access_changed frame and close code", true],
      ["the close code alone", false],
    ])("refetches access-dependent data and reconnects at once on %s", async (_, frame) => {
      const queryClient = await renderWithAccessData();
      const socket = FakeWebSocket.instances[0]!;

      await act(async () => {
        if (frame) socket.emitMessage({ type: "access_changed" });
        socket.emitClose(EVENTS_ACCESS_CHANGED_CLOSE_CODE);
      });
      expect(invalidated(queryClient)).toEqual([true, true, true, true]);
      expect(mockState.refreshAccount).toHaveBeenCalledTimes(1);

      // A fresh ticket carries the new access; no backoff before minting it.
      await act(async () => {
        vi.advanceTimersByTime(0);
      });
      expect(FakeWebSocket.instances).toHaveLength(2);
    });

    it("drops offscreen picker cards across a socket gap and keeps the usual backoff", async () => {
      // No jitter taken off: the first reconnect waits the whole second.
      const random = vi.spyOn(Math, "random").mockReturnValue(0);
      onTestFinished(() => random.mockRestore());
      const queryClient = await renderWithAccessData();
      const picker = tasteSeedItemsKey(captureProfileRequestContext());
      queryClient.setQueryData(picker, { pages: ["before the drop"] });

      await act(async () => {
        FakeWebSocket.instances[0]!.emitClose();
      });
      expect(queryClient.getQueryData(picker)).toBeUndefined();
      expect(invalidated(queryClient)).toEqual([false, false, false, false]);
      expect(mockState.refreshAccount).not.toHaveBeenCalled();

      await act(async () => FakeWebSocket.instances[0]!.emitClose());
      await reconnect(1);
      expect(texts(), "after a gap").toEqual(dropped);

      load();
      await act(async () => {
        FakeWebSocket.instances[1]!.emitMessage({ type: "hello" });
        FakeWebSocket.instances[1]!.emitMessage({ type: "access_changed" });
        FakeWebSocket.instances[1]!.emitClose(EVENTS_ACCESS_CHANGED_CLOSE_CODE);
      });
      expect(FakeWebSocket.instances).toHaveLength(2);
      queryClient.setQueryData(picker, { pages: ["during the gap"] });
      await act(async () => FakeWebSocket.instances[1]!.onopen?.());
      expect(queryClient.getQueryData(picker)).toBeUndefined();
    });

    it.each([
      ["credential_invalid", EVENTS_CREDENTIAL_INVALID_CLOSE_CODE, 30_000, 1],
      ["authority_unavailable", EVENTS_AUTHORITY_UNAVAILABLE_CLOSE_CODE, 5_000, 0],
    ])("waits before reconnecting after %s", async (_, code, delay, refreshes) => {
      await renderWithAccessData();

      await act(async () => {
        FakeWebSocket.instances[0]!.emitClose(code);
      });
      expect(mockState.refreshAccount).toHaveBeenCalledTimes(refreshes);

      await act(async () => {
        vi.advanceTimersByTime(delay - 1);
      });
      expect(FakeWebSocket.instances).toHaveLength(1);
      await act(async () => {
        vi.advanceTimersByTime(1);
      });
      expect(FakeWebSocket.instances).toHaveLength(2);
    });
  });

  describe("context split", () => {
    it("does not re-render channel or action consumers when connectionState transitions", async () => {
      const queryClient = new QueryClient();
      const onChannelRender = vi.fn();
      const onActionsRender = vi.fn<(actions: RealtimeEventsActionsContextValue) => void>();
      const onStateRender = vi.fn();
      const onCombinedRender = vi.fn();

      function ChannelConsumer({ onRender }: { onRender: () => void }) {
        useEventChannel("catalog");
        onRender();
        return null;
      }

      function ActionsConsumer({
        onRender,
      }: {
        onRender: (actions: RealtimeEventsActionsContextValue) => void;
      }) {
        onRender(useRealtimeEventsActions());
        return null;
      }

      function StateConsumer({ onRender }: { onRender: () => void }) {
        const connectionState = useRealtimeConnectionState();
        onRender();
        return <span data-testid="connection-state">{connectionState}</span>;
      }

      function CombinedConsumer({ onRender }: { onRender: () => void }) {
        const { connectionState } = useRealtimeEvents();
        onRender();
        return <span data-testid="combined-state">{connectionState}</span>;
      }

      const { view } = await renderProvider(
        queryClient,
        <>
          <ChannelConsumer onRender={onChannelRender} />
          <ActionsConsumer onRender={onActionsRender} />
          <StateConsumer onRender={onStateRender} />
          <CombinedConsumer onRender={onCombinedRender} />
        </>,
      );

      expect(view.getByTestId("connection-state").textContent).toBe("connecting");
      expect(view.getByTestId("combined-state").textContent).toBe("connecting");
      expect(onChannelRender).toHaveBeenCalledTimes(1);
      expect(onActionsRender).toHaveBeenCalledTimes(1);
      expect(onStateRender).toHaveBeenCalledTimes(1);
      expect(onCombinedRender).toHaveBeenCalledTimes(1);

      const socket = FakeWebSocket.instances[0]!;
      await act(async () => {
        socket.readyState = FakeWebSocket.OPEN;
        socket.onopen?.();
      });

      expect(view.getByTestId("connection-state").textContent).toBe("live");
      expect(view.getByTestId("combined-state").textContent).toBe("live");
      expect(onChannelRender).toHaveBeenCalledTimes(1);
      expect(onActionsRender).toHaveBeenCalledTimes(1);
      expect(onStateRender).toHaveBeenCalledTimes(2);
      expect(onCombinedRender).toHaveBeenCalledTimes(2);

      await act(async () => {
        socket.emitClose();
      });

      expect(view.getByTestId("connection-state").textContent).toBe("disconnected");
      expect(view.getByTestId("combined-state").textContent).toBe("disconnected");
      expect(onChannelRender).toHaveBeenCalledTimes(1);
      expect(onActionsRender).toHaveBeenCalledTimes(1);
      expect(onStateRender).toHaveBeenCalledTimes(3);
      expect(onCombinedRender).toHaveBeenCalledTimes(3);

      await act(async () => {
        await vi.advanceTimersByTimeAsync(1_000);
      });

      expect(view.getByTestId("connection-state").textContent).toBe("connecting");
      expect(view.getByTestId("combined-state").textContent).toBe("connecting");
      expect(onChannelRender).toHaveBeenCalledTimes(1);
      expect(onActionsRender).toHaveBeenCalledTimes(1);
      expect(onStateRender).toHaveBeenCalledTimes(4);
      expect(onCombinedRender).toHaveBeenCalledTimes(4);
    });

    it("observes current connectionState in awaitAdminJob without changing its identity", async () => {
      setProfileId("profile-1");
      mockState.profile = { id: "profile-1", has_pin: false, is_primary: true } as never;

      const ticket = vi.mocked(fetch).getMockImplementation()!;
      const polledJobIds: string[] = [];
      vi.mocked(fetch).mockImplementation(async (input, init) => {
        const match = String(input).match(/\/api\/v2\/admin\/jobs\/([^/?]+)$/);
        if (!match) return ticket(input, init);
        polledJobIds.push(match[1]!);
        return new Response(
          JSON.stringify({
            id: match[1]!,
            kind: "item_refresh",
            state: "succeeded",
            created_at: "2026-11-15T00:00:00Z",
          }),
          { headers: { "Content-Type": "application/json" } },
        );
      });

      const queryClient = new QueryClient();
      const onActionsRender = vi.fn<(actions: RealtimeEventsActionsContextValue) => void>();

      function ActionsConsumer({
        onRender,
      }: {
        onRender: (actions: RealtimeEventsActionsContextValue) => void;
      }) {
        onRender(useRealtimeEventsActions());
        return null;
      }

      await renderProvider(queryClient, <ActionsConsumer onRender={onActionsRender} />);
      expect(onActionsRender).toHaveBeenCalledTimes(1);
      const stableAwaitAdminJob = onActionsRender.mock.calls[0]![0].awaitAdminJob;

      // Transition to live: awaitAdminJob waits for the WebSocket event instead of polling.
      const socket = FakeWebSocket.instances[0]!;
      await act(async () => {
        socket.readyState = FakeWebSocket.OPEN;
        socket.onopen?.();
      });
      expect(onActionsRender).toHaveBeenCalledTimes(1);

      const liveJobPromise = stableAwaitAdminJob("job-live");
      await act(async () => {
        socket.emitMessage({
          type: "event",
          channel: "jobs",
          event: "job.completed",
          data: {
            id: "job-live",
            job_type: "item_refresh",
            status: "completed",
            requested_at: "2026-11-15T00:00:00Z",
          },
        });
      });
      await expect(liveJobPromise).resolves.toMatchObject({
        id: "job-live",
        status: "completed",
      });
      expect(polledJobIds).toEqual([]);

      // Transition to disconnected: the same awaitAdminJob reference falls back to polling.
      await act(async () => {
        socket.emitClose();
      });
      expect(onActionsRender).toHaveBeenCalledTimes(1);

      const offlineJobPromise = stableAwaitAdminJob("job-offline");
      await act(async () => {
        await vi.advanceTimersByTimeAsync(100);
      });
      await expect(offlineJobPromise).resolves.toMatchObject({
        id: "job-offline",
        status: "completed",
      });
      expect(polledJobIds).toEqual(["job-offline"]);
    });
  });
});
