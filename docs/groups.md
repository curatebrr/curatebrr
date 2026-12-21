# Feature settings preview

Owners can read `GET /api/groups` and send the returned `settings` object with edits to `POST /api/groups/preview`. Both operations read local configuration only. The response includes `active: false`. No endpoint saves choices or changes the running app yet. The [OpenAPI contract](openapi.yaml) lists the options, supported uses and seven independent outside sources.

## Installation and upgrade

Migration 0052 records the schema origin once. An empty database with earlier migrations is existing even if it has no connections or owner. A database created by a build with 0052 has origin fresh forever. Use `Store.FreshSchema()` to tell whether this launch started from scratch. A later launch on a database created during staging must preserve the setup as an upgrade.

No rows in `feature_groups` means unchosen. For compatibility the preview shows all existing uses supported by each connection kind, with existing provider opt-outs. Workers and screens continue their previous behavior while staging. Never use the preview to start a job. New installations at activation will start with Refreshes selected, recording selected for Playback, and every outside source off. The initial Requests-only choice selects Discover. Preserve an explicit opt-out.

## Reading a selection

Read `Store.GroupSettings` with configured key and anchor presence, then call `snapshot.Settings.Resolve(snapshot.Connections, providers)`. Group, option and source states describe setup. A provider outage changes health separately.

- Require `Allows(group, id)` for core work and check the applicable option and source for each optional action. A selection cannot grant account access, bypass file checks or establish a matching Plex identity for Tautulli. Pause retains selections.
- Discover uses the TMDB API for video and Lidarr's calendar independently for upcoming albums. Requests alone opens Discover when either path is ready. Otherwise use Search. A valid deep link takes precedence.
- Recording is optional for live streams. Tautulli import requires recording and an eligible Plex connection. Recently added reads selected Plex or Silo libraries through its own server selection, independently of recording and other uses.
- Radarr and Sonarr can poll for imports. Whole-title deletion still needs a webhook. Lidarr needs a webhook for refreshes and Plex for album confirmation. Retries need confirmation. Comparison uses Plex or Silo video and can run in report-only mode.
- Each outside source needs its own ready state. A configured key alone grants no permission to load artwork. Check each returned URL and each subsequent lookup separately when applying these settings.

`Store.SaveGroupSettings` accepts a snapshot and complete choices in one transaction. Re-read after a conflict. Changes to options and uses advance the affected group revisions without changing connection identity, credential revision or Arr generation. Source choices are independent of those revisions. Read current source permission at the point of use.

## Running work after a choice

Read `Store.Runtime` at the start of work. Check the group, connection and option again before each upstream operation. Health is separate from setup. Connection tests and account links stay available. Existing access checks run first. A disabled feature route returns 404. The route table test rejects a new API operation without a classification.

Requests and Refreshes share Radarr and Sonarr inventory. One can stop without resetting the other's cursor. When both stop, the next active poll restores current inventory before reading history. Each source and destination has its own pause intervals. The five-minute history overlap can return an import for the first time after a pause. Older history updates inventory without creating a new refresh for that use, even if the import predates the pause. The first eligible timestamp is the resume time itself. A server that stayed active can still refresh for the same import. Webhooks without an upstream timestamp use the time they reached curatebrr.

A pause keeps refreshes already accepted into the pending or held queue and lets calls already sent finish. A second import to the same folder resets the quiet period. Each server keeps its own earlier file evidence and delivery receipt, so a paused server can resume without taking on changes from the gap. On resume, dispatch checks current files or the Lidarr identity supplied by the webhook. A path-only music event keeps its original folder intent. A superseded target closes without a scan. A receipt for a call sent before the pause still counts. A confirmation retry or an owner retry of a mismatch is a separate attempt. Turning retries off keeps a held attempt on hold until retries are enabled again. As with ordinary dispatch, a crash between remote acceptance and the local receipt can repeat a write. Turning confirmation off leaves a Sent receipt without scheduling another pass. Report-only comparison never queues repairs.

Playback can stream without recording. A recording gap invalidates open samples. Resumed history and Tautulli imports skip plays overlapping a gap, including earlier gaps across restarts. Stored history remains available when recording is enabled again.
