# Playing

Playing shows current streams on Plex, Silo, Jellyfin and Emby and updates without a reload, with every recorded play below it in History. History filters by viewer, media server, media type, dates and title, hides short video plays by default, and mirrors its filters in the address.

## Sub-features

- `w-music-art` shows a square album cover for the live track and History. Unmatched tracks keep their placeholder.
- `w-observations` checks the Jellyfin and Emby profiles each connection covers, selected libraries, distinct devices, directly observed 90% completion and owner-only visibility. Run `journeys/observed-sessions.mjs` with the one-second Plex poll.
- `w-names` uses the linked curatebrr username on live streams and recorded plays, including Home and play details. An unlinked viewer keeps the media server username. Run `account-linking` after `start --plex-tv`, `fixture watching` and `fixture people` to check that unlinking restores the original names.
- `w-streams` shows one `article.stream-card` per stream, oldest start first, with viewer, title, progress, playing or paused, play method, player, platform and local or remote. Unreported fields read Unknown, never 0. At 768px compare two simultaneous streams side by side and check both titles, server names and playback details.
- `w-live` follows streams as they start, pause and stop, without a reload, through the `streams` event on `/api/events`.
- `w-unknown` shows a media server that does not answer as an amber notice and an unknown sidebar count, never as zero streams.
- `w-detail` opens a stream beside the stream list above History on a wide screen or on its own on smaller screens. The card shows keyboard focus inside its edge. Back and Escape restore focus to the card. Escape inside an expanded play closes just that row. Both History links retain filters and the expanded play, keeping the stream open when there is room for both. `Plays by <viewer>` filters History to that viewer.
- `w-history` groups plays by day with day totals, a filter count on phones and an expandable row per play that stays open on Back from a title, with a count of hidden short plays. Music and video rows show the time played beside the runtime. Details separate Play duration, paused time and final position and explain the Completed badge.
- `w-title` filters History to one title from `?title=movie:<tmdbId>` or `?title=series:<tvdbId>`, shown as an `Only <title>` chip.
- `w-reads` reads Silo sessions at most once per five seconds per connection while any curatebrr page is open, and not at all when none is. A Silo that answers slowly shows as Unknown for up to a second's wait instead of holding Plex streams and the count.

## How to get to it (user POV)

- Sidebar link `Playing` in its own group after Requests. Its name adds the live count, such as `Playing, 6 streams now`, or `Playing, stream count unknown`. Phones also have a stream shortcut at the top.
- The address `/watching?title=movie:<tmdbId>` or `?title=series:<tvdbId>` opens History for one title.

## Driving it with verify.mjs

- Run `node $V drive music-art` after `fixture watching` on a fresh instance. Check the teal ARTIST photo and red ALBUM cover at 390px and 1440px.

Preconditions:

- Seeded instance, then `node $V fixture watching`. It points Plex at the stub's scripted `/plex-watch` server and stores 48 plays for Mara, Soren and Guest over the last month on both media servers. It also writes `streams.json` with no streams and Lidarr's Radiohead, so track plays link to the artist page: curatebrr caches Lidarr's artist names for ten minutes from its first read, and `drive` lands on Home, which reads them before the journey starts.
- The journeys script streams by writing `streams.json` in the instance's scratch directory: `{ plex: [<Plex session Metadata>], silo: [<Silo admin session>], lidarr?: [<Lidarr artist>], siloDown?: true, siloDelayMs?: <ms> }`. Keep `lidarr` in every write; a list that changes after curatebrr's first read shows only ten minutes later. `siloDelayMs` makes each Silo session read answer that late. Plex sessions reach the page after the recorder's next ten-second poll; Silo sessions within about six seconds: five after the last read finished, plus up to a second for the next check.

- **Whole flow.** `node $V drive watching` captures 0, 1 and 6 streams at 390px and 1440px, one stream going playing, paused and gone without a reload, the stream detail, History by viewer and by title, and a Silo outage. It ends `PASSED watching`.
- **Read rate.** `node $V drive watching-reads` holds two Playing tabs open for five minutes while reading `/api/streams` every second, then makes Silo answer three seconds late for 30 seconds, then closes them for 30 seconds. It fails on two session reads less than 5,000 ms apart (the stub stamps milliseconds), on a slow Silo holding `/api/streams` past 1.5 s, or on any read with no page open. `.evidence/watching/silo-reads.json` records the counts. `WATCHING_OPEN_MS` shortens the open window for a quick check.
- **History latency.** `CURATEBRR_PLAYS_PERF=1 CURATEBRR_PLAYS_PERF_REPORT=$PWD/.evidence/watching/plays-perf.json go test ./internal/api -run TestPlaysFilterLatency -count=1 -v` seeds 100,000 plays and fails any filter whose first or second page is above 100 ms at p95. Searches cover a term every play matches, a common one, a rare one and one nothing matches.

## Gotchas

- Without `fixture watching` Plex Music stays the seeded outage, so every capture shows the Plex notice.
- A Plex stream outlives its session by one recorder poll, so Plex cards linger about ten seconds after `streams.json` drops them.
- The Silo session read is shared by every page, API caller and the change watcher, so counting reads per tab would overstate them; count stub requests to `/silo/api/v2/admin/sessions`.
