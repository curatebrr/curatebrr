# Group settings

Owners choose groups after setup and revise them in Connections.

## Sub-features

- `readiness` keeps two owner tabs open across restarts with only Radarr selected. Run `start --tmdb`, `doctor`, then `drive readiness` on a fresh seeded instance. One tab has no event stream. Removing the key moves both tabs to Search without discovery or artwork reads. Restoring it brings back Discover. A TMDB outage keeps Discover configured.
- `activation` covers first launch, restart, connection uses, cross-tab settings, disabled bookmarks and eight combinations at four widths.
- `setup-and-session` checks Needs setup, Turned off, a settings outage and an expired session at 1440, 768 and 390 pixels. Sign-in must return to the open page, and neither setup message may start the page's reads. Run `doctor`, then `drive setup-and-session` on a fresh seeded instance.
- `uses` checks individual connection uses, Pause over restart, setup prompts after re-enabling, music history with Requests off, live streams and Recently added without recording. On a seeded `start --tmdb`, run `doctor`, `fixture watching` and `drive uses`.
- `groups-upgrade` opens the previous binary's database with setup closed, preserving the same connections.
- `groups-preview` checks all eight combinations against the local connections. Reloading the settings shows no saved changes.
- `groups-home` checks only the enabled landing reads at 1440 and 390 pixels for no connections, Radarr, Silo and both.
- `groups-reconnect` keeps the Playing count current if **Manage groups** fails during a reconnect. The dialog keeps its error and **Reload** action.

## Owner bookmarks and live updates

Run on a fresh seeded instance. Only the first event connection receives a proxy 502. Check that Activity recovers after a settings save in another tab, receives a real refresh, and keeps one stream across returns and a native reconnect. At 1440, 1280, 768 and 390 pixels check that Back preserves Interstellar and its source, that Requests makes no disabled reads and that every list read on the movie has its TMDB identity.

```sh
V=.agents/skills/verify-curatebrr/scripts/verify.mjs
node "$V" start --tmdb
node "$V" doctor
python3 .agents/skills/verify-curatebrr/scripts/request-watch-seed.py seed
python3 .agents/skills/verify-curatebrr/scripts/request-watch-seed.py repair-confirmed
node "$V" drive owner-live
node "$V" doctor
node "$V" stop
```

## How to get to it (user POV)

Set up the owner and add connections in Connections on the old binary. Sign in on the upgraded binary. With no connections expect Connections, with Radarr expect Discover, with Silo expect Playing and with both expect Home. The preview is available only through the owner API.

## Driving it with verify.mjs

Save the pre-0052 binary before switching to the candidate. Set `BASE` to its absolute path. Run from the repository root with no other instance in this checkout.

```sh
set -e
V=.agents/skills/verify-curatebrr/scripts/verify.mjs
make build
for GROUP_FIXTURE in none radarr silo both
do
  export GROUP_FIXTURE
  node "$V" start --no-build --empty --tmdb --upgrade-from "$BASE"
  trap 'node "$V" stop' EXIT
  node "$V" doctor
  node "$V" drive groups
  node "$V" stop
  trap - EXIT
done
```

Repeat with a staging binary created after migration 0052 and before activation, exporting `GROUP_ORIGIN=fresh` first. For activation, run `start --empty --tmdb`, `doctor`, `drive activation`, then `stop`. Repeat without `--empty`.

### Failed save during reconnect

Run `fixture watching` on a fresh seed. Open Connections through a loopback proxy and choose **Manage groups**. Drop the event stream. For a conflict, change a source in a second tab on the direct app URL before the stream reconnects.

1. Hold the reconnect response to `GET /api/groups`. Change a different source and hold **Save changes** at the proxy.
2. Start or stop a Silo stream as in [Playing](watching.md). Wait for the `streams` event, release the settings response, then forward the save. Expect HTTP 409. Repeat without the second tab and with the proxy unavailable for the save only. Expect HTTP 503.
3. Check for one PUT and no stream reads until current settings arrive. Expect one `GET /api/streams` and the new count without a reload. Check the error and **Reload** before closing the dialog. Repeat at 1440, 1280, 768 and 390 pixels.
4. At 1440 and 390 pixels, repeat with settings reads returning 503 through one more stream change. Check the draft, error and **Reload** remain visible with zero stream reads. Restore settings and change the stream again. Expect one stream read and the current count.
5. Run `pnpm --dir web exec vitest run src/components/workspace.test.tsx -t "Playing catches up"` for both failures, navigation during the save, events and navigation during extended outages, normal reconnect, successful save and zero stream reads when the new settings pause Playback.

## Gotchas

Use the same fixture for start and drive. Start runs `groups-setup` against the old binary, then shuts it down and starts the candidate on its database. The test uses the loopback TMDB fake. Count paths 1.5 seconds after the headings appear to match the original Home sample. Keep the two journey reports with their binary hashes.
