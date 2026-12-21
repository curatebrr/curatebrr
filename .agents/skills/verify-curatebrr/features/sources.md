# Outside sources

Search and title links work without remote artwork. Discover can show upcoming albums independently of video. Disabled sources stay quiet even with bundled keys and a warm artwork cache.

## Sub-features

- Home before a selection, then album-only Discover, Search, title details and Back at 1440 and 390 pixels.
- A fresh browser opening a movie link with Discover and Playback off, before and after a delayed title status response.
- TMDB video lists without images, and arr-supplied TMDB and TVDB posters with no metadata service.
- MusicBrainz fallback, Fanart.tv photos, Cover Art Archive covers and other remote posters one at a time.

## How to get to it (user POV)

Sign in as owner, open Discover, then search for Sample. Open Sinners and go back. The isolated fixture saves each selection between visits while the chooser is still under development.

## Driving it with verify.mjs

From the repository root with the web dependencies and Playwright installed, use the release build helper with fake keys.

```sh
set -e
V=.agents/skills/verify-curatebrr/scripts/verify.mjs
pnpm --dir web build
mkdir -p bin
CGO_ENABLED=0 CURATEBRR_TMDB_PROJECT_KEY=fake-tmdb CURATEBRR_FANART_PROJECT_KEY=fake-fanart \
  bash .github/scripts/with-project-keys.sh go build -trimpath -o bin/with-sources ./cmd/curatebrr
node "$V" start --no-build --binary "$PWD/bin/with-sources" --tmdb --bundled-keys
trap 'node "$V" stop' EXIT
node "$V" doctor --binary "$PWD/bin/with-sources"
node "$V" drive sources
```

## Gotchas

Use a fresh seeded instance. The loopback proxy records attempted connections and serves fixture data. Browser routes intercept outside images. Read `sources.json` beside the journey directory and inspect all captures. Expect empty outside logs with every switch off. For each music image, two reads should fetch it once, then return 404 after opt-out without another upstream request.

The direct-link check uses a fresh browser context. Until the chooser activates navigation, the shell may still show a Watched error for disabled Playback. The journey records those gated 404 responses separately from outside traffic.
