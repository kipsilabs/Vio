import { describe, expect, it } from "vitest";

import type { Profile, WatchDetail } from "@/api/types";

import WatchRoute from "./WatchRoute";
import {
  createWatchRouteRequest,
  buildWatchHref,
  buildWatchPageProps,
  buildWatchRouteRequest,
  parseWatchHref,
} from "./watchRouteHelpers";

const profile = {
  id: "profile-1",
  name: "Main",
  avatar: "avatar-1",
  has_pin: false,
  is_child: false,
  is_primary: true,
  max_content_rating: "pg-13",
  quality_preference: "auto",
  language: "en",
  subtitle_language: "fr",
  subtitle_mode: "off",
  show_forced_subtitles: false,
  auto_skip_intro: false,
  auto_skip_credits: false,
  library_restrictions_enabled: false,
  allowed_library_ids: null,
  max_playback_quality: "4k",
  created_at: "2026-03-23T00:00:00Z",
  updated_at: "2026-03-23T00:00:00Z",
} satisfies Profile;

function makeRequest(search = "") {
  return buildWatchRouteRequest("movie-1", new URLSearchParams(search));
}

function makeWatchDetail(overrides: Partial<WatchDetail> = {}): WatchDetail {
  return {
    content_id: "movie-1",
    type: "movie",
    title: "Spirited Away",
    overview: "Overview",
    versions: [],
    subtitles: [],
    intro: null,
    credits: null,
    ...overrides,
  };
}

describe("buildWatchRouteRequest", () => {
  it("reads the start of a jump from t and keeps it in the href and the request key", () => {
    const jump = makeRequest("fileId=42&t=88.4");

    expect(jump.startSeconds).toBe(88.4);
    expect(buildWatchHref(jump)).toBe("/watch/movie-1?fileId=42&t=88.4");
    // A second jump in the same file must restart the request.
    expect(jump.requestKey).not.toBe(makeRequest("fileId=42&t=120").requestKey);
    expect(jump.requestKey).not.toBe(makeRequest("fileId=42").requestKey);
  });

  it("reads the line a jump was started for from line, and keeps it in the href and the request key", () => {
    const jump = makeRequest("fileId=42&t=88.4&line=90.4");

    expect(jump.lineSeconds).toBe(90.4);
    expect(buildWatchHref(jump)).toBe("/watch/movie-1?fileId=42&t=88.4&line=90.4");
    // The same start for another line is another request.
    expect(jump.requestKey).not.toBe(makeRequest("fileId=42&t=88.4&line=91").requestKey);
    expect(jump.requestKey).not.toBe(makeRequest("fileId=42&t=88.4").requestKey);
    // Plain jumps and plain plays name no line.
    expect(makeRequest("fileId=42&t=88.4").lineSeconds).toBeUndefined();
    expect(buildWatchHref(makeRequest("fileId=42&t=88.4"))).toBe("/watch/movie-1?fileId=42&t=88.4");
    for (const bad of ["-5", "soon", ""]) {
      expect(makeRequest(`t=88.4&line=${bad}`).lineSeconds).toBeUndefined();
    }
  });

  it("keeps a jump to the very start and ignores a start that is not a time", () => {
    expect(makeRequest("t=0").startSeconds).toBe(0);
    expect(buildWatchHref(makeRequest("t=0"))).toBe("/watch/movie-1?t=0");
    expect(makeRequest("t=-5").startSeconds).toBeUndefined();
    expect(makeRequest("t=soon").startSeconds).toBeUndefined();
    expect(makeRequest("t=").startSeconds).toBeUndefined();
  });
});

  it("treats an explicit pick as a different request from an Auto start", () => {
    // Two starts for the same row are not the same request: one may be
    // replaced by the server, the other may not.
    const explicit = createWatchRouteRequest({
      contentId: "movie-1",
      fileId: 42,
      explicitFileSelection: true,
    });
    const auto = createWatchRouteRequest({ contentId: "movie-1", fileId: 42 });

    expect(explicit.requestKey).not.toBe(auto.requestKey);
  });

  it("keeps a shuffle in the watch href and the request key", () => {
    const shuffled = makeRequest("shuffle=shuffle-1");

    const started = createWatchRouteRequest({
      contentId: "movie-1",
      fileId: 42,
      startSeconds: 88.4,
      lineSeconds: 90.4,
    });
    expect(syncRouteRequest).toHaveBeenCalledTimes(1);
    expect(syncRouteRequest.mock.calls[0]?.[0]).toMatchObject({
      startSeconds: 88.4,
      lineSeconds: 90.4,
    });
    expect(syncRouteRequest.mock.calls[0]?.[0].requestKey).toBe(started.requestKey);
  });
});

describe("buildWatchPageProps", () => {
  it("forwards a pick the navigation carried", () => {
    const props = buildWatchPageProps({
      request: createWatchRouteRequest({
        contentId: "movie-1",
        fileId: 42,
        explicitFileSelection: true,
      }),
      item: makeWatchDetail(),
      currentProfile: profile,
    });

    expect(props.explicitFileSelection).toBe(true);
  });

  it("leaves an Auto start substitutable", () => {
    const props = buildWatchPageProps({
      request: createWatchRouteRequest({ contentId: "movie-1", fileId: 42 }),
      item: makeWatchDetail(),
      currentProfile: profile,
    });

    expect(props.explicitFileSelection).toBe(false);
  });

  // A reload keeps the remembered row but loses the navigation that carried
  // why the row was chosen; the store's standing is what the watch page has
  // left to tell a pick from an Auto start.
  it("derives the pick from the remembered row after a reload", () => {
    const props = buildWatchPageProps({
      request: createWatchRouteRequest({ contentId: "movie-1", fileId: 42 }),
      item: makeWatchDetail(),
      currentProfile: profile,
      requestedFileId: 42,
      requestedVersionExplicit: true,
    });

    expect(props.explicitFileSelection).toBe(true);
  });

  it("does not pin the remembered row when the viewer did not name it", () => {
    const props = buildWatchPageProps({
      request: createWatchRouteRequest({ contentId: "movie-1", fileId: 42 }),
      item: makeWatchDetail(),
      currentProfile: profile,
      requestedFileId: 42,
      requestedVersionExplicit: false,
    });

    expect(props.explicitFileSelection).toBe(false);
  });

  it("does not pin a remembered row this request does not play", () => {
    const props = buildWatchPageProps({
      request: createWatchRouteRequest({ contentId: "movie-1", fileId: 42 }),
      item: makeWatchDetail(),
      currentProfile: profile,
      requestedFileId: 7,
      requestedVersionExplicit: true,
    });

    expect(props.explicitFileSelection).toBe(false);
  });

  it("forwards the watch detail's virtual ranking to the player", () => {
    const virtualRanking = {
      profile_label: "4K HDR",
      source: "profile" as const,
      criteria: [
        { attribute: "score", direction: "desc" as const },
        { attribute: "resolution", direction: "desc" as const },
      ],
    };
    const props = buildWatchPageProps({
      request: makeRequest(),
      item: makeWatchDetail({ virtual_ranking: virtualRanking }),
      currentProfile: profile,
    });

    expect(props.virtualRanking).toEqual(virtualRanking);
  });

  it("leaves the virtual ranking absent for local content", () => {
    const props = buildWatchPageProps({
      request: makeRequest(),
      item: makeWatchDetail(),
      currentProfile: profile,
    });

    expect(props.virtualRanking).toBeUndefined();
  });

  it("keeps the empty playback variants identity stable across builds", () => {
    const build = () =>
      buildWatchPageProps({
        request: makeRequest(),
        item: makeWatchDetail(),
        currentProfile: profile,
      });

    expect(build().playbackVariants).toBe(build().playbackVariants);
  });

  it("prefers effective subtitle defaults from watch detail over raw profile values", () => {
    const props = buildWatchPageProps({
      request: makeRequest(),
      item: makeWatchDetail({
        effective_subtitle_language: "en",
        effective_subtitle_mode: "always",
        effective_show_forced_subtitles: true,
      }),
      currentProfile: profile,
    });

    expect(props).toMatchObject({
      preferredSubtitleLanguage: "en",
      subtitleMode: "always",
      showForcedSubtitles: true,
    });
  }

  it.each([
    ["leaves a part to the server", "fileId=11", 21, 0, false],
    ["leaves the last played part to the server", "", 21, 0, false],
    ["resumes a single file at the saved position", "fileId=31", 21, 155, false],
  ] as const)("%s", (_name, query, lastFileId, initialPosition, forceInitialPosition) => {
    const props = buildWatchPageProps({
      request: makeRequest(query),
      item: splitDetail(lastFileId),
      currentProfile: profile,
    });
    expect(props).toMatchObject({ initialPosition, forceInitialPosition });
  });

  it.each([
    ["with nothing saved", "", 0, 11],
    ["resuming without a file", "", 155, undefined],
    ["restarting a file the viewer named", "restart=1&fileId=21", 155, 21],
  ] as const)("opens the first part when %s", (_name, query, saved, fileId) => {
    const item = splitDetail(21);
    item.user_data!.position_seconds = saved;
    const props = buildWatchPageProps({
      request: makeRequest(query),
      item,
      currentProfile: profile,
    });
    expect(props.fileId).toBe(fileId);
  });

  // The player refreshes the detail its page reads, whichever file it starts.
  it.each([
    ["the last played single file", "restart=1", 31, undefined, undefined],
    ["the first part", "restart=1", 21, 11, undefined],
    ["a file the viewer named", "restart=1&fileId=21", 11, 21, 21],
  ] as const)(
    "keys its refreshes by the page's file when starting %s",
    (_name, query, last, fileId, detailFileId) => {
      const props = buildWatchPageProps({
        request: makeRequest(query),
        item: splitDetail(last),
        currentProfile: profile,
      });
      expect(props).toMatchObject({ fileId, detailFileId });
    },
  );

  it("starts the next part at zero on handoff and resumes it after reload", () => {
    const request = createWatchRouteRequest({
      contentId: "movie-1",
      fileId: 21,
      startNextPart: true,
    });
    const item = splitDetail(11);
    expect(buildWatchPageProps({ request, item, currentProfile: profile })).toMatchObject({
      fileId: 21,
      initialPosition: 0,
      forceInitialPosition: true,
    });
    const reloaded = parseWatchHref(buildWatchHref(request))!;
    expect(reloaded.requestKey).toBe(request.requestKey);
    expect(buildWatchPageProps({ request: reloaded, item, currentProfile: profile })).toMatchObject(
      { fileId: 21, forceInitialPosition: false },
    );
  });

  it("defaults showForcedSubtitles to true when both watch detail and profile omit it", () => {
    const props = buildWatchPageProps({
      request: makeRequest(),
      item: makeWatchDetail(),
      currentProfile: { ...profile, show_forced_subtitles: undefined },
    });

    expect(props).toMatchObject({
      showForcedSubtitles: true,
    });
  });

  it("falls back to effective version hints when there is no item-specific resume", () => {
    const props = buildWatchPageProps({
      request: makeRequest(),
      item: makeWatchDetail({
        effective_subtitle_language: "en",
        effective_subtitle_mode: "always",
        effective_show_forced_subtitles: true,
      }),
      currentProfile: profile,
    });

    expect(props).toMatchObject({
      preferredSubtitleLanguage: "en",
      subtitleMode: "always",
      showForcedSubtitles: true,
    });
  });

  it("prefers item-specific resume hints over effective series version hints", () => {
    const props = buildWatchPageProps({
      request: makeRequest(),
      item: makeWatchDetail({
        effective_version_resolution: "1080p",
        effective_version_hdr: false,
        effective_version_codec_video: "h264",
        user_data: {
          played: false,
          is_in_progress: true,
          position_seconds: 120,
          duration_seconds: 3600,
          last_file_id: 77,
          last_resolution: "2160p",
          last_hdr: true,
          last_codec_video: "hevc",
        },
      }),
      currentProfile: profile,
    });

    expect(props).toMatchObject({
      resumeHints: {
        lastFileId: 77,
        lastResolution: "2160p",
        lastHDR: true,
        lastCodecVideo: "hevc",
      },
    });
  });

  it("prefers the device's requested row over the server's last-played substitute", () => {
    const props = buildWatchPageProps({
      request: makeRequest(),
      item: makeWatchDetail({
        user_data: {
          played: false,
          is_in_progress: true,
          position_seconds: 120,
          duration_seconds: 3600,
          last_file_id: 77,
          last_resolution: "2160p",
        },
      }),
      currentProfile: profile,
      requestedFileId: 88,
    });

    expect(props).toMatchObject({
      resumeHints: {
        lastFileId: 88,
        lastResolution: "2160p",
      },
    });
  });

  it("forces a session-scoped restart when restart=1 is present", () => {
    const props = buildWatchPageProps({
      request: makeRequest("restart=1"),
      item: makeWatchDetail({
        user_data: {
          played: false,
          is_in_progress: true,
          position_seconds: 480,
          duration_seconds: 3600,
        },
      }),
      currentProfile: profile,
    });

    expect(props).toMatchObject({
      initialPosition: 0,
      forceInitialPosition: true,
    });
  });

  it("hands the player the line a jump was started for, and no line for any other start", () => {
    const item = makeWatchDetail();
    const jump = buildWatchPageProps({
      request: makeRequest("fileId=42&t=88.4&line=90.4"),
      item,
      currentProfile: profile,
    });
    const plain = buildWatchPageProps({
      request: makeRequest("fileId=42&t=88.4"),
      item,
      currentProfile: profile,
    });

    expect(jump).toMatchObject({ initialPosition: 88.4, lineSeconds: 90.4 });
    expect(plain.lineSeconds).toBeUndefined();
  });

  it.each([88.4, 0])(
    "starts a jump to %s seconds there even when the title has a saved resume point",
    (startSeconds) => {
      const props = buildWatchPageProps({
        request: makeRequest(`fileId=42&t=${startSeconds}`),
        item: makeWatchDetail({
          user_data: {
            played: false,
            is_in_progress: true,
            position_seconds: 480,
            duration_seconds: 3600,
          },
        }),
        currentProfile: profile,
      });

      expect(props).toMatchObject({
        initialPosition: startSeconds,
        forceInitialPosition: true,
      });
    },
  );
});
