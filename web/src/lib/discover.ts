import { queryOptions } from "@tanstack/react-query"
import { z } from "zod"
import { albumArt, artistSchema } from "@/lib/music"
import { apiRequest } from "@/lib/ui-api"

const arrSchema = z.object({ connectionId: z.string(), name: z.string().optional() })
const cardSchema = z.object({
  tmdbId: z.number(),
  tvdbId: z.number().optional(),
  kind: z.enum(["movie", "tv"]),
  title: z.string(),
  overview: z.string(),
  posterUrl: z.string().optional(),
  reason: z.string().optional(),
  managedBy: z.array(arrSchema),
  targets: z.array(arrSchema),
})
const albumSchema = z.object({
  id: z.number(),
  foreignAlbumId: z.string().optional(),
  connectionId: z.string(),
  title: z.string(),
  releaseDate: z.string(),
  posterUrl: z.string().optional(),
  artist: artistSchema,
})
const discoverySchema = z.object({
  status: z.enum(["available", "unavailable"]),
  rows: z.array(
    z.object({
      name: z.string(),
      status: z.string(),
      reason: z.string().optional(),
      coverage: z.string().optional(),
      window: z.string().optional(),
      cards: z.array(cardSchema),
      albums: z.array(albumSchema).optional(),
    })
  ),
})
export type DiscoveryCard = z.infer<typeof cardSchema>
export type UpcomingAlbum = z.infer<typeof albumSchema>
export const upcomingArt = (album: UpcomingAlbum) =>
  albumArt(album.foreignAlbumId, album.title, album.artist.foreignArtistId, album.artist.artistName)
export type Discovery = z.infer<typeof discoverySchema>

export const discoverOptions = queryOptions({
  queryKey: ["discover"],
  queryFn: async () => discoverySchema.parse(await (await apiRequest("/api/discover")).json()),
  retry: false,
})
