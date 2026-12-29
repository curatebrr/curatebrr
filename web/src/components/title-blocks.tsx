import { useFeatures } from "@/lib/groups"
import { EventBatch } from "@/components/event-batch"
import { eventGroups } from "@/lib/event-groups"
import { useQuery } from "@tanstack/react-query"
import { Link } from "@tanstack/react-router"
import { RefreshCw } from "lucide-react"
import { useState, type ReactNode } from "react"
import { AppLogo } from "@/components/app-logo"
import { FileComparison, FileList } from "@/components/mismatches"
import { RequestWatchProgress } from "@/components/request-watch"
import type { TitleRef } from "@/components/title-link"
import { Modal, StateBadge } from "@/components/ui-common"
import { ownerOptions } from "@/lib/auth"
import type { useTitleConnections } from "@/lib/request-title"
import { requestProgress, requestSteps, requestOptions, type RequestRecord } from "@/lib/requests"
import { titleRefresh, type TitleRefresh } from "@/lib/titles"
import { apiRequest, jsonRequest } from "@/lib/ui-api"
import { clockTime, displayTime, shortTime } from "@/lib/ui-format"
import { useAction, useSessionGuard } from "@/lib/ui-hooks"

export function RequestSteps({ record }: { record: RequestRecord }) {
  const progress = requestProgress(record, useFeatures())
  const { stage, confirmation, recording, watchStatus } = progress
  const steps = requestSteps(confirmation, recording)
  const current = watchStatus === "Watched" ? steps.length - 1 : stage
  const status = watchStatus === "Watched" ? "Watched" : progress.status
  return (
    <div className="request-head">
      <span
        className={`badge ${watchStatus === "Watched" || stage === 4 ? "green" : record.state === "failed" ? "red" : "info"}`}
        role="status"
      >
        {status}
      </span>
      {(record.kind === "movie" || record.kind === "tv") && (
        <>
          <div
            className="request-progress-steps"
            role="img"
            aria-label={`${status}, step ${current + 1} of ${steps.length}`}
          >
            {steps.map((name, index) => (
              <i key={name} className={index === current ? "current" : index <= stage ? "done" : ""} />
            ))}
          </div>
          <small>
            Stage {current + 1} of {steps.length}
          </small>
        </>
      )}
    </div>
  )
}

export function RequestFacts({
  record,
  registry,
  children,
}: {
  record: RequestRecord
  registry: ReturnType<typeof useTitleConnections>
  children?: ReactNode
}) {
  const owner = useQuery(ownerOptions)
  const options = useQuery(requestOptions(record.connectionId))
  const connection = registry?.data?.find(item => item.id === record.connectionId)
  const profile = options.data?.qualityProfiles.find(item => item.id === record.qualityProfileId)?.name
  return (
    <dl className="kv">
      <dt>Requested by</dt>
      <dd>
        {owner.data?.username || record.ownerId}
        <span className="small muted">
          <time dateTime={record.createdAt}>{displayTime(record.createdAt)}</time>
        </span>
      </dd>
      <dt>Connection</dt>
      <dd>
        {connection ? (
          <span className="app-label">
            <AppLogo kind={connection.kind} />
            <span>{connection.name}</span>
          </span>
        ) : registry?.data ? (
          "Connection removed"
        ) : registry?.isLoading ? (
          "Loading connection details..."
        ) : (
          "Connection unavailable"
        )}
      </dd>
      <dt>Root folder</dt>
      <dd className="mono">{record.rootFolderPath || "Default root folder"}</dd>
      <dt>Profile</dt>
      <dd>{record.qualityProfileId ? profile || `Profile ${record.qualityProfileId}` : "Default profile"}</dd>
      {children}
    </dl>
  )
}

function Problem({ waiting, children }: { waiting: boolean; children: ReactNode }) {
  return (
    <p className={waiting ? "notice" : "notice status-error"} role={waiting ? "status" : "alert"}>
      {children}
    </p>
  )
}

export function Problems({ record }: { record: RequestRecord }) {
  return (
    <>
      {record.problem && <Problem waiting={record.state === "waiting"}>{record.problem}</Problem>}
      {record.progressProblems
        ?.filter(problem => problem !== record.problem)
        .map(problem => (
          <Problem key={problem} waiting={/^(Awaiting |Waiting for )/.test(problem)}>
            {problem}
          </Problem>
        ))}
    </>
  )
}

function EpisodeEvidence({ record }: { record: RequestRecord }) {
  const features = useFeatures()
  const episodes = record.kind === "tv" ? record.progress.episodes : undefined
  if (!episodes?.length) return null
  return (
    <details className="episode-evidence">
      <summary>
        Sonarr episode files · {episodes.length} {episodes.length === 1 ? "episode" : "episodes"}
      </summary>
      <p className="small muted">
        Last Sonarr read.
        {features.confirmation &&
          features.allows("refreshes", record.connectionId) &&
          " Check each server’s file paths under Refresh and confirmation."}
      </p>
      {episodes.map(episode => (
        <details key={episode.id}>
          <summary>
            <span>
              Season {episode.season} · ID {episode.id}
            </span>
            <span>{episode.file ? episode.file.path.split(/[\\/]/).pop() || "Path unknown" : "No file reported"}</span>
          </summary>
          <p>
            Air date · {Number.isFinite(Date.parse(episode.airDateUtc)) ? displayTime(episode.airDateUtc) : "Unknown"}
          </p>
          {episode.file && <FileList files={[episode.file]} />}
        </details>
      ))}
    </details>
  )
}

export function RequestBlock({
  record,
  registry,
  collection,
  lookupMissing,
}: {
  record: RequestRecord
  registry: ReturnType<typeof useTitleConnections>
  collection?: string
  lookupMissing?: boolean
}) {
  const progress = requestProgress(record, useFeatures())
  const history = record.progressHistory?.filter(event => progress.confirmation || event.status !== "confirmed") ?? [
    { status: "requested" as const, at: record.createdAt },
  ]
  const groups: { status: (typeof history)[number]["status"]; times: string[]; key: string }[] = []
  for (const [position, event] of history.entries()) {
    const last = groups.at(-1)
    if (last?.status === event.status) last.times.push(event.at)
    else groups.push({ status: event.status, times: [event.at], key: `${event.at}:${event.status}:${position}` })
  }
  const downloads = history.filter(event => event.status === "downloading").length
  const imports = history.filter(event => event.status === "imported").length
  const counts = record.progressCounts
  const confirmed = record.mediaServers?.filter(server => server.status === "confirmed").map(server => server.name)
  const watching = progress.watchStatus
  return (
    <section className="detail-section request-record" aria-labelledby="request-heading">
      <div className="request-summary">
        <h2 id="request-heading" tabIndex={-1}>
          Request
        </h2>
        <RequestSteps record={record} />
        {lookupMissing && record.progressStatus === "searching" && (
          <p className="notice neutral">
            Searching is the last recorded request stage. {record.kind === "movie" ? "Radarr" : "Sonarr"} returned no
            matching title on this check. Current search activity is unknown.
          </p>
        )}
        {progress.recording && progress.stage === (progress.confirmation ? 4 : 3) && watching !== "Watched" && (
          <p className="request-next">Next stage · Watched{watching && ` · ${watching}`}</p>
        )}
        {progress.confirmation && confirmed && confirmed.length > 0 && (
          <p className="request-sources">File confirmation · {confirmed.join(" · ")}</p>
        )}
        {progress.stage === 4 && watching === "Watched" && <p className="small muted">{progress.status}</p>}
        {counts && (
          <p className="episode-counts">
            <strong>
              {progress.confirmation ? counts.confirmed : counts.imported} of {counts.total} requested{" "}
              {counts.total === 1 ? "episode" : "episodes"} {progress.confirmation ? "confirmed" : "imported"}
            </strong>
            {counts.aired} aired {progress.confirmation && `· ${counts.imported} imported `}· {counts.downloading}{" "}
            downloading · {counts.unaired} unaired
            {counts.unknown > 0 && ` · ${counts.unknown} unknown`}
            {record.ongoing && " · Ongoing scope"}
          </p>
        )}
        <Problems record={record} />
        <EpisodeEvidence record={record} />
      </div>
      <div className="request-settings">
        <h3>Request details</h3>
        <RequestFacts record={record} registry={registry}>
          {record.kind === "tv" && (
            <>
              <dt>Seasons</dt>
              <dd>
                {record.allSeasons
                  ? `All current and future seasons${record.seasons.includes(0) ? ", including Specials" : ""}`
                  : record.seasons.join(", ")}
              </dd>
            </>
          )}
          {record.kind === "movie" && collection && (
            <>
              <dt>Collection</dt>
              <dd>{collection}</dd>
            </>
          )}
        </RequestFacts>
      </div>
      <div className="request-history">
        <h3>Timeline</h3>
        {(downloads > 1 || imports > 1) && (
          <p className="small muted">
            {record.kind === "tv" ? "Sonarr" : "Radarr"} updates · {downloads} downloading · {imports} imported. A file
            can appear more than once.
          </p>
        )}
        <ol className="timeline catalog-timeline">
          {groups.map((event, index) => (
            <li key={event.key} className={index === groups.length - 1 && !watching ? "current" : ""}>
              <strong>{event.status.charAt(0).toUpperCase() + event.status.slice(1)}</strong>
              {event.times.length > 1 ? (
                <details className="request-events">
                  <summary>
                    {event.times.length} events · {displayTime(event.times[0])}
                  </summary>
                  {Array.from(
                    event.times.reduce(
                      (counts, at) => counts.set(at, (counts.get(at) ?? 0) + 1),
                      new Map<string, number>()
                    ),
                    ([time, updates]) => (
                      <p key={time}>
                        <time dateTime={time}>{new Date(time).toLocaleString()}</time> · {updates}{" "}
                        {updates === 1 ? "update" : "updates"}
                      </p>
                    )
                  )}
                </details>
              ) : (
                <p>
                  <time dateTime={event.times[0]}>{displayTime(event.times[0])}</time>
                </p>
              )}
            </li>
          ))}
          {watching && (
            <li className="current">
              <RequestWatchProgress record={record} />
            </li>
          )}
        </ol>
      </div>
      {progress.confirmation && record.progressStatus !== "confirmed" && (
        <p className="small muted">
          {record.kind === "tv"
            ? "One media server must confirm every requested episode that has aired."
            : "A media server must confirm the current movie file."}
        </p>
      )}
    </section>
  )
}

type RefreshRow = TitleRefresh["rows"][number]

function MismatchDetail({ row, onRefresh }: { row: RefreshRow; onRefresh: () => void }) {
  const features = useFeatures()
  if (!features.mismatches || !row.mismatch) return null
  return (
    <>
      <FileComparison arr={row.arr} server={row.server} expected={row.mismatch.expected} actual={row.mismatch.actual} />
      <p>
        Since {displayTime(row.mismatch.since)}
        {features.discord && (
          <>
            {" "}
            · Discord{" "}
            {row.mismatch.notified === true
              ? "notified"
              : row.mismatch.notified === false
                ? "not notified"
                : "notice unknown"}
          </>
        )}
      </p>
      <div className="actions">
        {features.retries && (
          <button type="button" className="btn" onClick={onRefresh}>
            <RefreshCw className="icon" />
            Refresh now
          </button>
        )}
        <Link className="btn ghost" to="/mismatches">
          Open in Mismatches
        </Link>
      </div>
    </>
  )
}

function RowDetail({ row, onRefresh }: { row: RefreshRow; onRefresh: () => void }) {
  const features = useFeatures()
  if (row.sourceKind === "lidarr" && row.state !== "Held" && row.state !== "Waiting")
    return (
      <>
        {row.sentAt && (
          <p>
            Lidarr triggered a refresh of <b className="mono">{row.folder}</b>, {displayTime(row.sentAt)}.
          </p>
        )}
        {features.albumConfirmation && row.albums && (
          <p>
            Album confirmation: <b>{row.albums.latest}</b> holds every expected track,{" "}
            {displayTime(row.albums.latestAt)}. {row.albums.confirmed} {row.albums.confirmed === 1 ? "album" : "albums"}{" "}
            confirmed.
          </p>
        )}
      </>
    )
  switch (row.state) {
    case "Waiting":
      return (
        <>
          <p>
            The quiet period for <b className="mono">{row.folder}</b> ends at{" "}
            <b>{row.at ? clockTime(row.at) : "Unknown"}</b>.
          </p>
          <MismatchDetail row={row} onRefresh={onRefresh} />
        </>
      )
    case "Held":
      return (
        <>
          <p>
            {row.note} Last activity {displayTime(row.at)}.{" "}
            <Link className="tlink" to="/servers">
              Media servers
            </Link>
          </p>
          <MismatchDetail row={row} onRefresh={onRefresh} />
        </>
      )
    case "Mismatch":
      return <MismatchDetail row={row} onRefresh={onRefresh} />
    case "Confirmed":
      return (
        <>
          <p>
            Current file matches {row.arr}
            {row.retryAt ? " after one retry" : ""}. Confirmed {displayTime(row.finishedAt)}.
          </p>
          {row.receipt.length > 0 && (
            <details className="receipt-files">
              <summary>{row.receipt.length === 1 ? "View file path" : `View ${row.receipt.length} file paths`}</summary>
              <FileList files={row.receipt} />
            </details>
          )}
        </>
      )
  }
  return (
    <p>
      {row.note}
      {row.sentAt && ` Sent ${displayTime(row.sentAt)}.`}
      {row.retryAt && ` Retry sent ${displayTime(row.retryAt)}.`}
    </p>
  )
}

function useTitleRefresh(title: TitleRef) {
  const query = useQuery(titleRefresh(title))
  useSessionGuard(query.error)
  return query
}

export function RefreshBlock({ title }: { title: TitleRef }) {
  const features = useFeatures()
  const confirmation = title.kind === "artist" ? features.albumConfirmation : features.confirmation
  const heading = confirmation ? "Refresh and confirmation" : "Refresh"
  const query = useTitleRefresh(title)
  const action = useAction()
  const [refresh, setRefresh] = useState<RefreshRow>()
  const rows = query.data?.rows ?? []
  if (query.isError)
    return (
      <section className="detail-section" aria-labelledby="refresh-heading">
        <h2 id="refresh-heading">{heading}</h2>
        <div className="notice status-error" role="alert">
          Refresh state did not load.
          <button type="button" className="btn" onClick={() => void query.refetch()}>
            Retry
          </button>
        </div>
      </section>
    )
  if (!rows.length) return null
  const confirmed = rows.filter(row => row.state === "Confirmed").length
  return (
    <section className="detail-section" aria-labelledby="refresh-heading">
      <h2 id="refresh-heading">{heading}</h2>
      {confirmation && confirmed > 0 && (
        <p className="small muted">
          Confirmed on {confirmed} of {rows.length} media {rows.length === 1 ? "server" : "servers"}
        </p>
      )}
      {!refresh && action.feedback}
      {rows.map(row => (
        <article className="refresh-row" key={row.id}>
          <div className="refresh-top">
            <strong className="app-label">
              <AppLogo kind={row.serverKind} />
              <span>{[row.server, row.library].filter(Boolean).join(" · ")}</span>
            </strong>
            <span className="refresh-states">
              <StateBadge state={row.state} />
              {features.mismatches && row.mismatch && row.state !== "Mismatch" && <StateBadge state="Mismatch" />}
            </span>
          </div>
          <RowDetail row={row} onRefresh={() => setRefresh(row)} />
        </article>
      ))}
      {features.albumConfirmation && rows.some(row => row.sourceKind === "lidarr") && (
        <p className="small muted">
          Lidarr triggers refreshes only. Passes, retries and mismatches do not cover music yet.
        </p>
      )}
      {features.retries && refresh?.mismatch && (
        <Modal
          title={`Refresh on ${refresh.server}?`}
          onClose={() => setRefresh(undefined)}
          busy={action.pending}
          footer={
            <>
              <button type="button" className="btn" disabled={action.pending} onClick={() => setRefresh(undefined)}>
                Cancel
              </button>
              <button
                type="button"
                className="btn primary"
                disabled={action.pending}
                onClick={() =>
                  void action.run(
                    () =>
                      apiRequest(
                        `/api/mismatches/${encodeURIComponent(refresh.mismatch?.id ?? "")}/refresh`,
                        jsonRequest("POST")
                      ),
                    "Targeted refresh requested. Confirmation waits for normal hourly passes.",
                    () => setRefresh(undefined)
                  )
                }
              >
                {action.pending ? "Sending..." : "Refresh now"}
              </button>
            </>
          }
        >
          <p className="small muted">Retry this mismatch on {refresh.server}. Hourly checks verify the result.</p>
          {action.feedback}
        </Modal>
      )}
    </section>
  )
}

export function EventLogBlock({ title }: { title: TitleRef }) {
  const query = useTitleRefresh(title)
  const events = query.data?.events ?? []
  if (!events.length) return null
  return (
    <section className="detail-section" aria-labelledby="events-heading">
      <div className="section-heading">
        <h2 id="events-heading">Event log</h2>
        <span className="small muted">Newest first</span>
      </div>
      <ol className="event-list">
        {eventGroups(events).map(event => (
          <li key={`${event.id}:${event.occurredAt}`}>
            <time dateTime={event.occurredAt}>{shortTime(event.occurredAt)}</time>
            <span className="event-detail">
              {event.detail}
              <span>{event.server}</span>
            </span>
            {event.events.length > 1 ? <EventBatch events={event.events} /> : <StateBadge state={event.state} />}
          </li>
        ))}
      </ol>
      <Link className="tlink event-more" to="/activity">
        All events in Activity
      </Link>
    </section>
  )
}
