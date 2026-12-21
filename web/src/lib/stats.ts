import { keepPreviousData, queryOptions } from "@tanstack/react-query"
import { z } from "zod"
import { apiRequest } from "@/lib/ui-api"
import type { TitleRef } from "@/components/title-link"
import type { mediaTypeLabels } from "@/lib/watch"

export const statsPeriods = ["7d", "30d", "90d", "1y", "all"] as const
export type StatsPeriod = (typeof statsPeriods)[number]
export const periodLabels: Record<StatsPeriod, string> = {
  "7d": "7 days",
  "30d": "30 days",
  "90d": "90 days",
  "1y": "1 year",
  all: "All time",
}
export const statsGroups = ["day", "week", "month"] as const
export type StatsGroup = (typeof statsGroups)[number]
export const statsShows = ["plays", "hours"] as const
export type StatsShow = (typeof statsShows)[number]
export const statsSplits = ["none", "type", "server", "viewer"] as const
export type StatsSplit = (typeof statsSplits)[number]
export const splitLabels: Record<StatsSplit, string> = {
  none: "None",
  type: "Media type",
  server: "Media server",
  viewer: "User",
}

export type StatsSearch = {
  period?: StatsPeriod
  type?: keyof typeof mediaTypeLabels
  viewer?: number
  person?: number
  group?: StatsGroup
  show?: StatsShow
  split?: StatsSplit
}

const count = z.object({ plays: z.number(), watchedSeconds: z.number().nullable(), unknownWatched: z.number() })
const option = <T extends readonly [string, ...string[]]>(values: T) =>
  z.object({ value: z.enum(values), off: z.enum(["period", "filtered", "one-server"]).optional() })
const share = z.object({ value: z.string().nullable(), plays: z.number() })
const title = count.extend({
  mediaType: z.string().nullable(),
  tmdbId: z.number().nullable(),
  tvdbId: z.number().nullable(),
  name: z.string().nullable(),
  artistId: z.string().nullable(),
  people: z.number(),
})
const titleBoards = z.partialRecord(z.enum(["movie", "episode", "track"]), z.array(title))
const statsSchema = z.lazy(createStatsSchema)
function createStatsSchema() {
  return z.object({
    period: z.enum(statsPeriods),
    from: z.string().nullable(),
    groupBy: z.enum(statsGroups),
    show: z.enum(statsShows),
    splitBy: z.enum(statsSplits),
    groupOptions: z.array(option(statsGroups)),
    splitOptions: z.array(option(statsSplits)),
    plays: z.number(),
    watchedSeconds: z.number().nullable(),
    unknownWatched: z.number(),
    viewers: z.number(),
    peak: z
      .object({
        streams: z.number(),
        at: z.string(),
        directPlay: z.number().nullable(),
        transcode: z.number().nullable(),
      })
      .nullable(),
    lastPlayAt: z.string().nullable(),
    chart: z.object({
      series: z.array(z.object({ key: z.string(), name: z.string().nullable(), total: z.number().nullable() })),
      buckets: z.array(
        z.object({
          start: z.string(),
          values: z.array(z.number().nullable()),
          plays: z.number(),
          unknownWatched: z.number(),
        })
      ),
    }),
    hours: z.array(count).length(24),
    weekdays: z.array(count).length(7),
    platforms: z.array(share),
    playMethods: z.array(share),
    topTitles: z.array(title),
    leaderboards: z.object({
      played: titleBoards,
      popular: titleBoards,
      libraries: z.array(
        count.extend({
          name: z.string().nullable(),
          serverKind: z.enum(["plex", "silo", "jellyfin", "emby"]),
          serverId: z.string(),
          libraryId: z.string().nullable(),
        })
      ),
    }),
    topViewers: z.array(
      count.extend({
        key: z.string(),
        name: z.string(),
        serverKind: z.enum(["plex", "silo", "jellyfin", "emby"]).nullable(),
      })
    ),
  })
}
export type WatchStats = z.infer<typeof statsSchema>
export type StatsCount = z.infer<typeof count>
export type StatsOff = NonNullable<WatchStats["groupOptions"][number]["off"]>

export const statsOptions = (search: StatsSearch) =>
  queryOptions({
    queryKey: ["stats", search],
    queryFn: async () => {
      const params = new URLSearchParams()
      for (const [key, value] of Object.entries(search)) if (value !== undefined) params.set(key, String(value))
      const zone = Intl.DateTimeFormat().resolvedOptions().timeZone
      if (zone) params.set("tz", zone)
      return statsSchema.parse(await (await apiRequest(`/api/stats/watch?${params}`)).json())
    },
    placeholderData: keepPreviousData,
  })

// Hours read to one decimal until they pass a hundred.
export function hours(seconds: number) {
  const value = seconds / 3600
  return value >= 100
    ? Math.round(value).toLocaleString()
    : value.toLocaleString(undefined, { maximumFractionDigits: 1 })
}

export function hoursColumn(seconds: number) {
  return (seconds / 3600).toLocaleString(undefined, { minimumFractionDigits: 1, maximumFractionDigits: 1 })
}

// Play duration leaves out plays that reported none; say how many, as the play duration tile on Play stats does.
export function untimedNote(count: { watchedSeconds: number | null; unknownWatched: number }) {
  if (count.watchedSeconds === null || count.unknownWatched === 0) return undefined
  return `${count.unknownWatched.toLocaleString()} ${count.unknownWatched === 1 ? "play" : "plays"} without a duration`
}

export function allUnknown(count: { plays: number; unknownWatched: number }) {
  return count.plays > 0 && count.unknownWatched === count.plays
}

export function percents(values: number[]) {
  const total = values.reduce((sum, value) => sum + value, 0)
  if (total === 0) return values.map(() => 0)
  const exact = values.map(value => (value / total) * 100)
  const result = exact.map(Math.floor)
  const order = exact.map((_, i) => i).sort((a, b) => exact[b] - result[b] - (exact[a] - result[a]) || a - b)
  const missing = 100 - result.reduce((sum, value) => sum + value, 0)
  for (const i of order.slice(0, missing)) result[i]++
  return result
}

// The shortest period that reaches back to a play's local day.
export function periodReaching(at: string, now = new Date()): StatsPeriod {
  const day = (date: Date) => Date.UTC(date.getFullYear(), date.getMonth(), date.getDate()) / 86_400_000
  const back = day(now) - day(new Date(at))
  return back <= 6 ? "7d" : back <= 29 ? "30d" : back <= 89 ? "90d" : back <= 364 ? "1y" : "all"
}

// What a top title names, its kind, and the page it opens.
export function titleOf(title: WatchStats["topTitles"][number]): { name: string; kind: string; link?: TitleRef } {
  switch (title.mediaType) {
    case "movie":
      return {
        name: title.name ?? "Unknown title",
        kind: "Movie",
        link: title.tmdbId === null ? undefined : { kind: "movie", tmdbId: title.tmdbId },
      }
    case "episode":
      return {
        name: title.name ?? "Unknown title",
        kind: "TV",
        link: title.tvdbId === null ? undefined : { kind: "series", tvdbId: title.tvdbId },
      }
    case "track":
      return {
        name: title.name ?? "Artist unknown",
        kind: "Artist",
        link: title.artistId ? { kind: "artist", foreignArtistId: title.artistId } : undefined,
      }
    case "other":
      return { name: title.name ?? "Unknown title", kind: "Other" }
    default:
      return { name: title.name ?? "Unknown title", kind: "Media type unknown" }
  }
}
