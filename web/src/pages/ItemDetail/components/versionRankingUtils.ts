import type { FileVersion, LeafItemUserData, PlaybackVariant } from "@/api/types";
import { audioTrackAtmosEvidence, mapAudioLabel } from "@/lib/mediaFormat";
import { versionAudioAtmosEvidence } from "./versionFormatUtils";

const RESOLUTION_RANK: Record<string, number> = {
  "4k": 4,
  "2160p": 4,
  "1440p": 3,
  "1080p": 2,
  "720p": 1,
  "480p": 0,
};

const AUDIO_RANK: Record<string, number> = {
  atmos: 6,
  truehd: 5,
  "dts-hd": 4,
  "dts:x": 4,
  dts: 3,
  flac: 2,
  eac3: 1,
  "e-ac-3": 1,
  aac: 0,
};

export function resolutionScore(res: string): number {
  return RESOLUTION_RANK[res.toLowerCase()] ?? -1;
}

export function audioScore(codec: string): number {
  const lower = codec.toLowerCase();
  for (const [key, score] of Object.entries(AUDIO_RANK)) {
    if (lower.includes(key)) return score;
  }
  return -1;
}

<<<<<<< HEAD
function normalizeEditionTokens(variant: PlaybackVariant): string[] {
  return [variant.edition_key, variant.edition_raw]
    .map((value) => value?.trim().toLowerCase())
    .filter((value): value is string => Boolean(value));
}

export function playbackVariantEditionPreference(variant: PlaybackVariant): number {
  const values = normalizeEditionTokens(variant);
  if (values.length === 0) {
    return 0;
  }

  if (
    values.some(
      (value) =>
        value === "standard" ||
        value === "default" ||
        value.startsWith("standard ") ||
        value.endsWith(" standard"),
    )
  ) {
    return 0;
  }

  if (values.some((value) => value.includes("theatrical"))) {
    return 1;
  }

  return 2;
}

export function sortPlaybackVariantsByEditionPreference(
  playbackVariants: PlaybackVariant[],
): PlaybackVariant[] {
  return playbackVariants
    .map((variant, index) => ({ variant, index }))
    .sort(
      (a, b) =>
        playbackVariantEditionPreference(a.variant) - playbackVariantEditionPreference(b.variant) ||
        a.index - b.index,
    )
    .map(({ variant }) => variant);
}

=======
>>>>>>> upstream/main
export function pickBestAttributes(
  versions: FileVersion[],
  qualityPreference?: string | null,
): {
  resolution: string;
  hdr: boolean;
  audioLabel: string;
} | null {
  const best = bestAttributes(versions, qualityPreference);
  if (!best) return null;
  return {
    resolution: best.resolution,
    hdr: best.hdr,
    audioLabel: best.audioCodec ? mapAudioLabel(best.audioCodec, best.audioEvidence) : "",
  };
}

// bestAttributes ranks audio by codec alone; the profile and titles only
// refine the displayed label, so they never change which version is preferred.
function bestAttributes(
  versions: FileVersion[],
  qualityPreference?: string | null,
): {
  resolution: string;
  hdr: boolean;
  audioCodec: string;
  audioEvidence?: string;
} | null {
  if (versions.length === 0) return null;

  // When the user has a quality preference, only consider versions at or below that cap.
  let candidates = versions;
  if (qualityPreference && qualityPreference !== "auto") {
    const maxRank = RESOLUTION_RANK[qualityPreference.toLowerCase()] ?? -1;
    if (maxRank >= 0) {
      const filtered = versions.filter((v) => resolutionScore(v.resolution) <= maxRank);
      if (filtered.length > 0) candidates = filtered;
    }
  }

  let bestRes = "";
  let bestResScore = -1;
  let hdr = false;
  let bestAudioCodec = "";
  let bestAudioEvidence: string | undefined;
  let bestAudioScore = -1;

  // On equal codec scores an Atmos track supplies the label. Equal scores are
  // the same codec family, so the codec-only label used to pick a version
  // does not change.
  const replacesBestAudio = (score: number, codec: string, evidence?: string) =>
    score > bestAudioScore ||
    (score >= 0 &&
      score === bestAudioScore &&
      !mapAudioLabel(bestAudioCodec, bestAudioEvidence).includes("Atmos") &&
      mapAudioLabel(codec, evidence).includes("Atmos"));

  for (const v of candidates) {
    const rs = resolutionScore(v.resolution);
    if (rs > bestResScore) {
      bestResScore = rs;
      bestRes = v.resolution;
    }
    if (v.hdr) hdr = true;

    const as_ = audioScore(v.codec_audio);
    const versionEvidence = versionAudioAtmosEvidence(v);
    if (replacesBestAudio(as_, v.codec_audio, versionEvidence)) {
      bestAudioScore = as_;
      bestAudioCodec = v.codec_audio;
      bestAudioEvidence = versionEvidence;
    }

    // Also check individual audio tracks for higher-quality codecs
    if (v.audio_tracks) {
      for (const t of v.audio_tracks) {
        if (t.codec) {
          const ts = audioScore(t.codec);
          const trackEvidence = audioTrackAtmosEvidence(t);
          if (replacesBestAudio(ts, t.codec, trackEvidence)) {
            bestAudioScore = ts;
            bestAudioCodec = t.codec;
            bestAudioEvidence = trackEvidence;
          }
        }
      }
    }
  }

  return {
    resolution: bestRes,
    hdr,
    audioCodec: bestAudioCodec,
    audioEvidence: bestAudioEvidence,
  };
}

/**
<<<<<<< HEAD
 * Pick the best default version based on user watch history, quality preference,
 * and resolution ranking.
=======
 * The file Version Auto plays among one edition's server-ordered first-part
 * files. The server owns file preference order; the client applies only its
 * local resolution cap. An unmeasured file is a last resort, never evidence
 * that it fits the cap.
>>>>>>> upstream/main
 */
export function selectDefaultVersion(
  versions: FileVersion[],
  userData?: LeafItemUserData,
  qualityPreference?: string | null,
  preferredEditionKey?: string | null,
): FileVersion | null {
<<<<<<< HEAD
  if (versions.length === 0) return null;
=======
  const known = versions.filter((v) => resolutionScore(v.resolution) >= 0);
  if (known.length === 0) return versions[0] ?? null;
  const cap = resolutionScore(qualityPreference ?? "auto");
  if (cap < 0) return known[0] ?? null;
  const fits = known.find((v) => resolutionScore(v.resolution) <= cap);
  if (fits) return fits;
  // Nothing fits: the closest file above the cap, keeping server order on ties.
  const lowest = Math.min(...known.map((v) => resolutionScore(v.resolution)));
  return known.find((v) => resolutionScore(v.resolution) === lowest) ?? null;
}
>>>>>>> upstream/main

  const effectiveEditionKey = preferredEditionKey ?? userData?.last_edition_key;

<<<<<<< HEAD
  // Prefer the version they last watched, even when the enrichment refresh has
  // changed its edition metadata. A persisted pick that still exists must not
  // be silently replaced by another row because an edition key moved.
  if (userData?.last_file_id != null) {
    const matching = versions.find((v) => v.file_id === userData.last_file_id);
    if (matching) {
      return matching;
    }
  }

  const candidates =
    effectiveEditionKey && versions.some((v) => v.edition_key === effectiveEditionKey)
      ? versions.filter((v) => v.edition_key === effectiveEditionKey)
      : versions;

  if (candidates.length === 1) return candidates[0] ?? null;

  // Use quality-preference ranking to find the best match.
  const preferred = bestAttributes(candidates, qualityPreference);
  if (preferred) {
    const preferredAudio = preferred.audioCodec ? mapAudioLabel(preferred.audioCodec) : "";
    const matching = candidates.find(
      (v) =>
        v.resolution === preferred.resolution &&
        v.hdr === preferred.hdr &&
        (preferredAudio === "" ||
          mapAudioLabel(v.codec_audio).toLowerCase() === preferredAudio.toLowerCase()),
    );
    if (matching) return matching;
  }

  // Fall back to highest resolution.
  const sorted = [...candidates].sort(
    (a, b) => resolutionScore(b.resolution) - resolutionScore(a.resolution),
  );
  return sorted[0] ?? null;
}

/** Why the item page could not keep the version row it preferred. */
export type VersionFallbackReason = "unlisted" | "failed" | "unavailable" | "unplayable";

/** The row Play will start, and why a different row than the preferred one. */
export interface ItemVersionSelection {
  version: FileVersion | null;
  /**
   * Set only when the page could not play the row it preferred. `skipped` is
   * null when that row is no longer in the list at all; `selected` is the row
   * Play will start, which equals `skipped` when no other row is playable.
   */
  fallback: {
    reason: VersionFallbackReason;
    skipped: FileVersion | null;
    selected: FileVersion | null;
  } | null;
}

function versionPlayable(version: FileVersion): boolean {
  // The playability verdict is a terminal the start would repeat. An absent
  // verdict is unknown, not unplayable, so the row stays selectable.
  return (
    version.failed !== true &&
    version.available !== false &&
    version.playability?.playable !== false
  );
}

function unplayableReason(version: FileVersion): VersionFallbackReason {
  if (version.playability?.playable === false) {
    return "unplayable";
  }
  return version.failed === true ? "failed" : "unavailable";
}

/**
 * Pick the row the item page plays.
 *
 * Three situations used to dead-end the page, each with the Play button
 * disabled and no way forward:
 *
 *  - the persisted row (`last_file_id`, or the device's own pick) is not in the
 *    list, which is what a plan that named an effective row outside the version
 *    list leaves behind;
 *  - the row the server nominates as default is marked failed;
 *  - the row the server nominates as default is unavailable right now.
 *
 * None of them means the item has nothing to play. An explicit pick the viewer
 * made on this device is always kept, even when the liveness check reports it
 * failed: Play re-links that row instead of quietly choosing another release.
 * Any other preference (the server's `last_file_id`, or the server's default
 * row) is skipped when it is failed or unavailable, and the page reports why so
 * the version list stays one click away.
=======
/**
 * One cut can have several presentations. Only their first parts start
 * playback. Editions follow the server's `playback_variants` order (or first
 * appearance in `versions` when no variants are supplied), and each edition's
 * first-part versions preserve server preference order.
 */
export function playbackEditions(
  versions: FileVersion[],
  variants?: PlaybackVariant[],
): PlaybackEdition[] {
  const editions = new Map<string, PlaybackEdition>();
  const serverIndex = new Map<number, number>();
  versions.forEach((version, index) => {
    if (!serverIndex.has(version.file_id)) {
      serverIndex.set(version.file_id, index);
    }
  });
  const byServerOrder = (a: FileVersion, b: FileVersion): number =>
    (serverIndex.get(a.file_id) ?? Number.MAX_SAFE_INTEGER) -
    (serverIndex.get(b.file_id) ?? Number.MAX_SAFE_INTEGER);
  const add = (key: string, raw: string | undefined, first: FileVersion[], all: FileVersion[]) => {
    const edition = editions.get(key) ?? { key, raw, versions: [], allVersions: [] };
    edition.versions.push(...first);
    edition.allVersions.push(...all);
    editions.set(key, edition);
  };
  if (variants?.length) {
    for (const variant of variants) {
      const parts = [...variant.parts].sort((a, b) => a.part_index - b.part_index);
      if (!parts[0]?.versions.length) continue;
      add(
        variant.edition_key?.trim() ?? "",
        variant.edition_raw,
        parts[0].versions,
        parts.flatMap((p) => p.versions),
      );
    }
    // When multiple presentations share one edition (e.g., multipart plus a
    // single file), restore the server's top-level `versions` order across the
    // merged list without re-ranking on the client.
    for (const edition of editions.values()) {
      if (edition.versions.length > 1) {
        edition.versions.sort(byServerOrder);
      }
      if (edition.allVersions.length > 1) {
        edition.allVersions.sort(byServerOrder);
      }
    }
  } else {
    for (const version of versions) {
      add(version.edition_key?.trim() ?? "", version.edition_raw, [version], [version]);
    }
  }
  return [...editions.values()];
}

/**
 * The file the detail page shows and plays when no version is pinned: Auto
 * within the current edition (picked, remembered, or the server's recommended
 * `playback_variants[0]`). While the item has a resume point, a last played
 * file that is a later part of a presentation in the current edition is
 * resumed as is; otherwise playback starts at part 1.
>>>>>>> upstream/main
 */
export function selectItemVersion(
  versions: FileVersion[],
  defaultVersion: FileVersion | null,
  persistedFileId: number | null,
  explicitPickId: number | null = null,
): ItemVersionSelection {
  if (versions.length === 0) {
    return { version: defaultVersion, fallback: null };
  }
  const explicitPick =
    explicitPickId != null
      ? versions.find((version) => version.file_id === explicitPickId)
      : undefined;
  if (explicitPick) {
    // A failed or transiently unavailable explicit pick is kept: the existing
    // contract is that Play re-links it. Only a capability verdict is
    // different — retrying cannot help, so the page must not send Play into a
    // terminal it already knows.
    if (explicitPick.playability?.playable !== false) {
      return { version: explicitPick, fallback: null };
    }
    // Say what was skipped and start a row that can play instead; the picker
    // keeps the skipped row visible.
    const replacement =
      versions.find(
        (version) => version.file_id !== explicitPick.file_id && versionPlayable(version),
      ) ?? null;
    return {
      version: replacement ?? explicitPick,
      fallback: {
        reason: unplayableReason(explicitPick),
        skipped: explicitPick,
        selected: replacement ?? explicitPick,
      },
    };
  }
  const persisted =
    persistedFileId != null
      ? versions.find((version) => version.file_id === persistedFileId)
      : undefined;
  const preferred = persisted ?? inListVersion(versions, defaultVersion) ?? versions[0] ?? null;
  if (preferred && versionPlayable(preferred)) {
    return {
      version: preferred,
      // A persisted row that left the list is still worth saying out loud: the
      // viewer asked for it, and the page is about to play something else.
      fallback:
        persisted == null && persistedFileId != null
          ? { reason: "unlisted", skipped: null, selected: preferred }
          : null,
    };
  }
  const replacement =
    versions.find(
      (version) => version.file_id !== preferred?.file_id && versionPlayable(version),
    ) ?? null;
  if (replacement) {
    return {
      version: replacement,
      fallback: {
        reason: preferred ? unplayableReason(preferred) : "unavailable",
        skipped: preferred,
        selected: replacement,
      },
    };
  }
  // Nothing is playable. Keep the preferred row anyway: starting it retries the
  // version with a fresh link, which beats a dead page when the provider has
  // recovered since the liveness check.
  return {
    version: preferred,
    fallback: preferred
      ? {
          reason: unplayableReason(preferred),
          skipped: preferred,
          selected: preferred,
        }
      : null,
  };
}

function inListVersion(
  versions: FileVersion[],
  version: FileVersion | null,
): FileVersion | undefined {
  if (!version) return undefined;
  return versions.find((row) => row.file_id === version.file_id);
}

export function selectDefaultPlaybackVariantVersion(
  versions: FileVersion[],
  playbackVariants: PlaybackVariant[] | undefined,
  userData?: LeafItemUserData,
  qualityPreference?: string | null,
  preferredEditionKey?: string | null,
  requestedFileId?: number | null,
): FileVersion | null {
<<<<<<< HEAD
  // The viewer's own request outranks every server hint: progress persistence
  // records the row that actually served the bytes, so `last_file_id` can name
  // a substitute for the neutral or requested row they picked. Keep the request
  // while the catalog still carries it; a row it dropped stays missing so the
  // page asks for a new pick rather than choosing silently.
  if (requestedFileId != null) {
    const requested = versions.find((version) => version.file_id === requestedFileId);
    if (requested) {
      return requested;
    }
  }
=======
  const editions = playbackEditions(versions, playbackVariants);
  const lastFileId = userData?.last_file_id;
  const edition =
    editions.find((e) => e.key === preferredEditionKey?.trim()) ??
    editions.find((e) => e.key === userData?.last_edition_key?.trim()) ??
    editions.find((e) => e.allVersions.some((v) => v.file_id === lastFileId)) ??
    editions[0];
  if (!edition) return null;
  // Finishing resets the position to 0; a rewatch keeps played set while it has one.
  const resumable = (userData?.position_seconds ?? 0) > 0;
  const laterPart = resumable
    ? edition.allVersions.find((v) => v.file_id === lastFileId && !edition.versions.includes(v))
    : undefined;
  return laterPart ?? selectDefaultVersion(edition.versions, qualityPreference);
}
>>>>>>> upstream/main

  if (!playbackVariants || playbackVariants.length === 0) {
    return selectDefaultVersion(versions, userData, qualityPreference, preferredEditionKey);
  }

  const effectiveEditionKey = preferredEditionKey ?? userData?.last_edition_key;
  const rankedVariants = sortPlaybackVariantsByEditionPreference(playbackVariants);
  let candidateVariants = rankedVariants;
  if (
    effectiveEditionKey &&
    rankedVariants.some((variant) => variant.edition_key === effectiveEditionKey)
  ) {
    candidateVariants = rankedVariants.filter(
      (variant) => variant.edition_key === effectiveEditionKey,
    );
  } else {
    const firstRankedVariant = rankedVariants[0];
    if (!firstRankedVariant) {
      return selectDefaultVersion(versions, userData, qualityPreference, preferredEditionKey);
    }
    const preferredRank = playbackVariantEditionPreference(firstRankedVariant);
    candidateVariants = rankedVariants.filter(
      (variant) => playbackVariantEditionPreference(variant) === preferredRank,
    );
  }

  // The persisted pick wins even when an edition filter above moved the
  // candidate set: choosing a different edition silently would be a server
  // substitution in the page's own selection logic.
  if (userData?.last_file_id != null) {
    const matching = versions.find((version) => version.file_id === userData.last_file_id);
    if (matching) {
      return matching;
    }
  }

  for (const variant of candidateVariants) {
    const firstPart = [...(variant.parts ?? [])].sort((a, b) => a.part_index - b.part_index)[0];
    if (!firstPart) {
      continue;
    }
    if (firstPart.default_file_id != null) {
      const matching = versions.find((version) => version.file_id === firstPart.default_file_id);
      if (matching) {
        return matching;
      }
    }
    const fallback = selectDefaultVersion(
      firstPart.versions ?? versions,
      userData,
      qualityPreference,
      variant.edition_key ?? effectiveEditionKey,
    );
    if (fallback) {
      return fallback;
    }
  }

  return selectDefaultVersion(versions, userData, qualityPreference, preferredEditionKey);
}
