import { useFeatures } from "@/lib/groups"
import { Poster } from "@/components/poster"
import { ConfirmDestination, RequestDestination } from "@/components/request-destination"
import { RequestWatchProgress } from "@/components/request-watch"
import { CollectionParts, CollectionResults } from "@/components/collection-request"
import { Settings } from "@/components/request-defaults"
import { AppLogo } from "@/components/app-logo"
import { useId, useRef, useState } from "react"
import { Link } from "@tanstack/react-router"
import { keepPreviousData, useQuery, useQueryClient } from "@tanstack/react-query"
import { QueryStatus } from "@/components/ui-common"
import { TitleLink, type TitleRef } from "@/components/title-link"
import { connectionOptions, type Connection } from "@/lib/connections"
import { albumArt, artistArt } from "@/lib/music"
import {
  collectionOptions,
  submitCollectionRequest,
  type CollectionRef,
  type ConfirmedDestination,
  type RequestPreview,
  type CollectionResult,
  requestPreview,
  sameTags,
  withoutTags,
  requestTags,
  type RequestSettings,
  resolvedRequestDefaults,
  seriesTypes,
  type SeriesType,
  type SeasonScope,
  submitRequest,
  requestProgress,
  requestSteps,
  recordTitle,
  recordTitleRef,
  recordName,
  recordArr,
  serviceStatus,
  titleData,
  titleStatus,
  requestRecord,
  type CatalogTitle,
  type RequestRecord,
} from "@/lib/requests"
import { APIRequestError } from "@/lib/ui-api"
import { useSessionGuard } from "@/lib/ui-hooks"

export function Progress({
  stage,
  status,
  trackWatch = false,
  confirmation = true,
  watchStatus,
}: {
  stage: number
  status: string
  trackWatch?: boolean
  confirmation?: boolean
  watchStatus?: string
}) {
  const steps = requestSteps(confirmation, trackWatch)
  const current = watchStatus === "Watched" ? steps.length - 1 : stage
  return (
    <div className="card-progress">
      <span className={`badge ${stage === 4 ? "green" : "info"}`}>{status}</span>
      <div
        className="request-progress-steps"
        role="img"
        aria-label={`${status}${watchStatus ? `, ${watchStatus}` : ""}, step ${current + 1} of ${steps.length}`}
      >
        {steps.map((name, index) => (
          <i key={name} className={index === current ? "current" : index <= stage ? "done" : ""} />
        ))}
      </div>
      <small>
        Stage {current + 1} of {steps.length}
      </small>
    </div>
  )
}
export type TitleTarget = { kind: CatalogTitle["kind"]; id: number; connectionId?: string }
export function CatalogCard({
  title,
  connectionId,
  requests,
}: {
  title: CatalogTitle
  connectionId?: string
  requests?: RequestRecord[]
}) {
  const features = useFeatures()
  const client = useQueryClient()
  const identity = title.kind === "movie" ? title.movie.tmdbId : title.series.tvdbId
  const previous = client.getQueryState(
    titleStatus(connectionId ?? "", title.kind, identity, titleData(title).titleSlug).queryKey
  )
  const matches = requests?.filter(
    r =>
      r.connectionId === connectionId &&
      (title.kind === "movie"
        ? r.kind === "movie" && title.movie.tmdbId > 0 && r.tmdbId === title.movie.tmdbId
        : r.kind === "tv" && title.series.tvdbId > 0 && r.tvdbId === title.series.tvdbId)
  )
  const observed =
    previous?.status === "success" && !previous.isInvalidated
      ? previous.data?.mediaServers
      : matches?.flatMap(record => record.mediaServers ?? [])
  const libraries = [
    ...new Set(
      observed
        ?.filter(
          server =>
            features.allows("requests", server.connectionId) &&
            (server.inLibrary || server.status === "present" || server.status === "matched")
        )
        .map(server => server.name)
    ),
  ]
  const data = titleData(title)
  const ref: TitleRef =
    title.kind === "movie"
      ? { kind: "movie", tmdbId: title.movie.tmdbId }
      : { kind: "series", tvdbId: title.series.tvdbId }
  const kind = title.kind === "movie" ? "movie" : "TV"
  return (
    <article className="catalog-card">
      <TitleLink className="card-open" title={ref} connectionId={connectionId} label={`View ${kind}: ${data.title}`}>
        <Poster data={data}>
          <div className="card-tags">
            <span className="badge">{kind === "movie" ? "Movie" : kind}</span>
            {!!data.year && <span className="badge">{data.year}</span>}
          </div>
        </Poster>
        <h3>{data.title}</h3>
        <p className="media-evidence">
          {title.kind === "movie"
            ? title.movie.hasFile
              ? "File in Radarr"
              : title.movie.id > 0
                ? "In Radarr"
                : "Radarr · No file reported"
            : title.series.id > 0
              ? "In Sonarr"
              : "Sonarr lookup"}
        </p>
        {matches?.map(record => (
          <p key={record.id} className="media-evidence">
            Request · {requestProgress(record, features).status}
          </p>
        ))}
        {features.availability && (
          <p className="library-check">
            {libraries.length ? `Previous library match · ${libraries.join(" · ")}` : "Open title to check libraries ›"}
          </p>
        )}
      </TitleLink>
    </article>
  )
}
const kinds = { movie: "Movie", tv: "TV", artist: "Artist", release: "Release" }
export function SavedRequestCard({ record, artwork }: { record: RequestRecord; artwork?: string | null }) {
  const features = useFeatures()
  const progress = requestProgress(record, features)
  const title = recordTitle(record)
  const data = title && titleData(title)
  const name = recordName(record)
  const musicUrl =
    record.kind === "artist"
      ? artistArt(record.artistMbid, record.artist?.artistName || record.title)
      : record.kind === "release"
        ? albumArt(record.releaseGroupId, record.title, record.artistMbid, record.artist?.artistName)
        : undefined
  const statusId = useId()
  return (
    <article className="catalog-card saved-request">
      <TitleLink
        className="card-open"
        label={`View request: ${name}`}
        describedBy={statusId}
        title={recordTitleRef(record)}
        connectionId={record.connectionId}
        requestId={record.id}
      >
        <Poster
          musicUrl={musicUrl}
          data={{ title: name, posterUrl: record.posterUrl || data?.posterUrl || artwork || undefined }}
        />
        <div>
          <p className="small muted">
            {kinds[record.kind]}
            {data?.year ? ` · ${data.year}` : ""}
          </p>
          <h3>{name}</h3>
          <div id={statusId}>
            {record.kind === "movie" || record.kind === "tv" ? (
              <Progress
                stage={progress.stage}
                status={progress.status}
                confirmation={progress.confirmation}
                trackWatch={progress.recording}
                watchStatus={progress.watchStatus}
              />
            ) : (
              <span className="badge info">{progress.status}</span>
            )}
            {record.kind === "tv" && (
              <p className="media-evidence">
                Sonarr · {record.progress.current} of {record.progress.total}{" "}
                {record.progress.total === 1 ? "episode has a file" : "episodes have files"}
              </p>
            )}
            {progress.watchStatus && <RequestWatchProgress record={record} />}
          </div>
        </div>
      </TitleLink>
      <RequestServices record={record} compact />
    </article>
  )
}
export function RequestServices({
  record,
  compact = false,
  arrReason,
}: {
  record: Pick<RequestRecord, "kind" | "arrStatus" | "arrUrl" | "mediaServers"> & {
    movie?: { hasFile: boolean } | null
  }
  compact?: boolean
  arrReason?: string
}) {
  const features = useFeatures()
  const services = [
    ...(record.arrStatus || record.arrUrl || arrReason
      ? [
          {
            id: "arr",
            kind: record.kind === "movie" ? "radarr" : record.kind === "tv" ? "sonarr" : "lidarr",
            name: recordArr(record),
            status:
              record.arrStatus ||
              (arrReason ? "unknown" : record.kind === "movie" && record.movie?.hasFile ? "imported" : "managed"),
            url: record.arrUrl,
            reason: arrReason,
          },
        ]
      : []),
    ...(record.mediaServers || [])
      .filter(server => features.availability && features.allows("requests", server.connectionId))
      .map(server => ({
        id: `${server.connectionId}:${server.libraryId || ""}`,
        name: server.name,
        kind: server.kind,
        status: server.status,
        url: server.nativeUrl,
        reason:
          server.reason === "No identity-associated library observation" ? "No library match recorded" : server.reason,
      })),
  ]
  if (!services.length) return null
  const rows = services.map(service => (
    <div className="service-row" key={service.id}>
      <strong className="app-label">
        <AppLogo kind={service.kind} />
        <span>{service.name}</span>
      </strong>
      {service.status && (
        <span>
          {service.status === "present" || service.status === "matched" ? "In library" : serviceStatus(service.status)}
          {service.status === "matched" && <small className="file-match">Current file match</small>}
          {service.reason && <p className="small muted">{service.reason}</p>}
        </span>
      )}
      {service.url && (
        <a href={service.url} target="_blank" rel="noreferrer" aria-label={`Open ${service.name}`}>
          Open ↗
        </a>
      )}
    </div>
  ))
  return compact ? (
    <details className="card-services">
      <summary>Sources and links · {services.length}</summary>
      {rows}
    </details>
  ) : (
    <section className="detail-section">
      <h2>Current status</h2>
      {rows}
    </section>
  )
}
function Toggle({ label, checked, onChange }: { label: string; checked: boolean; onChange: () => void }) {
  return (
    <button type="button" role="switch" className="toggle" aria-label={label} aria-checked={checked} onClick={onChange}>
      <span />
    </button>
  )
}
export function TitleRequest({
  title,
  connection: source,
  arrs = [source],
  records = [],
  onSubmitted,
  onPendingChange,
  onOpenSaved,
  onConnectionChange,
}: {
  title: CatalogTitle
  connection: Connection
  arrs?: Connection[]
  records?: RequestRecord[]
  onSubmitted: (record: RequestRecord) => void
  onPendingChange?: (pending: boolean) => void
  onOpenSaved?: () => void
  onConnectionChange?: (connectionId: string) => void
}) {
  const features = useFeatures()
  const dialog = useId()
  const client = useQueryClient()
  const [requestedCollection, setCollection] = useState<{ ref: CollectionRef; movie: RequestPreview }>()
  const collectionMode = features.tmdb && !!requestedCollection
  const [collectionEdit, setCollectionEdit] = useState(0)
  const previewKey = collectionMode ? `${dialog}/collection/${collectionEdit}` : dialog
  const [collectionResult, setCollectionResult] = useState<CollectionResult>()
  const initialType = title.kind === "tv" ? title.series.seriesType : "standard"
  const [seriesType, setSeriesType] = useState<SeriesType>(seriesTypes.find(type => type === initialType) || "standard")
  const [settings, setSettings] = useState<RequestSettings>({})
  const [refresh, setRefresh] = useState(0)
  const [confirmed, setConfirmed] = useState<ConfirmedDestination | null>({ connectionId: source.id })
  const input = {
    connectionId: source.id,
    ...settings,
    ...(title.kind === "movie"
      ? { tmdbId: title.movie.tmdbId, collectionId: collectionMode ? requestedCollection.ref.tmdbId : undefined }
      : { tvdbId: title.series.tvdbId, seriesType }),
  }
  const preview = useQuery({ ...requestPreview(input, previewKey, refresh), placeholderData: keepPreviousData })
  const route = preview.data ?? requestedCollection?.movie
  const connection = arrs.find(item => item.id === route?.connectionId)
  const collection = features.tmdb && (requestedCollection?.ref ?? route?.collection)
  const artwork = collectionOptions(connection?.id ?? "", requestedCollection?.ref.tmdbId ?? 0)
  const parts = useQuery({
    ...artwork,
    queryKey: [...artwork.queryKey, previewKey, refresh],
    enabled: collectionMode && !!connection && preview.isSuccess && !preview.isPlaceholderData,
    staleTime: Infinity,
  })
  const artworkData = parts.data && !("status" in parts.data) ? parts.data : undefined
  const routes = new Map(route?.parts?.map(part => [part.tmdbId, part]))
  const collectionData = artworkData && {
    ...artworkData,
    parts: artworkData.parts.map(part => {
      const member = routes.get(part.tmdbId)
      return {
        ...part,
        managed: refresh && member ? member.managed : member?.managed || part.managed,
      }
    }),
  }
  const missing = collectionData?.parts.filter(part => !part.managed).length ?? 0
  const options = route?.options
  const defaults = options && resolvedRequestDefaults(options, "seriesType" in input ? input.seriesType : undefined)
  const qualityProfileId = route?.qualityProfileId ?? 0
  const rootFolderPath = route?.rootFolderPath ?? ""
  const destination = {
    connectionId: route?.connectionId ?? "",
    arrGeneration: route?.arrGeneration,
    tags: route?.tags,
    qualityProfileId,
    rootFolderPath,
  }
  const attachOnly = route?.managed && !collectionMode
  const existingMovie = attachOnly && source.id === connection?.id && title.kind === "movie" && title.movie.hasFile
  const movieAction = existingMovie ? "Save request for existing movie" : "Request movie"
  const changed =
    confirmed?.connectionId !== destination.connectionId ||
    !sameTags(confirmed.tags, destination.tags) ||
    (confirmed.arrGeneration !== undefined && confirmed.arrGeneration !== destination.arrGeneration) ||
    (!attachOnly &&
      ((confirmed.qualityProfileId ?? defaults?.qualityProfileId) !== qualityProfileId ||
        (confirmed.rootFolderPath ?? defaults?.rootFolderPath) !== rootFolderPath))
  const saved = records.find(record => record.connectionId === connection?.id)
  const [scope, setScope] = useState<SeasonScope>({ all: false, seasons: [] })
  const [submittedRecord, setRecord] = useState<RequestRecord>()
  const submitted = submittedRecord?.connectionId === connection?.id ? submittedRecord : undefined
  const detail = useQuery(requestRecord(saved?.id || submitted?.id || ""))
  const record = detail.data || saved || submitted
  const [pending, setPending] = useState(false)
  const [error, setError] = useState<unknown>()
  const busy = useRef(false)
  useSessionGuard(error || detail.error)
  const collectionAction = collectionResult
    ? "Retry collection"
    : missing > 0
      ? `Request ${missing} movie${missing === 1 ? "" : "s"} and monitor collection`
      : "Monitor collection"
  const collectionComplete =
    !!collectionResult &&
    !collectionResult.collection.tagFailures?.length &&
    collectionResult.collection.monitoring !== "failed" &&
    collectionResult.requests.every(record => record.state !== "failed")
  const settingsReady =
    (attachOnly || (!!options && !!qualityProfileId && !!rootFolderPath)) &&
    (title.kind === "movie" || scope.all || scope.seasons.length > 0)
  const collectionReady = !!collectionData && !parts.isPending && !parts.error
  const taggingSavedMovie = attachOnly && route.tags?.length && !submitted
  const complete = collectionMode
    ? collectionComplete
    : title.kind === "movie" && record?.state === "accepted" && !taggingSavedMovie
  const ready =
    !!connection &&
    !!route?.routeToken &&
    !route.problem &&
    preview.isSuccess &&
    !preview.isPlaceholderData &&
    !preview.isFetching
  const allowed = ready && !changed && settingsReady && !complete && (!collectionMode || collectionReady)
  function edit(next?: Pick<RequestSettings, "qualityProfileId" | "rootFolderPath">) {
    setError(undefined)
    if (collectionMode) setCollectionEdit(value => value + 1)
    setConfirmed(changed ? null : { ...destination, ...next })
    if (next) setSettings({ ...settings, ...next })
  }
  function retryPreview() {
    edit()
    if (!collectionMode) void preview.refetch()
  }
  async function submit() {
    if (busy.current || !allowed || !route) return
    busy.current = true
    setPending(true)
    onPendingChange?.(true)
    setError(undefined)
    try {
      if (collectionMode && title.kind === "movie") {
        const result = await submitCollectionRequest(title.movie.tmdbId, source.id, requestedCollection.ref.tmdbId, {
          ...settings,
          routeToken: route.routeToken,
        })
        setCollectionResult(result)
        for (const record of result.requests) onSubmitted(record)
        if (
          result.collection.tagFailures?.length ||
          result.collection.monitoring === "failed" ||
          result.requests.some(record => record.state === "failed")
        ) {
          setRefresh(value => value + 1)
        } else {
          void parts.refetch()
        }
        return
      }
      const result = await submitRequest(input, route.routeToken, title.kind === "tv" ? scope : undefined)
      setRecord(result)
      if (result.kind === "tv" && result.state === "accepted" && !route.managed) setRefresh(value => value + 1)
      onSubmitted(result)
    } catch (cause) {
      if (cause instanceof APIRequestError && cause.status === 409) {
        setConfirmed(null)
        if (settings.tagConnectionId)
          void client.invalidateQueries({ queryKey: requestTags(settings.tagConnectionId).queryKey })
        setRefresh(value => value + 1)
        void client.invalidateQueries({ queryKey: connectionOptions.queryKey })
      } else setError(cause)
    } finally {
      busy.current = false
      setPending(false)
      onPendingChange?.(false)
    }
  }
  return (
    <>
      {collectionMode && preview.error instanceof APIRequestError ? (
        <div className="notice status-error" role="alert">
          <span>{preview.error.message}. Choose this movie or try again later.</span>
          <button type="button" className="btn" onClick={retryPreview}>
            Try again
          </button>
        </div>
      ) : (
        <QueryStatus pending={preview.isPending} error={preview.error} retry={preview.refetch} />
      )}
      {preview.data && (
        <div aria-live="polite">
          <p className="app-label">
            <AppLogo kind={source.kind} />
            <strong>{connection?.name ?? "Destination unavailable"}</strong>
          </p>
          {(features.rules || settings.overrideConnectionId) && <p className="small">{preview.data.reason}</p>}
          {features.tmdb && (
            <p className="small muted">Original language · {preview.data.originalLanguage || "Unknown"}</p>
          )}
        </div>
      )}
      {(route?.problem || (features.tmdb && route?.detailsProblem)) && (
        <div className={route.problem ? "notice status-error" : "notice"} role={route.problem ? "alert" : "status"}>
          {route.problem || route.detailsProblem}
          <button type="button" className="btn" disabled={preview.isFetching} onClick={retryPreview}>
            Try again
          </button>
        </div>
      )}
      <RequestDestination
        source={source}
        arrs={arrs}
        route={route}
        settings={settings}
        disabled={pending || preview.isFetching}
        onChange={next => {
          edit()
          if (next.overrideConnectionId !== settings.overrideConnectionId)
            onConnectionChange?.(next.overrideConnectionId || source.id)
          setSettings(next)
          setRecord(undefined)
          setCollectionResult(undefined)
        }}
      />
      {collection && title.kind === "movie" && (
        <fieldset className="collection-choice" disabled={pending}>
          <legend>What to request</legend>
          <label>
            <input
              type="radio"
              name="movie-scope"
              checked={!collectionMode}
              onChange={() => {
                edit()
                setCollection(undefined)
              }}
            />
            This movie
          </label>
          <label>
            <input
              type="radio"
              name="movie-scope"
              checked={collectionMode}
              onChange={() => {
                edit()
                if (route) setCollection({ ref: collection, movie: route })
              }}
            />
            {collection.name}
            {collectionData
              ? ` · ${collectionData.parts.length} movie${collectionData.parts.length === 1 ? "" : "s"}`
              : ""}
          </label>
        </fieldset>
      )}
      {collectionMode && (
        <>
          <QueryStatus pending={parts.isFetching} error={parts.error} retry={parts.refetch} />
          {parts.data && "status" in parts.data && (
            <p className="notice neutral" role="status">
              {parts.data.reason}. Choose this movie or try again later.
            </p>
          )}
          {collectionData && connection && (
            <CollectionParts collection={collectionData} connection={connection.name} arrs={arrs} routes={routes} />
          )}
        </>
      )}
      <fieldset
        className={`connection-fields${collectionMode ? " collection-settings" : ""}`}
        disabled={pending || complete || preview.isFetching || !!preview.error}
      >
        {title.kind === "tv" && (
          <section className="detail-section season-picker">
            <h3>Seasons</h3>
            <table className="season-table">
              <thead>
                <tr>
                  <th scope="col">
                    <Toggle
                      label="All seasons"
                      checked={scope.all}
                      onChange={() =>
                        setScope(current =>
                          current.all
                            ? { all: false, seasons: [] }
                            : { all: true, specials: current.seasons.includes(0) }
                        )
                      }
                    />
                  </th>
                  <th scope="col">Season</th>
                  <th scope="col">Episodes</th>
                  <th scope="col">Status</th>
                </tr>
              </thead>
              <tbody>
                {title.series.seasons.map(season => {
                  const number = season.seasonNumber
                  const name = number ? `Season ${number}` : "Specials"
                  const files = season.statistics?.episodeFileCount
                  const episodes = season.statistics?.episodeCount
                  // Sonarr's episodeCount covers monitored episodes plus ones with files, so only a
                  // monitored season's count is the whole season.
                  const status =
                    source.id !== connection?.id
                      ? { label: "Unknown", tone: "gray" }
                      : season.monitored &&
                          episodes !== undefined &&
                          files !== undefined &&
                          episodes > 0 &&
                          files >= episodes
                        ? { label: "Available", tone: "green" }
                        : files
                          ? { label: "Partial", tone: "info" }
                          : season.monitored
                            ? { label: "Monitored", tone: "info" }
                            : { label: "Not requested", tone: "gray" }
                  return (
                    <tr key={number}>
                      <td>
                        <Toggle
                          label={name}
                          checked={scope.all ? number > 0 || scope.specials : scope.seasons.includes(number)}
                          onChange={() =>
                            setScope(current => {
                              if (current.all && number === 0) return { all: true, specials: !current.specials }
                              const selected = current.all
                                ? title.series.seasons
                                    .filter(item => item.seasonNumber > 0 || current.specials)
                                    .map(item => item.seasonNumber)
                                : current.seasons
                              return {
                                all: false,
                                seasons: selected.includes(number)
                                  ? selected.filter(item => item !== number)
                                  : [...selected, number],
                              }
                            })
                          }
                        />
                      </td>
                      <td>{name}</td>
                      <td>
                        {episodes === undefined ? (
                          <span className="muted" title="Availability unknown">
                            Unknown
                          </span>
                        ) : files === undefined ? (
                          episodes
                        ) : (
                          `${files} / ${episodes}`
                        )}
                      </td>
                      <td>
                        <span className={`badge ${status.tone}`}>{status.label}</span>
                      </td>
                    </tr>
                  )
                })}
              </tbody>
            </table>
            <p className="small muted">
              {scope.all
                ? scope.specials
                  ? "All current and future seasons are monitored, including Specials. Only missing episodes are searched."
                  : "All current and future seasons except Specials are monitored. Only missing episodes are searched."
                : "Choose seasons. Only missing episodes are searched."}
            </p>
            <p className="small muted">Existing files and unrelated monitoring are kept.</p>
            {record?.kind === "tv" && (
              <p className="small">
                {record.progress.current} of {record.progress.total} requested episodes have files in Sonarr.
              </p>
            )}
          </section>
        )}
        {route && (
          <section className="detail-section request-settings">
            <div className="section-heading">
              <h3>Request settings</h3>
              {connection && (
                <Link className="btn ghost" to="/connections" search={{ edit: connection.id }}>
                  Change defaults
                </Link>
              )}
            </div>
            {title.kind === "tv" && !route.managed && (
              <label className="field">
                Series type
                <select
                  aria-label="Series type"
                  value={seriesType}
                  onChange={event => {
                    const type = seriesTypes.find(type => type === event.target.value)
                    if (type) {
                      edit()
                      setSettings(withoutTags(settings))
                      setSeriesType(type)
                    }
                  }}
                >
                  <option value="standard">Standard</option>
                  <option value="daily">Daily</option>
                  <option value="anime">Anime</option>
                </select>
              </label>
            )}
            {attachOnly && (
              <p className="small muted">
                {existingMovie &&
                  !complete &&
                  "Radarr already reports a file. Save the request to track this movie without adding it again. "}
                <span>This title keeps its existing profile and folder.</span>
              </p>
            )}
            {options && !attachOnly && (
              <>
                <Settings
                  options={{ ...options, defaults: defaults ?? options.defaults }}
                  profile={qualityProfileId ? String(qualityProfileId) : ""}
                  root={rootFolderPath}
                  setProfile={value => edit({ qualityProfileId: value ? Number(value) : undefined })}
                  setRoot={value => edit({ rootFolderPath: value || undefined })}
                />
                <p className="small muted">Overrides apply to this request. Saved defaults stay unchanged.</p>
                {!settingsReady && !route.problem && (
                  <p className="small muted">
                    Choose settings{title.kind === "tv" ? " and a season scope" : ""} before requesting.
                  </p>
                )}
              </>
            )}
            {ready && changed && connection && !complete && (
              <ConfirmDestination
                name={connection.name}
                tags={route.tags}
                onConfirm={() => setConfirmed(destination)}
              />
            )}
            {collectionMode && collectionResult && !collectionComplete && (
              <p className="small">
                Retry checks the whole collection. It can add missing movies unless they already have an accepted
                request on this server.
              </p>
            )}
            <button
              type="button"
              className="btn primary request-submit"
              disabled={!allowed}
              onClick={() => void submit()}
            >
              {pending
                ? "Submitting..."
                : preview.isFetching
                  ? "Checking destination..."
                  : collectionMode
                    ? collectionComplete
                      ? collectionResult?.collection.monitoring === "monitored"
                        ? "Collection monitored"
                        : "Monitoring pending"
                      : !collectionReady
                        ? "Collection unavailable"
                        : collectionAction
                    : complete
                      ? "Request accepted"
                      : title.kind === "movie"
                        ? movieAction
                        : "Request missing episodes"}
            </button>
          </section>
        )}
      </fieldset>
      {error ? (
        <p className="notice status-error" role="alert">
          {error instanceof APIRequestError ? error.message : "Request failed. Try again."}
        </p>
      ) : null}
      {collectionMode && collectionResult && connection && (
        <CollectionResults result={collectionResult} connection={connection.name} parts={collectionData?.parts} />
      )}
      {!collectionMode && record && (
        <div className="request-result">
          <p
            className={record.problem ? "notice status-error" : "notice neutral"}
            role={record.problem ? "alert" : "status"}
          >
            {record.problem || requestProgress(record, features).status}
          </p>
          <Link className="btn" to="/requests" search={{ requestId: record.id }} onClick={onOpenSaved}>
            Open saved request
          </Link>
        </div>
      )}
    </>
  )
}
