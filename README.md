# curatebrr

> [!WARNING]
> **curatebrr is alpha software. Do not rely on it for daily use.**
> Requests can change your library. [Try a release](#try-a-release) with test accounts and disposable media before connecting services you depend on.

curatebrr is a self-hosted web app for managing requests, targeted file refreshes and playback across Plex, Silo, Jellyfin and Emby with Radarr, Sonarr and Lidarr. You play media through your usual client.

When an arr upgrades, imports, renames or removes a file, curatebrr notifies the affected media servers and confirms the result through their APIs. Because it never walks media files or forces full library scans, it works with remote storage. Persistent mismatches appear in **Mismatches** and optional Discord notifications.

Curated playlists and collections (from list services such as Trakt and MDBList) are planned. See [docs/ideas/curatebrr.md](docs/ideas/curatebrr.md) for the product brief and [GLOSSARY.md](GLOSSARY.md) for shared terms.

## Status

Current release: [v0.2.2](https://github.com/curatebrr/curatebrr/releases/tag/v0.2.2).

| Service | Requests | Targeted refreshes | Video confirmation | Daily compare | Playback and stats | Profile sign-in |
| --- | --- | --- | --- | --- | --- | --- |
| Plex | No | Folder refresh | Path and size, music albums | Yes | Live streams and Tautulli import | Owner OAuth PIN |
| Silo | No | Folder refresh | Path presence (priority) | Yes | Live streams and ended-play history | Quick Connect |
| Jellyfin | No | Exact file `Modified` | Path and size | No | Live streams | Quick Connect |
| Emby | No | Exact item refresh or `Modified` | Path and size | No | Live streams (paused completion) | Username and password |
| Radarr and Sonarr | Movies and TV | Webhooks and 15m safety poll | Current files | Yes | No | No |
| Lidarr | Artists and releases | Webhooks only | Plex album confirmation | No | No | No |

## Try a release

Release archives and container images target Linux on AMD64 and embed the web UI. Run a new instance only on a private network until setup is complete, because anyone who can reach an empty instance can create the owner account.

### Linux archive

Download `curatebrr_0.2.2_linux_amd64.tar.gz` and `checksums.txt` from the [v0.2.2 release](https://github.com/curatebrr/curatebrr/releases/tag/v0.2.2) into an empty directory and verify the checksum before running:

```sh
sha256sum -c checksums.txt &&
  tar -xzf curatebrr_0.2.2_linux_amd64.tar.gz &&
  ./curatebrr --version &&
  ./curatebrr --config-dir "$PWD/config" serve
```

### Docker

If Docker reports `unauthorized`, sign in to `ghcr.io` with an account that can read the package or use the Linux archive.

```sh
volume=$(docker volume create) &&
  echo "$volume" &&
  docker run --rm -p 127.0.0.1:7477:7477 -v "$volume:/config" ghcr.io/curatebrr/curatebrr:v0.2.2
```

Docker stores configuration and SQLite data in `/config` and listens on `0.0.0.0:7477` inside the container. Persist `/config` across restarts.

### First sign-in

1. Open `http://127.0.0.1:7477/` and create the owner account with a password of at least 12 characters. Setup closes as soon as the owner exists.
2. Choose any combination of **Requests**, **Playback** and **Refreshes**, then continue. You can change selections later under **Connections → Manage groups**.
3. Check `http://127.0.0.1:7477/health` to confirm `{"status":"ok","version":"v0.2.2"}`.

## How it works

### Groups and outside sources

Each group works on its own. An arr alone handles requests, a media server alone tracks playback, and an arr paired with a media server runs targeted refreshes. Fresh installations start with **Refreshes** enabled and all outside metadata/artwork sources off. Review each connection's uses before saving, or pause a connection to halt new work without losing its settings.

See [docs/groups.md](docs/groups.md) for group rules and [docs/outside-sources.md](docs/outside-sources.md) for the seven optional metadata and artwork switches.

### Requests

- **Movies, TV and music.** Request movies (including TMDB collections) through Radarr, series or seasons (including All seasons and anime defaults) through Sonarr, and artists or releases through Lidarr with MusicBrainz search fallback.
- **Discovery.** **Discover** combines TMDB rows (when enabled) with upcoming Lidarr albums.
- **Request rules and tags.** In **Requests → Request rules**, order automatic rules or named choices by media type, language, anime flag, destination, profile, root folder and existing arr tags.
- **Household access.** In **Account**, create local requester accounts with independent movie and TV permissions and optional per-kind automatic approval. Requesters see only their own requests and confirmed **New downloads**; routing, owner notes, server details and viewing history stay owner-only.

### Targeted refreshes and mismatches

- **Webhooks and polling.** Configure Radarr, Sonarr and Lidarr webhooks to POST to `/webhooks/arr/{connectionId}` with per-connection basic auth set in **Connections**. Radarr and Sonarr also run a 15-minute safety poll for dropped webhooks; whole-title deletes and Lidarr refreshes require webhooks.
- **Quiet period and dispatch.** Each folder waits for a trailing quiet period (2 minutes by default) before dispatch. Plex and Silo receive folder refreshes; Jellyfin and Emby verify selected library coverage and receive file-level updates.
- **Confirmation and daily compare.** Hourly passes confirm video imports, upgrades, renames and removals (one pass, one retry, one more pass, then **Mismatches** and optional Discord alerts). Daily comparison checks Radarr and Sonarr against selected Plex and Silo video libraries outside the 02:00 to 05:00 local window. Lidarr imports confirm album completion against selected Plex music libraries.
- **Slow confirmations.** If a video lookup times out, curatebrr leaves the folder pending and checks whether the server still responds. Folders that need the same listing share one read per pass. Each folder keeps its own result.
- **Storage anchor.** Set `anchorPath` to a marker file on shared storage to hold refreshes automatically if that mount disappears. Held refreshes persist in SQLite and resume when the anchor and server recover.

### Playback and users

- **Live streams, History and Play stats.** Plex, Jellyfin and Emby record live streams on `watchPlexPollInterval` (10 seconds by default); Silo syncs ended plays on `watchPollInterval` (5 minutes by default). **Playing**, **History** and **Play stats** are owner-only and hide video plays under two minutes by default. Unreported fields stay `Unknown`, never zero.
- **Recently added.** Lists the 20 newest additions across selected Plex and Silo libraries.
- **Tautulli import.** Add a Tautulli connection to import older Plex history without duplicating plays. See [docs/tautulli-import.md](docs/tautulli-import.md).
- **People.** Link accounts in **Account** or group viewers in **Users** so **Play stats** counts each person once across media servers.

## Sign-in and connections

curatebrr uses local passwords (argon2id, 12-character minimum) with 30-day SQLite-backed sessions, plus a single rotatable owner `X-API-Key` in **Account** for integrations. All `/api` routes require the owner role except `/api/household`, which accepts only enabled requester browser sessions.

Manage all connections in **Connections** (saved in SQLite, never `config.toml`). Connection credentials are write-only and encrypted with AES-256-GCM using `curatebrr.db.key` (mode `0600`) beside the database.

- **Plex.** Connect through Plex's OAuth PIN flow. The owner can also link their Plex account in **Account** to sign in with Plex and group their Plex viewers.
- **Silo.** Use the Silo URL reachable from curatebrr (for example `http://silo:8080`), an admin Bearer key and `profileId` for native `/api/v2` calls. Owner Silo account pairing in **Account** covers selected viewers and forms a person without signing in.
- **Jellyfin and Emby.** Sign in with a server username and password inside **Connections** to create a dedicated device login (curatebrr never stores the password and signs the device out on replace or delete). Use a server administrator (or an Emby user with remote control) to record every profile in selected libraries; other logins record only their own playback. Use HTTPS or a protected network path.
- **Path mapping.** If an arr and media server see different paths, set **Path mapping from** (arr prefix) and **Path mapping to** (media server prefix) on the media server connection.
- **Optional profile sign-in.** Under **Connections → Sign-in settings**, give a saved Jellyfin, Emby or Silo connection a public label to let owners and enabled requesters link their profile in **Account** and sign in with it. Jellyfin and Silo use Quick Connect (Silo requires its Public URL and Jellyfin-compatible URL to be set in Silo admin settings; owner Silo sign-in requires a PIN if the account has multiple profiles). Emby verifies username and password. Silo Quick Connect profile links sign in only and form no person. Profile sign-in requires HTTPS unless **Allow unencrypted HTTP** is enabled for that connection.

### Backups and restores

Stop curatebrr before backing up the entire configuration directory, including `config.toml`, `curatebrr.db` and `curatebrr.db.key`. A missing key prevents startup when saved connections exist. Never open an upgraded database with an older binary.

Restoring a backup brings back older sessions, API keys and links. Start a restored copy in isolation, rotate affected API keys, disable revoked requester accounts, remove retired links and sign out old sessions before reconnecting it to your network.

## Configuration

On first run, `curatebrr serve` writes a commented `config.toml` to `$XDG_CONFIG_HOME/curatebrr` (or `~/.config/curatebrr`). Pass `--config-dir /path` to choose another directory. `curatebrr.db` and `curatebrr.db.key` live beside `config.toml`.

Official releases include curatebrr's TMDB and Fanart.tv project keys so discovery, title details and artist photos work without personal keys. Local source builds start without bundled keys. Setting an override to an empty string disables that provider.

| Key (`config.toml`) | Environment variable | Default | Purpose |
| --- | --- | --- | --- |
| `host` | `CURATEBRR__HOST` | `127.0.0.1` | Listen address (`0.0.0.0` in Docker) |
| `port` | `CURATEBRR__PORT` | `7477` | HTTP port (1 to 65535) |
| `baseUrl` | `CURATEBRR__BASE_URL` | `/` | Optional mount path (for example `/curatebrr/`) |
| `publicURL` | `CURATEBRR__PUBLIC_URL` | `""` | External `http(s)://host[:port]` origin behind a proxy (no path) |
| `secureCookie` | `CURATEBRR__SECURE_COOKIE` | `false` | Send session cookies only over HTTPS |
| `logPath` | `CURATEBRR__LOG_PATH` | `""` | Rotating log file (10 MB, 5 backups, 30 days); empty logs JSON to stdout |
| `logLevel` | `CURATEBRR__LOG_LEVEL` | `INFO` | `ERROR`, `WARN`, `INFO`, `DEBUG` or `TRACE` |
| `arrPollInterval` | `CURATEBRR__ARR_POLL_INTERVAL` | `15m` | Radarr and Sonarr safety poll interval |
| `watchPollInterval` | `CURATEBRR__WATCH_POLL_INTERVAL` | `5m` | Silo playback history and play-library sync interval |
| `watchPlexPollInterval` | `CURATEBRR__WATCH_PLEX_POLL_INTERVAL` | `10s` | Live stream polling interval for Plex, Jellyfin and Emby |
| `refreshQuietPeriod` | `CURATEBRR__REFRESH_QUIET_PERIOD` | `2m` | Trailing inactivity wait before folder refresh |
| `passInterval` | `CURATEBRR__PASS_INTERVAL` | `1h` | Confirmation pass cadence |
| `compareTime` | `CURATEBRR__COMPARE_TIME` | `06:00` | Daily library compare time (`HH:MM`, outside `02:00` to `04:59`) |
| `timeZone` | `CURATEBRR__TIME_ZONE` | `Local` | IANA time zone or `Local` for schedules and daily boundaries |
| `anchorPath` | `CURATEBRR__ANCHOR_PATH` | `""` | Optional absolute path to a storage anchor file |
| `tmdbAPIKey` | `CURATEBRR__TMDB_API_KEY` | Bundled in releases | Override or disable (`""`) TMDB API access |
| `fanartAPIKey` | `CURATEBRR__FANART_API_KEY` | Bundled in releases | Override or disable (`""`) Fanart.tv artist photos |

### Serving behind a reverse proxy or subpath

To serve curatebrr at `https://box.example/curatebrr/`, set `baseUrl = "/curatebrr/"`, `publicURL = "https://box.example"` and `secureCookie = true`, then restart. Prepend the configured path to every route, including `/health`, `/api/events` and `/webhooks/arr/{connectionId}`. Use `curatebrr --config-dir <dir> healthcheck` (also used by Docker) to check health at the configured path.

```nginx
location = /curatebrr {
    return 301 /curatebrr/$is_args$args;
}
location /curatebrr/ {
    proxy_pass http://127.0.0.1:7477;
    proxy_http_version 1.1;
    proxy_set_header Host $host;
    proxy_set_header X-Forwarded-Host $http_host;
    proxy_set_header X-Forwarded-Proto $scheme;
}
```

Keep the `/curatebrr/` prefix when proxying and allow the app's `X-Accel-Buffering: no` header on `/api/events`. If nginx enforces its own Basic authentication (such as Swizzin), clear the `Authorization` header before proxying browser traffic and point same-host arr webhooks at curatebrr's loopback address so they keep their own webhook Basic auth.

## Development

**Stack.** Single Go binary (chi, zerolog, viper, cobra, scs, pure-Go SQLite via `modernc.org/sqlite`) serving the REST API documented in [docs/openapi.yaml](docs/openapi.yaml) and an embedded React, Vite, TypeScript, Tailwind CSS, shadcn/ui and TanStack Router/Query frontend.

**Prerequisites.** Go 1.27.3+, Node.js 24, pnpm 11.1.2, and golangci-lint v2.15.0 (for `make lint`). All Go builds and tests run with `CGO_ENABLED=0`.

```sh
make build   # install locked web deps, build web/dist, and build bin/curatebrr
make dev     # run Go backend + Vite hot reload (proxies /api, /auth, /health)
make test    # run Go and Vitest suites
make lint    # run Go + Biome base and diff-tier checks and TypeScript typecheck
make hooks   # enable committed .githooks pre-commit and pre-push checks
```

Build the frontend before running `CGO_ENABLED=0 go test ./...` directly. To build the container image locally:

```sh
docker build -t curatebrr:dev .
```

### Releases

CI (`.github/workflows/ci.yml`) runs Go and frontend lint, tests, typecheck and snapshot image proof on pushes and pull requests. Open every PR against `develop`.

To cut a release, fast-forward `main` to a tested `develop` commit, wait for CI on `main` to pass, and push an annotated `v*` tag (`git tag -a vX.Y.Z <commit> -m "curatebrr vX.Y.Z" && git push origin refs/tags/vX.Y.Z`). `.github/workflows/release.yml` builds and publishes the Linux AMD64 archive, checksums and `ghcr.io/curatebrr/curatebrr:<tag>` image (plus `:latest` for stable tags) and verifies `/health` on the pulled image.

## Report a problem

For a suspected security problem, follow [SECURITY.md](SECURITY.md).

For other problems, open a [GitHub issue](https://github.com/curatebrr/curatebrr/issues) with the version or commit, setup, reproduction steps, expected result and actual result. Omit credentials, private addresses, logs and viewing histories.

## License

[GPL-2.0-or-later](LICENSE).
