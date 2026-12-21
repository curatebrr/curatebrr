import { useFeatures } from "@/lib/groups"
import { AppLogo } from "@/components/app-logo"
import { useState } from "react"
import { useNow } from "@/lib/watch"
import { displayTime, relativeTime } from "@/lib/ui-format"
import { useAction, useSessionGuard } from "@/lib/ui-hooks"
import { useQuery } from "@tanstack/react-query"
import { Link } from "@tanstack/react-router"
import { Library, RefreshCw } from "lucide-react"
import { Badge, Heading, QueryStatus } from "@/components/ui-common"
import {
  apiRequest,
  jsonRequest,
  libraryOptions,
  serverOptions,
  type LibraryCounts,
  type MediaServer,
} from "@/lib/ui-api"

function ServerCard({ server }: { server: MediaServer }) {
  const f = useFeatures()
  const refresh = f.allows("refreshes", server.id)
  const fileRefresh = server.kind === "jellyfin" || server.kind === "emby"
  const action = useAction()
  const anchorTone = server.anchor.state === "Present" ? "green" : server.anchor.state === "Missing" ? "amber" : "gray"
  const capability = (value: boolean | null) => (value === true ? "green" : value === false ? "red" : "gray")
  return (
    <section className="card servercard">
      <div className="cardhead">
        <div className="servericon">
          <div>
            <h2 className="app-label">
              <AppLogo kind={server.kind} />
              <span>{server.name}</span>
            </h2>
            <p className="subtitle">
              {server.libraries.map(library => library || "Unnamed library").join(", ") || "No libraries selected"}
            </p>
          </div>
        </div>
        <Badge tone={server.healthy ? "green" : "red"}>{server.healthy ? "Healthy" : "Unavailable"}</Badge>
      </div>
      <div className="cardbody">
        <dl className="kv">
          <dt>Endpoint</dt>
          <dd className="mono">{server.url}</dd>
          {f.anchor && (
            <>
              <dt>Storage anchor</dt>
              <dd>
                <Badge tone={anchorTone}>{server.anchor.state}</Badge>
              </dd>
              {server.anchor.path && (
                <>
                  <dt>Anchor path</dt>
                  <dd className="mono">{server.anchor.path}</dd>
                </>
              )}
            </>
          )}
          {refresh && (
            <>
              <dt>Held refreshes</dt>
              <dd>
                {server.heldCount} {server.heldCount === 1 ? "folder" : "folders"} · {server.readyCount} ready to send
                {!server.healthy && " · Waiting for recovery"}
              </dd>
            </>
          )}
          {refresh && f.confirmation && (
            <>
              <dt>Last pass</dt>
              <dd>
                {displayTime(server.lastPass)}
                {server.confirmedCount !== null && ` · ${server.confirmedCount} confirmed`}
              </dd>
              <dt>Next pass</dt>
              <dd>{displayTime(server.nextPass)}</dd>
            </>
          )}
          <dt>{server.kind === "silo" ? "Silo build" : "Reachability"}</dt>
          <dd>
            {server.kind === "silo"
              ? server.build || "Not observed"
              : `${server.consecutiveFailures} consecutive failures`}
          </dd>
        </dl>
        {refresh &&
          (fileRefresh ? (
            <p className="capabilities small muted">
              Only verified files in selected libraries receive updates. The server may process nearby files.
            </p>
          ) : (
            <div className="capabilities">
              <p className="label">Probed capabilities</p>
              <div className="actions">
                <Badge tone={capability(server.capabilities.folderRefresh)}>
                  Folder refresh{server.capabilities.folderRefresh === null && " · Unproven"}
                </Badge>
                {f.confirmation ||
                  (f.comparison && (
                    <Badge tone={capability(server.capabilities.filePathSize)}>
                      Check file path and size{server.capabilities.filePathSize === null && " · Unproven"}
                    </Badge>
                  ))}
              </div>
              <p className="small muted">
                <span className="label">Last observed:</span> {displayTime(server.capabilities.observedAt)}
              </p>
              <p className="small muted">
                The build number is for reference only. Unproven means the server has not demonstrated support yet.
              </p>
            </div>
          ))}
      </div>
      <div className="actions">
        {refresh && server.heldCount > 0 && (
          <button
            type="button"
            className="btn"
            disabled={!server.healthy || server.readyCount === 0 || action.pending}
            onClick={() =>
              void action.run(
                () => apiRequest(`/api/servers/${encodeURIComponent(server.id)}/send-held`, jsonRequest("POST")),
                "Held work processed. New activity still waits for its folder's quiet period."
              )
            }
          >
            <RefreshCw className="icon" />
            {action.pending ? "Sending..." : "Send held refreshes now"}
          </button>
        )}
        <Link className="btn" to="/connections" search={{ edit: server.id }}>
          Connection
        </Link>
      </div>
      {refresh && server.heldCount > 0 && server.healthy && server.readyCount === 0 && (
        <p className="small muted" style={{ padding: "0 20px 17px" }}>
          {server.heldCount} held {server.heldCount === 1 ? "folder is" : "folders are"} not ready to send yet. Each
          waits for its folder's quiet period and any refresh still pending.
        </p>
      )}
      {refresh && !server.healthy && (
        <p className="small muted" style={{ padding: "0 20px 17px" }}>
          Sending is disabled while this server is unavailable.
        </p>
      )}
      {action.feedback}
    </section>
  )
}

function libraryItems(counts: LibraryCounts) {
  const format = (value: number | null | undefined) => value?.toLocaleString() ?? "Unknown"
  const movies = counts.movie === undefined ? "" : `${format(counts.movie)} ${counts.movie === 1 ? "movie" : "movies"}`
  if (counts.series !== undefined) {
    const tv = [counts.series, counts.season, counts.episode].map(format).join(" · ")
    return movies ? (
      <>
        {movies}
        <br />
        {tv}
      </>
    ) : (
      tv
    )
  }
  if (counts.artist !== undefined) return [counts.artist, counts.album, counts.track].map(format).join(" · ")
  return movies || "Unknown"
}

function LibrariesCard({ server }: { server: MediaServer }) {
  const query = useQuery(libraryOptions(server))
  useSessionGuard(query.error)
  const now = useNow(60_000)
  const [attempts, setAttempts] = useState(0)
  const rows = query.data?.items
  const title = `${server.name} · Libraries`
  return (
    <section className="card libraries" aria-label={title}>
      <div className="cardhead">
        <h2>{title}</h2>
        {query.data && query.data.items.length > 0 && (
          <time className="small muted" dateTime={query.data.countedAt} title={displayTime(query.data.countedAt)}>
            Counted {relativeTime(query.data.countedAt, now)}
          </time>
        )}
      </div>
      {(query.isPending || query.isError) && (
        <div className="count-retry">
          <span role="status">
            {query.isFetching
              ? "Counting libraries…"
              : attempts
                ? `Library counts still unavailable after ${attempts} ${attempts === 1 ? "retry" : "retries"}.`
                : "Library counts unavailable."}
          </span>
          {(query.isError || attempts > 0) && (
            <button
              type="button"
              className="btn"
              disabled={query.isFetching}
              onClick={() => {
                setAttempts(n => n + 1)
                void query.refetch()
              }}
            >
              <RefreshCw className="icon" /> {query.isFetching ? "Retrying…" : "Retry"}
            </button>
          )}
        </div>
      )}
      {rows?.length === 0 && <p className="cardbody muted">No libraries selected.</p>}
      {rows && rows.length > 0 && (
        <table aria-label={title}>
          <thead>
            <tr>
              <th scope="col">Library</th>
              <th scope="col">Items</th>
            </tr>
          </thead>
          <tbody>
            {rows.map(row => (
              <tr key={row.id}>
                <th scope="row">{row.name || "Unnamed library"}</th>
                <td>{libraryItems(row.counts)}</td>
              </tr>
            ))}
          </tbody>
        </table>
      )}
      {rows?.some(row => row.counts.series !== undefined) && (
        <p className="small muted">
          <strong>TV</strong> Shows · Seasons · Episodes
        </p>
      )}
      {rows?.some(row => row.counts.artist !== undefined) && (
        <p className="small muted">
          <strong>Music</strong> Artists · Albums · Tracks
        </p>
      )}
    </section>
  )
}

export function ServersScreen() {
  const f = useFeatures()
  const query = useQuery(serverOptions)
  return (
    <>
      <Heading
        title="Media servers"
        description={
          f.confirmation
            ? "Availability, shared storage, libraries and confirmation passes."
            : "Availability and libraries."
        }
      />
      <QueryStatus pending={query.isPending} error={query.error} retry={query.refetch} />
      {query.data && (
        <>
          <div className="two">
            {query.data.items.map(server => (
              <div className="server-pair" key={server.id}>
                <ServerCard server={server} />
                {(server.kind === "silo" || server.kind === "plex") && <LibrariesCard server={server} />}
              </div>
            ))}
          </div>
          {query.data.items.length === 0 && <p className="empty card">No media servers connected.</p>}
        </>
      )}
      {f.refreshes && !query.isPending && (
        <div className="notice neutral" style={{ marginTop: 20 }}>
          <Library className="icon" />
          <span>
            {f.anchor && "If configured, the storage anchor must be present for refreshes to run."} Held work survives
            restarts and resumes per server after recovery and the folder's quiet period.
          </span>
        </div>
      )}
    </>
  )
}
