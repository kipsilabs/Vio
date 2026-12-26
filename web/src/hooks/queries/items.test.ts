import { beforeEach, describe, expect, it, vi } from "vitest";

const mocks = vi.hoisted(() => ({
  cancelItemDetailQueries: vi.fn(),
  toastError: vi.fn(),
  updateCatalogItemDetail: vi.fn(),
  useMutation: vi.fn(),
  useQueryClient: vi.fn(),
}));

vi.mock("@tanstack/react-query", async () => {
  const actual =
    await vi.importActual<typeof import("@tanstack/react-query")>("@tanstack/react-query");

  return {
    ...actual,
    useMutation: (...args: unknown[]) => mocks.useMutation(...args),
    useQueryClient: () => mocks.useQueryClient(),
  };
});

vi.mock("./mediaSurfaceRefresh", () => ({
  cancelItemDetailQueries: (...args: unknown[]) => mocks.cancelItemDetailQueries(...args),
  dropInactiveWatchDetail: vi.fn(),
  invalidateMediaSurfaceQueries: vi.fn(),
  scheduleMediaSurfaceInvalidation: vi.fn(),
  updateCatalogItemDetail: (...args: unknown[]) => mocks.updateCatalogItemDetail(...args),
}));

vi.mock("sonner", () => ({
  toast: { error: (...args: unknown[]) => mocks.toastError(...args) },
}));

import { useWatchedStateMutation } from "./items";

type WatchedMutationOptions = {
  onMutate?: (nextPlayed: boolean) => Promise<unknown>;
  onError?: (error: unknown, nextPlayed: boolean, context?: unknown) => void;
};

describe("item query helpers", () => {
  beforeEach(() => {
    mocks.cancelItemDetailQueries.mockReset();
    mocks.cancelItemDetailQueries.mockResolvedValue(undefined);
    mocks.toastError.mockReset();
    mocks.updateCatalogItemDetail.mockReset();
    mocks.useMutation.mockReset();
    mocks.useMutation.mockImplementation((options: unknown) => ({
      ...(options as object),
      mutate: vi.fn(),
    }));
    mocks.useQueryClient.mockReset();
    mocks.useQueryClient.mockReturnValue({});
  });

  it("optimistically flips played state and reverts only that field on failure", async () => {
    const queryClient = {};
    mocks.useQueryClient.mockReturnValue(queryClient);
    let finishCancellation!: () => void;
    mocks.cancelItemDetailQueries.mockReturnValueOnce(
      new Promise<void>((resolve) => {
        finishCancellation = resolve;
      }),
    );
    useWatchedStateMutation({ content_id: "series-1", type: "series" });
    const options = mocks.useMutation.mock.calls[
      mocks.useMutation.mock.calls.length - 1
    ]?.[0] as WatchedMutationOptions;

    const updating = options.onMutate?.(true);
    expect(mocks.cancelItemDetailQueries).toHaveBeenCalledWith(queryClient, "series-1");
    expect(mocks.updateCatalogItemDetail).not.toHaveBeenCalled();
    finishCancellation();
    await updating;
    expect(mocks.updateCatalogItemDetail).toHaveBeenCalledWith(
      expect.anything(),
      "series-1",
      expect.any(Function),
    );

    // The updater must set played without dropping the other user_state flags.
    const updater = mocks.updateCatalogItemDetail.mock.calls[0]?.[2] as (
      detail: Record<string, unknown>,
    ) => Record<string, unknown>;
    expect(
      updater({
        user_data: { played: false },
        user_state: { played: false, is_favorite: true, in_watchlist: false },
      }),
    ).toMatchObject({
      user_data: { played: true },
      user_state: { played: true, is_favorite: true, in_watchlist: false },
    });

    // Reverting restores only this mutation's own field, so a concurrent
    // favorite/watchlist toggle's optimistic state survives the failure.
    options.onError?.(new Error("boom"), true);
    const revert = mocks.updateCatalogItemDetail.mock.calls[1]?.[2] as (
      detail: Record<string, unknown>,
    ) => Record<string, unknown>;
    expect(
      revert({
        user_data: { played: true },
        user_state: { played: true, is_favorite: true, in_watchlist: true },
      }),
    ).toMatchObject({
      user_data: { played: false },
      user_state: { played: false, is_favorite: true, in_watchlist: true },
    });
    expect(mocks.toastError).toHaveBeenCalledWith("boom");
  });

  it("keeps a rewatch watched when marking it watched again fails", async () => {
    mocks.cancelItemDetailQueries.mockResolvedValueOnce(undefined);
    useWatchedStateMutation({ content_id: "movie-1", type: "movie", user_data: { played: true } });
    const options = mocks.useMutation.mock.calls[
      mocks.useMutation.mock.calls.length - 1
    ]?.[0] as WatchedMutationOptions;

    const context = await options.onMutate?.(true);
    options.onError?.(new Error("boom"), true, context);
    const revert = mocks.updateCatalogItemDetail.mock.calls.at(-1)?.[2] as (
      detail: Record<string, unknown>,
    ) => Record<string, unknown>;
    expect(
      revert({ user_data: { played: true }, user_state: { played: true, is_favorite: false } }),
    ).toMatchObject({ user_data: { played: true }, user_state: { played: true } });
  });
});

describe("useWatchDetail caching", () => {
  beforeEach(() => {
    mocks.v2.mockReset();
    mocks.v2.mockResolvedValue({ content_id: "movie-1", versions: [], subtitles: [] });
  });

  function wrapperFor(client: QueryClient) {
    return ({ children }: { children: ReactNode }) =>
      createElement(QueryClientProvider, { client }, children);
  }

  it("reuses cached watch detail when remounting within the stale window", async () => {
    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    mocks.v2.mockResolvedValue({ content_id: "movie-1", versions: [], subtitles: [] });
    const wrapper = wrapperFor(client);

    const first = renderHook(() => useWatchDetail("movie-1", 7, 1), { wrapper });
    await waitFor(() => expect(first.result.current.isSuccess).toBe(true));
    expect(mocks.v2).toHaveBeenCalledTimes(1);

    // Navigating detail -> player -> back remounts the query. A cache entry
    // inside the 30s stale window must be reused instead of refetched.
    first.unmount();
    const second = renderHook(() => useWatchDetail("movie-1", 7, 1), { wrapper });
    await waitFor(() => expect(second.result.current.isSuccess).toBe(true));

    expect(mocks.v2).toHaveBeenCalledTimes(1);
  });

  it("dedupes concurrent watch detail fetches onto one network request", async () => {
    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    let resolveApi: (value: unknown) => void = () => {};
    mocks.v2.mockImplementation(
      () =>
        new Promise((resolve) => {
          resolveApi = resolve;
        }),
    );

    // The same options WatchPage's fetchQuery call sites and useWatchDetail
    // build: one query key means react-query coalesces the in-flight fetch.
    const options = {
      queryKey: itemKeys.watchDetail("movie-1", 1),
      queryFn: () => fetchWatchDetail("movie-1", 7, 1),
      staleTime: 30_000,
    };
    const first = client.fetchQuery(options);
    const second = client.fetchQuery(options);

    await vi.waitFor(() => expect(mocks.v2).toHaveBeenCalledTimes(1));
    resolveApi({ content_id: "movie-1", versions: [], subtitles: [] });
    await Promise.all([first, second]);

    expect(mocks.v2).toHaveBeenCalledTimes(1);
  });

  it("reads one watch detail per item when the preferred file changes", async () => {
    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    mocks.v2.mockResolvedValue({ content_id: "movie-1", versions: [], subtitles: [] });
    const wrapper = wrapperFor(client);

    // The player and the page name the same title with different preferred
    // files as the session resolves one. `file_id` is a server-side preference,
    // not a different payload, so both reads share one cache entry.
    const first = renderHook(() => useWatchDetail("movie-1", 7, 1), { wrapper });
    await waitFor(() => expect(first.result.current.isSuccess).toBe(true));

    const second = renderHook(() => useWatchDetail("movie-1", 9, 1), { wrapper });
    await waitFor(() => expect(second.result.current.isSuccess).toBe(true));

    expect(mocks.v2).toHaveBeenCalledTimes(1);
  });
});
