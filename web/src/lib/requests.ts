import { queryOptions } from "@tanstack/react-query"
import type { useFeatures } from "@/lib/groups"
import { z } from "zod"
import { appPath } from "@/lib/app-path"
import { AuthRequestError } from "@/lib/auth-error"
import { APIRequestError, jsonRequest } from "@/lib/ui-api"
import { artistSchema } from "@/lib/music"
import { fetchWithSources } from "@/lib/outside-sources"
import type { TitleRef } from "@/components/title-link"

const movieSchema = z.object({
  id: z.number(),
  tmdbId: z.number(),
  imdbId: z.string(),
  title: z.string(),
  titleSlug: z.string(),
  year: z.number(),
  overview: z.string(),
  hasFile: z.boolean(),
  posterUrl: z.string().optional(),
})
const seriesSchema = z.object({
  id: z.number(),
  tvdbId: z.number(),
  title: z.string(),
  titleSlug: z.string().default(""),
  year: z.number().default(0),
  overview: z.string().default(""),
  posterUrl: z.string().optional(),
  seriesType: z.string(),
  monitored: z.boolean(),
  monitorNewItems: z.string(),
  qualityProfileId: z.number(),
  rootFolderPath: z.string(),
  seasons: z
    .array(
      z.object({
        seasonNumber: z.number(),
        monitored: z.boolean(),
        statistics: z
          .object({
            episodeFileCount: z.number().optional(),
            episodeCount: z.number().optional(),
            totalEpisodeCount: z.number().optional(),
          })
          .optional(),
      })
    )
    .nullable()
    .transform(seasons => seasons ?? []),
})
const targetSchema = z.object({ qualityProfileId: z.number(), rootFolderPath: z.string() })
/** Radarr adds use In cinemas when a connection has no saved minimum availability. */
export const defaultMinimumAvailability = "inCinemas"
const defaultsSchema = targetSchema.extend({
  minimumAvailability: z.enum(["", "announced", "inCinemas", "released"]).optional(),
  anime: targetSchema.optional(),
})
export const seriesTypes = ["standard", "daily", "anime"] as const
export type SeriesType = (typeof seriesTypes)[number]
export function requestTarget(defaults: RequestDefaults, seriesType?: string) {
  return {
    qualityProfileId: (seriesType === "anime" && defaults.anime?.qualityProfileId) || defaults.qualityProfileId,
    rootFolderPath: (seriesType === "anime" && defaults.anime?.rootFolderPath) || defaults.rootFolderPath,
  }
}
const optionsSchema = z.object({
  qualityProfiles: z.array(z.object({ id: z.number(), name: z.string() })),
  rootFolders: z.array(z.object({ id: z.number(), path: z.string() })),
  defaults: defaultsSchema,
})
export function resolvedRequestDefaults(options: RequestOptions, seriesType?: string) {
  const target = requestTarget(options.defaults, seriesType)
  return {
    qualityProfileId:
      target.qualityProfileId || (options.qualityProfiles.length === 1 ? options.qualityProfiles[0].id : 0),
    rootFolderPath: target.rootFolderPath || (options.rootFolders.length === 1 ? options.rootFolders[0].path : ""),
  }
}
const readFields = z.object({
  watch: z
    .object({
      watched: z.number(),
      total: z.number().optional(),
      viewers: z.number(),
      viewerName: z.string(),
      endedAt: z.string(),
    })
    .optional(),
  progressStatus: z.enum(["requested", "searching", "downloading", "imported", "confirmed"]).optional(),
  confirmedBy: z.string().optional(),
  progressProblems: z.array(z.string()).optional(),
  progressHistory: z
    .array(
      z.object({
        status: z.enum(["requested", "searching", "downloading", "imported", "confirmed", "removed"]),
        at: z.string(),
      })
    )
    .optional(),
  progressCounts: z
    .object({
      total: z.number(),
      aired: z.number(),
      unaired: z.number(),
      unknown: z.number(),
      imported: z.number(),
      confirmed: z.number(),
      downloading: z.number(),
    })
    .optional(),
  ongoing: z.boolean().optional(),
  title: z.string().optional(),
  posterUrl: z.string().optional(),
  arrUrl: z.string().optional(),
  arrStatus: z.enum(["imported", "missing", "removed"]).optional(),
  mediaServers: z
    .array(
      z.object({
        connectionId: z.string(),
        name: z.string(),
        kind: z.enum(["silo", "plex", "jellyfin", "emby"]),
        url: z.string().optional(),
        nativeUrl: z.string().optional(),
        libraryId: z.string().optional(),
        status: z.enum(["pending", "retry", "mismatch", "confirmed", "deleted", "matched", "present", "unknown"]),
        inLibrary: z.boolean().optional(),
        reason: z.string().optional(),
      })
    )
    .optional(),
})
const recordFields = targetSchema.extend(readFields.shape).extend({
  id: z.string(),
  ownerId: z.string(),
  connectionId: z.string(),
  state: z.enum(["requested", "accepted", "failed"]),
  problem: z.string(),
  createdAt: z.string(),
  updatedAt: z.string(),
})
const movieRecordSchema = recordFields.extend({ tmdbId: z.number(), movie: movieSchema.nullable() })
const seriesRecordSchema = recordFields.extend({
  tvdbId: z.number(),
  series: seriesSchema.nullable(),
  seasons: z.array(z.number()),
  allSeasons: z.boolean(),
  progress: z.object({
    total: z.number(),
    current: z.number(),
    downloading: z.number(),
    episodes: z
      .array(
        z.object({
          id: z.number(),
          season: z.number(),
          airDateUtc: z.string(),
          file: z.object({ path: z.string(), size: z.number() }).optional(),
        })
      )
      .nullish(),
  }),
})
const musicRecordSchema = recordFields.extend({
  state: z.enum(["requested", "waiting", "accepted", "failed"]),
  kind: z.enum(["artist", "release"]),
  artistMbid: z.string(),
  releaseGroupId: z.string().optional(),
  artist: artistSchema.nullable().optional(),
})
const recordSchema = z.union([
  movieRecordSchema.transform(record => ({ ...record, kind: "movie" as const })),
  seriesRecordSchema.transform(record => ({ ...record, kind: "tv" as const })),
  musicRecordSchema,
])
export type RequestMovie = z.infer<typeof movieSchema>
export type RequestSeries = z.infer<typeof seriesSchema>
export type CatalogTitle = { kind: "movie"; movie: RequestMovie } | { kind: "tv"; series: RequestSeries }
export type RequestRecord = z.infer<typeof recordSchema>
export type RequestOptions = z.infer<typeof optionsSchema>
export type RequestDefaults = z.infer<typeof defaultsSchema>
export const requestTagSchema = z.object({ id: z.int().positive(), label: z.string() })
export type RequestTag = z.infer<typeof requestTagSchema>
export type RequestSettings = Partial<z.infer<typeof targetSchema>> & {
  overrideConnectionId?: string
  choice?: string
} & (
    | { tags?: undefined; tagConnectionId?: undefined; tagGeneration?: undefined }
    | { tags: RequestTag[]; tagConnectionId: string; tagGeneration: number }
  )
export function withoutTags(settings: RequestSettings) {
  const { tags, tagConnectionId, tagGeneration, ...rest } = settings
  return rest
}

export function sameTags(left: RequestTag[] = [], right: RequestTag[] = []) {
  return (
    left.length === right.length &&
    left.every((tag, index) => tag.id === right[index].id && tag.label === right[index].label)
  )
}
export type SeasonScope = { all: true; specials: boolean } | { all: false; seasons: number[] }
export type SeriesRequest = z.infer<typeof seriesRecordSchema>

export function arrTitleHref(connectionURL: string, kind: CatalogTitle["kind"], slug: string) {
  if (!slug.trim()) return undefined
  let url: URL
  try {
    url = new URL(connectionURL)
  } catch {
    return undefined
  }
  if (url.protocol !== "http:" && url.protocol !== "https:") return undefined
  url.username = ""
  url.password = ""
  url.search = ""
  url.hash = ""
  url.pathname = `${url.pathname.replace(/\/$/, "")}/${kind === "tv" ? "series" : "movie"}/${encodeURIComponent(slug)}`
  return url.href
}

export async function requestJSON(
  path: string,
  init?: RequestInit,
  fallback = "Request failed. Check the arr connection and try again."
): Promise<unknown> {
  let response: Response
  try {
    response = await fetchWithSources(appPath(path), { credentials: "same-origin", cache: "no-store", ...init })
  } catch (cause) {
    throw new APIRequestError(fallback, { cause })
  }
  if (response.status === 401) throw new AuthRequestError(401)
  const data: unknown = await response.json().catch(() => null)
  if (response.ok || ([422, 502].includes(response.status) && recordSchema.safeParse(data).success)) return data
  const problem = z.object({ error: z.string().optional(), problem: z.string().optional() }).safeParse(data)
  throw new APIRequestError((problem.success && (problem.data.error || problem.data.problem)) || fallback, {
    status: response.status,
  })
}
const tagOptions = z.object({ arrGeneration: z.int(), tags: z.array(requestTagSchema) })
export const requestTags = (connectionId: string) =>
  queryOptions({
    queryKey: ["requests", "tags", connectionId],
    retry: false,
    queryFn: async () =>
      tagOptions.parse(await requestJSON(`/api/requests/tags?${new URLSearchParams({ connectionId })}`)),
  })
export const requestOptions = (connectionId: string) =>
  queryOptions({
    queryKey: ["requests", "options", connectionId],
    enabled: !!connectionId,
    queryFn: async () =>
      optionsSchema.parse(await requestJSON(`/api/requests/options?${new URLSearchParams({ connectionId })}`)),
  })
export const requestSearch = (connectionId: string, kind: CatalogTitle["kind"], term: string) =>
  queryOptions({
    queryKey: ["requests", "search", connectionId, kind, term],
    enabled: !!connectionId && !!term.trim(),
    retry: false,
    queryFn: async (): Promise<CatalogTitle[]> => {
      const data = await requestJSON(`/api/requests/search?${new URLSearchParams({ connectionId, term })}`)
      return kind === "movie"
        ? z
            .array(movieSchema)
            .parse(data)
            .map(movie => ({ kind, movie }))
        : z
            .array(seriesSchema)
            .parse(data)
            .map(series => ({ kind, series }))
    },
  })
export function requestList(identity?: string) {
  const key = ["requests", "list"]
  const filter = identity === undefined ? "" : `?${new URLSearchParams({ identity })}`
  return queryOptions({
    queryKey: identity === undefined ? key : [...key, identity],
    queryFn: async () => z.array(recordSchema).parse(await requestJSON(`/api/requests${filter}`)),
  })
}
export const titleStatus = (connectionId: string, kind: CatalogTitle["kind"], id: number, slug = "") => {
  const identity = `${kind === "movie" ? "tmdb" : "tvdb"}:${id}`
  return queryOptions({
    queryKey: ["requests", "title", connectionId, identity, slug],
    enabled: !!connectionId && id > 0,
    queryFn: async () =>
      readFields.parse(
        await requestJSON(`/api/requests/title?${new URLSearchParams({ connectionId, identity, slug })}`)
      ),
  })
}
const collectionRefSchema = z.object({ tmdbId: z.number(), name: z.string() })
const detailsSchema = z.discriminatedUnion("status", [
  z.object({
    status: z.literal("available"),
    tmdbId: z.number(),
    imdbId: z.string().optional(),
    title: z.string(),
    year: z.number().optional(),
    overview: z.string().optional(),
    tagline: z.string().optional(),
    runtime: z.number().optional(),
    genres: z.array(z.string()),
    score: z.number().optional(),
    releaseStatus: z.string().optional(),
    releaseDate: z.string().optional(),
    seasons: z.number().optional(),
    posterUrl: z.string().optional(),
    backdropUrl: z.string().optional(),
    collection: collectionRefSchema.optional(),
  }),
  z.object({ status: z.literal("unavailable"), reason: z.string() }),
])
export type TitleDetails = z.infer<typeof detailsSchema>
export const tmdbDetails = (kind: CatalogTitle["kind"], id: number) =>
  queryOptions({
    queryKey: ["requests", "details", kind, id],
    enabled: id > 0,
    queryFn: async () =>
      detailsSchema.parse(await requestJSON(`/api/requests/details?${new URLSearchParams({ kind, id: String(id) })}`)),
  })
export const requestRecord = (id: string) =>
  queryOptions({
    queryKey: ["requests", "record", id],
    enabled: !!id,
    queryFn: async () => recordSchema.parse(await requestJSON(`/api/requests/${encodeURIComponent(id)}`)),
  })
export async function saveRequestDefaults(connectionId: string, defaults: RequestDefaults) {
  await requestJSON(`/api/requests/defaults?${new URLSearchParams({ connectionId })}`, jsonRequest("PUT", defaults))
}
const routeSchema = z.object({
  connectionId: z.string(),
  arrGeneration: z.number().optional(),
  reason: z.string(),
  originalLanguage: z.string(),
  managed: z.boolean(),
})
const previewSchema = targetSchema.extend(routeSchema.shape).extend({
  choices: z.array(z.string()).optional(),
  tags: z.array(requestTagSchema).optional(),
  problem: z.string().optional(),
  routeToken: z.string(),
  detailsProblem: z.string().optional(),
  options: optionsSchema.optional(),
  collection: collectionRefSchema.optional(),
  parts: z.array(routeSchema.extend({ tmdbId: z.number() })).optional(),
})
export type RequestPreview = z.infer<typeof previewSchema>
export type ConfirmedDestination = Pick<RequestPreview, "connectionId" | "arrGeneration" | "tags"> &
  Partial<z.infer<typeof targetSchema>>
type RequestInput = RequestSettings & { connectionId: string } & (
    | { tmdbId: number; collectionId?: number }
    | { tvdbId: number; seriesType?: SeriesType }
    | { artistMbid: string }
    | { releaseGroupId: string }
  )
export const requestPreview = (input: RequestInput, dialog: string, refresh: number) =>
  queryOptions({
    queryKey: ["requests", "preview", dialog, input, refresh],
    staleTime: Infinity,
    retry: false,
    queryFn: async () =>
      previewSchema.parse(
        await requestJSON("/api/requests/preview", jsonRequest("POST", refresh ? { ...input, live: true } : input))
      ),
  })

export async function submitRequest(input: RequestInput, routeToken: string, scope?: SeasonScope) {
  if ("tvdbId" in input && !scope) throw new APIRequestError("Choose seasons or All seasons for one TV series.")
  const seasons = scope && {
    allSeasons: scope.all,
    seasons: scope.all ? (scope.specials ? [0] : []) : scope.seasons,
  }
  return recordSchema.parse(
    await requestJSON(
      "/api/requests",
      jsonRequest("POST", { ...input, routeToken, ...seasons }),
      "artistMbid" in input ? "Artist monitoring failed" : undefined
    )
  )
}

export const progressSteps = ["Requested", "Searching", "Downloading", "Imported", "Confirmed", "Watched"]
type Features = ReturnType<typeof useFeatures>

export function requestSteps(confirmation: boolean, recording: boolean) {
  return progressSteps.filter(step => (step !== "Confirmed" || confirmation) && (step !== "Watched" || recording))
}

export function requestProgress(record: RequestRecord, features: Features) {
  const video = record.kind === "movie" || record.kind === "tv"
  const confirmation =
    video && features.availability && features.confirmation && features.allows("refreshes", record.connectionId)
  const recording = video && features.recording
  const watchStatus = recording ? recordWatchStatus(record) : undefined
  const stage = recordStage(record)
  const imported = stage === 4 && !confirmation
  return {
    confirmation,
    recording,
    watchStatus,
    stage: imported ? 3 : stage,
    status: imported ? "Imported" : recordStatus(record),
  }
}

export function recordWatchStatus(record: RequestRecord) {
  if ((record.kind !== "movie" && record.kind !== "tv") || !record.watch?.watched) return undefined
  if (record.kind === "movie") return "Watched"
  if (record.watch.total === undefined) return `${record.watch.watched} episodes watched`
  if (record.watch.watched >= record.watch.total) return "Watched"
  return `${record.watch.watched} of ${record.watch.total} episodes watched`
}
export function titleData(title: CatalogTitle) {
  return title.kind === "movie" ? title.movie : title.series
}
export function recordTitle(record: RequestRecord): CatalogTitle | undefined {
  if (record.kind === "movie" && record.movie)
    return { kind: "movie", movie: { ...record.movie, posterUrl: record.posterUrl ?? record.movie.posterUrl } }
  if (record.kind === "tv" && record.series)
    return { kind: "tv", series: { ...record.series, posterUrl: record.posterUrl ?? record.series.posterUrl } }
}
export function recordStage(record: RequestRecord) {
  if (record.progressStatus)
    return ["requested", "searching", "downloading", "imported", "confirmed"].indexOf(record.progressStatus)
  if (record.arrStatus === "removed") return 0
  if (record.kind === "movie" && record.arrStatus) return record.arrStatus === "imported" ? 3 : 0
  if (record.kind === "movie" && record.movie?.hasFile) return 3
  if (record.kind === "tv") {
    if (
      record.arrStatus !== "missing" &&
      record.progress.total > 0 &&
      record.progress.current === record.progress.total
    )
      return 3
    if (record.progress.downloading > 0) return 2
  }
  return 0
}
export function recordStatus(record: RequestRecord, connection = recordArr(record)) {
  if (record.state === "waiting") return "Waiting for Lidarr"
  if (record.state === "failed") return "Submission failed"
  if (record.progressStatus === "confirmed" && record.confirmedBy) return `Confirmed on ${record.confirmedBy}`
  if (record.progressStatus) return progressSteps[recordStage(record)]
  if (record.arrStatus === "removed") return "Removed"
  const stage = recordStage(record)
  return stage > 0 ? progressSteps[stage] : record.state === "accepted" ? `Accepted by ${connection}` : "Requested"
}

export function titleKey(title: CatalogTitle) {
  return `${title.kind}:${title.kind === "movie" ? title.movie.tmdbId : title.series.tvdbId}`
}

export function recordArr(record: Pick<RequestRecord, "kind">) {
  return record.kind === "movie" ? "Radarr" : record.kind === "tv" ? "Sonarr" : "Lidarr"
}
export function recordName(record: RequestRecord) {
  if (record.title) return record.title
  const title = recordTitle(record)
  if (title) return titleData(title).title
  return record.kind === "movie"
    ? `Movie · TMDB ${record.tmdbId}`
    : record.kind === "tv"
      ? `TV · TVDB ${record.tvdbId}`
      : `${record.kind === "artist" ? "Artist" : "Release"} · ${record.releaseGroupId || record.artistMbid}`
}
export function serviceStatus(status: string) {
  return status.charAt(0).toUpperCase() + status.slice(1)
}

const collectionOptionsSchema = z.union([
  collectionRefSchema.extend({
    posterUrl: z.string(),
    monitored: z.boolean(),
    parts: z.array(
      z.object({ tmdbId: z.number(), title: z.string(), year: z.number(), posterUrl: z.string(), managed: z.boolean() })
    ),
  }),
  z.object({ status: z.literal("unavailable"), reason: z.string() }),
])
const collectionResultSchema = z.object({
  collection: collectionRefSchema.extend({
    monitoring: z.enum(["monitored", "pending", "failed"]),
    tagFailures: z.array(z.number()).optional(),
    problem: z.string().optional(),
  }),
  requests: z.array(movieRecordSchema.transform(record => ({ ...record, kind: "movie" as const }))),
})
export type CollectionRef = z.infer<typeof collectionRefSchema>
export type CollectionOptions = z.infer<typeof collectionOptionsSchema>
export type CollectionResult = z.infer<typeof collectionResultSchema>
export const collectionOptions = (connectionId: string, collectionId: number) =>
  queryOptions({
    queryKey: ["requests", "collection", connectionId, collectionId],
    enabled: !!connectionId && collectionId > 0,
    queryFn: async () =>
      collectionOptionsSchema.parse(
        await requestJSON(`/api/requests/collection?${new URLSearchParams({ connectionId, id: String(collectionId) })}`)
      ),
  })
export async function submitCollectionRequest(
  tmdbId: number,
  connectionId: string,
  collectionId: number,
  settings: RequestSettings & { routeToken?: string }
) {
  const result = z
    .union([collectionResultSchema, z.object({ status: z.literal("unavailable"), reason: z.string() })])
    .parse(await requestJSON("/api/requests", jsonRequest("POST", { connectionId, tmdbId, collectionId, ...settings })))
  if ("status" in result) throw new APIRequestError(result.reason)
  return result
}

export function recordTitleRef(record: RequestRecord): TitleRef {
  if (record.kind === "movie") return { kind: "movie", tmdbId: record.tmdbId }
  if (record.kind === "tv") return { kind: "series", tvdbId: record.tvdbId }
  return { kind: "artist", foreignArtistId: record.artistMbid }
}
