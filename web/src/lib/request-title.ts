import { useFeatures, useGroups } from "@/lib/groups"
import { useQuery } from "@tanstack/react-query"
import { connectionOptions } from "@/lib/connections"
import { requestList, requestSearch, type CatalogTitle, type RequestRecord } from "@/lib/requests"
import { useSessionGuard } from "@/lib/ui-hooks"

function requests(kind: CatalogTitle["kind"], id: number, record: RequestRecord) {
  return record.kind === "movie"
    ? kind === "movie" && record.tmdbId === id
    : record.kind === "tv" && kind === "tv" && record.tvdbId === id
}

export function useTitleSources() {
  const features = useFeatures()
  const groups = useGroups()
  function uses(kind: string, group: "refreshes" | "requests") {
    return !groups || Object.entries(groups.kinds).some(([id, name]) => name === kind && features.allows(group, id))
  }
  return { uses, musicAvailability: features.availability && uses("plex", "requests") }
}

export function useRequestTitle(kind: CatalogTitle["kind"], id: number, connectionId?: string, requestId?: string) {
  const features = useFeatures()
  const { uses } = useTitleSources()
  const arrKind = kind === "movie" ? "radarr" : "sonarr"
  const refresh = uses(arrKind, "refreshes")
  const registry = useQuery({ ...connectionOptions, enabled: features[kind] || refresh })
  const list = useQuery({ ...requestList(), enabled: features[kind] })
  const sources = registry.data?.filter(c => c.kind === arrKind) ?? []
  const arrs = sources.filter(c => features.allows("requests", c.id))
  const records =
    list.data?.filter(record => features.allows("requests", record.connectionId) && requests(kind, id, record)) ?? []
  const connection =
    arrs.find(c => c.id === connectionId) ??
    arrs.find(c => records.some(record => record.connectionId === c.id)) ??
    arrs[0]
  const refreshSources = sources.filter(c => features.allows("refreshes", c.id))
  const statusSource = refreshSources.find(c => c.id === connectionId) ?? connection ?? refreshSources[0]
  const lookup = useQuery(
    requestSearch(connection?.id ?? "", kind, id ? `${kind === "movie" ? "tmdb" : "tvdb"}:${id}` : "")
  )
  const title = lookup.data?.find(t => (t.kind === "movie" ? t.movie.tmdbId === id : t.series.tvdbId === id))
  const saved =
    records.find(record => record.id === requestId) ?? records.find(record => record.connectionId === connection?.id)
  useSessionGuard(registry.error || lookup.error || list.error)
  return { refresh, statusSource, registry, arrs, connection, lookup, title, saved, records, list }
}
