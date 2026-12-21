# Groups and connection uses

Choose any combination after creating the owner. Reopen **Connections → Manage groups** to change it. You can turn everything off and still manage connections, test them and link accounts. Each connection has its own switches. Adding a connection selects supported uses for the groups you picked. Review those uses before saving. **Pause** preserves them.

| Group | Start with | Optional work |
| --- | --- | --- |
| Requests | Radarr for movies, Sonarr for TV or Lidarr for music | Discover, availability, household access, tags and rules |
| Playback | A media server | Recording, play history, statistics and Tautulli import |
| Refreshes | An Arr and a media server | Confirmation, retries, comparison and report-only comparison |

Choose Recently added separately for each group and on each eligible server. **Turn off Recently added everywhere** clears it across groups. Enable Discord, storage anchors or path mapping only where needed. A configured service can be temporarily unavailable without losing its place in navigation.

Requests alone opens Discover when configured, otherwise Search. Playback alone opens Playing. Refreshes alone opens Activity. Combined setups open Home when it has content. A permitted bookmark takes precedence. An owner opening a disabled page sees **Turned off**. A requester opens their own Discover or Search, or a private pause message. Owners and requesters never share a settings response.

## Installation and upgrade

A new database starts with Refreshes selected, Recording selected for Playback and all seven outside sources off. Choosing only Requests during setup selects Discover unless you explicitly changed it. Enable the TMDB API for video discovery. Its image switch is separate. TVDB images, MusicBrainz, Fanart.tv, Cover Art Archive and other remote poster URLs each have their own switch too. Bundled keys do not turn these on.

Migration 0052 recorded schema origin. Migration 0054 adds setup progress and a settings version. The server writes first-launch choices in the migration transaction. On a restart, unfinished setup resumes. Databases created before activation, including those created between migrations 0052 and 0054, keep supported connection uses and previous provider settings and opt-outs. This applies to empty databases too. A saved selection always wins.

Owners can read `GET /api/groups`, check a complete settings object with `POST /api/groups/preview` locally, and save it with its version using `PUT /api/groups`. Reopen after a conflict. See the [OpenAPI contract](openapi.yaml). Requesters get only their own screen permissions from `GET /api/household/screens`.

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
