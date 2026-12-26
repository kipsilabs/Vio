import { afterEach, describe, expect, it, vi } from "vitest";

import type { PlayerConfig } from "./context/PlayerConfigContext";
import { PlayerFetchError } from "./player-fetch";
import { playerV2 } from "./player-v2";

const config: PlayerConfig = {
  apiBaseUrl: "/api/v2",
  getAccessToken: () => "token-1",
  getProfileId: () => "profile-1",
  getDeviceId: () => "web-player-device",
};

afterEach(() => {
  vi.unstubAllGlobals();
});

describe("playerV2", () => {
  it("sends the player's credentials and the typed body to the v2 route", async () => {
    const fetchMock = vi.fn(async () => new Response(null, { status: 204 }));
    vi.stubGlobal("fetch", fetchMock);

    await expect(
      playerV2(config, "PUT /api/v2/subtitle-prefs/{series_id}", {
        path: { series_id: "series/1" },
        body: { subtitle_track_index: -1, subtitle_mode: "off" },
      }),
    ).resolves.toBeUndefined();

    expect(fetchMock).toHaveBeenCalledWith(
      "/api/v2/subtitle-prefs/series%2F1",
      expect.objectContaining({
        method: "PUT",
        body: JSON.stringify({ subtitle_track_index: -1, subtitle_mode: "off" }),
        headers: expect.objectContaining({
          Accept: "application/json",
          "Content-Type": "application/json",
          Authorization: "Bearer token-1",
          "X-Profile-Id": "profile-1",
          "X-Silo-Device-Id": "web-player-device",
        }),
      }),
    );
  });

  it("surfaces a validation problem's field details instead of its generic detail", async () => {
    vi.stubGlobal(
      "fetch",
      vi.fn(
        async () =>
          new Response(
            JSON.stringify({
              type: "https://siloserver.org/docs/api/v2/problems/validation_failed",
              title: "Validation failed",
              status: 422,
              detail: "The request did not pass validation; see errors.",
              errors: [
                {
                  location: "body",
                  code: "invalid",
                  detail:
                    "credits marker: credits must start at or after 32:30, in the end-credits window",
                },
              ],
            }),
            { status: 422, headers: { "Content-Type": "application/problem+json" } },
          ),
      ),
    );

    const failure = await playerV2(config, "PUT /api/v2/markers/files/{file_id}", {
      path: { file_id: "2" },
      body: { credits: { start_seconds: 94, end_seconds: 112 } },
    }).catch((err: unknown) => err);

    expect(failure).toMatchObject({
      status: 422,
      code: "validation_failed",
      message: "credits marker: credits must start at or after 32:30, in the end-credits window",
    });
  });
});

it("sends subtitle multipart bytes once without a JSON content type", async () => {
  const fetchMock = vi.fn(
    async () =>
      new Response(JSON.stringify({ subtitle: { id: "7", media_file_id: "42" } }), { status: 200 }),
  );
  vi.stubGlobal("fetch", fetchMock);
  const file = new File(["synthetic subtitle"], "synthetic.en.srt", {
    type: "application/octet-stream",
  });
  await playerV2(config, "POST /api/v2/subtitles/upload", {
    form: { media_file_id: "42", file, language_override: "true", language: "fr" },
  });
  expect(fetchMock).toHaveBeenCalledTimes(1);
  const [url, init] = fetchMock.mock.calls[0] as unknown as [string, RequestInit];
  expect(url).toBe("/api/v2/subtitles/upload");
  expect(new Headers(init.headers).get("Content-Type")).toBeNull();
  expect(new Headers(init.headers).get("Authorization")).toBe("Bearer token-1");
  expect(init.body).toBeInstanceOf(FormData);
  const form = init.body as FormData;
  expect(form.get("file")).toBe(file);
  expect(form.get("language_override")).toBe("true");
  expect(form.get("media_file_id")).toBe("42");
});

it("sends an operation's own headers and exposes the response metadata", async () => {
  const fetchMock = vi.fn(
    async () =>
      new Response(JSON.stringify({ subtitle: { id: "7" } }), {
        status: 200,
        headers: { ETag: '"rev-4"' },
      }),
  );
  vi.stubGlobal("fetch", fetchMock);
  let etag: string | null = null;

  await playerV2(config, "PUT /api/v2/subtitles/stored/{id}/timing", {
    path: { id: "7" },
    headers: { "If-Match": '"rev-3"' },
    body: { offset_ms: 0, scale: 1 },
    onResponse: (response) => {
      etag = response.headers.get("ETag");
    },
  });

  expect(fetchMock).toHaveBeenCalledWith(
    "/api/v2/subtitles/stored/7/timing",
    expect.objectContaining({
      method: "PUT",
      headers: expect.objectContaining({
        "If-Match": '"rev-3"',
        Authorization: "Bearer token-1",
      }),
    }),
  );
  expect(etag).toBe('"rev-4"');

  // A reverse proxy answers with its own HTML page when the server is down or
  // misrouted; that page must never become text the player shows.
  const proxyPage = "<html><body><h1>502 Bad Gateway</h1><hr>nginx</body></html>";

  it("keeps a proxy's HTML error page out of the error message", async () => {
    vi.stubGlobal(
      "fetch",
      vi.fn(
        async () =>
          new Response(proxyPage, {
            status: 502,
            statusText: "Bad Gateway",
            headers: { "Content-Type": "text/html" },
          }),
      ),
    );

    const failure = await playerV2(config, "PUT /api/v2/subtitle-prefs/{series_id}", {
      path: { series_id: "series-1" },
      body: { subtitle_track_index: 0 },
    }).catch((err: unknown) => err);

    expect(failure).toBeInstanceOf(PlayerFetchError);
    expect(failure).toMatchObject({
      status: 502,
      code: undefined,
      message: t("web.player.error.requestFailed"),
      rawBody: proxyPage,
    });
  });
});
