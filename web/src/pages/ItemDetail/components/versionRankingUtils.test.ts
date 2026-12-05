// @vitest-environment node

import { describe, expect, it } from "vitest";
<<<<<<< HEAD
import type { FileVersion } from "@/api/types";
import {
  pickBestAttributes,
  selectDefaultPlaybackVariantVersion,
  selectDefaultVersion,
  selectItemVersion,
} from "./versionRankingUtils";

function makeVersion(overrides: Partial<FileVersion> = {}): FileVersion {
  return {
    file_id: overrides.file_id ?? 1,
    resolution: overrides.resolution ?? "1080p",
    codec_video: overrides.codec_video ?? "h264",
    codec_audio: overrides.codec_audio ?? "aac",
    hdr: overrides.hdr ?? false,
    container: overrides.container ?? "mkv",
    file_size: overrides.file_size ?? 0,
    duration: overrides.duration ?? 0,
    bitrate: overrides.bitrate ?? 0,
    audio_tracks: overrides.audio_tracks,
    video_tracks: overrides.video_tracks,
    subtitle_tracks: overrides.subtitle_tracks,
    available: overrides.available,
    failed: overrides.failed,
    playability: overrides.playability,
  };
}

describe("pickBestAttributes", () => {
  it("returns null for empty versions array", () => {
    expect(pickBestAttributes([])).toBeNull();
  });

  it("picks the best resolution across versions", () => {
    const versions = [
      makeVersion({ resolution: "720p", codec_audio: "aac" }),
      makeVersion({ resolution: "1080p", codec_audio: "aac" }),
      makeVersion({ resolution: "4k", codec_audio: "aac" }),
    ];
    const result = pickBestAttributes(versions);
    expect(result).not.toBeNull();
    expect(result!.resolution).toBe("4k");
  });

  it("picks the best audio across versions", () => {
    const versions = [
      makeVersion({ resolution: "1080p", codec_audio: "aac" }),
      makeVersion({ resolution: "1080p", codec_audio: "dts" }),
      makeVersion({ resolution: "1080p", codec_audio: "TrueHD Atmos" }),
    ];
    const result = pickBestAttributes(versions);
    expect(result).not.toBeNull();
    expect(result!.audioLabel).toBe("TrueHD Atmos");
  });

  it("labels Atmos from a later track of the same codec", () => {
    const versions = [
      makeVersion({
        codec_audio: "eac3",
        audio_tracks: [
          { codec: "eac3", language: "en" },
          { codec: "eac3", profile: "Dolby Digital Plus + Dolby Atmos", language: "en" },
        ],
      }),
    ];
    expect(pickBestAttributes(versions)?.audioLabel).toBe("DD+ Atmos");
  });

  it("labels Atmos from the primary audio track's profile", () => {
    const versions = [
      makeVersion({
        resolution: "2160p",
        codec_audio: "eac3",
        audio_tracks: [
          { codec: "eac3", profile: "Dolby Digital Plus + Dolby Atmos", language: "en" },
        ],
      }),
    ];
    expect(pickBestAttributes(versions)?.audioLabel).toBe("DD+ Atmos");
  });

  // Real files never pair an aac track with an Atmos profile; the mismatch
  // proves the profile is read only from codec_audio's own stream.
  it("does not read a profile from a first track that is not codec_audio's stream", () => {
    const versions = [
      makeVersion({
        codec_audio: "eac3",
        audio_tracks: [
          { codec: "aac", profile: "Dolby Digital Plus + Dolby Atmos", language: "en" },
        ],
      }),
    ];
    expect(pickBestAttributes(versions)?.audioLabel).toBe("EAC3");
  });

  it("sets hdr true when any version has hdr", () => {
    const versions = [
      makeVersion({ resolution: "1080p", hdr: false }),
      makeVersion({ resolution: "1080p", hdr: true }),
    ];
    const result = pickBestAttributes(versions);
    expect(result).not.toBeNull();
    expect(result!.hdr).toBe(true);
  });

  it("sets hdr false when no version has hdr", () => {
    const versions = [
      makeVersion({ resolution: "1080p", hdr: false }),
      makeVersion({ resolution: "720p", hdr: false }),
    ];
    const result = pickBestAttributes(versions);
    expect(result).not.toBeNull();
    expect(result!.hdr).toBe(false);
  });

  it("checks audio_tracks for higher-quality codecs", () => {
    const versions = [
      makeVersion({
        resolution: "1080p",
        codec_audio: "aac",
        audio_tracks: [{ codec: "TrueHD Atmos", language: "en" }],
      }),
    ];
    const result = pickBestAttributes(versions);
    expect(result).not.toBeNull();
    expect(result!.audioLabel).toBe("TrueHD Atmos");
  });

  it("ignores audio_tracks entries without codec", () => {
    const versions = [
      makeVersion({
        resolution: "1080p",
        codec_audio: "aac",
        audio_tracks: [{ language: "en" }],
      }),
    ];
    const result = pickBestAttributes(versions);
    expect(result).not.toBeNull();
    expect(result!.audioLabel).toBe("AAC");
  });

  it("returns empty audioLabel when codec_audio is empty and no audio_tracks", () => {
    const versions = [makeVersion({ resolution: "1080p", codec_audio: "" })];
    const result = pickBestAttributes(versions);
    expect(result).not.toBeNull();
    expect(result!.audioLabel).toBe("");
  });
});

describe("selectDefaultVersion audio matching", () => {
  it("still matches versions by codec when the preferred track's profile names Atmos", () => {
    const plain = makeVersion({ file_id: 1, resolution: "2160p", codec_audio: "aac" });
    const atmos = makeVersion({
      file_id: 2,
      resolution: "2160p",
      codec_audio: "eac3",
      audio_tracks: [
        { codec: "eac3", profile: "Dolby Digital Plus + Dolby Atmos", language: "en" },
      ],
    });
    expect(selectDefaultVersion([plain, atmos])?.file_id).toBe(2);
  });
});

describe("persisted version selection", () => {
  const theatrical = makeVersion({
    file_id: 11,
    resolution: "1080p",
    codec_audio: "aac",
    edition_key: "theatrical",
  });
  const extended = makeVersion({
    file_id: 22,
    resolution: "2160p",
    codec_audio: "eac3",
    edition_key: "extended",
  });

  it("keeps the last watched row even when its edition no longer matches the preference", () => {
    expect(
      selectDefaultVersion(
        [theatrical, extended],
        { last_file_id: 11, last_edition_key: "extended" } as never,
        "2160p",
        "extended",
      )?.file_id,
    ).toBe(11);
  });

  it("keeps the last watched row even when a variant filter moved the candidate set", () => {
    expect(
      selectDefaultPlaybackVariantVersion(
        [theatrical, extended],
        [
          {
            id: "extended",
            edition_key: "extended",
            parts: [{ part_index: 0, versions: [extended] }],
          },
          {
            id: "theatrical",
            edition_key: "theatrical",
            parts: [{ part_index: 0, versions: [theatrical] }],
          },
        ] as never,
        { last_file_id: 11, last_edition_key: "extended" } as never,
        "2160p",
        "extended",
      )?.file_id,
    ).toBe(11);
  });

  it("prefers the device's requested row over the last watched substitute", () => {
    const variants = [
      {
        id: "extended",
        edition_key: "extended",
        parts: [{ part_index: 0, versions: [extended] }],
      },
      {
        id: "theatrical",
        edition_key: "theatrical",
        parts: [{ part_index: 0, versions: [theatrical] }],
      },
    ] as never;

    // Progress persistence stored the row that served the bytes (11); the
    // viewer asked for 22.
    expect(
      selectDefaultPlaybackVariantVersion(
        [theatrical, extended],
        variants,
        { last_file_id: 11, last_edition_key: "extended" } as never,
        "2160p",
        "extended",
        22,
      )?.file_id,
    ).toBe(22);
  });

  it("falls back to the last watched row when the requested row left the catalog", () => {
    expect(
      selectDefaultPlaybackVariantVersion(
        [theatrical, extended],
        undefined,
        { last_file_id: 22 } as never,
        "2160p",
        null,
        999,
      )?.file_id,
    ).toBe(22);
  });
});

describe("selectItemVersion", () => {
  const listed = makeVersion({ file_id: 1 });
  const other = makeVersion({ file_id: 2, resolution: "720p" });

  it("keeps an explicit pick the viewer made here even when it is failed", () => {
    const failed = makeVersion({ file_id: 3, failed: true, available: false });
    const selection = selectItemVersion([listed, failed], listed, failed.file_id, failed.file_id);
    expect(selection.version?.file_id).toBe(failed.file_id);
    expect(selection.fallback).toBeNull();
  });

  it("skips a failed server hint and reports why", () => {
    const failed = makeVersion({ file_id: 3, failed: true, available: false });
    const selection = selectItemVersion([other, failed], failed, failed.file_id);
    expect(selection.version?.file_id).toBe(other.file_id);
    expect(selection.fallback).toMatchObject({
      reason: "failed",
      skipped: expect.objectContaining({ file_id: failed.file_id }),
      selected: expect.objectContaining({ file_id: other.file_id }),
    });
  });

  it("plays the best listed row when the remembered row left the list", () => {
    const selection = selectItemVersion([listed, other], listed, 999);
    expect(selection.version?.file_id).toBe(listed.file_id);
    expect(selection.fallback).toMatchObject({ reason: "unlisted", skipped: null });
  });

  it("keeps the preferred row when every row is unplayable", () => {
    const failedA = makeVersion({ file_id: 4, failed: true });
    const failedB = makeVersion({ file_id: 5, available: false });
    const selection = selectItemVersion([failedA, failedB], failedA, failedA.file_id);
    expect(selection.version?.file_id).toBe(failedA.file_id);
    expect(selection.fallback).toMatchObject({
      reason: "failed",
      skipped: expect.objectContaining({ file_id: failedA.file_id }),
      selected: expect.objectContaining({ file_id: failedA.file_id }),
    });
  });

  it("moves off an explicit pick the planner refused terminally and says why", () => {
    const blocked = makeVersion({
      file_id: 6,
      playability: { playable: false, reason: "hdr_transcode_unsupported" },
    });
    const selection = selectItemVersion(
      [listed, blocked],
      blocked,
      blocked.file_id,
      blocked.file_id,
    );
    expect(selection.version?.file_id).toBe(listed.file_id);
    expect(selection.fallback).toMatchObject({
      reason: "unplayable",
      skipped: expect.objectContaining({ file_id: blocked.file_id }),
      selected: expect.objectContaining({ file_id: listed.file_id }),
    });
  });

  it("keeps a row with no playability verdict selectable", () => {
    const unknown = makeVersion({
      file_id: 7,
      playability: undefined,
    });
    const selection = selectItemVersion([unknown, other], unknown, unknown.file_id);
    expect(selection.version?.file_id).toBe(unknown.file_id);
    expect(selection.fallback).toBeNull();
=======
import type { PlaybackVariant } from "@/api/types";
import { makeFileVersion as makeVersion } from "../itemDetail.test-support";
import {
  playbackEditions,
  selectDefaultPlaybackVariantVersion,
  selectDefaultVersion,
} from "./versionRankingUtils";
import { buildEditionOptions } from "./versionOptions";

function variant(
  editionKey: string,
  editionRaw: string,
  versions: ReturnType<typeof makeVersion>[],
): PlaybackVariant {
  return {
    variant_id: editionKey ? `${editionKey}||` : "default",
    edition_key: editionKey || undefined,
    edition_raw: editionRaw || undefined,
    part_count: 1,
    default_file_id: versions[0]?.file_id,
    parts: [
      {
        part_index: 1,
        default_file_id: versions[0]?.file_id,
        versions,
      },
    ],
  };
}

describe("selectDefaultPlaybackVariantVersion follows server authority", () => {
  it("opens playback_variants[0] even when another variant has higher resolution", () => {
    const standard = makeVersion({ file_id: 2, resolution: "1080p" });
    const extended = makeVersion({
      file_id: 1,
      resolution: "2160p",
      hdr: true,
      edition_key: "extended",
      edition_raw: "EXTENDED CUT",
    });
    const variants = [variant("", "", [standard]), variant("extended", "EXTENDED CUT", [extended])];
    expect(selectDefaultPlaybackVariantVersion([extended, standard], variants)).toBe(standard);
  });

  it("preserves server version order within an edition and applies only the local quality cap", () => {
    const preferredLocal = makeVersion({ file_id: 10, resolution: "1080p", file_size: 1_000 });
    const largerRemote = makeVersion({
      file_id: 11,
      resolution: "2160p",
      hdr: true,
      file_size: 9_000,
    });
    const low = makeVersion({ file_id: 12, resolution: "720p", file_size: 500 });

    // Without a cap, server order wins even if a later item has higher resolution.
    expect(selectDefaultVersion([preferredLocal, largerRemote, low], "auto")).toBe(preferredLocal);
    // With a 1080p cap, the first fitting file in server order wins.
    expect(selectDefaultVersion([largerRemote, preferredLocal, low], "1080p")).toBe(preferredLocal);
    // When nothing fits the cap, the closest resolution above the cap wins in server order.
    expect(selectDefaultVersion([largerRemote, preferredLocal], "720p")).toBe(preferredLocal);
  });

  it("preserves server playback_variants order in playbackEditions", () => {
    const directors = makeVersion({ file_id: 1, resolution: "1080p", edition_key: "directors" });
    const standard = makeVersion({ file_id: 2, resolution: "1080p" });
    const variants = [
      variant("directors", "Director's Cut", [directors]),
      variant("", "", [standard]),
    ];
    expect(playbackEditions([standard, directors], variants).map((e) => e.key)).toEqual([
      "directors",
      "",
    ]);
  });

  it("preserves server versions order when multiple presentations merge into one edition", () => {
    const uhdPart1 = makeVersion({
      file_id: 101,
      resolution: "2160p",
      edition_key: "theatrical",
      edition_raw: "Theatrical",
    });
    const sdPart1 = makeVersion({
      file_id: 103,
      resolution: "720p",
      edition_key: "theatrical",
      edition_raw: "Theatrical",
    });
    const hdSingle = makeVersion({
      file_id: 102,
      resolution: "1080p",
      edition_key: "theatrical",
      edition_raw: "Theatrical",
    });

    const variants: PlaybackVariant[] = [
      {
        variant_id: "theatrical|multipart|disc",
        edition_key: "theatrical",
        edition_raw: "Theatrical",
        presentation_kind: "multipart",
        part_count: 2,
        default_file_id: uhdPart1.file_id,
        parts: [
          {
            part_index: 1,
            default_file_id: uhdPart1.file_id,
            versions: [uhdPart1, sdPart1],
          },
        ],
      },
      variant("theatrical", "Theatrical", [hdSingle]),
    ];

    const editions = playbackEditions([uhdPart1, hdSingle, sdPart1], variants);
    expect(editions).toHaveLength(1);
    expect(editions[0]?.versions.map((v) => v.file_id)).toEqual([101, 102, 103]);
    expect(selectDefaultVersion(editions[0]?.versions ?? [], "1080p")?.file_id).toBe(102);
  });

  it("matches playback default in edition options when an unmeasured file precedes a measured one", () => {
    const unknown = makeVersion({ file_id: 201, resolution: "", edition_key: "theatrical" });
    const measured = makeVersion({ file_id: 202, resolution: "1080p", edition_key: "theatrical" });
    const options = buildEditionOptions(
      ((key: string) => key) as never,
      [variant("theatrical", "Theatrical", [unknown, measured])],
      [unknown, measured],
    );
    expect(options).toHaveLength(1);
    expect(options[0]?.defaultVersion.file_id).toBe(202);
>>>>>>> upstream/main
  });
});
