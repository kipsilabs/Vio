# Fork divergence (Vio)



This repo tracks upstream `Silo-Server/silo-server` with deliberate Vio

divergences. Read this before merging upstream — an upstream change that looks

innocent can silently undo one of these. The merge procedure below plus

`scripts/check-fork-invariants.sh` exist so both humans and AI agents catch

that before it ships.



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

| Upstream non-goals | Not adopted: the fork may explore remote/debrid-backed library integrations (Live TV/IPTV/DVR, `.strm`-style remote-URL playback) that upstream permanently rejects. Upstream non-goals changes must not silently reimpose scope here; the Apple/Google store risk stands and any shipped integration owns it | `AGENTS.md` (Non-goals section) | merge-procedure review |

| Contribution docs | Pre-upstream-#2016 evidence policy kept: screenshots/recordings only when explicitly requested; upstream's `Show visible changes` gate, the PR-template Evidence section, and the visible-change check agent are not carried; `docs/ai-contributions.md` keeps the same carving. Upstream CONTRIBUTING/AGENTS/template merges that reintroduce them must be re-reverted | `CONTRIBUTING.md`, `AGENTS.md`, `.github/PULL_REQUEST_TEMPLATE.md`, `docs/ai-contributions.md`, `.macroscope/check-run-agents/visible-change-evidence.md` | `scripts/check-fork-invariants.sh` |

| V1 retirement | `/api/v1` is retired with upstream (#3200): the main API listener answers `410 client_upgrade_required` on every v1 route except the health/ready probes and three Vio-only operations that still have no v2 operation — deleting a catalog item (`DELETE /api/v1/admin/items/{id}`), purging a collection's zero-storage items (`POST /api/v1/admin/collections/purge-virtual`), and a plugin's dynamic config options (`POST /api/v1/admin/plugins/installations/{id}/config-options`). Those three are registered ahead of the tombstone and must move to `/api/v2` before the carve-out is removed. `contracts/api/v2/migration-inventory.json` freezes the pre-retirement inventory so the migration ledger and scenario-catalog coverage gates keep validating the historical alpha surface; `contracts/api/v2/offline-routes.txt` is regenerated against the tombstones. | `internal/api/router.go`, `internal/api/v1_tombstone_test.go`, `contracts/api/v2/migration-inventory.json` | `verify-migration-ledger`, `verify-scenario-catalogs`, `verify-offline-routes`, `internal/api/v1_tombstone_test.go` |

| Virtual transcode worker dispatch | Virtual library sources (`virtual://`) resolve to pre-resolved stream relay URLs (`/source/<token>/...`) and dispatch to pooled remote transcode worker nodes for video transcoding, while direct play and progressive remux remain restricted to the integrated API path. The transcode node path authorizer permits approved relay stream URLs | `internal/api/handlers/playback_v3.go`, `internal/api/handlers/playback_transport.go`, `internal/jellycompat/virtual_playback.go`, `internal/jellycompat/streams.go`, `internal/transcodenode/path_authorizer.go` | transcodenode, jellycompat, and api handlers playback suites |

| Jellyfin virtual playback wiring | `NewRouter` must copy all twelve virtual-library dependencies from `Dependencies` onto the `PlaybackHandler` it constructs (`VirtualMediaResolver` through `AllowPrivateStreams`). Upstream's `router.go` has no such assignments, and resolving a merge in its favor dropped them: with `RemoteStreamRelay` nil every `/Videos/{id}/stream` answers `502 PlaybackUnavailable` while `PlaybackInfo` still succeeds because the unbound prober is a no-op. A merge touching `internal/jellycompat/router.go` or `handlers_playback.go` must keep the assignments and their router-level propagation test | `internal/jellycompat/router.go`, `internal/jellycompat/handlers_playback.go`, `cmd/silo/main.go` | `internal/jellycompat/router_virtual_playback_test.go` (`TestRouterWiresVirtualPlaybackDependencies`), invariant script |



### Upstream work deliberately not adopted



These were parked when a merge-time decision had to be made. The adoption

program above brings them back in scope: the copy-group rework and the

start-ready pipeline are E4, signed node sources and per-node keys are E5, and

the UDP direct-connections path is E8. The notes below record why the fork did

not take them in a merge, not a permanent refusal.



- The candidate-list V3 planner rework (#3946/#3948) is carried: the candidate

  planner (`candidate_planner_v3.go`, `candidate_routes_v3.go`,

  `candidate_video_v3.go`, `plan_refusal_v3.go`) is the production route through

  `planPlaybackOnceV3`. `planPlaybackWalkV3` stays in `internal/playback/plan_v3.go`

  for the shadow parity test. Portable pieces that were kept: the remux

  range-refusal helper and transport feature, the HLS copied-AAC

  (`aac_adtstoasc`) path, and the detached terminal-scrobble helpers.

- Upstream-added tests whose subject the fork does not implement were dropped;

  tests for surfaces upstream retired with `/api/v1` were removed with them.

- Signed node source grants and the core loopback relay (#4337/#4338) are

  adopted: `internal/nodesource` mints and opens grants and runs the loopback

  relay, and trickplay, chapter thumbnails, downloads and media samples consume

  relayed inputs through it. The fork keeps `CatalogPathAuthorizer`

  (`internal/transcodenode/path_authorizer.go`) and its direct `virtual://`

  dispatch as well. Per-node keys and thin nodes remain deferred (next note).

- The copy-group rework (#1770/#4400/#4434/#2515) is deferred. The fork keeps

  its copy planner — `copySegmentPlan.seekTarget`/`segmentSeekPosition`,

  `StartSegmentNumber`, `StreamOriginSeconds`, and `CopySeekAnchorResolved` —

  and the files that only make sense with upstream's `copyGroupAssembler`

  (`copy_fmp4.go`, `copy_group_assembler.go`, `copy_keyframe_resume_test.go`)

  are not carried. The deferral preserves the fork's segment numbering and

  seek-anchor behavior; porting the assembler is a separate project.

- Per-node worker keys are adopted: the credential registry is built at

  startup, refreshed on the minute and on node changes, and one keyring signs

  every worker call — native playback and stream handlers, the

  Jellyfin-compatible manifest and segment relays, the subtitle-sync sampler

  and the node capability fetches. A node with an issued key signs with it; a

  node without one, or one the registry has not loaded yet, falls back to the

  shared `auth.jwt_secret`, so a partly keyed fleet behaves as before.

  Issuing a key (`Repository.IssueNodeKey`, an administrator action) makes it

  effective within one registry refresh. What remains is operational: issue

  keys across the fleet, then optionally wire `TranscodePool.SetKeyCheck` so a

  keyless transcode node takes no new work. Until every node has a key that

  check stays unwired on purpose: it would filter keyless nodes out of route

  planning. Node result headers keep the fork's `X-Vio-*` names (see

  `internal/downloadprepare`).

- The fork's start-ready pipeline (`transcode_startup.go`, `prepare_file.go`,

  `prepare_progress.go`) and its tests are the ones to keep on a merge:

  upstream's rework there changes when a transcode is declared ready and how a

  hardware start falls back, and the fork's tests pin the older contract.

- Direct connections (#5469) are adopted: `internal/directconn` runs the UDP

  engine, `internal/apiv2/direct_connections.go` serves the admin capabilities

  and status operations, the web admin section configures it, and

  `internal/streamtelemetry` and `internal/streamtoken` serve the session

  surface. `cmd/silo/main.go` starts the engine and `go.mod` carries the QUIC

  dependency.

- The TrueHD progressive-MP4 remux fix (#5502) is adopted in the candidate

  planner and the walk: both convert TrueHD on the progressive route, where

  FFmpeg's MP4 muxer refuses a stream copy.



### Known gaps



- `internal/apiv2/requests.go` `requestMediaSeasonsOf` maps `RequestSeason` to

  the v2 `RequestMediaSeason` without a poster URL, and that schema has no

  `poster_url` field at all. `RequestSeason.PosterURL` therefore reaches no

  client, so seasons whose artwork is an absolute provider URL render without

  it. Carrying the field through needs a contract addition, not a local mapper

  edit.



## Upstream adoption program (:edge)



Upstream work is no longer parked: everything upstream ships is adopted, either

wired into the fork's shape or synced into the fork's version of a file when the

two conflict. Vio stays virtual-library-first and keeps working traditional

libraries, so a port is only done when both paths work on the adopted code.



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



## Deferred upstream adoption



The 2026-11-27 sync merges upstream's non-playback work and keeps the fork's

playback engine. Upstream's playback/session rework is **not adopted at this

base**; it is deferred as a project, not dropped by accident. The adoption

program above now owns it (E4, E5 and E8).



Deferred upstream projects:



- Playback engine and session handling: #5269, #5293, #5412, #5438, #4641,

  #4604, #4639, #5117, #4476, #4572, #5180, #4621, #4478, #4620, #5144, #5133.

- Transcode-node job admission and thin-node work: #5446, #4504, and the

  signed node-source/thin-node runtime (already listed under "Upstream work

  deliberately not adopted").

- Admin Insights and the Playback History rework: #5279, #5321, #5301, which

  are built on the #5269 session/history schema.



The sync also keeps the fork's API/UI layer at this base, because upstream

rewrote the handler and catalog files those divergences sit on:



- `internal/api/handlers` and `internal/catalog`: virtual-library reads,

  collections and poster handling, version liveness, and the handler views the

  fork's v2 layer serves.

- `internal/apiv2`: upstream's v2 files call handler and catalog APIs that only

  exist in upstream's rewritten handler layer.

- `web/`: the app consumes the pinned v2 contract; upstream's web changes ride

  with the deferred v2 surface.



A future adoption therefore starts by porting the fork handler layer onto

upstream's `items.go`, `collections.go`, collection repository and detail

reads, then moves `internal/apiv2` and `web/` with it. The deferred upstream

handler and catalog fixes from this window (item collections, card

availability, profile request blocking, version-liveness reads, poster

handling) come with that work.



Reason: the fork's playback engine is a deliberate divergence

(`internal/playback`, the virtual-library playback paths, the compat wiring,

and #482–#495). The upstream projects above rewrite the same session, copy,

stream-end, and history machinery those divergences sit on, and their

generated contracts and admin views follow it. Adopting them is a separate

project with its own validation, not a merge-time conflict resolution.



What a future adoption implies:



- Take upstream's `internal/playback` and `internal/transcodenode` wholesale,

  replace the fork planner (`plan_v3.go`, `transcode.go`) and the virtual

  playback dispatch (`playback_virtual*.go`, `internal/jellycompat` virtual

  wiring), and keep the #482–#495 fixes by re-deriving them on the new engine.

- Rebuild the apiv2 session/history/insights surfaces and their generated

  contracts in the same change; the admin sessions payload, playback history

  fixtures, and the Insights breakdowns move together.

- Re-run the fork's virtual-library playback suites and the compat router

  wiring test; both pin behaviour the rework changes.



### Fork fixes carried inside the deferred surface



These fixes sit on the fork engine/API and are preserved with it. Each is part

of why the surface is deferred rather than merged hunk by hunk.



| Fix | What it keeps |

| --- | --- |

| #482 | Undated empty seasons render and page correctly (catalog season reads). |

| #483 | The request dialog's TVDB/TMDB season-source picker (`season_source` on requests, detail read, `media_requests.season_source`). |

| #485 | Plugin identity headers under both `X-Vio-*` and the documented `X-Silo-*`. |

| #487 | Provider preview requests use `no-referrer` (web image preview). |

| #490 | Jellyfin virtual playback wiring: every virtual-library dependency reaches `NewRouter`'s `PlaybackHandler`; without it `/Videos/{id}/stream` answers 502. |

| #492 | On-demand virtual identity repair, off by default. |

| #493 | Virtual probe bounds for detail reads and liveness checks. |

| #495 | Copy-seek retry escalation between segment restarts. |



## 2026-11-30 sync deferrals



The 2026-11-30 sync merges upstream `bc17dc05` (198 commits) and keeps the

deferred surfaces above. This window added upstream features whose backend

landed in adopted packages while their HTTP and UI surface stayed with the

deferred handler and v2 generation:



- Media issues: `internal/issues`, the issue notifier, plugin trackers, the

  issue worker and their migrations are adopted. No `/api/v2/issues*` route is

  registered, nothing constructs the service, and `docs/issues-api.md`

  describes an unrouted API until the handler layer is ported.

- Episode order and custom seasons: the metadata renumber and refresh backend,

  episode numbers, provider and file numbers, `unlisted`, and their migrations

  are adopted. There are no episode-order or custom-seasons admin endpoints,

  and the library API carries no `episode_order_provider` field.

- Private MDBList profile lists and the admin MDBList list browser: adopted in

  `internal/watchsync` and `internal/collectionutil`; their routes wait with

  the same adoption.

- Library collection episode cards: the handler field is absent; collections

  work without the enrichment.



Support code ported so adopted packages build against the fork's catalog

generation:



- `internal/catalog/upstream_sql_helpers.go`: `EpisodeNumberingSQL`,

  `EpisodeProviderNumberSQL`, `SpanningFilesSQL`, `EpisodeNamedByFileSQL`.

- `internal/catalog/episode_lookup_upstream.go`: `RefreshSeriesAirDates`,

  `GetBySeriesAndFileNumber`, `GetBySeriesAndProviderNumber`.

- `CreateFolderInput.EpisodeOrderProvider` in `folder_repo.go`. The

  `MovePairs` helper was ported into `internal/catalog/reattribute/move_pairs.go`

  and stays there; the 2026-12-09 second window brings only upstream's

  `HasUserStateSQL` into `reattribute.go`, because the ported `MovePairs` is

  behavior-identical and keeping it avoids deleting a Go file on a

  metadata-only branch, which forces the lint job into whole-tree analysis.

- The fork's MDBList client is kept; upstream rewrote it for the

  personal-collections stack. `mdblist.AccountList` and

  `collectionutil.MDBListMaxEntries` are ported so the adopted watch-sync code

  compiles.



Reason: the fork's handler, catalog and v2 layers are one generation. Adopting

upstream's new API surface means porting the handler layer onto upstream's item

and collection reads first, which is the project the sections above describe.



## 2026-12-03 sync: adopted and kept



The 2026-12-03 sync merges upstream `66459f94` (48 commits) and keeps the same

deferred surfaces. It is the first sync after the fork's subtitle and session

fixes (#504, #507), so the audit below was done per file rather than by

directory.



Adopted from upstream:



- Direct connections: `internal/directconn`, with the additive `netaccess`

  path fields and `auditmutation` constants it needs.

- The tone-map CUDA helper (`CUDAInitDeviceArgs`) and the new media-sample

  image fixtures, without upstream's Dolby Vision chain (below).

- The metadata artwork slot-lock refactor (it keeps the fork's local-art rule).

- The sanitized section-config decode error, ported into the fork's sections

  package because the fork catalog has no `ConfigDecodeError`.

- Dependency bumps: `coder/websocket`, `tailscale.com` (now a direct

  dependency), `shunpike` 0.1.3, `aws/smithy-go` 1.28.5.



Kept on the fork side where upstream would have dropped fork behaviour:



- `internal/tonemap`: the fork's Dolby Vision option (`apply_dovi` only for

  `SourceDolbyVision`), not upstream's `gpuDolbyVisionOption`/

  `softwareDolbyVisionOption`. Upstream's fixtures were aligned to this chain.

- `internal/watchtogether`: the fork's fallback-reason literals; upstream's

  typed `playback.Terminal*V3` constants do not exist in the fork's playback.

- `internal/downloadprepare`, `internal/downloads`: the fork shape, because

  upstream's progressive-video flag needs

  `playback.TranscodeOpts.SourceVideoProgressive`, absent here.

- `internal/config/admin_settings_test.go`: upstream's paused-session-timeout

  cases dropped with the deferred session rework.

- `internal/api/router_v2_household_test.go`: the fork's seven-argument

  `v2Dependencies`.



One upstream line taken over the fork's, deliberately: `AllSourceKinds` includes

`SourcePQFullRange` again. The fork's omission contradicted its own `probe.go`,

which appends `pq_full_range` whenever `FilterConvertsFullRange`, and the

playback protocol doc's statement that the software executor's inventory

includes it. That omission came from `4add6c32`, a rollback whose other removals

the fork later restored.



Support code ported so adopted packages build against the fork's catalog:

`catalog.ReconcileEpisodeMembershipsInTx`, additively, for `catalogseed` import

reconciliation.



## 2026-12-03 sync: 36 upstream commits



Merges upstream `83a3738e` (36 commits) into `main`. The conflict count is much

smaller than the previous sync (83 files), and almost every conflict is in a

surface the fork owns.



Taken whole from the fork side, not file by file: `web/`, `contracts/`,

`internal/apiv2/`, `internal/api/`, `internal/catalog/`,

`internal/jellycompat/`, `internal/playback/`, `internal/transcodenode/`,

`internal/proxy/`, `internal/noderecipe/`, `internal/audiobooks/`,

`internal/scanner/`, `internal/downloadprepare/`, `internal/downloads/`,

`internal/sections/`, `internal/themesongs/`, `cmd/silo/`, the playback

protocol doc and v3 fixtures, `.golangci.yml`, and `scripts/ci/db-contracts.txt`.



Whole trees, not just conflicting files, matter here: taking only the

conflicting files left upstream's new files inside those trees referencing

fields the fork does not have (`RecipeCard.AudiobookFiles`,

`DeliveryCapabilityV3.DV8BaseLayerCompatibilityIDs`,

`TranscodeOpts.SourceVideo*`, `videoFilterOption`,

`TranscodeSession.requestFrontier`), and the Go build failed. The beta

Audiobookshelf 2.38 rework (#5802), the scanner probe and subtitle-disposition

changes, the downloads progressive fields, and the playback keyframe-group

refactor (#5759) and parallel-prefetch fix (#5763) are therefore not adopted in

this sync.



Adopted from upstream: the 92 files outside those trees, including the

direct-connection test change (`e3047ba4`), new migrations, the mediasample,

backup, nodecontrol, nodesource and auth changes, and the ABS compatibility

spec scripts.







## 2026-12-09 sync: adopted and deferred



Upstream `76be4b251` (7 commits after `b121178c`) is merged selectively.



Adopted:



- `#5916`: the artwork storage sweep keeps artwork that is being re-cached.

- `#6025`: the shunpike v0.2.0 engine, peerhttp3 transport and direct-connection

  tests. `cmd/silo/main.go` now registers an API replica presence and uses a

  deadline Redis client for the engine lease; the fork's virtual-library wiring

  in the same file is kept.



Kept on the fork, therefore deferred with their surfaces:



- `#6025`'s socket.io v3 migration and `#6033`'s abssocket test removal: the fork

  keeps its custom single-process `internal/audiobooks/abssocket` on socket.io

  v2, which is part of the deferred Audiobookshelf 2.38 rework (`#5802`). The

  `internal/compat/zishang520-webtransport-go` module and the v2 dependency

  stay until that endpoint is ported.

- `#5994` (per-dynamic-range subtitle brightness): the settings contract, key

  and web surface move with the deferred web layer.

- `#5928` (artwork link lifetime and long cache headers) and `#6026` (Jellyfin

  image caching): the handler, apiv2, jellycompat and artwork-serve surface is

  deferred.

- `#6032` (ChatGPT provider listing): the web surface is deferred.



The merge commit records upstream as its second parent, so these commits are

ancestors but their changes are not in the tree. Re-adopting one means porting

it on top of the fork handler/web layer, not merging upstream again. The

focused verification for this window: `go build ./...` in the vips image, the

`internal/directconn`, `internal/metadata` and `internal/audiobooks/abssocket`

suites, and `scripts/check-fork-invariants.sh`.



### 2026-12-09 second window



Upstream `82d2a3b42` (5 commits after `76be4b251`) is merged selectively.



Adopted:



- `#6038`: an Identify that corrects a match starts its merge and artwork pass

  from the stored item without the previous match's unlocked provider artwork,

  and clears the previous title's localized text and artwork inside the

  identity transaction.

- `#6040`: an Identify prepares the request again before each later language

  pass, so a pass reads the corrected provider IDs instead of writing the

  previous match's IDs back.

- `#6041`: a correction that re-anchors a series deletes the previous show's

  unlinked episodes and prunes the seasons they empty, and clears the previous

  show's text, IDs, ratings, numbering, provider artwork and localizations

  inside the identity transaction. This also brings upstream's

  `HasUserStateSQL` into `internal/catalog/reattribute`; `MovePairs` stays in

  the fork's ported `move_pairs.go` (see the 2026-11-30 section).

- `#6044`: the `8.1.3-silo4` FFmpeg tarball pin in both Dockerfiles.



Deferred:



- `#6031` (versioned avatar uploads and long cache headers): the avatar

  handlers, profile settings sync, router, `/api/v2` contract and artwork cache

  sit on the deferred handler/apiv2/web surface, alongside the long cache

  headers deferred with `#5928` and `#6026`.



The metadata fixes build on the artwork slot-lock refactor adopted on

2026-12-03 and applied without changing the fork's local-art rule. Verification

for this window: `go build ./...` in the vips image, the `internal/metadata`,

`internal/catalog` and `internal/catalog/reattribute` suites, and

`scripts/check-fork-invariants.sh` (its whole-tree gofmt gate still reports the

pre-existing `internal/playback/session.go`, which main already ships and CI's

lint accepts).



## Edge adoption: E2a catalog reads



The first E2a pull request ports upstream `#5842`'s catalog read rules: the

collection page read (`LibraryCollectionPage`), `ListVisibleByIDs`,

`CustomRowItems` and the hidden-rating order rules (`rating_sorts.go`,

`CollectionOwnOrder`, `CollectionDefaultOrder`, `isHiddenOwnFallback`). The

native resolver, section rails and custom filter/genre rows now consult the

rating-source policy (`Dependencies.RatingSources`), which `cmd/silo` builds

once and shares with the section fetcher and collection service.



Deferred with E2b/E2 parity: `#5842`'s Jellyfin collection listing and Play all

order. `internal/jellycompat` still has no `RatingSources` dependency, so its

`EffectiveCollectionSort` and smart-member readers keep the pre-port shape until

the handler parity pass.



## E4 adoption slices



E4 replaces the deferred playback engine. It ships as mergeable slices, each

one pull request off `edge`, each validated by the FULL playback matrix

(`--full --cells all`) against its branch image before merge. A slice that

regresses after merge is reverted on GitHub, re-gated, and the next slice

continues from the reverted edge.



Order and boundary:



1. E4.1 session and history schema: adopt upstream's session/history store and

   its migrations, and port the fork's virtual session fields onto them. The

   rest of E4 builds on this schema.

2. E4.2 start-ready pipeline: replace `transcode_startup.go`,

   `prepare_file.go` and `prepare_progress.go` with upstream's contract, and

   re-derive the fork's readiness and hardware-fallback tests on it.

3. E4.3 admin insights and playback history: #5279, #5321 and #5301 on the

   E4.1 store, with their `/api/v2` surfaces and admin views.

4. E4.4 copy groups: the copy-group assembler (`copy_fmp4.go`,

   `copy_group_assembler.go`) and the fork's seek-anchor behaviour re-derived

   on it. The TrueHD remux fix (#5502) landed ahead of it in #600.

5. E4.5 candidate-list planner (#3946/#3948): adopted. The candidate planner

   is the production route; `planPlaybackWalkV3` stays in `plan_v3.go` for the

   shadow parity test.



Note on the NVENC output-size pin (tried, reverted as #583): the upstream

helper pins a CUDA decoded graph's output size only when the source video

facts are known, and the fork's frozen recipe does not carry those facts, so

the initial execution and the thawed re-execution of one session diverged

(`TestNVENCSDRBaseInitialAndThawedRecipeUseIdenticalFFmpegArgs`). The pin

returns with the recipe-metadata part of E4.2, after the frozen recipe carries

the source width, height and decode choice; until then it stays out.



Other upstream playback files were checked for a portable slice and stay out:

`transport_generation.go` duplicates the fork's `sgen` segment-generation

fencing, which already answers a stale playlist request; `past_end_segment.go`,

`stream_end_recorder.go`, `segment_recovery.go` and `keyframes/hevc.go` compile

only against upstream's session internals. The portable pieces that did land

are the shared manifest writer and the NVENC pin with its recipe fields.



Decisions:



- The fork's V3 planner, virtual playback dispatch and relay, MULTi audio

  selection and subtitle-font extraction stay until the slice that touches

  them, and that slice re-derives their tests on the adopted code. No slice

  deletes one of those behaviours without a replacement test.

- Slices merge on a green gate, not on a schedule; a merge that regresses is

  reverted, not patched forward in place.

- The full matrix runs on every slice, including E4.3: its session/history

  reads sit on the same store the playback paths write.



### E6 scoping decision



The fork's ABS listener covers the client playback and library surfaces:

library browse, item detail with audio files, tracks, chapters and sidecar

`libraryFiles`, play sessions, bookmarks, collections, playlists, feeds,

shares, stats, progress, sign-in and API-key sign-in. The 2.38 work that

remains is one coordinated surface rather than merge-time slices:



- the admin and edit routes (accounts, backups, cron, libraries,

  notifications, server settings, and author, series and cover edits) need an

  admin service and a catalog editor the fork does not have, and must keep the

  fork's Owner rules and library access;

- socket.io: the fork's `abssocket` is built on

  `github.com/zishang520/socket.io/v2`, which speaks the modern socket.io

  protocol (Engine.IO 4) that Audiobookshelf's current clients use, so the

  upstream `#6025` work is not a protocol migration here. What remains is

  cross-replica fan-out — the hub is in-process unless an external adapter is

  injected — and an end-to-end check against a real client, which needs the

  ABS listener's address outside the deploy script's scope;

- `PATCH /me/password` landed with its own auth service carrying the settings

  store, because the listener's sign-in service has none and cannot read the

  password policy. The route is limited to the account's primary profile

  signed in with a session token, and shares the sign-in rate limit. A

  password change keeps existing sessions and ABS tokens, as Silo's own route

  does; revoking them is a product decision, not a port.



Neither is a file-drop port; each lands as a branch with its own tests. The

client-surface slices (item files, sidecars, ebook, API-key sign-in) already

landed.



Status after the admin and stats slices: the account and API-key routes (list,

read, create, update, delete), the session routes (list every account, open

sessions, delete one or a batch), the server and year stats, one account's

listening activity, the collection batch add and remove, playlists made from a

collection, Continue Series (shelf and hide), narrators, share links (creation,

the public page, streaming, progress and download), collection and series RSS

feeds, provider-backed search, the password change and the metadata provider

list are adopted on the fork's stores. The ABS listener on its own port answers

`/ping`, `/status` and `/healthcheck` as 2.35, and its Socket.io endpoint

completes an Engine.IO 4 handshake, so the modern clients are served.



The advertised ABS version is 2.38.0, matching upstream: the sign-in Sessions

page's routes are served. `abs_sessions` stores one row per token, so a

migration adds `sign_in_id`: the issuance path allocates one per sign-in and

writes it to the access and refresh token minted together, and a rotation

carries the id over from the token it replaces. `GET /api/me/sessions` lists a

caller's live sign-ins from their refresh tokens, marking the one its token

belongs to, and `DELETE /api/me/sessions/{id}` revokes every token of one of

the caller's sign-ins. Rows minted before the migration each carry their own

id; they expire normally and the next rotation groups their pair.



What remains is the public half of shares and the surfaces that need a new

scope rather than a handler:



- `/public/share/{slug}` and its track, cover, download and progress routes

  serve a shared book to anyone holding the link. They need the share session

  cookie and an unauthenticated stream path bounded by the share's own expiry

  and download flag; the management routes already store the share.

- Collections and series RSS feeds (`/feeds/collection/{id}/open`,

  `/feeds/series/{id}/open`) need a scope the feed table does not carry yet:

  it is keyed by one book, and a collection or series feed has no single book.

- The provider-backed metadata search routes and custom metadata providers

  depend on the plugin catalog's provider registry, not on the ABS listener's

  stores.

- socket.io v3 and `PATCH /me/password` stay as described above.



### E4.1 scoping decision



The session/history schema E4.1 depends on is already in the fork; every

upstream migration for playback sessions, admin history, analytics and daily

metrics exists here. The slice is therefore the session code alone.



A file-drop port is not viable: upstream's `past_end_segment.go`,

`stream_end_recorder.go`, `keyframes/hevc.go` and the segment helpers compile

only against upstream's session internals (session `streamEnd`, the fMP4 box

helpers, the keyframe index fields). `paused_timeout.go` is the one file that

compiles alone, and it is inert without the rest of that session.



Decision: E4.1 lands as one coordinated branch that adopts upstream's session

store and lifecycle, re-derives the fork's virtual-session fields, probes and

replacement tests on it, and keeps the virtual playback dispatch and relay

wired throughout. It is gated by the full matrix like every other slice.



Status after starting that branch: upstream's `session.go` carries none of the

fork's virtual-session state. The fork-only surface is 41 methods plus the

`VirtualSource*` fields and the armed-probe bookkeeping — the virtual source

binding, probe pending/outcome/verified-inventory transitions, replacement

arming, auto-fallback and the binding-scoped row updates. Copying upstream's

session over the fork's leaves the virtual handlers and their tests without

their methods, so the port is a re-derivation, not a merge.



Choice: the session engine replacement stays parked as its own project; the

lane keeps adopting portable E4 pieces onto the fork engine (the shared

manifest writer, the recipe source fields, the NVENC pin, the download

source fields all landed this way). A later pass that replaces the engine

must bring the 41 virtual methods and their tests with it, and is gated by

the full matrix before it merges.



## Deferred upstream slices



These upstream commits are not ports: each conflicts with a surface this

fork rebuilt, and forcing the file drop would either revert a fork feature or

land untested data-integrity logic. They stay on the adoption list until the

surface they need is re-derived in the fork's shape.



| Upstream | Surface | Why it waits |

| --- | --- | --- |

| #6115 Matroska keyframe bounds | `playback/keyframes` | The fork's index is a different shape and already bounds the top-level scan, takes a context through the reads and has its own cue-coverage check with a 20,000-child cluster cap, so upstream's HEVC IDR and remux-primer pieces do not exist here. The BlockGroup child bound landed in fork shape as #778: a crafted group fails instead of walking every element. |

| #5764 MPEG-TS copy playlists | `playback` planner and v3 handlers | Already present in fork shape: `configurePlannedCopyTimelineV3` and the `KeyframePlanned`/`KeyframePlanResume`/`KeyframePlanSeconds` transport fields publish planned copy remuxes as seekable timelines. Upstream's hunks collide with existing code, so nothing to port. |

| #6073 node report gzip | `streamtelemetry` codec, `nodecontrol` | Landed in fork shape as 3f75f2cea: node report and log gzip, refusal backoff and session batching, with the log and session readers. The stored-telemetry codec was already compact in this fork's own wire format (`omitempty`/`omitzero` tags and non-nil decoded maps); compared with upstream main its only delta is the `Transports` telemetry field, which is upstream's transport-path telemetry rather than this change. |

| #6109 media no-store headers | ABS media handlers, jellycompat router | Landed as a fork-shaped pass over the byte-serving routes (`private, no-store` plus CDN/Surrogate, Vary on the auth headers); the ABS JSON routes keep their weak ETags. |

| #6230 already landed; #6263 NFO edit after a match | metadata service sidecars | Re-derived in fork shape as #794: after a match or refresh writes a matched item, the service stores a first-sight sidecar baseline (item and series children) through the existing check machinery, insert-if-absent, so an edit made after the match is seen as a change by the next check instead of becoming its baseline. Differences from upstream: the baseline is written right after the commit rather than inside the match transaction, with the fork's existing check machinery rather than upstream's pre/post stamp and `unsettled` sentinel. |

| #6107 Jellyfin Web build env | `jellycompat/web_component.go` | The environment allowlist for the installer's git and npm subprocesses landed earlier in fork shape (`webInstallBaseEnv`, `TestWebInstallBaseEnvDropsServerSecrets`). The rest landed as #780: a pinned release must resolve to its verified upstream commit before patching or running npm, automatic release selection only picks pinned versions, and the fork's install fixture uses an unpinned two-part version because a pinned one needs the real upstream commit. |

| #6237 scanner replacement roots | scanner | Landed after a fork-shaped DB test replaced the upstream file the fork does not carry. |

| #6198 scanner parallel walks | `scanner`, `libraryingest` | Batched writes and presence tracking were already here; the directory listings ahead of the walk landed as #756. The TV quiet-window tail is adopted in fork shape: a finished scan flushes the TV series-root quiet window (`SeriesRootMatchQueueRepository.FlushQuietWindow`, `MatchWorker.FlushTVQuietWindow`, and the executor calls it per match scope instead of waiting when the matcher supports it). |

| #6293 slow-encoder segment wait | `playback` recovery | Landed in fork shape as #759: `slowEncoderStillWriting` reads the partial segment's temp-file activity, so a stale head with an encoder still writing waits instead of restarting. Upstream's prefetch waiter accounting is not needed for that intent. |

| #6350 series-page season and episode browsing | `web/src/pages/ItemDetail` | Redundant for this fork: `SeriesContent` already renders `SeasonCarousel`/`SeasonRail` and the fork has `SeasonContent` and `EpisodeContent`. Adopting upstream's page would replace the fork's implementation instead of extending it. |

| #6397 native API probes on the Jellyfin listener | `jellycompat` router | Adopted as #762: `/api/v2` probes answer an RFC 9457 `jellyfin_compat_endpoint` problem instead of being canonicalized as compatibility routes. |

| #6380 settings revision 36 | settings contract | Landed as #767 + #768: the version-sort schema accepts the `automatic` preference, revision 36 lists the Connection path setting for tvOS and defaults version order to automatic, with regenerated bindings. |

| #6394 recovery keeps the recipe on a direct-path move | `api/handlers/playback_v3.go` | Adopted in fork shape as #774 and #775. #766 added the attribution types and reader and #772 writes a start's plan and transport; #774 labels that transport from the request, because the fork learns the path from `netaccess.PathFromContext(...).Direct` (set by `directconn`'s HTTP/3 wrapper) where upstream reads a client-sent `media_transport`; #775 counts a move between the two paths as a path failure, once per plan in an attempt, bounded by the attribution. Upstream's request fields and `directRequestFromContext` are not needed and stay out. |

| #6393 lone playback sample does not cap Auto over Direct | `playback/connectionstore`, handlers | Re-derived: the fork's `connectionstore.Key` keys every request as `local`, `remote:<hmac>` or `provider:<name>`, including one that arrived over the direct path, so one playback sample becomes the whole reading for a path the automatic probe never measured. Upstream gates this on a `direct:` key label; here the gate is the request's `netaccess.Path.Direct`. |

| #6415 Continue Watching fixed-time minimum | `userstore`, `config`, playback and progress handlers | The server side landed as #781: `playback.min_resume_unit` chooses `percent` or `minutes` and `playback.min_resume_minutes` sets 1-60 minutes, read through one `userstore.ThresholdsFromSettings` shared by native playback, offline progress sync and Jellyfin playback, with completion decided before the floor. The web admin control waits for its three new translation keys, which are sync-owned (`web/src/locales/{en.json,keys.ts}`, silo-translations#299). |

| #6435 direct path waits briefly for the host's confirmation | `directconn`, playback handlers | The direct-connection half landed as #782: `settle.go`, the listener wait before an answer of 421, the path-claim backoff and the new `DirectState` methods, with the fork's enrollment-audit test kept. The handler-side waits (start, replan, probe receipt) stay deferred: they live in upstream's direct-request wiring (`playback_direct.go`, `playback_receipt.go`, `media_transport`), which this fork does not carry. The handler-side wait has no call site in this fork: transports come from the arrival path (`netaccess.PathFromContext`) and the direct listener already waits in `settle.go`, so there is no client-declared direct transport to wait for. The commit's generic replan fixes are adopted in fork shape: `lockReplanV3` uses a context-aware weighted semaphore so a canceled waiter releases its slot, `acquireReplanSlotV3` checks the request context before queueing, and the locked attempt re-read rejects `StoppedAt` before reserving or replaying a replan lease. |

| #6447 custom card overlays API and UI | overlays admin API, web, locales | Deferred: it builds on the #6456 card overlay refactor (now adopted in #800), but adds strings to the sync-owned `web/src/locales/{en.json,keys.ts}` and a new admin API surface with its own migration; it needs its own branch. |

| #6444 key-based access for proxy nodes | `streamtoken`, node/proxy control plane, web schema | Deferred: a breaking upstream feature that rebuilds proxy-node access around Ed25519 stream tokens and removes the Postgres/Redis/SECRET_KEY dependency for proxy nodes; it spans 314 files, changes the v2 schema (`web/src/api/v2/schema.ts`, sync-owned here) and needs its own project branch. |

| #5994, #6015 settings entries (rev 32, 34) | `contracts/settings/v1` | This fork's manifest reads revision 37 but omits one upstream entry: `playback.subtitle_brightness` (#5994, revision 32). `ui.card_unstarted_episode_counts` (#6015, revision 34) is adopted in fork shape: manifest and `settingskeys` entry, settings contract and definition, the real `useUnstartedEpisodeCounts` hook (capability-gated) and the Badges switch row in `CardOverlaySettings`, with the card badges honoring it. The fork's sync-owned locale catalog lacks #6015's three message keys, so the row reuses `web.settings.device.saveFailed` for save errors and `web.settings.interface.loadFailedDescription` for read errors, and leaves the settings-search entry out until the catalog catches up. #5994 stays deferred with its web/admin surface. |

| #6396 / #6395 catalog completion probes on the primary key | `catalog` playable-target resolver, played flags, watchlist visibility | Adopted in fork shape: the fork's own `OFFSET 0` probes now write `completed IS TRUE` in `itemUserFlagsSQL`, `watchlistVisibleSeriesPredicate` and `resolvePostgresTargets`; the column is NOT NULL so the rows match and the partial cursor index no longer fits, keeping each per-row probe on the primary key without upstream's CASE/unnest shape. |



| #5928 image link retention | `artworkkey`, `artworkurl`, S3 headers, collection uploads | Adopted in fork shape. The cache policy (`artworkkey/cache.go`), shared artwork serving (`artworkserve`), the 72-hour URL window in `artworkurl` and the S3 signer, S3 upload Cache-Control, and the offline/trickplay header constants landed in `49d58e4c0` and `ca3821719`; the 76-hour replacement retention migration (with the collection poster/backdrop triggers), `catalog.ArtworkReservations`, the upload handlers' reservation wiring and the backup/docs updates landed on top. `VariantResult.Revision` lives in `internal/imageutil/shared.go`, so #6195 builds on it. |

| #6066 local art across libraries and mounts | `catalog`, metadata image jobs | Adopted in fork shape: each library records the local art it offers per slot (`local_artwork_observations`, migrations 20261208144542 and 20261208191736), one selector decides across libraries under a shared title lock, plus per-run catalog planning (`database.PlanPerRunArgs`), explicit image reread requeue and worker build heartbeat naming. Fork conflicts resolved by keeping the ctx-aware local image reader and moving the old `facetPlanArgs` caller to `PlanPerRunArgs`. |

| #6195 decode artwork once | `imagecache`, `imageutil`, metadata cache processor | Landed as 8aa4d476c in fork shape (already an ancestor of edge); re-checked in this batch and no upstream delta remained. |

| #6451 Pick what you love speed and diversity | `recommendations`, handlers, catalog, web | The server side landed as #785: eligible IDs cached per access scope through `catalog.IDListCache`, a grouped ranking that blends catalog picks with weekly TMDB trends and titles popular across accounts, anime limits, access/match/poster rechecks when hydrating, `original_language` on picker cards, and the DB tests with their `db-contracts.txt` entries. The web picker rewrite landed on top of #785 in fork shape: profile-scoped draft cache keys, optional rounds, prefetch only on a live events connection, picker invalidation and offscreen-page discard when access changes, and interrupted-save recovery (`tasteSeedDraft.ts`, `tasteSeedRound.ts`, `TasteSeedSaveProgress.tsx`). The fork keeps its `localStorage` dismissed flag, written when the viewer skips, finishes, or has no changes to save. `invalidateAccessDependentState` resets only the picker cache, not `recKeys.discover()`, because this fork does not reset Discover on access changes. |

| #6456 aligned card badges and watch-status sizing | `web/src/components/overlays`, `ItemDetail` | Adopted in fork shape on top of #789: shared top flex row, `TopFittedBadge`, `overlayBadgeGeometry`, container-query watch-status sizing, wide watched checks, progress-bar clearance and the new overlay tests landed; the fork's episode components (`EpisodeRow`, `SeasonCarousel`, `SeasonEpisodeGrid`, `EpisodeCarousel`) pass watch state into `CardOverlays`, and `CardWatchedBadge` is removed. Fork adjustments: the fork's upcoming-episode UI is kept; #6015's opt-in unstarted-episode count setting landed separately in fork shape. |

| #6460 wait for the first Direct path on cold starts | `directconn` settle/state | Adopted the directconn half in fork shape: a registered `direct_only` peer with endpoints and no confirmations yet gets the existing bounded `pathSettleBudget` wait, and the settle key uses the endpoint-only claim until the first confirmation. The handler-side lookup capacity changes belong to upstream's client-declared direct-request layer, which this fork does not carry. |

| #6365 historyimport episode index lookups | `historyimport`, `catalog` | Adopted in fork shape: `catalog.EpisodesByProviderNumberSQL` replaces the per-row predicate so batch and single-record imports check provider numbers first and fall back to displayed numbers on unnumbered episodes; `TestMatchAllEpisodeReadBudget` is pinned in `db-pins.txt`. |

| #6229 hide episodes without an accessible file | `watch_tonight`, `catalog`, `historyimport`, `jellycompat`, `sections` | Adopted in fork shape: Watch Tonight fills past unavailable progress episodes and reports incomplete swipe pages, Next Up filters inaccessible successors before limiting, history import keeps source hides while a paused episode is offline, and Jellyfin series resume and smart-collection expansion require a present serving file. The fork's `watch_tonight` and discover test fixtures were unified for the new `FetchPresentEpisodesByContentIDs` seam; upstream's resolver-fixture BoxSet DB test does not apply to this fork's handler shape. |

| #6289 skip workers that refused the source on a software retry | `transcodenode`, playback route retry, contracts | Deferred: it depends on upstream's `nodesource.ErrMountUnresponsive` and the keyed direct-request start-retry exclusion layer (`keyRetryFromContext`/`refusedNodes`) that this fork does not carry, and its worker-protocol header change includes `contracts/api/v2/openapi.json`, which is sync-owned here. |

| #6457 keep series artwork visible when switching episodes and seasons | `web/src/pages/ItemDetail`, `catalogRead` | Adopted in fork shape: the fork's `EpisodeContent`/`SeriesContent`/`SeasonContent`/carousels carry series bridge state and pending-episode markers, `useCatalogItemDetail` keeps the previous detail as placeholder only when the prior read succeeded from the same library/series, and the page keeps the previous page mounted inert while an item switch loads. Restored the fork's missing dialog portal-suspension context; upstream `EpisodeCard`/`SeasonPicker`/arrange controls have no fork counterpart. New fork-shaped `navigation.test.tsx` covers the artwork continuity. |

| #6356 attach local extras on the first scan | `scanner`, `metadata`, `libraryingest`, migrations | Adopted in fork shape: deferred movie-extra attachment for first scans and pending versions, extras-only match claims/retries and former-owner handoff, with the three upstream single-file Goose migrations and the new DB contracts. The fork's root-aware extras classifier, dedup-4 skeleton flow, two-argument probe and longer availability comment are kept; upstream's absent scanbench pipeline and NFO retry test are omitted because the fork retries unmatched items on every ingest. |

| #6161 keep a newer resume point when an abandoned session expires | playback receipts, planstore, userdb, userstore, migration | Adopted in fork shape: progress/stop receipts carry accepted times, resume ordering uses `resume_at`/`resume_session_id` with the guarded upsert and clearing trigger (single Goose migration 20261212044323 and SQLite schema equivalent), expiry sweeps use a history-only receipt that does not move the resume point, and the fork's virtual playback path, alias serialization and traditional-library writes are preserved. |

| #6137 Your Requests and Recently Requested home rows | `requests`, `sections`, handlers, web | Deferred: the server side ports cleanly, but the web row labels and descriptions use seven new `web.home.rows.*` message keys introduced in the sync-owned locale catalog by #6139; the fork's `web/src/locales/{en.json,keys.ts}` do not carry them and this lane cannot edit those files. Revisit once the sync lane brings the catalog keys. |

| #6358 keep the requested version's error when no alternate plays | `api/handlers` playback v3 version fallback | Adopted in fork shape: the fork's inline start, replan and candidate-evaluation alternate hunts no longer promote the first sibling failure over the requested/mounted file's refusal, `planWithoutLowerVersionV3` returns the final attempt's refusal, and subtitle remap failures skip the candidate (keeping the fork's subtitles-off degrade path for a version missing the track). Added a fork-shaped start test for the requested non-retryable `transcoding_disabled` refusal; docs updated. |

| #5820 hide titles with chosen custom tags from a profile | `catalog`, admin profile API, web, locales | Deferred: the feature spans 152 files and adds new admin/profile API fields and contract fixtures in sync-owned `contracts/api/v2/*`, `web/src/api/v2/schema.ts` and `web/src/locales/{en.json,keys.ts}`, with new profile settings and web admin surfaces; it needs its own project branch after the sync lane brings the contracts and catalog keys. |

| #6048 keep a stale refresh's localization off a corrected item | `metadata`, `catalog` localization | Adopted: localization writes carry the identity they were fetched under, so a refresh racing a correction waits, sees the re-anchored identity and stays out; a write under the current identity lands as usual. Added the catalog DB contract and updated the metadata tests. |

| #6309 compress plugin web assets under weak ETags | `plugins` HTTP proxy, content tests | Adopted: plugin web assets (`.wasm`, `.js`/`.mjs`, `.css` with matching media types) keep the plugin's opaque ETag but expose it weakly on full GET/HEAD 200/304 responses so the listener can negotiate a coding; range/partial, `no-transform`, writes and mismatched media types keep the strong validator, and 304s add `Vary: Accept-Encoding`. Merged the fork's `httpheader` import alongside `httpetag`/`httpstream` and added the validators test. |

| #6472 keep the seek bar moving when HLS skips a gap | web `VideoPlayer` | Adopted in fork shape: hls.js `BUFFER_SEEK_OVER_HOLE` updates the pending seek to the element's post-gap position when the hole starts at the outstanding seek, `resolveSeekAt` updates the pending ref/state through `rememberPendingSeek`, and room-held pending seeks stay unheld. Kept the fork's pending-seek context/origin bookkeeping, room-held seek ref logic and mock playlist loader; added the upstream gap-skip test. |

| #6474 tune H.264 Speed and Quality presets for AMD VAAPI | `playback` SDR presets, `tonemap` | Deferred: the change extends upstream's SDR capability/preset layer (`internal/playback/sdr_capabilities.go`, `sdr_presets_test.go`) from #6088, which this fork does not carry; it needs a fork-shaped SDR capability layer first. |

| #6466 tone map AMD VAAPI HDR on Vulkan | `tonemap`, `playback`, `transcodenode`, contracts | Deferred: 47 files including node capability protocol changes and sync-owned `contracts/api/v2/breaking-approvals.json` + `openapi.json`; needs its own project branch after the sync lane updates the contract. |

| #6009 resolve episode-list artwork once per page | `jellycompat` batch loaders | Adopted in fork shape: episode target scans no longer presign artwork per row; after the rows are released, `presignCompatEpisodeTargets` batches still/backdrop/logo/poster presigns for the whole page. Kept the fork's series-image thumbhash/backdrop fields, episode type literal and pending-seek-equivalent scan fields; added the episode artwork batch DB pin and panic-isolation DB contract. |

| #6348 read backup blobs ahead while copying | `internal/backup` | Adopted unchanged on the fork's backup shape: blob copy reads ahead into bounded buffers while writing objects, with the restore-set write using the same stream path; added the upstream blob tests. |

| #6482 hover feedback for muted links and remove buttons in high contrast | web `app.css`, appearance settings | Adopted in fork shape: muted links get the high-contrast underline unless they already have a hover background, muted destructive icon buttons fill on hover, and the border override is wrapped in `forced-colors: none`; kept the fork's text-weight/text-scale high-contrast rules and base-color settings class unchanged. |

| #6484 skip inaccessible render nodes when balancing GPU jobs | `playback` hwdevice | Adopted in fork shape: render-device balancing filters device lists with `deviceOpenable` instead of `os.Stat`, so a node that exists but cannot be opened is skipped; test helper renamed to `fakeOpenableDevices`. Did not pull in unrelated upstream default-device/ToneMapProbeDevice helpers absent from this fork. |

| #6405 Intel media driver that encodes on Panther Lake | Dockerfiles, Intel runtime scripts/docs | Adopted in fork shape: keeps the fork's pinned `debian:trixie-20251020-slim` runtime base, adopts the pinned Intel libva/gmmlib/media-driver/libmfx-gen versions, checksum manifests (`scripts/intel-media.sha256`, `scripts/intel-opencl.sha256`), media-driver install block, ldconfig and runtime docs updates. |

| #6417 finish a scan while one of its roots is hung | scanner, libraryingest | Adopted in fork shape: post-scan matching/retries/sidecar checks filter scopes under roots the scan found unreachable (`onlineScopes`), theme discovery skips owners under/containing offline roots while keeping cached themes, and scanner call sites pass unreachable roots. Uses the fork's `fspath.ReadDir` in theme discovery because the fork does not carry upstream's `scanWalkListings`; added the offline-root DB contract. |

| #6303 show a long-running series' cast on its request page | `requests`, `metadata/tmdb`, apiv2, web | Deferred: adds a new TMDB cast path plus changes to sync-owned `contracts/api/v2/openapi.json` and `web/src/api/v2/schema.ts`; needs its own branch after the sync lane updates the contract/schema. |

| #6481 show a retry when catalog pages pause offline | web catalog paging, library browse, audiobooks, person/search views | Adopted in fork shape: `useCatalogWindow` exposes `isPagePaused` for visible pages paused by the offline data library, keeps loaded titles while the next page waits for reconnect, reports retry busy only while a read really fetches, and the catalog/library/audiobook/person/search views show `CatalogPageNotice`/`RefreshFailedNotice` with retry; adapted to the fork's `Catalog` count header variable, single-column letter-bar notice offset and existing component shapes. Upstream's removed `LibraryBrowse.test.tsx` path stays absent in this fork. |

| #6483 keep Jellyfin Web available during a reinstall | `jellycompat` web component installer | Adopted: reinstall alternates between the version directory and `.reinstall-<version>` names so the active release is untouched until the atomic `current` symlink swap; staging moves an inactive release into the disposable workspace before removal, checks cancellation before activation, cleans the previous copy after commit and uses `Lstat` in release validation. |

| #6160 start each v2 socket re-check outside the request's trace | `api/handlers` realtime sockets | Adopted in fork shape: the fork keeps its per-socket re-check loops rather than upstream's shared `socket_close.go`; `socketCheckContext` detaches the upgrade request span while preserving deadlines, cancellation and values, and is used by the native events, admin logs, playback control, Watch Together and v1 events socket authority checks. Added a synctest trace/value check and updated the observability doc. |

| #6391 Direct covers a plan's subtitles and fonts | direct-connections docs | Adopted: documents that plan subtitle/font URLs stay relative and are fetched over the same local route as a `direct_only` plan's stream, and that a `direct_only` failure does not lower learned bandwidth. |

| #6251 withdraw a chapter intro the season comparison contradicts | `intromarkers` analyzer, markers, scanner | Deferred fork-shaped re-derivation: upstream carries new `recap.go`/displaced-chapter state and marker/scanner plumbing that collide with the fork's intromarkers analyzer shape; porting needs its own slice preserving the fork analyzer/backfill paths. |

| #6006 read series card watch counts by key range | `userstore/pgstore`, handlers, notifications | Adopted in fork shape: the key-range rollup SQL and `SeriesEpisodeRollupStore` counts already landed in a649970a4; this slice completes the review follow-ups by dropping `EpisodeParentCompletionStore` and its Postgres query, wrapping the interest-hook decorator without completion capability, reading fallback episodes separately from the page's own flag read so a list/progress failure leaves only those parents unplayed without counts, skipping fallback listing once the request is canceled, logging via `ctxerr`, and porting the generic-plan/key-range DB test and docs wording. |

| #6169 pick badge files through a rank-ordered index | `catalog` overlay summaries, migration | Adopted: takes upstream's overlay summary query with the rank-gated resolution/range fast paths, top-1 lookup per card via the new `idx_media_files_overlay_winner` migration (20261210133336, single Goose file with CONCURRENTLY), bounded batches, unified tie order matching `overlays.bestFile`, and the updated DB/plan tests. Replaces the fork's older inline tie-order query while keeping the fork's `overlays.BuildSummary` fallback behavior. |



| #6008 stream watched episodes by date viewed | `catalog` query builder/cursor/executor, web catalog | Adopted in fork shape: leaf-scope watched-is-true uses the completed-play array, candidate-limited queries keep per-row completion, `SourceOrderOnly` preserves the array for section See All orders, and cursor pages opt into the play stream on a copy (`forCursorPage`) with JIT off, estimated totals (`total_exact` false except a whole-result first page), and the generic-plan-safe `completed IS TRUE` probe. Adapted to this fork's cursor executor without upstream's `prepareCursorPagePlan`/`PreviewCursorIDs` and `typeWheres`, and to its `browseTypeEpisode`/`showResultCount` names. Added the DB contract/pin entries, tests, API docs and the web estimate test. |

| #6120 guide uninstall from an existing node install | `nodeinstall` Darwin pair command | Deferred: the fork does not carry upstream's `pair_darwin.go` pairing command or its installer paths; the guidance belongs with a fork-shaped node installer update. |

| #6479 save rating limits and title allowances together | `userstore/pgstore` allowances | Adopted: allowance changes now take the account preference-settings lock before the account/profile row locks, matching profile-set writes and avoiding the lock-order cycle. Kept the fork's allowance code shape; upstream's absent `app-keys.md` and `profile_set_tx.go` comment-only edits were omitted. Added the DB contract/allowance test. |

| #6480 report library removals when emptying trash fails | `scanner`, `libraryingest`, `scanqueue` | Adopted: failed trash sweeps now still publish membership removals from the committed scan result, and scanqueue/scanner carry the removal reporting path; new `TestFailedTrashSweepReportsRemovalsDB` contract registered. |

| #6485 match same-day episodes by default order | `metadata` series structure | Adopted: same-day episode matching falls back to the default provider order when air dates tie, with updated series structure tests/docs. |

| #6478 preserve buffered playback across Jellyfin server handoffs | `jellycompat` playback sessions, `playback` activity | Deferred: depends on upstream shared-progress SQL/margins and pause-timeout/session-activity refactors (`SharedProgressSQL`, `SharedProgressMargin`, `NoProgressSessionGrace`, `ByProgress`) that this fork does not carry; needs a dedicated playback slice after those pieces, with full matrix gate. |

| #6431 filter and page playback problems and refused starts | admin insights API, web | Deferred: 37 files including sync-owned `contracts/api/v2/openapi.json`, fixtures, `web/src/api/v2/schema.ts` and locale catalog entries; needs the sync lane to land the contract/schema/locales first. |

| #6346 watchlist listing leaves out finished series | `docs/catalog-api.md` | Adopted: documents why the watchlist title listing omits finished series. |

| #6408 cap dependency spans per background job trace | `telemetry`, `workmetrics` | Adopted: each background job attempt records at most 1,000 dependency spans, later calls still count in metrics, the job span reports omissions, and past-budget calls clear the sampled flag so worker nodes do not extend the trace; docs and tests updated. |

| #5905 show AI Services load error when providers fail | `web/src/pages/admin-settings/AISettings.tsx` | Adopted in fork shape: settings or provider-list load failure now shows an alert with Retry, keeps a successful settings form on re-read failure, and holds the skeleton while queries are pending/paused. Reuses the existing `web.common.ui.loadError.generic` message because the upstream `web.admin.settings.ai.page.loadError` key is sync-owned and absent from the fork locale catalog. Upstream's removed test file stays absent. |

| #6274 correct intro timings shifted by missing recaps | `intromarkers`, `markers`, `scanner` | Adopted: suspect chapters are checked against the recurring theme on the file and verified corrections survive provider refreshes; affected seasons are revisited via intro signatures with cached fingerprints, unverified chapters/copies are withheld from automatic sharing, concurrent withdrawals/probes are guarded under the row lock, and the recap offset/alignment pipeline is ported with docs, tests and the new DB contract. |

| #6227 show episode playback history from both series menus | `web/src` media navigation, item menu and action bar | Adopted in fork shape: `buildPlaybackHistoryHref` maps a series to `series_id` and other items to `media_item_id`; `MediaItemMenu` and `ActionBar` use it. Because this fork has no issues `reportKind` prop, `ActionBar` takes an explicit optional `historyType` passed by `MediaUserActionBar`/`WatchedActionBar` from `item.type`; added the navigation unit test. |

| #6090 EVALSHA search sessions, conditional plugin index fetch, gzip OTLP and Meilisearch uploads | `catalog` search indexer/session, `plugins` catalog/index cache, `telemetry`, `httpstream` | Adopted: search sessions use EVALSHA scripts, the plugin repository index fetch is conditional and cached, Meilisearch document uploads gzip and fall back to plain on refusal, OTLP exports default to gzip with request-gzip helper support, docs and tests updated. Kept the fork's deleted `search_indexer_sync_db_test.go` and `search_session_account_test.go` absent. |

| #6357 keep the first plugin run on schedule across restarts | `taskmanager`, `plugins` task registry, backup, migration | Adopted: default plugin task schedules record when first saved in `task_default_first_seen` so restarts and saved schedules preserve the interval from the saved or first-seen time; first-run claims wait for prune and validate default triggers, with docs, tests and DB contracts updated. Added the migration and backup table list; avoided duplicating the already-present saved-schedule DB contract line. |

| #6070 shared HTTP negotiation, ETag/Vary helpers, HEAD fix, small-body fallback | `internal/httpetag`, `httpstream`, `apiv2` precondition helpers, playback subtitle cache | Adopted: RFC 9110 entity-tag grammar moves to `internal/httpetag` with apiv2 wrappers; compression negotiation and Vary helpers are shared, HEAD is decided before encoders, responses without declared length hold raw body up to 256 bytes, trailers/panic/abort behavior is fixed, and cached embedded WebVTT adds Vary. Kept this fork's existing `httpstream/vary.go` AddVary and admin-collections shape (no MDBList account-list endpoint, virtual provider unavailable mapping), and the fork's extra ETag sentinel test import. |

| #6094 precompress static frontend files at build time | `web/vite.config.ts`, `internal/server` frontend serving | Adopted: Vite precompresses bundled and public assets to `.br`/`.gz` sidecars with quality/size rules and stale sidecar cleanup; the Go frontend handler serves precompressed sidecars with shared httpstream negotiation/ETag/Vary helpers and immutable body handling. Kept fork's pruned `vite.config.test.ts` shape (precompress tests updated, unrelated upstream catalogParts tests omitted). |

| #6276 index smart collection rules for subtitle language and Dolby Vision | `catalog` query builder/executor, migrations, backup/frontend checks | Adopted: two Goose migrations add immutable subtitle-sidecar and Dolby Vision predicate functions plus a GIN sidecar+embedded language index, partial Dolby Vision index, expression statistics and ANALYZE; rules render indexed predicates with inline fallback for old-schema restore checks, and statements with those predicates plan per run via `ruleQueryArgs`. Kept this fork's cursor executor shape (no `PreviewCursorIDs` prerequisite; `scanTuple` uses `e.queryRow` on the pool). |

| #6112 reject synthetic language tags in AI translation | `lang`, `subtitles/ai`, `metadata/translation`, `catalog` detail, handlers | Adopted: AI translation validates BCP 47 targets, rejects synthetic/private-use/reserved tags, folds prompt-equivalent scripts/regions while preserving script/region for languages the prompt cannot name, drops synthetic source hints, caps plain translate jobs per account per hour (counting transcribe_translate only without a transcription quota), and adds a concurrent translate-quota index migration. Kept the fork's virtual-media transcription tests alongside the new tests. |

| #6086 forward S3 preconditions/ranges and skip storage reads on revalidation | `blobstore`, `s3client`, `artworkserve`, `branding`, `trickplay`, `jellycompat`, `apiv2` | Adopted: S3 GetObject forwards conditional/range options with safe plain-read fallback and correct 416 handling; artwork serving rechecks weak/listed validators before 206/304, branding serves cached bytes/HEAD with one settings read, and trickplay sheets serve conditional/HEAD metadata through shared httpetag. Registered Jellyfin HEAD trickplay sheets and updated the fork route manifest; kept fork's deleted `image_stream.go` absent. |

| #6072 smaller search thumbnails and on-demand series Watch Together episode | `web/src` search/not-interested artwork widths, series watchtogether wiring, Start Party sheet | Adopted in fork shape: search result and Not interested thumbnails request the `searchThumb` poster rung on every page request; a series page loads its next-up episode for Watch Together only when needed and holds Create while the season/episode read is in flight; the sheet derives its target from the current default and resets a stale local pick on reopen/item change. Kept the fork's existing React import shape and used its `S# E#` episode subtitle formatter instead of adding the absent upstream `episodeSubtitle` helper; tests updated. |

| #6545 show series name above episode title in Featured | `web/src/components/HeroBanner.tsx` | Adopted in fork shape: episode slides show `series_title` as the heading with the episode title beneath and the live region announces both; kept the fork's text-only hero (absent upstream title-logo/art state) and added the series-heading test alongside the fork's hold tests. |

| #6546 restart Silo from Maintenance | `web/src/pages/AdminMaintenance.tsx`, `RestartBanner.tsx` | Adopted: admin Maintenance page exposes the restart action and restart banner reflects it; tests/docs unchanged. |

| #6233 show history import progress as events arrive | `web/src` history import hooks/types, RealtimeEventsProvider | Adopted: realtime history-import events patch scoped per-run/personal/admin caches using `latestImportRun`, record early events, coalesce list refreshes in a separate scheduler that leaves polling lists to their poll and mappings untouched, and keep monitors in sync with list rows; added the missing `adminImportRunsPollInterval` parent helper to the fork hook and imported `historyImportKeys` in the provider tests. Kept fork-specific tests and provider hooks. |

| #6024 Serbian, Bosnian and Macedonian in subtitle search | `lang`, `subtitles/subsource`, `web` subtitle language options/search | Adopted in fork shape: subtitle search/upload/translation option list adds sr/bs/mk while shared language pickers stay unchanged; item-page dialog and player modal start on the profile's subtitle language (nb/nn map to no); SubSource and language detection map Bosnian/Macedonian names to bs/mk. Resolved item-page/player conflicts by keeping the fork's existing dialog/portal markup and adding only the preferred-language prop. |

| #6555 keep Home rows in place while Home loads | `web/src/pages/Home.tsx`, section/collection rows, storage | Adopted: Home sizes loading rows and its initial card counts from cached row shapes, keeps rows stable across profile switches and banner-hint updates, and sizes collection/book rows by their contents; adds `sectionRowShape` and profile-scoped storage keys. Applied cleanly on the fork. |

| #6539 prevent artwork resize crashes and orphaned Linux plugins | `imageutil`, `pluginhost`, `plugins` installer | Adopted runtime fixes: disables libvips vector operations on loaded versions 8.15–8.17, runs hosted plugin/manifest children with `Pdeathsig` on a pinned thread so server death terminates them, and adds the `ManifestOutput` guarded manifest probe. Kept the fork's pinned Dockerfile/Dockerfile.dev base images and apt `libvips42` rather than upstream's libvips 8.19 source-build Docker stages, preserving fork image invariants; updated the launch allowlist accordingly. |
| #5803 keep marker saves on the displayed file | `web/src` markers API/cache/hooks, MarkerEditor | Adopted in fork shape: marker responses keep the server's string `file_id` through API, query keys and cache; the editor always saves to the loaded `file_id` via the file endpoint (also for item-default mode), updates the item marker cache only when it still names that file, and refreshes detail/watch/history views. Removed the item marker write helper; added a focused save-to-loaded-file test because upstream's deleted MarkerEditor test stays absent. |
| #6234 tell admins when the owner must set their password | `web/src` admin user sign-in/detail, modal portal suspension | Adopted: ownership confirmation uses the account owner flag, reconciles account/list disagreements with a direct read, suspends portals/focus during recovery, and shows owner-only password guidance/controls correctly. Reused existing `web.admin.common.adminUserSignIn.breakGlass.ownerOnly` message because upstream's new `password.ownerOnly` key is sync-owned; adapted the detail test expectation and kept the fork's portal-context comment. |
| #6219 remember tour progress and stop asking for favorites after Skip | `onboarding`, `invitations`, handlers, web gate/tour/TasteSeed | Adopted: persist onboarding progress across restarts, resume from the saved step, honor invitation tour skips server-side, remove the standalone TasteSeed banner/gate/local-dismissal path so the picker is offered through the tour/settings, and add the invitation tour-skip migration/API/docs. Kept the fork's #6451 picker drafts/save-progress/round features in TasteSeed.tsx while dropping only the old local dismissed flag; adapted the fork's signed-in boot request budget from 14 to 13 after removing the favorites read. |
| #6572 deliver plugin events addressed to one installation | `events`, `pluginhost`, `plugins` event dispatcher | Adopted: event delivery now honors a target plugin installation so installation-scoped events reach only that installation, with dispatcher/runtime host tests and docs. |
| #6619 stop retrying a job that keeps crashing its server | `adminjob` runner/repository, stale limit | Adopted: admin job attempts that crash their server repeatedly hit a bounded stale/crash retry limit and are marked failed instead of being re-claimed forever; docs and lifecycle/export tests added. |
| #6608 keep a book's last report on its own profile after a switch | `web/src` audiobook/player progress and playback config | Adopted in fork shape: players bind their profile credentials when they mount via `PlaybackConfigProvider`, audiobook progress reports carry the captured profile context, and saved-session tokens stay out of mutation cache variables. Adapted `PlaybackConfigProvider` to the fork's `getDeviceId` player contract and added optional `onSessionStopped`; kept fork version-liveness wiring in WatchPlaybackChrome. |
| #6506 count titles added and removed during collection syncs | `catalog` library collection sync | Adopted in fork shape: `AcceptPreparedItemsWithCounts` counts committed membership additions/removals against the prior member set while keeping the fork virtual acceptance/ownership path, purge barrier and lock order; MDBList and TMDB sync runs record the counts. |
| #6662 run each scheduled provider sync on one server | `taskmanager/tasks` watch-provider sync | Adopted: the scheduled hourly watch-provider sync claims each firing across API servers so overlapping runs do not double-send plays; sync/run-now unchanged; docs updated. |
| #6659 keep locked edits when ebook and manga details are fetched | `ebooks`, `manga`, `metadata`, `catalog` locked book writes | Adopted: ebook/manga enrichment reads and preserves the row's locked fields and image-slot locks at write time, adding shared book lock helpers and catalog locked-write support. |
| #6643 don't mark a file missing while its library root is offline | `scanner`, `rootcheck` | Adopted in fork shape: single-file/folder scans probe library roots (twice, treating unreachable or empty roots as offline) before marking files missing; added `rootcheck.ProbeRoots` and forgot finished probes before delivering results, keeping the fork's `IsVirtualRoot` handling. Resolved scanner conflict with the fork's existing missing-since early return. |
| #6615 count an offline finish that syncs after newer progress | `userstore`, `api/handlers` progress, notifications, downloads docs | Adopted functionally: a stale completion latches the existing progress row watched without moving newer position/times, leaving multipart videos and audiobook un-finishing alone. Adapted the handler to the fork's canonical episode IDs and added a fork-shaped latch test; the docstring-only OpenAPI/schema wording changes in sync-owned files were left to sync. |
| #6626 keep an edit saved while a refresh is running | `catalog` item locks/writes, `rating_source_repo`, `scanner` podcasts | Adopted in fork shape: item upsert and rating-source writes re-read lockable fields/locks inside the write so a concurrent locked edit survives; metadata edits canonicalize countries. Adapted `item_locks.go` to the fork's lock helpers/constants and omitted the fork-absent custom-tags write plus docstring-only sync-owned schema wording. |
| #6628 count episode plays and progress toward their show | `catalog` series rollups/query builder, `userstore`/`pgstore`, `api/handlers` items | Adopted: catalog Hidden Gems/Forgotten Favorites, in-progress rule, Plays and Progress sorts, and card sort metrics credit episode plays/progress to their series; added series play-count rollup and DB contracts. Extended the fork's rollup test fake with the new `SeriesPlayCounts` method. |
| #6571 keep the newest event when one item's webhooks arrive together | `webhooksync` item lock/repo/service | Adopted: per-item cross-node delivery lock and ordering keep the newest webhook event, including playback-start-after-completion rules and small-pool connection reservation, with DB contracts. |
| #6623 let Home finish loading while a library refreshes | `web/src` Home/LibraryRecommended, homeSurfaceRefresh, realtime invalidation, items hooks | Adopted in fork shape: catalog-event section refreshes wait while rows load and share one refresh within the gap, while user/access changes refresh immediately; artwork apply raises Home's refresh signal as soon as rows are stale. Kept the fork's invalidation options (no itemIds/skipFirstReadHold/season-state rereads) and adjusted the coalescing test count for omitted admin stats. |
| #6651 apply an API key's new tier while the key is busy | `ratelimit` memory store | Adopted: API-key rate limits pick up changed tier limits even while the key is active, with tests. |
| #6654 load only the episodes the Watchlist row needs | `catalog` watchlist visibility/item repo, `api/handlers` favorites | Adopted: Watchlist visibility queries scope episode loading to the series/seasons the row needs, with updated tests. |
| #6655 stop recounting the library during every catalog event | `web/src` RealtimeEventsProvider, realtime query refresh, invalidation | Adopted in fork shape: playback/session events and catalog sweeps no longer refetch admin stats; stats refresh on a 30s spaced scheduler and on sessions snapshots/library deletions, with tests and fork-shaped invalidation options. |
| #6653 make the transcode throttle count copied segments at their real length | `playback` throttle/transcode | Adopted in fork shape: the throttle measures copied segments from the keyframe plan or FFmpeg playlist durations (capped per segment), tracks awaiting segment requests and recently unplaced copy requests, records missing copy segment opens as unplaced holds, and clears the hold on restart. Added focused copied-segment throttle tests in the fork shape. |
| #6657 write only new or changed exported plays in batches | `watchsync` history export/repository, `metadata` provider ID integrity | Adopted: watch-provider history sync writes exported plays in batches, waits for in-flight status writes, locks connections/exports in a deadlock-free order, and keeps live event order; added DB contracts. |
| #6676 drop failed 4K copies once a request no longer wants them | `requests` reconcile/service/store/repository | Adopted in fork shape: reconcile drops failed targets for qualities a queued/downloading request no longer wants, rereads settings/routes before deleting, and keeps targets for uncertain entitlement, failed plugin reads, deleted servers, or disabled/idle quality servers. Resolved `reconcileRequest` conflict against the fork's `liveTargets`/`retireStalledTargets` shape and added the new DB contract. |
| #6652 don't end playback or leave FFmpeg running when a font request finds the file missing | `api/handlers` stream/playback, router | Adopted in fork shape: font requests for a missing file return 404 without aborting the play; stream aborts take the session lifecycle lock, reload the live play and only abort if it still uses that file, bound the durable end with the fork's `teardownContext`, and tear down local/remote transcode state via `TeardownSession`. Kept fork missing-file wording and adapted test handler construction. |
| #4477 play Dolby Vision Profile 10 through its base layer on non-DV outputs | `playback` capabilities/candidates/plans, protocol docs/tests | Adopted in fork shape: added `client_dv10_base_layer_fallback_v1` and a profile-keyed base-layer route table (Profile 8 HEVC, Profile 10 AV1), reporting `client_dv10_base_layer` / `base_layer_compatible_av1`, and updated both the candidate planner and the fork's retained shadow walk. Omitted the Profile 8 compatibility-ID narrowing because the fork has no `dv8_base_layer_compatibility_ids_v1` field yet. |
| #6058 play HEVC tagged level 6 when its picture buffer fits the decoder | `scanner` HEVC SPS/PPS probing, `mediaprobe`, `models`, `playback` capabilities, `apiv2` track hiding | Adopted in fork shape: reads `MaxDecPicBuffering` from HEVC parameter sets and stores it for planning while hiding it from API responses, admits level 6 tags when coded picture/buffer/sample rate/bitrate fit the decoder, and exposes a minimal RBSP reader for tile detection in the fork's probe layer. Dropped upstream's absent mediaprobe container-parser/test additions and kept fork `probeStreamMetadata` and EvidenceDeclared envelope behavior. |
| #6660 bring back the provider image after an artwork pick is undone | `catalog` artwork selection, `metadata` image-cache jobs | Adopted in fork shape: publishing an artwork pick deletes the slot's image cache job for another source, and a job whose target moved on is discarded rather than recorded succeeded, with a DB contract. Adapted to the fork's artwork column helper instead of the absent per-slot lock struct. |
| #6661 keep a node in use when only one API server can't reach it | `nodepool` health checker, proxy/transcode pools | Adopted: pools keep this process's own node verdicts across reloads, recheck contested nodes across servers with shared waiting/warnings, and judge checks with local health; preserved the fork's transcode key-check methods and skipped absent key-unreadable handling. |
| #6253 show a profile's current name on its earlier plays | `api/handlers`, `apiv2` admin history/insights | Deferred: depends on the admin Insights feature whose files (`admin_insights*`, `apiv2/admin_insights*`) are absent in this fork, and upstream also changes sync-owned OpenAPI/schema descriptions. Needs an admin-insights port first. |
| #6672 serve the CJK subtitle font to clients that need one | `subtitlefont`, `apiv2` subtitle fonts, contracts/web operations | Deferred because it is a new public v2 capability/operation whose generated contracts, `web/src/api/v2/{operations,schema}.ts` and fixtures are sync-owned in this lane; adopting needs the sync lane to carry the API contract first. |
| #6675 run split Go tests when a module has to be downloaded | `scripts/ci/parpkg` | Deferred: the fork removed `scripts/ci/parpkg`, so there is no fork CI harness to update. |
| #6688 take images still in use off the deletion queue in batches | `blobgc` collector/query | Adopted: media image GC releases still-referenced rows in bounded batches without losing partial prefixes, pages past unreferenced rows, and continues deletion when release writes fail; DB pin tests added. |
| #6692 replace three activity log indexes with smaller ones | `activitylog` indexes/cleanup/repo, `taskmanager/tasks` cleanup, migration | Adopted: activity-log indexes switch to ascending newest-first, partial session index, and hash request-id index; migration adds metadata and nightly cleanup builds partitions concurrently then swaps indexes; DB contract added. |
| #6668 keep one person's search and pages from the next person | `web/src` router/auth redirects, page owner helpers, login/profile/sign-out flows | Adopted in fork shape: pages are owned by the profile shown, redirects and history entries avoid leaking another person's address, and sign-in/profile handoffs keep only the owner's return path. Kept the fork's simpler router setup and added only the page-owner subscription. |
| #6574 show restore explanations for settings in the interface language | `backup` selective settings restore, `apiv2` admin backup restore, `web` restore explanations, locale catalog | Deferred because it adds/changes sync-owned `web/src/locales/{en.json,keys.ts}` and OpenAPI/v2 schema plus `.silo-translations`; porting needs the sync translation/contract lane to land first. |
| #6691 show which app build a play, device or problem came from | `api/handlers`, `apiv2`, `playback`, `userdb`, `userstore`, migration, `web` admin displays, schema/fixtures | Deferred: it spans the fork-absent admin Insights files and changes sync-owned v2 schema/fixtures plus a migration; needs an admin-insights port and sync contract lane. |
| #6689 store fingerprints and credits analysis at about half the size | `intromarkers` packed payload/repository | Adopted cleanly: fingerprint and credits-analysis payloads use a packed bit representation with compatibility/fallback handling and DB contracts; docs updated. |
| #6638 stop a stalled Redis from holding segment requests | `cmd/silo` stream revocation setup, `playback` stream deny/open/restore, handlers transcode rehome/stop markers, migration | Deferred to a dedicated playback batch: upstream spans `cmd/silo/stream_revocation.go` and `streamdeny_open.go` which this fork removed/reshaped, plus broad handler lifecycle changes and a migration; needs careful fork-shaped porting and full matrix. |
| #6695 turn direct connections on by default | `config` admin setting defaults, direct-connections docs | Adopted in fork shape: `direct_connections.enabled` defaults to true when no administrator saved a value, preserving the fork's existing virtual-library defaults and saved-setting behavior. |
| #6673 let the owner reset an Android push installation | `apiv2` notification Android push route/capability, `notifications` ordering/reset, contracts/operations/schema | Deferred because it adds a new public v2 operation (`resetPushDeviceInstallation`), capability field and generated contract/`web/src/api/v2/{operations,schema}.ts` updates that are sync-owned in this lane; needs the sync contract lane first. |
| #6729 free the memory a burst of cached entries took | `cache` TTL cache | Adopted: TTL cache releases burst-grown capacity after entries expire instead of retaining peak allocation, with tests. |
| #6720 take vector distances four at a time | `recommendations` cluster/diversity | Adopted: vector distance loops process four components per iteration for lower CPU, keeping results identical. |
| #6719 stop listing the subtitles that are not a video's own | `scanner` subtitle extraction | Adopted: scanner subtitle discovery skips streams that are not attached to the target video, reducing file listings. |
| #6701 trace queries without waiting on shared locks | `database` metrics, `telemetry` operations | Adopted: query tracing/metrics no longer waits on shared locks during hot paths. |
| #6696 shrink the indexes on media files and episodes | `database` Go migration | Adopted: concurrently replaces/drops oversized media_files and episode indexes with smaller equivalents; Go migration registered in fork migrate list. |
| #6700 count a list's total from the index instead of the wide rows | `catalog` list count, `database` Go migration, DB pins | Adopted: adds media item count covering index via concurrent Go migration so list totals read the index; DB pin added. |
| #6717 start a sync only for box set libraries | `boxsets` watcher, `cmd/silo` wiring | Adopted: box set watcher runs only when box set libraries exist; added tests. |
| #6718 space out size sweeps that can't queue anything | `metadata` image cache processor, `taskmanager/tasks` size sweep | Adopted: metadata image size sweeps space out when they cannot queue work, avoiding repeated scans. |
| #6704 count listed collections' members in one pass | `catalog` library collection repo, DB pins | Adopted: collection member counts computed in one pass for listed collections; added DB pin tests. |
| #6697 store each image's file list once | `metadata` artwork revision GC, `catalog` artwork selection, SQL migration | Adopted: artwork key lists stored once per revision via migration and repository changes, preserving GC behavior; DB contract added. |
| #6726 rebuild only the series interest that drifted | `notifications` interest updater/repo/drift | Adopted: series interest rebuild checks and updates only drifted series via drift plan/progression helpers, with unit and DB pin tests. |
| #6548 preserve concurrent backfill during probe repair | `scanner` probe repair/file repo | Adopted in fork shape: probe repairs write through locked `SaveProbeRepair` reconciling the latest row and preserving concurrent backfill/sidecar updates; kept the fork's local sidecar detection inside the callback. |
| #6723 keep reading progress when an ebook's file goes missing for a scan | `catalog`, `ebooks`, `literaryworks`, `scanner` removal grace | Deferred: upstream conflicts with the fork's removed `library_collection_batch_mutations.go` and refactored access/collection helpers plus pruned test files; needs a dedicated fork-shaped port of the held-ebook grace path. |
| #6694 check unchanged seasons with far less memory and CPU | `intromarkers` analyzer/recap/signature | Deferred: upstream reworks chapter-intro processing signatures on a newer analyzer shape than this fork's retained chapter-intro flow; needs a dedicated reconciliation port. |
| #6753 let PostgreSQL return freed memory to the system | `omnibus` Postgres s6 run script, docs | Adopted: omnibus PostgreSQL service configures memory return to the system after allocations; docs updated. |
| #6742 stop rebuilding the compressor for every log export | `telemetry` gRPC gzip | Adopted: telemetry log exporters reuse a pooled gzip compressor with tests. |
| #6745 compress small brotli responses with far less memory | `httpstream` codings | Adopted: small brotli responses use a lower-memory compression path with tests. |
| #6741 plan Returning Shows for each profile's history | `sections` fetcher, returning shows test, DB pin | Adopted in fork shape: Returning Shows query passes `database.PlanPerRunArgs` to avoid generic-plan scans; kept fork's existing TestReturningShowsDB and added upstream's per-profile plan test as a separate file. |
| #6743 rebuild the taste of long histories in little memory | `recommendations` repo/signals/taste | Adopted: watch progress is paged by key in bounded pages and folded into titles for taste/signal rebuilds, preserving results; adapted test fake/helpers to the fork's existing signal tests. |
| #6736 stop reserving megabytes for empty log queues | `logstream`, `activitylog`, `opslog`, nodecontrol/test | Adopted: log buffers hold pointers rather than full entries, cutting idle queue memory; added dropped-batch test with fork imports. |
| #6727 record heap profiles only while the profiler is on | `debugserver`, `cmd/silo` main | Adopted: memory profiling is disabled unless the debug listener is configured, with rate/startup handling and tests; kept the fork's main imports. |
| #6735 free the API's response documentation after startup | `apiv2` schema cache/router/gates | Adopted: runtime schema cache keeps only request-reachable schemas and frees response docs after startup. Dropped the added test assertion for the fork-absent `ProfileSetPutBody` type. |
| #6734 share one Home render's recommendation reads | `recommendations` reader/signals, `sections`, handlers, jellycompat | Adopted in fork shape: shared signal memo covers watched/marks/favorites/ratings for one render and batch-reads recommendation cache; ported `catalog.WithDroppedSeriesMemo` into the fork's dropped-series repository and kept existing signal tests alongside the new profile-isolation test. |
| #6733 load the Kindle converter only when it is turned on | `api` ebook conversion | Adopted: ebook conversion loads the Kindle converter lazily only when enabled, with tests. |
| #6732 find Because You Watched titles in recent plays | `recommendations` repo/completions, DB contract | Adopted: Because You Watched reads recent completions first and pages further only when needed; DB contract added. |
| #6721 skip provider watches Silo already holds | `watchsync` service/repo/pending watches, `userstore` imported-watch checker, notifications forwarding, DB contracts/pins | Adopted in fork shape: provider history is matched and compared in batches and only changes are written; forwarded `CheckImportedWatches` through the fork's interest-tracking decorators while retaining Next Up forwarding; adapted DB pins. |
| #6731 check a file is there before reading it for HDR10+ | `scanner` HDR10+ backfill | Adopted: HDR10+ backfill checks file presence/revision before spawning ffprobe, with a separate check slot budget; DB contract added. |
| #6751 let the new-size sweep finish when a source is gone | `metadata` image ladder backfill state, image cache processor, task; DB contract/pins | Adopted: image ladder confirmation checks the catalog before the publication lock, tolerates gone sources and concurrent publications; adapted the new DB test to the fork's test pool setup. |
| #6287 search sync no longer resends unchanged documents | `catalog` search indexer/repo/provider, migrations, DB contracts | Deferred: the upstream index-sync rewrite conflicts with the fork's search indexer/session/coalescing shape and removes a fork-adapted sync test; needs a dedicated search-indexer port with the two new migrations and DB contracts. |
| #6730 open the Devices page in about a second | `web` AdminDevices, `apiv2`/contracts fixtures and schema | Deferred: adds/changes sync-owned v2 fixtures, OpenAPI, operations, and schema plus admin devices API changes; needs the sync contract lane first. |
| #6750 keep memory low while backing up long watch histories | `backup` userdata/restoreset, `watchstate` backup | Adopted: backup spools long watch history instead of holding it in memory; added tests and restore-set write changes. |
| #6749 give unused memory back and collect sooner near the limit | `procmem`, `nodemetrics`, `cmd/silo` main, compose/env docs | Adopted in fork shape: Go heap soft limit from available memory, tight startup collection until listening, periodic release when quiet, and GOGC/GOMEMLIMIT handling after `.env` loads; added package to fork main without absent transcode/proxy early branches. |
| #6748 list original languages without reading every title | `catalog` original languages, browse/detail | Adopted: language suggestions use indexed per-language checks with bounded work and fallback listing; added DB pins/tests. |
| #6747 stop title pages reading the same rows twice | `access` resolved viewer reuse, `api/handlers` items/watch state, tests | Adopted in fork shape: title pages reuse the viewer gate's resolved account/permission facts and avoid duplicate file lookups; adapted fork's `canViewFilePaths` and dropped absent test hooks. |
| #6740 install plugins without holding them in memory | `plugins` installer/archive/fetch/provisioning, handlers | Adopted: plugin downloads spool to temporary files, binary hashing/signature/manifest/archive build stream from disk with checksum rechecks, and archive copies stream; resolved fork installer archive-copy conflict. |
| #6755 stop a series scan from freezing the server on a small database pool | `metadata` episode order/renumber/service, DB contracts | Adopted: episode-order locks take bounded pool connections or own sessions, transactions use their held connection, and waits release connections between retries; added DB contracts. |
| #6737 skip seasons nothing changed in without reading them | `intromarkers` analyzer/season checks, migration | Deferred: upstream conflicts with this fork's older intromarker analyzer shape and deleted `displaced_chapter.go`/`run_bench_test.go` paths; needs a dedicated reconciliation port. |
| #6713 stop a transcode soon after it reaches the throttle limit | `playback` throttler, manifest test | Adopted: the throttle checks every 250 ms while FFmpeg runs and every 5 s while held, and resumes only after the lead falls by a tenth of the threshold. Fork test coverage lives in `throttle_copied_segments_test.go` (fork has no upstream `throttle_test.go`) and the manifest resume test now lands at 251 before resuming. |
| #6714 encode prepared downloads below playback's priority | `playback` prepare-file, `procgroup` | Adopted: prepared-download FFmpeg starts at nice 10 through process-group renice on Unix, with a no-op on other platforms. Dropped the upstream `trackEncoder` call because this fork's playback engine has no encoder tracker pool. |
| #6715 stop burning a CPU core while an Intel GPU tone maps | `fspath` OpenCL wait, `procgroup` | Adopted: OpenCL filter initialization waits are process-aware and interruptible through the new `opencl_wait` helpers; added upstream tests. |
| #6716, #6712 caption and VAAPI HDR decode thread limits | `playback` transcoder, SDR capabilities | Deferred: both upstream commits are built on `#46acb970d`'s `sdrCaps` threading model (QSV one-thread, AMD caption threads, encoder-startup rewrite), which this fork has not adopted; porting them alone would drop the capability gates and change hardware behavior. Needs a dedicated encoder-startup port. |
| #6746 stop image subtitles corrupting the picture on NVIDIA | `playback` CUDA bitmap subtitle graph | Adopted for the fork's tone-mapped CUDA graph: fitted CUDA bitmap overlays scale to NV12 before the split and convert the main picture to a private yuv420p surface (`scale_cuda=format=yuv420p:passthrough=0[bsdraw]`) so `overlay_cuda` never draws on a padded copy. The fork's SDR NVENC bitmap path still uses its CPU overlay (upstream's SDR `overlay_cuda` branch comes from unadopted `#46acb970d`); added a focused graph test. |
| #6699 save a progress report in 5 statements instead of 19 | `api/handlers` playback, `planstore`, `userstore` progress | Deferred: upstream's batched progress/attempt SQL rewrite collides with the fork's playback attempt, lifecycle and progress-store shape; needs a dedicated transaction-shape port with DB tests. |
| #6728 use a third of the memory for cached subtitle indexes | `embeddedsub` cache/index, `keptsub`, `playback/subtitle_source` | Deferred: the packed cue-list rewrite assumes upstream's `pgs_window.go` and `matroska_read.go` index shape, which this fork replaced/removed; needs a fork-shaped packed-index port. |
| #6765 give the early file check of a start its own request | `api/handlers` playback v3 start | Not applicable to this fork: the fork's start loads the authorized file synchronously after the attempt-idempotency check, so there is no speculative file lookup left running past an early return. |
| #6758 keep fewer database connections open on an idle server | `pace` ticker offset, server poll loops | Adopted: new `internal/pace` spreads periodic loop first ticks using the golden ratio and stops tickers cleanly; wired into the fork's auth/provider, chapter-width, idgen, library monitor, node config/key registry, notification, plugin, policy and task-manager loops. Dropped the `cmd/silo/stream_signing.go` hunk because this fork does not carry that file. |
| #6757 measure host resources only while someone looks | `nodemetrics` sampler/collector, metrics listener, admin system discovery, docs | Adopted: resource sampling starts when metrics/admin views are watched and stops after inactivity, with listener and collector tests updated for the fork. |
| #6763 keep matching titles when the last word is unfinished | `catalog` item search relevance, DB test | Adopted: unfinished last words keep matching title searches; added upstream DB test. |
| #6764 find titles typed without their apostrophes or spaces in Meilisearch | `catalog` search indexer/provider, index docs | Adopted: indexes apostrophe-stripped title variants and joined adjacent word pairs (skipped for episodes), bumps `SearchMeilisearchSchemaVersion` from fork 5 to 7 so existing indexes rebuild; resolved fork test-file shape by keeping the new variant test. |
| #6762 close spare database connections after a burst, also under a steady load | `database` Postgres pool, docs, DB pins | Adopted: pool releases spare connections after bursts and steady idle load; added DB pin for the new pool test. |
| #6778 stop the server hanging when many people start downloads at once | `downloads` quota lock, repo/storage, DB contracts, docs | Adopted: download quota reservation uses an ordered lock so concurrent starts serialize without pool starvation; added DB contracts and merged docs into the new database-pool note. |
| #6779 match titles with punctuation when scoring search results | `subtitles` scoring | Adopted: subtitle scoring normalizes punctuation when matching titles; added upstream tests. |
| #6775 serve farm profile pictures through signed links | `profileavatar`, `server/frontend`, web schema/operations, sync-owned contracts | Deferred: changes sync-owned `contracts/api/v2/openapi.json`, `web/src/api/v2/{operations,schema}.ts` and the profiles UI; needs the sync contract lane first. |
| #6772 include the dovi_tool license with Silo builds | Dockerfiles, `.github/workflows/macos.yml`, notices | Deferred: the upstream patch touches a workflow file, which makes this fork's changed-line lint analyse the whole tree; port the notice/Dockerfile lines separately when the build files are next touched without a workflow change. |
| #6780 stop PostgreSQL refetching its planning memory | `omnibus/rootfs` Postgres service config | Not applicable to this fork's published base image: the fork disables the omnibus pipeline and its rootfs service definitions are not built. |
| #6756 stop FFmpeg crashing on small seek previews on Intel | `mediasample` sheets graph/crash reason/repair logging, `trickplay` crash warnings, `transcodenode` trickplay handler, docs | Adopted: Intel VAAPI/QSV sheet scaling adds `out_chroma_location=left` so `scale_vaapi` writes a new frame instead of passing the decoder surface through; crash attempts log at warning in repair, software and no-stream paths, redacting relayed stderr; resolved fork conflict by keeping `r.Context()` in the node handler and both fork/new tests. |
| #6774 decode HEVC through VAAPI on Intel QSV | `playback` transcode args | Adopted in fork shape: this fork never carried the native QSV decode pipeline from `#46acb970d` and already decodes QSV through VAAPI, so the upstream HEVC decode-route fix is satisfied. Added the remaining one-thread HEVC VAAPI decode tuning (`oneThreadHEVCDecode`) for progressive, non-burn-in, non-tone-mapped HEVC sources plus a focused argument test. |
| #6784 keep a split file's old provider tag off its new title | `naming` provider ID correction, `scanner` group inference | Adopted in fork shape: `ApplyIdentityOverride` now uses `CorrectedProviderIDs`, which keeps inferred path provider IDs only when they anchor the same group as the forced IDs, and `groupProviderIDs` shares the new `fill` helper. Upstream's `file_snapshot_repair.go` hook and DB test are not in this fork's scanner shape; verified the fork's group-inference path with a new split-override test. |
| #6783 keep autovacuum out of the import statistics test | `scanner` statistics DB test | Adopted with `#6766`: disables autovacuum on `media_files` for the import statistics test and resets it in cleanup, so autovacuum analysis cannot race the scan's refresh. |
| #6768 stop recording empty runs of the queue tasks | `taskmanager/tasks`, metadata match/image queues, autoscan webhooks, downloads artifacts, scanner unmatched check, DB contracts | Adopted: frequent queue tasks now check their own due-work condition before leasing and skip empty runs; added `HasDue` checks, worker/artifact checks and task tests. Resolved fork match-queue shape conflicts by keeping the fork's `ClaimByFolderAndPathPrefix` and series Claim query bodies while sharing the due SQL for `HasDue`; appended the four new DB contract checks. |
| #6766 match a new library without rereading it for every batch | `metadata` match queue claim/index, `scanner` import statistics, migration, DB pins | Adopted in fork shape: both match queues share one claim query with row-by-row eligibility (`OFFSET 0`) and claim-order indexes from the new concurrent migration, plus the skipped-root partial index; scanner refreshes planner statistics while a large import fills its tables. Kept the fork's scanner batching shape and start/stop statistics inside `processPrimaryPaths` (the fork syncs series queues later in `applyScopedScan`, not inside the batch loop). Added the upstream DB pin tests. |
| #6777 share one provider lookup for ebooks, manga, and audiobooks | `bookenrich` shared lookup/persistence, `ebooks`/`manga`/`audiobooks` enrichment, `cmd/silo` wiring | Adopted in fork shape: ebooks and manga use the shared `bookenrich` lookup/persist/artwork/link-work path, and audiobooks share the positive-env/work-linker helpers while keeping ASIN lookup and cover caching. Preserved fork-specific behavior: ebooks skip items whose library membership window has not closed yet (no terminal refresh stamp), manga keeps the fork's `Canceled` status spelling, and test fakes carry the fork-required `ForTypes`. Removed the unused ebooks/manga `SetImageCacher` wiring in favor of queued image-cache jobs. |
| #6781 give the movie and series match queues one implementation | `metadata` match queues, worker, service, skipped-root repo, DB test | Adopted in fork shape: shared `matchQueue` helpers implement queue sync, wake, claims, failures, leases and counts for both queues. Kept the fork's queue-admin methods (`CountByFolder`, `CountStatesByFolder`, `CountByFolderAndState`, `CleanupLegacySeriesGroupQueue`) and dropped the upstream `local_digest` failure-detail write because this fork does not carry the upstream `MatchDecision.localMovieDigest` feature. |
| #6769 stop an idle server polling two dozen empty queues | `database/workpoll` shared poller, server workers, playback lifecycle sweep, notifications/history import/scanqueue/downloads/jellycompat wiring, docs, DB contract | Adopted in fork shape: once-a-second multi-queue poller with per-queue fallback, adaptive poll backoff and signal wakeups wired into the fork's workers; added workpoll import/WorkQueues dependency and kept fork virtual admin job types in the claim list. Omitted upstream features absent from the fork (playback party preparation, node pairing/nodepairing mint, playback stop-marker/paused-timeout sweeps); added the `heldNativeSessionIDs` helper for the lifecycle sweep's idle skip. Kept fork fanout batch/watchlist shape, push-sender `envutil` import, and adapted the new work-queue test to the fork's queue set. |
| #6786 fill the Audiobookshelf in-progress list past finished books | `audiobooks/abs` items handler and test | Adopted in fork shape: reads up to 10000 progress rows, filters unfinished books with progress, then hydrates in chunks of 25 and stops once 25 listed books are collected. Kept the fork\'s HTTP error responses and default-library resolution; adapted upstream\'s group loading to the fork handler. |
| #6702 scan the rest of an update batch when one path is unreadable | `jellycompat` autoscan handler, `docs/scan-api.md` | Adopted: unreadable paths are logged and skipped within a batch, answering 400 only when nothing remains to scan; kept the fork's unsupported-sidecar test and added the upstream unreadable-path test. |
| #6838 decode untagged Windows-1255 Hebrew subtitles | `subtitles` text encoding probe | Adopted: untagged legacy Hebrew bytes in the Windows-1255 range are decoded as Hebrew; added the upstream delivery test. |
| #6933 keep a matched show's details when an override first links to it | `metadata` queue/service/worker, naming docs, DB contract | Adopted: linking new folders through an identity override no longer overwrites an already matched show with a placeholder, and pending/unmatched items still match; added the DB contract test. |
| #5108 keep a task's own error when the server stops | `taskmanager` manager/worker/tasks, `logredact`, `opslog`, DB contract | Adopted in fork shape: failed runs log through `logredact.ErrorText` with 15-minute per-error throttling, canceled-only runs stay silent, and joined task errors keep their own message; dropped the absent app-key-challenge task and added the upstream cancellation/credential tests. |
| #6857 stop repeated WSL2 kernel errors from GPU sampling | `nodemetrics` NVIDIA sampler | Adopted: WSL2 kernel-missing errors are throttled and do not bury sampling logs. |
| #6180 apply missed backup.time changes within ten minutes | `backup` scheduler, `cmd/silo` wiring | Adopted: backup schedules recheck for settings changes on a bounded interval instead of waiting for the daily run. |
| #6739 don't share the markers of one part of a split episode | `markers` contribution repository | Adopted: contributed marker fingerprints stay scoped to the file part they were computed for; added upstream tests. |
| #6881 never share markers from split movie or episode parts | `markers` contribute/repository, docs, DB contract | Adopted: marker sharing rejects contributions from files that are parts of a split movie or episode; added DB contract and docs. |
| #6812 count semantic search coverage in one read | `catalog` semantic coverage query, DB contract | Adopted: semantic coverage is counted with one query instead of per-source reads; added DB contract. |
| #6792 skip plays a repeated import already stored | `historyimport` run checkpoint | Adopted: repeated provider history imports skip plays already stored, keeping incremental checkpoint behavior; added upstream test. |
| #6882 stop deep browse pages reading every item before them | `catalog` browse query cursor/executor | Adopted: deep browse pages use keyset pagination instead of scanning earlier rows; kept the fork's query shape and added upstream tests. |
| #6884 load a library's collections list faster | `catalog` collection counts/repo, DB contract | Adopted: library collections list reads counts in one pass; added DB contract. |
| #6892 reject a cron time zone prefix with no schedule | `config` cron parser, admin settings | Adopted: cron expressions with a time-zone prefix but no schedule are rejected; added upstream test. |
| #6907 keep a viewer's newer resume point during merges and splits | `catalog` reattribute state, DB contract | Adopted: merging/splitting items keeps the newer progress position per viewer; added upstream DB contract test. |
| #6904 list returning shows when a new season's files arrive | `sections` returning shows query, DB contract | Adopted: returning-show lists include new seasons as soon as their files land; kept the fork's existing Returning Shows DB test and added the new DB contract. |
| #6938 a held person ID no longer blocks title updates | `catalog` person upsert/fallback, DB contract | Adopted: a locked/held person provider ID no longer prevents unrelated title updates; added upstream DB test. |
| #6925 keep warnings and sign-in lines past the row cap | `opslog` handler/repository, DB contract | Adopted: opslog retains high-signal warning and sign-in entries beyond the rolling row cap; added upstream DB test. |
| #6400 let an administrator mark a long movie's end credits | `markers` scanner/API handlers service | Adopted in fork shape: administrator end-credit markers are accepted for long movies; kept fork scanner test shape and added the handler service test. |
| #6566 recheck TBA/TBD episode titles up to 18 days after airing | `metadata` refresh debt/service | Adopted: parked provisional-title episodes are rechecked 2, 4, 11 and 18 days after airing without delaying earlier debt; added upstream tests. |
| #6814 list a series' files once per season or episode refresh | `metadata` series child refresh | Adopted: one local provider context is built per refresh and reused by every language's provider search. |
| #5631 always delete the item a merge empties | `metadata` rebind/merge/canonicalize, DB contracts | Adopted: rebinds always delete the emptied source row and retry deadlocks against episode writers; removed the obsolete `allowMatchedSource` plumbing and updated fork tests. |
| #6453 keep artwork stored while another write saves metadata | `catalog` item upsert, `metadata` write steps | Adopted: writes that choose no artwork preserve stored artwork columns; added upstream DB contract test. |
| #6919 leave favorites out when an app asks for IsFavorite=false | `jellycompat` items query/handlers/user-state helpers, `catalog` browse, docs, DB contracts | Adopted: `IsFavorite=false` excludes the profile's favorites for `/Items` and `/Items/Counts`, with an unnested excluded-ID subquery; kept fork query fields and added focused unit tests for the new exclusion rules instead of upstream mixed-browse tests that depend on newer fork-absent episode paging. |
| #4588, #6924 sync a subtitle against another audio track when the planned one misses or is damaged | `subtitles/subsync` service/speech/store, `apiv2` subtitle sync, docs | Adopted: both upstream commits were needed together: sync tries up to three ranked fallback tracks, reports `no_audio` only when all tried tracks are undecodable, and skips decode on a matched first track; kept fork test extras. |
| #6899 count collections matching any of several file rules faster | `catalog` personal collection counts/query builder/executor/args, DB pins | Adopted: alternative OR branches are counted as split plans and summed with item limit short-circuiting; adapted the fork's preview plan fields and added the DB pin. |
| #6502 add a setting to turn off the backup before upgrades | `backup` upgrade, `config` settings/env, `cmd/silo` wiring, docs, web backup settings | Adopted for backend/config: `backup.before_upgrade` (default on) skips only the pre-migration backup and is overridable via `SILO_BACKUP_BEFORE_UPGRADE`; kept the fork's `.env.example` shape and admin key list. The admin Backups-page toggle is deferred to the sync translation/locale lane because its new message keys would require editing sync-owned locale files. |
| #6647 limit how long creating a log partition waits for its lock | `partman` log partition creator | Adopted: partition creation uses a bounded lock wait instead of blocking indefinitely; added upstream tests. |
| #5472 store the real range type of Profile 10 tracks scanned before #4487 | `migrations` repair migration, `processmetrics`/policy consumers | Adopted: repair migration corrects stored range types and tests cover the conversion. |
| #6876 log the error when a scheduled task fails | `taskmanager` manager/worker/tasks, `logredact`, `opslog` | Adopted: task failures are logged once per 15 minutes per error/status, credentials are redacted, and canceled-only runs stay quiet; removed duplicate per-task warnings and added upstream tests. |
| #6703 revoke Audiobookshelf tokens refreshed during a logout | `audiobooks/abs` logout token store, DB contracts | Adopted in fork shape: principal logout locks the account row before revoking tokens so an in-flight refresh cannot outlive it, logout revocation runs under a detached 10s context after client disconnects, and demo logouts finish both token revocations under that context. Kept the fork's existing demo path without upstream's newer sign-in-family session teardown, and added the upstream race DB contract test. |
| #6290 refresh Recently Added after scans without Redis | `sections` resolved-list cache, `cmd/silo` main | Deferred: depends on upstream `NoteResolvedListCatalogChange`/`WatchCatalogEvents` revision tracking absent from the fork's older resolved-list cache shape; needs a dedicated port of the cache revision layer. |
| #6288 report library poster lookup failures as server errors | `jellycompat` images handler, `catalog` folder repo, docs, DB contracts | Deferred: upstream image handler uses the newer `resolveLibraryArtwork`/`libraryArtwork` route shape absent in this fork, which still signs posters directly; needs a fork-shaped port. |
| #6062 keep stopped servers from reappearing as alive | `worker` lifecycle, `cmd/silo` main, docs | Deferred: depends on upstream shutdown cleanup-step framework absent from this fork's older shutdown sequence; needs a dedicated shutdown-port batch. |
| #6932 put a running show's next episodes on the calendar before their files arrive | `metadata` service/season queues, DB contracts | Adopted in fork shape: episode refreshes queue a season when the numbering provider lists an unlisted episode, recent/upcoming episodes stored ahead of files carry `provider_awaiting_file`, and scheduled season refreshes keep retries when the numbering provider is unread; kept the fork reset-language loop and `syncVisibleEpisodeRefreshDebt` path. Added both DB contract tests. |
| #6935 reach every season when marker runs keep being interrupted | `intromarkers` analyzer/repository/season checks, docs, DB contracts | Deferred: depends on upstream season-check rules and quiet-season tracking absent from the fork's older intromarker analyzer; needs a dedicated intromarker reconciliation batch. |
| #6399, #6903 intromarker part/season comparisons | `intromarkers` repository/types, DB contracts | Deferred with #6935: both build on the absent season-check/rules layer and intromarker analyzer shape. |
| #6915 return all movies and series when Limit is omitted | `jellycompat` items/query/content/etag/played sort, docs | Deferred: depends on upstream jellycompat mixed-episode paging, ignored-filter tracking and ETag refactors absent from this fork's shape; needs a dedicated jellycompat port. |
| #6798 check a seek preview's file without building item detail | `jellycompat` content/items/trickplay/attachments, `catalog` detail, DB contracts | Adopted in fork shape: `catalog.DetailService.GetItemVersionsWithOptions` gains a `RefuseType` option, `jellycompat` adds `ContentService.GetItemVersions` (refusing excluded media types, filtered by viewer access), and attachments, media segments, and trickplay read versions instead of full item detail. Kept the fork's version ordering (width-stable, no split-part resume reorder) and added the DB contract test. |
| #6909 read metadata.json and metadata.opf for books | `scanner` ebook/audiobook sidecars, `bookid`, backup tables, DB contracts/pins | Deferred: it is a large book-scanner feature built on newer book metadata and backup table shapes absent from this fork; needs a dedicated books/scanner batch. |
| #6171 let the same-address setting cover subtitles fetched without sign-in | `jellycompat` auth/playback sessions/streams, `config` settings, locale catalog | Deferred: changes sync-owned `web/src/locales/{en.json,keys.ts}`/`.silo-translations` and the fork's older Jellyfin auth route shape; port backend with the sync translation/contract lane. |
| #6552 recheck transcodenode capacity for stale continuations | `transcodenode` jobcap/start protocol, OpenAPI contracts | Deferred because it changes sync-owned `contracts/api/v2/openapi.json` and the fork's older transcodenode admission shape. |
| #2065 apply name_prefix to v2 catalog text searches | `catalog` resolver/search cursors, OpenAPI/schema/web contracts | Deferred: changes sync-owned `contracts/api/v2/openapi.json` and `web/src/api/v2/schema.ts`; needs the sync contract lane first. |
| #6855 show viewers the title released in their language | `metadata`/catalog localization, contracts, locale catalog, admin web | Deferred: large localization feature changing sync-owned `web/src/locales/{en.json,keys.ts}`; needs the sync contract/translation lane. |
| #6879 show viewers provider descriptions in their language | `metadata` localization, contracts/operations/schema, locale catalog, admin web | Deferred: changes sync-owned OpenAPI/operations/schema and locale keys; needs the sync contract/translation lane. |
| #6856 show which live streams use Silo Direct | `api/handlers`/`apiv2` admin playback sessions, fixtures/schema/locales | Deferred: changes sync-owned fixtures, OpenAPI, schema and locale keys; needs the sync contract/web lane. |
| #6861 keep Silo Direct in playback history | `api/handlers`/`apiv2` playback history, migration, contracts/fixtures/schema | Deferred: changes sync-owned history fixtures/schema plus a migration; needs the sync contract lane and a fork-shaped port. |
| #6361 count HLS video copies as remuxes | `jellycompat` playback/streams/sessions/telemetry, `playback` transcode manager | Deferred to a dedicated playback batch: upstream builds on newer Jellyfin HLS route/reconstruct session shapes than this fork's playback handler and transcode manager carry. |
| #6845 refuse HLS playlists too large to build | `playback` manifests/copy plan/transcode, proxy/httpstream, handlers | Deferred: depends on newer playback manifest/copy-plan shapes than this fork carries; needs a fork-shaped playback batch with full matrix. |
| #6681 count direct stream bytes as they are sent | `playback` directplay/metrics | Deferred: upstream rewrites the newer direct-play streaming metrics shape; needs a dedicated fork-shaped port. |
| #6835 stop refusing seeks when a network share misreports a file's change time | `playback` copy keyframe plan/seek anchor | Deferred: upstream builds on newer copy-plan/seek-anchor shapes absent in this fork; needs a dedicated copy-plan port. |
| #6360 keep the stream URL when a player reports a subtitle switch | `api/handlers` playback v3, protocol docs | Deferred: conflicts with this fork's older playback v3 handler shape; needs a dedicated port. |
| #6609 attribute parallel start timings to each read | `api/handlers` playback v3 start timing | Not applicable to this fork's start path: the fork does not carry the upstream parallel start-read wave this commit instruments. |
| #6906 always enable Silo Control on servers with Redis | `api/handlers` playback, `cache` Redis, router, docs | Deferred: conflicts with the fork's older Redis router/playback control wiring; needs a dedicated port. |
| #6806 finish relayed segments without waiting for the node | `api/handlers` playback proxy, `audiobooks/abs` HLS nodes, `jellycompat` streams | Deferred: conflicts with the fork's older playback proxy/relay shape; needs a dedicated playback batch. |
| #6912 skip FFmpeg for plain embedded SubRip HLS segments | `playback` subtitle rendition, `siloffmpeg`, Dockerfile | Deferred: conflicts with the fork's siloffmpeg/Dockerfile shape and needs playback matrix gating. |
| #6711 let clients retry a start that loses the database | `api/handlers` playback service/v3 commit order | Deferred: conflicts with the fork's older playback v3 commit/start shape; needs a dedicated port. |
| #6874 show characters instead of codes like &amp; in web subtitles | `web` player subtitle track text | Already satisfied in fork shape: the fork's `parseVTT` decodes numeric/named WebVTT entities after stripping recognized inline tags; no source change needed. |
| #6841, #6905 web decoder audio-stop and Firefox HTTP/2 playback fixes | `web` player engine/worker | Deferred: both conflict with the fork's older browser engine/worker shape; needs a dedicated web playback-engine port. |
| #6752 line up every page's header and keep the activity button clear | `web` layout/header/pages | Deferred: large layout refactor intersecting fork-only pages and styles; needs a dedicated web layout batch. |
| #6922, #5982 web error-message presentation | `web` API client/notifications/playback start | Deferred: conflicts with fork-only settings/playback start tests and client shape; needs a dedicated web error-handling batch. |
| #6846, #6852, #6859 CI build/lint workflow changes | `.github/workflows`, CI tooling | Deferred: touching workflow files makes fork changed-line lint analyse the whole unpassing tree and exhaust runners; handle with a dedicated CI migration when the tree is lint-clean. |
| #6550, #6829 remote playback/screen-group features | `api`, `apiv2`, contracts, web remote UI | Deferred: new user-facing remote-control features spanning sync-owned contracts/operations/schema and web; needs the sync contract lane and coordinated client work. |
| #5349 stop Complete Refresh from losing unmatched TV shows | `adminjob` item refresh waker, `metadata` series root queue repo, `cmd/silo` wiring, DB contracts | Adopted in fork shape: complete refreshes wake waiting series roots in scope once file links are cleared, and retry when another worker holds the match; wired `SetSeriesRootWaker` alongside the fork's existing item-status and audiobook setters, and added the upstream DB contract test. |
| #6908 stop finishing partial native and Jellyfin responses on panic | `api/middleware` recoverer/metrics, `httpstream` compress, `jellycompat` router/logging, `profileedits` request | Deferred: upstream router/logging shapes differ across the fork's native and Jellyfin middleware; needs a dedicated response-lifecycle port. |
| #6902 stop WebSockets, long polls and streams skewing API p95 | `apiv2` route registration/observe metrics | Deferred: upstream registers new observe wrappers across routes (including direct/node-pairing routes absent from this fork); needs a dedicated API metrics port. |
| #6937 date-added episode pages no longer sort the library | `catalog` episode source/cursor/query executor | Deferred: upstream builds on newer catalog browse/cursor shapes than this fork carries; needs a dedicated catalog query port. |
| #6620 play the new track after an audio switch on an encoded stream | `jellycompat` audio selection restart, `playback` transcode restart/cleanup, docs, tests | Adopted in fork shape: encoded-stream audio switches round the restart position to the segment boundary; an audio recipe change clears every segment on disk (including rollback cleanup), while copy sessions keep their behavior; a restart in flight preserves audio selection options set while it runs. Kept the fork's `runningRecipe`/planned-copy restart guard and added a local `audioRecipeKey` helper instead of the upstream copy-group assembler path this fork does not carry; kept the fork's segment-boundary doc wording and omitted the upstream node keyframe-plan test that depends on absent fields. |
| #6056 keep server-built HLS playlists literal without the opt-in | `playback` manifest variables/transcode, `api/handlers` playback v3/rehome, `transcodenode` start request, sync-owned OpenAPI | Deferred: the upstream change adds `hls_variable_substitution` to `contracts/api/v2/openapi.json`, a sync-owned file this lane must not edit; it also changes the transcode-node start schema and playlist variable policy across API/node versions. Needs the sync contract lane before porting. |
| #6173 keep one resume point for split movies and episodes | `api/handlers` playback/multipart, `jellycompat`, `userdb`/`userstore`/migration, `watchstate`/`watchsync`, `web` player, sync-owned contracts/schema | Deferred: a 104-file multipart progress feature that adds a database migration, new response fields in sync-owned `contracts/api/v2/openapi.json` and `web/src/api/v2/schema.ts`, Jellyfin mapping changes and web player UI; needs the sync contract/frontend lane and a dedicated playback progress port. |
| #6824 run 14 CI jobs on a pull request instead of 46 | `.github/workflows`, CI tools/actions, `golangci.yml`, Makefile, lint scripts, CONTRIBUTING, DB contract list | Deferred: rewrites the repository CI/lint pipeline and touches workflow and golangci config, which makes this fork's changed-line lint analyse the whole tree (a known failing baseline) and conflicts with fork CI invariants; not adopted on the edge lane. |
| #6658 keep each tab's sign-in and profile when another tab changes them | `web` API client/session storage, auth provider, OAuth complete, impersonation dialog, taste seed, storage | Adopted: per-tab access/refresh token handling follows another tab's account change without clobbering profiles or impersonation state, with storage/refresh helpers and upstream tests; dropped obsolete fork-specific test cases that targeted the old shared-session behavior. |
| #5982 show error within seconds on repeated playback start 500s | `web` player v2 start retry, playback API docs | Adopted in fork shape: only `start-v2.ts` start retries treat repeated 500s as final after six attempts (~12.5s), preserving capabilities retries and fork backend preflight handling; updated upstream start tests and playback docs. |
| #6902 stop WebSockets, long polls and streams skewing API p95 | `apiv2` request observability/registry/raw registration, stream/download routes, docs | Adopted in fork shape: v2 operations can mark `Untimed` so requests are counted/logged but excluded from the duration histogram; raw WebSocket protocols are always untimed and HEAD stays timed. Marked the fork's existing media/download/ebook/playback/theme routes untimed; omitted routes absent from this fork. |
| #6908 stop finishing partial native and Jellyfin responses on panic | `api/middleware` recoverer/metrics, `httpstream` compressor, `jellycompat` router/logging | Adopted in fork shape: a panic after a response started aborts the connection instead of finishing a partial body, unsent 500s drop body-describing headers, the compressor passes invalid >999 statuses through, and the Jellyfin request logger and compressor/rewrite middleware sit inside the recoverer with deferred request logging. Skipped `profileedits` middleware hunk because that package is absent from this fork. |
| #6062 keep stopped servers from reappearing as alive | `worker` heartbeat/reconciler shutdown, `cmd/silo` main, docs | Adopted in fork shape: shutdown stops heartbeat and session writers under a bounded wait before cleanup removes the node rows; heartbeat Stop waits for its loop, and reconciler Stop refuses new syncs, cancels the in-flight sync and waits for it. Kept the fork's existing shutdown step sequence instead of upstream's cleanup-step framework; added upstream worker tests. |
| #6288 report library poster lookup failures as server errors | `jellycompat` image handler, `catalog` folder repo, docs | Adopted in fork shape: library poster route reads only the poster key via `GetPosterPath`, returns an upstream 500 on lookup failures, and falls back to session library visibility for stale or missing tags before answering 404. Kept the fork's direct poster-signing route instead of upstream's newer library-artwork resolver, and added a focused failure test. |
| #6681 count direct stream bytes as they are sent | `playback` direct-play response writer/metrics | Adopted: direct-play responses count bytes in `Write` and chunked `ReadFrom` as they are sent instead of adding the total only at stream end; kept fork metric names (`vio_direct_stream_bytes_sent_total`). |
| #6264 apply the linked provider policy when Break-glass turns off | `auth` account resolution/local login policy, docs, DB contracts | Adopted backend in fork shape: clearing `break_glass` (including demotion) turns off local password sign-in for an account with a usable OIDC or LDAP link unless the update sets a password or a temporary password must be replaced, and attaches open local sessions to that identity; reused the shared provider lookup and helper. Omitted sync-owned contract/schema doc-string updates (`contracts/api/v2/openapi.json`, `web/src/api/v2/schema.ts`) and the matching Go doc tags so contracts stay unchanged. |
| B1 backend batch 2026-12-25 | `catalog`, `metadata`, `intromarkers`, `ai`, `backup`, `onboarding`, `s3client`/`blobstore` | Batch adopted in fork shape: #6005 plugin image URL cache (five-minute reuse, cache peak tracking), #5979/#6231 numbered/dashed OP chapter recognition, #6023 onboarding tour copy, #6266 contributor docs, #6310 ISO 639-1 speech language hints, #6271 hidden extrafanart skip, #6499 parallel S3 backup uploads + zstd level 1 dump. 19 other batch candidates were already present in the fork. |
| B1 deferred 2026-12-25 | `imageutil`, `metadata`, `taskmanager`, `database/pglock` | Deferred: #6068 embedded color-profile/rotation/image size rewrite needs dedicated image pipeline port; #6570 cross-language child text isolation conflicts with the fork metadata refresh shape; #6349 disposable-sandbox task deferral references tasks absent from the fork; #6562 pglock test requires newer pglock shared-session helper. #6000/#6108/#6209/#6278 are already satisfied by newer fork code. |
| B4 E4 playback batch 2026-12-25 | `playback`, `jellycompat`, `api/handlers`, `apiv2`, `nodeinstall`, `web` player settings | After fork-shape and contract checks, the compatible B4 candidate changes were already present in the fork or reverted to fork shape; no playback code change retained. Sync-owned contracts/locales/schema untouched. |
| B4 deferred 2026-12-25 | `playback` copy-plan/engine waves, `jellycompat`, `web/src/player` | Deferred remaining B4 candidates after fork-shape/compile conflicts: 38 conflicted and 28 failed local package compile, plus web player engine files conflicting with fork player state; needs dedicated per-surface playback ports with full matrix gating. |
| B2 scanner/ingest batch 2026-12-25 | `scanner`, `rootcheck`, `api/handlers/libraries`, `catalog/folder_repo` | Adopted #6407 slow-share root listing timeout in fork shape: root probes keep the 5s stat bound and allow 30s for directory listing, Check Mount bounds root probes, relink probes use the root probe, fork virtual-root detection (`IsVirtualRoot`) and `ClearScanWarning` preserved. |
| B2 deferred 2026-12-25 | `mediaprobe`, `scanner`, `audiobooks/abs` | Deferred scanner/mediaprobe batch commits depending on newer mediaprobe container readers, `probe_fastpath` files, or ABS admin/shelf files absent from this fork; needs dedicated scanner/mediaprobe batch. |
| B3 web/UI batch 2026-12-25 | `web` UI pages/components, supporting `catalog`/`diagnostics` | Adopted non-sync web/UI batch from remaining upstream commits including #5703 letter rail/tab strip, #5906/#5907/#5980/#5983/#5986/#6014/#6020/#6021/#6022/#6140/#6141/#6152/#6158/#6232/#6282/#6379/#6402/#6559/#6832 and supporting backend #6019 catalog # prefix titles, #6215 diagnostics child profiles. Sync-owned contracts/locales/schema untouched; locale/contract-dependent pieces omitted/deferred. |
| B3 deferred 2026-12-25 | `web`, `profiles`, `directconn`, sync contracts/locales | Deferred: #6203/#6166 Add Mac/node locale-dependent UI, #6057/#6326 avatar catalog and manager policy need sync-owned contracts/fixtures/schema, #6443 directconn conflict with fork network policy shape, #5908 report dialog needs locale copy, #6084 breaking removal of catalog keywords omitted because it changes sync-owned contracts. |
| #2065 apply name_prefix to v2 catalog text searches | `catalog` resolver/cursors/search providers, `apiv2` catalog docs, regenerated sync contracts/schema | Adopted on the sync-owned contract lane: v2 text searches honor name_prefix for relevance/title-sorted searches with prefix narrowing, Meilisearch prefixed searches route to PostgreSQL, totals/cursors follow narrowed rows; regenerated `contracts/api/v2/openapi.json` and `web/src/api/v2/schema.ts` with the fork generators and added the DB contract test entry. |
| Admin Insights backend port 2026-12-25 | `api/handlers` admin_insights*, `apiv2` admin_insights*, router/main wiring, generated contracts/web types | Ported the fork-absent Admin Insights backend surface from upstream 893e2b9f9: all handlers/admin_insights* files, apiv2 admin_insights* routes and cursor sealing helpers, AdminHandler.InsightsSource, provider wiring in `cmd/silo/main.go`, and regenerated `contracts/api/v2/openapi.json`, `web/src/api/v2/operations.ts`, and `web/src/api/v2/schema.ts`. Added compatibility helpers for fork-absent history fields. |
| #6536 respect the server log level and muted prefixes | `logfilter`, `logstream`, `opslog`, `activitylog`, `cmd/silo` logging wiring | Adopted in fork shape: log streams carry pointers through buffers/drains so the configured log level and muted prefixes apply to console, opslog and activity log consumers; kept fork activity-log DB test on the pointer stream. |
| B14 playback wave 3 (5 upstream PRs) | `playback`, `jellycompat`, `catalog` | Adopted fork-shaped: #f11b6150f release NVDEC surfaces before speed encoder queues; #6baea12d3 assume H.264 4.1 for unknown output frame size; #14b368cec treat unknown/implausible frame rates as unknown in H.264 planning and GOP sizing; #d944929e5 overlapping Jellyfin playlist readers wait for the winning start; #6507 show each series once in Recently Added TV via UniqueTargets. Local compile of playback/jellycompat/catalog/handlers passed. |
| M1 mega backend/catalog/metadata/scanner/web/contracts remainder (2026-12-25) | `scanner`, `rootcheck`, `markers`, `catalog`, `metadata`, `historyimport`, `apiv2`, `web`, `omnibus` | Mega batch consolidating the remaining non-playback remainder. Ported fork-shaped: #6194 removed library paths leave no snapshots behind; #6069 shrink bundled template posters/brand/gallery/PDF.js assets; #6744 read settled markers without lookup pass; #6517 recover bundled Redis from zero-filled AOF tails (omnibus only); #6489 skip artwork-only plugins in default-order episodes; #6311 show/edit destination profiles in history-import web admin (regenerated OpenAPI and web v2 types, fork optional source list and silo/vio destination mapping). Verified already present in fork from the remaining list: #6911 (metrics omit Linux peak RSS), #6151 (series watched count fast), #6250 (shared query planner helper), #6096 (Audiobookshelf weak ETags). Deferred with concrete hard blockers: #6724 keep ebook reading progress when renamed/moved depends on absent ebook removal-grace prerequisite tests/layer; sync auth/device suite (#6560/#6333/#6315/#6305/#6371) depends on absent Sync v2/ML-DSA layers; locale-heavy profile subtitle defaults (#6312) requires sync-owned locale catalog regeneration; mediaprobe fastpath cluster (#6196/#6606/#6776/#6725/#6111/#6228/#2fa21216e) depends on absent new mediaprobe/fastpath/scanner reconcile layers; scanner bench/harness (#6201) and web launch/remote nav (#6082/#3012) conflict with fork-deleted routes/components; #6314/#6210/#6220/#5322/#6149/#6074/#6004/#6625/#6268/#6200/#6098/#6085/#50df89beb need absent newer admin/web/locale or playback layers. |
| M2 playback remainder mega batch (2026-12-25) | `playback`, `worker` | Mega batch for the playback remainder. Ported fork-shaped: #6540 batch session updates and avoid repeated watch time scans (added SessionSync.PositionUpdatedAt field to fork shape); #e76b9ed7e match fixed quality plans to encoded frames; #e55ae73f8 ignore implausible frame rates when sizing downloads. B14/#893 already merged in fork covers #f11b6150f, #6baea12d3, #14b368cec, #d944929e5, #6507. Deferred playback remainder with concrete hard blockers: absent newer playback layers in fork (copy_group_assembler/copyGroups, Vulkan queue startup, refreshed SDR capability cache, newer copy-plan/node-move structures, newer watchsync/playback provider-account fields, newer protocol/transcode planner fields, and fork-deleted player/contract fixtures) block #6524/#6522/#6513/#6510/#6353/#6170/#6136/#6111/#6085/#6074/#6067/#6001/#5776/#5770/#5586/#5262e1079/#458416b01/#2904f5f33/#2325ae4cc/#2577cd42e/#2af214e1c/#3b8b7bfdd/#091986f9a/#9bf2a2255/#6db8b0991/#8c239c143/#3e3c58f8a/#3164ca79e/#31538cbd8/#08d169b0b/#0fcdb5926/#bc8566cd9/#d6df6839d/#f228f0efd/#72ad7b166/#46acb970d/#c219110a7/#739114bb0/#893e2b9f9/#6ffa6f59d/#c92b7a048/#f0847b43f/#e0fef3293/#8e36c6bc6/#d14f9ff28/#c0836268a/#a10fb599e/#118226ed7/#953def7e1/#61ac90665/#2d07926d6/#a7a4b4dc8/#6ed4c04ba/#de98ffd29/#71620ad4a/#7a367305a/#ed881c659/#61f6703ea/#d2abc5f58/#d2d7771d3/#cfe1b115d/#5715528b7/#514ca9190/#9aff54d56/#5356a99cf/#62d8971e8/#e79be9fdf/#cfe1b115d and playback-adjacent #670bf7206/#1e809a871/#6569/#6149. Full playback matrix gate required on branch image before merge. |
| M3 remainder mega batch (2026-12-26) | `subtitles`, `proxy`, `jellycompat`, `embeddedsub`, `admin`, `worker`, `migrations`, `web` | Mega remainder batch. Ported fork-shaped: #6085 compress subtitles and add subtitle revalidation (fixed transcodenode httpstream import and fork subtitle test shape); #6569 show current PGS subtitle after seek (PGS lead-in window, fork-local WithoutQueryParam helper and embeddedsub import); #6149 advance live playback positions between session reads (added PositionAt/SessionSync.PositionUpdatedAt, migration, admin session API, regenerated OpenAPI/web types/fixtures, kept fork admin views and sheet components). Verified already present/merged from the remaining list: #6507, #6baea12d3, #14b368cec, #6911, #6151, #6250. Remaining unmatched items are deferred with concrete code-level blockers recorded below: absent newer playback copy-group/Vulkan/SDR-cache/transcode planner layers; absent mediaprobe fastpath/reconcile layers; absent Sync v2/ML-DSA and watch-party provider-account layers; missing sync-owned locale catalog keys; and fork-deleted admin-insights/web routes. |
| M4 scanner/mediaprobe + docs remainder (2026-12-26) | `mediaprobe`, `scanner`, `mediacontainer`, `fspath`, `web/locales`, `docs` | Mega batch ported fork-shaped: #6196 Go MKV/MP4 container probing with tail verification (restored matroska_tracks helpers, bounded probe slot/OpenLimit, mediaprobe duplicate helper removal, mediacontainer format whitelist helpers); #e8701e8b4 read opening metadata and indexed Matroska tail together; #d2314b342 Continue Watching locale unit sync; #c010f9d0b contribution docs clarification (fork workflow untouched). Local Go compile of mediaprobe, mediacontainer, scanner, fspath and web typecheck passed. |
| M5 scanner/mediaprobe fastpath follow-ups (2026-12-26) | `scanner`, `mediaprobe` | Mega batch ported fork-shaped onto the M4 container-probe layer: #6211 accept both path range operators under C collation; #10abfa1f90 reuse the first HEVC picture when checking a Matroska tail (with the mediaprobe `ebu3213` color name and MP4 PQ-tag fallback prerequisites from 2fa21216ec); #5b69a3c073d combine bounded MP4 probes and preserve fallback time; #e79be9fdf40 read small EAC3 trailers and verify delayed MP4 video tracks; #189246097e4 read indexed Matroska text and fonts without a second probe; #19e65f846dc keep unchanged MP4 tracks that declare padded dimensions; #2109ffe888f read an indexed MP4 picture with the opening and tail; #d2d7771d39d recognize MP4 sample dependencies alongside sync tables. Restored bounded ffprobe output, damaged-file marked limits and `errTruncatedMedia` rejection classification; kept the deeper analysis window on virtual/relayed sources only so local delayed-video recovery uses FFprobe defaults. Verified already present from the remaining list: #5931 hidden/__MACOSX skip (ABS handler hunk targets deleted fork routes), #6194 snapshot cleanup, #6196/#e8701e8b4 (M4), #6206 no usable library path, #6489 artwork-only plugins, #6018 See all watched rows, #6250/#6151, #6284 season badges, #6238 push retries, #6114 embedded subtitle bounds, #6047/#6045 metadata writes, #6313 stored provider IDs picker, #6517 Redis AOF recovery (code; workflow hunk deliberately left untouched), #6401/#6404/#5985 web copy tweaks. Still deferred from this wave: #2fa21216ec scanner subtitles-only media-detail retry (conflicts with fork scan identity fastpath and guarded file_repo; prerequisite mediaprobe pieces already ported), #1ccc906e9 show file count (fork scanner/reconcile shape), #2d07926d6 halfvec/column diet and #9fa1b5d94 provider RPC parallelism (large catalog/metadata refactors needing their own ports), #6111 local demuxer restriction (fspath media guard plus playback call sites; port with the playback gate), #6724 ebook removal grace. |
| M6 ebook reading-progress preservation (2026-12-26) | `catalog`, `api/handlers`, `ebooks`, `literaryworks`, `scanner`, `rootcheck`, `docs` | Mega batch ported fork-shaped: #6723 keep reading progress when an ebook file goes missing for a scan (holds ebooks for the removal grace with the manga-chapter immediate-delete exception, adds `EnsureListedIDs`/`ensureAccessibleIDs` listing checks for SQLite personal list pages, keeps held editions out of literary-work matching and scheduled ebook enrichment, adds held-item listing/search/enrichment tests and docs); #6724 keep an ebook's reading progress when its file is renamed or moved (moves the existing file row and item in either scan order when exactly one absent file matches format, size and ISBN or normalized title/authors, skips ambiguous copies/unavailable roots, refreshes root reachability checks, adds relink tests and db-contracts entries). Dropped the fork-deleted `library_collection_batch_mutations.go` modification, the duplicate `episodeCardContextOf` test helper, and merged rootcheck imports. Deferred independently: #6228 show file count on single-episode scans (large snapshot/group-reconcile/override-target port over the fork scanner shape). |
| M7 newer upstream remainder (2026-12-26) | `jellycompat`, `web`, `config`, `backup`, `opslog`, `metadata` | Mega batch of newer portable upstream fixes ported fork-shaped: #7008 Jellyfin Web Next Up day limit; #6957 web library-card redraw/time-ago cache; #7003 genre and studio item lookups for Jellyfin Web (uses fork `writeJSON` instead of absent ETag helper); #6892 reject a cron time zone prefix with no schedule; #6180 apply missed backup.time changes within ten minutes; #7029 allow full restore after moving to the single-container image; #6925 opslog keeps warnings and sign-in lines past the row cap (tests merged with fork opslog DB tests); #5631 always delete the item a merge empties (rebinds retry deadlocks; omitted the custom-tags merge step because the fork schema lacks `custom_tags`). Found already present/duplicated on edge: #5349 Complete Refresh unmatched TV (dropped duplicate cherry-pick). Deferred: #7041 Upcoming episode_libraries (depends on upstream `episodeShownSQL` shape not in fork episode predicate), #7023 refresh timeout day wait and other metadata refresh refactors needing dedicated port. |
| M8 newer upstream remainder 2 (2026-12-26) | `historyimport`, `backup`, `apiv2`, `web`, `metadata`, `taskmanager` | Mega batch of newer portable upstream fixes ported fork-shaped: #6792 history-import repeated import skips plays Silo already holds (merged tests with fork historyimport tests and kept db-contracts unified); #7022 backup preview compares many uploaded images from one bucket listing (renamed new test store to avoid fork `countingStore` collision and merged db-contracts entry); #6874 web subtitle cues decode character references like `&amp;` (kept fork cue-placement helpers beside the new decoder); #7023 metadata refresh waits a day after a run out of time (merged export test helpers and sync/time imports). |
| M8 newer upstream remainder 2 (2026-12-26) | `historyimport`, `backup`, `apiv2`, `web`, `metadata`, `taskmanager` | Mega batch of newer portable upstream fixes ported fork-shaped: #6792 history-import repeated import skips plays Silo already holds (merged tests with fork historyimport tests and kept db-contracts unified); #7022 backup preview compares many uploaded images from one bucket listing (renamed new test store to avoid fork `countingStore` collision and merged db-contracts entry); #7023 metadata refresh waits a day after a run out of time (merged export test helpers and sync/time imports). Verified already present in fork shape: #6874 web subtitle cues decode character references (`parseVTT.decodeVTTText` already used for VTT and live cues; dropped duplicate hook decoder). |
| M9 newer upstream remainder 3 (2026-12-26) | `blobstore`, `s3client`, `backup`, `metadata`, `storagetransition`, `jellycompat`, `catalog` | Mega batch of newer portable upstream fixes ported fork-shaped: #7020 keep uploaded title and person images in a storage move (added fence waits for `Matches` checks, storage-transition uploaded artwork copy, backup snapshot/uploaded-artwork coverage, merged test helpers and db-contracts entry); #6919 leave favorites out when an app asks for IsFavorite=false (added Jellyfin query exclusion flag and user-state helper wiring; dropped the fork-deleted mixed-episode test file and kept the fork query condition without absent minCriticRating). |
| M10 task scheduling and omnibus remainder (2026-12-26) | `autoscan`, `downloads`, `metadata`, `scanner`, `taskmanager`, `omnibus`, `scripts/ci` | Ported fork-shaped: #6768 stop recording empty runs of frequent queue tasks (due-work checks for webhook retries, match, download prep and artwork cache; dropped the duplicate `match_queue_due.go` because the fork already has `movieQueueDue`/`seriesRootQueueDue` and HasDue methods, kept updated db-contracts entries); #6780 stop PostgreSQL refetching its planning memory in omnibus (`svg-postgres/run` memory settings and docs). Registered #6731 HDR10+ presence check test in the unified db-contracts list (code already present). |
| M11 newer upstream remainder 4 (2026-12-26) | `plugins`, `api/handlers`, `web` player | Ported fork-shaped: #6230 allow plugin upgrades from legacy trailing-slash routes (plugin manifest and config sensitivity legacy-path handling, handler canonicalization, DB contract tests); #6162 web player does not count a refused autoplay as a playback stall (VideoPlayer and auto-quality downshift handling plus tests). |
| #7124 Silo Wrapped and Server Wrapped sync (2026-12-27) | `api/handlers`, `apiv2`, `catalog`/`metadata`/`backup`, `web`, locales, contracts, fixtures | Adopted in fork shape: Wrapped history endpoints, Server Wrapped web surfaces, history-removal-by-file migration, and canonicalization/reattribution fixes. Kept fork contracts by dropping the absent admin media-transfer capability/downloads field and origin-decision metadata (OpenAPI regenerated from fork registries), kept fork progress/history schema columns (`user_watch_progress` without `last_file_position_seconds`, no absent `watch_together_history`/`playback_start_refusals` references), adapted Wrapped invitations to fork session/demo checks without granted-app/origin decisions, merged fork+upstream locale catalogs/keys preserving fork strings, and kept fork strong capability ETags/fixture expectations. Branch and `:edge` full matrix: 13/14 non-provider cells pass; `tv-audio` remains the persistent provider/first-frame miss after retry. |

## 2026-12-26 upstream merge tracking

- Merged `Silo-Server/silo-server` main `189807ced9` into `edge` as merge commit `8cf282b04d` (parents: `10af10770c` fork edge and `189807ced9` upstream main). Ancestry parity is `0` commits behind upstream; the fork tree and invariants remain on `8cf282b04d`.
- This PR records that big upstream merge for tracking and review. Semantic adoption of the upstream changes (including features previously treated as non-goals) is tracked separately so nothing is dropped; follow-up PRs must use hosted GitHub Actions for tests/builds.

| Upstream sync dialogue (2026-12-27) | `dialogue`, `watch-companion`, `mediatrack`, contracts | Deliberate divergence, recorded here: the fork tree has no Watch Companion/dialogue subsystem (`internal/dialogue`, companion handlers, apiv2 routes, web panel) since sync-restore `a8da0aa264`, carried through the #917/#918 syncs. Upstream `8bce1d6392` (recap language from subtitles that translate well) touches only that absent subsystem plus its endpoint descriptions, so the merge resolves to the fork shape: companion files stay deleted, `audio_select.go` keeps the fork version (no `ResolveAudioLanguage`/`ItemOriginalLanguage`), and contract/doc descriptions stay at the fork text for the absent endpoint. The merge commit still carries `8bce1d6392` in ancestry (0 behind). Restoring the dialogue subsystem is its own tracked effort, not part of this one-commit sync. |
| Upstream sync TV (2026-12-27) | `tv`, `apiv2/tv*`, `web/admin-tv`, `web/tv`, contracts | Same shape as the dialogue row: the fork tree has no Live TV subsystem (`internal/tv`, TV admin/watch apiv2 routes, `web/src/pages/admin-tv` and `web/src/pages/tv`) since sync-restore `a8da0aa264`. Upstream `44e2fde258` (scheduled-channel 4K-only filtering) touches only that absent subsystem plus its endpoint descriptions, so the merge resolves to the fork shape: TV files stay deleted (including the otherwise-clean new `ChannelVersionsField.tsx`, whose imports are deleted modules) and contract schemas stay at the fork text. The merge commit still carries `44e2fde258` in ancestry (0 behind). Restoring the TV subsystem is its own tracked effort, not part of this one-commit sync. |
| Upstream sync 2026-12-27 | `edge` adoption of `d5b08d2bcb..01c448cf80` (20 commits) | Adopted in fork shape: #6851 refuse deleting access groups used by pending invitations (store, audit, invitations repository locking, problems, web group column + refresh, DB contracts); #7019 reject subtitle/audio extracts cut off by a source read error (shared `demuxReadFailed` helpers added to this fork, stream/window/incomplete-copy handling, tests); #6848 single-lock metadata edits (`lock_fields`/`unlock_fields`, validation, lock-change SQL in item/season/episode repos, KDoc, web dialog sending only changed locks; `custom_tags` from the same upstream commit is still absent in this fork and omitted); #6820 storage migration `failure_reason` classification, safe logging, S3 error text redaction, web English failure guidance in the fork's non-i18n StorageSettings; #6722 task `stop_reason`/`max_runtime_ms` read back from the saved message, web task text, English locale key; #6705 series poster on Recently Added episode cards and localization; #5143 untitled episode `Episode N` default handled by fork's episode card text helpers; #6878 Home row editor titles wrap and row-by-row keyboard drag; #6452 library letter rail loses backing panel and whole-page padding reserves its strip; #6834 collection default sort reset with fork's terminal-not-found cache predicate preserved; #6438 clamped-text reading direction via restored shared `ClampedText` + `useClampCut` threshold and fork-shape AudioTrackMenu; #6425 Health Strip stable height using fork's row grid; #5922 subtitle swatch radio semantics/forced-colors ported to the fork's `SubtitleAppearanceSettings`; #6421, #6849, #6420 web/onboarding tweaks; docs corrections for adopted behavior. Added missing English messages for adopted keys (`taskStatus.maxRuntimeReached`, `collections.toast.resetSortFailed`, `catalog.sort.defaultNamed`) and registered new DB contracts in the unified list. Deferred: #6802 scanner theme-listing cache (depends on the absent `walkListings` scan layer); #6840 Edit Metadata workspace shared host (depends on absent `ItemMetadataDialog`/`ArtworkOverview` admin workspace); #6434 fullscreen trailer scrollbar gutter (depends on the absent scrollbar-gutter reservation block); #7007 documentation-only rewrites touching features absent from this fork were kept at fork shape except catalog `getWatchState` and adopted section text. |
