import { useFeatures } from "@/lib/groups"
import { ApprovalQueue } from "@/components/household-admin"
import { useQuery, useQueryClient } from "@tanstack/react-query"
import { Link, useRouter, useSearch, useNavigate } from "@tanstack/react-router"
import { Fragment, useEffect, useState, useTransition } from "react"
import { additionsOptions } from "@/lib/watch"
import { SavedRequestCard } from "@/components/catalog"
import { RequestRules } from "@/components/request-rules"
import { Heading, QueryStatus } from "@/components/ui-common"
import {
  type CatalogTitle,
  titleData,
  titleKey,
  requestSteps,
  requestProgress,
  requestList,
  recordName,
} from "@/lib/requests"

declare module "@tanstack/react-router" {
  interface HistoryState {
    fromRequests?: boolean
  }
}

export function RequestsScreen() {
  const features = useFeatures()
  const video = features.movie || features.tv
  const confirmation = video && features.availability && features.confirmation
  const recording = video && features.recording
  const steps = requestSteps(confirmation, recording)
  const navigate = useNavigate({ from: "/requests" })
  const list = useQuery({ ...requestList(), enabled: features.requests })
  const client = useQueryClient()
  const art = new Map<string, string>()
  for (const item of client.getQueryData(additionsOptions("all").queryKey)?.items ?? []) {
    if (!item.posterUrl) continue
    if (item.mediaType === "movie" && item.tmdbId) art.set(`movie:${item.tmdbId}`, item.posterUrl)
    if (item.mediaType === "episode" && item.tvdbId) art.set(`tv:${item.tvdbId}`, item.posterUrl)
  }
  for (const [, titles] of client.getQueriesData<CatalogTitle[]>({ queryKey: ["requests", "search"] })) {
    for (const title of titles ?? []) {
      const poster = titleData(title).posterUrl
      if (poster) art.set(titleKey(title), poster)
    }
  }
  const search = useSearch({ from: "/requests" })
  const { requestId, find } = search
  const supported = { movie: features.movie, tv: features.tv, music: features.artist }
  const media = search.media && supported[search.media] ? search.media : undefined
  const stage =
    (search.stage === "watched" && !recording) || (search.stage === "confirmed" && !confirmation)
      ? undefined
      : search.stage
  const [input, setInput] = useState(find ?? "")
  useEffect(() => setInput(find ?? ""), [find])
  const [filtering, startFilter] = useTransition()
  function update(filters: Partial<typeof search>) {
    startFilter(() =>
      navigate({ search: previous => ({ ...previous, ...filters }), replace: true, resetScroll: false })
    )
  }
  const records = list.data?.filter(record => features.allows("requests", record.connectionId))
  const shown = records?.filter(record => {
    if (find && !recordName(record).toLocaleLowerCase().includes(find.trim().toLocaleLowerCase())) return false
    if (media && media !== (record.kind === "movie" || record.kind === "tv" ? record.kind : "music")) return false
    const progress = requestProgress(record, features)
    const confirmed = progress.stage === 4
    const failed = record.state === "failed"
    if (stage === "active") return !confirmed && !failed && record.arrStatus !== "removed"
    if (stage === "removed") return record.arrStatus === "removed"
    if (stage === "confirmed") return confirmed
    if (stage === "failed") return failed
    if (stage === "watched") return progress.watchStatus === "Watched"
    return true
  })
  const router = useRouter()
  if (!features.requests) return null
  if (features.rules && search.rules)
    return (
      <RequestRules
        onBack={() => {
          if (router.state.location.state.fromRequests) router.history.back()
          else void navigate({ search: { ...search, rules: undefined }, replace: true })
        }}
      />
    )
  return (
    <section className="catalog-workspace">
      <Heading
        title="Requests"
        description={recording ? "Track requests from submission to playback." : "Track requests and their progress."}
      >
        {features.rules && (
          <button
            type="button"
            className="btn"
            onClick={() => void navigate({ search: { ...search, rules: true }, state: { fromRequests: true } })}
          >
            Request rules
          </button>
        )}
      </Heading>
      {features.household && <ApprovalQueue />}
      {(list.isPending || !!records?.length) && (
        <div className="request-toolbar">
          <input
            type="search"
            aria-label="Filter requests by title"
            placeholder="Find a request"
            value={input}
            onChange={e => {
              setInput(e.target.value)
              update({ find: e.target.value || undefined })
            }}
          />
          <select
            aria-label="Filter requests by type"
            value={media ?? ""}
            onChange={e => update({ media: (e.target.value as typeof media) || undefined })}
          >
            <option value="">All media</option>
            {supported.movie && <option value="movie">Movies</option>}
            {supported.tv && <option value="tv">TV</option>}
            {supported.music && <option value="music">Music</option>}
          </select>
          <select
            aria-label="Filter requests by progress"
            value={stage ?? ""}
            onChange={e => update({ stage: (e.target.value as typeof stage) || undefined })}
          >
            <option value="">All stages</option>
            <option value="active">In progress</option>
            {confirmation && <option value="confirmed">Confirmed</option>}
            {recording && <option value="watched">Watched</option>}
            <option value="failed">Failed</option>
            <option value="removed">Removed</option>
          </select>
          <span role="status">
            {list.isPending
              ? "Loading requests…"
              : filtering
                ? "Filtering requests…"
                : `${shown?.length} of ${records?.length} requests`}
          </span>
          <button
            disabled={!find && !media && !stage}
            type="button"
            className="btn ghost"
            onClick={() => {
              setInput("")
              update({ find: undefined, media: undefined, stage: undefined })
            }}
          >
            Clear filters
          </button>
        </div>
      )}
      {video && (
        <details className="progress-legend">
          <summary>How progress works</summary>
          <p className="progress-key">
            {steps.map((step, index) => (
              <Fragment key={step}>
                {index > 0 && (
                  <span className="progress-sep" aria-hidden="true">
                    ›
                  </span>
                )}
                <span>{step}</span>
              </Fragment>
            ))}
          </p>
          <p className="small muted">
            An import means a file arrived.{confirmation && " Confirmation checks the current file on a media server."}
            {recording && " Watched comes from playback history."}
          </p>
        </details>
      )}
      {requestId && (
        <div className="notice status-error" role="alert">
          <span>The linked request did not load.</span>
          <button type="button" className="btn" onClick={() => void router.invalidate()}>
            Try again
          </button>
        </div>
      )}
      <QueryStatus pending={list.isPending} error={list.error} retry={list.refetch} />
      {shown?.length === 0 && !!records?.length && <p className="empty">No requests match these filters.</p>}
      <div className="request-grid">
        {shown?.map(record => (
          <SavedRequestCard
            key={record.id}
            record={record}
            artwork={
              record.kind === "tv" && record.tvdbId > 0
                ? art.get(`tv:${record.tvdbId}`)
                : record.kind === "movie" && record.tmdbId > 0
                  ? art.get(`movie:${record.tmdbId}`)
                  : undefined
            }
          />
        ))}
      </div>
      {records?.length === 0 && !list.error && (
        <div className="catalog-empty requests-empty">
          <h2>No requests yet</h2>
          <p>
            {features.movie && features.tv
              ? "Your movie and TV requests will appear here."
              : "Your requests will appear here."}
          </p>
          <Link className="btn" to="/search">
            {features.movie && features.tv ? "Search for a movie or TV series" : "Search"}
          </Link>
        </div>
      )}
    </section>
  )
}
