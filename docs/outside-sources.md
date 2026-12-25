# Outside sources

Once [group settings](groups.md) are saved, each outside metadata and artwork source is controlled by its own switch. Bundled or configured API keys make a service available but do not turn it on. Turning a source off keeps saved keys and requests intact.

| Source | What it permits |
| --- | --- |
| TMDB API | Video discovery, title and collection details, identity lookups and request routing metadata |
| TMDB images | TMDB posters and backdrops (reading TMDB image configuration requires both TMDB switches) |
| TVDB images | TVDB posters, including those returned by Sonarr |
| MusicBrainz | Album search fallback and direct release lookups (Lidarr still uses known MusicBrainz IDs) |
| Fanart.tv | Artist photo lookups and images hosted by Fanart.tv |
| Cover Art Archive | Album cover images and archive.org redirects |
| Other remote posters | Artwork from other hosts, including Lidarr-supplied images (never enables a named provider) |

Arr search, deep links and Lidarr's **Upcoming albums** work without outside sources. Cards without artwork show the title, and selected Plex libraries can still supply their own artwork.

When a source is off, curatebrr withholds remote image URLs from that host across both live and saved results.
