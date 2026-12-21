import { queryOptions } from "@tanstack/react-query"
import type { useFeatures } from "@/lib/groups"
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
      kind: z.enum(["movie", "tv", "album"]).optional(),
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

export function visibleDiscovery(data: Discovery, features: ReturnType<typeof useFeatures>): Discovery {
  const allowed = (item: { connectionId: string }) => features.allows("requests", item.connectionId)
  const rows = data.rows
    .filter(row => {
      const kind = row.kind ?? (row.name === "Upcoming albums" ? "album" : row.cards[0]?.kind)
      return kind === "album" ? features.albumDiscovery : features.videoDiscovery && (!kind || features[kind])
    })
    .map(row => ({
      ...row,
      albums: row.albums?.filter(allowed),
      cards: row.cards
        .filter(card => features[card.kind])
        .map(card => ({
          ...card,
          managedBy: card.managedBy.filter(allowed),
          targets: card.targets.filter(allowed),
        })),
    }))
  const unavailable =
    features.videoDiscovery &&
    data.status === "unavailable" &&
    (!rows.length || rows.some(row => row.name !== "Upcoming albums" && row.status !== "available"))
  return { rows, status: unavailable ? "unavailable" : "available" }
}
