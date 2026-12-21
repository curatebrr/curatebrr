import { queryOptions } from "@tanstack/react-query"
import { z } from "zod"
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
const connectionSchema = z.object({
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
  webhookUsername?: string
  webhookPassword?: string
  plexPin?: PlexPIN
}
export const connectionOptions = queryOptions({
  queryKey: ["ui", "connections"],
  queryFn: async () => z.array(connectionSchema).parse(await (await apiRequest("/api/connections")).json()),
})
