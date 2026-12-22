import { useFeatures, useGroups } from "@/lib/groups"
import { useQuery } from "@tanstack/react-query"
import { connectionOptions } from "@/lib/connections"
import { requestList, requestSearch, type CatalogTitle } from "@/lib/requests"
import { useSessionGuard } from "@/lib/ui-hooks"

export function useTitleSources() {
  const features = useFeatures()
  const groups = useGroups()
  function uses(kind: string, group: "refreshes" | "requests") {
    return Object.entries(groups.kinds).some(([id, name]) => name === kind && features.allows(group, id))
  }
  return { uses, musicAvailability: features.availability && uses("plex", "requests") }
}

export function useTitleConnections(enabled: boolean) {
  const registry = useQuery({ ...connectionOptions, enabled })
  return enabled ? registry : undefined
}

export function useTitleRequests(identity: string, enabled: boolean) {
  const features = useFeatures()
  const list = useQuery({ ...requestList(identity), enabled })
  return {
    records: enabled ? (list.data?.filter(record => features.allows("requests", record.connectionId)) ?? []) : [],
    isLoading: enabled && list.isLoading,
    error: enabled ? list.error : null,
    refetch: list.refetch,
  }
}

export function useRequestTitle(kind: CatalogTitle["kind"], id: number, connectionId?: string, requestId?: string) {
  const features = useFeatures()
  const { uses } = useTitleSources()
  const arrKind = kind === "movie" ? "radarr" : "sonarr"
  const refresh = uses(arrKind, "refreshes")
  const registry = useTitleConnections(features[kind] || refresh)
  const identity = `${kind === "movie" ? "tmdb" : "tvdb"}:${id}`
  const list = useTitleRequests(identity, features[kind] && id > 0)
  const sources = registry?.data?.filter(c => c.kind === arrKind) ?? []
  const arrs = sources.filter(c => features.allows("requests", c.id))
  const { records } = list
  const selected = records.find(record => record.id === requestId)
  const explicit = arrs.find(c => c.id === connectionId)
  const preferred = selected ?? records[0]
  const choosing = list.isLoading && arrs.length > 1
  const connection = explicit ?? (choosing ? undefined : (arrs.find(c => c.id === preferred?.connectionId) ?? arrs[0]))
  const refreshSources = sources.filter(c => features.allows("refreshes", c.id))
  const statusSource =
    refreshSources.find(c => c.id === connectionId) ?? connection ?? (choosing ? undefined : refreshSources[0])
  const lookup = useQuery(requestSearch(connection?.id ?? "", kind, id ? identity : ""))
  const title = lookup.data?.find(t => (t.kind === "movie" ? t.movie.tmdbId === id : t.series.tvdbId === id))
  const saved = selected ?? records.find(record => record.connectionId === connection?.id)
  useSessionGuard(registry?.error || lookup.error || list.error)
  return { refresh, statusSource, registry, arrs, connection, lookup, title, saved, records, list }
}
