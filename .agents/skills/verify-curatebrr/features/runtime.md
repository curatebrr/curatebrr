# Feature groups at runtime

Owners can pause work without losing pending requests or refreshes.

## Sub-features

- `runtime-masks` checks the eight combinations of Requests, Playback and Refreshes with optional work switched off. Connections remains accessible. Only the selected media server appears.
- `runtime-pause` waits for a Radarr add, a targeted Silo scan and a Silo sessions read to reach the loopback stub. It turns all groups off before those replies arrive, resumes and restarts the same binary on the same database.
- `runtime-recovery` checks the stored request, held count, live sessions and upstream writes. The add and scan must occur once each. A webhook during the pause starts no poll. Late history updates inventory on resume without queuing a scan, even when the next startup poll sees it again.

## How to get to it (user POV)

Sign in and open Connections. Use Manage groups to change the active groups. The journey prepares mixed uses through the owner API, then saves combinations through the UI.

## Driving it with verify.mjs

Run in a clean checkout on Linux. Use a fresh seeded instance for each run.

```sh
V=.agents/skills/verify-curatebrr/scripts/verify.mjs
node "$V" start
trap 'node "$V" stop' EXIT
node "$V" doctor
node "$V" drive runtime
node "$V" doctor
node "$V" stop
trap - EXIT
```

To check delivery by destination, use a separate seeded instance. Pause Silo while Plex receives two Radarr imports. Restart, resume and replay the same history. Only the third, new import should reach both servers. The final trace checks the exact folder and result for all four attempts after another restart.

```sh
V=.agents/skills/verify-curatebrr/scripts/verify.mjs
node "$V" start --no-build --quiet-period 400ms
trap 'node "$V" stop' EXIT
node "$V" doctor
node "$V" fixture managed-title
node "$V" drive destinations
node "$V" doctor
node "$V" stop
trap - EXIT
```

To check albums owed across a pause, use another seeded instance. The journey pauses Plex Albums in Connections after an import and resumes it later. A folder whose only owed album was removed must get no second refresh. A control folder that keeps its album must get one. An album held before Lidarr moved to another address must still get one after a restart, without asking the new Lidarr about it.

```sh
V=.agents/skills/verify-curatebrr/scripts/verify.mjs
node "$V" start --no-build --quiet-period 12s
trap 'node "$V" stop' EXIT
node "$V" doctor
node "$V" fixture album-import
node "$V" drive album-owed
node "$V" stop
trap - EXIT
```

## Gotchas

The journey builds the existing Go fixture writer once for delayed history. It changes only the disposable database and stub routes. The browser keeps the same signed-in session over restart. Check the report and upstream log for one POST each to the movie and scan paths. The separate [upgrade journey](groups.md) checks preservation of existing connections.
