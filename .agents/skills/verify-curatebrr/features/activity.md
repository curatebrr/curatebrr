# Activity

Activity shows summary tiles, a held-refresh banner, and a filterable table of arr events with each media server's refresh state. Each row opens a per-title event log or a refresh receipt.

## Sub-features

- `act-tiles` shows Confirmed today (UTC), Awaiting confirmation, Held refreshes and Open mismatches. The tiles count current work across servers regardless of filters. Several events can share one confirmation.
- `act-imports` groups consecutive imports and upgrades of the same identified title with matching source, minute, state and note on the current page. Mixed groups name both actions. Expand to check each action in order. With repeated imports, compare each server count and the expanded rows to the filtered API page. Enter and Space toggle the group. Open each log by event number, then Escape back to that control. An event number is its position in the group, never an episode number.
- `act-held-link` shows `N refreshes are held.` with link `View media servers` while refreshes are held.
- `act-logos` shows each source's Radarr, Sonarr or Lidarr logo beside its saved connection name, including renamed connections. Server names keep their text.
- `act-filters` filters by `Arr`, `Server` and `State`, with a truthful empty state. Use Title or event then Find to search all matching events. Previous, Next and Page switch between groups of 40. The address retains the selection. Event day shows counts by local date across all pages. Older and Newer skip days with no matching events. Mismatch events toggles the Mismatch state filter independently of the current open count. Back and Forward restore the filters and dismiss an open phone drawer.
- `act-event-log` opens the per-title timeline and restores focus on close.
- `act-lidarr-receipt` shows a Lidarr refresh receipt without confirmation claims.
- `act-live` keeps the table current through live updates ("Live updates connected").

## How to get to it (user POV)

- `/activity`, or sidebar or phone bottom tab `Activity`.

## Driving it with verify.mjs

Preconditions:

- Seeded instance (nine `.activityrow` rows).

- **Whole flow.** Run `node $V drive activity`. It ends `PASSED activity` with five captures and follows `View media servers` to `/servers` at the end.

- **Rows.** After `drive` signs in, `page.locator(".activityrow")` has 9 rows.
- **Arr filter.** `page.getByLabel("Arr", { exact: true }).selectOption("Sonarr")`. Wait for `GET /api/ui/activity?arr=Sonarr`, then 3 rows.
- **Server filter.** `selectOption(<Plex Music connection id>)` on `Server` (ids from `api("GET", "/api/connections")`). 1 row.
- **State filter.** Each of `Waiting`, `Held`, `Sent`, `Sent to new location`, `Left to Silo's daily scan`, `Confirmed`, `Retried`, `Mismatch` on `State` leaves only rows whose `.badge` text equals it. Use a fresh instance and `drive plex-requests` for the Unknown filter and historical zero-byte receipts.
- **Empty.** `Arr` = `Music imports` with a video state shows `No events match these filters.`
- **Event log.** Click button `Event log for The Bear`. Dialog `Event log` has heading `The Bear`. Escape returns focus to the button.
- **Lidarr receipt.** Click `Refresh receipt for Random Access Memories`. Dialog `Refresh receipt` contains `Lidarr reports the import through its webhook` and a `Refresh sent` entry whose `time[datetime]` equals the event from `GET /api/activity/<id>/events`.

## Gotchas

- Filters fetch from the server; wait for the `/api/ui/activity` response and `Filtering events…` to hide before counting rows.
- Times render in the browser's zone while the instance runs in a shifted `Etc/GMT` zone; compare ISO `datetime` attributes, not text.
- Changing a second filter before the first one's response arrives can leave the earlier result on screen; `journeys/activity.mjs` waits for each `/api/ui/activity?` response.
- `act-logos` with a renamed connection and `act-live` row updates are not in the live journey; the live lane has no producer of new arr events. Use the regression lane.
