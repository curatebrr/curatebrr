import { useSyncExternalStore } from "react"
import { appPath } from "@/lib/app-path"

const domains = {
  tmdbImages: ["tmdb.org", "themoviedb.org"],
  tvdbImages: ["thetvdb.com", "tvdb.com"],
  musicBrainz: ["musicbrainz.org"],
  fanart: ["fanart.tv"],
  coverArtArchive: ["coverartarchive.org", "archive.org"],
}

const subscribers = new Set<() => void>()
function subscribe(notify: () => void) {
  subscribers.add(notify)
  return () => subscribers.delete(notify)
}

function permissions(header: string) {
  const ready = new Set(header.split(","))
  const allows = (name: string) => ready.has(name)
  function image(value?: string | null) {
    if (!value || !header) return undefined
    if (value.startsWith(appPath("/api/music-art/"))) {
      const track = value.startsWith(appPath("/api/music-art/track/"))
      return track || allows("library") || allows("fanart") || allows("coverArtArchive") || allows("remotePosters")
        ? `${value}${value.includes("?") ? "&" : "?"}sources=${encodeURIComponent(header)}`
        : undefined
    }
    const url = URL.parse(value)
    if (!url || !["http:", "https:"].includes(url.protocol)) return undefined
    const host = url.hostname.replace(/\.+$/, "")
    if (host === "api.themoviedb.org") return undefined
    const source = Object.entries(domains).find(([, names]) =>
      names.some(name => host === name || host.endsWith(`.${name}`))
    )?.[0]
    return allows(source ?? "remotePosters") ? value : undefined
  }
  return { header, allows, image }
}

let current = permissions("")

let sequence = 0
let applied = 0

export function sourceUpdate() {
  const started = ++sequence
  return (header: string) => {
    if (started > applied) applySources(header, started)
    return current.header === header
  }
}

export async function fetchWithSources(input: RequestInfo | URL, init?: RequestInit) {
  const update = sourceUpdate()
  const response = await fetch(input, init)
  const header = response.headers.get("Curatebrr-Sources")
  if (header !== null) update(header)
  return response
}

export function applySources(header: string, started = ++sequence) {
  applied = started
  if (header === current.header) return
  current = permissions(header)
  for (const notify of subscribers) notify()
}

export const outsideSources = () => current
export function useOutsideSources() {
  return useSyncExternalStore(subscribe, outsideSources)
}
