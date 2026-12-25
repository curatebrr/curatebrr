# curatebrr

curatebrr keeps the media servers (Plex, Silo, Jellyfin and Emby) and the arrs that feed them in agreement, and will later build curated playlists and collections from that shared picture.

## Language

### Groups

**Group**
Requests, Playback or Refreshes. The owner chooses groups independently and can turn individual options on or off.

**Use**
Permission for one connection to participate in a group or in Recently added. Pause suspends work for the connection without clearing its uses.

**Needs setup**
A selected feature lacks a required connection or setting. A temporary outage leaves the selection and navigation intact.

### Access

**Owner**
The local user who administers curatebrr. A linked Plex account or Jellyfin, Emby or Silo profile can identify that user at sign-in. A viewer or person records playback identity and grants no access.

**Requester**
A local account created by the owner with separate permissions to request movies and TV. A requester can see their own decisions and availability. A viewer or person never grants these permissions.

**Household default**
The owner-selected lookup connection for movies or TV. A matching request rule can send the request to another destination.

### Library

**Media server**:
One installation of an app that presents titles to viewers, such as a Plex server. curatebrr can connect to several Plex, Silo, Jellyfin and Emby installations at once. Jellyfin and Emby support health checks, selected file refreshes, video request confirmation, playback tracking and optional profile sign-in.
_Avoid_: server, player, instance

**Plex GUID**:
A Plex metadata identity such as `plex://movie/…`, `plex://show/…` or `plex://album/…`. It identifies a title rather than a file, version or server-local ratingKey.
_Avoid_: ratingKey, file identity

**Arr**:
A media acquisition app from the *arr family, such as Radarr, Sonarr, Lidarr, Chaptarr or Whisparr, that decides which file belongs to a title.
_Avoid_: PVR, starr app, downloader

**Library**:
A media server's own grouping of titles, such as Movies or TV, which curatebrr reads to learn what that media server has.
_Avoid_: section

**Selected library**:
A library chosen on one media server. Plex and Silo selections determine refresh and comparison coverage. Jellyfin and Emby selections store collection IDs. Dispatch checks the visible item or physical folder for each mapped file at delivery time. Emby uses the library GUID for permissions and the folder item ID for queries. A selection binds that item ID to the server and library GUID so a replacement cannot inherit it.
_Avoid_: managed section

**Path mapping**:
A rule, set for one media server, that turns an arr's path into the path that media server sees for the same folder. Without one, the paths are the same.
_Avoid_: rewrite, remote path

**Title**:
A single work that an arr manages and a media server presents, such as a movie or a show.
_Avoid_: item, media, entry

**Current file**:
The file an arr says belongs to a title, or to one of its episodes, right now.
_Avoid_: latest file, new file

**Import**:
An arr placing a file as a title's current file, whether the title is new or the file is an upgrade.
_Avoid_: download, grab

**Removal**:
An arr deleting a title's current file, or the title itself, without placing a replacement.
_Avoid_: delete, cleanup

**Rename**:
An arr changing the path of a title's current file or its containing folder without importing a replacement.
_Avoid_: import, upgrade

### Agreement

**Targeted refresh**:
Asking a media server to look again at one title's containing folder, such as a movie or season folder.
_Avoid_: scan, partial scan, autoscan

**Quiet period**:
A trailing period without a new event for a folder before its targeted refresh.
_Avoid_: fixed delay, debounce window

**Held refresh**:
A targeted refresh curatebrr owes a media server but is keeping back, because the media server or the storage it reads is unreachable.
_Avoid_: queued, pending, deferred

**Anchor**:
An optional file on shared storage whose presence indicates that the storage is connected.
_Avoid_: sentinel, canary, mount check

**Confirmation**:
Evidence from a media server's API that it reflects an arr's current file or removal.
_Avoid_: verification, check

**Pass**:
A scheduled check for confirmation of unconfirmed refreshes.
_Avoid_: confirmation timeout

**Album confirmation**:
Evidence that a Plex server's selected music libraries hold every expected track of a Lidarr-imported release group.
_Avoid_: album arrival, album scan

**Backfill**:
The initial import of a new or replaced arr connection's current library state.
_Avoid_: initial scan

**Mismatch**:
A title whose current file in the arr differs from what one media server has. A title can be a mismatch on one media server and confirmed on another.
_Avoid_: drift, desync, out of sync

**Request rule**:
An ordered condition that selects an arr connection and optionally a quality profile, root folder and tags for a movie, series or music request.

**Request tag**:
An existing tag on the selected arr, identified by its ID and label on that connection generation. A request combines rule tags with the owner’s selections and keeps existing tags.

**Request choice**:
An owner-defined label for a group of request rules, such as a preferred quality. A request uses the first matching rule with that label. Automatic routing uses rules without a label.

**Request defaults**:
The quality profile, root folder and applicable availability setting saved for one arr connection.
_Avoid_: global defaults, server settings

**Anime defaults**:
The Sonarr request settings saved for anime series on one connection.
_Avoid_: anime profile, anime connection

**TMDB collection**:
A movie franchise grouped by TMDB, such as Star Wars. It is distinct from a curated collection assembled on a media server.
_Avoid_: curated collection, playlist

### Playing

**Viewer**:
One Plex account or one Silo, Jellyfin or Emby user profile that plays titles on one media server. The interface calls a viewer a user. The code and API use viewer.
_Avoid_: account, watcher

**Person**:
A human represented by viewers joined across media servers. Play stats count a person once. A user's linked accounts form their person; otherwise only the owner joins viewers. curatebrr suggests viewers whose names match and never joins them itself.
_Avoid_: user, profile, household member

**Linked account**:
An identity a signed-in user proves they control. Plex covers one account across its accessible servers. A Silo account link covers the chosen profiles as viewers and signs nobody in. A Silo profile link covers one profile, approved with Quick Connect, and only signs in. Jellyfin and Emby each cover one profile per installation. Their identity is the provider, server ID and profile ID together. A linked sign-in opens the existing local account with its current access. curatebrr keeps no user login token.
_Avoid_: connection, Plex login, Silo login

**Connection login**:
The device login curatebrr creates when the owner signs in to a Jellyfin or Emby connection. It decides whose playback the connection covers. curatebrr signs it out when it is replaced or removed. Each one has its own device name on the server. A linked account is separate and grants the connection nothing.
_Avoid_: session token, linked account

**Stream**:
A title playing on a media server right now, for one viewer on one player.
_Avoid_: session, activity, now playing item

**Play**:
The stored record of one ended stream, including its viewer, title, start, end, play duration, paused time, progress and play method. Imported Tautulli plays are plays too.
_Avoid_: history entry, scrobble, view

**Play duration**:
Time spent playing a track, episode or movie. It can differ from both the runtime and the final position.
_Avoid_: time watched, watch time

**Completed**:
A play that the playback source or recorder marks complete.
_Avoid_: watched, finished, seen, viewed

**Watched**:
The movie and TV request stage for completed playback and the heading for play history on those title pages.
