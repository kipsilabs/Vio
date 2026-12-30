<h1 align="center">Vio</h1>

<p align="center">
  A self-hosted media server built on
  <a href="https://github.com/Silo-Server/silo-server">Silo</a>.
  Vio adds Stremio and AltMount streaming through virtual libraries, so a
  catalog can play titles that are never stored on disk.
</p>

<p align="center">
  <a href="https://github.com/kipsilabs/Vio/actions/workflows/ci.yml"><img alt="Continuous integration" src="https://github.com/kipsilabs/Vio/actions/workflows/ci.yml/badge.svg?branch=main&amp;style=flat-square&amp;label=CI"></a>
  <a href="https://github.com/kipsilabs/Vio/pkgs/container/vio"><img alt="Container image on GHCR" src="https://img.shields.io/badge/container-GHCR-2496ED?style=flat-square&amp;logo=docker&amp;logoColor=white"></a>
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

## Requirements

- Docker with Compose 2.24 or newer.
- A tokenized Stremio addon manifest URL ending in `/manifest.json` for
  streaming. Public manifests must use HTTPS.
- A media folder for local libraries. If you only stream, point `MEDIA_ROOT` at
  an empty directory; the Compose file still requires the variable.
- Optional: an Intel/AMD GPU (`/dev/dri`) or an NVIDIA GPU with the NVIDIA
  Container Toolkit for hardware transcoding.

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

Optional full-text search: set `MEILI_MASTER_KEY` in `.env`, then start the
search profile:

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

`latest` is the newest release (until the first release, it follows every
`main` build), and `dev` follows every `main` build. Each
release also gets its own version tag, such as `0.24.0`, to pin. Every build
carries an ordered `build-N` tag and its full commit SHA. [Release versioning](docs/release-versioning.md)
defines each tag and the SemVer contract.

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
