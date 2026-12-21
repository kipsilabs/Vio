import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { createMemoryRouter, RouterProvider } from "react-router";
import { afterEach, expect, it, vi } from "vitest";
import { catalogKeys } from "@/hooks/queries/keys";
import type { ItemDetail as ItemDetailData } from "@/api/types";
import ItemDetail from "./index";
import { makeItemDetail } from "./itemDetail.test-support";

vi.mock("@/hooks/useAuth", () => ({
  useAuth: () => ({ user: null }),
  useOptionalAuth: () => null,
}));
vi.mock("embla-carousel-react", () => ({ default: () => [null, undefined] }));
vi.mock("@/playback/watchPlaybackContext", async (original) => ({
  ...(await original<typeof import("@/playback/watchPlaybackContext")>()),
  useWatchPlaybackController: () => ({}),
}));
vi.mock("@/pages/watchtogether/DetailWatchTogether", () => ({
  useDetailWatchTogether: () => ({}),
  useSeriesDetailWatchTogether: () => ({}),
}));

afterEach(() => {
  vi.unstubAllGlobals();
});

/** Seeds one series with two seasons and two episodes, and opens its first episode. */
async function openSeries() {
  vi.stubGlobal(
    "ResizeObserver",
    class {
      observe() {}
      unobserve() {}
      disconnect() {}
    },
  );
  // Every read the page still needs stays in flight: the test drives the cache.
  vi.stubGlobal("fetch", () => new Promise(() => {}));
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Infinity } },
  });
  const series = makeItemDetail("series", {
    title: "Coast",
    play_content_id: "e2",
    backdrop_url: "/coast.jpg",
  });
  const seasons = [1, 2].map((season) => ({
    content_id: "s" + season,
    season_number: season,
    episode_count: 2,
    title: "",
  }));
  const episodes = [1, 2].map((episode) =>
    makeItemDetail("episode", {
      content_id: "e" + episode,
      title: "Journey " + episode,
      series_id: series.content_id,
      series_title: "Coast",
      season_number: 1,
      episode_number: episode,
      poster_url: "/journey-" + episode + ".jpg",
    }),
  );
  const season = makeItemDetail("season", {
    content_id: "s1",
    season_number: 1,
    series_id: series.content_id,
    series_title: "Coast",
    episode_count: 2,
    backdrop_url: "/coast-season.jpg",
  });
  client.setQueryData(catalogKeys.itemDetail(series.content_id), series);
  client.setQueryData(catalogKeys.seriesSeasons(series.content_id), { seasons });
  client.setQueryData(catalogKeys.seasonEpisodes(series.content_id, 1), { episodes });
  client.setQueryData(catalogKeys.itemDetail("e1"), episodes[0]);
  const router = createMemoryRouter([{ path: "/item/:id", element: <ItemDetail /> }], {
    initialEntries: [
      {
        pathname: "/item/e1",
        state: {
          parentSeasonHref: "/item/s1",
          parentSeasonLabel: "Season 1",
          episodeSeriesId: series.content_id,
        },
      },
    ],
  });
  render(
    <QueryClientProvider client={client}>
      <RouterProvider router={router} />
    </QueryClientProvider>,
  );
  const first = await screen.findByRole("heading", { name: /Journey 1/ }, { timeout: 4000 });
  return { first, client, router, episodes, season };
}

function statusText() {
  return screen
    .queryAllByRole("status")
    .map((node) => node.textContent)
    .join("");
}

it("keeps the artwork and the episode row mounted while switching episodes", async () => {
  const { first, client, episodes } = await openSeries();
  const art = document.querySelector('img[src="/journey-1.jpg"]');
  const next = screen.getByText("Journey 2");
  fireEvent.click(next);
  // The previous episode is inert under the new URL, still on screen.
  await waitFor(() => expect(first.closest("[inert]")).not.toBeNull());
  expect(next.closest("a")?.getAttribute("aria-current")).toBe("page");
  expect(statusText()).toBe("Loading item details");
  expect(art?.isConnected).toBe(true);
  client.setQueryData(catalogKeys.itemDetail("e2"), episodes[1]);
  const second = await screen.findByRole("heading", { name: /Journey 2/ });
  expect(second.closest("[inert]")).toBeNull();
  expect(statusText()).toBe("");
});

it("keeps the series artwork while a season loads from its card", async () => {
  const { client, router, season } = await openSeries();
  // Back to the series page, which owns the season cards.
  await act(() => router.navigate("/item/series-1", { state: { episodeSeriesId: "series-1" } }));
  const seriesSeasons = await screen.findByRole("region", { name: "Seasons and episodes" });
  const art = document.querySelector('img[src="/coast.jpg"]');
  fireEvent.click(within(seriesSeasons).getAllByRole("link", { name: /Season 1/ })[0]!);
  // The series page stays behind the season URL until the season read lands.
  await waitFor(() => expect(seriesSeasons.closest("[inert]")).not.toBeNull());
  expect(art?.isConnected).toBe(true);
  client.setQueryData(catalogKeys.itemDetail("s1"), season as ItemDetailData);
  await screen.findByRole("region", { name: "Season episodes" });
  expect(screen.queryByRole("region", { name: "Seasons and episodes" })).toBeNull();
});
