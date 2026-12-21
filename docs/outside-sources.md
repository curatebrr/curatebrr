# Outside sources

Once the owner saves [group settings](groups.md), each outside source requires its own selection. Until then, existing installations keep their current behavior. A key in the build or server configuration only makes a service available. Turning a source off leaves the key and saved requests intact.

| Source | What it permits |
| --- | --- |
| TMDB API | Video discovery, title and collection details, exact identity lookups and request routing metadata. |
| TMDB images | TMDB posters and backdrops. An arr may supply a poster even with the API off. Reading image configuration from TMDB requires both switches. |
| TVDB images | TVDB posters, including those returned by Sonarr. |
| MusicBrainz | Album search fallback and direct release lookups that need MusicBrainz. Lidarr can still use known MusicBrainz IDs. |
| Fanart.tv | Artist photo lookup and images hosted by Fanart.tv. |
| Cover Art Archive | Cover images and their redirects to archive.org. |
| Other remote posters | Artwork from other hosts, including images supplied by Lidarr. This switch cannot enable a named provider. |

Discover can show the Lidarr calendar on its own. With no eligible discovery rows, Requests can use Search. Arr search and deep links do not require outside metadata. Cards without artwork show the title. Selected Plex libraries can still supply their own artwork.

## Saved and in-flight results

An arr sync can retain a poster address locally without fetching a picture. The API checks the host before returning a fresh or saved poster, including nested music results, play history and recent additions. The music image cache separates source selections and eligible connection revisions. Both a cache hit and a read from a provider must still be permitted when the server returns the image.

After a selection, catalog responses carry a `Curatebrr-Sources` header for the current audience. Household catalog responses can name only TMDB API and image permissions. The browser checks current permissions before loading images from older results, including shelf preloads and backdrop fallbacks. A delayed response cannot supersede a newer permission update. The header describes the response and never grants access to a server operation.
