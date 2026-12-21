# Import Plex history from Tautulli

Add a Tautulli connection in Connections with its URL and API key, then choose **Import history**. Its key uses the existing encrypted credential store. Progress stays on the connection. Errors can be retried with **Resume import**; an interrupted running import resumes on startup. A completed import offers **Run again**. Each new run scans from the beginning, deduplicates existing plays, corrects prior row facts with fresh non-NULL evidence, and never replaces known evidence with NULL.

The cutoff is the earliest start among stored recorder plays and open streams for the matched Plex installation. Without recorder data, only rows that ended before the import began qualify. A matching viewer and ratingKey interval overlapping a recorder play or open stream is skipped separately. Silo plays are retained. The result includes rows read, total, imported, cutoff/overlap/malformed skips and Watched true/false/unknown counts for comparing against Tautulli's count.

Tautulli is an import source, not a media server. Its `get_server_info.pms_identifier` must match a configured Plex connection's `/identity.machineIdentifier`. No library scan or file walk runs.

## Contract sources

The parser and source-shaped fixtures are checked against Tautulli commit [`5bab508b47690147ec1446a6370365190d51e1cf`](https://github.com/Tautulli/Tautulli/tree/5bab508b47690147ec1446a6370365190d51e1cf):

- [`webserve.py`, get_history](https://github.com/Tautulli/Tautulli/blob/5bab508b47690147ec1446a6370365190d51e1cf/plexpy/webserve.py#L1969) documents `grouping=0`, `include_activity=0`, `include_archived=1`, `order_column=started`, `order_dir=asc`, `start` and `length=1000`. Every command, including `get_users`, is paced at one per second.
- [`datafactory.py`](https://github.com/Tautulli/Tautulli/blob/5bab508b47690147ec1446a6370365190d51e1cf/plexpy/datafactory.py#L288) subtracts paused time in `play_duration`. `duration` is its backward-compatible alias, not media runtime. The import prefers `play_duration`, falls back to `duration`, and does not subtract pauses twice. Unreported runtime and positions stay NULL.
- [`get_server_info`](https://github.com/Tautulli/Tautulli/blob/5bab508b47690147ec1446a6370365190d51e1cf/plexpy/webserve.py#L4331) reports `pms_identifier`.
- The [Tautulli wiki API reference](https://github.com/Tautulli/Tautulli/wiki/Tautulli-API-Reference) redirects to the [current reference](https://docs.tautulli.com/api-reference).

The import takes the library from `section_id` and `section_name` or `library_name` when present. The pinned [history response](https://github.com/Tautulli/Tautulli/blob/5bab508b47690147ec1446a6370365190d51e1cf/plexpy/datafactory.py#L576-L623) omits those fields. If both the row and the stored play lack a library, the import uses the section Plex reports for the same ratingKey in the existing metadata batch. This gives the library at import time. Removed items without a reported section stay unknown. **Run again** can fill or correct a library on the same play.

Watched comes from Plex `/status/sessions/history/all`, matched by account, ratingKey and viewedAt within the play interval plus two minutes. Reads use sequential pages of 1,000. Item existence uses metadata batches of up to 500 ratingKeys. A matching view is true; an existing item with a successful history read and no matching view is false. Missing items without a view, failed reads, and unknown fields stay NULL. Neither Tautulli's `watched_status` nor its percentage decides Watched.

Episodes without a series TVDB id collect their distinct grandparent ratingKeys for a second bulk metadata read, also in batches of up to 500 keys per request. A 1,000-row page therefore adds at most two show requests, only when those episodes need a series id. The recorder's show GUID parser supplies the verified series identity. A failed show batch leaves only its series ids unknown; successful batches still fill their episode ids when the page commits. Existing known ids are retained. An episode whose own Plex identity carries a series TVDB id keeps it, even when another episode caused the show to be read.

Silo's `/api/v2/admin/history-imports/runs` exists in both [build-1353](https://github.com/Silo-Server/silo-server/blob/aa8b53eb45c834330d36519d957757b6b64319b8/internal/apiv2/admin_history_import_runs.go#L176) and [current main](https://github.com/Silo-Server/silo-server/blob/cdf344f9d238ee5e11e04a581538ab14f85b96c8/internal/apiv2/admin_history_import_runs.go#L208). Before writing any plays, the import pages those records and sums `history_created` for `source_type=plex`. This reports potential overlap across the configured Silo connections, not an exact row match with this Tautulli import. If Silo cannot report the count, overlap stays unknown with a reason. No Silo record is changed.

## Source shapes and owner identity

At the pinned commit, [`pmsconnect.py`](https://github.com/Tautulli/Tautulli/blob/5bab508b47690147ec1446a6370365190d51e1cf/plexpy/pmsconnect.py#L869) and [`activity_processor.py`](https://github.com/Tautulli/Tautulli/blob/5bab508b47690147ec1446a6370365190d51e1cf/plexpy/activity_processor.py#L432) retain empty movie indexes. `datafactory.py` returns those fields unchanged. Numeric fields accept JSON numbers, numeric strings, empty strings and null. Empty strings and null remain NULL. The verification stub includes movie, episode and track rows with these shapes.

Tautulli's [`get_users`](https://github.com/Tautulli/Tautulli/blob/5bab508b47690147ec1446a6370365190d51e1cf/plexpy/users.py#L776) identifies its admin through `is_admin`. The admin's plex.tv `user_id` maps to Plex's local owner account `1`, matching the recorder, overlap check and per-account completion history. Other user ids are unchanged. Tautulli user ids and Plex local account ids are therefore not identical for the owner.

## Recovery and bounds

An offset is not a durable cursor when earlier source rows can be removed or added. Imports keep per-run row observations, rescan from the start after recovery, and perform reconciliation passes until a full pass sees no unseen rows and no source-count change. Only unseen rows require Plex reads within a run. Rows and their observations commit together. `rowsRead` counts distinct observed rows; `rowsFetched` includes reconciliation reads. If Tautulli deletes a row already imported, curatebrr retains that play, so distinct rows read can exceed the source's current total.

Changing the Tautulli URL binds the next run to a fresh checkpoint. Two Tautulli installations for one Plex server can reuse row ids; the unique Plex server/row-id key deduplicates those collisions. This is a known limitation.

Plex completion reads have a maximum of four pages of 1,000 views per Tautulli page, with a 2 MiB response-body bound per read and at most 1,000 decoded rows per response. An exhausted budget leaves completion NULL. A failed item read preserves row and GUID identities with new completion evidence NULL; a rerun retains any previously known flag. A missing ratingKey still links through a stored GUID; it is considered gone only if neither resolves. Re-running can fill missing evidence. Imported plays never advance a viewer's recorder last-seen timestamp.

Fresh Tautulli row facts and the corrected viewer mapping win on rerun, including a newly matched Plex completion flag. Provider IDs and Plex GUIDs replace known identity only from identity fields in a successful Plex item or show response or a stored GUID match; an uncertain parser fallback can fill a missing ID but cannot replace a known one. This lets reruns repair the old owner-account mismatch without degrading identities during an outage.
