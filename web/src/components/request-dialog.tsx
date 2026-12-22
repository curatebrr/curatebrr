import { useFeatures } from "@/lib/groups"
import { useQueryClient } from "@tanstack/react-query"
import { Link } from "@tanstack/react-router"
import { useState } from "react"
import { ExternalLink } from "lucide-react"
import { AppLogo } from "@/components/app-logo"
import { TitleRequest, type TitleTarget } from "@/components/catalog"
import { Modal, QueryStatus } from "@/components/ui-common"
import { arrTitleHref, requestList, requestRecord, titleData } from "@/lib/requests"
import { useRequestTitle } from "@/lib/request-title"

export function RequestDialog({
  kind,
  id,
  connectionId,
  onClose,
  onConnectionChange,
}: TitleTarget & { onClose: () => void; onConnectionChange?: (connectionId: string) => void }) {
  const features = useFeatures()
  const [sourceId, setSourceId] = useState(connectionId)
  const [pending, setPending] = useState(false)
  const { registry, arrs, connection, lookup, title, records } = useRequestTitle(kind, id, sourceId)
  const client = useQueryClient()
  if (!features[kind] || !registry) return null
  const arr = kind === "movie" ? "Radarr" : "Sonarr"
  const source = kind === "movie" ? "TMDB" : "TVDB"
  return (
    <Modal
      title={title ? `Request ${titleData(title).title}` : `Request ${kind === "movie" ? "movie" : "TV"}`}
      onClose={onClose}
      busy={pending}
    >
      <div className="request-dialog">
        <QueryStatus pending={registry.isPending} error={registry.error} retry={registry.refetch} />
        {registry.data && !connection && (
          <p className="small muted">
            Connect {arr} in <Link to="/connections">Connections</Link> to request this title.
          </p>
        )}
        {connection && !id && <p className="small muted">This link has no {source} id.</p>}
        <QueryStatus pending={lookup.isLoading} error={lookup.error} retry={lookup.refetch} />
        {connection && arrs.length > 1 && !title && (lookup.isError || lookup.isSuccess) && (
          <label className="field">
            {arr} lookup source
            <select value={connection.id} onChange={event => setSourceId(event.target.value)}>
              {arrs.map(item => (
                <option key={item.id} value={item.id}>
                  {item.name}
                </option>
              ))}
            </select>
          </label>
        )}
        {connection && lookup.data && !title && (
          <p className="notice neutral" role="status">
            {connection.name} lookup has no match for {source} {id}.
          </p>
        )}
        {title && connection && titleData(title).id > 0 && (
          <p className="request-managed">
            <span className="badge green">
              <AppLogo kind={connection.kind} />
              <span>In {connection.name}</span>
            </span>
            {arrTitleHref(connection.url, kind, titleData(title).titleSlug) && (
              <a
                className="btn ghost"
                href={arrTitleHref(connection.url, kind, titleData(title).titleSlug)}
                target="_blank"
                rel="noreferrer"
              >
                Open in {connection.name}
                <ExternalLink className="icon" />
              </a>
            )}
          </p>
        )}
        {title && connection && (
          <TitleRequest
            onPendingChange={setPending}
            onOpenSaved={onClose}
            onConnectionChange={onConnectionChange}
            key={`${connection.id}:${id}`}
            title={title}
            connection={connection}
            arrs={arrs}
            records={records}
            onSubmitted={record => {
              client.setQueryData(requestRecord(record.id).queryKey, record)
              void client.invalidateQueries({ queryKey: requestList().queryKey })
              void client.invalidateQueries({ queryKey: ["discover"] })
              void client.invalidateQueries({ queryKey: ["requests", "search"] })
            }}
          />
        )}
      </div>
    </Modal>
  )
}
