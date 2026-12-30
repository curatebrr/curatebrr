# Sign-in and account

The owner creates the first local account on first run, signs in with username and password, stays signed in across reloads and restarts, and signs out. Account generates or rotates the integration API key without ever rendering it. The owner links their own Plex account and Silo profiles by signing in to each, can then sign in with Plex (Silo is link-only), and Users lists linked people. Owners and enabled requesters can also link and sign in with their own Jellyfin and Emby profiles on each installation the owner offers.

## Sub-features

- `auth-base-url` keeps sign-in, cookies, links, assets and live events under the configured path.
- `auth-owner` denies every owner route to a requester session, including requests by ID, tags, account management and live events. An open owner event stream ends on logout or account switch.
- `auth-requester` accepts only an enabled local requester session under `/api/household`. Disabling and then re-enabling the requester must leave earlier sessions invalid. Movie and TV grants and automatic approval are independent.
- `auth-setup` creates the owner on first run with a password of at least 12 characters and a matching confirmation; setup refuses once any user exists.
- `auth-sign-in` signs in, rejects a wrong password with an alert, and returns to the requested page.
- `auth-persist` keeps the session across reload and server restart; the cookie is HttpOnly and SameSite=Lax.
- `auth-sign-out` ends the session and guards every route. If a valid session is back before the check finishes, the page opens for that session without a reload.
- `acct-api-key` generates and rotates the key (rotation needs confirmation in `Rotate API key?`; `Cancel` keeps the old key). The one-time dialog offers `Copy API key`, plus `Download key` after a copy fails or when the clipboard is unavailable; the key is never rendered as text. The old key stops working after rotation.
- `acct-link` links Plex (its PIN page opens in a window of its own, no code shown) or Silo (device pairing, then a profile choice) from `Linked accounts`, and unlinks from the same row. Linking forms the user's person, so Play stats count the linked viewers once; unlinking restores them. Plays never change, and the paired Silo session is revoked at once.
- `auth-linked-sign-in` signs in with `Sign in with Plex` once linked; an account nobody linked is refused with an alert and no session. The Silo account link alone offers no Silo sign-in.
- `auth-profiles` offers only enabled public labels. Owners and enabled requesters use Account to link Jellyfin through Quick Connect, Emby with a password or Silo through Quick Connect on Silo's own `/activate` page opened with the code filled in, then verify again at sign-in.
- `auth-silo` (real Silo only, `journeys/silo-sign-in.mjs`): no typed code, the approve window and its blocked-popup fallback, a wrong or unlinked profile refused, the owner PIN rule on a shared account (including a PIN set after an approval, in `internal/auth` tests), a 30-day session, sign-out, and the Silo login signed out with no stored token. Check unlink before replacement and local password fallback. Requesters see only their own links and no integration keys.
- `viewers` lists people linked by sign-in with their accounts and media servers, or the empty state pointing to Account.

## How to get to it (user POV)

- Any URL before an owner exists redirects to `/setup`.
- Any URL without a session redirects to `/sign-in?returnTo=...`. An open owner page does the same when its session expires. See `setup-and-session` in [Group settings](groups.md).
- Creating the owner opens the group chooser. Owner sign-in returns to a permitted bookmark or the [selected landing page](groups.md). With all groups disabled the owner opens Connections and the requester sees Requests are paused. Account stays available to both.
- `Sign out` in the sidebar footer, the phone drawer footer and on `Account`; sidebar `Account`, or phone `More` then drawer `Account` for the key and `Linked accounts`.
- Sidebar `Users`, or phone `More` then drawer `Users`.

## Driving it with verify.mjs

Preconditions:

- Setup: `node $V start --empty`. Linked accounts: `node $V start --plex-tv`, then `fixture watching` and `fixture people`. Everything else: seeded instance.

- **Owner boundary.** Run the owner upgrade check in SKILL.md. The route walk exercises the production router with an existing session and key whose user lost the owner role, including a direct link to the current owner's saved request. Expect 403 throughout, 401 when anonymous and 404 outside the mount. The same walk verifies the separate household operations, including screen permissions and denies all owner routes to a signed-in requester. Run `go test -race ./internal/api ./internal/requests ./internal/auth ./internal/store -run "Household|Requester"` for two users, direct API calls, an upgrade from manual decisions, changed grants, playback privacy and destination selection.
- **Runtime path.** Follow Runtime subpaths in SKILL.md. The copied Radarr URL must retain the prefix when switching to loopback. A request from another origin must fail with 403.
- **Setup.** `node $V drive <journey>` on an `--empty` instance completes heading `Create owner account` with `Username`, `Password`, `Confirm password` and button `Create owner account`, and captures `setup`. The journey then runs signed in on the chooser. For profile-only setup, clear all three groups and click Continue.
- **Wrong password.** Click `Sign out`, fill `Username` and a wrong `Password`, click `Sign in`; an `alert` appears and `api("GET", "/api/auth/me")` is 401.
- **Sign out.** `node $V drive sign-out` on a seeded instance. It holds the session check, signs in again through the real endpoint and expects only `Closing session…` until the check answers. Then it expects the landing page of whoever is signed in, `Sign in`, or `Unable to check sign-in` for an outage, with at most three session checks. The three widths take turns signing in because the server refuses more than two password checks at once.
- **API key.** On `/account` click `Generate API key`; `API key set.` appears, the page HTML does not contain the key from the `POST /api/auth/api-key` response, and `X-API-Key: <key>` on `/api/auth/me` answers 200. `Rotate API key` opens dialog `Rotate API key?`; confirm, and the old key answers 401.
- **Linked accounts.** `node $V drive account-linking`. Approving on plex.tv or Silo is a `route` (see SKILL.md's stub notes); clear it after, or the next attempt is approved at once.
- **Profile sign-in.** Drive `profile-sign-in` on fresh empty instances at root and behind Swizzin. Expect five temporary logout acknowledgements including a refused unlinked profile with local sign-in guidance, two distinct profile links and no owner access after either requester sign-in. Use `go test -race ./internal/auth -run 'QuickConnect|Emby|Profile'` for cancellation, restart, provider and account replacement.
- **Full flow.** Run the regression lane `node web/e2e/auth.mjs`; it prints `PASS: setup and validation, ...` and writes `.evidence/auth/*.png`.

## Gotchas

- `--empty` and seeded instances share the password `test-only-owner-password`; never use a real password.
- Restart persistence needs a server restart, which the live helper does not do mid-drive. Use `auth.mjs`.
- Linking Silo needs a Silo connection; the seed has one. Without `--plex-tv`, Plex linking fails with `Plex sign-in unavailable`.
- Mask the key textbox in screenshots with `capture(label, expected, undefined, [page.getByRole("textbox", { name: "API key", exact: true })])`; the key must never appear in evidence.
