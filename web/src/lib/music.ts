import { queryOptions } from "@tanstack/react-query"
import { z } from "zod"
import { appPath } from "@/lib/app-path"
import { apiRequest } from "@/lib/ui-api"

const coverage = {
  status: z.string(),
  observedAlbums: z.number().default(0),
  observedTracks: z.number().default(0),
  completenessKnown: z.boolean().default(false),
  problem: z.string().optional(),
}
export const musicStatusSchema = z.object({
  ...coverage,
  servers: z.array(
    z.object({
      ...coverage,
      connectionId: z.string(),
      name: z.string(),
      libraries: z.array(
        z.object({
          ...coverage,
          libraryId: z.string(),
          name: z.string().default(""),
          nativeUrl: z.string().optional(),
        })
      ),
    })
  ),
})
export const artistSchema = z.object({
  id: z.number(),
  foreignArtistId: z.string(),
  artistName: z.string(),
  monitored: z.boolean(),
  posterUrl: z.string().optional(),
  arrUrl: z.string().optional(),
  libraryStatus: musicStatusSchema.nullable().optional(),
})
export type Artist = z.infer<typeof artistSchema>
export type MusicStatus = z.infer<typeof musicStatusSchema>
export const artistSearch = (connectionId: string, term: string) =>
  queryOptions({
    queryKey: ["requests", "artists", connectionId, term],
    enabled: !!connectionId && !!term.trim(),
    retry: false,
    queryFn: async () =>
      z
        .object({ artists: z.array(artistSchema) })
        .parse(await (await apiRequest(`/api/requests/search?${new URLSearchParams({ connectionId, term })}`)).json())
        .artists,
  })

export function artistArt(id?: string | null, name?: string | null) {
  if (!id && !name) return undefined
  const query = name ? `?${new URLSearchParams({ name })}` : ""
  return appPath(`/api/music-art/artist/${encodeURIComponent(id || "unknown")}${query}`)
}

export function albumArt(id?: string, name?: string, artistId?: string, artist?: string) {
  if (!id) return undefined
  const query = new URLSearchParams()
  if (name) query.set("name", name)
  if (artistId) query.set("artistId", artistId)
  if (artist) query.set("artist", artist)
  return appPath(`/api/music-art/album/${encodeURIComponent(id)}?${query}`)
}
