# curatebrr verification map

This directory is the maintained source for verifying what owners and requesters see and do in the web UI. Read this index before driving the app, then use the matching feature file as the recipe. Harness commands are in `../SKILL.md`; `V=.agents/skills/verify-curatebrr/scripts/verify.mjs`.

## Baseline preconditions

- `node $V start` has printed `READY http://127.0.0.1:<port>` for this checkout, and `node $V doctor` exits 0.
- The instance is seeded by `TestUIFixture` seed mode: owner `owner`, connections Silo (healthy, Movies and TV Shows selected), Plex Music (unhealthy, its upstream always 503), Radarr, Sonarr, Music imports (Lidarr) and Discord; eight video titles in eight refresh states (The Bear waiting, Arrival held, Andor sent, Blade Runner 2049 sent to new location, The Matrix left to Silo's daily scan, Interstellar confirmed, Severance retried, Dune: Part Two mismatch) plus Random Access Memories sent to Plex Music.
- `start --empty` gives first-run state instead: no owner and no connections.
- Never drive an instance this checkout's `start` did not create.

## Driving conventions

- Start each recipe from a fresh `start` unless it says otherwise. Mutations (refresh, held send, Check now, requests) change stored state for later recipes.
- Prefer roles and accessible names (`getByRole`, `getByLabel`) with `exact: true`. The layout classes `.activityrow`, `.mismatch`, `.servercard` and `.connectionrow` are stable because the regression lane relies on them.
- Start at 1440x900 and 1280x900 with both sidebar states. Check 768x900 and 390x844 too.
- Do the action through the UI. Use `api` and `upstream.requests()` only to observe stored state and side effects.
- Wait for headings, dialogs, responses or `until(...)` conditions, never fixed sleeps.

## Proof and skip reporting

- Capture the action and its result: the control before, the dialog or pending state, and the state after.
- Pair every visible result with a side effect: the stub request it sent, or the proof that it sent none, and the stored state read back through `api` or a reload.
- Report the feature file and sub-feature ID with each artifact path.
- When a precondition cannot be met (for example, plex.tv or TMDB in the live lane), report the sub-feature as not exercised with the reason, and run the regression lane if it covers it. Do not claim it through another entry point.

## Feature entry contract

Each feature file starts with an H1 and one paragraph on the user-visible behavior, then exactly four H2s in order: `Sub-features`, `How to get to it (user POV)`, `Driving it with verify.mjs`, `Gotchas`. Keep implementation details out; name user paths, handles, required state and observable proof.

## Features

| Feature | Live journey | Last proven |
| --- | --- | --- |
| [Outside sources](./sources.md) | `journeys/sources.mjs` | live, 2026-12-21 |
| [Group settings](./groups.md) | `journeys/groups-setup.mjs`, `journeys/groups.mjs`, `journeys/activation.mjs`, `journeys/uses.mjs`, `journeys/readiness.mjs`, `journeys/setup-and-session.mjs` | live, 2026-12-22, setup messages and session expiry 2026-12-29 |
| [Feature groups at runtime](./runtime.md) | `journeys/runtime.mjs` | live, 2026-12-21 |
| [Home](./home.md) | `journeys/home-dashboard.mjs`, `journeys/home.mjs`, `journeys/recently-added.mjs` | live, 2026-12-11, Recently added 2026-12-12 |
| [Sign-in and account](./sign-in-and-account.md) | `journeys/base-url.mjs`; `--empty` drive; `journeys/account-linking.mjs`; `journeys/profile-sign-in.mjs`; `journeys/sign-out.mjs`; full flow in `web/e2e/auth.mjs` | subpaths 2026-12-18, live setup, API key, sign-out and wrong password; regression lane, 2026-11-25; linked accounts and Viewers live, 2026-12-11; sign-out endings live, 2026-12-30 |
| [Activity](./activity.md) | `journeys/activity.mjs` | live, 2026-11-30 |
| [Mismatches](./mismatches.md) | `journeys/mismatches-refresh.mjs`, `journeys/report-only-miss.mjs`, `journeys/mismatch-found.mjs`, `journeys/confirmed-gone.mjs`, `journeys/empty-answer.mjs` | live, 2026-12-30 |
| [Media servers](./media-servers.md) | `journeys/portable-storage.mjs`, `journeys/held-refresh.mjs`, `journeys/libraries.mjs` | held refreshes 2026-11-30, libraries 2026-12-12 |
| [Connections](./connections.md) | `journeys/connections.mjs`, `journeys/jellyfin.mjs`, `journeys/emby.mjs`, `journeys/portable-storage.mjs` | Jellyfin and Emby 2026-12-18, live (tests, request defaults, edit link); add and Plex via regression lane, 2026-11-25; live 2026-11-30 |
| [Search, title pages and requests](./search-and-requests.md) | `journeys/household.mjs`, `journeys/title-page.mjs`, `journeys/title-watch.mjs`, `journeys/title-watch-person.mjs`, `journeys/connections.mjs` | title page and managed popup live; new requests, seasons and Discover popup via regression lane, 2026-11-25; live 2026-11-30; Watched with a person live, 2026-12-16 |
| [Playing](./watching.md) | `journeys/watching.mjs`, `journeys/watching-reads.mjs` | live, 2026-12-10 |
| [Play stats](./watch-stats.md) | `journeys/watch-stats.mjs`, `journeys/people.mjs`, `journeys/leaderboards.mjs`, `journeys/play-libraries.mjs` | live, 2026-12-11; leaderboards live, 2026-12-12, missing libraries live, 2026-12-15 |

Not yet mapped: Discover beyond its request popup (`sr-discover-request`; TMDB rows need the regression lane's TLS fake, and the live lane shows only the unavailable state and Lidarr's Upcoming albums), artist and release requests, the Requests grid and timeline, Discord deep links, the integration API key flow outside the UI. `journeys/smoke.mjs` renders every screen at 390px, 768px and 1440px and is the minimum check for a change to shared layout, and `journeys/phone-first.mjs` covers phone navigation and the 390px floors.
