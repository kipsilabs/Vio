# Fork divergence (Vio)

This repo tracks upstream `Silo-Server/silo-server` main on the `edge`
branch with deliberate Vio divergences. Read this before merging upstream —
an upstream change that looks innocent can silently undo one of these. The
merge procedure below plus `scripts/check-fork-invariants.sh` exist so both
humans and AI agents catch that before it ships.

## Product principle (2026-12-28, reaffirmed 2027-01-02)

Vio is **Silo with virtual-library and virtual-playback features baked in by
Stremio** (especially the altmount NZB Stremio path); traditional Silo
libraries must keep working alongside them. Because virtual sources and
playback are core fork behavior rather than a bolt-on, upstream work never
needs to be deferred for fork compatibility: every upstream change is ported
into the fork's shape so virtual library, virtual playback and traditional
libraries all stay working, verified by the playback matrix gate on the branch
image before merge.

**No upstream feature may be deferred.** "Deferred" in older revisions of this
document recorded merge-time shortcuts (subsystems dropped by the sync-restore,
planner/session machinery not yet ported), not product decisions. Those
entries are adoption backlog items with reasons and next steps: adopt them in
fork shape in follow-up PRs. Every new sync adopts the upstream window in the
same merge/PR or opens the named fork-shaped adoption PR immediately; an
upstream commit is never dropped silently, never parked on a "sync-owned" or
"contract" excuse, and never merged ancestry-only while claiming the behavior
arrived. Contract/fixture/schema/locale updates move with the adoption, as
done for the Admin Insights, Wrapped and #2065 contract ports.

Upstream subsystems adopted wholesale in the 2026-12-28 sync include Live
TV (`internal/livetv`, `internal/tv`, admin TV surfaces) and dialogue /
Watch Companion (`internal/dialogue`, companion web). Their contracts,
fixtures and DB-contract listings move with them.

## Owned divergences



| Area | Divergence | Key files | Pinned by |

| --- | --- | --- | --- |

| Client identity | Web client identifies as `Vio Web` (dual `X-Vio-*` / `X-Silo-*` headers); telemetry labels `vio *` alongside `silo *` | `web/src/api/v2/request.ts`, `web/src/api/client.ts`, `web/src/lib/plexAuth.ts`, `internal/apiv2/observe.go` | `request.test.ts`, `observe_test.go`, invariant script |

| Plugin identity headers | The host emits every injected identity/display/theme header to plugin routes under BOTH spellings: the fork's `X-Vio-*` and the documented `X-Silo-*` (`User-Id`, `User-Role`, `User-Name`, `Profile-Name`, `Profile-Primary`, `Theme`; `X-Silo-Profile-Id` was never renamed). Third-party `http_routes.v1` plugins read the documented names by exact key. A future upstream merge must not drop the `X-Silo-*` emission; values come only from the verified session, and the request-header allowlist still strips client-supplied copies | `internal/plugins/http_proxy.go`, `internal/httpheader/httpheader.go` | `internal/plugins/http_proxy_profile_test.go` (`TestHTTPProxyEmitsDocumentedAndForkPluginHeaders`, `TestHTTPProxyStripsClientSuppliedPluginIdentityHeaders`) |

| Virtual routing | All virtual-library traffic resolves through core (`internal/virtuallibrary`); no virtual→plugin dispatch anywhere | `internal/api/router.go`, `cmd/silo/main.go`, `internal/catalog/item_repo.go`, `internal/catalog/library_collection_repo.go` | catalog integration tests, `router_virtual_library_core_test.go`, invariant script |

| Admin job runner | The runner claims and executes the fork's virtual job types (`virtual_candidates_refresh`, `virtual_identity_backfill`) in `runNext`: each type must stay in the claim list, the dispatch switch, and the per-claim struct copy. Dropping any of the three leaves Refresh List jobs queued forever. | `internal/adminjob/runner.go` | `TestVirtualRefreshRunnerFailureAndSuccess`, `TestVirtualRefreshRunnerWithoutExecutorFails`, `TestVirtualRefreshCancellationQueuedReleasesLock`, `scripts/ci/db-contracts.txt` |

| Virtual network permissions | `virtual_library.allow_insecure_http` covers HTTP manifests on private/local hosts only; `virtual_library.allow_private_streams` separately gates private stream destinations (SSRF bypass on resolved URLs, relay transport, redirects, probes). Both default false; enabling the former does not imply the latter | `internal/virtuallibrary/service.go`, `internal/virtuallibrary/resolve.go`, `internal/api/router.go`, `internal/plugins/virtual_provenance.go`, `cmd/silo/main.go`, `web/src/pages/admin-settings/StreamingSettings.tsx` | `resolve_test.go` boundary cases, `split_allow_private_streams_migration_test.go` |

| Request integrations | `installation_id` 0 (core virtual router) validates; virtual-dormant saves answer 422, not 500 | `internal/apiv2/admin_requests.go`, `internal/requests/service.go` | `service_test.go` |

| Request season source | The request dialog lets the viewer pick TVDB or TMDB season numbering. The server accepts `season_source` on `POST /api/v2/requests`, takes it as a query parameter on the detail read, persists it on `media_requests.season_source`, and prefers TVDB only when a TVDB id resolves and the provider answers. The dialog must fetch the detail with the chosen source, default to TVDB unless the detail reports `tmdb`, and send the selection. The label uses the fork-only `web.requests.seasons.seasonSource` message id, currently added only to the English catalog; a translations sync must carry it or the typecheck fails in the dialog. | `web/src/components/RequestSeasonsDialog.tsx`, `web/src/lib/mediaRequests.ts`, `internal/apiv2/requests.go`, `internal/requests/seasons.go`, `web/src/locales/keys.ts`, `web/src/locales/en.json` | `RequestSeasonsDialog.test.tsx`, requests suites |

| Collection sync | Missing virtual provider answers 503, not 500 | `internal/apiv2/admin_collections.go` | `admin_collections_test.go` |

| Onboarding | Requests step, TMDB/TVDB auto-install section, format scoring card | `web/src/pages/setup-wizard/` | step tests |

| Collections | `virtual_playback` defaults on when omitted at the collection-creation API boundary (`resolveVirtualPlayback`, nil means on); add and template forms default on | `internal/api/handlers/library_collections.go`, `internal/api/handlers/admin_collections_service.go`, `internal/adminjob/template_bundle_apply.go`, `web/src/pages/AdminRequests.tsx` | `internal/api/handlers/library_collections_test.go`, `internal/adminjob/template_bundle_apply_test.go`, `scripts/check-fork-invariants.sh`, step tests |

| Settings secrets | Indexer keys use `SecretField` (configured indicator + clear) | `web/src/pages/admin-settings/StreamingSettings.tsx` | `StreamingSettings.test.tsx` |

| Settings checks | `virtual_library` check kind; safe messages | `internal/api/handlers/admin_settings_checks*.go` | `admin_settings_check_service_test.go` |

| Monitor registrar | Library-scoped registration, episode URIs, plugin-path fallbacks | `internal/virtuallibrary/registrar.go`, `monitor/monitor.go` | virtuallibrary suites |

| Plugin SDK | Upstream SDK v0.21.0, no replacement; fork virtual plugin RPCs retired; virtual registration/resolution remain core-owned (`internal/virtuallibrary`, `internal/catalog/virtual_media.go`); network-access provider support follows upstream. | `go.mod`, `go.sum` | requests suites |

| V3 transcode planner | Vio's ladder/HEVC/output-check planner (`targetVideoSelectionV3`, `CappedRungHeightV3` shared with the virtual picker, QSV `-1` width, 2160p min-clamp, 420p/328p rungs) instead of upstream's shared-ladder rework (#1659: `bitrateLadder`, decoder-bounded H264, generalized `scaleTargetHeight` switches). Portable #1659 pieces taken: `scaleTargetHeight`/`vaapiNV12Filter` helpers, `softwareEncode` rename, server-cap audio reserve, `anchorRef` menu wiring, exact ladder-fit heights (`800p` bubbles, `heightLabel`) in the quality resolver. The hardware scalers (`vaapiScaleFilter`, `qsvScaleFilterWithMapMode`, `qsvVPPInputScaleFilter`) scale exact heights in their defaults — a plan/filer mismatch here encodes at source size while the plan advertises the fit, so any future filter must parse `scaleTargetHeight` too. Removed #1659 planner-behavior tests are replaced by Vio equivalents: `TestHardwareScaleFiltersShareExactLadderHeights`, `TestScopeFilmAutoPlanScalesOnHardwareFilters` plus the retained HEVC fallback/decoder tests in `hevc_transcode_v3_test.go`. | `internal/playback/plan_v3.go`, `internal/playback/transcode.go`, `internal/api/handlers/playback_virtual.go` | playback suites (Vio ladder/HEVC/output-check tests) |

| Audio selection | MULTi track awareness (`track.Languages`, `trackHasLanguage`, `trackLanguageRank`), cross-version language preservation, and fine-grained regional/script discrimination | `internal/playback/audio_select.go`, `internal/lang/lang.go` | `internal/playback/audio_select_test.go`, `internal/api/handlers/playback_virtual_languages_test.go`, `internal/jellycompat/jelly_gap_test.go` |

| Image builds | Decoupled `node-base` stage for BuildKit frontend pruning, unshadowed Go module layer caching, persisted Go compiler cache (`buildkit-cache-dance`), deduplicated `workflow_dispatch` frontend builds, base images pinned to patch/dated tags, skipped image attestations, and publishing default-branch images as `:dev` with `:latest` reserved for stable releases or manual promotion | `Dockerfile`, `.github/workflows/docker.yml`, `docker-compose.yml`, `.env.example` | invariant script |

| Image tags | The fork publishes the BASE image (no bundled PostgreSQL/Redis/Meilisearch) under the plain `:sha`, `:dev`, `:latest`, `:build-N`, and `:apiv2` tags, because the omnibus jobs that own those tags upstream are gated on `Silo-Server/silo-server` and never run here. `vars.ENABLE_OMNIBUS` (unset = off) keeps the plain tags on the base `merge` job; setting it to `true` disables them there and admits the omnibus pipeline, so the two never race for the bare SHA. `:sha-base` is always the base image and feeds the omnibus build | `.github/workflows/docker.yml` | invariant script (`:dev` tag), merge-procedure review |

| Subtitle fonts | Fork-only font extraction in `subtitle_fonts.go`: payload-scaled attachment dump budgets (`subtitleFontDumpBudget`), ASS-referenced-family subsetting when a pack exceeds the bundle ceiling (`assReferencedFontFamilies`, `dumpFontAttachmentsSubset`), and the `ffprobeBinary` fallback when no ffmpeg path is configured. The upstream `videoStream` parameter (first video stream, `-1` when absent) is threaded through `probeFontAttachmentStreams`, `dumpFontAttachments`, `dumpFontAttachmentsSubset`, and `attachmentDumpOutputArgs`; an upstream sync touching this file must keep both | `internal/playback/subtitle_fonts.go` | `internal/playback/subtitle_fonts_test.go` (`TestExtractAttachedSubtitleFontsSupportsPacksAboveOldCap`, `TestExtractAttachedSubtitleFontsSelectsReferencedSubset`, `TestExtractAttachedSubtitleFontsSubsetRespectsCeiling`) |

| Upstream non-goals | Upstream's `docs/non-goals.md` still rejects Live TV/IPTV/DVR and `.strm` shortcuts on app-store grounds. The fork adopts upstream's shipped Live TV stack wholesale (2026-12-28 sync) and keeps the `.strm`/remote-URL shortcut exclusion (see `AGENTS.md`). Upstream non-goals changes must not silently reimpose scope here | `AGENTS.md` (Non-goals section), `docs/non-goals.md` | merge-procedure review |

| Contribution docs | Pre-upstream-#2016 evidence policy kept: screenshots/recordings only when explicitly requested; upstream's `Show visible changes` gate, the PR-template Evidence section, and the visible-change check agent are not carried; `docs/ai-contributions.md` keeps the same carving. Upstream CONTRIBUTING/AGENTS/template merges that reintroduce them must be re-reverted | `CONTRIBUTING.md`, `AGENTS.md`, `.github/PULL_REQUEST_TEMPLATE.md`, `docs/ai-contributions.md`, `.macroscope/check-run-agents/visible-change-evidence.md` | `scripts/check-fork-invariants.sh` |

| V1 retirement | `/api/v1` is retired with upstream (#3200): the main API listener answers `410 client_upgrade_required` on every v1 route except the health/ready probes and three Vio-only operations that still have no v2 operation — deleting a catalog item (`DELETE /api/v1/admin/items/{id}`), purging a collection's zero-storage items (`POST /api/v1/admin/collections/purge-virtual`), and a plugin's dynamic config options (`POST /api/v1/admin/plugins/installations/{id}/config-options`). Those three are registered ahead of the tombstone and must move to `/api/v2` before the carve-out is removed. `contracts/api/v2/migration-inventory.json` freezes the pre-retirement inventory so the migration ledger and scenario-catalog coverage gates keep validating the historical alpha surface; `contracts/api/v2/offline-routes.txt` is regenerated against the tombstones. | `internal/api/router.go`, `internal/api/v1_tombstone_test.go`, `contracts/api/v2/migration-inventory.json` | `verify-migration-ledger`, `verify-scenario-catalogs`, `verify-offline-routes`, `internal/api/v1_tombstone_test.go` |

| Virtual transcode worker dispatch | Virtual library sources (`virtual://`) resolve to pre-resolved stream relay URLs (`/source/<token>/...`) and dispatch to pooled remote transcode worker nodes for video transcoding, while direct play and progressive remux remain restricted to the integrated API path. The transcode node path authorizer permits approved relay stream URLs | `internal/api/handlers/playback_v3.go`, `internal/api/handlers/playback_transport.go`, `internal/jellycompat/virtual_playback.go`, `internal/jellycompat/streams.go`, `internal/transcodenode/path_authorizer.go` | transcodenode, jellycompat, and api handlers playback suites |

| Jellyfin virtual playback wiring | `NewRouter` must copy all twelve virtual-library dependencies from `Dependencies` onto the `PlaybackHandler` it constructs (`VirtualMediaResolver` through `AllowPrivateStreams`). Upstream's `router.go` has no such assignments, and resolving a merge in its favor dropped them: with `RemoteStreamRelay` nil every `/Videos/{id}/stream` answers `502 PlaybackUnavailable` while `PlaybackInfo` still succeeds because the unbound prober is a no-op. A merge touching `internal/jellycompat/router.go` or `handlers_playback.go` must keep the assignments and their router-level propagation test | `internal/jellycompat/router.go`, `internal/jellycompat/handlers_playback.go`, `cmd/silo/main.go` | `internal/jellycompat/router_virtual_playback_test.go` (`TestRouterWiresVirtualPlaybackDependencies`), invariant script |

| Live TV wiring | The API router must keep the TV settings/viewer/admin/home-row/live-core wiring, `cmd/silo/main.go` must keep port reservation, TV blob GC and the scheduled TV task, and the web app must route `/live`, `/live/watch`, `/admin/live/*`, `/admin/issues`, `/admin/insights`, `/issues` and `/sign-in-link`. A sync that keeps older fork `router.go`/`main.go`/`App.tsx` wholesale silently drops these: admin TV settings answers 503, live sessions never start, and sidebar links redirect to fallback routes. | `internal/api/router.go`, `cmd/silo/main.go`, `web/src/App.tsx`, `internal/api/tv_live_program_images.go`, `cmd/silo/live_tv_ports.go` | `scripts/check-fork-invariants.sh` |

| Relay media guard | The fork's virtual playback relay hands FFmpeg and FFprobe loopback HTTP URLs (`http://127.0.0.1:<port>/source/...`) that are not registered as `nodesource` relays. Upstream #6111's local media guard must not add `-protocol_whitelist file` to those inputs or every transcoded/remuxed virtual stream fails (`Protocol 'http' not on whitelist 'file'`). `fspath.IsRemoteURL` exempts HTTP(S) inputs in the guard and scanner probe paths while local file inputs stay restricted. | `internal/fspath/media_guard.go`, `internal/scanner/probe.go`, `internal/scanner/probe_fastpath.go` | `internal/fspath/fspath_test.go`, `scripts/check-fork-invariants.sh` |



### Adoption backlog (current)

Named gaps between upstream `main` and this tree. Each has an owner slice
and a reason it is not already landed; none is a permanent refusal. Items
land as tracked slices with the same both-paths gate as a sync.

| Item | State in this tree | Next step |
| --- | --- | --- |
| Series page upstream restructure (episode switching inside the series page, `MediaInfoDialog` lazy load, `HeroBackdropArtwork`) | Fork render kept (`SeriesContent.tsx` fork hero/sibling flow); upstream imports for the new components are restored but the restructure is not ported | Port as its own slice: episode-switch state, `DialogPortalsSuspended`, media-info dialog wiring, then drop the fork render |
| Watch-issue reporting from the player (`WatchIssueReport`, issues web UI) | Backend issues exist; the web reporting surface (`web/src/components/issues/`, `PlayerIssueReportContext`, issues hooks) was deleted by the sync-restore and is not restored | Restore the web surface from upstream, wire `WatchIssueReport` into `WatchPlaybackChrome`, verify both playback paths |
| Scanner snapshot-repair wholesale (`seedFileSnapshots`, conflicted-location repair, group-snapshot file queues) | Departure chain ported (`file_departures.go`); the rest of upstream `file_snapshot_repair.go` is not ported — fork snapshot tables reconcile through their own path | Port remaining upstream snapshot-repair machinery until fork/upstream snapshot behavior matches on the scanner pins |
| Full-scan inventory lock session (`fullScanInventoryKey`, `errFullScanInventoryLost`) | Inventory timestamp guards landed (scoped/full sweeps, trash pending-move guards); the advisory-lock session that aborts a scan whose lock drops mid-walk is not ported, and `WithScanInventory` pending-move retirement in `ReconcileFolderMembership` is not ported (its restored DB test was deleted) | Port with the snapshot-repair slice; restore `TestFullScanStopsCleanupWhenInventoryLockDropsDB` and `TestFolderMembershipPreservesPendingMovesDB` |
| `persistSeasonAndEpisodeRows` upstream shape (`seriesChildWrites` return, ownership-filtered stills queueing) | Fork `(bool, error)` signature kept; stills enqueue wired at fork call sites | Adopt upstream shape and after-write ownership filtering as its own slice |
| `Provider.ForTypes` removal (upstream #6773 refactor) | Fork interface still requires `ForTypes`; test doubles implement it | Remove with the upstream refactor slice when other fork callers are migrated |
| Collections editor `hidesWatched` caller wiring | Prop exists on `ManualContentsPanel` (default false); the fork editor does not pass it yet | Wire from the profile's saved preference in `CollectionEditor` |
| Request-season poster URL (`requestMediaSeasonsOf`) | Known gap below: v2 schema has no `poster_url` field | Contract addition, then mapper + clients |
| Paused-session timeout sweep (`playback_paused_timeout.go`, `playback.paused_session_timeout_minutes`) | Fork planstore can expire a paused attempt (`ExpirePausedAttempt`) but no setting or lifecycle sweep calls it; the restored DB test was deleted rather than ported wholesale | Port setting, sweep and lifecycle wiring as its own slice; restore `playback_paused_timeout_db_test.go` |
| Watch-together checkpoint history (`checkpointHistory`, `roomOperation.itemFinished`) | Fork finishes items through the stop path (`itemFinishedLocked` → `stopPlaybackOnce`); upstream checkpoint-history semantics are not ported and the restored `history_test.go` was deleted | Port checkpoint history with `itemFinished` semantics; restore the test |
| Watch-party scrobble starts/stops (`party_start.go`, `partyScrobbleStore`) | Fork watchsync has no party-start scrobble subsystem; the orphan fake method was removed from `scrobble_claim_db_test.go` | Port the party scrobble claim/dispatch slice |
| Playback handler admin/lifecycle slices (finish-history admin facts, playback party activation, probe receipts, remote last-screen history, stop-marker sweep, multipart resume, native lifecycle/admin session views) | Upstream handler files for these routes are not ported into this fork tree; their DB-contract tests were removed from `scripts/ci/db-contracts.txt` so the manifest matches the tree | Port handler by handler with the playback matrix gate, restoring each DB contract test when its slice lands |
| Personal list and watched-state batch mutations (`favorites_batch.go`, `watch_state_batch.go`) | Upstream batch mutation handlers and their DB-contract tests are not ported yet | Port batch routes with the store-level batch updaters and restore their DB contract tests |
| Watch-together shared checkpoint history DB contracts | Upstream `watchtogether/history_test.go` is absent with the unported checkpoint-history slice above | Restore with the checkpoint-history slice |


### Known gaps



- `internal/apiv2/requests.go` `requestMediaSeasonsOf` maps `RequestSeason` to

  the v2 `RequestMediaSeason` without a poster URL, and that schema has no

  `poster_url` field at all. `RequestSeason.PosterURL` therefore reaches no

  client, so seasons whose artwork is an absolute provider URL render without

  it. Carrying the field through needs a contract addition, not a local mapper

  edit.



## Upstream adoption program (:edge)



Upstream work is never parked: everything upstream ships is adopted, either
wired into the fork's shape or synced into the fork's version of a file when the
two conflict. Vio is Silo with Stremio-backed virtual library and virtual
playback baked in (especially altmount NZB Stremio), and keeps working
traditional Silo libraries, so a port is only done when all three paths work on
the adopted code.



The integration lane is the `edge` branch: grouped ports merge there, CI runs on

every push, and the image workflow publishes `:edge` alongside the commit SHA.

`main` keeps `:dev`, `:latest` and `build-N`, and only receives what a matrix

run has validated. Promotion is a merge of `edge` into `main`, never a direct

push of an unvalidated group.



Each group is one or more pull requests against `edge`, gated by CI and by the

playback matrix before it merges. The group boundaries exist so a failure can

be attributed and reverted; they are not a licence to defer.



| Group | Surface | Upstream work it carries | Fork assets the port must keep |

| --- | --- | --- | --- |

| E1 | Lane | `edge` branch, `:edge` image, CI trigger, invariant pin, promotion checklist | `:dev`/`:latest`/`build-N` stay on `main` |

| E2 | API and web generation | `internal/api/handlers`, `internal/apiv2`, `contracts/`, `web/`, catalog reads, jellycompat parity | The 321-file virtual-library surface, `season_source` requests, collections defaults, Vio client identity headers, jellycompat virtual playback wiring |

| E3 | Artwork and avatars | `#5928` artwork link lifetime, `#6026` Jellyfin image cache, `#6031` versioned avatars, storage sweep | Fork artwork sweep fix (`#5916`), local-art rule, per-slot locks |

| E4 | Playback engine | Session rework (`#5269` and the 15 stacked PRs), admin insights and history, start-ready pipeline, TrueHD remux (`#5502`), copy groups (`#1770`/`#4400`/`#4434`/`#2515`) | Vio ladder/HEVC/output-check planner, virtual playback dispatch and relay, MULTi audio selection, subtitle font extraction, copy seek anchors |

| E5 | Node runtime | Thin nodes and admission (`#5446`/`#4504`), signed node sources and loopback relay (`#4337`/`#4338`), per-node worker keys | `CatalogPathAuthorizer`, `virtual://` dispatch; per-node keys adopted, with the shared-secret fallback for keyless nodes |

| E6 | Audiobookshelf | ABS 2.38 (`#5802`), socket.io v3 from `#6025`, `#6033` test removal | The fork's single-process `abssocket` until the endpoint is ported |

| E7 | Scanner and ingest | Scanner probe and subtitle-disposition changes, downloads progressive fields, episode order and custom seasons backend wiring | Virtual sources, ingest classification, probe bounds |

| E8 | Feature surfaces | Media issues routes, episode-order and custom-seasons admin API, MDBList browser, collection episode cards, per-dynamic-range subtitle brightness (`#5994`), ChatGPT listing (`#6032`), UDP direct-connections client (`#5469`) | Virtual library settings and collection defaults |



A group that touches playback — the engine, the planner, jellycompat playback

wiring, transcoding, streaming, sessions, or the virtual playback dispatch —

needs the full playback matrix against its gate image before it merges. A

partial run, or a run of the API-only cells, does not validate it. The same

holds for the `:edge` build that carries such a change.



### Playback matrix: the stationary frame-gap flake



The `pr-sub` and `pr-audio` cells intermittently reported a stationary

`worst_frame_gap_ms` of ~1,000-1,300 ms against a 67 ms baseline between

2026-12-13 and 2026-12-15. The failing runs had ~20 presented frames and 3-4

stalls in the 20 s window; passing runs have ~480 frames and no stalls.



A bisect over edge images found no introducing commit. The Dec-10 baseline

image (`16e75635`) and the merges before it (#642, #652, #657, #658, #660) all

read 67 ms, and so does the image that failed earlier: `47c2b86c4` (#661) read

1,017 ms during the 2026-12-14 control and 67 ms today, and the current head

read 1,016-1,259 ms in the full runs before this note and 67 ms in a full

14-cell run afterwards. The same image cannot be both, so the gap is a

sampling condition, not a code regression: a background Chrome tab throttles

`requestVideoFrameCallback`, which the sampler uses, collapsing the frame

count and inflating the gap. The matrix driver now brings the cell's tab to

the front and prints `vis=` at cell start, so a hidden tab is visible in the

log.



Treat a stationary gap whose frame count collapses (tens instead of hundreds)

as this sampling failure and re-run the cell with the tab foregrounded; do not

revert a merge on it. A gap with a normal frame count is a real pacing result.



E2 comes first because E3, E4's HTTP surface, E7's endpoints and every E8

feature are wired through the handler and v2 generation it replaces. E4 and E5

can start on the engine side while E2 is in review, and E6 is independent

enough to run in parallel. Group status is tracked in the pull requests against

`edge`; this table records the boundary, not a schedule.



The per-sync sections below stay as the historical record of what each merge

window kept. Their deferral notes now name the group that adopts the work.



### Promoting edge to main



1. Every group pull request targets `edge`, never `main`. CI runs on the pull

   request and on every push to `edge`.

2. The prod stack runs the `:edge` image. A gate deploys the image under test

   to the prod stack through the Dockhand API (the `silo` stack in the `Unraid`

   environment), runs the playback matrix against it, and then returns the

   stack to `:edge` — never to a branch build or a main build unless the user

   asks for that image specifically. When a new `:edge` build lands, the stack

   is updated to it. The Dockhand stack is authoritative: deploy through the

   API, never from a copied compose file, so the running stack and Dockhand's

   view cannot drift. The run has to cover the fork's virtual playback path and

   a traditional library; one without the other does not validate a promotion.

3. Promote with a merge commit from `edge` into `main`, never a squash: the

   group history names what landed and what a revert would remove.

4. Promotion does not move the prod stack: it keeps tracking `:edge`. Main

   builds stay published as the rollback and release line.

5. `:latest` is never published from `edge`, and `:edge` is not a supported

   release tag.



## Merge procedure



1. `git fetch upstream` and review every commit: subjects plus `git show

   --stat` for each. Pay special attention to dropped or renamed operations,

   parameters, settings keys, and anything touching the files above.

2. Red flags that need a decision, not a blind resolve:

   - A removed API operation: grep `web/src` for its operation ID — if the

     fork's UI calls it, keep calling code working (adapt or vendor a

     replacement) before merging.

   - New hunks in `internal/api/router.go` or `cmd/silo/main.go` near virtual

     dispatch: upstream may reintroduce plugin fallbacks. The invariant script

     catches callers; keep routing core-only.

   - `internal/config/admin_settings.go` changes: check for key renames or

     removed fork-used keys.

   - `internal/playback/audio_select.go` changes: upstream lacks MULTi track

     awareness (`track.Languages`, `trackHasLanguage`) and fine-grained

     regional/script discrimination. Do not adopt upstream `audio_select.go`

     wholesale.

   - `contracts/api/v2/*` and `web/src/api/v2/{operations,schema}.ts` churn:

     expected when upstream changes the contract. These are generated —

     resolve by regenerating (`make apiv2-*`), never by hand-editing.

   - `Dockerfile`, `docker-compose.yml`, `.env.example`, and `.github/workflows/docker.yml` hunks: upstream lacks the

     decoupled `node-base` stage (which enables BuildKit frontend pruning when

     prebuilt assets are injected), shadows Go module layers with cache mounts,

     lacks `buildkit-cache-dance` to persist Go compiler caches, duplicates

     manual frontend builds across runners, and continuously overwrites the `:latest`

     tag on every main branch commit. Do not let upstream merges

     overwrite Vio's optimized build pipeline or revert `:dev` defaults to `:latest`. Note that `.github/workflows/docker.yml`

     is preserved automatically via `.gitattributes` (`merge=ours`, configured by

     `make install-hooks`), while `Dockerfile`, `docker-compose.yml`, and `.env.example` hunks must be reviewed to keep

     the decoupled `node-base` stage, unshadowed module layer caching, the

     pinned base image versions, and the `:dev` image tags. Floating base image tags (`node:22-slim`,

     `golang:1.27`, `debian:trixie-slim`) bump silently and invalidate the

     layer cache and the Go build cache, so the fork pins them to patch/dated

     tags and bumps them as a deliberate change. The build stage's `golang`

     tag must equal the `go` directive in `go.mod`: the Go images and

     `setup-go` both run with `GOTOOLCHAIN=local`, so a lagging tag cannot

     build the module at all. CI and `make verify-fork-invariants` enforce

     both.

3. Merge with a merge commit so fork history stays readable. Never rebase

   pushed history.

4. Verify before pushing: `scripts/check-fork-invariants.sh` (includes gofmt

   and prettier gates — the repo pre-commit hook does not check formatting),

   `go build ./...`, the focused suites for touched areas (`internal/apiv2`

   including the fixtures/document tests that pin the contract,

   `internal/catalog` virtual suites against a disposable DB, `internal/api`

   router tests, web typecheck plus touched step tests).

5. Push. The image pipeline builds from the merge.



## Sync history

Short pointers only; per-sync resolution detail lives in the merge commits
and PR descriptions referenced. The pre-2026-12-28 deferral ledgers that
used to fill this file recorded merge-time shortcuts from the sync-restore
era; they were rewritten on 2026-12-28 under the product principle above
(virtual-first, traditional second, both paths must play, no silent
deferrals). Git history preserves the earlier text.

- 2026-12-28: upstream sync to `eed1fe42ed` (#931) then to `d424ad9f3d`
  (30 further commits in the same PR series): Live TV and dialogue
  subsystems adopted, player claims/planned-audio ported fork-shaped,
  scanner inventory guards wired, specials excluded from series last air
  dates, seed-import conflict targets aligned to the virtual-ownership
  partial indexes.
- 2026-12-28: `edge` promoted to `main` (#930); both trees identical at
  promotion. `main` keeps fork-only workflows (`fork-test.yml`,
  `fork-build.yml`, GHCR PAT fallback).
- Earlier: full upstream merge (#908) plus follow-on syncs (#911–#924)
  reaching 0-behind on ancestry; playback fixes, French audio/subtitle
  prioritization, Vio branding defaults, artwork-repair directory match.

## 2026-12-31 upstream merge e97518e285

- Merged upstream `Silo-Server/silo-server` main `e97518e285` into `edge` with a real merge commit, bringing edge ancestry to parity with upstream while keeping the fork's virtual-library, virtual-playback and traditional playback shape.
- Kept the fork's nine-step setup wizard with Requests and Streaming steps (`SetupWizard.tsx`, `setup-wizard/`, `setup-wizard.css`) instead of upstream #7220's six-screen setup; upstream's `pages/setup/` screens and `/setup/ready` route are not carried until the fork onboarding steps are ported into that flow.
- Kept the fork playback engine, V3 candidate planner, copy/keyframe planning, protocol types, transcoders and Jellyfin virtual-playback router wiring (`internal/playback/*`, `internal/api/handlers/playback*.go`, `internal/jellycompat/{router,handlers_playback}.go`, `internal/api/router.go`, `cmd/silo/main.go`). Upstream playback commits that require re-derivation on this engine — including the paused-session end sweep (#7501), macOS HEVC frame-drop fix (#7504), HDR-to-SDR quality/speed work (#7505), live-channel first-part start (#7205), and the TV channel save/replace slice (#7485) — stay named E4/E8 slices and are not silently dropped.
- Kept fork-absent scanner/book metadata and surrounding slices absent where upstream changed them (`internal/scanner/book_home.go`, snapshot/walk tests, `internal/transcode node` live code, split db-contract lists); their owning E7/E5 slices remain tracked. Kept the fork web tree, database schema/migrations, generated OpenAPI, fixtures and web schema/locales from edge for this merge; porting the upstream web client-perf window and new database migrations remains a named follow-up slice, not a silent drop.
- Follow-up restored the Live TV wiring and web routes the fork-file merge resolution dropped: router/main TV settings, viewer, admin, home-row and live-core wiring, the program-images live part, port reservation, TV blob GC and the scheduled TV task, plus `/live`, `/live/watch`, `/admin/live/*`, `/admin/issues`, `/admin/insights`, `/issues` and `/sign-in-link` routes. Other upstream changes left on older fork files by that merge remain tracked in the adoption backlog and dead-code markers (`//nolint:unused // upstream sync left this declaration unreferenced`) still need call-site ports before the next promotion.
- Follow-up exempted the fork's loopback virtual relay HTTP(S) inputs from upstream #6111's local `-protocol_whitelist file` guard in `fspath` and scanner probes; without it every remuxed or transcoded virtual stream failed with `Protocol 'http' not on whitelist 'file'` while direct play stayed green.

## 2026-12-31 upstream merge d46b5289df

- Merged upstream `Silo-Server/silo-server` main `d46b5289df` into `edge` with a real merge commit, bringing edge ancestry to parity with upstream while keeping the fork's virtual-library, virtual-playback and traditional playback shape.
- Adopted upstream #7511's Silo FFmpeg 8.1.3-silo9 pins in the fork Dockerfiles and macOS node constants; the rest of the upstream window is deferred rather than silently dropped.
- Deferred #7520 Dolby Vision Profile 8.1 RPU brightness matching for a dedicated playback/tonemap port: upstream's transcode/probe/tonemap and sample-thumbnail changes depend on newer playback and tonemap shapes absent from this fork's engine. Kept the fork files across the #7520 surface; the feature stays a named E4 playback follow-up.

## 2026-12-31 upstream merge 6df18e8a37

- Merged upstream `Silo-Server/silo-server` main `6df18e8a37` into `edge` with a real merge commit, keeping edge at upstream ancestry parity and preserving the fork's playback and web shape.
- Adopted #7546 in fork shape: shared `BreakableKey` now lives in `components/BreakableKey.tsx` and the admin device override rows wrap long setting keys between dotted/underscore words like backup restore rows.
- Deferred #7215 (fallback subtitle language when the preferred one is missing) and #7228 (ask for a subtitle language when choosing Always on) to the sync contract/locale lane and a dedicated subtitle-selection/playback port. Both change sync-owned OpenAPI/settings contracts and locale catalogs; #7215 also changes Jellyfin/apiv2 subtitle selection behavior. Kept the fork files across both surfaces and recorded named follow-ups instead of silently dropping the features.

## 2026-12-31 upstream merge f31fc570bc

- Merged upstream `Silo-Server/silo-server` main `f31fc570bc` into `edge` with a real merge commit, keeping edge at upstream ancestry parity and the fork playback shape.
- Adopted #7553 in fork shape: tiered detected shared_buffers caps for small/medium/large containers (`postgres_tune` plus its tests), deferred-memprofile startup marker and omnibus PostgreSQL/s6 configuration, and `-trimpath -s -w` server strips in the fork Dockerfile while keeping the fork Go build cache mount and `POSTGRES_TUNE_MEMORY_BUDGET_PERCENT=75` default. Omitted the upstream Docker workflow hunk to keep fork workflows untouched.
- Adopted #7556 omnibus s6 readiness/start tweaks, #7555 chapter-thumbnail start logging moved off the startup path (`logStart` plus synctest), and #7558 quiet artwork access logging with `unquiet`/`cutShort` and its tests.
- Deferred #7552 software-transcode CPU-limit threading to a dedicated E4 playback port: its changes target upstream `softwareDecodeThreadLimit`/`softwareEncodeThreadLimit` helpers absent from this fork's transcode shape. Kept the fork playback files and recorded the named follow-up instead of a silent drop.

## 2026-12-31 upstream merge dc76146b19

- Merged upstream `Silo-Server/silo-server` main `dc76146b19` into `edge` with a real merge commit, keeping edge at upstream ancestry parity and the fork scanner/playback shape.
- Adopted #7550 in fork shape: procmem native-trim/quiet-hook registration and dynamic release hooks, idle database pool reset, workpoll/pglock node admission tweaks, scanner burst accounting, and metadata image-cache/local-artwork-copy queue changes with their tests. Kept the fork startup sequence in `cmd/silo/main.go` (registered the native trim and quiet hook before startup; omitted upstream's standalone transcode/proxy early branches absent from this fork) and kept the fork image-cache enable check because the fork's `ImageCacheProcessor` lacks the upstream outage tracker.
- Deferred #7519 people search accent/typo forgiveness to a dedicated catalog search slice: it adds a `normalize_person_name` migration, rewrites `PersonRepository` search around new person search SQL, and needs a catalog DB contract entry outside the fork's unified DB contract list. Kept the fork catalog files and docs and recorded the named follow-up instead of silently dropping the feature.

## 2027-01-01 upstream merge 9d10e1ac08

- Merged upstream `Silo-Server/silo-server` main `9d10e1ac08` into `edge` with a real merge commit. Adopted #6955's blobstore local-artwork open fast path (`openregular` helpers, filesystem wiring, tests and blob-storage docs) cleanly with the fork tree.

## 2027-01-01 upstream merge e10fc10dc0

- Merged upstream `Silo-Server/silo-server` main `e10fc10dc0` into `edge` with a real merge commit, keeping edge at upstream ancestry parity and the fork scanner/catalog shapes.
- Adopted #7340 in fork shape: podcast rescans skip unchanged shows by their stored fingerprint, admin refresh paths carry `WithPodcastReread`, and the fork docs and unified DB contract list record the new tests (kept the split `db-contracts/internal/scanner.txt` entry folded into the fork's unified list).
- Adopted #6966 episode filter-list reads per show (`episodeShowValuesSource` and browse call sites) with its DB pin test, and #7414's `catalog_item_change_queue` plan-stability migration with its two DB pin tests. Kept the fork's existing item-change outbox test alongside the new plan tests.

## 2027-01-01 upstream merge 3425e79ca5

- Merged upstream `Silo-Server/silo-server` main `3425e79ca5` into `edge` with a real merge commit, preserving the fork scanner/catalog/mediaprobe shapes.
- Adopted #7345 background-share database flow in fork shape: new `database/background_share.go` pool share limiter and tracer integration, pglock connection discard helper, postgres metrics, library-ingest `WithBackgroundShare` wiring, taskmanager match_media wiring, metadata lease release context propagation and the database/metadata contract tests. Kept the fork metadata worker without the absent upstream `withSearchIndexProvider` helper and folded the split database contract list entry into the fork's unified list.
- Deferred with named follow-ups: #5789 first-page cursor count skip (fork QueryExecutor preview cursor shape differs), #6960 jellycompat date-sorted episode index (needs fork episode repo/bookmark/migration port), #7335 scanner subtitle-folder listing cache (fork lacks the upstream walkListings layer), and #7369/#7370 mediaprobe Matroska chapter/AC-3 fastpath changes (fork mediaprobe lacks the newer container reader/fastpath test shapes). Kept the fork files across those surfaces rather than silently dropping the perf work.

## 2027-01-01 upstream merge d875cae7d6

- Merged upstream `Silo-Server/silo-server` main `d875cae7d6` into `edge` with a real merge commit, preserving fork naming/metadata/scanner/playback shapes.
- Adopted #7571's naming fast paths for deepest library root and ASCII subtitle suffix comparison.
- Deferred with named follow-ups: #7042 local-artwork observation grouping plan rewrite (the fork reconcile query shape does not meet the upstream plan assertion yet; needs a dedicated metadata artwork batch), #6943 same-named people identity separation (large person repo/catalogseed/metadata merge plus sync-owned fixtures/OpenAPI/web changes), #7390 manga chapter batch reads and #7578 audiobook skip batching (fork book scanner shapes differ), #7577 remote/apiv2 long-poll and playback remote polling (playback remote surface needs its own matrix-gated port), #7572 httpstream pooled writer buffering (fork tests and writer shape differ), and #7576 event socket viewer-scope batching (fork socket auth shape differs). Kept fork files across those surfaces and recorded every follow-up rather than silently dropping the changes.

## 2027-01-01 upstream merge 67a8785c8b

- Merged upstream `Silo-Server/silo-server` main `67a8785c8b` into `edge` with a real merge commit, keeping edge at upstream ancestry parity and the fork naming/playback/userstore shapes.
- Adopted #7589 YouTube date-built episode numbers in fork shape: labeled episode codes up to nine digits, date-built range bounds, notification ordinal exclusion, section/watchtogether/web notification updates, docs and combined naming tests.
- Deferred #7574 playback AdminDefaults progress-threshold caching to an E4 playback port (it changes playback/jellycompat handler wiring and needs full matrix gating), and #7123 webhook-sync mark-unplayed history-lock coordination to a dedicated userstore/webhook-sync batch (fork progress/watchstate shapes differ and its new DB contract tests use split list files). Kept the fork files across both surfaces and recorded named follow-ups rather than silently dropping them.

## 2027-01-01 upstream merge b059e6c217

- Merged upstream `Silo-Server/silo-server` main `b059e6c217` into `edge` with a real merge commit, keeping edge at upstream ancestry parity and the fork playback shape.
- Adopted #4684 admin settings save recovery in fork shape: `useSettingsForm` reload handling, connection checks tied to checked values, staged Redis db ownership and updated admin settings surfaces/tests.
- Deferred #4622 detached-stop watch-time accounting and #4625 admin-stop termination recording to an E4 playback port: both depend on upstream playback end-claim/planstore/protocol shapes and a new playback attempt migration absent from this fork, and need full matrix gating. Kept the fork playback files and docs and recorded both named follow-ups instead of silently dropping them.

## 2027-01-02 upstream merge 1f43696fd2

- Merged upstream `Silo-Server/silo-server` main `1f43696fd2` into `edge` with a real merge commit, keeping edge at upstream ancestry parity and the fork mediaprobe shape.
- Adopted #7601 in fork shape: Dolby Atmos and HE-AAC detection now reads the audio frames in the container probe fastpath (`container_aac.go`, AC-3/E-AC-3 frame parsing, Matroska/MP4 wiring) instead of falling back to FFprobe, with the upstream mediaprobe and scanner parity tests.

## 2027-01-02 upstream merge 592fda18e1

- Merged upstream `Silo-Server/silo-server` main `592fda18e1` into `edge` with a real merge commit, keeping edge at upstream ancestry parity and the fork metadata/TV shapes.
- Adopted #7579 in fork shape: artwork image-cache queue metrics now count only due and running jobs instead of waiting jobs, with updated workmetrics rules/docs/tests. Kept the fork processor without the absent upstream `storageHeld` guard and recorded that prerequisite in the follow-up note.
- Deferred #7557 admin channel-collection ordering to the sync contract/web/TV slice: it changes sync-owned OpenAPI/fixtures/operations/schema and locale catalogs plus admin TV web UI, and needs coordinated client work. Kept fork files across that surface rather than silently dropping the feature.

## 2027-01-02 upstream merge 3c018bbae4

- Merged upstream `Silo-Server/silo-server` main `3c018bbae4` into `edge` with a real merge commit, keeping edge at upstream ancestry parity and the fork playback/scanner/metadata shapes.
- Adopted #7333 scheduled library scan firing claims across a cluster (startup runs, lost-claim coverage, calendar/daily/weekly trigger changes and worker tests) and #6153 library metadata refresh ending publishes `metadata_updated` and drops cached Home rows (resolved list cache eviction, realtime event envelope and adminjob tests kept alongside fork tests), plus docs.
- Deferred with named follow-ups: playback/jellycompat/web player commits #7583, #7582, #7149, #7147, #6542 and #5170 to a dedicated matrix-gated E4 playback batch; metadata refresh commits #7154, #7146, #7140, #6860 and #5437 to a fork-shaped metadata refresh batch; scanner extras/probe-repair commits #7337 and #6914 to E7 scanner/mediaprobe; and noderouting #7580 to the playback routing batch because it changes playback handler metrics and needs the full matrix. Kept fork files across all deferred surfaces and recorded every named follow-up.

## 2027-01-02 upstream merge 406e16327f

- Merged upstream `Silo-Server/silo-server` main `406e16327f` into `edge` with a real merge commit, preserving fork playback/scanner/metadata/web shapes.
- Adopted #6154 cache event-bus publish deadlines with Redis context-deadline clients and tests, and #6678 diagnostics manifest number-expansion bounds with contract tests, docs and the unified DB contract entry.
- Deferred with named follow-ups: #7261 playback transcode cleanup, #6927 jellycompat history paging, #6544/#5243 web player menus and skip pills, #7575/#7388 intromarkers, #7148 chapterthumbs and #7139 mediaartifact to their dedicated surfaces; #7263 metadata trailers, #6156 catalog watchlist paging, #6929 people titles, #6150 sections layout validation, #7267 settings effectiveness checks, #7260 Audiobookshelf session sign-out (with migration), #6677 history-import memory, #6873 downloads cleanup, #7350 scanner extras overlap, #5788 canceled-request logging, and #7606 settings-search test fix to named fork-shaped batches. Kept fork files across those deferred surfaces.

## 2027-01-02 dead-code cleanup

- Cleared the upstream-sync dead-code backlog before promotion: five `nolint:unused // upstream sync left this declaration unreferenced` markers were stale on declarations wired by #945 (Live TV image fields and control handlers), so only their marker comments were removed. The remaining 163 unreferenced declarations and their unused imports were removed: origin-decision grants, TV socket cue helpers, nodecontrol proxy helpers, metadata localization helpers, audiobook HLS helpers, download transfer slot helpers, and catalog/backup helpers that no fork call site uses. No runtime call site changes.
- This removes dead declarations only; the unported upstream behavior behind them stays in the adoption backlog and is not claimed as landed.

## 2027-01-02 upstream merge 952ecf942a

- Merged upstream `Silo-Server/silo-server` main `952ecf942a` into `edge` with a real merge commit, preserving fork playback/scanner/catalog/web shapes.
- Adopted #7381 SMTP password spacing on sign-in, #7376 log/diagnostics cleanup interval schedules with trigger tests, #7379 cast-photo caching following artwork caching changes, and #7539 scan-progress writes throttled by the clock. Folded the new taskmanager and scanqueue DB contract entries into the fork's unified list.
- Deferred with named follow-ups: #7268 overlapping library folder playability (wide playback_v3/catalog/audiobooks/scanner refactor), #7280 trusted-proxy loopback addresses (sync-owned OpenAPI/route inventory/router and client-IP changes), #7281 Audiobookshelf config/session database changes (Audiobookshelf batch), #7297 Jellyfin sign-in limits (jellycompat session store batch), #7363 signup environment settings (backup/settings contract batch), #7279 Watch Party invite public address (web/watchtogether batch), #7270 disabled library create flow (libraries API/schema batch), and #7372 impossible collection schedule sync throttling (catalog collection batch). Kept fork files across those deferred surfaces.

## 2027-01-02 upstream merge 94e0a08149

- Merged upstream `Silo-Server/silo-server` main `94e0a08149` into `edge` with a real merge commit, preserving fork playback/remote shapes and contracts.
- Adopted #7565 in fork shape: remote-playback handoff credentials may read the profile's Live TV guide/channels and tune/watch/stop TV live sessions, with the `home_rows` capability check disabled for handoffs and middleware tests updated; kept fork OpenAPI/schema doc strings unchanged.
- Deferred #7566 cross-device TV channel move/share/control and #7568 room-wide channel changes to a dedicated remote-playback E4/E8 port because they add new remote playback channel/tune protocol and sync-owned OpenAPI/fixtures/web schema. Kept fork files across those surfaces and recorded both named follow-ups.


## 2027-01-02 deferred-window adoption: remote TV channels (#7566, #7568)

- Adopted #7566 (move, share and control TV channels across devices) and #7568
  (change the channel in every room at once) in fork shape: remote playback
  channels protocol, `remote_channels_v1` capability, OpenAPI/fixtures/web
  schema and DB contracts all updated with the fork's own contract files;
  remote sync stays untimed while mutations are timed.
- No upstream work is deferred from this window; the earlier #7566/#7568
  deferral note is superseded by this adoption.
