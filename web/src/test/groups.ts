import type { GroupResponse } from "@/lib/groups"

export function ownerGroups(extra: Record<string, string> = {}): GroupResponse {
  const kinds: Record<string, string> = {
    radarr: "radarr",
    sonarr: "sonarr",
    lidarr: "lidarr",
    plex: "plex",
    silo: "silo",
    tautulli: "tautulli",
    discord: "discord",
    ...extra,
  }
  const entries = Object.entries(kinds)
  const connections = Object.fromEntries(
    entries.map(([id, kind]) => {
      const media = ["plex", "silo", "jellyfin", "emby"].includes(kind)
      return [
        id,
        {
          requests: kind !== "tautulli" && kind !== "discord",
          refreshes: kind !== "tautulli",
          playback: media || kind === "tautulli",
          recentlyAdded: kind === "silo" || kind === "plex",
          paused: false,
        },
      ]
    })
  )
  const selected = (use: "requests" | "playback" | "refreshes" | "recentlyAdded") =>
    Object.fromEntries(entries.filter(([id]) => connections[id][use]).map(([id]) => [id, true]))
  const common = ["anchor", "mapping", "recentlyAdded"]
  const enabled = (names: string[]) => Object.fromEntries(names.map(name => [name, true]))
  const ready = (names: string[]) => Object.fromEntries(names.map(name => [name, "ready" as const]))
  const requests = [...common, "availability", "household", "discover", "tags", "rules"]
  const playback = [...common, "recording", "tautulli"]
  const refreshes = [...common, "confirmation", "retries", "comparison", "discord"]
  const sources = ["tmdbApi", "tmdbImages", "tvdbImages", "musicBrainz", "fanart", "coverArtArchive", "remotePosters"]
  return {
    version: "saved",
    setupPending: false,
    kinds,
    settings: {
      connections,
      sources: enabled(sources),
      groups: {
        requests: { enabled: true, options: { ...enabled(requests), discord: false } },
        playback: { enabled: true, options: { ...enabled(playback), discord: false } },
        refreshes: { enabled: true, options: { ...enabled(refreshes), reportOnly: false } },
      },
    },
    resolved: {
      groups: {
        requests: { state: "ready", connections: selected("requests"), options: ready(requests) },
        playback: { state: "ready", connections: selected("playback"), options: ready(playback) },
        refreshes: { state: "ready", connections: selected("refreshes"), options: ready(refreshes) },
      },
      sources: ready(sources),
      recentlyAdded: selected("recentlyAdded"),
      videoDiscovery: true,
      albumDiscovery: true,
      albumConfirmation: true,
    },
  }
}

export function radarr(configured: boolean) {
  const data = ownerGroups()
  data.kinds = { radarr: "radarr" }
  const { groups } = data.resolved
  groups.playback.state = groups.refreshes.state = "off"
  groups.requests.connections = { radarr: true }
  data.resolved.recentlyAdded = {}
  data.resolved.sources.tmdbImages = configured ? "ready" : "off"
  data.resolved.albumDiscovery = false
  data.resolved.videoDiscovery = configured
  groups.requests.options.discover = data.resolved.sources.tmdbApi = configured ? "ready" : "needsSetup"
  return data
}
