import { queryOptions } from "@tanstack/react-query"
import { z } from "zod"
import { apiRequest } from "@/lib/ui-api"
import { requestJSON } from "@/lib/requests"
import type { TitleRef } from "@/components/title-link"

const playSchema = z.object({
  viewerName: z.string(),
  title: z.string().nullable(),
  seasonNumber: z.number().nullable(),
  episodeNumber: z.number().nullable(),
  startedAt: z.string(),
  endedAt: z.string(),
  plays: z.number(),
  completed: z.boolean().nullable(),
  positionSeconds: z.number().nullable(),
  durationSeconds: z.number().nullable(),
  source: z.enum(["silo", "recorder", "tautulli", "jellyfin", "emby"]),
  album: z.string().optional(),
})
export const titleWatchSchema = z.object({
  plays: z.number(),
  shortPlays: z.number(),
  lastPlayedAt: z.string().nullable(),
  viewers: z.array(
    z.object({
      key: z.string(),
      name: z.string(),
      servers: z.array(z.object({ kind: z.enum(["plex", "silo", "jellyfin", "emby"]), name: z.string().nullable() })),
      plays: z.number(),
      completed: z.boolean().nullable(),
      units: z.number().nullable(),
      latest: playSchema,
    })
  ),
  units: z.array(playSchema),
})
export type TitleWatch = z.infer<typeof titleWatchSchema>
export type TitlePlay = z.infer<typeof playSchema>

const fileSchema = z.object({ path: z.string(), size: z.number() })
const titleRefreshSchema = z.object({
  rows: z.array(
    z.object({
      id: z.string(),
      serverId: z.string(),
      server: z.string(),
      serverKind: z.enum(["plex", "silo", "jellyfin", "emby"]),
      library: z.string().optional(),
      arr: z.string(),
      sourceKind: z.enum(["radarr", "sonarr", "lidarr"]),
      state: z.string(),
      note: z.string(),
      folder: z.string(),
      at: z.string().nullable(),
      sentAt: z.string().nullable(),
      retryAt: z.string().nullable(),
      finishedAt: z.string().nullable(),
      receipt: z.array(fileSchema),
      mismatch: z
        .object({
          id: z.string(),
          expected: z.array(fileSchema),
          actual: z.array(fileSchema),
          since: z.string(),
          notified: z.boolean().nullable(),
        })
        .nullable(),
      albums: z.object({ confirmed: z.number(), latest: z.string(), latestAt: z.string() }).optional(),
    })
  ),
  events: z.array(
    z.object({ id: z.string(), occurredAt: z.string(), server: z.string(), state: z.string(), detail: z.string() })
  ),
})
export type TitleRefresh = z.infer<typeof titleRefreshSchema>

function titlePath(title: TitleRef) {
  return title.kind === "movie"
    ? `movie/${title.tmdbId}`
    : title.kind === "series"
      ? `series/${title.tvdbId}`
      : `artist/${encodeURIComponent(title.foreignArtistId)}`
}
export function titleKey(title: TitleRef) {
  return `${title.kind}:${title.kind === "movie" ? title.tmdbId : title.kind === "series" ? title.tvdbId : title.foreignArtistId}`
}
const known = (title: TitleRef) =>
  title.kind === "artist" ? !!title.foreignArtistId : (title.kind === "movie" ? title.tmdbId : title.tvdbId) > 0

export const titleWatch = (title: TitleRef) =>
  queryOptions({
    queryKey: ["ui", "title-watch", titleKey(title)],
    enabled: known(title),
    retry: false,
    queryFn: async () =>
      // The read's errors are curatebrr's own constant messages, such as Lidarr not naming the artist.
      titleWatchSchema.parse(
        await requestJSON(
          `/api/titles/${titlePath(title)}/watch`,
          undefined,
          "curatebrr could not read its play store."
        )
      ),
  })
export const titleRefresh = (title: TitleRef) =>
  queryOptions({
    queryKey: ["ui", "title-refresh", titleKey(title)],
    enabled: known(title),
    queryFn: async () =>
      titleRefreshSchema.parse(await (await apiRequest(`/api/titles/${titlePath(title)}/refresh`)).json()),
  })
