// SPDX-License-Identifier: GPL-2.0-or-later

// Shapes follow Tautulli 5bab508 webserve.get_history and datafactory's output row.
export function tautulliRow(index, config = {}) {
  const id = index + 1
  const type = ["movie", "episode", "track"][index % 3]
  const owner = index % 2 === 0
  const row = {
    row_id: index % 2 ? String(id) : id,
    user_id: owner ? "9001" : 42,
    friendly_name: owner ? "Owner old alias" : "Shared viewer",
    rating_key: String(100 + (index % 3)),
    media_type: type,
    title: `Historical play ${id}`,
    grandparent_title: type === "episode" ? "Series" : "",
    guid:
      type === "movie"
        ? "com.plexapp.agents.themoviedb://70001"
        : type === "episode"
          ? "com.plexapp.agents.thetvdb://70002/0/2"
          : "mbid://track-id",
    started: index % 2 ? String(1700000000 + index * 100) : 1700000000 + index * 100,
    stopped: 1700000000 + index * 100 + 50,
    play_duration: index % 2 ? "40" : 40,
    duration: 40,
    paused_counter: "10",
    media_index: type === "episode" ? "2" : type === "track" ? "1" : "",
    parent_media_index: type === "episode" ? "0" : "",
    player: "Living room",
    platform: "Linux",
    location: "lan",
    transcode_decision: "direct play",
  }
  if (config.modernEpisodes && (id === 2 || id === 5)) {
    row.rating_key = id === 2 ? "2001" : "2002"
    row.guid = id === 2 ? "plex://episode/5ea3e26f" : "com.plexapp.agents.thetvdb://393189/1/2"
    row.grandparent_title = "Andor"
    row.parent_media_index = "1"
    row.media_index = id === 2 ? "1" : "2"
  }
  if (config.reportSections && id === 3) {
    row.section_id = "4"
    row.section_name = "Music"
  }
  if (config.straddle && id === 2400) {
    row.rating_key = "999"
    row.stopped = 1700000000 + 2400 * 100 + 50
  }
  if (config.malformed && id === 7) row.media_index = "bad"
  return row
}
export function tautulliPage(config, offset) {
  const deleted = new Set(config.deleted || [])
  const ids = Array.from({ length: config.count }, (_, i) => i).filter(i => !deleted.has(i + 1))
  return { recordsFiltered: ids.length, data: ids.slice(offset, offset + 1000).map(i => tautulliRow(i, config)) }
}
