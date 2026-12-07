<<<<<<< HEAD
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

  it("falls back to the normalized URL when the file id is absent", () => {
    const url = "/api/v1/stream/x/subtitles/8/fonts?embedded_stream_index=2&token=abc";
    const twin = "/api/v1/stream/x/subtitles/8/fonts?embedded_stream_index=3&token=abc";
    expect(fontBundleCacheKey(url)).toBe(fontBundleCacheKey(twin));
    expect(fontBundleCacheKey(url)).toBe("/api/v1/stream/x/subtitles/8/fonts?token=abc");
  });

  it("keeps a parameterless URL unchanged", () => {
    expect(fontBundleCacheKey("/api/v1/stream/x/subtitles/8/fonts")).toBe(
      "/api/v1/stream/x/subtitles/8/fonts",
    );
  });
});

describe("loadSubtitleFontBundle cache sharing", () => {
  it("shares one cache entry across URLs differing only in embedded_stream_index", async () => {
    const fetchMock = vi.spyOn(globalThis, "fetch").mockResolvedValue(
      new Response(JSON.stringify([{ name: "F.ttf", data: btoa("font-bytes") }]), {
        status: 200,
        headers: { "Content-Type": "application/json" },
      }),
    );
    try {
      const urlA = "/fonts?embedded_stream_index=2&file_id=7&token=t";
      const urlB = "/fonts?embedded_stream_index=3&file_id=7&token=t";
      const [fontsA, fontsB] = await Promise.all([
        loadSubtitleFontBundle(urlA),
        loadSubtitleFontBundle(urlB),
      ]);
      expect(fontsA).toEqual(fontsB);
      expect(fontsA).toEqual([expect.any(Uint8Array)]);
      // The second URL hit the shared (normalized-key) cache entry: exactly one
      // network fetch happened.
      expect(fetchMock).toHaveBeenCalledTimes(1);
    } finally {
      fetchMock.mockRestore();
    }
  });

  it("treats a non-409 HTTP error as definitive and does not refetch it", async () => {
    const fetchMock = vi
      .spyOn(globalThis, "fetch")
      .mockResolvedValue(new Response(null, { status: 500 }));
    try {
      const result = await loadSubtitleFontBundleResult("/fonts/definitive-500");
      // A 5xx names this URL as broken, not a budget miss: it must not be
      // reported pending, or the bounded refresh re-requests the same failure.
      expect(result).toEqual({ fonts: [], pending: false });

      const again = await loadSubtitleFontBundleResult("/fonts/definitive-500");
      expect(again).toEqual({ fonts: [], pending: false });
      // The definitive empty result is cached, so a second read is not a
      // second request against a URL the server just failed.
      expect(fetchMock).toHaveBeenCalledTimes(1);
    } finally {
      fetchMock.mockRestore();
    }
=======
import { afterEach, describe, expect, it, vi } from "vitest";
import {
  OPTIONAL_SLICE_WAIT_MS,
  fallbackFontForSubtitle,
  fallbackFontUrlsForSubtitle,
  loadSubtitleFallbackFontData,
} from "./subtitleFonts";

/** An ASS script with one Dialogue line per entry, under the given style font. */
function ass(lines: string[], { font = "Microsoft YaHei", header = "" } = {}): string {
  return [
    "[Script Info]",
    "ScriptType: v4.00+",
    header,
    "",
    "[V4+ Styles]",
    "Format: Name, Fontname, Fontsize, PrimaryColour, SecondaryColour, OutlineColour, BackColour, Bold, Italic, Underline, StrikeOut, ScaleX, ScaleY, Spacing, Angle, BorderStyle, Outline, Shadow, Alignment, MarginL, MarginR, MarginV, Encoding",
    `Style: Default,${font},48,&H00FFFFFF,&H000000FF,&H00000000,&H00000000,0,0,0,0,100,100,0,0,1,2,0,2,10,10,10,1`,
    "",
    "[Events]",
    "Format: Layer, Start, End, Style, Name, MarginL, MarginR, MarginV, Effect, Text",
    ...lines.map((text) => `Dialogue: 0,0:00:01.00,0:00:03.00,Default,,0,0,0,,${text}`),
  ].join("\n");
}

// Each case names the font family JASSUB must use as its default so the
// track's glyphs render instead of tofu, or null to keep the Latin default.
describe("fallbackFontForSubtitle", () => {
  it.each([
    // Language tags, as the server reports them for sidecars and embedded tracks.
    ["zh", ["你好，世界"], "noto sans sc thin"],
    ["chi", ["你好"], "noto sans sc thin"],
    ["zh-Hans", ["你好"], "noto sans sc thin"],
    ["zh-Hant", ["你好"], "noto sans tc thin"],
    ["zh-TW", ["你好"], "noto sans tc thin"],
    ["zh_hk", ["你好"], "noto sans tc thin"],
    ["zh-Hans-HK", ["你好"], "noto sans sc thin"],
    ["zh-Hant-CN", ["你好"], "noto sans tc thin"],
    ["ja", ["こんにちは"], "noto sans jp thin"],
    ["jpn", ["日本"], "noto sans jp thin"],
    ["ko", ["안녕하세요"], "noto sans kr thin"],
    ["kor", ["안녕"], "noto sans kr thin"],
    ["ar", ["hello"], "noto sans arabic"],
    ["th", ["hello"], "noto sans thai"],
    // A generic Chinese tag on a Traditional script picks the Traditional font.
    ["zh", ["這個時候我們說話"], "noto sans tc thin"],
    ["chi", ["这个时候我们說话"], "noto sans sc thin"],
    // No usable tag: the script in the text decides.
    [undefined, ["你好，世界！这是简体中文字幕测试。"], "noto sans sc thin"],
    ["und", ["這個時候我們說話"], "noto sans tc thin"],
    ["", ["今日はいい天気ですね"], "noto sans jp thin"],
    ["", ["오늘 날씨가 좋네요"], "noto sans kr thin"],
    ["", ["مرحبا"], "noto sans arabic"],
    ["", ["สวัสดี"], "noto sans thai"],
    // The katakana middle dot also separates names in Chinese text.
    [undefined, ["张伟・刘德华，你说什么？"], "noto sans sc thin"],
    // Chinese text with a little kana stays Chinese; Japanese text with
    // Chinese-looking kanji stays Japanese.
    [undefined, ["我们の朋友说这个时候来"], "noto sans sc thin"],
    [undefined, ["時間が来ると会いに行きますよ"], "noto sans jp thin"],
    [undefined, ["東京駅東口で集合", "開演時間は午後七時"], "noto sans jp thin"],
    [undefined, ["お前は何をしているんだ？\\N你在干什么？"], "noto sans sc thin"],
    // A Chinese track with a Korean song line keeps the Chinese font.
    [undefined, ["这个时候我们说话", "我们走吧，你说呢", "♪ 사랑해"], "noto sans sc thin"],
    // Korean text uses the katakana middle dot too.
    [undefined, ["안녕・・・"], "noto sans kr thin"],
    // Latin needs no fallback.
    [undefined, ["Hello, world"], null],
  ])("language %j with %j uses %j", (language, lines, family) => {
    expect(fallbackFontForSubtitle(language, ass(lines))?.family ?? null).toBe(family);
  });

  it("reads a script whose lines end with a bare CR", () => {
    const content = ass(["今日はいい天気ですね"]).replaceAll("\n", "\r");
    expect(fallbackFontForSubtitle(undefined, content)?.family).toBe("noto sans jp thin");
  });

  // Only the text libass draws counts: a style's font name, the script title,
  // a Comment line or an override tag never reaches the screen, and a CJK
  // default would box letters such as Ł that the Latin default draws.
  it.each([
    ["pl", ass(["Łódź, żółć, gęś"], { font: "微软雅黑", header: "Title: 波兰语字幕" })],
    [undefined, ass(["{\\fn方正黑体}Hello, world"])],
    [
      "en",
      ass(["Hello, world"]).replace(
        "[Events]\n",
        "[Events]\nComment: 0,0:00:00.00,0:00:01.00,Default,,0,0,0,,翻译：字幕组\n",
      ),
    ],
  ])("language %j keeps the Latin default for text outside its dialogue", (language, content) => {
    expect(fallbackFontForSubtitle(language, content)).toBeNull();
  });
});

// Characters outside a regional subset come from a Fontsource slice of the
// same family. Slice numbers are Fontsource's packaging, so only the family
// of the added file is asserted; a browser run checks the glyphs.
describe("fallbackFontUrlsForSubtitle", () => {
  it.each([
    ["zh", ["♪你好♪"], "sc"],
    ["zh-Hant", ["你好！"], "tc"],
    ["ja", ["えーと～"], "jp"],
    ["ko", ["♪ 봄날"], "kr"],
    // A Russian track with Japanese lyrics keeps its Cyrillic.
    ["ru", ["Привет", "こんにちは"], "jp"],
  ])("language %j with %j adds one %s slice", async (language, lines, family) => {
    const content = ass(lines);
    const font = fallbackFontForSubtitle(language, content)!;
    const urls = await fallbackFontUrlsForSubtitle(font, content);
    expect(urls.slice(0, font.urls.length)).toEqual(font.urls);
    expect(urls.slice(font.urls.length)).toEqual([
      expect.stringMatching(new RegExp(`/noto-sans-${family}-[^/]+-400-normal[^/]*\\.woff2$`)),
    ]);
  });

  it("loads only the regional subset for text it covers", async () => {
    const content = ass(["你好世界 Hello"], { font: "微软雅黑♪" });
    const font = fallbackFontForSubtitle("zh", content)!;
    await expect(fallbackFontUrlsForSubtitle(font, content)).resolves.toEqual(font.urls);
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

  it("keeps the regional subset when a slice fails to load", async () => {
    const content = ass(["♪ 안녕"]);
    const { font, slice } = await sliceOf("ko", content);
    vi.stubGlobal(
      "fetch",
      vi.fn(async (url: string) =>
        url === slice
          ? new Response(null, { status: 503 })
          : new Response(new Uint8Array([1, 2, 3])),
      ),
    );

    await expect(loadSubtitleFallbackFontData(font, content)).resolves.toEqual([
      new Uint8Array([1, 2, 3]),
    ]);
  });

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
>>>>>>> upstream/main
  });
});
