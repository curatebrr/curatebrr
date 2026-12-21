import { outsideSources } from "@/lib/outside-sources"
import { infiniteQueryOptions, type QueryClient, queryOptions, useQuery } from "@tanstack/react-query"
import { useEffect, useState, useSyncExternalStore } from "react"
import { z } from "zod"
import type { TitleRef } from "@/components/title-link"
import { apiRequest } from "@/lib/ui-api"

const text = z.string().nullable()
const count = z.number().nullable()
const streamSchema = z.object({
  id: z.string(),
  connectionId: z.string(),
  serverKind: z.enum(["plex", "silo", "jellyfin", "emby"]),
  serverName: z.string(),
  viewerId: count,
  viewerName: z.string(),
  mediaType: text,
  tmdbId: count,
  tvdbId: count,
  seasonNumber: count,
  episodeNumber: count,
  title: text,
  seriesTitle: text,
  state: z.enum(["playing", "paused", "buffering"]).nullable(),
  positionSeconds: count,
  durationSeconds: count,
  observedAt: z.string(),
  startedAt: text,
  pausedSeconds: count,
  playMethod: text,
  player: text,
  platform: text,
  clientIp: text,
  streamLocation: text,
  recordedBy: z.enum(["recorder", "silo", "jellyfin", "emby"]),
  artistId: text,
  posterUrl: z.string().nullish(),
})
const additionServer = z.enum(["plex", "silo"])
const additionSchema = streamSchema
  .pick({
    id: true,
    title: true,
    seriesTitle: true,
    seasonNumber: true,
    episodeNumber: true,
    tmdbId: true,
    tvdbId: true,
    artistId: true,
    posterUrl: true,
  })
  .extend({
    mediaType: z.enum(["movie", "episode", "album"]),
    artist: text,
    addedAt: text,
    servers: z.array(additionServer),
  })
const additionsSchema = z.object({ items: z.array(additionSchema), unavailable: z.array(additionServer) })
export type Addition = z.infer<typeof additionSchema>

export function additionsOptions(mediaType: Addition["mediaType"] | "all") {
  return queryOptions({
    queryKey: ["recently-added", mediaType],
    staleTime: 1000,
    queryFn: async () => {
      const filter = mediaType === "all" ? "" : `?mediaType=${mediaType}`
      const additions = additionsSchema.parse(
        await (await apiRequest(`/api/recently-added${filter}`, { priority: "high" })).json()
      )
      const poster = outsideSources().image(additions.items[0]?.posterUrl)
      if (poster) {
        const image = new Image()
        image.fetchPriority = "high"
        image.src = poster
      }
      return additions
    },
  })
}

const streamsSchema = z.object({
  items: z.array(streamSchema),
  servers: z.array(
    z.object({
      connectionId: z.string(),
      kind: z.enum(["plex", "silo", "jellyfin", "emby"]),
      name: z.string(),
      available: z.boolean(),
      failedAt: text,
      count: count,
    })
  ),
  count: count,
})
export type Stream = z.infer<typeof streamSchema>
export type StreamList = z.infer<typeof streamsSchema>

export const streamsOptions = queryOptions({
  queryKey: ["streams"],
  queryFn: async () => streamsSchema.parse(await (await apiRequest("/api/streams")).json()),
})

export const playSchema = z.lazy(createPlaySchema)
function createPlaySchema() {
  return z.object({
    id: z.number(),
    serverKind: z.enum(["plex", "silo", "jellyfin", "emby"]),
    source: z.string(),
    viewerId: z.number(),
    viewerName: z.string(),
    mediaType: text,
    tmdbId: count,
    tvdbId: count,
    seasonNumber: count,
    episodeNumber: count,
    title: text,
    seriesTitle: text,
    artistId: text,
    posterUrl: z.string().nullish(),
    startedAt: z.string(),
    endedAt: z.string(),
    watchedSeconds: count,
    pausedSeconds: count,
    durationSeconds: count,
    endPositionSeconds: count,
    completed: z.boolean().nullable(),
    playMethod: text,
    player: text,
    platform: text,
    clientIp: text,
    streamLocation: text,
  })
}
const playDaySchema = z.object({
  date: z.string(),
  plays: z.number(),
  watchedSeconds: z.number(),
  unknownWatched: z.number(),
})
const playsPageSchema = z.object({
  items: z.array(playSchema),
  nextCursor: text,
  total: count,
  shortPlays: count,
  days: z.array(playDaySchema),
})
export type Play = z.infer<typeof playSchema>
export type PlayDay = z.infer<typeof playDaySchema>

export const dateRanges = ["today", "7d", "30d", "90d", "all"] as const
export type DateRange = (typeof dateRanges)[number]
export const rangeLabels: Record<DateRange, string> = {
  today: "Today",
  "7d": "Last 7 days",
  "30d": "Last 30 days",
  "90d": "Last 90 days",
  all: "All time",
}
export const mediaTypeLabels = { movie: "Movies", episode: "TV", track: "Music", other: "Other" } as const
export const shortPlaysHidden = (count: number) =>
  `${count.toLocaleString()} short video ${count === 1 ? "play is" : "plays are"} hidden.`
export type PlayFilters = {
  viewer?: number
  person?: number
  server?: "plex" | "silo" | "jellyfin" | "emby"
  type?: keyof typeof mediaTypeLabels
  range: DateRange
  title?: string
  q?: string
  short: boolean
}

function rangeStart(range: DateRange, now: Date) {
  if (range === "all") return undefined
  const start = new Date(now.getFullYear(), now.getMonth(), now.getDate())
  start.setDate(start.getDate() - { today: 0, "7d": 6, "30d": 29, "90d": 89 }[range])
  return start.toISOString()
}

export function playsQuery(filters: PlayFilters) {
  const params = new URLSearchParams()
  if (filters.viewer) params.set("viewer", String(filters.viewer))
  if (filters.person) params.set("person", String(filters.person))
  if (filters.server) params.set("server", filters.server)
  if (filters.type) params.set("type", filters.type)
  if (filters.title) params.set("title", filters.title)
  if (filters.q?.trim()) params.set("q", filters.q.trim())
  if (filters.short) params.set("short", "show")
  const zone = Intl.DateTimeFormat().resolvedOptions().timeZone
  if (zone) params.set("tz", zone)
  return params
}

export const playsOptions = (filters: PlayFilters) =>
  infiniteQueryOptions({
    queryKey: ["plays", filters],
    initialPageParam: undefined as string | undefined,
    queryFn: async ({ pageParam }) => {
      const params = playsQuery(filters)
      // The range starts at local midnight on the day the query first runs, so pages agree.
      const from = rangeStart(filters.range, new Date())
      if (from) params.set("from", from)
      params.set("limit", "50")
      if (pageParam) params.set("before", pageParam)
      return playsPageSchema.parse(await (await apiRequest(`/api/plays?${params}`)).json())
    },
    getNextPageParam: page => page.nextCursor ?? undefined,
  })

const viewerSchema = z.lazy(createViewerSchema)
function createViewerSchema() {
  return z.object({
    id: z.number(),
    name: z.string(),
    serverKind: z.enum(["plex", "silo", "jellyfin", "emby"]),
    personId: z.number().nullable(),
  })
}
export type WatchViewer = z.infer<typeof viewerSchema>
export const viewersOptions = queryOptions({
  queryKey: ["viewers"],
  queryFn: async () =>
    z.object({ items: z.array(viewerSchema) }).parse(await (await apiRequest("/api/viewers")).json()).items,
})
const personSchema = z.object({ id: z.number(), name: z.string(), viewers: z.array(viewerSchema) })
export type Person = z.infer<typeof personSchema>
export const peopleOptions = queryOptions({
  queryKey: ["people"],
  queryFn: async () =>
    z.object({ items: z.array(personSchema) }).parse(await (await apiRequest("/api/people")).json()).items,
})

// A viewer filter names a viewer or the person the owner joined viewers into, never both.
// Both keys are always present, so a choice spread into a filter clears the other.
export type ViewerChoice = { viewer: number | undefined; person: number | undefined }

// The value of a viewer filter: "viewer:<id>" or "person:<id>", the keys Play stats use.
export function viewerValue(choice: Partial<ViewerChoice>) {
  return choice.person ? `person:${choice.person}` : choice.viewer ? `viewer:${choice.viewer}` : ""
}

export function viewerChoice(value: string): ViewerChoice {
  const [kind, id] = value.split(":")
  return { viewer: kind === "viewer" ? Number(id) : undefined, person: kind === "person" ? Number(id) : undefined }
}

// A viewer's plays: its person's when the owner joined it into one. It needs the viewers read,
// since a viewer missing from an unread list would pass for one joined into no person.
export function choiceFor(viewerId: number, viewers: WatchViewer[]): ViewerChoice {
  const person = viewers.find(viewer => viewer.id === viewerId)?.personId
  return person ? { viewer: undefined, person } : { viewer: viewerId, person: undefined }
}

// choiceFor once the viewers are read. A failed read rejects, so a click on a viewer's plays
// never opens one viewer of a person by mistake.
export async function resolveChoice(queryClient: QueryClient, viewerId: number) {
  return choiceFor(viewerId, await queryClient.ensureQueryData(viewersOptions))
}

export function useViewerChoices(current: string, fallback?: string) {
  const viewers = useQuery(viewersOptions)
  const people = useQuery(peopleOptions)
  const pending = viewers.isPending || people.isPending
  const options: [string, string][] = pending
    ? [[current, "Loading users…"]]
    : viewerChoices(viewers.data, people.data, current, fallback)
  return { viewers, people, pending, options, names: new Map(pending ? [] : options) }
}

// The viewer filter's options by name: every person, then each viewer joined into none. If
// the people read failed every viewer is listed, so joined viewers stay choosable. A chosen viewer
// joined into a person stays listed so the filter can show it; one no longer stored shows as
// fallback. A viewer that reads like another option names its media server, a person that reads
// like another person names the media servers it spans, and any still alike take a number.
export function viewerChoices(
  viewers: WatchViewer[] = [],
  people: Person[] | undefined = undefined,
  current = "",
  fallback = "Selected user"
): [string, string][] {
  const choices = [
    ...(people ?? []).map(person => ({
      value: `person:${person.id}`,
      name: person.name.trim(),
      servers: [...new Set(person.viewers.map(viewer => viewer.serverKind))].sort(),
      person: true,
    })),
    ...viewers
      .filter(viewer => !people || viewer.personId === null || current === `viewer:${viewer.id}`)
      .map(viewer => ({
        value: `viewer:${viewer.id}`,
        name: viewer.name.trim(),
        servers: [viewer.serverKind],
        person: false,
      })),
  ].sort((a, b) => a.name.localeCompare(b.name) || a.value.localeCompare(b.value))
  // Names that differ only in case or spaces read alike, as person suggestions treat them.
  const fold = (name: string) => name.toLowerCase().replace(/\s+/g, "")
  const shared = (one: (typeof choices)[number]) =>
    choices.filter(choice => (choice.person || !one.person) && fold(choice.name) === fold(one.name)).length > 1
  const seen = new Map<string, number>()
  const options: [string, string][] = choices.map(choice => {
    const suffix = shared(choice) ? [choice.servers.map(kind => serverLabels[kind]).join(" and ")] : []
    const alike = `${fold(choice.name)}\u0000${suffix.join("")}`
    const count = (seen.get(alike) ?? 0) + 1
    seen.set(alike, count)
    if (count > 1) suffix.push(String(count))
    return [choice.value, suffix.length ? `${choice.name} (${suffix.join(", ")})` : choice.name]
  })
  if (current && !options.some(([value]) => value === current))
    options.push([current, current.startsWith("person:") ? "Selected person" : fallback])
  return [["", "All users"], ...options]
}

// What a stream or play names, and where it links. Episodes link to their series. A track
// is named by its title over its artist, and the artist links when Lidarr knows it by that name.
// subject names what the link opens, which is what a title filter shows.
export function titleParts(item: {
  mediaType: string | null
  tmdbId: number | null
  tvdbId: number | null
  seasonNumber: number | null
  episodeNumber: number | null
  title: string | null
  seriesTitle: string | null
  artistId: string | null
}): { name: string; detail: string; subject: string; link?: TitleRef; linkOn?: "name" | "detail" } {
  const episode = [
    item.seasonNumber === null ? null : `S${item.seasonNumber}`,
    item.episodeNumber === null ? null : `E${item.episodeNumber}`,
  ].filter(Boolean)
  switch (item.mediaType) {
    case "movie":
      return {
        name: item.title ?? "Unknown title",
        detail: item.tmdbId === null ? "Movie · Not matched to a title" : "Movie",
        subject: item.title ?? "Unknown title",
        link: item.tmdbId === null ? undefined : { kind: "movie", tmdbId: item.tmdbId },
        linkOn: "name",
      }
    case "episode":
      return {
        name: item.seriesTitle ?? item.title ?? "Unknown title",
        detail: [...episode, item.seriesTitle ? item.title : null].filter(Boolean).join(" · ") || "Episode",
        subject: item.seriesTitle ?? item.title ?? "Unknown title",
        link: item.tvdbId === null ? undefined : { kind: "series", tvdbId: item.tvdbId },
        linkOn: "name",
      }
    case "track":
      // Plays record no album, so the artist stands alone beneath the track.
      return {
        name: item.title ?? "Unknown track",
        detail: item.seriesTitle ?? "Artist unknown",
        subject: item.seriesTitle ?? item.title ?? "Unknown track",
        link: item.seriesTitle && item.artistId ? { kind: "artist", foreignArtistId: item.artistId } : undefined,
        linkOn: "detail",
      }
    default:
      return {
        name: item.title ?? "Unknown title",
        detail: "Not matched to a title",
        subject: item.title ?? "Unknown title",
      }
  }
}

// "6 streams · 1 transcoding · 2 remote", or what still answers when a media server does not.
export function streamSummary(list: StreamList) {
  const items = list.items
  const unavailable = list.servers.filter(server => !server.available)
  if (unavailable.length > 0) {
    const kinds = [...new Set(list.servers.filter(server => server.available).map(server => serverLabels[server.kind]))]
    return kinds.length === 0
      ? "Unknown"
      : `${items.length} ${items.length === 1 ? "stream" : "streams"} on ${new Intl.ListFormat("en").format(kinds)}`
  }
  // The quiet line already says nothing plays.
  if (items.length === 0) return ""
  const parts = [`${items.length} ${items.length === 1 ? "stream" : "streams"}`]
  const transcoding = items.filter(item => item.playMethod === "transcode").length
  const remote = items.filter(item => item.streamLocation === "remote").length
  if (transcoding) parts.push(`${transcoding} transcoding`)
  if (remote) parts.push(`${remote} remote`)
  return parts.join(" · ")
}

export const playMethodLabels: Record<string, string> = {
  direct_play: "Direct play",
  direct_stream: "Direct stream",
  transcode: "Transcode",
}
export const isObserved = (source: string) => source === "jellyfin" || source === "emby"

export const serverLabels = { plex: "Plex", silo: "Silo", jellyfin: "Jellyfin", emby: "Emby" } as const

export function clock(seconds: number) {
  const total = Math.max(0, Math.floor(seconds))
  const h = Math.floor(total / 3600)
  const m = Math.floor((total % 3600) / 60)
  const s = String(total % 60).padStart(2, "0")
  return h > 0 ? `${h}:${String(m).padStart(2, "0")}:${s}` : `${m}:${s}`
}

// Observed progress must not round an incomplete sample up to the 90% threshold.
export function playPercent(position: number, duration: number, source: string) {
  if (isObserved(source)) {
    // Restore native ticks before division so an exact 90% cannot display as 89%.
    const ticks = Math.round(position * 1e7)
    const runtime = Math.round(duration * 1e7)
    return Math.min(100, Math.floor((ticks * 100) / runtime))
  }
  return Math.min(100, Math.round((position / duration) * 100))
}

// "19:00 of 51:22 (37%)", so a position never reads as a time of day.
export function positionOf(position: number | null, duration: number | null, source = "") {
  const of = `${position === null ? "Unknown" : clock(position)} of ${duration === null ? "Unknown" : clock(Math.round(duration))}`
  return position !== null && duration ? `${of} (${playPercent(position, duration, source)}%)` : of
}

export function span(seconds: number) {
  const total = Math.max(0, Math.round(seconds))
  if (total < 60) return `${total}s`
  const h = Math.floor(total / 3600)
  const m = Math.floor((total % 3600) / 60)
  if (h > 0) return `${h}h ${String(m).padStart(2, "0")}m`
  const s = total % 60
  return total < 600 && s > 0 ? `${m}m ${s}s` : `${m}m`
}

// One of five artwork tones, so the same title always gets the same art.
export function artTone(name: string) {
  return Array.from(name).reduce((sum, char) => sum + char.charCodeAt(0), 0) % 5
}

export function initials(name: string) {
  const words = name.split(/[\s-]+/).filter(Boolean)
  return (words.length > 1 ? words[0][0] + words[1][0] : (words[0] ?? "?").slice(0, 1)).toUpperCase()
}

export function localTime(value: string) {
  const date = new Date(value)
  return Number.isNaN(date.getTime())
    ? "Unknown"
    : date.toLocaleTimeString(undefined, { hour: "2-digit", minute: "2-digit", hourCycle: "h23" })
}

function localDay(date: Date) {
  return `${date.getFullYear()}-${String(date.getMonth() + 1).padStart(2, "0")}-${String(date.getDate()).padStart(2, "0")}`
}

export function dayLabel(date: string, now = new Date()) {
  const [year, month, day] = date.split("-").map(Number)
  const value = new Date(year, month - 1, day)
  const yesterday = new Date(now.getFullYear(), now.getMonth(), now.getDate() - 1)
  const name = value.toLocaleDateString(undefined, {
    weekday: "short",
    day: "numeric",
    month: "short",
    year: "numeric",
  })
  if (date === localDay(now)) return `Today · ${name}`
  if (date === localDay(yesterday)) return `Yesterday · ${name}`
  return name
}

export function startedLabel(value: string, now = new Date()) {
  const date = new Date(value)
  if (Number.isNaN(date.getTime())) return "Unknown"
  return localDay(date) === localDay(now)
    ? `Today ${localTime(value)}`
    : `${date.toLocaleDateString(undefined, { weekday: "short", day: "numeric", month: "short", year: "numeric" })} ${localTime(value)}`
}

export function playDay(play: Play) {
  return localDay(new Date(play.endedAt))
}

// A playing stream's position advances between reads; paused and buffering ones hold still.
export function streamPosition(stream: Stream, now: number) {
  if (stream.positionSeconds === null) return null
  if (isObserved(stream.recordedBy) || stream.state !== "playing") return stream.positionSeconds
  const observed = Date.parse(stream.observedAt)
  const advanced = stream.positionSeconds + (Number.isNaN(observed) ? 0 : Math.max(0, (now - observed) / 1000))
  return stream.durationSeconds === null ? advanced : Math.min(advanced, stream.durationSeconds)
}

// Live connection state for /api/events, shared by the top bar and the Playing page.
type LiveState = { connected: boolean; lostAt?: number }
let live: LiveState = { connected: false }
const listeners = new Set<() => void>()
export function resetLive() {
  live = { connected: false }
  for (const listener of listeners) listener()
}
export function setLive(connected: boolean) {
  if (connected === live.connected) return
  live = connected ? { connected } : { connected, lostAt: Date.now() }
  for (const listener of listeners) listener()
}
export function useLive() {
  return useSyncExternalStore(
    listener => {
      listeners.add(listener)
      return () => listeners.delete(listener)
    },
    () => live
  )
}

export function useNow(interval = 1000) {
  const [now, setNow] = useState(() => Date.now())
  useEffect(() => {
    const timer = window.setInterval(() => setNow(Date.now()), interval)
    return () => window.clearInterval(timer)
  }, [interval])
  return now
}
