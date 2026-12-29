# Groups and connection uses

After creating the owner account, choose any combination of **Requests**, **Playback** and **Refreshes**. Reopen **Connections → Manage groups** at any time to change selections. You can turn all groups off and still manage connections, test them and link accounts.

Each connection has its own use switches. Adding a connection preselects supported uses for your active groups; review them before saving. **Pause** halts new work for a connection without clearing its saved uses.

| Group | Start with | Optional features |
| --- | --- | --- |
| Requests | Radarr, Sonarr or Lidarr | Discover, availability, household access, tags and request rules |
| Playback | Any media server | Recording, play history, Play stats and Tautulli import |
| Refreshes | An arr and a media server | Confirmation, retries, daily comparison and report-only comparison |

Choose **Recently added** separately per group and per eligible Plex or Silo server, or use **Turn off Recently added everywhere**. Enable Discord, storage anchors and path mapping only where needed.

## Navigation and defaults

- Fresh installations start with **Refreshes** enabled, **Recording** enabled for Playback, and all seven [outside sources](outside-sources.md) off. Upgrades preserve existing uses and provider choices.
- Landing pages follow your active groups: **Discover** (or **Search**) for Requests alone, **Playing** for Playback alone, **Activity** for Refreshes alone, or **Home** when combined. Valid bookmarks take precedence.
- A temporary service outage leaves navigation intact. An owner visiting a page that is off sees **Turned off**. If the page is on but lacks a required connection or setting, it says **Needs setup** and names what is missing. Both link to **Connections**. Disabled API routes return `404`.
- When an owner session expires, sign-in returns to the page that was open. A settings outage shows **Settings unavailable. Reload** instead.
- Requesters see only their permitted **Discover** or **Search** screens, or a private pause message when Requests is paused.

## Pausing and resuming

- Pausing a connection stops new work while letting in-flight calls and already-queued refreshes finish. Each server keeps its own evidence and delivery receipts across pauses.
- Turning confirmation off leaves sent refreshes without scheduling passes. Turning retries off keeps held retries on hold until re-enabled. Report-only comparison never queues repairs.
- Playback can show live streams without recording. Stored history stays visible when recording is off; resumed recording and Tautulli imports skip plays that overlap a recording gap.
- Owners can read, preview and save group settings through `/api/groups` and `/api/groups/preview`. See [docs/openapi.yaml](openapi.yaml).
