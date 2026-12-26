# Media servers

Media servers shows each Plex or Silo connection's selected library totals, health, probed capabilities, storage anchor, held refreshes and pass schedule. The owner can send held refreshes early when the server is healthy and the folder's quiet period has passed.

## Sub-features

- `ms-cards` shows one `.servercard` per media server with its Plex or Silo logo beside the name, plus build, capabilities, anchor and pass times. At tablet width compare two servers side by side with every label and value contained in its own card.
- `ms-libraries` lists each selected library under its server, with the age of the counts. Retry reads only the server that failed.
- `ms-unhealthy-refuses` disables sending held work on an unhealthy server, and the backend refuses it with 409.
- `ms-send-held` sends quiet held work on a healthy server as one targeted refresh per folder and clears the ready count.

## How to get to it (user POV)

- Sidebar link `Media servers` (its name adds the held count, such as `Media servers, 2 held`) or phone `More` then drawer `Media servers`; the page heading is `Media servers`.
- Activity banner link `View media servers` when refreshes are held.

## Driving it with verify.mjs

For `ms-libraries`, start a fresh seeded instance. Run `node $V fixture libraries`, then `node $V drive libraries`. Check the two Libraries cards at 390px and 1440px. Silo reports movies, shows and episodes. Seasons stay Unknown. Plex fails first. Pressing Enter on Retry restores Anime and Music. Reloading adds no upstream count reads. Clearing the Plex selection leaves its card empty and Silo unchanged.

With `start --empty`, run `drive portable-storage` to check that a healthy Playback-only server shows no disabled anchor or refresh controls. The seeded instance also skips storage checks by default. Use `start --anchor` for a configured marker. On that instance, check **Present**, remove only the scratch marker named in the server card, reload for **Missing** and disabled sending, then restore the marker and reload for **Present**.

For held refreshes, use a separate instance.

- Seeded instance, then `node $V fixture quiet-held "/server/library/Movies/Manual Held Proof"` so Silo has held work past its quiet period.

- **Whole flow.** Run `node $V drive held-refresh`. It ends `PASSED held-refresh`.
- **Cards.** `navigate("Media servers")`. `.servercard` cards with headings `Silo` and `Plex Music` render.
- **Unhealthy refusal.** On the `Plex Music` card, button `Send held refreshes now` is disabled. `api("POST", "/api/servers/<plex id>/send-held")` answers 409.
- **Send held.** On the `Silo` card, wait until `Send held refreshes now` is enabled, then click it. `POST /api/servers/<silo id>/send-held` answers 202, the stub records one `POST /silo/api/v2/scan` with path `/server/library/Movies/Manual Held Proof`, and `GET /api/servers` reports Silo `readyCount` 0.

- **Repeated failure.** When a server cannot count, choose Retry twice while it remains unavailable. Verify the busy state, the new retry count after each failure and that only that server repeats its counts. Connection health is separate.

## Video confirmation and health

Run `CGO_ENABLED=0 go test -count=1 ./internal/dispatch ./internal/plex ./internal/health -run 'Test(PlexConfirmation|SiloConfirmation|FileConfirmation|ConfirmationTimeout|ConfirmationCatalog|SiloStartup|SiloRecoversWith|EmbyPaused)'`.

- Six season folders share one Plex episode listing or one Silo title read. On Plex a wrong size retries only that folder, and the next pass reads fresh data. Silo confirms a present path even when the size differs.
- Jellyfin and Emby share a folder page only after each lookup checks access. A denied lookup stays pending. Each matching file gets its own detail check.
- On all four servers, a timed-out listing leaves work pending. One successful reachability check keeps the server healthy. Three failed reachability checks open an outage. After recovery Silo still checks capabilities. A failed sample file lookup leaves file visibility unproven. A settings change between Emby probe requests leaves the failure count unchanged.

## Gotchas

- Without the `quiet-held` fixture the Silo button stays disabled: the seed leaves Silo with `readyCount` 0. The journey fails with that reason rather than passing on a disabled button.
- The stub's `/plex-down` path always answers 503, so Plex Music stays unhealthy for the whole run.
- The stub cannot delay a held send, so the live lane cannot hold the button in its pending state. The regression lane covers it (`ui.mjs`, capture `11-held-send-pending-phone`).
