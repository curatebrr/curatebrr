import { fetchWithSources } from "@/lib/outside-sources"
import { queryOptions } from "@tanstack/react-query"
import { z } from "zod"
import { appPath } from "@/lib/app-path"
import { AuthRequestError } from "@/lib/auth-error"

export const activityStates = [
  "Waiting",
  "Held",
  "Sent",
  "Sent to new location",
  "Left to Silo's daily scan",
  "Confirmed",
  "Retried",
  "Mismatch",
  "Unknown",
] as const
const activitySchema = z.lazy(createActivitySchema)
function createActivitySchema() {
  return z.object({
    items: z.array(
      z.object({
        id: z.string(),
        title: z.string(),
        detail: z.string(),
        arr: z.string(),
        sourceKind: z.enum(["radarr", "sonarr", "lidarr"]),
        serverId: z.string(),
        server: z.string(),
        state: z.enum(activityStates),
        occurredAt: z.string(),
        note: z.string(),
        titleRef: z
          .discriminatedUnion("kind", [
            z.object({ kind: z.literal("movie"), tmdbId: z.number() }),
            z.object({ kind: z.literal("series"), tvdbId: z.number() }),
            z.object({ kind: z.literal("artist"), foreignArtistId: z.string() }),
          ])
          .nullable()
          .optional(),
      })
    ),
    summary: z.object({
      confirmedToday: z.number(),
      awaitingConfirmation: z.number(),
      held: z.number(),
      mismatches: z.number(),
    }),
    arrs: z.array(z.string()),
    servers: z.array(z.object({ id: z.string(), name: z.string() })),
  })
}
const eventsSchema = z.lazy(createEventsSchema)
function createEventsSchema() {
  return z.object({
    title: z.string(),
    detail: z.string(),
    events: z.array(
      z.object({ id: z.string(), occurredAt: z.string(), server: z.string(), state: z.string(), detail: z.string() })
    ),
  })
}
const fileSchema = z.object({ path: z.string(), size: z.number() })
const mismatchesSchema = z.lazy(createMismatchesSchema)
function createMismatchesSchema() {
  return z.object({
    items: z.array(
      z.object({
        id: z.string(),
        activityId: z.string(),
        title: z.string(),
        detail: z.string(),
        arr: z.string(),
        sourceKind: z.string().optional(),
        server: z.string(),
        serverKind: z.string(),
        expected: z.array(fileSchema),
        actual: z.array(fileSchema),
        since: z.string(),
        notified: z.boolean().nullable(),
      })
    ),
    lastCompare: z.string().nullable(),
    unanswered: z.array(
      z.object({ connectionId: z.string(), name: z.string(), kind: z.string(), library: z.string().optional() })
    ),
  })
}
const serversSchema = z.lazy(createServersSchema)
function createServersSchema() {
  return z.object({
    items: z.array(
      z.object({
        id: z.string(),
        name: z.string(),
        kind: z.enum(["silo", "plex", "jellyfin", "emby"]),
        url: z.string(),
        libraries: z.array(z.string()),
        healthy: z.boolean(),
        anchor: z.object({ state: z.string(), path: z.string() }),
        heldCount: z.number(),
        readyCount: z.number(),
        lastPass: z.string().nullable(),
        nextPass: z.string().nullable(),
        confirmedCount: z.number().nullable(),
        build: z.string(),
        capabilities: z.object({
          folderRefresh: z.boolean().nullable(),
          filePathSize: z.boolean().nullable(),
          observedAt: z.string().nullable(),
        }),
        consecutiveFailures: z.number(),
      })
    ),
  })
}
export type Activity = z.infer<typeof activitySchema>
export type MediaServer = z.infer<typeof serversSchema>["items"][number]
export type Mismatch = z.infer<typeof mismatchesSchema>["items"][number]
export type UnansweredList = z.infer<typeof mismatchesSchema>["unanswered"][number]

export class APIRequestError extends Error {
  /** The HTTP status curatebrr answered with; unset when it did not answer. */
  readonly status?: number
  readonly headers?: Headers
  constructor(message: string, options?: ErrorOptions & { status?: number; headers?: Headers }) {
    super(message, options)
    this.status = options?.status
    this.headers = options?.headers
  }
}

export async function apiRequest(path: string, init?: RequestInit) {
  const fallback = "Request failed. Check the connection and try again."
  let response: Response
  try {
    response = await fetchWithSources(appPath(path), { credentials: "same-origin", cache: "no-store", ...init })
  } catch (error) {
    throw new APIRequestError(fallback, { cause: error })
  }
  if (response.status === 401) throw new AuthRequestError(401)
  if (!response.ok) {
    let message = response.status === 410 ? "Plex authorization expired. Connect with Plex again." : fallback
    if (response.status === 502 && (response.headers.get("Content-Type") || "").includes("application/json")) {
      const problem = z
        .object({
          code: z.enum(["silo_request_failed", "jellyfin_access_denied", "emby_access_denied"]),
          error: z.string(),
        })
        .safeParse(await response.json().catch(() => null))
      if (problem.success) {
        message =
          problem.data.code === "jellyfin_access_denied"
            ? "Jellyfin denied access. Check the profile’s permissions or sign in again."
            : problem.data.code === "emby_access_denied"
              ? "Emby denied access. Check the profile’s permissions or sign in again."
              : problem.data.error.trim() || message
      }
    }
    if (response.status >= 400 && response.status < 500) {
      const body = await response.text().catch(() => "")
      const contentType = response.headers.get("Content-Type") || ""
      if (contentType.includes("application/json")) {
        try {
          const data = z
            .object({ error: z.string().optional(), message: z.string().optional() })
            .parse(JSON.parse(body))
          message = data.error?.trim() || data.message?.trim() || message
        } catch {
          /* Invalid error bodies use the recovery message. */
        }
      } else if (contentType.includes("text/plain")) {
        message = body.trim() || message
      }
    }
    throw new APIRequestError(message, { status: response.status, headers: response.headers })
  }
  return response
}
export function jsonRequest(method: string, body?: unknown): RequestInit {
  return {
    method,
    headers: { "Content-Type": "application/json" },
    ...(body === undefined ? {} : { body: JSON.stringify(body) }),
  }
}
export const activityOptions = (filters: { arr: string; server: string; state: string }) =>
  queryOptions({
    queryKey: ["ui", "activity", filters],
    queryFn: async () =>
      activitySchema.parse(await (await apiRequest(`/api/ui/activity?${new URLSearchParams(filters)}`)).json()),
  })
export const eventOptions = (id: string) =>
  queryOptions({
    queryKey: ["ui", "events", id],
    queryFn: async () =>
      eventsSchema.parse(await (await apiRequest(`/api/activity/${encodeURIComponent(id)}/events`)).json()),
  })
export const mismatchOptions = queryOptions({
  queryKey: ["ui", "mismatches"],
  queryFn: async () => mismatchesSchema.parse(await (await apiRequest("/api/mismatches")).json()),
})
export const serverOptions = queryOptions({
  queryKey: ["ui", "servers"],
  queryFn: async () => serversSchema.parse(await (await apiRequest("/api/servers")).json()),
})

const libraryCountsSchema = z.lazy(createLibraryCountsSchema)
function createLibraryCountsSchema() {
  return z.object({
    countedAt: z.string(),
    items: z.array(
      z.object({
        id: z.string(),
        name: z.string(),
        counts: z.partialRecord(
          z.enum(["movie", "series", "season", "episode", "artist", "album", "track"]),
          z.number().nullable()
        ),
      })
    ),
  })
}
export type LibraryCounts = z.infer<typeof libraryCountsSchema>["items"][number]["counts"]

export function libraryOptions(server: MediaServer) {
  return queryOptions({
    queryKey: [...serverOptions.queryKey, server.id, "libraries", server.libraries],
    queryFn: async () => {
      const response = await apiRequest(`/api/servers/${encodeURIComponent(server.id)}/libraries`)
      return libraryCountsSchema.parse(await response.json())
    },
    retry: false,
  })
}
