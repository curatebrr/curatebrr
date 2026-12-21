# Feature groups at runtime

Owners can preview choices without activating them. This journey uses the store in a disposable instance to exercise saved choices before the setup screen ships.

## Sub-features

- `runtime-masks` checks the eight combinations of Requests, Playback and Refreshes with optional work switched off. Connections remains accessible. Only the selected media server appears.
- `runtime-pause` waits for a Radarr add, a targeted Silo scan and a Silo sessions read to reach the loopback stub. It turns all groups off before those replies arrive, resumes and restarts the same binary on the same database.
- `runtime-recovery` checks the stored request, held count, live sessions and upstream writes. The add and scan must occur once each. A webhook during the pause starts no poll. Late history updates inventory on resume without queuing a scan, even when the next startup poll sees it again.

## How to get to it (user POV)

Sign in and open Connections. An unchosen installation continues to behave as before. The settings API offers a preview only. In the journey, a fixture saves choices through the same store transaction that setup will use.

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

## Gotchas

The journey builds the existing Go fixture writer once so all three delayed calls can overlap a settings save. It changes only the disposable database and stub routes. The browser keeps the same signed-in session over restart. Check the report and upstream log for one POST each to the movie and scan paths. The separate [upgrade journey](groups.md) checks unchosen behavior through the previous UI.
