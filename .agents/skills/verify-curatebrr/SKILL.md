---
name: verify-curatebrr
description: Launch and drive the real curatebrr binary (Go server with embedded React web UI) in an isolated, seeded instance against a loopback stub of Silo, Plex, Jellyfin, Emby, the arrs and Discord, then capture screenshots, API state and upstream side effects as proof. Use to prove a web UI or API change works in the running app, to reproduce a UI bug, or to run the browser regression lane.
---

# Verify curatebrr

curatebrr is one Go binary that serves `/api`, `/auth`, `/health` and the embedded web UI. The user touches the web UI (desktop first at 1440px and 1280px, then 768px and 390px). Integrations use the same `/api` with an `X-API-Key`. The `healthcheck` command probes the same configured path as `serve` and requires healthy JSON.

Two lanes, both real binary plus headless Chromium:

- **Live lane** (`scripts/verify.mjs`): one long-lived instance per checkout that you drive with short journey files. Use it to prove a change or chase a bug.
- **Regression lane** (`web/e2e/auth.mjs`, `web/e2e/ui.mjs`): broad acceptance scripts that CI does not run; the builder runs them as part of proving a change. Use it before handing work back when your change touches sign-in, requests, connections or anything the feature map marks "regression lane".

All paths below are relative to the repository root. `V=.agents/skills/verify-curatebrr/scripts/verify.mjs`.

## Requirements

Use a development machine with disposable test data. The live helper needs Linux with `/proc` and `ss`. The regression lane also runs on macOS. All media paths in the fixtures belong to the test servers. You do not need to mount a library.

## Launch

1. One-time per machine, install the pinned Playwright into a tool cache outside the repo:

   ```sh
   npm install --prefix ~/.cache/curatebrr-verify/playwright --no-package-lock playwright@1.58.2
   ~/.cache/curatebrr-verify/playwright/node_modules/.bin/playwright install chromium-headless-shell
   ```

   Needs Go (1.27.3 or newer), Node 24 and pnpm as pinned in `web/package.json`. `PLAYWRIGHT_MODULE` overrides the module path.

2. Start the instance:

   ```sh
   node $V start              # make build, seed, launch; about 15s
   node $V start --no-build   # reuse bin/curatebrr when you have not changed code
   node $V start --anchor     # opt into a scratch storage marker
   node $V start --empty      # first-run state: no owner, no connections, no seed
   node $V start --play-libraries   # seed plays missing their libraries before startup, then drive play-libraries
   node $V start --tmdb       # also fake api.themoviedb.org, so discovery has trending rows
   node $V start --plex-tv    # also fake plex.tv, for Plex PIN linking and sign-in
   ```

   `start` runs `make build`, copies `bin/curatebrr` into a fresh scratch dir, starts the upstream stub on a random loopback port, seeds the DB through `web/e2e/fixture_test.go` (`TestUIFixture`, seed mode, the same seed the regression lane uses), creates a storage anchor only with `--anchor`, and launches `curatebrr --config-dir <scratch> serve` on a random loopback port. Migrations run on boot.

   The app, fixtures and restart helpers share the `scratch` path in `.evidence/verify/instance.json`. With no explicit `TMPDIR`, `start` prefers executable tmpfs at `/dev/shm` when memory and space permit. Otherwise it uses the normal temporary directory. Run `TMPDIR=/tmp node $V start` to use `/tmp`. Evidence stays in the checkout.

   Ready means the last line reads `READY http://127.0.0.1:<port>`. Before printing it, `start` waits for `/health` and then for a real `POST /auth/sign-in` as `owner` to return 200 (or, with `--empty`, for `/auth/status` to report `setupRequired`). A non-zero exit means start failed and already cleaned up after itself.

   The seeded owner is `owner` / `test-only-owner-password`. The instance runs with arr polls and passes every 24h and the daily compare at 23:59 in a zone where it is about noon, so background work does not fire mid-run. It also points `HTTPS_PROXY` and `HTTP_PROXY` at a dead loopback port, so any call to the internet (plex.tv, TMDB, MusicBrainz) fails fast instead of leaving the machine. With `--tmdb`, `HTTPS_PROXY` is instead the stub's CONNECT proxy, which hands only `api.themoviedb.org` to a TLS fake (a one-day self-signed certificate in the scratch dir, trusted through `SSL_CERT_FILE`) and refuses every other host; TMDB requests show in the stub log under `/tmdb`. `--plex-tv` hands `plex.tv` to the same TLS fake, under `/plextv`; the flags combine.

Isolation: one instance per checkout. A second `start` refuses while one runs. Separate worktrees get separate instances, ports, scratch dirs and evidence, so they can run side by side. Never drive a curatebrr you did not start (for example a user's instance on port 7477).

## Saved feature choices

Use [Runtime gates](features/runtime.md) for saved combinations and in-flight pause across restart. Use [Group settings](features/groups.md) for the chooser, mixed uses, independent recording, source settings and cross-tab changes.

## Feature settings upgrade

Use [Outside sources](features/sources.md) to run `drive sources` with bundled fixture keys and check server and browser traffic for all seven switches.

Use [Group settings](features/groups.md) to run `start --empty --tmdb --upgrade-from <pre-0052 binary>`, then doctor and `drive groups`. The setup journey saves connections through the old UI. Check each landing and its network reads. On separate fresh and seeded instances run `drive activation` to exercise the chooser and all eight combinations.

## Owner upgrade

Save the develop binary before editing. With no live instance running, build the candidate and run the following from the repository root. Use the same nginx prerequisites as Runtime subpaths.

```sh
go test ./cmd/curatebrr ./internal/auth -run 'TestRouteTableRequiresOwner|TestLosingOwnerRole' -count=1 -v
python3 .agents/skills/verify-curatebrr/scripts/owner-access.py /path/to/develop-binary bin/curatebrr
```

The script creates the owner, issues a key and links the fake plex.tv account on develop. It runs the candidate twice on that same database at root, then repeats on a fresh database behind Swizzin at `/curatebrr/`. Each launch checks that setup stays closed, the old password session and key work, and the key cannot manage linked accounts. A fresh Plex sign-in after upgrade must survive restart.

## Runtime subpaths

Use a fresh seeded instance for each case. Build once with `make build`, then repeat with no extra arguments, with `--base-url /curatebrr/ --swizzin`, and with `--base-url /apps/curatebrr/ --swizzin`. The HTTPS cases need OpenSSL and nginx with SSL and Basic auth support. Set `NGINX_BINARY` if nginx is outside PATH. Use only a disposable loopback instance. The helper creates its own short-lived certificate, password file and per-user upstream.

```sh
node "$V" start --no-build --base-url /curatebrr/ --swizzin
node "$V" doctor
node "$V" drive base-url
node "$V" fixture digest-native-links
node "$V" drive digest-native-links
node "$V" stop
```

Keep this order. The digest fixture replaces the mismatch state used to prove live events. Compare the binary SHA-256 in each instance record before stopping. The journey checks the browser origin, cookie scope, sign-out, deep-link return, assets, live reread and webhook delivery. The proxy refuses the arr password. Only the correct independent credentials work on the prefixed loopback webhook. The digest journey follows the prefixed links to the Plex and Silo stubs. Other journeys with literal root URLs still require root. In new journeys use `appURL` for app paths, `origin` for browser-origin checks and server-issued paths, and `localURL` for loopback delivery.

## Doctor

Run it first, and whenever anything looks off:

```sh
node $V doctor
```

Read-only: it sends only GETs and creates no session. It checks that the recorded curatebrr and stub PIDs are the processes `start` launched (same kernel start time, and a command line naming this run's scratch dir), that `ss` shows that PID holding the port, `/health` is `ok`, the running binary was built from HEAD (read from its embedded `vcs.revision`) and `bin/curatebrr` was not rebuilt since start (either means stop and start with a build), `/auth/status` reports whether setup is open and a seeded instance has setup closed, the stub answers, and the stub has seen no request it has no route for. Exit 0 means every line is `OK`.

On a seeded instance, `start` verifies the owner password through the API. `start --empty` checks that setup is open without testing a password. `drive` uses the browser form to create the owner if setup is open or sign in if setup is closed.

## Drive

A journey is an ES module whose default export receives the harness:

```js
export default async function ({ page, context, origin, capture, navigate, api, upstream, assert, wait, until }) { ... }
```

```sh
node $V drive mismatches-refresh          # a file in journeys/
node $V drive path/to/my-journey.mjs      # your own file, any path
```

`drive` launches headless Chromium (dark, 390x844), opens the instance, signs in through the real form (or completes first-run setup on an `--empty` instance), waits for the chooser or the enabled landing page, then calls the journey.

- `navigate("Mismatches")` uses the sidebar or, below 651px, a matching bottom tab for Home, Discover, Requests, Play stats and Activity, otherwise `More` then the drawer link. Names: Home, Activity, Mismatches, Media servers, Connections, Discover, Search, Requests, Playing, Play stats, Users, Account.
- `capture(label, expected, locator?, mask?)` writes a numbered PNG (full page, or the locator) and records the viewport; horizontal overflow becomes a `WARN`. Pass locators in `mask` to black out secrets such as the API key textbox.
- `api(method, path, body?)` calls the app with the browser's session: `{ status, json, text }`. Use it to read stored state after a UI action, never to perform the action under test.
- `upstream.requests()` returns stub requests since the drive began: `{ method, path, query, body, status, unexpected, hasCredential }`. This is how you prove side effects such as "exactly one Silo scan for this folder".
- `upstream.route("POST /silo/api/v2/scan", 403, { error: "x" })` overrides a stub answer (a trailing `*` makes it a prefix); `upstream.clearRoutes()` resets.

Run `page.goto("about:blank")` before you record browser requests or count stub requests for a "no reads" or exact-count check. An open page rereads on live updates and keeps the server polling Silo sessions. Plex polls and a Silo read already under way continue after the page closes, so match the stub paths you care about instead of a total.

Stable handles: accessible roles and names (`getByRole("button", { name: "Refresh now", exact: true })`, `getByLabel("Search titles")`), heading names, and these layout classes the regression lane also relies on: `.activityrow`, `.mismatch`, `.servercard`, `.connectionrow`. Avoid coordinates and tab order.

Shape state while the instance runs:

```sh
node $V fixture quiet-held "/server/library/Movies/Manual Held Proof"   # a held refresh on healthy Silo, ready to send
node $V fixture digest-native-links                                # confirmed movie with both Plex and Silo digest links
node $V fixture missed-refresh                                     # the same movie, still missing on Silo and Plex after its refresh
node $V fixture managed-title                                       # Existing movie (tmdb:70001) managed by Radarr, matched on Silo and a new Plex Video connection
node $V fixture token-rotation                                      # confirmed movie, episodes and album for token-rotation API acceptance
node $V fixture album-import                                        # Refreshes alone with confirmation on Music imports and Plex Albums
node $V fixture title-watch                                         # plays across Silo, Plex Video and Plex Music for a movie, a series and an artist; run managed-title first
node $V fixture watching                                            # Plex at the scripted /plex-watch stub and a month of plays for History
node $V fixture people                                              # after watching: one play by a second Silo profile named " SOREN "
node $V route "GET /radarr/api/v3/movie/lookup" 200 '[{"tmdbId":17431,"title":"Moon","year":2009,"titleSlug":"moon-17431"}]'
node $V route --list | --clear
node $V requests                                                    # every stub request so far, as JSON
```

The stub serves the seed's connections at `<stub>/silo`, `/plex-down` (always 503: the seeded Plex Music outage), `/radarr`, `/sonarr`, `/lidarr` and `/discord/api/webhooks/fixture/token`. Defaults are deliberately thin: arr lookups return `[]` except `Existing movie` / `tmdb:70001`, Silo's catalog and admin sessions are empty, scans return 202, and `/plex-video` answers for the managed-title fixture. Anything else returns 404 and is flagged `unexpected`; add a `route` when your journey needs it.

For linked accounts, the stub's plex.tv PIN 4242 (`VERIFYPIN`) and Silo pairing (`verify-device-code`, code `4821 7730`, used only to link the Silo account; Silo sign-in uses Quick Connect, see `journeys/silo-sign-in.mjs`) stay pending until a route approves them: route `GET /plextv/api/v2/pins/4242` to an `authToken`, or `POST /silo/api/v2/auth/device/poll` to `approved` with `access_token` `verify-paired-token`. The plex.tv account is Soren (9001), owning the watching fixture's Plex server; the paired Silo token reads Soren's three profiles, and the revocations, `POST /silo/api/v2/auth/logout` and `DELETE /plextv/api/v2/users/signout`, answer 204 only for the token the approval issued (401 otherwise).

Regression lane (about 6s and 80s):

```sh
make build
export CURATEBRR_BINARY=$PWD/bin/curatebrr PLAYWRIGHT_MODULE=$HOME/.cache/curatebrr-verify/playwright/node_modules/playwright
node web/e2e/auth.mjs
CURATEBRR_TEST_REVISION=$(git rev-parse HEAD) node web/e2e/ui.mjs
```

These scripts own their own instances, fakes (including TLS fakes for plex.tv and TMDB) and cleanup. `ui.mjs` prints `PHASE` lines and ends `finished: PASSED`; `auth.mjs` ends with a `PASS:` line.

## Evidence

Proof standards:

- Drive the real user path in the UI. Do not substitute an API call or a fixture for the action under test; use `api` and `upstream` only to observe.
- Capture the action and the resulting state: before, during (dialog, pending) and after, at 390px, plus 1440px when layout matters.
- Verify side effects alongside the screen: the stub request that the action sent (or did not send), and the stored state through `api` or after a reload.
- The upstream stub stands in only for Silo, Plex, the arrs and Discord, which sit behind real HTTP clients in production. Never stub curatebrr's own `/api` or `/auth` for a proof.
- A "read-only" action (Check now, Test connection) is proven by observing that no write reached the stub, not by its label.

Where it goes:

- Live lane: `.evidence/verify/<start-time>-<sha>/<drive-time>-<journey>/` holds numbered PNGs and `report.json` (status, revision, dirty flag, captures with their expected state, warnings, browser errors, every stub request during the drive), plus `failure.png` and `failure-dom.html` on failure. `stop` adds the instance's `app.log` and `upstream-requests.jsonl` one level up, with the owner password redacted.
- Regression lane: `.evidence/auth/` and `.evidence/ui/` (`report.json`, `progress.json`, PNGs, `app.log`). Each run overwrites them; copy them aside if you need two runs.
- Instances started by `start` and the watch proof's restart run with `CURATEBRR__LOG_LEVEL=DEBUG`, so `app.log` keeps routine debug lines such as each `Watch poll`. The product default is `INFO`.

`.evidence/` is gitignored. Cite the PNG and `report.json` paths in your handback.

## Cleanup

```sh
node $V stop
```

Stops only the two processes `start` launched, identified by PID, kernel start time and this run's scratch dir in the command line, so a reused PID is never signalled (SIGTERM, then SIGKILL after 5s if it is still ours), copies logs into the evidence dir, removes the scratch dir and the instance record. Evidence stays. Run it after every failed iteration too. Never `pkill curatebrr` or kill by name: the user may run their own.

If an earlier `start` or instance died (crash, killed terminal, interrupted seed), the next `start` finds the record, stops any of its processes that survive, archives their logs into that run's evidence dir and removes the old scratch dir before starting fresh.

## Helpers

- `scripts/verify.mjs`: `start [--empty] [--no-build] [--tmdb] [--plex-tv] [--play-libraries]`, `doctor`, `drive <journey>`, `fixture <mode> [folder]`, `route "METHOD /path" <status> [json] | --list | --clear`, `requests`, `stop`. Run with `node`.
- `journeys/profile-sign-in.mjs` runs on a fresh `start --empty` at root and again under `--swizzin --base-url /curatebrr/`. It uses disposable loopback Jellyfin and Emby responses to verify owner configuration, a long international label, HTTP warnings, requester links, sign-in, local role and unlink at both widths. Each run owns and stops its temporary upstream. Stop the instance before repeating.
- `journeys/silo-sign-in.mjs` needs a real Silo, never the stub: start a fresh one with `journeys/silo-sign-in.compose.yml` (its header has the commands), then a fresh `start --empty`, exporting `SILO_SECRET_KEY` in the same shell that later takes Silo down. It sets that Silo up through Silo's own API and proves Sign in with Silo end to end: the Public URL and HTTP refusals, over HTTP, Sign in with Silo and the warning's Continue opening Silo's `/activate` page with the code filled in (the web tests cover the one-click HTTPS start), the owner PIN rule, requester and owner sign-in for 30 days, refusal of an unlinked profile, the blocked-window fallback, and an empty `jellycompat_sessions` table after every approval. Take the stack down afterwards.
- `journeys/home.mjs`: Home after sign-in and at `/`, Activity navigation, active entries, one cold read per Home section after the session check and one owner feed at both widths.
- `journeys/home-dashboard.mjs`: Home's five rows, edge states, Week and Month, live streams and every link; run on a fresh `start --tmdb`.
- `journeys/recently-added.mjs`: Home additions from four libraries, type filters, title links, a failed read and Retry at both widths. On a fresh `start --tmdb`, run `fixture watching` then `fixture managed-title` first.
- `journeys/smoke.mjs`: every screen at 390px, 768px and 1440px on the seed.
- `journeys/phone-first.mjs`: 390px text floor, 16px form fields, no overflow, editor footers in view, the More drawer's attention counts and Sign out, skip link, and the desktop sidebar’s top collapse and expand controls, focus and tablet resize on the seed.
- `journeys/owner-live.mjs` checks terminal and native reconnects, a live Activity update, saved movie bookmarks and Back across two tabs at four widths. Follow [Group settings](features/groups.md) for the seed.
- `journeys/routing.mjs` checks saved routes and collection previews. Use a fresh `start --tmdb` for each run. Repeat with `MISSING_SEQUEL_POSTER=1 node "$V" drive routing` to exercise the poster fallback.
- For worker shutdown run `node "$V" start --quiet-period 400ms`, then `doctor`, `fixture managed-title`, `drive shutdown`, `doctor` and `stop`. Check SIGTERM and two restarts with pending work, a held retry, active playback and open events.
- `journeys/setup-and-session.mjs` checks incomplete, disabled and unavailable pages, and the return path after a session expires, at three widths on a fresh seed.
- `journeys/sign-out.mjs` checks where signing out ends at three widths: sign-in, an outage, and a session for the same or a different person that returns while the page says Closing session.
- `journeys/runtime.mjs` checks group and option gates, per-connection choices and a clean restart after a mid-call pause.
- `journeys/mismatches-refresh.mjs`: rejected refresh, one targeted Silo scan, read-only Check now.
- `journeys/mismatch-found.mjs`: a refreshed title still missing on Silo and Plex leaves Mismatches once Check now finds its file, with no refresh sent; run `fixture missed-refresh` first on a fresh seed.
- `journeys/confirmed-gone.mjs`: a confirmed title shows Unknown once Check now finds its file on neither the media servers nor Radarr, then Confirmed when it returns, with no refresh sent; run `fixture digest-native-links` first on a fresh seed.
- `journeys/empty-answer.mjs`: Silo and Plex Video, then Radarr, answer without listing a file. Statuses stay, Mismatches names each empty list and no refresh is sent. A normal answer clears the notice and refreshes only the movie that is really missing. Start with `--quiet-period 5s`, then run `fixture digest-native-links` on a fresh seed.
- `journeys/report-only-miss.mjs`: a confirmed file that disappears and returns in Report only, with no refresh sent; run `fixture digest-native-links` first on a fresh seed.
- `journeys/libraries.mjs` checks selected library counts, Retry, Unknown, cache reuse and an empty selection. Run `fixture libraries` first on a fresh seed. It connects Plex music and TV beside Silo movies and TV. The stub answers Plex section totals only for the matching type, start 0 and size 0. Silo catalog totals require the matching library and type, `limit=1` and `skip_total=false`.
- `journeys/held-refresh.mjs`: Media servers held send; run `fixture quiet-held` first.
- `journeys/title-page.mjs`: Search to a managed movie's title page; run `fixture managed-title` first.
- `journeys/activity.mjs`: Activity rows, held link, filters, event log and Lidarr receipt on the seed.
- `journeys/digest-native-links.mjs`: the Activity digest's Silo and Plex links redirect to each server's native page with no upstream call; run `fixture digest-native-links` first.
- `journeys/digest-links.mjs`: API-only token rotation on both digest servers, then the issued links still redirect; run `fixture digest-native-links` first.
- `journeys/discord-replacement.mjs`: API-only Discord webhook replacement during the seeded Plex Music outage.
- `journeys/token-rotation.mjs`: API-only token edits on Silo, Plex video and Plex music, with unchanged digest entries and live redirects before and after. Run `fixture token-rotation` first. The task has no visual change, so this journey takes no screenshots.
- `journeys/album-import.mjs`: Run `start --quiet-period 2s --pass-interval 6s`, `doctor`, `fixture album-import`, `drive album-import`, `doctor` and `stop`. The fixture enables only Refreshes and confirmation for Music imports and Plex Albums before Home loads. Expect one Lidarr scope read, one folder refresh, one filtered album read and one track list. Repeat on a fresh instance with `ALBUM_MISSING=1 node "$V" drive album-import`. One missing track leaves a check due across restart. The next pass reads by exact artist and confirms both tracks without another refresh or scope read. Both runs restart with Playback alone and require the same album cover with three cold Plex reads, zero warm reads and no Lidarr calls. Use `ALBUM_BASELINE=1` separately for a build without album confirmation.
- `journeys/album-owed.mjs`: Run `start --quiet-period 12s`, `doctor`, `fixture album-import`, then `drive album-owed`. It pauses Plex Albums with album work held and counts what each folder gets on resume: none when its owed album was removed, one when it is still there, and one for an album held before Lidarr moved to another address.
- `journeys/title-watch.mjs`: title pages and Watched: one movie from Requests, Search, a direct URL and an old request link; a movie with two plays and a held refresh reason; series episode progress; an artist page with plays by album; Watched no plays, totals unknown and failed; a request awaiting Silo's current-file agreement. Run its header's seed and fixtures first, with `quiet-held` last.
- `journeys/title-watch-person.mjs`: a person on Plex and Silo listed once in Watched with both media servers, 60-second plays left out, the counts matching Play stats and History, and a movie whose only play is short keeping its History link; run it after `title-watch` and `scripts/title-watch-person-seed.py`.
- `journeys/jellyfin.mjs` and `journeys/emby.mjs`: sign-in, library selection, optional mapping, health and permission errors at root and under Swizzin. Seed requests as described in [Connections](features/connections.md). Use only the loopback stub in this journey.
- `journeys/server-sign-in.mjs`: real Jellyfin and Emby from its compose file. Sign-in, every profile's plays, unselected libraries, replaced and supplied logins, refused sign-outs. See [Connections](features/connections.md).
- `journeys/sonarr-poll.mjs` checks Sonarr poll health. Run `node "$V" drive sonarr-poll` on a fresh seeded instance. The open request page shows a missing series without a reload. Connections reports a healthy history read, a 503 outage and recovery. The request keeps its 404 and `/health` stays unchanged.
- `journeys/connections.mjs`: connection tests, Sonarr request defaults, URL change, managed request popup and `Change defaults`; run `fixture managed-title` first.
- `journeys/music-art.mjs` checks distinct artist and album art in Requests, on artist pages, in Play stats, and on live and saved tracks. Use a fresh `start --base-url /curatebrr/ --plex-interval 1s`, then `fixture watching` and `drive music-art`. The fixture serves labelled PNGs from Plex and takes its image endpoints offline before reloading.
- `journeys/watching.mjs`: Playing with 0, 1 and 6 streams, a live pause and stop while viewing details, selection and focus recovery, stream detail, History by viewer and by title, and a Silo outage; run `fixture watching` first.
- `journeys/watching-reads.mjs`: five minutes with two Playing tabs open, then none, counting Silo session reads; run `fixture watching` first.
- `journeys/play-libraries.mjs` checks that startup fills missing Plex and Silo libraries and leaves a removed item unknown. Run on `start --play-libraries`.
- `journeys/observed-sessions.mjs` runs on a fresh seeded instance with `--plex-interval 1s`. Repeat with `--base-url /curatebrr/ --swizzin`. It checks a supplied Jellyfin and Emby credential covering only its own profile, separation, 90% completion, history filters, stats and signed-in requester denial at 390px and 1440px.
- `journeys/watch-stats.mjs`: Play stats through period, group by, show and the Split by menu (keyboard, pointer, an off option, open captures) at 390px and 1440px, options turned off with their reasons, and a filter with no plays; run `fixture watching` first.
- `journeys/account-linking.mjs`: link Plex and two Silo profiles from Account, the Users screen, sign in with Plex while the page offers no Silo sign-in (no Silo connection has sign-in enabled) and a signed-in `/auth/sign-in/silo` answers 409, a refused unlinked Plex account, and unlinking restores every viewer, at 390px and 1440px; run on `start --plex-tv`, then `fixture watching` and `fixture people`.
- `journeys/people.mjs`: a name suggestion that joins nothing, then joining Plex and Silo Soren through the API counts him once in Play stats and History, and separating restores both; run `fixture watching` then `fixture people` first.
- `features/`: the verification map. Read `features/README.md` before driving a feature.

## Playback history proof

The stub serves build-1353's 18-field history and a missing capabilities endpoint. Both published Silo contracts cap pages at 200.

```sh
node .agents/skills/verify-curatebrr/scripts/watch-proof.mjs live bin/curatebrr
node .agents/skills/verify-curatebrr/scripts/watch-proof.mjs perf bin/curatebrr /absolute/path/to/trunk-binary
```

The live proof imports 1,200 plays over six pages, stops only its own app, adds two newer stub plays, restarts with the same database, waits a two-second interval, and reads exactly 1,202 plays through authenticated API pagination. It checks `ended_after` and unknown fields. The performance proof samples `/proc/PID/status` RSS on the trunk idle instance and during a 50,000-play import. It checks all 250 history reads and the committed backfill before stopping. Evidence is under `.evidence/watch/`, with instance logs under `.evidence/verify/`. Both commands stop their instances. Neither needs Chromium because this change has no UI.

## Requests through Watched

On a fresh seeded instance, shape movie and finite-season requests, then drive their stored completed plays through the Requests grid and details:

```sh
node .agents/skills/verify-curatebrr/scripts/verify.mjs start
python3 .agents/skills/verify-curatebrr/scripts/request-watch-seed.py seed
node .agents/skills/verify-curatebrr/scripts/verify.mjs drive request-watch
node .agents/skills/verify-curatebrr/scripts/verify.mjs stop
```

The journey captures before plays, incomplete plays, partial series completion and all requested episodes watched at 390px and 1440px. Movie completion shows the latest of two viewers. A duplicate episode and an episode outside the requested season do not increase the series count. Plays are seeded directly into this isolated store; curatebrr's API and UI remain real.

To compare Requests list p95, retain a develop binary before edits and build the head binary. With no live instance running, pass those two binary paths to `node .agents/skills/verify-curatebrr/scripts/request-watch-perf.mjs <develop-binary> <head-binary>`. It alternates five instances per side, each with the same 100 movie requests, 100 series requests and 100,000 plays, and records 40 authenticated list reads after 10 warmup reads per round. `.evidence/w7-repair/perf.json` contains response checks, CPU time, wall time, load averages, timing spread and the 10% gate verdict. The script owns and stops every instance it starts.

The repair check uses `request-watch-repair` on a fresh `seed` fixture. It captures imported and watched, confirmed and watched, a series with an unknown total and a capped all-watched series at 390px and 1440px. The journey checks every reached acquisition mark stays done when Watched is current. Under sustained above-core-count load, the performance verdict is INCONCLUSIVE unless median app CPU time per request stays within 10% of develop; the coordinator accepted that CPU criterion alongside the alternating p95, wall-time and load measurements for W7.
## Plex recorder proof

Use one instance at a time. The fixture replaces the seeded Plex outage with an authenticated loopback Plex server through the store API.

```sh
node .agents/skills/verify-curatebrr/scripts/plex-proof.mjs perf /absolute/path/to/develop-binary trunk
node .agents/skills/verify-curatebrr/scripts/plex-proof.mjs perf bin/curatebrr recorder
node .agents/skills/verify-curatebrr/scripts/plex-proof.mjs production bin/curatebrr
```

Run the trunk measurement first. Each performance run warms the instance, then measures five minutes at the production ten-second Plex interval. It records session requests, failures, wall time, process CPU time and host load. Above six session reads per minute or one percent CPU fails. CPU is INCONCLUSIVE when load exceeds the core count. This is a threshold check with one run per binary, not a measured speedup.

The production script runs the six-minute stream at the default ten-second cadence, at first-observation phases near 0.5 and 9 seconds. Each has five minutes of progress and a one-minute pause. The second run kills curatebrr during the pause and restarts with the same database. Two more runs repeat both phases with the stub reporting its position only every 15 seconds of play, as Plexamp does, while curatebrr still polls every ten. Each verifies exactly one measured Plex play beside two Silo plays through authenticated `/api/plays`. For runs reporting every poll, watched time must land within 10 seconds of the 300 played. For the 15-second runs it must instead land within 5% of both the 300 played and the play's own position span, as W3 requires. Paused time must land within 10 seconds of 60, and for the 15-second runs watched and paused time together must not exceed the 360 seconds played and paused. The play's end must land within one poll before the track ends. Each report records watched time as a share of the 300 played and of the span. The shared viewer, metadata identity, completion flag and deletion of the open stream are checked. `live BINARY PHASE steady 15` runs one 15-second run alone. Per-phase JSON and `production.json` reports go under `.evidence/plex/` and instance logs under `.evidence/verify/`. No Chromium is needed.

The Plexamp regression proof uses the production Metadata key set without a `Session` object. It runs at the default ten-second cadence, records a simultaneous Session-bearing video, gains, changes and loses `Session.id` mid-stream, restarts curatebrr while the first track is paused, changes tracks, and reuses sessionKey `39` for another viewer after two absent polls. It checks the persisted identity, one completed play per track with the right account and Music library through `/api/plays`, an unchanged earlier play, and zero malformed-stream warnings at DEBUG level before and after restart. Evidence goes to `.evidence/plex/plexamp.json` and the archived instance logs.

```sh
node .agents/skills/verify-curatebrr/scripts/plex-proof.mjs plexamp bin/curatebrr
```

## Tautulli import proof

The stub serves Tautulli `get_server_info` and ungrouped `get_history`, Plex identity, bulk metadata and per-account view history, and Silo import-run records. Tautulli query credentials are redacted in request evidence.

```sh
node .agents/skills/verify-curatebrr/scripts/tautulli-proof.mjs live bin/curatebrr
node .agents/skills/verify-curatebrr/scripts/tautulli-proof.mjs restart bin/curatebrr
node .agents/skills/verify-curatebrr/scripts/tautulli-proof.mjs perf bin/curatebrr
```

Live and restart each read 2,500 rows over three pages, import 2,398 before the stored recorder cutoff, retain two recorder plays and two Silo plays in newest-first `/api/plays`, and prove a repeated import leaves counts unchanged. Restart sends SIGKILL after the first committed page and resumes using the same database. The API proof checks the library on an episode from the matching Plex item. Run again fills the section on a track missing from Plex and keeps its play ID. Performance imports 100,000 rows without recorder data and measures wall time, app CPU time, host load, upstream requests and the busiest ten-second Tautulli window. Reports and raw requests are in `.evidence/tautulli/`. Each command stops only its own instance.

UI proof on a fresh seeded instance: `fixture tautulli`, then `drive tautulli`. It captures idle, failed, running and done imports at 390px and 1440px. Its larger 10,000-row source keeps running visible while preserving the 2,400-row cutoff.
