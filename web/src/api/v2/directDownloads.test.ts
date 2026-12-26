import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { setAccessToken, setProfileId, setProfileToken } from "@/api/client";
import { DownloadLimitError, launchDirectDownload } from "./directDownloads";
import { pendingResponse } from "./pendingFetch.test-support";

const LINK_URL = "/api/v2/direct-download?file_id=42&dl=link-token";
const LINK_PATH = "/api/v2/direct-download/links";

let createObjectURL: ReturnType<typeof vi.spyOn>;

/** The minted link the server hands back for the preflight. */
function mintResponse(): Response {
  return new Response(
    JSON.stringify({
      url: LINK_URL,
      proxy_url: "/api/v2/direct-download-proxy?file_id=42&dl=link-token",
      expires_at: "2026-01-01T00:30:00Z",
    }),
    { status: 200, headers: { "Content-Type": "application/json" } },
  );
}

/**
 * Stubs fetch for the two-step preparation: the link mint answers first, and
 * every other request is the caller's probe.
 */
function stubFetch(probe: (init?: RequestInit) => Response | Promise<Response>) {
  const fetch = vi.fn((input: RequestInfo | URL, init?: RequestInit) =>
    String(input).includes(LINK_PATH) ? Promise.resolve(mintResponse()) : probe(init),
  );
  vi.stubGlobal("fetch", fetch);
  return fetch;
}

beforeEach(() => {
  setAccessToken("original-account-token");
  setProfileId("profile-one");
  setProfileToken("pin-one");
  // The transfer is the browser's own navigation; preparation must never mint
  // an object URL because there is nothing here to revoke.
  createObjectURL = vi
    .spyOn(URL, "createObjectURL")
    .mockImplementation(() => "blob:never") as ReturnType<typeof vi.spyOn>;
});

afterEach(() => {
  vi.unstubAllGlobals();
  vi.restoreAllMocks();
  setAccessToken(null);
  setProfileId(null);
  setProfileToken(null);
});

describe("direct download preflight", () => {
  it("mints a link, ranged-probes it, and returns the save link", async () => {
    const fetch = stubFetch(
      () =>
        new Response(null, {
          status: 206,
          headers: { "Content-Disposition": `attachment; filename="Movie.mp4"` },
        }),
    );

    const download = await prepareDirectDownload(42, () => true, new AbortController().signal);

    // Two requests: the profile-bound link, then a ranged preflight. The
    // transfer is the link's own navigation, not an awaited fetch.
    expect(fetch).toHaveBeenCalledTimes(2);

    const [mintUrl, mintInit] = fetch.mock.calls[0]!;
    expect(String(mintUrl)).toContain("/api/v2/direct-download/links");
    expect(mintInit?.method).toBe("POST");
    expect(JSON.parse(String(mintInit?.body))).toEqual({ file_id: "42" });
    const headers = new Headers(mintInit?.headers);
    expect(headers.get("X-Profile-Id")).toBe("profile-one");
    expect(headers.get("X-Profile-Token")).toBe("pin-one");

    expect(fetch.mock.calls[1]).toEqual([LINK_URL, { method: "HEAD", cache: "no-store" }]);
    expect(click).toHaveBeenCalledTimes(1);
    const href = (click.mock.instances[0] as HTMLAnchorElement).getAttribute("href");
    expect(href).toBe(LINK_URL);
    expect(href).not.toContain("original-account-token");
  });
  it("says the account reached its download limit instead of opening a refused link", async () => {
    const refusal = { type: "rate_limited", title: "Rate limited", status: 429 };
    vi.stubGlobal(
      "fetch",
      vi.fn<typeof globalThis.fetch>().mockResolvedValueOnce(
        new Response(JSON.stringify(refusal), {
          status: 429,
          headers: { "Content-Type": "application/problem+json", "Retry-After": "30" },
        }),
      ),
    );
    await expect(launchDirectDownload(42, () => true)).rejects.toThrow(DownloadLimitError);
    expect(click).not.toHaveBeenCalled();
  });
  // The link check runs after the mint and the probe check after the HEAD
  // probe; each stage refuses every kind of authority change.
  it.each([
    ["link", "account"],
    ["link", "closed"],
    ["probe", "profile"],
    ["probe", "pin"],
  ] as const)("refuses a late %s after %s authority changes", async (stage, kind) => {
    const late = pendingResponse();
    const fetch = vi.fn<typeof globalThis.fetch>();
    if (stage === "link") fetch.mockReturnValue(late.promise);
    else fetch.mockResolvedValueOnce(linkResponse()).mockReturnValueOnce(late.promise);
    vi.stubGlobal("fetch", fetch);
    let current = true;
    const pending = launchDirectDownload(42, () => current);
    await vi.waitFor(() => expect(fetch).toHaveBeenCalledTimes(stage === "link" ? 1 : 2));
    if (kind === "account") setAccessToken("replacement");
    if (kind === "profile") setProfileId("profile-two");
    if (kind === "pin") setProfileToken("pin-two");
    if (kind === "closed") current = false;
    late.finish(stage === "link" ? linkResponse() : new Response(null, { status: 200 }));
    await expect(pending).rejects.toThrow();
    expect(createObjectURL).not.toHaveBeenCalled();
  });
  it("does not navigate or replay a refused probe", async () => {
    const fetch = vi
      .fn<typeof globalThis.fetch>()
      .mockResolvedValueOnce(linkResponse())
      .mockResolvedValueOnce(new Response(null, { status: 403 }));
    vi.stubGlobal("fetch", fetch);
    await expect(launchDirectDownload(42, () => true)).rejects.toThrow();
    expect(fetch).toHaveBeenCalledTimes(2);
    expect(createObjectURL).not.toHaveBeenCalled();
  });

  it("carries the problem code and a refresh prompt for a stale file_id", async () => {
    stubFetch(
      () =>
        new Response(
          JSON.stringify({
            type: "https://siloserver.org/docs/api/v2/problems/file_unavailable",
            title: "File unavailable",
            status: 404,
            detail: "This file is no longer available",
          }),
          { status: 404, headers: { "Content-Type": "application/problem+json" } },
        ),
    );
    const pending = prepareDirectDownload(42, () => true, new AbortController().signal);
    await expect(pending).rejects.toMatchObject({
      status: 404,
      code: "file_unavailable",
      message: "This version is no longer available. Refresh the list to see current versions.",
    });
  });

  it("keeps the denial text for a file-level access refusal", async () => {
    stubFetch(
      () =>
        new Response(
          JSON.stringify({
            type: "https://siloserver.org/docs/api/v2/problems/file_access_denied",
            title: "File access denied",
            status: 403,
          }),
          { status: 403, headers: { "Content-Type": "application/problem+json" } },
        ),
    );
    await expect(
      prepareDirectDownload(42, () => true, new AbortController().signal),
    ).rejects.toMatchObject({
      status: 403,
      code: "file_access_denied",
      message: "You do not have access to this file.",
    });
  });

  it("classifies a stale refusal as needing a version refresh and a denial as not", () => {
    expect(isStaleFileError(new DirectDownloadError(404, "x", "file_unavailable"))).toBe(true);
    // A bare 404 on the direct URL has the same corrective action.
    expect(isStaleFileError(new DirectDownloadError(404, "x"))).toBe(true);
    expect(isStaleFileError(new DirectDownloadError(403, "x", "file_access_denied"))).toBe(false);
    expect(isStaleFileError(new Error("network"))).toBe(false);
  });
});
