import type { ReactNode } from "react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, cleanup, render, waitFor } from "@testing-library/react";
import { MemoryRouter } from "react-router";
import { afterEach, describe, expect, it, vi, beforeEach } from "vitest";
import { setAccessToken, setProfileId } from "@/api/client";
import { installPolicyStorageMocks } from "@/pages/admin-policy/policyTestUtils";
import type { ItemDetail } from "@/api/types";
import EpisodeContent from "./EpisodeContent";
import { makeFileVersion, makeItemDetail } from "./itemDetail.test-support";

const actionBarProps = vi.hoisted(() => ({ value: null as unknown }));

vi.mock("@/pages/watchtogether/DetailWatchTogether", () => ({
  useDetailWatchTogether: () => ({ menu: undefined, sheet: null }),
  useSeriesDetailWatchTogether: () => ({ menu: undefined, sheet: null }),
}));
vi.mock("@/hooks/useAuth", () => ({
  useAuth: () => ({ user: null }),
  useOptionalAuth: () => ({ user: null }),
}));

vi.mock("@/hooks/queries/qualityPreference", () => ({
  // The resolution cap comes from the settings contract; these tests render
  // without a QueryClient, so the hook stands in for the resolved answer.
  useQualityPreference: (fallback?: string | null) => fallback ?? null,
}));

vi.mock("@/hooks/useCurrentProfile", () => ({
  useCurrentProfile: () => ({ profile: null }),
}));

vi.mock("@/hooks/useOnViewTranslation", () => ({
  useOnViewTranslation: () => ({ translating: false, onTranslate: undefined }),
}));

vi.mock("@/playback/watchPlaybackContext", () => ({
  useWatchPlaybackController: () => ({ startPlayback: vi.fn() }),
}));

vi.mock("@/hooks/queries/admin/markers", () => ({
  useAdminMarkerCapabilities: () => ({ data: undefined }),
  useMarkerDetectionKinds: () => undefined,
}));

vi.mock("@/hooks/queries/admin/libraries", () => ({
  useLibraryCapabilities: () => ({ data: undefined }),
}));

vi.mock("@/hooks/queries/items", () => ({
  useRedetectItemMarkers: () => ({ mutate: vi.fn(), isPending: false }),
  useRedetectEpisodeIntro: () => ({ mutate: vi.fn(), isPending: false }),
  useRefreshItemMetadata: () => ({ mutate: vi.fn(), isPending: false }),
  useWatchedStateMutation: () => ({ mutate: vi.fn(), isPending: false }),
}));

vi.mock("@/hooks/queries/ratings", () => ({
  useRating: () => ({ data: { rating: 3, rated_at: "2026-03-22T00:00:00Z" } }),
  useSetRating: vi.fn(),
  useDeleteRating: vi.fn(),
}));

vi.mock("@/hooks/queries/subtitles", () => ({
  useDeleteSubtitlePreference: () => ({ mutate: vi.fn() }),
  useSetSubtitlePreference: () => ({ mutate: vi.fn() }),
}));

vi.mock("@/components/CastCarousel", () => ({
  default: () => <div />,
}));

vi.mock("@/components/EditMetadataDialog", () => ({
  default: () => <div />,
}));

vi.mock("@/components/DownloadVersionPicker", () => ({
  default: () => <div />,
}));

vi.mock("@/hooks/useEpisodeSpoilerPrefs", () => ({
  useEpisodeSpoilerPrefs: () => ({ hideImages: false, hideOverviews: false }),
}));

vi.mock("./DetailHero", () => ({
  default: ({ actions }: { actions?: ReactNode }) => <div>{actions}</div>,
}));

vi.mock("./components/MetadataBadges", () => ({
  default: () => <div />,
}));

vi.mock("./components/QualityBadges", () => ({
  default: () => <div />,
}));

vi.mock("./components/ScoreRow", () => ({
  default: () => <div />,
}));

vi.mock("./components/SubtitleSearchDialog", () => ({
  default: () => <div />,
}));

vi.mock("./components/HeroCrewLine", () => ({
  default: () => <div />,
}));

vi.mock("./components/useCatchUpAction", () => ({
  useCatchUpAction: () => ({ actions: {}, dialog: null }),
}));

vi.mock("./components/ActionBar", () => ({
  default: (props: Record<string, unknown>) => {
    actionBarProps.value = props;
    return <div />;
  },
}));

function makeEpisodeItem(overrides: Partial<ItemDetail> = {}) {
  return makeItemDetail("episode", {
    title: "Pilot",
    overview: "Episode overview",
    runtime: 42,
    content_rating: "TV-14",
    series_id: "series-1",
    series_title: "Example Series",
    season_number: 1,
    episode_number: 1,
    air_date: "2024-01-01",
    versions: [makeFileVersion({ duration: 2520 })],
    ...overrides,
  });
}

describe("EpisodeContent", () => {
  describe("pre-play track choices", () => {
    const tracks = [
      {
        language: "en",
        codec: "eac3",
        channels: 6,
        layout: "5.1",
        title: "English",
        default: true,
      },
      { language: "ja", codec: "aac", channels: 2, layout: "stereo", embedded_title: "Japanese" },
      { language: "und", codec: "ac3", channels: 2 },
    ];
    type AudioProps = {
      audioSelectionMode: string;
      explicitAudioTrackIndex: number | null;
      onSelectAudioTrack: (index: number) => void;
      onResetAudioSelection: () => void;
    };
    const actionBar = () => actionBarProps.value as unknown as AudioProps;

    function stubWrites(respond: (call: number) => Promise<Response>) {
      const requests: { method: string; path: string; body: unknown }[] = [];
      const fetchMock = vi.fn<typeof fetch>(async (url, init) => {
        const path = new URL(String(url), "http://silo.test").pathname;
        // The page also runs the version liveness check on mount. This test
        // covers the order of the preference writes, so the liveness read
        // answers empty and stays out of the recorded sequence.
        if (!path.startsWith("/api/v2/audio-prefs/")) {
          return jsonResponse({ results: [] });
        }
        requests.push({
          method: init?.method ?? "GET",
          path,
          body: init?.body ? JSON.parse(String(init.body)) : undefined,
        });
        return respond(requests.length);
      });
      vi.stubGlobal("fetch", fetchMock);
      return requests;
    }

    function renderWithTracks() {
      const versions = [makeFileVersion({ audio_tracks: tracks })];
      const client = new QueryClient({ defaultOptions: { mutations: { retry: false } } });
      render(
        <QueryClientProvider
          client={new QueryClient({ defaultOptions: { mutations: { retry: false } } })}
        >
          <MemoryRouter initialEntries={["/item/episode-1"]}>
            <EpisodeContent
              series={makeItemDetail("series")}
              item={makeEpisodeItem({ versions })}
            />
          </MemoryRouter>
        </QueryClientProvider>,
      );
    }

    beforeEach(() => {
      installPolicyStorageMocks();
      setAccessToken("account");
      setProfileId("profile-1");
    });
    afterEach(() => {
      cleanup();
      vi.unstubAllGlobals();
    });

    it("saves picks for the series and forgets them on Auto, in the order chosen", async () => {
      let releaseFirst!: () => void;
      const firstHeld = new Promise<void>((resolve) => (releaseFirst = resolve));
      const requests = stubWrites(async (call) => {
        if (call === 1) await firstHeld;
        return new Response(null, { status: 204 });
      });
      renderWithTracks();

      act(() => actionBar().onSelectAudioTrack(1));
      act(() => actionBar().onResetAudioSelection());
      act(() => actionBar().onSelectAudioTrack(2));
      await waitFor(() => expect(requests).toHaveLength(1));
      // Auto and the second pick wait for the first pick to land.
      await act(async () => {});
      expect(requests).toHaveLength(1);
      releaseFirst();
      await waitFor(() => expect(requests).toHaveLength(3));

      expect(requests).toEqual([
        {
          method: "PUT",
          path: "/api/v2/audio-prefs/series-1",
          body: {
            audio_track_index: 1,
            audio_language: "ja",
            track_signature: {
              language: "ja",
              embedded_title: "Japanese",
              codec: "aac",
              layout: "stereo",
              channels: 2,
            },
          },
        },
        { method: "DELETE", path: "/api/v2/audio-prefs/series-1", body: undefined },
        {
          method: "PUT",
          path: "/api/v2/audio-prefs/series-1",
          // An undetermined track sets no series language.
          body: {
            audio_track_index: 2,
            track_signature: { language: "und", codec: "ac3", channels: 2 },
          },
        },
      ]);
      expect(actionBar()).toMatchObject({
        audioSelectionMode: "explicit",
        explicitAudioTrackIndex: 2,
      });
    });
  });

  describe("version liveness", () => {
    beforeEach(() => {
      installPolicyStorageMocks();
      setAccessToken("account");
      setProfileId("profile-1");
    });
    afterEach(() => {
      cleanup();
      vi.unstubAllGlobals();
    });

    it("checks the item page's versions through v2 and never the retired v1 route", async () => {
      const requests: { path: string; method: string; body?: unknown }[] = [];
      const fetchMock = vi.fn<typeof fetch>(async (url, init) => {
        const path = new URL(String(url), "http://silo.test").pathname;
        requests.push({
          path,
          method: init?.method ?? "GET",
          body: typeof init?.body === "string" ? JSON.parse(init.body) : undefined,
        });
        return jsonResponse({ results: [] });
      });
      vi.stubGlobal("fetch", fetchMock);

      render(
        <QueryClientProvider client={new QueryClient()}>
          <MemoryRouter initialEntries={["/item/episode-1"]}>
            <EpisodeContent
              item={makeEpisodeItem({
                versions: [
                  makeFileVersion({
                    file_id: 11,
                    container: "virtual",
                    file_path: "virtual://movie/tt1?result=all",
                  }),
                ],
              })}
            />
          </MemoryRouter>
        </QueryClientProvider>,
      );

      await waitFor(() =>
        expect(requests.some((request) => request.path === "/api/v2/catalog/versions/check")).toBe(
          true,
        ),
      );

      const checkRequests = requests.filter((request) =>
        request.path.endsWith("/catalog/versions/check"),
      );
      // The liveness check names the row set; the detail page also runs the
      // cheap playability pass, which carries the client block and skips the
      // provider resolution.
      const livenessRequest = checkRequests.find(
        (request) =>
          (request.body as { playability_only?: boolean } | undefined)?.playability_only !== true,
      );
      expect(livenessRequest).toMatchObject({
        path: "/api/v2/catalog/versions/check",
        method: "POST",
        body: { file_ids: ["11"] },
      });
      // The playability pass waits for the capability probe to settle, so it
      // may land after the liveness request.
      await waitFor(() =>
        expect(
          requests.some(
            (request) =>
              request.path.endsWith("/catalog/versions/check") &&
              (request.body as { playability_only?: boolean } | undefined)?.playability_only ===
                true,
          ),
        ).toBe(true),
      );
      expect(requests.some((request) => request.path.startsWith("/api/v1/"))).toBe(false);
    });
  });
});
