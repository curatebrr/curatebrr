# Import Plex history from Tautulli

Add a Tautulli connection in **Connections** with its URL and API key, then choose **Import history**. Tautulli is an import source, not a media server. Its Plex server identifier must match a configured Plex connection. No library scan or file walk runs.

## Running and repeating imports

- Progress is saved on the connection. Use **Resume import** after an error; an interrupted import resumes automatically on startup.
- After completion, use **Run again** to rescan from the beginning. Reruns deduplicate existing plays, fill missing facts with fresh non-null evidence, and never overwrite known evidence with null.
- The import stops before the earliest recorded Plex play or open stream on that server (or before the import start time if no recorder plays exist) and skips plays that overlap recorder data or recording gaps.
- The import summary reports rows read, imported, skipped (cutoff, overlap, malformed) and Watched counts (`true`, `false`, `unknown`), plus any potential overlap with Silo Plex-history imports.

## How fields are resolved

- **Owner identity.** Tautulli's admin user maps to Plex local account `1` to match live recording and Plex view history.
- **Play duration.** Uses Tautulli's `play_duration` (or `duration` alias), which already excludes paused time. Unreported fields stay null (`Unknown`).
- **Completed (Watched).** Comes from Plex `/status/sessions/history/all`, not Tautulli's `watched_status` or percentage. Missing items or failed reads stay `Unknown`.
- **Libraries and series IDs.** When Tautulli omits library info or series TVDB IDs, curatebrr fills them from batched Plex metadata reads for the imported items.

## Known limitations

- Changing the Tautulli URL starts a fresh checkpoint.
- Two Tautulli installations pointing at the same Plex server can reuse row IDs, which deduplicate on `(server, row ID)`.
- Rows deleted from Tautulli after import remain in curatebrr.
