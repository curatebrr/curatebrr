# Mismatches

Mismatches lists titles whose file on a media server still differs from the arr after a retry and the next pass. The owner can read the event log, retry the refresh on that server, or use Check now for a read-only comparison on Silo and Plex.

## Sub-features

- `mm-list` shows each mismatch with its arr logo (from `sourceKind`, so renamed connections keep it), what the arr expects and what the server has, with the media server logo (from `serverKind`). Compare both source sizes in each closed row, then open it for exact bytes. Episode codes in filenames, including codes separated by underscores, group the two sides for reading only. When exactly one differing file remains on each side without an episode code, compare those files together. For one file on each side, compare the exact size difference and the highlighted changes in each path. Open each difference for both full paths and byte counts. Compare both sides together at tablet and desktop widths. Expand matching files for identical paths with equal positive sizes. A zero size never counts as a match. On a phone, follow the warning icon and count in the header. Check the totals for differences on both sides and on just one side. Use Jump to file to open a specific difference and check focus. If unequal sizes would round to the same value, both byte counts must be visible before expanding.
- `mm-event-log` opens the per-title timeline. Expand a group of consecutive events from the same source with the same detail in one minute to check each timestamp and state.
- `mm-refresh-rejected` keeps the mismatch and shows one alert when the server rejects the refresh.
- `mm-refresh` refreshes the folder on Silo and Plex or the changed files on Jellyfin and Emby. The dialog closes on success.
- `mm-check-now` reads the server catalog through its API, stores the compare time and sends no refresh.
- `mm-found` takes a refreshed title out of Mismatches once a comparison finds every current file at its exact path and size and none of its old paths. Activity shows Confirmed, the event log keeps the miss, and no refresh is sent. An outage, a missing file or another size changes nothing.
- `mm-empty-answer` names each selected library or arr that listed no files at the last check although it had before. Their titles keep their last results and no refresh is queued. A library or arr that never listed a file shows no notice. The notice ends once the list has files again, the arr has removed the titles or the library is deselected.
- `mm-report-only` lists a confirmed file that later disappears from the server. The event log keeps the earlier Confirmed entry, an outage changes nothing, and the title returns to Confirmed once a comparison matches again. Report only sends no refresh at any point.

## How to get to it (user POV)

- Sidebar `Mismatches`, or phone `More` then drawer `Mismatches`.
- Activity summary tile `Open mismatches`.
- A Discord notification link (deep link that survives sign-in; regression lane only).

## Driving it with verify.mjs

Preconditions:

- Seeded instance; `Dune: Part Two` is a stored mismatch on Silo.

- **Whole flow.** Run `node $V drive mismatches-refresh`. It ends `PASSED mismatches-refresh` and writes five captures.
- **List.** `navigate("Mismatches")`. A `.mismatch` card with heading `Dune: Part Two` shows `/server/library/Movies/Dune Part Two/previous.mkv` under what Silo has.
- **Event log.** In that card, click button `Event log`. Dialog `Event log` has heading `Dune: Part Two`. Escape closes it.
- **Rejected refresh.** `upstream.route("POST /silo/api/v2/scan", 403, {...})`, click the card's `Refresh now`, then the dialog's `Refresh now`. `POST /api/mismatches/<id>/refresh` answers 502, the dialog shows one `alert`, and `GET /api/mismatches` still lists the title.
- **Refresh.** `upstream.clearRoutes()`, click the dialog's `Refresh now` again. The response is 202, the dialog hides, and the stub records exactly one more `POST /silo/api/v2/scan` with body `{"path":"/server/library/Movies/Dune Part Two"}`.
- **Check now.** Click button `Check now`. `POST /api/compare` answers 202, the stub records `GET /silo/api/v2/catalog`, `GET /api/mismatches` returns a non-null `lastCompare`, and no new scan appears.
- **Report only.** On a fresh instance run `node $V fixture digest-native-links`, then `node $V drive report-only-miss`. It ends `PASSED report-only-miss` with six captures. Existing movie goes from Confirmed to Mismatch and back on Silo and Plex Video, stays Confirmed through a 503 from both catalogs, and the stub records no write to a media server or arr. Discord receives only the first-run summaries.
- **Found file.** On a fresh instance run `node $V fixture missed-refresh`, then `node $V drive mismatch-found`. It ends `PASSED mismatch-found` with five captures. Existing movie stays listed for Silo and Plex Video through a 503, an empty catalog and a wrong size, then leaves Mismatches when both catalogs list it. The stub records no scan or refresh.
- **File gone from both sides.** On a fresh instance run `node $V fixture digest-native-links`, then `node $V drive confirmed-gone`. It ends `PASSED confirmed-gone` with five captures. Existing movie stays Confirmed for Silo and Plex Video through a 503 and an empty catalog, shows Unknown once neither side lists its file, and is Confirmed again when both do. Its event log keeps Confirmed, Mismatches never lists it and the stub records no scan or refresh.
- **Empty answer.** Run `node $V start --quiet-period 5s`, `node $V fixture digest-native-links`, then `node $V drive empty-answer`. It ends `PASSED empty-answer` with six captures. While Silo and Plex Video list no movies, then while Radarr lists no titles or titles without files, Existing movie stays Confirmed, Mismatches names the empty lists and the stub records no scan or refresh. With every list back, the notice leaves and only New movie is refreshed.
- **Proof.** The drive's `report.json` lists the two scans (403 then 202) and the catalog reads in `upstreamRequests`.

## Gotchas

- A media server added after the seed has no comparison yet, so the app compares it on its next minute tick. `fixture digest-native-links` adds Plex Video. Route a matching catalog before relying on its Confirmed state.
- The first Check now on a fresh instance sends a Discord "First-run summary" per media server to the stub. That is expected, not a leak.
- Check now compares against the stub's empty Silo catalog, so stored mismatch state can change after it; run refresh checks before it.
- On a phone the card's `Refresh now` and the dialog's `Refresh now` share a name. Scope the second to `getByRole("dialog")`.
