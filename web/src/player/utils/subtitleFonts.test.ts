import { describe, expect, it, vi } from "vitest";
import {
  fontBundleCacheKey,
  loadSubtitleFontBundle,
  loadSubtitleFontBundleResult,
} from "./subtitleFonts";

describe("fontBundleCacheKey", () => {
  it("shares one key for every track of the same file", () => {
    const english =
      "/api/v1/stream/x/subtitles/8/fonts?embedded_stream_index=2&file_id=7&token=abc";
    const french =
      "/api/v1/stream/x/subtitles/10/fonts?embedded_stream_index=3&file_id=7&token=xyz";
    expect(fontBundleCacheKey(english)).toBe("file:7");
    expect(fontBundleCacheKey(french)).toBe("file:7");
  });
});

describe("loadSubtitleFallbackFontData", () => {
  afterEach(() => {
    vi.unstubAllGlobals();
    vi.useRealTimers();
  });

  async function sliceOf(language: string, content: string) {
    const font = fallbackFontForSubtitle(language, content)!;
    const [slice] = (await fallbackFontUrlsForSubtitle(font, content)).slice(font.urls.length);
    return { font, slice };
  }

  it("stops waiting for a slice that never answers", async () => {
    const content = ass(["♪ 你好"]);
    const { font, slice } = await sliceOf("zh-Hant", content);
    vi.useFakeTimers();
    vi.stubGlobal(
      "fetch",
      vi.fn((url: string) =>
        url === slice
          ? new Promise<Response>(() => {})
          : Promise.resolve(new Response(new Uint8Array([4, 5, 6]))),
      ),
    );

    const data = loadSubtitleFallbackFontData(font, content);
    await vi.advanceTimersByTimeAsync(OPTIONAL_SLICE_WAIT_MS);
    await expect(data).resolves.toEqual([new Uint8Array([4, 5, 6])]);

    // The next load asks for the slice again instead of waiting on the stalled request.
    vi.stubGlobal(
      "fetch",
      vi.fn(async (url: string) => new Response(new Uint8Array(url === slice ? [7] : [4, 5, 6]))),
    );
    await expect(loadSubtitleFallbackFontData(font, content)).resolves.toEqual([
      new Uint8Array([4, 5, 6]),
      new Uint8Array([7]),
    ]);
  });
});
