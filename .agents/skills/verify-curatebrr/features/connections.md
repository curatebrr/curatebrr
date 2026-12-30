# Connections

Connections lists every saved Plex, Silo, Jellyfin, Emby, Radarr, Sonarr, Lidarr and Discord connection with Test, Edit and Remove, and adds new ones. Editing a saved Radarr, Sonarr or Lidarr connection also sets its request defaults. Credentials are write-only; a failed test never changes saved settings, and testing Discord never posts a message.

## Sub-features

- `conn-list` shows one `.connectionrow` per saved connection with libraries or "Refresh trigger only". Plex, Silo, Radarr, Sonarr and Lidarr names have their app logo; Discord keeps its link icon.
- `conn-test` tests each connection against its API; a failure shows an alert in that row.
- `conn-test-preserves` leaves name, URL, kind, profile, mapping and libraries unchanged after a failed test.
- `conn-discord-silent` tests Discord without posting.
- `conn-add` adds a connection through `Add connection` (Kind, Name, URL, credential, Silo profile, libraries, webhook credentials).
- `conn-profile-provider` enables, edits or disables a public label from **Sign-in settings** on each saved Jellyfin or Emby connection. HTTP needs explicit permission. Drive `profile-sign-in` on a fresh empty instance.
- `conn-emby` saves permitted folder selections bound to their Emby server, library GUID and item ID through its own username and password sign-in and checks the profile and server version. Selected files use exact item refresh or a file notification on a proven miss. Comparison remains unavailable.
- `conn-jellyfin` signs in with a username and password, saves the chosen libraries and shows the last health check. Selected paths use file notifications. Comparison remains unavailable.
- `conn-login` states the login's access and playback coverage before connecting, at library selection and on the saved row. Replacing or removing a login signs it out. A supplied credential stays active and the owner is told. If the server does not confirm any sign-out, including the one after a check or a failed save, a warning names the device to remove and stays until dismissed.
- `conn-plex-pin` connects Plex through `Connect with Plex` / `Authorize on Plex`.
- `conn-defaults` edits request defaults in a saved arr's edit form under heading `Request defaults`: Radarr `Quality profile`, `Root folder` and `Minimum availability`; Sonarr groups `Series` and `Anime` (anime fields offer `Same as series`); Lidarr `Quality profile` and `Root folder`. `Save connection` saves them with the connection, only when they changed, and refuses changed but incomplete defaults with `choose a quality profile and root folder` before any write. A new arr, or a saved arr whose URL or kind was changed in the form, shows `Set request defaults after saving this connection.` instead; saving a new URL or kind clears the arr's saved defaults.
- `conn-edit-link` opens a connection's editor from `/connections?edit=<id>`, once the list matches the current settings. Closing the editor clears the parameter.

## How to get to it (user POV)

- Sidebar `Connections`, or phone `More` then drawer `Connections`.
- On a Media servers card, choose `Connection`.
- A request popup's `Change defaults` link, which lands on `/connections?edit=<id>` with that arr's editor open.

## Path mappings

Start with `node $V start --empty`, run `node $V doctor`, then `node $V drive portable-storage`. The journey creates the owner, chooses Playback alone, enables Path mapping for Playback, switches between Plex and Silo and saves Silo with both mapping fields blank. It reopens the editor after each save to check a custom mapping and an explicit clear at 390px and 1440px. The connection API must agree and Silo must receive no scan.

## Driving it with verify.mjs

Preconditions:

- Seeded instance, then `node $V fixture managed-title` for the `Change defaults` step.

- **Edit link across tabs.** On a fresh seed, visit Connections and then Media servers. In another tab rename Silo to Library and save. In the first tab wait for the settings update, delay the next connection list read and choose `Connection` on that card. Expect `Loading...` with no editor. Release the read and check that Name shows Library. Rename it, save once and check the stored name through `GET /api/connections`. Repeat with only a change to TMDB images in Manage groups. Interrupt the list read to check that `Try again` opens the current editor after recovery.
- **Open draft.** Type a name in the linked editor before renaming that connection in the other tab. The draft should keep its name. Saving it once should return 409 and offer `Reload`. Confirm that the other tab's name remains saved.

- **Jellyfin response size.** Run `go test -count=1 ./internal/jellyfin`. For a live check, point an unsaved connection at a loopback stub. Pad each valid `System/Info` and `UserViews` reply with spaces to 2,097,152 bytes. Both must work together. Add one space to either reply and check that `POST /api/connections/libraries` returns 502 with only `Media server libraries unavailable`. Repeat with chunked transfer and gzip, padding before compression.
- **Jellyfin and Emby.** On a fresh seeded instance run `python3 .agents/skills/verify-curatebrr/scripts/request-watch-seed.py seed` then `node $V drive jellyfin` or `node $V drive emby`. Repeat on a fresh `--base-url /curatebrr/ --swizzin` instance. Check the empty list, denial, mapping, selection, reload, Test, outage and removal captures at both widths. Connection checks alone must leave request evidence unchanged. Verify that seeding matching file evidence shows Confirmed on the selected server, then adding an offline Silo returns the request to Imported. Only sign-in, sign-out and authenticated identity and view reads reach each stub in this journey. Go tests exercise file lookup and delivery. Emby checks the profile by ID. Test must omit the views read.
- **Real Jellyfin and Emby.** Use this for any change to sign-in, profile coverage or session recording. It needs Docker and takes about a minute. Start fresh servers and a fresh instance each time:

  ```sh
  docker compose -f .agents/skills/verify-curatebrr/journeys/server-sign-in.compose.yml up -d
  node $V start --empty --plex-interval 1s
  node $V drive server-sign-in
  node $V stop
  docker compose -f .agents/skills/verify-curatebrr/journeys/server-sign-in.compose.yml down -v
  ```

  The journey sets up both servers with random passwords, three profiles and two libraries. It signs in through the UI as one profile and then as an administrator, plays titles from three profiles at once and checks each viewer in Playing, History and Play stats. A play in the unselected library must never appear. A loopback relay in front of each server proves which logins end. It also refuses sign-outs during a check, a replacement and a removal. Each warning must name a device in that server's list, and removing that device must end the login. It checks that the scratch directory holds no password or login.
- **Whole flow.** Run `node $V drive connections`. It ends `PASSED connections` with six captures covering the failed test, Sonarr defaults, URL change, managed title popup, editor opened by `Change defaults` and a new movie with prefilled defaults.

- **Test each.** Click `Test Silo`, `Test Radarr`, `Test Sonarr`, `Test Music imports`, `Test Discord`. Each `POST /api/connections/<id>/test` answers 200. Check `node $V requests` for one authenticated GET each to `/radarr/api/v3/system/status`, `/sonarr/api/v3/system/status` and `/lidarr/api/v1/system/status`. No test should write upstream. Count inventory and history reads separately. The stub records no `POST /discord/api/webhooks/fixture/token` for the Discord test.
- **Failed test.** Click `Test Plex Music`. The response is 502 and the `.connectionrow` holding that button shows an `alert`. `GET /api/connections` returns the same fields as before.
- **Request defaults.** Click `Edit Sonarr`. In dialog `Edit Sonarr`, under heading `Request defaults`, select `Quality profile` `4` and `Root folder` `/sonarr` in group `Series` and `Quality profile` `4` in group `Anime`, then click `Save connection`. `GET /api/requests/options?connectionId=<sonarr id>` returns `defaults.qualityProfileId` 4, `rootFolderPath` `/sonarr` and `anime.qualityProfileId` 4. Reopen it and change `URL`: the heading disappears and `Set request defaults after saving this connection.` shows; `Cancel` leaves the saved defaults alone.
- **Add Silo.** Click `Add connection`. In the dialog select `Kind` `silo`, fill `Name`, fill `URL` with `upstream.origin + "/silo"`, fill `Silo API key`, click `Load profiles`, select `Silo profile` value `admin-profile`, fill `Webhook username` and `Webhook password`, then click `Save connection`. The dialog hides, button `Edit <name>` appears, and the stub records `GET /silo/api/v2/profiles` and `GET /silo/api/v2/libraries`.

## Gotchas

- `conn-plex-pin` needs plex.tv over HTTPS, which the live lane blocks on purpose. Prove it with the regression lane (`ui.mjs`), which serves a TLS fake.
- The stub answers Silo profiles and libraries only under `/silo`; add `route` entries for any other path you invent.
- Credentials and webhook passwords never come back from the API, so prove a credential change through a later successful test, not by reading it.
- The stub offers one quality profile (`HD`, id 4; Lidarr `Music`, id 6) and one root folder per arr (`/radarr`, `/sonarr`, `/music`), so request popups preselect them even with no saved defaults.
- `conn-add` and `conn-plex-pin` are not in the live journey; `conn-add` follows `web/e2e/ui.mjs`, which also covers Plex.


Run `go test -count=1 ./internal/{mediafile,jellyfin,emby,dispatch,api} -run 'Lookup|Modified|Refresh|File'` for exact delivery and request confirmation. Verify coalesced changes omit unchanged files and a restarted held delivery skips accepted sends. Confirm denial results in no fallback and a current active import needs a fresh matching path and positive size. Keep mounted connection journeys on loopback. Never use an actual library scan to set up this check.
