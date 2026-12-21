# curatebrr

## What this is

curatebrr is a coordinator for Plex, Silo, Jellyfin, Emby and the arrs, written in the style of the autobrr projects. Read `README.md` for the overview and `docs/ideas/curatebrr.md` for the product brief. Current rules are in tests, checks and this file.

## How to run it and its one check

Run `make build` then `bin/curatebrr serve`. Run `make lint` for the local check.

## How it ships

Use GitHub issues in `curatebrr/curatebrr`. Work is done when merged to `develop`. Preserve human authorship and co-author trailers when squashing.

## Where terms live

Use the terms in `GLOSSARY.md` for UI copy and documentation.

Keep an arr import, a title present in a media server catalog, a current file match and a confirmation distinct. Name the source of each status. Show missing evidence as Unknown.

## Rules that no lint, type or test can hold

- Resolve groups, connection uses and options through internal/groups. Hide disabled work throughout the UI and skip its reads and subscriptions. Verify desktop layouts first, then tablet and phone. Preserve usable bookmarks and distinguish outages from missing setup.
- Keep the cobra CLI in `cmd/curatebrr`, application code in `internal/`, frontend code in `web/`, and only reusable code in `pkg/`.
- Use zerolog with lumberjack rotation. Log constant messages with typed fields; never use `Msgf`.
- Keep server settings in `config.toml` with camelCase keys; manage connections in the database through the UI.
- Keep SQL in `internal/store`, store timestamps in UTC, and keep database queries and schemas portable to Postgres. Avoid `INSERT OR REPLACE`, loosely typed columns and `rowid`. Never edit a merged SQL migration; add a numbered migration.
- Require the current owner role for every /api route, including nested routers and event streams, except /api/household. That router accepts only enabled requester sessions. Recheck the role on each request and before emitting owner events. Keep requester search, discovery, decisions and availability private. Never expose routing, credentials, watch activity, other users or raw upstream errors. Use the private household screen permissions. Land requesters on Discover when configured, otherwise Search. Show only their own requests and confirmed New downloads when enabled. Show a private pause message when Requests is paused. Only owners retry or recover work. A duplicate submission must never repeat a decision or upstream write. Check movie and TV permissions independently. Require manual approval unless the owner opted that account and kind into automatic approval before submission. Setup creates the owner only in an empty user table. No API removes the owner.
- Use local password sign-in with argon2id and scs sessions, plus API keys for integrations. The owner links their own Plex account (plex.tv PIN) and Silo profiles (Silo device pairing) by signing in to each, and can then sign in with Plex. The Silo account link covers viewers and signs nobody in. Keep only what identifies a linked account, never its token; a Plex account no user linked signs nobody in and creates no user. The Plex PIN also connects Plex and obtains its owner token. Keep Authentik OIDC deferred.
- Owners and enabled requesters can link their own Jellyfin, Emby and Silo profiles in Account and then sign in. Silo uses Quick Connect, opening Silo's `/activate` page with the code filled in, so nobody types a code. Key a Silo profile link by Silo's native installation identity and the Jellyfin-compatible user ID. Let the owner link or sign in with Silo only through a profile on the connection key's account that is its one profile or has a PIN. Silo records no PIN state with an approval, so require that protection from before the code was issued, with the profile unchanged until curatebrr accepts the approval. Keep `/auth/profiles` private to the current browser session. Require an explicit owner choice per connection, a public label, HTTPS unless the owner allows HTTP, and a fresh native proof on that installation for every link or sign-in. Never match names, enroll accounts, import roles or retain a user token. Keep only the encrypted Quick Connect challenge for cleanup until revoked or expired. Restart invalidates the browser attempt. Require unlinking before replacement.
- Write Silo, Plex, Jellyfin, Emby and arr clients in-house under `internal/`. Use the configured Silo address. Keep storage anchors and path mappings optional. Never assume a particular Docker network or mount layout.
- Give every Go file a GPL-2.0-or-later SPDX header. Keep table-driven testify tests beside the code they test.
- Describe the REST API under `/api` in `docs/openapi.yaml`; use server-sent events for live updates.
- When a deferred lint rule has no remaining baseline findings, promote it to the base tier. Biome uses its recommended preset; stricter presets need maintainer approval.
- Keep one viewer and play model across media servers, with an adapter per kind. Verify each Jellyfin and Emby capability on its own server. Keep unproven actions unavailable.
- A user's linked accounts form their person, and a viewer a link covers joins it when it first appears. Otherwise only the owner joins viewers into a person. Owner linking of other viewers is deferred. Suggestions never join them automatically; separating a person or unlinking an account restores its viewers. Count a person once in stats.
- Add no playback Discord notices, stream stop or message controls, or IP geolocation. Keep plays forever and include music track plays in stats behind a media type filter.
- Keep unreported play fields null and show them as Unknown, never as zero.

- **Refresh-queue model.** A change to code covered by `.agents/skills/verify-refresh-queue` must update its model or record "no effect". CI's drift check enforces this.
- **Copy autobrr/qui.** Follow its code conventions, preferring qui when it differs from autobrr/autobrr. Current exceptions are SQLite without Postgres, Biome instead of ESLint, image `ghcr.io/curatebrr/curatebrr`, and port 7477. Explain other departures in the PR.
- **Avoid full library scans.** Support remote storage. Never depend on walking media files or forcing a full library scan on a media server. Refresh a single title and confirm its result through the media server and arr APIs instead.
- **Media servers.** Use built-in APIs without plugins. Treat collection paths as virtual. Verify the mapped file within a selected library before sending anything. Send exact Modified notices to restricted Jellyfin. Check Emby permissions by library GUID, refresh exact indexed leaves by ID without replacing metadata or images, and notify Modified only on a proven miss. Never treat denial as absence. Confirm current files separately by exact path and positive size. Preserve Silo priority and require a complete request on one server. Keep comparison on Plex and Silo. For Jellyfin and Emby, record only sessions observed for the restricted connection profile in permitted, selected libraries. Mark watched at a directly observed 90% of a known positive runtime. Keep unseen history unknown and grant no time across gaps. Maintainerr-style cleanup stays deferred. Talk to Silo through its native `/api/v2` API, not its Jellyfin-compatible layer, which lacks the calls curatebrr needs. The one exception is Quick Connect for sign-in, at the address Silo advertises.
- **Branches.** `develop` is the default and integration branch. Open every PR against `develop`. PRs are squash-merged and the PR title becomes the commit message, so titles follow Conventional Commits. A release fast-forwards `main` to a tested `develop` commit. Never open a PR against `main`.
