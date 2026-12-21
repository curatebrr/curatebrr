import { useQuery } from "@tanstack/react-query"
import { connectionOptions } from "@/lib/connections"
import { requestList, requestSearch, type CatalogTitle, type RequestRecord } from "@/lib/requests"
import { useSessionGuard } from "@/lib/ui-hooks"

function requests(kind: CatalogTitle["kind"], id: number, record: RequestRecord) {
  return record.kind === "movie"
    ? kind === "movie" && record.tmdbId === id
    : record.kind === "tv" && kind === "tv" && record.tvdbId === id
}

export function useRequestTitle(kind: CatalogTitle["kind"], id: number, connectionId?: string, requestId?: string) {
  const registry = useQuery(connectionOptions)
  const list = useQuery(requestList())
  const arrs = registry.data?.filter(c => c.kind === (kind === "movie" ? "radarr" : "sonarr")) ?? []
  const records = list.data?.filter(record => requests(kind, id, record)) ?? []
  const connection =
    arrs.find(c => c.id === connectionId) ??
    arrs.find(c => records.some(record => record.connectionId === c.id)) ??
    arrs[0]
  const lookup = useQuery(
    requestSearch(connection?.id ?? "", kind, id ? `${kind === "movie" ? "tmdb" : "tvdb"}:${id}` : "")
  )
  const title = lookup.data?.find(t => (t.kind === "movie" ? t.movie.tmdbId === id : t.series.tvdbId === id))
  const saved =
    records.find(record => record.id === requestId) ?? records.find(record => record.connectionId === connection?.id)
  useSessionGuard(registry.error || lookup.error || list.error)
  return { registry, arrs, connection, lookup, title, saved, records, list }
}
