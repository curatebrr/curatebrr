# Lidarr webhook fixtures

These payloads are source-derived, not recorded. They contain invented paths,
identifiers and file sizes. No live Lidarr or media-server calls produced them.

Pinned source: Lidarr/Lidarr commit
`0da14541927e22c7e5f6edc0dbe929ffdd8ad402`, under
[`src/NzbDrone.Core/Notifications/Webhook/`](https://github.com/Lidarr/Lidarr/tree/0da14541927e22c7e5f6edc0dbe929ffdd8ad402/src/NzbDrone.Core/Notifications/Webhook).

<!-- Source-derived, not recorded. Commit and paths above pin the fixture contract. -->

- `WebhookBase.cs`, `BuildOnReleaseImportPayload`, and `WebhookImportPayload.cs`
  define import and upgrade. Both use `Download`; upgrades set `isUpgrade` and
  include `deletedFiles`.
- `WebhookRenamePayload.cs` and `WebhookRenamedTrackFile.cs` provide
  `renamedTrackFiles`, with `path` and `previousPath` for each track.
- `WebhookAlbumDeletePayload.cs` and `WebhookArtistDeletePayload.cs` contain
  `deletedFiles` as a boolean. `WebhookAlbum.cs` has no path, so album delete
  falls back to `artist.path`, rather than inventing an album folder from its title.
- `WebhookTrackFile.cs` supplies absolute track paths. `WebhookArtist.cs`
  supplies the artist path. `WebhookEventType.cs` supplies PascalCase event names.

Verification against a recorded Lidarr webhook payload remains open.
