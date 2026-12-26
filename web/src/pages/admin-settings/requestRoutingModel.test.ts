import { describe, expect, it } from "vitest";
import type { RequestRouteConditions } from "@/api/v2/adminRequests";

import { conditionRows, rowsToConditions } from "./requestRoutingModel";
import { conditionsCover } from "./requestRoutingWarnings";

describe("condition rows", () => {
  it("round-trips includes, exclusions, years and a rating", () => {
    const conditions: RequestRouteConditions = {
      anime: false,
      genre_ids: [16],
      exclude_genre_ids: [27],
      exclude_original_languages: ["en"],
      year_from: 1990,
      series_statuses: ["ended", "cancelled"],
      max_content_rating: "PG-13",
      requester_user_ids: [2],
    };
    const rows = conditionRows(conditions);
    expect(rows.map((row) => row.kind)).toEqual([
      "anime",
      "genre",
      "genre",
      "language",
      "year",
      "status",
      "rating",
      "requester",
    ]);
    expect(rows[2]).toEqual({ kind: "genre", mode: "none", values: ["27"] });
    expect(rowsToConditions(rows)).toEqual(conditions);
  });
});

describe("never-used rules", () => {
  it("covers a narrower rule, and only then", () => {
    expect(conditionsCover({ anime: true }, { anime: true, genre_ids: [16] })).toBe(true);
    expect(conditionsCover({ genre_ids: [16, 10751] }, { genre_ids: [16] })).toBe(true);
    expect(conditionsCover({ genre_ids: [16] }, { genre_ids: [16, 10751] })).toBe(false);
    expect(conditionsCover({ genre_ids: [16] }, { anime: true })).toBe(false);
    expect(conditionsCover({ anime: true }, { anime: false })).toBe(false);
    expect(
      conditionsCover({ exclude_original_languages: ["en"] }, { original_languages: ["ja", "ko"] }),
    ).toBe(true);
    // A title has many genres, so wanting Animation does not rule out Horror.
    expect(conditionsCover({ exclude_genre_ids: [27] }, { genre_ids: [16] })).toBe(false);
    expect(conditionsCover({ exclude_genre_ids: [27] }, { exclude_genre_ids: [27, 53] })).toBe(
      true,
    );
    expect(conditionsCover({ year_from: 1980 }, { year_from: 1990, year_to: 1999 })).toBe(true);
    expect(conditionsCover({ year_to: 1989 }, { year_from: 1980 })).toBe(false);
    expect(conditionsCover({ max_content_rating: "PG-13" }, { max_content_rating: "TV-Y7" })).toBe(
      true,
    );
    expect(conditionsCover({ max_content_rating: "PG" }, { max_content_rating: "PG-13" })).toBe(
      false,
    );
    expect(conditionsCover({ max_content_rating: "PG" }, {})).toBe(false);
    // A series has one status, so wanting Returning rules out Ended.
    expect(
      conditionsCover({ exclude_series_statuses: ["ended"] }, { series_statuses: ["returning"] }),
    ).toBe(true);
  });
});

function server(id: string, name: string, kind: "radarr" | "sonarr", extra = {}) {
  return {
    id,
    name,
    enabled: true,
    base_url: "",
    has_api_key: true,
    installation_id: 1,
    plugin_config: { service_kind: kind },
    ...extra,
  } as RequestIntegration;
}

const radarr = server("r1", "Radarr", "radarr");

const radarr4k = server("r4", "Radarr 4K", "radarr");

const sonarr = server("s1", "Sonarr", "sonarr");

const sonarrAnime = server("s2", "Sonarr Anime", "sonarr", {
  plugin_config: { service_kind: "sonarr", series_type: "standard" },
});

const servers = [radarr, radarr4k, sonarr, sonarrAnime];

function route(extra: Partial<RequestRoute>): RequestRoute {
  return {
    id: "r",
    media_type: "movie",
    position: 0,
    name: "Rule",
    enabled: true,
    is_fallback: false,
    conditions: {},
    hd: {},
    uhd: {},
    skip_uhd: false,
    etag: '"r"',
    ...extra,
  };
}

const fallback = (hd?: string, uhd?: string, mediaType: "movie" | "series" = "movie") =>
  route({
    id: `fallback-${mediaType}`,
    media_type: mediaType,
    name: "Everything else",
    is_fallback: true,
    position: 1000,
    hd: hd ? { integration_id: hd } : {},
    uhd: uhd ? { integration_id: uhd } : {},
  });
