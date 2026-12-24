import { queryOptions } from "@tanstack/react-query"
import { z } from "zod"
import { groupKey, type GroupResponse, type Group, type Settings, type Uses } from "@/lib/groups"
import { apiRequest } from "@/lib/ui-api"

export const connectionKinds = [
  "silo",
  "plex",
  "jellyfin",
  "emby",
  "radarr",
  "sonarr",
  "lidarr",
  "discord",
  "tautulli",
] as const
export const kindLabels = {
  silo: "Silo",
  plex: "Plex",
  jellyfin: "Jellyfin",
  emby: "Emby",
  radarr: "Radarr",
  sonarr: "Sonarr",
  lidarr: "Lidarr",
  discord: "Discord",
  tautulli: "Tautulli",
}
export const profileSchema = z.object({ id: z.string().min(1), name: z.string() })
export const librarySchema = z.object({
  id: z.string(),
  name: z.string(),
  paths: z
    .array(z.string())
    .nullable()
    .transform(value => value ?? []),
})
const accountSchema = z.object({ name: z.string(), administrator: z.boolean(), everyProfile: z.boolean() })
export const loginCheckSchema = z.object({ account: accountSchema, libraries: z.array(librarySchema) })
const connectionSchema = z.object({
  account: accountSchema.optional(),
  arrGeneration: z.int().nonnegative().optional(),
  id: z.string(),
  kind: z.enum(connectionKinds),
  name: z.string(),
  url: z.string(),
  profileId: z.string(),
  webhookURL: z.string(),
  webhookCredentialsSet: z.boolean(),
  pathMapping: z.object({ from: z.string(), to: z.string() }),
  libraries: z
    .array(librarySchema)
    .nullable()
    .transform(value => value ?? []),
  selectedLibraries: z
    .array(z.string())
    .nullable()
    .transform(value => value ?? []),
  health: z
    .object({ build: z.string().optional(), unhealthy: z.boolean(), lastError: z.string().optional() })
    .optional(),
})
export const plexPINSchema = z.object({ id: z.number(), code: z.string(), clientId: z.string(), authUrl: z.url() })
export type Connection = z.infer<typeof connectionSchema>
export type Account = z.infer<typeof accountSchema>
export type Profile = z.infer<typeof profileSchema>
export type Library = z.infer<typeof librarySchema>
export type PlexPIN = Pick<z.infer<typeof plexPINSchema>, "id" | "code" | "clientId">
export type ConnectionInput = {
  kind: Connection["kind"]
  name: string
  url: string
  profileId: string
  pathMapping: { from: string; to: string }
  selectedLibraries: string[]
  credential?: string
  login?: { username: string; password: string }
  webhookUsername?: string
  webhookPassword?: string
  plexPin?: PlexPIN
  uses?: Uses
  groupVersion?: string
}
export const connectionRegistry = queryOptions({
  queryKey: ["ui", "connections"],
  queryFn: async ({ client }) => {
    // Pair rows with the settings used to request them, even if a newer
    // settings event arrives while the list is in flight.
    const version = client.getQueryData<GroupResponse>(groupKey)?.version
    const rows = z.array(connectionSchema).parse(await (await apiRequest("/api/connections")).json())
    return { version, rows }
  },
})
export const connectionOptions = queryOptions({
  ...connectionRegistry,
  select: data => data.rows,
})

export const groupNames = { requests: "Requests", playback: "Playback", refreshes: "Refreshes" }
export const groupKeys: Group[] = ["requests", "playback", "refreshes"]

export function supportedGroups(kind: Connection["kind"]): Group[] {
  switch (kind) {
    case "radarr":
    case "sonarr":
    case "lidarr":
      return ["requests", "refreshes"]
    case "tautulli":
      return ["playback"]
    default:
      return groupKeys
  }
}

export function newUses(kind: Connection["kind"], settings: Settings): Uses {
  const supported = supportedGroups(kind)
  const uses: Uses = { requests: false, playback: false, refreshes: false, recentlyAdded: false, paused: false }
  for (const key of supported) uses[key] = settings.groups[key].enabled
  uses.recentlyAdded =
    (kind === "plex" || kind === "silo") &&
    groupKeys.some(key => uses[key] && settings.groups[key].options.recentlyAdded)
  return uses
}

export function availableKind(kind: Connection["kind"], settings: Settings) {
  const { requests, playback, refreshes } = settings.groups
  switch (kind) {
    case "radarr":
    case "sonarr":
    case "lidarr":
      return requests.enabled || refreshes.enabled
    case "tautulli":
      return playback.enabled && playback.options.recording && playback.options.tautulli
    case "discord":
      return groupKeys.some(key => settings.groups[key].enabled && settings.groups[key].options.discord)
    case "plex":
      return requests.enabled || playback.enabled || refreshes.enabled
    default:
      return true
  }
}
