/**
 * Named goldens for the collection editor tests: the writes today's pages
 * send, as `v2Recorder.writes()` records them (wire JSON, undefined members
 * absent). A later PR changes one of these only on purpose and says why.
 *
 * None of them reads a personal collection's `groups` or `group_id`.
 */
import type { RecordedCall } from "@/test/v2Recorder";

type Writes = RecordedCall[];

export const goldens = {
  /** Admin Synced list editor, MDBList: the whole `source_config` is rebuilt and sent; never `featured`. */
  adminEditMDBList: [
    {
      operation: "PATCH /api/v2/admin/collections/{id}",
      path: "/api/v2/admin/collections/c1",
      headers: {
        "If-Match": '"/api/v2/admin/collections/c1#1"',
      },
      body: {
        title: "Original",
        description: "",
        visibility: "visible",
        hide_watched: false,
        collection_type: "mdblist",
        source_url: "https://mdblist.com/lists/user/top-watched/json",
        source_config: {
          mode: "mdblist_json",
          url: "https://mdblist.com/lists/user/top-watched/json",
          limit: 100,
        },
        sync_schedule: "",
        sort_config: {},
        library_ids: ["1"],
      },
    },
  ] satisfies Writes,
  /** Personal Synced list editor: optional fields go only when changed; name, sharing, libraries and the tab switch always go. */
  personalSyncedRename: [
    {
      operation: "PATCH /api/v2/collections/{id}",
      path: "/api/v2/collections/c1",
      headers: {
        "If-Match": '"/api/v2/collections/c1#1"',
      },
      body: {
        name: "Top Watched",
        is_shared: false,
        library_ids: ["1"],
        include_in_server_collections: false,
      },
    },
  ] satisfies Writes,
};

type ByLimit = Record<"no limit" | "the server's no-limit sentinel" | "a limit of 250", Writes>;

const personalPosterDelete: RecordedCall = {
  operation: "DELETE /api/v2/collections/{id}/image",
  path: "/api/v2/collections/c1/image",
  headers: {},
  query: {
    type: "poster",
  },
};

const starterPackHeroes = {
  home: { library_id: "1", template_id: "tmdb_trending_movies_week" },
  libraries: { "1": "tmdb_trending_movies_week", "2": "tmdb_trending_tv_week" },
};

function starterPackDryRun(featured?: typeof starterPackHeroes): RecordedCall {
  return {
    operation: "POST /api/v2/admin/collections/template-bundles/{bundle_id}/apply",
    path: "/api/v2/admin/collections/template-bundles/core_defaults/apply",
    headers: {},
    body: { library_ids: ["1", "2"], dry_run: true, delete_existing: false, featured },
  };
}
