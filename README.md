<h1 align="center">Vio</h1>

<p align="center">
  A self-hosted media server built on
  <a href="https://github.com/Silo-Server/silo-server">Silo</a>.
  Vio adds Stremio and AltMount streaming through virtual libraries, so a
  catalog can play titles that are never stored on disk.
</p>

<p align="center">
  <a href="https://github.com/Silo-Server/silo-server/releases"><img alt="Latest GitHub release" src="https://img.shields.io/github/v/release/Silo-Server/silo-server?include_prereleases&amp;sort=semver&amp;display_name=tag&amp;style=flat-square&amp;label=release"></a>
  <a href="https://github.com/orgs/Silo-Server/packages/container/package/silo-server"><img alt="Container image on GHCR" src="https://img.shields.io/badge/container-GHCR-2496ED?style=flat-square&amp;logo=docker&amp;logoColor=white"></a>
  <a href="https://github.com/Silo-Server/silo-server/actions/workflows/docker.yml"><img alt="Continuous integration" src="https://img.shields.io/github/actions/workflow/status/Silo-Server/silo-server/docker.yml?branch=main&amp;style=flat-square&amp;label=CI"></a>
  <img alt="Go 1.27" src="https://img.shields.io/badge/Go-1.27-00ADD8?style=flat-square&amp;logo=go&amp;logoColor=white">
  <img alt="React 19" src="https://img.shields.io/badge/React-19-149ECA?style=flat-square&amp;logo=react&amp;logoColor=white">
  <a href="LICENSE"><img alt="AGPL-3.0-or-later license" src="https://img.shields.io/badge/license-AGPL--3.0--or--later-555555?style=flat-square"></a>
</p>

<p align="center">
  <a href="#quick-start">Quick start</a>
  · <a href="#first-time-setup">First-time setup</a>
  · <a href="#make-streaming-work">Streaming setup</a>
  · <a href="#documentation">Documentation</a>
  · <a href="CONTRIBUTING.md">Contributing</a>
</p>

---

> [!WARNING]
> Vio is pre-release and tracks upstream Silo. APIs, configuration, and
> database migrations may change before 1.0. Back up `SECRET_KEY` and the
> database before updating. Losing `SECRET_KEY` makes encrypted settings such
> as provider and storage keys unrecoverable.

Movies and series are the 1.0 scope. Audiobooks, ebooks, and Audiobookshelf
compatibility remain beta.

## What Vio does

- **Stream from a Stremio addon.** A tokenized manifest URL becomes virtual
  `virtual://movies` and `virtual://series` libraries. Titles stream on demand
  and use zero storage.
- **Track AltMount and Prowlarr.** Optional completion checks and release
  discovery feed the same virtual catalog.
- **Play what fits.** Direct play when possible, remux when needed, transcode
  otherwise, with VA-API, Intel Quick Sync, NVENC, or VideoToolbox.
- **Organize locally.** Movies, series, audiobooks, ebooks, podcasts, and manga
  in one catalog, matched through metadata plugins such as TMDB and TVDB.
- **Share.** Household profiles with their own watch state, library access, and
  parental controls.
- **Connect.** The web app, the Jellyfin/Emby-compatible API, and the
  Audiobookshelf-compatible listener.

<table>
  <tr>
    <td width="33%" valign="top">
      <strong>Play</strong><br><br>
      Direct play when possible, remux when needed, transcode otherwise, with
      VA-API, Quick Sync, and NVENC hardware acceleration.
    </td>
    <td width="33%" valign="top">
      <strong>Organize</strong><br><br>
      One catalog for films, series, audiobooks, ebooks, podcasts, and manga,
      matched through metadata plugins such as TMDB and TVDB.
    </td>
    <td width="33%" valign="top">
      <strong>Connect</strong><br><br>
      Use the included web app, or the Jellyfin/Emby-compatible API with clients
      such as <a href="https://vidhub.okaapps.com/what-does-vidhub-do/">VidHub</a>,
      <a href="https://github.com/jarnedemeulemeester/findroid">Findroid</a>, and
      <a href="https://firecore.com/infuse">Infuse</a>. Client coverage varies.
    </td>
  </tr>
  <tr>
    <td width="33%" valign="top">
      <strong>Share</strong><br><br>
      Household profiles with their own watch state, library access, and
      parental controls.
    </td>
    <td width="33%" valign="top">
      <strong>Manage</strong><br><br>
      Libraries, users, providers, storage, search, and playback are configured
      in the admin interface, not in config files.
    </td>
    <td width="33%" valign="top">
      <strong>Scale</strong><br><br>
      Start with one integrated server; add transcode and proxy nodes that
      need only its URL and a key when you need to.
    </td>
  </tr>
</table>

## Quick start

```sh
curl -fsSLO https://raw.githubusercontent.com/kipsilabs/Vio/main/docker-compose.yml
curl -fsSL https://raw.githubusercontent.com/kipsilabs/Vio/main/.env.example -o .env
```

Generate the required secret and a database password, and add them to `.env`:

```sh
key="$(openssl rand -base64 48)"
printf '\nSECRET_KEY=%s\n' "$key" >> .env
printf 'POSTGRES_PASSWORD=%s\n' "$(openssl rand -hex 24)" >> .env
```

Back up `SECRET_KEY` somewhere other than the database dump. The server refuses
to start without it.

Edit `.env` for your install:

| Variable | Meaning |
| --- | --- |
| `MEDIA_ROOT` | Host path to your media, mounted read-only. Required. |
| `MEDIA_CONTAINER_ROOT` | Container path for that mount, default `/mnt/media`. Change it only if existing libraries already use another path. |
| `VIO_DATA_ROOT` | Host directory for PostgreSQL, Redis, plugins, artwork, and transcodes, default `/opt/vio`. |
| `VIO_IMAGE` | `ghcr.io/kipsilabs/vio:latest` for stable, `:dev` for `main`, or a pinned `:<sha>`. |
| `PORT`, `JF_PORT`, `ABS_PORT` | Host ports for the web UI (8090), Jellyfin/Emby (8096), and Audiobookshelf (13378). |

Start the stack:

```sh
docker compose up -d
```

Open <http://localhost:8090>. The primary node applies database migrations on
start. The Compose file runs PostgreSQL and Redis as separate services; Vio
images are base-only and do not bundle them.

Hardware transcoding (VA-API or NVIDIA) and the PostgreSQL and Redis ports for
another Silo server are commented out in `docker-compose.yml`; uncomment the
lines you need. Proxy and transcode nodes reach the server on its web port and
need neither PostgreSQL nor Redis.

```sh
docker compose --profile search up -d
```

### Hardware transcoding

The default `docker-compose.yml` does not pass a GPU into the container. Add
device access to the `vio` service. For Intel or AMD VA-API / Quick Sync:

```yaml
    devices:
      - /dev/dri:/dev/dri
```

For NVIDIA, with the NVIDIA Container Toolkit installed:

```yaml
    deploy:
      resources:
        reservations:
          devices:
            - driver: nvidia
              count: all
              capabilities: [gpu, compute, utility, video]
```

The `video` capability exposes the NVENC/NVDEC libraries; without it, FFmpeg
sees the GPU but encodes in software.

### Images and updates

- `:latest` — stable builds.
- `:dev` — the latest `main`.
- `:<full-sha>` — pin one build.
- `:build-N` — ordered build number.

Pin `VIO_IMAGE` if you want updates to be deliberate. To update, back up first,
then run:

```sh
docker compose pull
docker compose up -d
```

## First-time setup

With no admin account, <http://localhost:8090> redirects to `/setup`. The wizard
creates the admin account and then walks the server. Only **Account** is
required; the rest can be skipped and revisited from the step rail.

1. **Account** — admin username, email, password, and the household profile
   name.
2. **Server** — server name, the public URL clients should use (set this before
   remote access), and trusted proxies if Vio sits behind a reverse proxy.
3. **Playback** — video transcoding on or off, hardware acceleration (`Auto`,
   Intel Quick Sync, VA-API, NVIDIA NVENC, VideoToolbox, or software), whether
   4K may transcode, and HDR tone mapping on the GPU and/or CPU. Leave the FFmpeg
   path blank to use the bundled binary at `/opt/silo-ffmpeg/bin/ffmpeg`.
4. **Storage** — local storage or S3, with optional URL authentication.
5. **Libraries** — local media folders. Virtual libraries are created in the
   next step.
6. **Streaming** — the Stremio provider and virtual libraries; see below.
7. **Requests, Subtitles, Connect apps, Features** — optional.
8. **Done** — open the admin UI.

### Transcode directory

The Compose file mounts `${VIO_DATA_ROOT}/transcode` at `/tmp/vio-transcode`.
The server default is `/tmp/silo-transcode`, which is not that mount. To keep
transcodes on the host volume, set the transcode directory to
`/tmp/vio-transcode` in the Playback step or in **Admin › Settings › Playback**.

## Make streaming work

Open **Admin › Settings › Streaming**, or go directly to
`/admin/settings/streaming`.

### 1. Stremio provider

- **Enable streaming** — on.
- **Manifest URL** — the tokenized addon URL ending in `/manifest.json`. HTTPS
  is required for public hosts. Paste the whole URL including its token;
  providers rotate tokens, so re-paste it if playback starts failing with 401 or
  403.
- **Check Connection** — verifies the server can reach the manifest with the
  staged values. Fix the URL, DNS, or network before going further.
- **Discover versions before playback** — lists versions when a title opens.
  Leave it off to discover only when playback starts.
- **TMDB API key** — optional; resolves TMDB IDs to provider IDs for broader
  coverage.
- **Cache TTL**, **Probe cache TTL**, **Candidate trust window** — how long
  provider candidates, finished probe verdicts, and stored candidates are
  reused. The defaults are fine for a first setup.
- **Provider identity repair** — leave **Off** unless older rows cannot re-match
  after a provider renumbering.

### 2. Virtual libraries

- Click **Create Virtual Libraries** to create the zero-storage
  `virtual://movies` and `virtual://series` libraries, or select existing ones.
- **Monitor file** — the filename tracker for monitored titles.
- **Schedule refresh** — how often monitored titles re-check the provider
  (30–10080 minutes).

### 3. Network access

Both default to off. Enable only what your provider needs.

- **Allow HTTP for local manifests** — permits `http://` manifest URLs on
  private/local networks only. Public hosts still require HTTPS.
- **Allow private network streams** — lets playback contact localhost, LAN, and
  link-local addresses. This weakens SSRF protection: a compromised provider
  could make Vio request internal services. TLS checks stay on.

### 4. Optional automation

- **Prowlarr URL / API key** — base URL only, no indexer path, plus the key. The
  check interval and search timeout control polling and aggregation.
- **AltMount URL / API key** — authoritative completion status, with its own
  check interval.

### 5. Quality

**Quality** holds Vio's scoring profiles. The defaults work; adjust them only if
you want a different ranking in the version picker.

Save the page. Fields the UI marks **Restart required** take effect after:

```sh
docker compose restart vio
```

### Verify

1. Run **Check Connection** in the Stremio provider group.
2. Open a movie or series from the virtual library. Versions should appear when
   discovery is enabled.
3. Play one. The first start may take longer while the provider fetches the
   release; later plays reuse the stored inventory.
4. Use the **Virtual Release Desk** link at the top of the Streaming page for
   candidate health, failed deliveries, and recent releases.

## Troubleshooting

- **401 or 403 on the manifest** — the token is wrong, expired, or rotated.
  Re-paste the tokenized URL from the provider.
- **502 or 503 when browsing or playing** — Vio cannot reach the provider. Check
  the manifest URL, DNS, and the provider itself, then retry.
- **A stream is blocked as a private address** — enable **Allow private network
  streams** only if your provider is on your LAN; read the warning first.
- **A local `http://` manifest is refused** — enable **Allow HTTP for local
  manifests**; public hosts still require HTTPS.
- **A setting did not apply** — check for the **Restart required** badge and run
  `docker compose restart vio`.
- **Logs** — `docker compose logs -f vio`.

## Documentation

- [Fork differences](docs/architecture/fork-divergence.md) — what Vio changes
  against upstream Silo and what must survive a merge.
- [Settings API](docs/settings-api.md), [Downloads API](docs/downloads-api.md),
  and [Apple Push Display Token](docs/notifications-push-api.md) — client
  contracts.
- [Development guide](DEVELOPMENT.md) — source setup, builds, tests, migrations.
- [Upstream user manual](https://siloserver.org/docs) — installing, storage,
  users, transcode nodes, backups, and updates for the Silo features Vio shares.
  It does not cover Vio's Stremio/AltMount streaming; use this README for that.

## Community and contributions

Bugs and install problems: [kipsilabs/Vio issues](https://github.com/kipsilabs/Vio/issues).
Upstream Silo: [Silo-Server/silo-server](https://github.com/Silo-Server/silo-server)
and its [Discord](https://discord.gg/siloserver).

Native clients are developed in
[`silo-apple`](https://github.com/Silo-Server/silo-apple) and
[`silo-android`](https://github.com/Silo-Server/silo-android). Client-visible
API, authentication, playback, or metadata changes should consider both.

We accept pull requests from maintainers and eligible contributors. Contributors
need a previous pull request merged in a Silo repository or a maintainer’s
invitation.

Bug fixes do not require a new issue. Describe the problem and how you verified
the fix in the pull request. Link an existing issue if one covers the bug.

Feature ideas go in
[Discussions → Ideas](https://github.com/Silo-Server/silo-server/discussions/categories/ideas),
not issues.

For feature submissions, see [contributor eligibility](CONTRIBUTING.md#contributor-eligibility).
If you want to report a bug, see [how to write a useful issue](CONTRIBUTING.md#write-a-useful-issue).

## Supporting Silo

Vio is a fork; the sponsorship links below support the upstream Silo project.

Silo is free and open source, and it will stay that way. It's built in spare
time and paid for out of pocket.

<p align="center">
  <a href="https://github.com/sponsors/quick104"><img src="https://img.shields.io/badge/sponsor-GitHub%20Sponsors-EA4AAA?style=for-the-badge&amp;logo=githubsponsors&amp;logoColor=white" alt="Sponsor Silo on GitHub Sponsors"></a>
</p>

### Sponsors

<p align="center">
  <a href="https://macroscope.com">
    <img src="assets/macroscope-banner.png" alt="Sponsored by Macroscope" width="400">
  </a>
  <br>
  <sub>Code review is supported by <a href="https://macroscope.com">Macroscope</a> through its open source program.</sub>
</p>

## License and trademarks

Silo's source code is licensed under the
**GNU Affero General Public License v3.0 or later** (`AGPL-3.0-or-later`), with
an additional permission to combine it with platform SDKs such as the Windows
App SDK. See [LICENSE](LICENSE) and [PLATFORM-EXCEPTION.md](PLATFORM-EXCEPTION.md).

Vio is an independent fork of Silo. The **Silo name, logo, and wordmark are
trademarks of Silo Media L.L.C.** and are not covered by the AGPL. Vio refers to
Silo only to describe its upstream. Forks and redistributions may use the code
but must not use the Silo brand as their identity and must remove or replace
the brand assets. See [TRADEMARK.md](TRADEMARK.md) for permitted referential
use, including phrases such as "compatible with Silo."
