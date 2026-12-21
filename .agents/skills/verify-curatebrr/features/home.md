# Home

Home at `/` is the first screen after sign-in. It answers what is playing, what just arrived, how the month or week went, what is new to request and what was recently played, in five sections: Now playing, Recently added, Plays, New and trending and Recently played. Each row owns one read, so a failed read marks only its own row.

## Sub-features

- `home-music-art` shows the album cover in Now playing and Recently played. Album cards stay square. A top artist uses the artist photo.
- `home-now` sits above Recently played on the right at 1200px and wider. It shows the first two streams and counts all of them. With more than two, See all streams opens Playing. Narrower screens keep all streams above Recently added. At 768px, check that two live streams appear side by side. Each stream card shows art with a title link when matched and a separate Stream details link, then the Playing card body (viewer and media server, progress, play method · player · platform · location). The head counts streams, transcodes and remote streams. Streams arrive and end without a reload through the `streams` event.
- `home-edge` keeps each state in the row it replaces: a quiet line when nothing plays, an amber notice when a media server does not answer while the other server's tiles still show, a compact loading strip, and an `Open Connections` prompt when no media server is connected, which also hides Recently added, Plays and Recently played while New and trending stays.
- `home-added` shows up to 20 additions to the selected libraries, newest first. Choose All, Movies, TV or Music to get the newest 20 in that scope. Each movie and episode that both servers report with matching identities has both marks on one card. Open the poster to reach its movie, series or artist page when matched. Episodes from one identified season with the same server marks share a poster. Choose Episodes to inspect every entry in episode order, including its title, time and servers. Use Next and Previous on touch or desktop, then swipe to the end. Artwork loads as it enters view, with the same card size and link before and after. Missing dates show Added Unknown. Back from the title page restores the media filter and keyboard focus to the same poster. Retry repeats the failed read, and additions from libraries that answered stay visible. Check the source names beside the logos over each poster.
- `home-plays` shows Plays, Play duration, Top title or Top artist (linked to its page or, for an artist without an ID, a text search of local music History) and Top user for Month (the last 30 days, the default) or Week (the last 7). The numbers equal `/api/stats/watch` at `period=30d` and `period=7d`. The choice is remembered in this browser and survives blocked storage as Month. Unreported play duration reads Unknown, never 0.
- `home-new` mixes trending TV, trending movies and Lidarr's upcoming albums, taken in turn, eight at most. A whole poster card links to its title or artist page; a card with no page is not a link.
- `home-recent` shows the eight newest plays as a list on wide screens and a shelf elsewhere, with the user and day, and no result (Completed, Stopped at N% or Unknown). Every poster opens its recorded play with separate play duration, paused time and final position. Escape returns focus. Matched movies and episodes link by title. Matched tracks show the track name and link by artist name.
- `home-links` lands every More link on its screen: `Playing`, `Play stats` (with `?period=7d` for Week, including the sidebar and More), `More in Discover` and `History` (`/watching#history-heading`).
- `home-reads` makes five data reads at first paint, plus artwork as it comes into view: `/api/streams` (shared with the sidebar's Playing count, so no extra Silo session read), `/api/recently-added`, `/api/stats/watch`, `/api/plays?limit=8` and `/api/discover`.

## How to get to it (user POV)

- Sign in, or open `/`. Sidebar `Home` sits first, above Discover; the phone tab bar has Home, Discover, Requests, Stats, Activity and More. Search and current streams are at the top. Open a stream from Home and press Escape to return to the same card. Rotate with More open and verify Tab can leave the landscape sidebar. Moving to Activity keeps the same live connection. Sign out and verify the owner feed closes.
- A title page opened with no history offers `Home` instead of `Back`.

## Driving it with verify.mjs

- Run `node $V drive music-art` after `fixture watching` on a fresh instance. Check the teal ARTIST photo and red ALBUM cover at 390px and 1440px.

Preconditions:

- `node $V start --tmdb`: the seeded instance with a TLS fake for `api.themoviedb.org` behind the stub's CONNECT proxy, so New and trending has trending TV and movies. Without `--tmdb` the TMDB lanes are unavailable and their reason shows under the row, but upcoming albums from the stub Lidarr calendar still appear, since they need no TMDB key. With no albums in the calendar window either, the row shows the unavailable notice.
- Start each journey on a fresh instance. The dashboard journey runs `fixture watching` itself halfway. Before the Recently added journey, run `node $V fixture watching` then `node $V fixture managed-title` to add Plex Music and Plex Video beside Silo.
- **Recently added.** `node $V drive recently-added` captures empty, populated, TV and failed states at both widths, plus loading on the phone. It checks four bounded library reads, one card for Arrival, keyboard selection, all three link destinations and Retry. It then adds a Plex TV library with the recent-tv fixture, checks one show metadata read across both TV and All, and captures a failed refetch with cached cards. The journey writes `additions.json` in the instance scratch directory to change the two servers' replies.

- **Whole flow.** `node $V drive home-dashboard` captures the seed's edge states (Plex Music not answering, no plays, full New and trending with an upcoming album), then after `fixture watching` 0 streams, Week remembered across a reload, 3 streams arriving without a reload (two cards on desktop, all three on Playing) and one ending, at 390px and 1440px. It checks Month and Week equal Play stats, clicks every More link and title link to its screen, and asserts no upstream writes. It ends `PASSED home-dashboard`.
- **Sign-in landing.** `node $V drive home` signs in at both widths and checks Home is active at `/`.
- **Latency.** `CURATEBRR_HOME_PERF=1 CURATEBRR_HOME_PERF_REPORT=$PWD/.evidence/home/perf.json go test ./internal/api -run TestHomeReadsLatency -count=1 -v` seeds 100,000 plays and sends Home's play reads together, as the browser does, at Month and Week. It fails above 300 ms at p95; above the core count of load it judges CPU time instead.

## Gotchas

- Upcoming albums come from Lidarr's calendar; the journey writes `calendar` into `streams.json`. The stub's default calendar is empty.
- Plex sessions reach Home after the recorder's next ten-second poll, and a Plex tile lingers one poll after its session ends.
- Poster requests to `image.tmdb.org` and `artworks.thetvdb.com` are answered in the browser by `drive` with a flat SVG whose tone follows the image path, so posters render as plain colour blocks.
- Videos in Now playing and Recently played show the stored arr poster. The verify stub's arr libraries are empty, so `fixture watching` stores posters for Arrival, Severance and The Bear, and none for Dune: Part Two, which keeps its lettered card. Without that fixture every Home art is lettered.
