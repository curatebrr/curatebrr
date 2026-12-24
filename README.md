# curatebrr

> [!WARNING]
> **curatebrr is alpha software. Do not rely on it for daily use.**
> Requests can change your library. [Try it in isolation](#try-a-release) with test accounts and disposable media before connecting any services you depend on.

curatebrr is a self-hosted web app for managing requests, checking files and tracking playback across Plex, Silo, Jellyfin and Emby. You play media through your usual client.

For example, Radarr might upgrade a movie while Plex still points to the old file. curatebrr asks Plex to refresh the affected folder, then checks through the Plex API that the new file is there. If the mismatch persists, the owner can investigate in **Mismatches** or follow a link from a [Discord notification](#discord-notifications). This works even on remote storage because curatebrr never walks the media files or forces a full library scan.

The owner can request movies through Radarr, series or seasons through Sonarr, and artists or releases through Lidarr. Household members can browse and request the movies and TV their account allows, then follow their own requests from approval to confirmed availability. Only the owner can manage routing and approvals, retry failed requests or see viewing history.

The goal is to bring the separate views in Seerr, Autoscan, Tautulli and Kometa together for each title, from who requested it to who watched it. **Curated playlists and collections** are planned. You subscribe to a list from a site such as Trakt or MDBList (which also carries Metacritic scores), request what is missing, and each new arrival goes into its place in the playlist or collection as soon as the media server has it. Silo has no playlists yet, so on Silo this means collections. A universe such as the MCU is the typical case, kept in release or chronological order.

The full product brief, with open questions and deferred ideas, is in [docs/ideas/curatebrr.md](docs/ideas/curatebrr.md).

## Choose what to run

After creating the owner, choose any combination of **Requests**, **Playback** and **Refreshes**. An Arr alone can handle requests. A media server alone can show live playback and record plays. For targeted refreshes, connect an Arr and a media server. No outside service is required. Review what each connection will do before saving it.

Open **Connections → Manage groups** to change [groups and optional features](docs/groups.md). Fresh installations start with Refreshes selected and all outside sources off. Existing installations keep their uses and provider choices. Pause a connection to stop new work without losing its settings.

## Status

[v0.2.0](https://github.com/curatebrr/curatebrr/releases/tag/v0.2.0) adds independent groups and controls for outside sources. It supports [Jellyfin](#jellyfin-setup) and [Emby](#emby-setup) connections, library selection, health checks, [file refreshes](#jellyfin-and-emby-file-refreshes) and [observed playback](#jellyfin-and-emby-playback). Selected libraries on these servers can confirm video requests. Owners and enabled requesters can also [link Jellyfin, Emby and Silo profiles and sign in](#jellyfin-emby-and-silo-profile-sign-in). Library comparison remains limited to Silo and Plex.

Plex and Silo support watch history, current playback and play stats. Link accounts to group viewers across servers and count each person once.

## Targeted refreshes

curatebrr keeps Silo and Plex in agreement with Radarr and Sonarr and takes over Autoscan's refresh triggers, including Lidarr.

- Imports, upgrades, renames and removals trigger targeted refreshes of the containing folders. Removals include file deletes and title deletes. A rename refreshes both the old and new folders, once if they are the same. If Silo returns 400 for a vanished old folder after a rename, refresh the new location.
- Each Silo or Plex connection selects its libraries at connect time. Only those libraries are refreshed or compared.
- Each folder waits for a trailing quiet period of 2 minutes with no new event, configurable in config.toml. Refreshes are fire and forget. Hourly passes check confirmation: one pass, one retry, one more pass, then a mismatch and Discord notification.
- Adding a Radarr or Sonarr connection imports its current library state without reading history or sending refreshes. Lidarr sends targeted refreshes from webhooks; its history, backfill and mismatch support are deferred.
- After a Lidarr import's Plex refresh is accepted, curatebrr waits one quiet period, then reads that one album in the selected Plex music library covering the refreshed folder: one filtered album query and one track read per attempt. Queries alternate between the Lidarr title and the exact artist credit, so an MBID-matching album can confirm even when Plex uses a different title. Matching editions rotate by ratingKey across attempts. Each imported album gets its own check even when several share a folder. Server checks owed together share one Lidarr album read for the expected track total. The first read that finds the album complete records an album confirmation with its time. An album missing, partial or unresolved is read again on the next two passes, then once after each next 05:00 daily boundary in the configured time zone until complete or invalidated by a newer import, Lidarr album or artist deletion, or changed connection. Readable but unresolved answers, including pagination beyond two Plex requests, count toward those first three attempts. An unreachable server, transport failure or 5xx response retries at the hourly pass interval until a readable answer, including during the daily cadence, without consuming a readable attempt. Query alternation and edition rotation advance one step per readable answer. Every two consecutive unavailable answers try one step further without keeping it, and a readable answer resets that streak, so readable answers alternate routes whatever the outage pattern. A gate miss that sends no Plex request changes neither progress nor the streak. Accepted Lidarr deletes retire owed reads and keep existing album confirmations. This workflow does not store Plex ratingKeys; the recorder keeps them in open streams and Plex play native IDs.

curatebrr never walks media files or forces a full library scan. See [GLOSSARY.md](GLOSSARY.md) for the agreement terms.

## Stack

curatebrr follows the conventions of [autobrr/qui](https://github.com/autobrr/qui) and [autobrr/autobrr](https://github.com/autobrr/autobrr).

- A single Go binary that serves a REST API under `/api` and an embedded web UI.
- Go: chi, zerolog, viper with a TOML config file, cobra, scs sessions, and SQLite through `modernc.org/sqlite`.
- Web: React, Vite, TypeScript, Tailwind CSS, shadcn/ui and TanStack Router and Query, built with pnpm.

See [AGENTS.md](AGENTS.md) for the autobrr/qui conventions and current exceptions.

## Sign-in and connections

Sign-in to curatebrr uses a local password hashed with argon2id and scs sessions, with an API key for integrations. The owner can link their own Plex account and Silo profiles from Account by signing in to each, then sign in with Plex too. That Silo account link covers viewers and does not sign in. Signing in with Silo uses a separate Silo profile link, described under [Jellyfin, Emby and Silo profile sign-in](#jellyfin-emby-and-silo-profile-sign-in). The Plex OAuth PIN flow also connects Plex and obtains its owner token. Authentik OIDC is deferred.

Linking and signing in with Plex use plex.tv's PIN; Silo uses its device pairing, approved in Silo by the user's own sign-in, never their Silo password. Each attempt lives in the browser session that started it and ends when plex.tv or Silo says it expires, including a deadline Silo moves; starting one replaces that session's earlier attempt and withdraws a Silo pairing request, as best effort. curatebrr asks plex.tv or Silo at most once per their poll interval. Plex sign-in starts share a budget of 10 a minute across every session. Jellyfin and Emby share a separate budget of 10 new profile attempts a minute. For all providers, linking needs a signed-in browser and never an API key. On approval curatebrr identifies the account and revokes the token the approval issued at once: it signs the Plex token out at plex.tv, as the one device curatebrr is on each Plex account, and logs out the Silo login session, retrying briefly and logging a cleanup that fails. Links store the account and installation identifiers, display names and covered viewers. A Plex link covers the account on every server it can use when it is linked, as local account 1 on servers it owns; relink after a new server is shared with it. A Silo link covers the profiles the user picks. Only a linked account signs in, and signing in renews the session token; any other account is refused and creates no user. Unlinking is on Account too. The linked accounts form the user's person, so Play stats and History count them once, and a covered viewer joins that person when its first play is recorded. Linking never changes a stored play. Users lists the people formed this way.

Open the web UI to create the owner account on first run. Setup closes as soon as the first user exists. There is no API for removing or demoting the owner. Sign in with that username and password on subsequent visits. Every sign-in, by password, Plex or a Jellyfin, Emby or Silo profile, keeps the browser signed in for 30 days from that sign-in, with no option to choose. Activity does not extend it. Sessions persist in SQLite across restarts; signing out invalidates the session at once. A session that a signed-out browser starts only to hold a sign-in in progress lasts at most one day, and the sign-in itself still ends when its provider says. Cookies are HttpOnly and SameSite=Lax. Set `secureCookie = true`, or `CURATEBRR__SECURE_COOKIE=true`, when serving behind HTTPS so browsers send session cookies only over HTTPS.

Setup requires at least 12 characters in the password. Setup hashing and sign-in verification share a limit of two concurrent password operations; excess requests receive HTTP 429 immediately.

Behind a reverse proxy, set `publicURL = "https://curatebrr.example"` or `CURATEBRR__PUBLIC_URL=https://curatebrr.example` to validate browser origins against that URL, independently of `secureCookie`. Use an absolute HTTP or HTTPS origin without a path, query, fragment or credentials. When empty, origin checks use the incoming request host and the existing HTTPS/cookie setting.

The account screen generates or rotates an integration API key. Copy it from the result dialog before closing it. The key never appears on screen; a text-file download is available if the clipboard fails. Only its SHA-256 hash is stored, and generating another immediately invalidates the previous key. Send it in the `X-API-Key` header. All `/api` requests check the current role. The owner can sign in by password, linked Plex account or linked Jellyfin or Emby profile. Owner routes include connections, tags, request rules, approvals and live events. A supplied key takes precedence over the session. The separate `/api/household` routes accept only an enabled requester’s local session and refuse API keys. A valid session with the wrong role returns 403. Missing or expired sessions return 401. Setup, status, sign-in and the private browser-only profile routes live under `/auth`; `/health` remains public. Arr webhooks use separate per-connection basic auth. Password and key responses are never cached, and the cleartext key disappears on navigation or reload.

The connections registry lives in the database and is set through the authenticated `/api/connections` API. The web UI includes a Connections screen. config.toml holds server settings only.

Create a connection with `POST /api/connections`, list with `GET /api/connections`, and read, replace or delete one at `/api/connections/{id}` with GET, PUT or DELETE. Kinds are `plex`, `silo`, `jellyfin`, `emby`, `radarr`, `sonarr`, `lidarr`, `discord` and `tautulli`. Credentials are write-only. PUT replaces metadata; omitting `credential` retains the saved secret (for Jellyfin and Emby the kind and complete URL must stay identical), while supplying it replaces the secret. URL user information, query strings and fragments are also write-only, so resupply the complete URL on PUT to retain those components. Discord's credential is its complete webhook URL; no webhook message is sent by a connection test.

For media servers, `POST /api/connections/libraries` lists libraries using the supplied connection details before saving. Creating or updating a media server also reads its libraries from the API. Supply `selectedLibraries` as library IDs from that list. Selecting none is valid and makes the media server ineligible for all refreshes. Library root paths come from the media server, never from a caller. Path matching uses whole directory names after applying the connection's path mapping. New Plex and Silo connections use paths as reported. If the arr and media server see different paths, set **Path mapping from** to the arr prefix and **Path mapping to** to the server prefix. For example, map `/downloads/movies` to `/library/movies`. To remove a saved mapping, clear both fields and save. On PUT, omitting `pathMapping` keeps the current mapping if the kind and full URL match exactly. When changing either, include the mapping to keep it. Send `"pathMapping": {}` to clear it.

Use the Silo URL reachable from curatebrr. For example, if both containers share a Docker network and Silo listens on port 8080 under the service name `silo`, use `http://silo:8080`. Set `profileId` to the Silo admin profile for native `/api/v2` requests that need a profile. Library listing uses the admin Bearer key without `X-Profile-Id`; scan, catalog and system-info requests retain the configured profile header. Silo requests that get a non-2xx HTTP response report the method, endpoint path, HTTP status and sanitized problem detail, including the configured profile ID when Silo rejects that profile. Transport failures and malformed 2xx bodies use their own messages, which may omit the method, endpoint or status. Connection errors show the same text in the UI and the failed Connection activity log without credentials or query strings.

`POST /api/connections/{id}/test` checks connectivity. Its JSON body can include `titleId` and `path` to resolve a known Silo title and check the mapped path. The test reads the media server API only. It never walks files or requests a refresh. Silo reads use `internal/silo`; Plex reads use `internal/plex`.

To connect Plex through its PIN flow, first sign in to curatebrr, then `POST /api/connections/plex/pins`. Open the returned `authUrl` and authorize curatebrr with the Plex owner's account. Send the returned `id`, `code` and `clientId` as `plexPin` alongside the Plex URL to `POST /api/connections/libraries`. An unclaimed PIN returns 202 with `{"pending":true}`; a PIN that expires before the backend retrieves its token returns 410. After authorization, the endpoint returns the libraries and keeps the owner token in server memory for that PIN and server origin. Choose `selectedLibraries` and send the same `plexPin` with the connection details to `POST /api/connections`. Save reuses the token even if Plex has since expired the PIN, encrypts it through the existing connections store, and clears the temporary authorization. Validation failures retain it for another attempt. Only one claimed token is retained; starting a new Plex sign-in discards the previous temporary authorization. Restarting curatebrr before saving requires fresh Plex authorization. The owner token is never returned to the browser. A fresh `plexPin` can also replace the token on PUT. Omitting both `plexPin` and `credential` keeps the saved credential and the existing changed-origin restriction.

Connecting Plex this way never creates or signs in to a curatebrr account. Plex owns the PIN's lifetime. The backend adds no local expiry, polling schedule or retries. Tests use documented-shape plex.tv fixtures, not recordings. Verification against a sanitized live response is still pending.

The Plex client sends one fire-and-forget folder refresh to the selected library with the most specific matching root. It refuses every known library root, including unselected nested roots, before HTTP. `Files` reads music metadata from selected libraries, matches paths first, and falls back to a MusicBrainz external identifier on a track, album or artist. It follows Plex's pagination without a client-defined page size. RatingKeys are resolved anew within each read and never stored as identity. These calls read the Plex API; they never walk media files or start a library scan. As with Silo, the constructor requires an explicit request timeout; the application supplies 15 seconds per request.

The Silo client provides `Refresh` for a mapped containing folder and `Files` for a native title ID. Refresh refuses every known library root before sending a request, requires a folder covered by a selected library, and sends one fire-and-forget `/api/v2/scan` request. Files returns each version's path and size through catalog reads; series reads enumerate seasons and episode details. Typed errors distinguish an unreachable media server, missing capability, missing title, missing path, authorization failure and invalid responses. The dispatcher schedules targeted refreshes and refreshes the new folder if a rename's old folder is gone.

The read-only Silo `Probe` records `server_version` and reads path/size data when a saved sample title is available. There is no known capability endpoint, so probes never send a scan or call a guessed capability URL. An accepted real refresh, including a path-not-found response, proves scan support. A successful `health.Files` read remembers a sample for later probes and confirmation callers. Missing or empty samples leave file visibility unproven. Builds are recorded without pinning. Clients use the application's explicit 15-second request timeout.

Silo compares, dispatch refreshes and confirmation reads retry HTTP 429 responses after `Retry-After`, accepting seconds or an HTTP date. With a missing, invalid, zero or past header, waits grow from 1 second to 2, 4 and so on. Every wait is capped at 60 seconds. Caller cancellation interrupts the wait. Waiting does not consume the per-request timeout. Connection tests, library discovery, save probes and health probes return 429 immediately. Other HTTP errors keep their existing policy. Compare requests, including catalog pages and retries, start at least 60ms apart. This fixed interval allows about 16.7 requests/second, below Silo build `aa8b53eb`'s standard API-key limits of 20/second, 1,200/minute and burst 20. See [Silo's seeded defaults, config.go:80-82](https://github.com/Silo-Server/silo-server/blob/aa8b53eb45c834330d36519d957757b6b64319b8/internal/ratelimit/config.go#L80-L82). Other consumers of the same key or IP can still cause 429s, which the client retries.

Silo's `auth_class=anonymous` on a catalog 429 does not indicate that curatebrr omitted Authorization. At that build, Silo [authenticates before limiting, gates.go:96-106](https://github.com/Silo-Server/silo-server/blob/aa8b53eb45c834330d36519d957757b6b64319b8/internal/apiv2/gates.go#L96-L106), but its [middleware order, router.go:509](https://github.com/Silo-Server/silo-server/blob/aa8b53eb45c834330d36519d957757b6b64319b8/internal/apiv2/router.go#L509) records credential class only after the gates succeed. A 429 skips [identity observation, observe.go:346-366](https://github.com/Silo-Server/silo-server/blob/aa8b53eb45c834330d36519d957757b6b64319b8/internal/apiv2/observe.go#L346-L366), leaving the log's initial anonymous class. curatebrr sets Bearer authentication and the profile header afresh on every attempt.

## Try a release

The v0.2.0 archive and container image target Linux on AMD64 and include the web UI. Use a private test machine where only you can reach port 7477. Anyone who can reach a new instance can create the owner account.

### Linux archive

Download `curatebrr_0.2.0_linux_amd64.tar.gz` and `checksums.txt` from the [v0.2.0 release](https://github.com/curatebrr/curatebrr/releases/tag/v0.2.0) into an empty directory. From that directory, run these commands in Bash. Stop if the checksum fails.

```sh
sha256sum -c checksums.txt &&
  tar -xzf curatebrr_0.2.0_linux_amd64.tar.gz &&
  ./curatebrr --version &&
  ./curatebrr --config-dir "$PWD/config" serve
```

### Docker

The image has its own access settings. If Docker reports `unauthorized`, sign in to `ghcr.io` with an account that can read the package or use the [Linux archive](#linux-archive).

These commands create a fresh volume for the test. Save the volume name to reuse the configuration and database after the container stops.

```sh
volume=$(docker volume create) &&
  echo "$volume" &&
  docker run --rm -p 127.0.0.1:7477:7477 -v "$volume:/config" ghcr.io/curatebrr/curatebrr:v0.2.0
```

### First sign-in

Open [curatebrr](http://127.0.0.1:7477/) and create the owner account with a password of at least 12 characters. Check that [health](http://127.0.0.1:7477/health) reports `ok` and `v0.2.0`. Connect only disposable test libraries. [Back up your instance](#restore-a-backup) before upgrading.

## Build a developer snapshot

Use a private workstation with Bash, GNU Make, Go 1.27.3 or newer, Node.js 24 and pnpm 11.1.2. The first build downloads public Go modules and npm packages. You can run the app without Git, a GitHub login, a container image or access to a media library.

From the root of the extracted source or Git checkout, run the following commands.

```sh
make build
make test
```

The startup log reports the revision as `commit`. A plain `make build` uses the checkout's short commit ID or `unknown` outside Git. The same binary serves both layouts below.

### Start at the site root

**Keep first setup private.** Anyone who can reach an empty instance can claim it. Use an isolated machine or network namespace where only you can reach the port. Loopback alone leaves it open to other users and processes on a shared host.

```sh
umask 077
data=$(mktemp -d "$HOME/curatebrr-test.XXXXXXXX")
echo "$data"
./bin/curatebrr --config-dir "$data" serve
```

Save the absolute directory path. Open `http://127.0.0.1:7477/` and create the owner with a password of at least 12 characters. Choose the groups you want and click **Continue**. In another terminal, check that `curl -fsS http://127.0.0.1:7477/health` returns JSON with `"status":"ok"`. Sign out and stop the server with Ctrl+C. Restart with the same directory and sign in. If you see setup again, stop and check the directory.

The generated `config.toml` uses `baseUrl = "/"` and `anchorPath = ""`. Leave both path mapping fields blank to use paths as reported. An optional anchor holds refreshes when its file is unavailable. Review existing settings before upgrades. Saved mappings and explicit anchor paths still apply, and environment variables override the file.

### Test household requests

Use disposable local accounts in separate browser profiles. Connect only test instances of Radarr, Sonarr and Plex with a small test library. Approval can add a title, change monitoring and start a search. Keep real download clients disconnected.

1. As owner, enable Requests, Household access and Availability. Select Requests on the test connections. Set a quality profile and folder on each test destination. With several connections of the same kind, choose a household default for lookups. An automatic rule can send a title elsewhere, including anime to a different Sonarr. Check the destination and tags when reviewing each request.
2. In **Account**, use **Add requester** to create one requester with movies enabled and another with TV enabled. Enable both accounts and leave automatic approval off. Each requester signs in with a separate local password. Use at least 12 characters.
3. Requesters start on **Discover** when enabled with the TMDB API, otherwise **Search**. Use **Search** to ask for a movie in the first profile and a season in the second. Each requester should see only their own pending request. Search uses the connected arrs. Official builds include TMDB access for trending titles.
4. As owner, open **Requests**, check the pending count and review the reason, destination and any overrides. Decline one request and approve the other. Pending and declined requests leave the test servers unchanged. If the destination changes, review it again before confirming.
5. Check both requester profiles. One shows **Declined**, the other **Approved**. After the selected Plex library confirms the matching test file, the approved request shows **Available** in **My requests** and appears in that requester's **New downloads** on Discover. A play by another viewer should leave both profiles unchanged. Owner notes, server details and viewing history stay private.
6. Only the owner can retry or recover a request. Check **Requests** for interruptions. Restore the original profile, folder and movie availability settings if a sent add needs them. If a reply was lost, wait for confirmation before taking action. A search without file or download evidence may stay unresolved.
7. To try automatic approval, turn it on for one requester and one kind. It applies to new requests only. It grants no permission by itself. If routing changes, an overlapping request from the same person still needs your review when the earlier request is pending, declined or interrupted. Turn it off again and disable the test accounts to end their sessions.

If an upstream reply is lost, check the test server before trying again. curatebrr waits for evidence instead of repeating an uncertain write. An add already sent may require restoring the original profile, folder or movie availability setting. The server can still change after the final check.

### Upgrade a saved catalog

Before upgrading, stop curatebrr and [back up the private directory](#restore-a-backup). Migration 0055 indexes the movie and series IDs already saved for Plex and Silo. The first start takes longer and needs extra disk space for the index and a temporary database journal. Both costs grow with the number of files and IDs. No server scan is needed.

If startup is interrupted, restart with the new binary. To roll back before accepting new activity, restore the backup with its matching binary. Never open the upgraded database with an older version.

### Restore a backup

Stop the process before copying the whole private directory, including keys and SQLite files. Keep that backup and its matching binary outside the source tree.

**A restore brings back old access.** The restored copy lacks later changes and can accept a retired API key, a still-valid session you signed out of, or an account link you removed.

1. Stop the instance and keep its current directory intact. Restore the backup into a fresh private directory. Isolate it from other users and services before starting the matching binary, including any proxy and outbound integrations.
2. Verify health and owner sign-in privately. Review all access changes since the backup. Disable restored requester accounts that should no longer have access and check automatic approval settings. In **Account**, rotate affected API keys and remove any restored links that should no longer work. Update authorized integrations with the new keys.
3. Key rotation leaves sessions and links intact. Sign out restored sessions you control. Keep the instance isolated until any other unwanted sessions have expired or been invalidated.
4. Verify intended access works and retired keys, sessions and links no longer grant access before reconnecting the instance. If you cannot verify this, keep the restore offline.

### Jellyfin setup

After upgrading, reload open curatebrr tabs before adding Jellyfin. Older clients cannot read a connection list that includes Jellyfin, even for other providers. If you roll back, [restore the matching backup](#restore-a-backup) from before the upgrade along with the older binary.

Verified on Jellyfin 12.4.0. In **Connections**, save the libraries visible to a restricted user. Saving and **Test** check the server's version and reachability. The badge shows the last result. Playback polling is separate from health checks. After three consecutive reachability failures the monitor checks for recovery. Configured Discord destinations receive the usual outage and recovery notices. The optional storage anchor gates refreshes independently of the connection test. Jellyfin collection paths point into its configuration and stay hidden.

curatebrr accepts up to 2 MiB (2,097,152 bytes) after decompression for each Jellyfin server info, library list or single item response. Larger responses fail the read. If the library list exceeds the limit, give the restricted user access to fewer libraries.

Use a dedicated non-admin Jellyfin user with access only to the libraries you want. The following Python 3 example creates a separate device session without reading your browser session. Run it on a trusted computer with a private clipboard. Disable clipboard history, sync and remote clipboard sharing first. On macOS use `pbcopy` as shown. On Wayland replace `pbcopy` with `wl-copy`. Save the example as `jellyfin-token.py` and run `python3 jellyfin-token.py`. Keep the same unique device name for this connection.

```python
import getpass, http.client, json, subprocess, sys, urllib.parse, warnings

warnings.simplefilter("error", getpass.GetPassWarning)

if not sys.stdin.isatty():
    sys.exit("Use an interactive terminal.")
url = urllib.parse.urlsplit(input("Jellyfin URL: ").strip())
if not url.hostname or url.username is not None or url.query or url.fragment:
    sys.exit("Use the server URL including its base path, without credentials or parameters.")
if url.scheme == "https":
    client = http.client.HTTPSConnection(url.hostname, url.port)
elif url.scheme == "http" and url.hostname in ("localhost", "127.0.0.1", "::1"):
    client = http.client.HTTPConnection(url.hostname, url.port)
else:
    sys.exit("Use HTTPS or a private loopback tunnel.")
device = input("Unique device name for this connection (letters and digits): ")
if not device.isascii() or not device.isalnum():
    sys.exit("Use letters and digits only.")
auth = f'MediaBrowser Client="curatebrr", Device="curatebrr", DeviceId="curatebrr-{device}", Version="1"'
revoke = input("Revoke only? [y/N] ").lower() == "y"
data = {"Username": input("Restricted Jellyfin user: "), "Pw": getpass.getpass()}
client.request("POST", url.path.rstrip("/") + "/Users/AuthenticateByName",
               json.dumps(data), {"Content-Type": "application/json", "Authorization": auth})
response = client.getresponse()
if response.status != 200:
    sys.exit(f"Jellyfin refused the request (HTTP {response.status}).")
session = json.load(response)
if revoke or session["User"]["Policy"]["IsAdministrator"]:
    client.request("POST", url.path.rstrip("/") + "/Sessions/Logout", b"",
                   {"Authorization": auth + ', Token="' + session["AccessToken"] + '"'})
    if client.getresponse().status != 204:
        sys.exit("Check the device in Jellyfin. Logout failed.")
    if revoke:
        sys.exit(0)
    sys.exit("Use a restricted account.")
subprocess.run(["pbcopy"], input=session["AccessToken"].encode(), check=True)
```

Answer `N` at **Revoke only** to create a token. Choose **Add connection → Jellyfin**. Enter the URL reachable from curatebrr, including any base path. **Use HTTPS or a protected network path.** curatebrr sends the token to this URL on every Jellyfin request. Plain HTTP exposes it to anyone who can observe that traffic. Paste once into **Jellyfin access token**. Clear the clipboard immediately with `pbcopy </dev/null` or `wl-copy --clear`. Choose **Next: select libraries**, select libraries, save and choose **Test**. The token is encrypted with the other connection credentials. The password never goes to curatebrr.

To replace the token, rerun the example with the same Jellyfin user and device name. On 12.4.0 this immediately revokes the previous device session. **Test** now reports denied access until you paste the new token in **Edit**, clear the clipboard, save and test again. If you used a different device name, removing or editing a connection cannot revoke that old session. Run the example against the original server with the original user and device name and answer `y` at **Revoke only**. This replaces that session and immediately logs out its replacement. Use the same procedure when retiring a connection.

### Emby setup

Verified on Emby 4.10.3.0. Reload open curatebrr tabs after upgrading. Older clients cannot read a connection list containing Emby. For rollback, [restore the matching backup](#restore-a-backup) with the older binary.

In Emby, create a dedicated local user without administrator rights. Turn off access to all libraries and grant only the individual libraries you want. Keep the password out of curatebrr. A server API key or a personal session is unsuitable.

Save this as `emby-token.py` on a trusted computer. Disable clipboard history, sync and remote sharing first. The example uses macOS `pbcopy`. On Wayland substitute `wl-copy`. Run `python3 emby-token.py` in a private terminal. Use HTTPS or a private loopback tunnel to the intended Emby server. Include any proxy prefix and the API path, for example `https://media.example.org/emby`. Choose a unique device name and keep it with the user name for revocation.

```python
import getpass, http.client, json, subprocess, sys, urllib.parse, warnings

warnings.simplefilter("error", getpass.GetPassWarning)
if not sys.stdin.isatty():
    sys.exit("Use an interactive terminal.")
url = urllib.parse.urlsplit(input("Emby API URL including /emby: ").strip())
if not url.hostname or url.username is not None or url.query or url.fragment:
    sys.exit("Omit credentials, queries and fragments.")
if url.scheme == "https":
    client = http.client.HTTPSConnection(url.hostname, url.port)
elif url.scheme == "http" and url.hostname in ("localhost", "127.0.0.1", "::1"):
    client = http.client.HTTPConnection(url.hostname, url.port)
else:
    sys.exit("Use HTTPS or a private loopback tunnel.")
device = input("Device name (letters and digits): ")
if not device.isascii() or not device.isalnum():
    sys.exit("Use letters and digits only.")
auth = f'MediaBrowser Client="curatebrr", Device="curatebrr", DeviceId="curatebrr-{device}", Version="1"'
revoke = input("Revoke only? [y/N] ").lower() == "y"
data = {"Username": input("Restricted Emby user: "), "Pw": getpass.getpass()}
base = url.path.rstrip("/")
headers = {"Content-Type": "application/json", "X-Emby-Authorization": auth}
client.request("POST", base + "/Users/AuthenticateByName", json.dumps(data), headers)
response = client.getresponse()
if response.status != 200:
    sys.exit(f"Emby refused the request (HTTP {response.status}).")
session = json.load(response)
user, token = session["User"], session["AccessToken"]
policy = user["Policy"]
if revoke or policy.get("IsAdministrator") is not False or policy.get("EnableAllFolders") is not False:
    headers["X-Emby-Token"] = token
    client.request("POST", base + "/Sessions/Logout", b"", headers)
    if client.getresponse().status != 204:
        sys.exit("Logout failed. Check the device in Emby.")
    if revoke:
        sys.exit(0)
    sys.exit("Use a non-admin account with limited library access.")
subprocess.run(["pbcopy"], input=(user["Id"] + ":" + token).encode(), check=True)
```

1. Answer `N` at **Revoke only**. In **Connections**, choose **Add connection**, then **Emby**. Enter a name and the Emby API URL reachable from curatebrr, including `/emby`. Use HTTPS or a protected network. Plain HTTP exposes the token on every request.
2. Paste once into **Emby connection credential**. This combines the profile ID and access token. Clear the clipboard immediately with `pbcopy </dev/null` or `wl-copy --clear`. Choose **Next: select libraries**, select the libraries, then **Save connection** and **Test**. curatebrr encrypts the credential with the other connection secrets.
3. To replace the credential, use a **new device name**. Emby can reuse the token for the same device. Paste the new value in **Edit**, clear the clipboard, save and test. Then revoke the old device.
4. To revoke, rerun the script with the original server, user and device name and answer `y` at **Revoke only**. This signs out that device. Editing or removing a connection leaves its Emby session active. When retiring a connection, revoke first, check that **Test** reports denied access, then choose **Remove**.

The badge shows the last health check. Saving and **Test** check the server version and restricted profile. Playback polling is separate from health checks. The monitor checks for recovery after three consecutive reachability failures. The optional storage anchor gates refreshes independently of the connection test.

### Jellyfin and Emby file refreshes

Selecting libraries enables targeted Radarr and Sonarr updates, including on existing connections. Leave the selection empty for health checks alone. If the servers see different paths, set **Path mapping from** to the arr prefix and **Path mapping to** to the media server prefix.

After the quiet period, curatebrr checks each changed file in the selected libraries. It pages through direct library children, then follows matching folders through the server API. Large libraries with many top-level entries can require many requests per dispatch and confirmation pass. For a new title, curatebrr reads the physical folder identified by a listed child and checks that it contains the children reporting that parent. A Movies view can list files inside individual title folders while the parent points to the library root. This also allows a file directly under a verified root. Empty collections and unseen mounts can lack this evidence. An incomplete or denied lookup cannot establish a miss.

- Restricted Jellyfin receives the exact mapped path as `Modified` for known and new files. Refresh by item ID required elevated access on 12.4.0.
- Emby receives a nonrecursive `FullRefresh` for an exact indexed item with metadata and image replacement and trickplay regeneration off. Only a verified miss gets a `Modified` notice.
- Neither adapter requests a folder or library scan. The server can process siblings after a file notification. Check **Connections** for refresh failures. Permission errors never trigger another method.

The restricted labs used home videos with local NFO metadata and PNG posters. Both servers retained existing fields and poster bytes and filled a missing field. Movie layouts were tested with simulated API responses. Jellyfin did not pick up every new field. Other library types and metadata providers can behave differently. Emby still reported a removed file after an accepted item refresh. Confirmation therefore checks the current arr import against fresh server data in a separate pass. A stale deletion stays unconfirmed while the item is still visible.

These adapters use built-in APIs only. Library comparison and history import remain unavailable.

### Jellyfin and Emby playback

**Coverage is limited to the restricted profile used for each connection.** If you connect a dedicated service user that never watches anything, its history can stay empty. Selecting libraries does not reveal other profiles. No plugin, administrator access or additional token is needed. Each background poll sends the saved restricted token to the configured server. Use HTTPS to protect it. Anyone who can read traffic on an HTTP connection can see that token.

Playing, History and Play stats are owner-only. With libraries selected, curatebrr reads native sessions on the Plex recorder cadence (every 10 seconds by default). It verifies the installation, profile and permitted collection folder before saving a play. Two devices playing the same title count separately. A different item or a device seen idle between plays starts a new observation. If a device switches to a different item outside the selection or one the server denies or cannot find, the previous observation ends. The excluded item is never saved.

Both servers can advance a position after the player stops sending updates. Jellyfin progress counts only when the activity and playback check-in timestamps indicate a client update. When any selected device has usable progress, curatebrr reads the session list once more for all devices. Only an unchanged check-in with the same session, title, runtime, pause state and position qualifies. Slow responses can miss a check-in, including one past 90%. Jellyfin play duration can be partial or unknown. If both session reports agree but their runtime conflicts with the item details, the position can still be shown. Duration, percentage and completion stay unknown. A confirmed switch or idle device ends the play even if only the second read saw it. If that read fails temporarily, the verified first sighting stays in History without new progress or live status. Emby does not identify automatic updates, so only a position reported while paused can mark an Emby play complete. Running Emby sessions still appear, with unknown position and play duration.

History saves the first and latest sightings, even while an item is playing. A verified position at or above 90% of a known positive runtime marks it complete, even if the viewer later rewinds. Unavailable fields remain unknown. History and Play stats show videos with unknown play duration. By default, History and Play stats hide videos played for less than two measured minutes. Turn on short plays in History to find longer sessions with fewer than two measured minutes. A lost connection removes the live stream without counting the gap as play duration. History and stats count progress between consecutive readings, capped at elapsed time. Daily totals group each play by its latest sighting. Peak concurrency uses the latest observed instant for these servers.

A session entirely between polls can be missed. Returning to the same item on the same device after a gap may be one continuous play or a replay. curatebrr keeps one record until it sees an idle device or another item. Server play counts and watched flags cannot fill the gap.

### Jellyfin, Emby and Silo profile sign-in

1. As owner, open **Connections** and choose **Sign-in settings** on each saved Jellyfin, Emby or Silo connection you want to offer. Enter a unique public label for that provider, such as Family or Cinema. Anyone on the sign-in page can see the label. Leave out private names and addresses. Choose **Enable sign-in**. Changing connection credentials, the address or library configuration can require enabling it again.
2. Sign in with an existing local account and open **Account**. Owners and enabled requesters can link one profile per installation. Select an option by its public label. For Jellyfin, approve the displayed Quick Connect code in your signed-in Jellyfin app. For Silo, curatebrr opens Silo's approval page in a new window with the code already filled in; sign in to Silo there if asked, choose your profile, enter its PIN if it has one, and approve. If the browser blocks the window, choose **Open Silo**. For Emby, enter your Emby username and password. Passwordless profiles cannot use this Emby flow.
3. Sign out and choose **Sign in with Jellyfin**, **Sign in with Emby** or **Sign in with Silo**. Select the same label and verify the profile again. A new sign-in never creates a user, matches a name, imports server permissions or changes request approval rules. Your local password still works.
4. To change profiles, first choose **Unlink** in Account and confirm. An owner can disable a sign-in option independently. Disabling a connection leaves existing links available to unlink. Unlinking preserves plays and does not end an already-open local session.

Use HTTPS between the browser and curatebrr and between curatebrr and the media server. Behind a reverse proxy, set `publicURL` to the external origin and restrict the backend listener to the proxy. curatebrr trusts this setting for the browser connection because it cannot see TLS terminated at the proxy. **Allow unencrypted HTTP** is an explicit exception for that connection on either leg. Anyone able to intercept that traffic could read passwords or take over sessions. Users see a warning before entering credentials. Credentials go only to the chosen connection, with no redirect or fallback.

A temporary login checks the live profile and its device session. curatebrr requests logout before accepting proof and saves no sign-in password or user token. Keep the separate restricted connection credential in place. If a network failure or extended outage prevents logout, check the server's device list and revoke any remaining temporary curatebrr login.

Silo needs no plugin either. It serves Quick Connect only on its Jellyfin-compatible API, so curatebrr uses that API for sign-in and nothing else. Owner setup for Silo:

- People approve on Silo's own public address, the Public URL in Silo's admin settings, which Silo also uses for its own device approvals. Set it to the Silo web address browsers reach, such as `https://silo.example.com`, or a LAN address for a home-only setup. Sign-in cannot be enabled until it is set, because curatebrr never shows people the connection's own address, which can stay private, such as `http://silo:8080`.
- In Silo's admin settings, set the Jellyfin-compatible public URL to an address curatebrr can reach. curatebrr reads it from Silo, so Silo's `http://127.0.0.1:8096` default works only when curatebrr runs on the same host and network namespace as Silo.
- If Silo's public address or its Jellyfin-compatible address is HTTP, choose **Allow unencrypted HTTP**. The connection's own address carries only its key, so a private HTTP address there needs no consent.
- The installation is Silo's own server identity, read with the connection's key. Silo reports the same Jellyfin-compatible server ID on every installation, so curatebrr does not rely on it.
- As the owner, link a Silo profile on the account the connection's key belongs to. If that account has other profiles, give yours a PIN in Silo first, so nobody else on the account can approve it. curatebrr checks this again at every owner sign-in, and refuses an owner sign-in if your Silo profile changed while it waited for approval; start again. Requesters can link any profile.

curatebrr signs the Silo login out as soon as it has read the profile, and keeps no Silo password or token. Silo still lists that ended login under the account's sessions until it expires; nothing can use it, and you can remove it in Silo.

Quick Connect allows ten minutes to approve and return. The server checks approval even while the browser sleeps. Canceling or restarting curatebrr invalidates the browser attempt. Start again for a new code. curatebrr encrypts each pending challenge. Once the browser attempt ends, only cleanup can use it. It deletes the challenge after logout or at most ten minutes after the approval window closes. Jellyfin makes the login available for cleanup for ten minutes from approval. If curatebrr misses that window, it can no longer retrieve the login to revoke it. No plugin is required.

### Try request rules

Connect disposable Radarr, Sonarr and Lidarr instances with test folders and quality profiles. Use two of each to check routing between servers. Official builds include TMDB access for language and movie collection checks. For a local source build, supply `CURATEBRR__TMDB_API_KEY` before startup. Without TMDB access, Search still works, language shows as Unknown, language conditions are skipped and collection requests are unavailable.

In **Requests → Request rules**, give two rules different choice labels and select a different connection and quality profile for each. Labels are yours to define. Try requesting the same title through both choices. Within one choice, put a specific rule above a broader one and save. Open a request from Search, a title page or Discover when available. Check that the preview shows the first match and the expected server, profile and folder. Previewing sends no writes to the arrs. Confirm any changed destination before submitting. Try changing the folder in another tab after preview. The request should pause for fresh confirmation. Verify that only the chosen server receives the requested movies, seasons or artist. Retrying should never add a second copy on the same server.

Use **Choose tags** on a rule, then add another tag in the request dialog. Check both labels in the confirmation and verify each appears once on the chosen server. Rename a tag on the test server after preview. Submitting should stop and let you correct the selection before writing.

Before upgrading, [back up your instance](#restore-a-backup). Reload open tabs and update integrations before using tagged rules. Older clients can hide tags in previews or remove them when saving rules. For rollback, restore the matching backup and binary.

If a tag fails, check the selected Radarr before choosing **Retry collection**. This checks the whole collection and can add missing movies, including ones Radarr previously managed. If curatebrr already has an accepted request for a movie on that server, restore the movie in Radarr before retrying its tags. A single movie request can search again if the movie still has no file or queued download.

A **Waiting** Lidarr request keeps pending tags across restarts. If the server or a tag changes, review the destination again. A separate new album request for the same artist can show **Failed** and needs a manual retry.

## Serving under a path

By default curatebrr serves `/` on a dedicated host or port. To serve the same binary or image at `https://box.example/curatebrr/`, edit the existing values in the stopped instance's `config.toml` and restart it.

```toml
host = "127.0.0.1"
port = 7477
baseUrl = "/curatebrr/"
publicURL = "https://box.example"
secureCookie = true
```

`CURATEBRR__BASE_URL` overrides the path. An empty value or `/` selects root. Leading and trailing slashes are optional. Nested paths such as `/apps/curatebrr/` work. Use letters, digits, hyphens, dots, underscores and tildes in path segments. Empty interior segments, `.`, `..`, encoded characters, queries and fragments are invalid. Keep the path out of `publicURL`, which is the origin used for browser checks. Include the external port there if it is nonstandard.

Prepend the configured path to every local route in this guide and the API contract, including health, sign-in, events and webhooks. With this example, `/curatebrr/health` returns JSON and `/health` returns 404. Run `curatebrr --config-dir <directory> healthcheck` with the same settings as the service. The Docker health check uses that command too. It requires HTTP 200 and a JSON object with `status` equal to `ok`. An HTML page or redirect fails.

The browser cookie is set and cleared at the configured path. Sign out before moving an existing instance so the browser discards its old cookie, then sign in again at the new URL. Update saved webhook destinations and bookmarks after moving. Apps on one origin can act on each other's behalf in the browser. Use separate origins for apps you do not trust together.

### Swizzin nginx example

**Create the owner in isolation first.** Any process that can reach a fresh instance can complete setup. Other users on a shared host may reach its loopback port directly, even with nginx Basic authentication and a private configuration directory.

1. Start each fresh instance where only its owner can reach it, for example on a private workstation using the default loopback settings. Create the owner in the web UI, sign out and stop curatebrr.
2. If moving hosts, securely transfer the entire stopped configuration directory, including the database, into a private directory for that user. Keep access restricted while applying the HTTPS settings above. Give each instance its own operating system user, directory with mode `0700` and free loopback port.
3. Restart with `./bin/curatebrr --config-dir "$data" serve`, setting `data` to the absolute path of the transferred directory. Keep the service isolated until you verify the intended owner can sign in over HTTPS through nginx. If the app offers setup again, stop and check the directory and database. Repeat isolated setup for any new empty database.

Define one upstream per nginx username in the `http` context. For example, for user `dev` use `upstream dev.curatebrr { server 127.0.0.1:7477; }`. Inside the existing HTTPS server, use the same prefix as the app and retain Swizzin's password file.

```nginx
location = /curatebrr {
    return 301 /curatebrr/$is_args$args;
}
location /curatebrr/ {
    auth_basic "Swizzin";
    auth_basic_user_file /etc/htpasswd;
    proxy_pass http://$remote_user.curatebrr;
    proxy_http_version 1.1;
    proxy_set_header Host $host;
    proxy_set_header X-Forwarded-Host $http_host;
    proxy_set_header X-Forwarded-Proto $scheme;
    proxy_set_header Authorization "";
}
```

Keep the prefix on requests to the app. nginx uses the browser's Basic credentials to choose the instance and clears the header before forwarding. Sign in to curatebrr as usual. Allow the app's `X-Accel-Buffering: no` response on the event stream. A single-instance proxy can use `proxy_pass http://127.0.0.1:7477;` without a trailing slash.

**Discord links.** When several instances share the same origin and path, a Mismatches link opens the instance selected by the reader's nginx login. Sharing the URL neither selects the sender's instance nor grants access. For links that always identify the reporting instance, give each one its own hostname or path, route that address to its specific upstream, and set its `publicURL` and `baseUrl` accordingly. Keep proxy authentication in place.

**Same-host arr webhooks.** In Connections, copy the arr webhook URL. When nginx requires Basic authentication, replace only the origin with that user's loopback address and port, for example `http://127.0.0.1:7477/curatebrr/webhooks/arr/<connectionId>`. Supply the connection's webhook username and password in the arr. The browser proxy and the webhook cannot both use the same Authorization header. Never reuse a proxy password or exempt webhooks from proxy authentication. Loopback works when both processes share a network namespace. An arr on another host or container network needs a separately secured route to the correct instance. This example covers only same-host delivery.

## Request rules

Open **Requests → Request rules** to choose where movies, series and music go. Put specific rules above broad ones. For example, choose TV series, enter `ko` for Korean, and select a Sonarr connection. Leave the profile or root folder blank to inherit that connection's defaults. TV rules can include only anime or exclude it. Save the order with **Save rules**. If another tab saved first, your draft stays visible. Copy any edits you want to keep before choosing **Discard changes** to load the latest rules.

Leave **Choice label** blank to apply a rule automatically. To offer a choice at request time, enter a label you use for a resolution, quality profile or other preference. Select its connection, profile and folder. There are no built-in labels. Several rules can share a label, for example a language rule followed by a general rule. The first matching rule for the selected label and media type wins. If none matches a selected label, choose another option. Only automatic routing falls back to the source connection's defaults.

Search, Discover and title pages use the same preview. It shows the first matching rule and destination. Original language comes from the exact TMDB movie, the series verified against its TVDB ID, or each collection member. Unknown language skips language conditions. Music rules apply to artists and release groups without language or anime conditions.

Use **Choose tags** to select existing tags from that connection. The request dialog combines your selections with the matching rule’s tags. A connection override bypasses the rule, so pick any tags you want on the new destination. Existing tags stay in place. Radarr tags movies, Sonarr tags series and Lidarr tags artists, including the artist of a requested album. A collection uses one tag set for its current movies. Future automatic additions follow Radarr’s own settings.

Saving a new or edited rule checks its tags on that server. An unchanged rule can stay in the list while its server is offline. Preview and submission check the selected tags again. If a tag disappears or changes name, correct the rule or remove the stale selection and choose again. The same number can identify unrelated tags on two servers. Switching destinations clears your selection.

If an existing movie cannot be tagged, the collection result names that movie and reports monitoring separately. **Retry collection** checks the whole collection and applies missing tags. It can add a missing movie that Radarr previously managed without a curatebrr request. If curatebrr already has an accepted request for that movie on the selected server, a collection retry skips the add. Restore the movie in Radarr before retrying its tags.

If Lidarr is still adding an artist and a tag update fails on a request already marked **Waiting**, curatebrr keeps the tags across restarts. A retry checks the artist, server and tag labels first. A changed tag stops the retry. A new album request for the same artist can instead show **Failed** if its tag update fails. Review and resubmit failed requests in the dialog.

Before enabling rule tags, reload any open browser tabs and update integrations to show preview tags and preserve them when saving rules. Older clients can discard tag selections when replacing the rule list or submit without showing tags. Back up the database before upgrading. Avoid rule edits and stop pending music work before a rollback.

A missing connection, replaced server, deleted profile or missing root folder blocks a match. Fix the rule or override its destination for this request. Review a changed destination, choose **Confirm destination**, then submit. If the settings change again before submission, review the new preview. A conflict creates no request or arr write.

Use HTTPS or a protected network path for every arr. Each check sends the API key to that server. Anyone who can observe a plain HTTP connection can read its key.

The same title can be requested on multiple servers of one kind. Only the selected destination matters for an add. Existing copies on it keep their settings. An offline peer cannot block submission. A collection uses one Radarr, including monitoring for future movies. If its members resolve to different destinations, choose a single Radarr and settings for this request or request movies individually. Other servers keep their own copies and monitoring.

Integrations read or replace the ordered list at `/api/requests/rules`. Return the GET response’s `Request-Rules-Revision` header on PUT to protect against concurrent edits. HTTP 412 means you must read the rules again before applying your changes. Send the source connection and movie, series, artist or release-group ID to `POST /api/requests/preview`. For a collection send both `collectionId` and a member’s `tmdbId`. Include the selected series type for TV. Send a `choice` from the preview’s `choices` list or an explicit `overrideConnectionId`. Submit the same fields with the confirmed `routeToken` and any season scope to `POST /api/requests`. On HTTP 409 preview again with `live: true`, review the destination, then omit `live` when submitting the new token. Existing calls without a token work when the media type has no automatic rules and you omit choices, overrides and tags.

Read the selected server’s tags from `GET /api/requests/tags?connectionId=...`. For rule tags, send `tags` as a list of `{id, label}` pairs with the returned `arrGeneration`, including zero. For additional tags on a single request, send the pairs as `tags` with `tagConnectionId` and `tagGeneration` in both preview and submission. The preview returns the combined tags. Echo only your additional selections when submitting.

## Movie requests

The Search screen looks up movies through a selected Radarr connection. Save a quality profile, root folder and minimum availability for that connection in Connections → Edit, or override the profile or folder on one request. Movies are added with the saved minimum availability, or `inCinemas` (In cinemas) when none is saved. Overrides leave saved defaults unchanged. A saved option that Radarr has removed stays visible so you can replace it before submitting. Changing an arr connection's URL or kind replaces the arr, so its saved request defaults are cleared with its other arr state and are set again after saving.

Direct owner requests use the signed-in owner’s identity. Household requests use the signed-in requester’s identity. Each request has a durable link that can be reopened after a restart. Single-movie requests use movie-only monitoring and search-for-movie. An existing managed movie attaches without another add. A managed movie with a current file is kept; a missing one is searched only when Radarr has no download for it. Repeated and interrupted submissions reconcile by connection and TMDB identity before another add. Validation and connection failures remain on the request. Request reads track acquisition, imports and confirmation on each configured media server.

When TMDB identifies a movie's collection, its title page names the collection and the Request dialog offers this movie or the whole collection. The collection choice lists movies in release order and marks those already in the selected Radarr. It requests the chosen movie plus missing parts, then asks Radarr to monitor the collection with the selected profile, root folder and saved minimum availability, so Radarr adds future movies. Monitoring can stay pending until Radarr refreshes the added movies, or fail. Each requested part has its own ordinary movie request; a rejected part does not stop the others. The dialog shows each result and whether collection monitoring is confirmed, pending Radarr's movie refresh, or failed. Retrying returns accepted requests unchanged and reconciles failed or interrupted requests against Radarr before another add. Parts already managed without a saved request stay unrequested. Collection reads require the application TMDB credential.

The authenticated HTTP routes are `GET /api/requests/search?connectionId=...&term=...`, `GET /api/requests/options?connectionId=...`, `PUT /api/requests/defaults?connectionId=...`, `POST /api/requests`, `GET /api/requests` and `GET /api/requests/{id}`. Submission takes `connectionId`, `tmdbId` and optional `qualityProfileId` and `rootFolderPath`. Including `collectionId` submits a TMDB collection and returns its monitoring result and the individual movie requests. `GET /api/requests/collection?id=...&connectionId=...` reads its parts and monitoring from the selected Radarr. Defaults use the existing settings table; the new requests table retains ownership and action receipts. No TMDB text search or fallback is used.

## Request reads

`GET /api/requests` returns the signed-in owner's saved movie, series, artist and release requests, newest first by creation time, with ID as the tie breaker. By default it returns all records without pagination. To limit the list to one title, supply one `identity` value such as `tmdb:42` for a movie, `tvdb:42` for a series or `artist:5b11f4ce-a62d-471e-81fc-a69a8278c7da` for a MusicBrainz artist. The filter keeps every match across connections in the same order. Artist IDs match regardless of case and include releases. An empty list returns `[]`. Records use the same shape as `GET /api/requests/{id}`, retaining identities, settings, state, problems and receipts, and adding `kind`, `title` and `posterUrl` when known. Requests with no saved title metadata have an empty title. Only the requesting owner's records are returned, including after a restart or connection deletion.

Movie and TV search results include `posterUrl` from the arr lookup's remote poster image. Managed Sonarr lookup hits read seasons from the managed series endpoint, retaining each season's supplied `statistics.episodeFileCount` and `statistics.episodeCount`, alongside `seasonNumber` and `monitored`. Missing statistics stay absent, including for a series not yet managed by Sonarr. Artist and release records retain remote poster or cover images when the arr supplies them.

Artist requests, artist pages and artist rankings show artist photos. Individual releases and track plays show album covers. curatebrr looks in selected Plex music libraries first. For missing images it uses [Fanart.tv](https://api.fanart.tv/) for artists and [Cover Art Archive](https://musicbrainz.org/doc/Cover_Art_Archive/API) for albums, then tries Lidarr artwork. Those services receive MusicBrainz IDs for artwork lookups. An uncertain album match or missing image keeps the placeholder.

Official builds use Fanart.tv automatically. Set `CURATEBRR__FANART_API_KEY` to an empty string to skip Fanart.tv. All other sources work without this key. The server caches images in `music-art/` beside config.toml and can reuse saved artwork during outages.

Movie and TV list/detail reads add `arrUrl` for a known managed title on its original current connection, plus `arrStatus` from stored files or removals when available. `imported` means the arr has current files, not that a media server has confirmed them. `mediaServers` carries stored evidence for selected libraries. `matched` means current-file agreement from a catalog snapshot, including a fresh match after an inconclusive receipt. `present` means a selected, revision-valid catalog snapshot holds the title by TMDB or TVDB identity, without verifying the current file. `inLibrary: true` records that identity presence alongside a receipt or agreement status without replacing it, except on a `deleted` receipt. Title reads return `unknown` with a `reason` when no observation answers. A missing identity observation does not prove the title is absent. Its `nativeUrl` resolves the current title through the selected Silo or Plex library at read time. Title-link resolution does not persist Plex ratingKeys; the recorder keeps them in open streams and Plex play native IDs. An unreachable server, unknown library type or unresolved identity omits that link. Links contain no credentials; Plex uses its native details fragment. Replaced connections cannot lend their evidence or title links to an earlier request. Movie and series reads add `watch` once a completed play on Plex or Silo matches the request, and omit it when the watch store cannot answer: `watched`, `total` (1 for a movie; the requested episode total for a series, omitted while unknown), `viewers`, `viewerName` and `endedAt` of the latest completed play. A series counts distinct reported season and episode pairs within the requested seasons, including reported zeros and excluding nulls, capped at the total when known. See [the API contract](docs/openapi.yaml).

A video request reaches `confirmed` when one media server has the current movie files or every requested episode that has aired. `confirmedBy` names that connection. Future episodes can arrive later. An unknown air date or files split across servers keep the request open, even when individual episodes show as confirmed.

A selected Silo library decides for each path it covers, even during an outage. Its last matching catalog stays valid across midnight. Silo can confirm a file by path even when a comparison reports a size difference. A missing path or an unresolved refresh mismatch still blocks confirmation. Elsewhere Plex, Jellyfin or Emby must report the mapped path and the same positive file size as Radarr or Sonarr. Plex uses current refresh evidence first. For Plex, a catalog comparison completed today in the configured time zone can fill a gap, but cannot override a conflicting refresh. A title match alone cannot confirm a file. The video activity digest still requires Silo.

Movie and TV status and progress remain stored evidence, separate from live native-link reads. Native links resolve only on single-title and request detail GETs, without caching native identities. Requests list reads, including live-update refreshes, make no native-link calls and omit those links. `GET /api/requests/title?connectionId=...&identity=tmdb:...` reads the same library evidence for a movie identity without requiring a saved request or an arr search result; Sonarr uses `tvdb:...`. The lookup's optional `slug` supplies arr navigation. Music detail keeps its existing Lidarr and selected Plex library reads and its native links in `libraryStatus`; the list omits that live evidence.

## TV requests

Search provides movie, TV and artist poster grids with per-connection settings. The search term and the chosen Radarr, Sonarr and Lidarr connections live in the `/search` URL, so Back returns to the same results. Movie, TV and artist results open their title page, at `/movie/<tmdb id>`, `/tv/<tvdb id>` or `/artist/<MusicBrainz id>`. Each title page holds, in a fixed order, the head, overview, current status, the saved request, refresh and confirmation per media server, who watched it and the latest events, and Requests, Discover, Search and Activity open the same page from a title's name or poster. Mismatches and the Activity event log still name titles without a link. Discover provides the merged discovery rows and upcoming albums with artist monitoring. The Requests screen lists the owner's saved requests newest first, and each card opens its title page. An old `/requests?requestId=` link opens the same title page. Posters, season availability counts and service links and status use the request read API. Missing posters retain title art, and unresolved native links show unavailable. The artist page keeps Plex counts and coverage separate from Lidarr monitoring, and its Monitor artist dialog prefills the request defaults. Watched shows each viewer's plays across Plex and Silo; a total curatebrr cannot know, such as tracks when Plex cannot be read, reads as unknown, never 0. All seasons covers every current and future regular season. It excludes Specials (season 0) unless Specials is switched on; there is no separate future-season control. Each Sonarr connection saves its own quality profile and root folder defaults, plus optional anime defaults; a blank anime field uses the series value. Overrides apply to one request.

New series take the type returned by Sonarr lookup, except that a standard result whose TVDB genres include Anime is offered as anime. The request popup's Series type choice, sent as `seriesType`, overrides it, and the defaults for that type fill any missing quality profile or root folder. They use explicit season flags with `monitor=skip`, `monitorNewItems=none` for finite selections or `all` for All seasons, and a missing-episode search. Existing series keep their files, type, quality profile and location. Season flags use Sonarr's seasonpass endpoint without its broad monitoring options, preserving current-file episode flags. Only the selected missing episodes outside Sonarr's download queue are searched. Unrelated monitoring remains intact. Re-requests search only the submitted season scope, retain the union of accepted finite seasons and their progress, and never duplicate a managed series. A failed re-request leaves earlier accepted monitoring active. A later finite request searches only its selection and retains any earlier accepted All seasons obligation. Accepted Specials remain in scope when a later request omits them.

TV submissions use the same `POST /api/requests` route as movies, with `connectionId`, `tvdbId`, either `seasons: [2]` or `allSeasons: true` with `seasons: []` to exclude Specials or `seasons: [0]` to include them, and optional `seriesType`, `qualityProfileId` and `rootFolderPath`. Lookup, options, defaults and saved request reads use the existing routes. TV scope and receipts live alongside movie requests in a separate table, without changing T1's movie identities.

The existing arr poll updates saved TV scope and episode progress through Sonarr API reads. For All seasons it also enables unseen regular seasons while preserving manual monitoring changes. An All seasons request with Specials keeps that intent even before Sonarr has season 0. When season 0 first appears, polling monitors it and searches its missing episodes outside the download queue once. Later episodes follow Sonarr's monitoring for that season, like regular seasons. Polling keeps an existing `monitorNewItems=none` setting and existing series and season flags. Finite requests never broaden during polling. Progress reports downloads, current files and confirmed episodes in the requested seasons. This adds no episode picker, cutoff upgrades, retention, cleanup or notifications.

## Discovery

Discover offers titles to request, like Seerr's discovery page, without per-app status. Each video card has its TMDB poster and title. A managed title shows its connection badge. Other compatible instances still offer Request. Tapping a movie or TV poster opens the title page; its Request button opens the request popup over Discover; a TV card without a TVDB mapping stays unlinked with its reason. The page reads each arr's title list once and maps TV to TVDB concurrently, with no per-card arr lookup or library read.

## Title pages

Every movie has a page at `/movie/<tmdb id>` and every series at `/tv/<tvdb id>`, inside the workspace. The page resolves the title through the arr lookup (`tmdb:<id>` or `tvdb:<id>`) on the connection named by the optional `connectionId` search parameter, or the first Radarr or Sonarr connection. With several, the request popup offers a connection select. It shows the poster, title, year, an "In <connection name>" badge when that Radarr or Sonarr connection manages the title, "Open in" links to Plex, Silo and the arr only when each link resolves, and a primary Request button under the description. Request opens the same popup as Discover, including seasons Sonarr does not monitor yet. The popup prefills the connection and series type defaults, or a sole available profile or root folder. TV seasons are a table with a toggle switch, episode count and status for each season, like Seerr's. The header switch is All seasons. It monitors every current and future regular season and keeps the current Specials selection. Switching Specials on or off keeps All seasons on. Turning All seasons off clears the selection; switching off a regular season keeps the rest, including selected Specials, as a finite selection. A saved request for the title and connection shows "Open saved request" in the popup; Requests keeps the request details and history. Back returns to the same place in Discover or Search.

`GET /api/requests/details?kind=movie|tv&id=<id>` adds these details when TMDB is available: backdrop, runtime, genres, TMDB score, tagline, overview, release status, and the TMDB and IMDb ids behind the title page's logo links. Movies read TMDB by TMDB id; series are found by TVDB id. Without a key, a match or a TMDB answer, the route returns `status: "unavailable"` with a reason and the page still renders, and requests, from the arr lookup alone. The key never reaches the browser. Cast, crew, recommendations and trailers are not shown. Series pages also link to TVDB using the route's TVDB id, even when TMDB details are unavailable. Every workspace page shows the TMDB attribution once in its footer.

`GET /api/discover` adds Upcoming albums alongside the three TMDB rows. Albums use only the connected Lidarr calendars, including known unmonitored artists. No TMDB credential is needed for the album row. The UI states Lidarr-only coverage and Lidarr's default window, today through two days ahead in each server's local date. An empty calendar and an unavailable calendar have distinct states.

Each album shows its artist, release date and whether the artist is monitored. Monitor artist opens the same Lidarr choice and confirmation dialog as the artist page. It submits an artist request through `POST /api/requests` and preserves the existing artist quality, root and location. It creates no album request and sends no success notification.

## Music requests

Owners can monitor artists in the web UI or request them through the API. Use the API to request an individual single, EP or album. Search uses the selected Lidarr connection and returns separate `artists` and `albums` groups. Albums include their release type, year and `source`. When Lidarr has no album name hit, curatebrr searches MusicBrainz release groups, with one request per second and an identifying User-Agent. MusicBrainz results have `source=musicbrainz`. If the fallback fails, search retains Lidarr hits and returns `musicbrainz.available=false` with the problem. Paste a MusicBrainz artist, release-group or release URL to resolve its identity directly. A bare MBID in search resolves as an artist when it matches one, otherwise as a release-group ID.

Submit `connectionId` and either `artistMbid` or `releaseGroupId` to `POST /api/requests`. A release name search hit supplies its `foreignAlbumId` as `releaseGroupId`. The existing options and defaults routes support Lidarr quality profiles and root folders; per-request overrides leave saved defaults intact. Artist requests monitor the artist, all current albums its metadata profile allows, and new releases, then search for missing albums. New artists use the root folder's metadata profile. Existing artists retain their location, quality profile and metadata profile; excluded albums keep their monitoring flags.

A release request uses Lidarr's native album-add endpoint to add a missing artist with `monitored=true`, `monitorNewItems=none` and `addOptions.monitor=existing`, without an album list or an automatic search. curatebrr waits until Lidarr clears the artist's `addOptions` after its post-add sweep, then monitors and searches the requested release, without an artist enablement PUT. An existing artist's other monitoring stays intact. A metadata profile that excludes the release type causes a refusal naming that profile before an add or monitoring change. MusicBrainz supplies fallback identity, while Lidarr still owns acquisition and can reject an ID its metadata provider cannot yet resolve.

Music requests retain owner identity and Lidarr acceptance in SQLite and can be reopened with `GET /api/requests/{id}`. Search and saved-request reads report selected Plex music-library evidence separately from Lidarr management. MusicBrainz IDs take precedence over unique names; conflicting IDs and ambiguous names stay unresolved. Plex album release IDs match through the edition IDs in Lidarr's release-group metadata. Each HTTP search reads each Plex connection's identity and each selected library's artist catalog once, reusing successes and failures across hits. Unscoped artist searches count catalog albums without reading their tracks, so their observed track count is zero. Scoped release reads retain observed track counts. Observed album and track counts do not prove an entire discography is complete. Availability is complete or partial only for a known Lidarr release scope, and unreadable or incomplete evidence stays Unknown. These are catalog API reads, with no media-file walk, full library scan, notifications or Lidarr calendar.

## Anchors and held refreshes

Storage checks are off by default. No mount or marker file is required. To guard against a disconnected mount, set `anchorPath` in `config.toml` or `CURATEBRR__ANCHOR_PATH` to the absolute path of a file on that storage as seen by curatebrr. Give the app read-only access to the marker. A missing file or a check that exceeds five seconds holds targeted refreshes for all media servers. Only one check runs at a time.

**Before upgrading**, open **Media servers** in the old version and record the **Anchor path** if you use a storage marker. Older versions supplied a default path. To keep the check, set `anchorPath` or `CURATEBRR__ANCHOR_PATH` to the recorded path explicitly. After restarting with the storage connected, verify that **Storage anchor** reads **Present**. Saved paths and mappings stay in effect.

To disable the check, set `anchorPath = ""` or supply an empty `CURATEBRR__ANCHOR_PATH`, which overrides the file. Restart curatebrr. **Media servers** shows **Not configured** when the check is off. Each server still has its own health check.

**Rolling back** to a version that requires an anchor also requires an absolute marker path. Restore that setting in the file and remove any empty environment override before starting the older binary. Refreshes will wait until the marker is accessible.

Three consecutive reachability failures make a media server unhealthy; one successful call restores health. Transport errors, timeouts and HTTP 5xx count as failures. HTTP 4xx responses prove reachability, including Silo's missing-folder response. Connection responses include persisted `health` metadata with the observed Silo build, capability status and optional sample title. Startup, saved connection tests and the health monitor use read-only probes. Confirmation passes can use the same availability gate and Files wrapper.

Held refreshes persist in SQLite and merge by containing folder and media server. Every 30 seconds while work is held, curatebrr checks for recovery. Each folder keeps its own trailing quiet deadline without an added recovery delay: already quiet folders can resume together, while new activity postpones that folder. A healthy media server's completed delivery is independent of another media server's hold. Transport errors, timeouts, HTTP 5xx and Silo HTTP 429 keep the refresh held even before the three-failure health threshold, including when resending held work. Silo rate limiting proves reachability and does not count as an outage. Other completed failures are dropped. Interrupted calls retain durable work, matching the dispatcher's existing shutdown behavior; a crash after upstream acceptance can repeat a request because HTTP and SQLite cannot commit atomically.

Outage identities and delivery receipts persist across restarts for each saved Discord destination. A rejecting destination cannot repeat another destination's acknowledged Down or prevent its Recovered. Failed Down attempts back off with gaps of 30 seconds, 60 seconds, 120 seconds and so on, respecting a longer HTTP 429 `Retry-After` delay. The existing health checks examine persisted retry deadlines; there is no new setting or transport retry.

Refreshes resume immediately when available; the recovered message follows two continuous minutes of availability. Short flaps keep the same outage identity. Each destination receives Recovered only after its own acknowledged Down; an undelivered Down ends silently. Health retains failed Recovered events in SQLite, including across restart and during newer outages. Each report can attempt a destination's oldest Recovered and its current due Down independently, so neither event starves the other. Removing or replacing a Discord destination discards its pending events; no Discord connection left clears all pending delivery. Notification state never holds refreshes or combines separate outages. An accepted Discord POST whose response or saved receipt is lost can repeat because Discord and SQLite cannot commit atomically.

A credential-only connection edit keeps stored confirmations, observations, catalog snapshots, album confirmations, refresh receipts and server health valid. Calls begun with the old credential cannot commit their results after the edit. Changing the kind, profile, URL, path mapping, libraries or selection still invalidates the evidence.

Connection credentials and URLs use AES-256-GCM with a fresh random nonce. Responses omit URL user information, query strings and fragments; Discord URLs are entirely write-only. Saved connection tests read the endpoint and credential in one database snapshot, so a concurrent edit cannot mix them. The key is stored separately in `curatebrr.db.key` beside the database with mode 0600. Preserve this file when moving or restoring the database. A missing key with saved connections prevents startup instead of silently replacing the key. Removing a media server deletes its cached libraries through database foreign-key cascades. Future state owned by a media server must use the same cascading ownership.

## Arr history and webhooks

Adding a Radarr or Sonarr connection starts a background import of its current library through API v3: movies with their current file paths and sizes, or series with their episode files. It reads no history and sends no refreshes. Current files, title and file counts, and a history cursor set to the snapshot's start time commit together. Changes arriving during the snapshot remain eligible for the next poll. A failed import retries on a later poll without saving partial state. Replacing a connection's URL or kind resets its cursor and history-ID deduplication, preserves its old event log, and starts the same current-library import. Polls started before replacement cannot commit state from the old source.

History is polled every 15 minutes as a safety net for dropped webhooks. Set `arrPollInterval = "30m"` in config.toml or `CURATEBRR__ARR_POLL_INTERVAL=30m` to change the server-wide interval. Each later poll requests `/api/v3/history/since` from five minutes before its stored cursor and deduplicates by history ID within each connection. Current files come from the arr APIs. Each API request has a two-minute deadline covering headers and the response body. A timeout is logged with the connection ID and releases that connection for its next poll. The Connections screen shows the latest poll failure with a sanitized error, and the next successful poll clears it; other arr connections continue independently. The event log is retained even if its source connection is removed.

Set the write-only `webhookUsername` and `webhookPassword` fields when saving each arr connection through `/api/connections`. Set the same username and password in that arr’s webhook settings. Both fields are encrypted, and only an Argon2id hash of the password is stored. Saving credentials requires a username containing a non-whitespace character and a non-empty password; an incomplete pair returns 400. Usernames are stored and compared exactly as supplied. Omitting either field on PUT retains it. An edit supplying either field returns 409 if saved webhook credentials change while the edit is prepared; reload and try again. To clear both, send an empty or whitespace-only username with an empty password, or check "Clear webhook credentials" in the connection form and save. Webhooks then return 401 until new credentials are set. These credentials are separate from local sign-in and the integration API key.

Configure the arr webhook to POST to `/webhooks/arr/{connectionId}` using those basic-auth values. Enable import, upgrade, rename, file-delete and title-delete notifications. Ordinary webhook payloads only request a history poll. MovieDelete and SeriesDelete payloads are retained in the event log because the arr removes the title's history. Title deletes and a missing title during history refresh mark the title removed and clear its current files. Delete webhooks invalidate older poll snapshots, and initial-import retries preserve removed records. A webhook authenticated before source replacement cannot alter the replacement source; a skipped stale write returns 409 because the connection changed. Missing or invalid credentials, including an unknown connection, return 401 without requesting a poll. Webhook verification uses its own two-operation password-work pool, separate from sign-in and setup. When full, requests wait for a slot until their context is cancelled or 30 seconds pass, returning 503 if the wait ends without a slot. Unknown connections and connections without webhook credentials use the same pool and perform dummy Argon2id verification before returning 401. A successful webhook returns 204 without waiting for outbound arr requests.

The ingestion module saves folder activity for the refresh dispatcher without waiting for media-server requests. Confirmation runs on later passes. The library comparison and web UI are included. Lidarr history is excluded.

## Quiet period and refresh dispatch

New imports, upgrades, renames and removals save pending folders in SQLite in the same transaction as their arr events. Each folder waits for a trailing quiet period measured from local receipt of its latest activity, including activity from another arr connection. Set `refreshQuietPeriod = "2m"` in config.toml or `CURATEBRR__REFRESH_QUIET_PERIOD=2m` to change the default. Backfill and existing event-log rows are never replayed into the pending queue.

After the quiet period, Jellyfin and Emby receive [targeted updates for changed files](#jellyfin-and-emby-file-refreshes) in selected libraries. Silo and Plex each receive one folder refresh per connection whose selected libraries cover the folder. A slow response does not hold up another folder or media server. The dispatcher applies each connection's path mapping and never requests a library root refresh. Renames queue both containing folders, once when they are the same. If the old folder returns path not found, the new folder still gets its refresh without an extra request. If Silo returns 400 for a deleted folder, curatebrr stops refreshing that folder and [checks the result after 05:00](#confirmation-passes).

Pending folders survive restart. Removing or replacing an arr source clears its pending activity while preserving its event log. Activity arriving during an outbound request remains pending for its own quiet period. Restart skips a destination whose receipt covers the current work, even if another server still owes a reply. A new import or a separately requested retry still gets its own refresh. Older Lidarr receipts keep their timestamps, but only receipts recorded with source revisions can identify the exact pending work. A crash after a media server accepts a refresh and before SQLite records its receipt can repeat that refresh on restart.

**Upgrading from v0.1.0 or another database before migration 0056.** Let held refreshes finish before upgrading when possible. If video and music shared a held folder, older records cannot tell whether the album still needs a refresh. With no pause the folder can refresh again. After a pause and resume, a saved video delivery can leave the album skipped. Check that album on the selected media server. If it is missing, check the path mapping and resume Refreshes for both connections. A new Lidarr import or upgrade for that album queues the folder again. See [the upgrade notes](https://github.com/curatebrr/curatebrr/issues/34).

## Lidarr trigger

Save a Lidarr connection with `webhookUsername` and `webhookPassword` through the
same connections API. Configure its Webhook connection to POST to
`/webhooks/arr/{connectionId}` with those basic-auth credentials. Enable imports,
upgrades, renames, album deletes and artist deletes. Music requests use Lidarr's
API and need no artist-add webhook setting. The webhook shares the arrs'
authentication and password-work pool. Stored credentials remain encrypted and
write-only, and changing the host still requires re-entering the outbound credential.

Imports and upgrades use each track's containing folder. Renames use the old
and new containing folders, once when they are the same. Several tracks in one
folder produce one intent. Without track paths, the artist folder is used.
Lidarr's album-delete payload has no album path, so it uses that fallback.
Test and unrelated notifications return 204 without creating intents.

`Store.ArrEvents(ctx, connectionID)` exposes the event log through
the existing `arr_events` table. For Lidarr rows, `TitleKey` is the folder,
`Type` is the upstream event kind, `Date` is the latest activity, and `Payload`
is the latest webhook payload. Rows coalesce by source generation, folder and
event kind. Lidarr events also key by normalized album MBID when the payload
carries one. Events without an album MBID keep the folder key. Repeat activity
updates the time on the same row. Source replacement
fences in-flight webhook writes and starts new identities without deleting prior
rows. Folder activity also enters the shared pending queue in that transaction.

The dispatcher applies the same quiet period and selected-library/path-mapping
checks as for Radarr and Sonarr. Folder-event webhooks wait only for storage;
outbound refreshes run separately.

An album request for a new artist uses Lidarr's Existing monitor rule with new
releases off. The saved request waits for Lidarr to finish adding the artist,
then monitors and searches only that album. Artist requests monitor all current
albums and future releases allowed by the metadata profile, then search for
missing albums. Requests wait while the artist's add options are pending, resume
on startup and retry failed Lidarr calls every five seconds while waiting.
Accepted requests are never reapplied by the background check. Replacing a Lidarr
connection fences off requests for its previous generation. A waiting request fails
if its artist was deleted or re-added, or its connection was replaced. The
background check stops retrying that request.

Lidarr imports create album confirmation checks and evidence for Plex. Lidarr history, backfill, current-file and mismatch state remain deferred.

The [Lidarr fixtures](internal/api/testdata/lidarr/README.md) come from Lidarr’s source code. Verification against a recorded webhook payload remains open.

## Discord notifications

Create a webhook in the Discord channel where you want notifications. Save it as a Discord connection in curatebrr. The webhook can be stored in `url` or as the complete `credential`, which takes precedence. Both remain encrypted and write-only. The web UI includes a Connections screen.

`internal/discord` supplies a notifier used by the health monitor, confirmation passes and library comparison. Keep one `discord.New(db, connectionID, transport)` instance per saved Discord connection for the process lifetime; a nil transport uses the same standard HTTP transport as connection tests. `Down` and `Recovered` accept a media server and caller-classified outage ID and suppress repeated successful reports for that outage. `FirstRun` sends one summary per media server connection.

`Mismatches(ctx, []Mismatch)` accepts one pass of caller-classified mismatches. Each mismatch carries a stable `TitleKey`, its media server, title, and expected and seen descriptions. Successful delivery suppresses that title on that server for a rolling 24 hours, measured from delivery using an injectable internal clock. Expired mismatch records are pruned on subsequent reports. After filtering duplicates and rate-limited titles, more than 10 mismatches for one server become a single message with the count, first 10 titles and a pointer to the Mismatches screen. Otherwise each gets its own message. `Mismatch` wraps a single result; pass callers must use `Mismatches` to get folding.

When `publicURL` is configured, mismatch notifications and first-run summaries link to the Mismatches screen under `baseUrl`. Without it, they retain the screen name as a text pointer. Message truncation reserves room for the link.

Each new report reserves its identities under a mutex, reads the saved endpoint and credential together, then makes one POST outside the mutex. Concurrent repeats are suppressed while that POST is in flight, and other notifications can proceed. Each POST has a 15-second timeout layered on the caller's context, without following redirects or automatically retrying. Any 2xx response counts as delivered regardless of its response body. Failure releases the reservation and returns a sanitized error, so a later caller report can attempt delivery again. Message content fits Discord's 2000-character limit, shortening Expected and Seen with an ellipsis before other fields. Mentions remain disabled and `wait=true` requests delivery confirmation.

The notifier's own deduplication lives in memory; the health monitor persists outage receipts separately. Direct notifier calls can repeat after restart, and an accepted POST whose response is lost cannot be distinguished from a failure. Outage and first-run identities remain for the notifier's lifetime; only mismatch entries expire.

The notifier neither calls media servers nor reads media files. The health monitor classifies outages, confirmation passes report mismatches, and the library comparison sends first-run summaries.

## Report a problem

For a suspected security problem, follow the [private reporting instructions](SECURITY.md).

For other problems, open a [GitHub issue](https://github.com/curatebrr/curatebrr/issues) with the version or commit, your setup, steps to reproduce the problem, what you expected and what happened. Omit real names, addresses, credentials, logs and viewing histories.

## Development

For a checkout, use the [snapshot prerequisites](#build-a-developer-snapshot) and golangci-lint v2.15.0. Corepack can select the pinned pnpm version. All Go builds and tests run with CGO disabled; no C compiler is needed.

```sh
make build
make test
make lint
```

Follow [private setup](#start-at-the-site-root) before running a new instance.

`make build` installs the locked frontend dependencies, builds `web/dist`, and embeds it in the Go binary. Build the frontend before running `CGO_ENABLED=0 go test ./...` directly. Generated assets are not committed. `make dev` starts the Go server and Vite together; open the Vite URL for frontend hot reload. Use the root setting during hot reload. Vite proxies `/api`, `/auth` and `/health` to port 7477. Restart `make dev` after Go changes.

On Linux, `make test` and CI use a private directory on `/dev/shm` for Go test fixtures when space and memory permit. An explicit `TMPDIR` or `GOTMPDIR` in the environment takes precedence. SQLite still uses files. Go builds and caches stay in their usual locations. Live verification uses `/dev/shm` only when it also permits execution and `TMPDIR` is unset. For an uncached persistence check on a disk-backed `/tmp`, run `TMPDIR=/tmp GOTMPDIR=/tmp CGO_ENABLED=0 go test -count=1 ./internal/store`.

Request API tests that use `newMovieAPI` each get a private copy of an empty, migrated SQLite database and a fresh key. The helper copies the database only after closing it. Migration tests still create their own databases.

When tests use `/dev/shm` and `nproc` reports more than two CPUs, the Go package limit defaults to half that count, rounded down with a minimum of two. Use `GOFLAGS=-p=8 make test` to change it. Setting `GOMAXPROCS` leaves package scheduling to Go.

Locally, Vitest defaults to `33%` of available CPUs, including in watch mode. On eight CPUs, two worktrees can each run three web workers while leaving room for pre-push. The dedicated frontend job in CI uses both of its CPUs. Set `VITEST_MAX_WORKERS` to override the worker count.

Run `make hooks` once per checkout to set `core.hooksPath` to the committed `.githooks` directory. The pre-commit hook checks staged files; pre-push runs `make lint`. Both refuse the operation on failure. Fetch `origin/develop` before pushing so the diff tier compares against the current integration branch. CI runs the same checks even when a checkout has not enabled hooks.

`make lint` builds the frontend, checks Go formatting and import ordering, runs the whole-repository Go base tier, applies the stricter Go tier to entire changed files since the merge-base with `origin/develop`, builds Go, checks that each `.claude/skills` entry is a relative symlink to its `.agents/skills` skill, and runs the web linter and typecheck. The base includes the standard errcheck, govet, staticcheck, ineffassign and unused linters plus develop's qui rules: copyloopvar, errorlint, fatcontext, gocritic, loggercheck, misspell, noctx, perfsprint, prealloc, rowserrcheck, testifylint, unconvert and whitespace. goimports groups local imports under `github.com/curatebrr/curatebrr`. The base retains qui's comments, common-false-positives, legacy and std-error-handling exclusion presets. The diff tier enables gosec and revive, with std-error-handling to avoid duplicate unchecked-error diagnostics. Web lint uses pinned Biome's recommended preset plus explicit mappings from the former JavaScript, TypeScript, React Hooks and Vite rules. Recommended rules with existing findings run in the diff tier. Its base checks all web source files; its stricter lint rules and formatter reject findings throughout entire changed files since the merge-base with `origin/develop`, including staged, unstaged and new files. `pnpm --dir web lint:base` runs only the base tier, and `pnpm --dir web exec biome format --write <file>` formats an offending file using a path relative to `web/`. The executable rule mapping is in `web/biome.json` and `web/biome-diff.json`.

When touching a Go file, bring the whole file into line with the Go diff tier. Web checks also apply the diff tier to entire changed files. Clean up nearby sections opportunistically when that is small and preserves behavior. Also remove explanatory comments in the touched file except licence/provenance headers, public API contracts, dependency- or protocol-forced behaviour, and tool directives. Reshape our code or encode a rule in types, lint or tests where appropriate. Leave unrelated files for later work. This lint-layer PR itself is exempt from cleaning up existing diff-tier findings and comments.

`make lint-baseline` also verifies that develop passes the web base tier and writes per-rule Biome counts to `.evidence/lint/biome-baseline.json`. As in `make lint`, only errors and warnings fail; informational findings are counted but pass, as checked by `.github/scripts/test-lint-baseline.mjs`. On a branch, a merge base that fails the base tier only warns, because `make lint` checks the branch's own tree, so a fix for develop can still pass CI. It writes Go baseline counts keyed by linter and rule, such as `revive:exported` or `gosec:G101`, and per-file explanatory comment line counts to `.evidence/lint/`. A `:*` key represents a single-rule linter, an enabled rule set with no findings, or findings whose rule the counter cannot parse; it is not an individual rule's zero count. Counts disable all issue truncation. When a rule's baseline reaches zero, promote it from the diff tier to the base tier so the whole repository stays clean for that rule. When a rule's count stops falling because its remaining findings sit in files no ticket touches, clear them in one small cleanup PR. gocritic already has a zero baseline and runs in base. Comment counts exclude license/provenance headers, tool directives, exported Go API and package documentation, and non-source documentation and dependency metadata. Go comments are parsed with Go's AST and JavaScript/TypeScript comments with TypeScript's parser; CSS/HTML block comments and line-leading script/configuration comments are counted as well.

`.edit-lint.json` declares the full check, per-file lint and changed-code commands. An editor hook can run the per-file command. It checks Go formatting and fast base linters, plus both Biome tiers for web files. Findings go to stdout with exit 1; clean files exit 0. Missing gofmt, golangci-lint or local Biome produces a stderr notice and skips that tool. Full checks require the pinned tools and locked dependencies.

On first run, `serve` writes a commented `config.toml` to `$XDG_CONFIG_HOME/curatebrr`, or `~/.config/curatebrr` when XDG_CONFIG_HOME is unset. `--config-dir /path` selects a different directory. The database, `curatebrr.db`, lives beside the config. Numbered migrations in `internal/store/migrations` run before the HTTP listener opens; never edit a merged migration.

Official release binaries and images include curatebrr’s TMDB and Fanart.tv project keys. You can use video discovery, title details and artist photo lookups without registering for either service. Local source builds start without these keys.

To override a project key, set `tmdbAPIKey` or `fanartAPIKey` in `config.toml`. The environment variables `CURATEBRR__TMDB_API_KEY` and `CURATEBRR__FANART_API_KEY` take precedence. An explicit empty string disables that provider. Remove the override and restart to restore the built-in default. Arr search and Lidarr's Upcoming albums work without either provider.

Release maintainers must supply `CURATEBRR_TMDB_PROJECT_KEY` and `CURATEBRR_FANART_PROJECT_KEY` as GitHub Actions secrets. Anyone with the binary can recover these project keys. Use only project keys approved for public distribution with curatebrr. Never bundle personal keys. The server keeps them out of browser requests and generated configuration.

The other server settings are `host`, `port`, `logPath`, `logLevel`, `secureCookie`, `publicURL`, `baseUrl`, `arrPollInterval`, `watchPollInterval`, `watchPlexPollInterval`, `refreshQuietPeriod`, `passInterval`, `compareTime`, `timeZone` and `anchorPath`. Their environment overrides are `CURATEBRR__HOST`, `CURATEBRR__PORT`, `CURATEBRR__LOG_PATH`, `CURATEBRR__LOG_LEVEL`, `CURATEBRR__SECURE_COOKIE`, `CURATEBRR__PUBLIC_URL`, `CURATEBRR__BASE_URL`, `CURATEBRR__ARR_POLL_INTERVAL`, `CURATEBRR__WATCH_POLL_INTERVAL`, `CURATEBRR__WATCH_PLEX_POLL_INTERVAL`, `CURATEBRR__REFRESH_QUIET_PERIOD`, `CURATEBRR__PASS_INTERVAL`, `CURATEBRR__COMPARE_TIME`, `CURATEBRR__TIME_ZONE` and `CURATEBRR__ANCHOR_PATH`. Defaults are `127.0.0.1:7477`, JSON logs on standard output, `logLevel = "INFO"`, `secureCookie = false` for local HTTP, `arrPollInterval = "15m"`, `watchPollInterval = "5m"`, `watchPlexPollInterval = "10s"`, `refreshQuietPeriod = "2m"`, `passInterval = "1h"`, `compareTime = "06:00"`, `timeZone = "Local"` and `anchorPath = ""`. `publicURL` and `logPath` default to empty. Setting `logPath` writes a rotating log file capped at 10 MB, with up to 5 compressed backups retained for up to 30 days. An empty `CURATEBRR__LOG_PATH` selects standard output even when the file sets a log path. `logLevel` accepts `ERROR`, `WARN`, `INFO`, `DEBUG` or `TRACE` in any case; other values are rejected at startup. Empty host or port values are rejected; ports must be between 1 and 65535. Log and migration timestamps use UTC. The HTTP contract is in [docs/openapi.yaml](docs/openapi.yaml).

To build and run the container locally:

```sh
docker build -t curatebrr:dev .
docker volume create curatebrr-config
docker run --rm -p 127.0.0.1:7477:7477 -v curatebrr-config:/config curatebrr:dev
```

Docker uses `/config` directly and listens on `0.0.0.0:7477` inside the container. Persist `/config` to retain config and database. `/health` returns the build version along with `status: "ok"`.

CI runs Go lint/tests and frontend lint/typecheck/tests/build on pushes and pull requests. CI runs no browser tests; the builder runs the browser regression lane (`web/e2e/auth.mjs`, `web/e2e/ui.mjs`) through the `verify-curatebrr` skill. It also validates GoReleaser and builds a snapshot binary and OCI image with version `0.0.0-ci`. The image runs inside the isolated job container; CI checks its `/health` version and serves a built JavaScript asset from the embedded UI. Snapshot proof is uploaded as the `release-snapshot-*` artifact.

On a pull request every job checks out the pull request head, so a passing run proves that exact tree. A newer push to a pull request cancels its older CI run. On a push to `develop` or `main`, CI first looks for an earlier passing run of the same tree: the pull request head a squash merge came from, or the `develop` commit a release fast-forwarded `main` to. When it finds one, it links that run in the job summary and skips the other jobs. If `develop` moved after the pull request's last run, the trees differ and CI runs in full. The Go test and lint jobs restore Go build, module and golangci-lint caches keyed by `go.sum`. Compiled packages and golangci-lint's per-file analysis are reused, keyed by content; `go test -count=1` still runs every test. A pull request can read only its own caches and `develop`'s, so a push to `develop` also runs CI in full when `develop` has no Go cache for the current `go.sum`. CI artifacts are kept for 7 days. On a pull request, the snapshot image job runs only when a packaging file listed in `.github/packaging-paths` changed; pushes that run CI always include it.

### Build runners

CI and releases use GitHub-hosted Ubuntu runners. Both workflows build images with a separate rootless BuildKit daemon inside the job container. It pulls the base image from Docker Hub unless you configure `BUILDKIT_DOCKER_HUB_MIRROR`.

## Releases

Pushing a `v*` tag runs `.github/workflows/release.yml`. The frontend builds before publication credentials are loaded. GoReleaser builds the Linux amd64 binary with the frontend embedded, CGO disabled, `-trimpath`, and version/commit/date linker flags. The setup action selects the binary-only release Dockerfile, which packages that compiled binary as `ghcr.io/curatebrr/curatebrr:<tag>`. Stable tags also update `:latest`; prereleases do not. The workflow uses only `GITHUB_TOKEN` to publish the image and a GitHub release containing the binary archive and checksums.

A dependent job with read-only package access resolves the published tag's registry digest, cross-checks it against `dist/artifacts.json`, and pulls the image by that digest. It runs the same rootless health and embedded UI proof as snapshot CI, expects the tag as the version, and checks CGO and trimpath settings on both binaries. The `release-health-<tag>` artifact records the source digest, health response, compiler settings and container log. The release proof requires `/health` of the pulled image to report the exact tag (verified in CI, not on a production host).

After merging into `develop`, fast-forward `main` from a clean checkout:

```sh
git fetch origin --prune --tags
git switch main
git merge --ff-only origin/main
git merge --ff-only origin/develop
git push origin main
git rev-parse HEAD
```

Wait for the CI run on `main` at that exact commit to pass. Set `commit` to the tested SHA and `tag` to an unused version starting with `v`. Push the annotated tag to start the release.

```sh
git tag -a "$tag" "$commit" -m "curatebrr $tag"
git push origin "refs/tags/$tag"
```

Check that all three Release jobs pass, including the health check on the published image. Review the generated changelog on [GitHub Releases](https://github.com/curatebrr/curatebrr/releases) and add installation or upgrade notes there. Tagging publishes the release. Deployment is a separate step.

## License

GPL-2.0-or-later, matching the autobrr projects. See [LICENSE](LICENSE).

## Confirmation passes

**Upgrading with Plex video confirmations.** Older versions could confirm two zero sizes or report a mismatch when only one side supplied a size. Those results now show Unknown until fresh evidence establishes the current file. The upgrade keeps the original receipts and sends no refresh or Discord notice.

When a path is present but its size is missing or zero, Plex, Jellyfin and Emby leave the check on its existing schedule. That reading alone triggers no retry, mismatch or notice. A missing path or two different positive sizes still count as a difference.

`GET /api/activity?since=<RFC3339 timestamp>&state=confirmed` reads stored arr titles and confirmations using the same API key or session authentication as the rest of the API. It returns movies and episode files first confirmed on Silo strictly after the cutoff, including titles managed directly in Radarr or Sonarr without a curatebrr request. Episodes are grouped by series and season and named by their Sonarr episode file. Each file keeps its first confirmation time, so a new delivery into a season folder does not re-report earlier episodes, and neither does a re-confirmed movie file with unchanged path and size. Imports and stale evidence do not count; a later Silo health failure does not hide an earlier confirmation. This is a current-state digest, so superseded or removed files and catalog agreement without a retained completion time are excluded. Each movie and series includes `mediaServers` with the connection ID, name, kind and credential-free public URL for media servers where stored observations or catalog agreement show the title. Plex links require stored evidence. Arr links use saved title metadata with the current connection and omit credentials.

The response always includes `movies`, `episodes`, `albums` and `unavailable`. `albums` lists release groups first confirmed on Plex strictly after the cutoff, grouped by Lidarr connection and release-group MBID. Each entry has `connectionId`, `identity`, `title`, `artist` with `identity` and `name`, `arrUrl`, the earliest `confirmedAt`, and all confirming `mediaServers`. Removed or replaced Lidarr connections and changed server revisions invalidate their evidence. `unavailable` is empty. Album media servers include a local `nativeUrl` when their confirming library is stored. Rows confirmed before this change carry no native link. Following an album link uses its stored Plex GUID or repeats the confirming title or artist query with its saved release aliases and redirects in two Plex requests. If a stored GUID no longer resolves, the fallback costs one extra request and heals the stored row. Older confirmations without a query route keep the title query. Each video media server includes a local `nativeUrl` when the title's selected library is known. Following it resolves the title live and redirects to Plex or Silo. Digest link resolution does not persist Plex ratingKeys; the recorder keeps them in open streams and Plex play native IDs. Arr polling retains title slugs and each Sonarr episode file's season and name, from the episode-file read it already makes, in `arr_titles.activity_metadata`; existing titles acquire this metadata on their next poll. The additive migration is needed because the previous snapshot retained only file paths and sizes, which cannot group episodes by season without a request row. See `docs/openapi.yaml` for the response contract. The digest adds no outbound calls or notifications.

The Activity screen's existing list response lives at `GET /api/ui/activity`; its handler, filters and display are unchanged. Event details remain at `/api/activity/{id}/events`. The digest owns `/api/activity`, including the 400 response when `since` is missing, with no fallback to the screen list.

Dispatched Radarr/Sonarr refreshes retain per-title, folder and media-server observations in SQLite. Passes run hourly, including a due-work check on startup. Set `passInterval = "2h"` in config.toml or `CURATEBRR__PASS_INTERVAL=2h` to change the cadence. A refresh is eligible for confirmation once it is one hour old. Music refreshes never enter these passes; Lidarr imports get album confirmation instead (see above).

Passes read the selected server again. Imports require the current path and matching positive size on Plex, Jellyfin and Emby. Path presence is enough on Silo. Removals require absence of the old path, and renames require the new path present and the old path gone. An unreadable response or unavailable anchor leaves the observation unchanged. A first readable miss queues one targeted retry through the existing durable held-refresh path. The next readable miss persists a mismatch and calls the existing Discord notifier. No mismatch can occur before two hours after the first refresh.

A deleted folder whose Silo refresh returns path not found receives no further refresh. Its first readable pass after the next 05:00 boundary in the configured `timeZone` checks whether Silo still lists the old file, subject to the same two-hour minimum for mismatch. The default time zone is `Local`; SQLite stores timestamps in UTC. A confirmed title removal keeps a `deleted` observation and its event log, and stops entering passes. `internal/store/confirmation.go` documents the plain record shape for library state and UI callers.

A confirmation without any known current or removed path, or a removal without a known removed path, is dropped with one logged reason. It cannot establish agreement or a mismatch and sends no retry. New activity for that title can still create a checkable confirmation.

Retry reservation and its held delivery commit together. An unavailable anchor or failed transport retains that delivery across restart. Completion records the timestamp of the pass that queued the retry, so the next hourly pass can judge it despite ordinary API or storage latency. After a Silo 429 wait, the successful retry uses its recovery dispatch time, so rejection cannot consume its one-hour confirmation grace. This also applies when a rate-limited confirmation read delayed the dispatch. Refresh retries recheck folder activity, connection revision and availability before sending another request. A held retry recovered later uses its recovery dispatch's timestamp and waits one hour from then. A rename's old-folder 400 falls back to the new folder; a persisted accepted retry receipt lets that fallback share the new folder's own retry without sending it twice. As with initial dispatch, a crash after upstream acceptance but before saving the receipt can repeat a delivery because HTTP and SQLite cannot commit together. New folder activity supersedes older observations through revision checks and receives its own quiet period. Discord delivery errors are reported; the notifier does not automatically retry failed messages.

## Library state and daily compare

The daily compare reads every Radarr and Sonarr title's current files, then reads path and size from each media server's selected video libraries through its API. It stores a per-server, per-library snapshot in SQLite. Music and Lidarr are excluded. No compare walks storage or requests a library scan.

Set `compareTime = "06:00"` and `timeZone = "America/New_York"` in config.toml, or use `CURATEBRR__COMPARE_TIME` and `CURATEBRR__TIME_ZONE`. The default time zone is `Local`, the application's local zone. UTC timestamps are stored independently of the local schedule. Configured times in the half-open interval 02:00 through 04:59 are rejected. The scheduler pauses during that window, and cancels an unfinished compare when 02:00 arrives. Unfinished first and scheduled compares are retried after 05:00. This fixed window leaves time for a daily library scan. Silo controls its own scan schedule. If you rely on that scan for deletions, check that it finishes before 05:00 in the configured time zone.

Authenticated `POST /api/compare` queues a check now and returns 202. It returns 409 during 02:00-05:00 in the configured zone. Repeated requests coalesce while waiting. Check now runs independently of that day's scheduled compare. Adding a media server wakes its first compare; startup and the minute scheduler also resume unfinished compares and discover completed arr backfills.

A new server's first compare, and a compare after a new arr import, save differences as the existing mismatch records and send one first-run summary per Discord connection. They queue no refreshes. Summary counts are files agreeing, missing on the server, differing in size, and unknown to the arrs, with at most 20 examples and the existing Mismatches pointer. Summary data and successful delivery receipts survive restart. As with other Discord notifications, an accepted POST whose response or local receipt is lost can repeat because Discord and SQLite cannot commit together.

Later differences enter the existing quiet period, targeted refresh, hourly pass, retry and mismatch flow. For a file unknown to the arrs, passes check whether that path remains in the media server catalog after its targeted refresh. Native Silo IDs support these title-specific reads; Plex uses paths, never persisted ratingKeys. A failed or partial catalog read leaves the previous snapshot and progress intact. Connection edits and concurrent arr inventory changes invalidate an older compare instead of committing its results. Removing a server cascades its file state and summaries.

## Playback history

curatebrr reads each Silo connection's ended plays on startup and every five minutes. Change `watchPollInterval` in config.toml or `CURATEBRR__WATCH_POLL_INTERVAL` to adjust the interval. The first sync reads the whole history in pages of 200, Silo's maximum. Later syncs overlap the stored cursor by ten minutes and upsert by the media server's identity and session ID. A different Silo installation starts its own history; existing plays stay stored.

Silo's history capability controls availability. Older builds without that endpoint are supported when their history endpoint works. Unknown measures remain null, and only Silo's completion flag marks a Silo play complete. The authenticated `GET /api/plays` reads stored plays, newest first, with `limit` and an opaque `before` cursor. See [the API contract](docs/openapi.yaml). Watch tracking stores Silo history, records Plex streams, and imports older Tautulli plays through Connections. The Playing page shows what streams now and, below it, History: every stored play newest first, grouped by day, with filters for viewer or person, media server, media type, date range, title and a title search. History shows the time played alongside the runtime for music and video. Expand a play to see **Play duration**, paused time and final position. The **Completed** badge reflects the recorded result, even if the final position differs. Video plays under two minutes are hidden until you choose to show them, and fields a media server did not report show as Unknown. `GET /api/plays` takes the same filters. Routine watch polls log at debug level, which the default `INFO` log level hides; a connection's first failure logs a warning, and its recovery logs once at info. A poll cut short by shutdown is not logged.

With all groups and options enabled, Home at `/` shows Now playing, Recently added, Plays for the last week or month (month by default) from the same counts as Play stats, New and trending, and Recently played. Recently added lists the 20 newest additions across selected Plex and Silo libraries, with All, Movies, TV and Music filters. Movies link to the movie, episodes to the series and albums to the artist when matched. Music lists Plex albums. Silo’s native catalog cannot list albums by date added.

At startup and every `watchPollInterval`, curatebrr fills missing play libraries from the server that recorded the play. It reads Plex items in batches by rating key. For Silo it matches each catalog item's folders and file paths to the saved library roots. A moved item takes its current library. Removed items and ambiguous paths stay unknown. A new play of a missing item, a connection edit or a restart lets curatebrr look for it again. Play stats uses the latest library names read from each server, even for older plays.

Play stats covers one period for the whole page (7, 30 or 90 days, 1 year or all time): tiles, leaderboards, an over-time chart you can group, show as plays or play duration and split, top titles and viewers, and plays by hour, weekday, platform and play method. The leaderboards show the top five movies, shows, artists and libraries by plays or play duration. Popularity counts distinct people, even when you choose duration. The stream tile includes separate peaks for direct play and transcoding. Track plays count behind the media type filter. Like History, Play stats leaves out video plays under two minutes.

Now playing, Recently played, History, individual plays on title pages and the latest viewer on a request show the linked curatebrr username. Without a link they show the username from the media server. Unlinking restores that name even on older plays. A manually grouped person still has one summary row under the name the owner chose.

A person joins viewers across Plex and Silo so Play stats, Home and History count them once. Linking your own Plex account and Silo profiles from Account forms your person (see Sign-in and connections); the owner can also join and separate viewers through `/api/people`. Users lists the people linked by sign-in. Joining or separating never changes a stored play.

Add a Tautulli connection and choose **Import history** to bring older Plex plays into the same list. Imports reconcile source pages after interruptions and support **Run again** without duplicating plays. See [the Tautulli import reference](docs/tautulli-import.md).

Plex streams are polled every ten seconds with the connection owner's token, including shared viewers. Change `watchPlexPollInterval` or `CURATEBRR__WATCH_PLEX_POLL_INTERVAL` to adjust this interval. Open streams survive restarts. Plexamp streams without `Session.id` receive a unique identity on first observation, stored with the open stream and reused across polls and restarts. A supplied `Session.id` is used when opening a stream; later Session changes keep the stored identity. A different known `Player.machineIdentifier` on the same session key starts a separate stream. Open streams with no stored player identifier keep matching until a player is reported. Sessionless streams use `Player.local` for location and `Player.address` for the client IP when reported; absent details remain Unknown. A stream ends after two successful polls without it, or when Plex reports it stopped. Its play ends at the last observed position and time; failed polls leave streams untouched. Track changes in Plexamp create separate plays. First-seen starts and last-seen ends have a poll-interval uncertainty. A first offset within the poll interval plus one second is credited as a new play from position zero; larger offsets are resumes. One connection records each Plex installation: the lowest connection ID that reports that machine identifier. Other connections store a duplicate status, which no screen shows yet. Identity is read on startup, connection save, recovery after a failed poll, and hourly; cached title identity is limited to 512 entries and expires after three hours. Progress samples measure play duration, with forward seeks capped at elapsed wall time. Completion comes from Plex's per-account view history for that item and viewer within the play window plus two minutes, never from its position or the owner's item metadata. Only the stream's item metadata and an episode's series metadata are read; recording never scans a library.
