import { useTitleSources } from "@/lib/request-title"
import { useFeatures } from "@/lib/groups"
import { useOutsideSources } from "@/lib/outside-sources"
import { Poster } from "@/components/poster"
import { ConfirmDestination, RequestDestination } from "@/components/request-destination"
import { Settings } from "@/components/request-defaults"
import { AppLogo } from "@/components/app-logo"
import { keepPreviousData, useMutation, useQuery, useQueryClient } from "@tanstack/react-query"
import { Link, useParams, useSearch } from "@tanstack/react-router"
import { useEffect, useId, useState } from "react"
import { EventLogBlock, Problems, RefreshBlock, RequestFacts, RequestSteps } from "@/components/title-blocks"
import { TitleLink, type TitleRef } from "@/components/title-link"
import { TitleBack } from "@/components/title-page"
import { Modal, QueryStatus } from "@/components/ui-common"
import { Watched } from "@/components/watched"
import { albumArt, artistArt, artistSearch, type Artist, type MusicStatus } from "@/lib/music"
import { connectionOptions, type Connection } from "@/lib/connections"
import {
  requestList,
  recordName,
  requestPreview,
  sameTags,
  requestTags,
  requestRecord,
  resolvedRequestDefaults,
  submitRequest,
  type ConfirmedDestination,
  type RequestRecord,
  type RequestSettings,
} from "@/lib/requests"
import { APIRequestError } from "@/lib/ui-api"
import { useSessionGuard } from "@/lib/ui-hooks"

export function ArtistStatus({ artist }: { artist: Artist }) {
  const { musicAvailability } = useTitleSources()
  return (
    <section className="detail-section">
      <h3>Current status</h3>
      {musicAvailability && <MusicEvidence status={artist.libraryStatus} />}
      <div className="service-row">
        <strong className="app-label">
          <AppLogo kind="lidarr" />
          <span>Lidarr</span>
        </strong>
        <span>{artist.id > 0 ? (artist.monitored ? "Monitored" : "Not monitored") : "Not managed"}</span>
        {artist.arrUrl && (
          <a href={artist.arrUrl} target="_blank" rel="noreferrer" aria-label="Open Lidarr">
            Open ↗
          </a>
        )}
      </div>
    </section>
  )
}
export function MusicEvidence({ status }: { status?: MusicStatus | null }) {
  // Each problem shows once, at the first of the artist, its server and its library to report it.
  const seen = new Set([status?.problem])
  const once = (problem?: string) => {
    if (!problem || seen.has(problem)) return false
    seen.add(problem)
    return true
  }
  return (
    <>
      {status && (
        <p className="small">
          {!coverageRead(status)
            ? "Observed albums and tracks unknown"
            : `${status.observedAlbums} observed albums · ${status.observedTracks} observed tracks`}
          {!status.completenessKnown && " · Expected coverage unknown"}
        </p>
      )}
      {status?.problem && (
        <p className="notice status-error" role="alert">
          {status.problem}
        </p>
      )}
      {!status?.servers.length && <p className="small muted">Plex: {status?.status || "Unknown"}</p>}
      {status?.servers.map(server => (
        <div key={server.connectionId}>
          <div className="service-row">
            <strong className="app-label">
              <AppLogo kind="plex" />
              <span>{server.name}</span>
            </strong>
            <span>{server.status}</span>
            <div className="music-native-links">
              {server.libraries
                .filter(library => library.nativeUrl)
                .map(library => (
                  <a
                    key={library.libraryId}
                    href={library.nativeUrl}
                    target="_blank"
                    rel="noreferrer"
                    aria-label={`Open ${server.name}`}
                  >
                    Open ↗
                  </a>
                ))}
            </div>
          </div>
          {once(server.problem) && (
            <p className="notice status-error" role="alert">
              {server.problem}
            </p>
          )}
          {server.libraries.map(
            library =>
              once(library.problem) && (
                <p key={library.libraryId} className="notice status-error" role="alert">
                  {library.problem}
                </p>
              )
          )}
        </div>
      ))}
    </>
  )
}
export function ArtistCard({ artist, connectionId }: { artist: Artist; connectionId?: string }) {
  const { musicAvailability } = useTitleSources()
  return (
    <article className="catalog-card">
      <TitleLink
        className="card-open"
        label={`View artist: ${artist.artistName}`}
        title={{ kind: "artist", foreignArtistId: artist.foreignArtistId }}
        connectionId={connectionId}
      >
        <Poster
          musicUrl={artistArt(artist.foreignArtistId, artist.artistName)}
          data={{ title: artist.artistName, posterUrl: artist.posterUrl }}
        >
          {musicAvailability && (
            <span className="badge poster-status">{artist.libraryStatus?.status || "Unknown"}</span>
          )}
        </Poster>
      </TitleLink>
      <h3>{artist.artistName}</h3>
      {musicAvailability && <p className="media-evidence">Plex: {artist.libraryStatus?.status || "Unknown"}</p>}
    </article>
  )
}
export function ArtistMonitorDialog({
  artist,
  source,
  lidarrs,
  onClose,
}: {
  artist: Artist
  source: Connection
  lidarrs: Connection[]
  onClose: () => void
}) {
  const features = useFeatures()
  const dialog = useId()
  const client = useQueryClient()
  const [settings, setSettings] = useState<RequestSettings>({})
  const [refresh, setRefresh] = useState(0)
  const [confirmed, setConfirmed] = useState<ConfirmedDestination | null>({ connectionId: source.id })
  const input = { connectionId: source.id, artistMbid: artist.foreignArtistId, ...settings }
  const preview = useQuery({ ...requestPreview(input, dialog, refresh), placeholderData: keepPreviousData })
  const route = preview.data
  const connection = lidarrs.find(item => item.id === route?.connectionId)
  const options = route?.options
  const defaults = options && resolvedRequestDefaults(options)
  const changed =
    !route ||
    !confirmed ||
    confirmed.connectionId !== route.connectionId ||
    !sameTags(confirmed.tags, route.tags) ||
    (confirmed.arrGeneration !== undefined && confirmed.arrGeneration !== route.arrGeneration) ||
    (!route.managed &&
      ((confirmed.qualityProfileId ?? defaults?.qualityProfileId) !== route.qualityProfileId ||
        (confirmed.rootFolderPath ?? defaults?.rootFolderPath) !== route.rootFolderPath))
  const monitor = useMutation({
    retry: false,
    mutationFn: (token: string) => submitRequest(input, token),
    onError: error => {
      if (error instanceof APIRequestError && error.status === 409) {
        setConfirmed(null)
        if (settings.tagConnectionId)
          void client.invalidateQueries({ queryKey: requestTags(settings.tagConnectionId).queryKey })
        setRefresh(value => value + 1)
        void client.invalidateQueries({ queryKey: connectionOptions.queryKey })
      }
    },
    onSuccess: record => {
      client.setQueryData(requestRecord(record.id).queryKey, record)
      void client.invalidateQueries({ queryKey: requestList().queryKey })
      void client.invalidateQueries({ queryKey: ["requests", "artists", record.connectionId] })
      void client.invalidateQueries({ queryKey: ["discover"] })
    },
  })
  const saved = useQuery(requestRecord(monitor.data?.id ?? ""))
  useSessionGuard(monitor.error || saved.error)
  const record = saved.data ?? monitor.data
  const submitted = record?.state === "accepted" || record?.state === "waiting"
  const conflict = monitor.error instanceof APIRequestError && monitor.error.status === 409
  const problem =
    !conflict && (monitor.error?.message || (record && !submitted && (record.problem || "Artist monitoring failed")))
  const busy = monitor.isPending || preview.isFetching
  const ready =
    !!connection && !!route?.routeToken && !route.problem && preview.isSuccess && !preview.isPlaceholderData && !busy
  const allowed =
    ready &&
    !changed &&
    !submitted &&
    (route.managed || (!!options && !!route.qualityProfileId && !!route.rootFolderPath))
  function edit(next: RequestSettings) {
    monitor.reset()
    setConfirmed(changed ? null : { ...route, ...next, tags: route.tags })
    setSettings(next)
  }
  return (
    <Modal title={`Monitor ${artist.artistName}`} onClose={onClose} busy={monitor.isPending}>
      <div className="request-dialog">
        <QueryStatus pending={preview.isPending} error={preview.error} retry={preview.refetch} />
        {route && (
          <div aria-live="polite">
            <p className="app-label">
              <AppLogo kind="lidarr" />
              <strong>{connection?.name ?? "Destination unavailable"}</strong>
            </p>
            {(features.rules || settings.overrideConnectionId) && <p className="small">{route.reason}</p>}
          </div>
        )}
        {route?.problem && (
          <div className="notice status-error" role="alert">
            {route.problem}
            <button type="button" className="btn" disabled={busy} onClick={() => void preview.refetch()}>
              Try again
            </button>
          </div>
        )}
        <RequestDestination
          source={source}
          arrs={lidarrs}
          route={route}
          settings={settings}
          disabled={busy}
          onChange={edit}
        />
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
            <p className="small muted">
              Monitor all current and future releases allowed by the artist's metadata profile.
            </p>
            <fieldset className="connection-fields" disabled={busy || submitted || !!preview.error}>
              <p className="small muted">Lidarr keeps the profile and folder of artists it already manages.</p>
              {!route.managed && options && (
                <Settings
                  options={{ ...options, defaults: defaults ?? options.defaults }}
                  profile={route.qualityProfileId ? String(route.qualityProfileId) : ""}
                  root={route.rootFolderPath}
                  setProfile={value => edit({ ...settings, qualityProfileId: value ? Number(value) : undefined })}
                  setRoot={value => edit({ ...settings, rootFolderPath: value || undefined })}
                />
              )}
              {ready && changed && !submitted && (
                <ConfirmDestination name={connection.name} tags={route.tags} onConfirm={() => setConfirmed(route)} />
              )}
              <button
                type="button"
                className="btn primary request-submit"
                disabled={!allowed}
                onClick={() => monitor.mutate(route.routeToken)}
              >
                {monitor.isPending
                  ? "Monitoring..."
                  : record?.state === "waiting"
                    ? "Waiting for Lidarr"
                    : submitted
                      ? "Artist monitored"
                      : "Monitor artist"}
              </button>
            </fieldset>
          </section>
        )}
        {problem && (
          <p className="notice status-error" role="alert">
            {problem}
          </p>
        )}
      </div>
    </Modal>
  )
}

// What Lidarr does for the request, said only once Lidarr has done it.
function monitoring(record: RequestRecord) {
  const subject = record.kind === "release" ? "this release" : "this artist"
  if (record.state === "failed") return `Lidarr did not monitor ${subject}.`
  if (record.state === "waiting") return `Waiting for Lidarr to monitor ${subject}.`
  if (record.state !== "accepted") return `Requested. Lidarr has not answered for ${subject} yet.`
  return record.kind === "release"
    ? "Release monitored. Lidarr monitors only this release, not the artist's other releases."
    : "Artist monitored. Lidarr monitors all current and future releases allowed by the artist's metadata profile."
}

function ArtistRequestBlock({
  record,
  records,
  foreignArtistId,
}: {
  record: RequestRecord
  records: RequestRecord[]
  foreignArtistId: string
}) {
  const registry = useQuery(connectionOptions)
  const connection = registry.data?.find(item => item.id === record.connectionId)
  return (
    <section className="detail-section" aria-labelledby="request-heading">
      <div className="section-heading">
        <h2 id="request-heading">Request</h2>
        {connection && (
          <Link className="btn ghost" to="/connections" search={{ edit: connection.id }}>
            Change defaults
          </Link>
        )}
      </div>
      {records.length > 1 && (
        <nav className="request-filters request-switch" aria-label="Requests for this artist">
          {records.map(item => (
            <Link
              key={item.id}
              className={`btn${item.id === record.id ? " selected" : ""}`}
              aria-current={item.id === record.id ? "page" : undefined}
              to="/artist/$foreignArtistId"
              params={{ foreignArtistId }}
              search={{ connectionId: item.connectionId, requestId: item.id }}
              replace
              resetScroll={false}
            >
              {item.kind === "release" ? recordName(item) : "Artist"}
            </Link>
          ))}
        </nav>
      )}
      <RequestSteps record={record} />
      <p className="small muted">{monitoring(record)}</p>
      <RequestFacts record={record}>
        {record.kind === "release" && (
          <>
            <dt>Release</dt>
            <dd>
              <div className="release-art">
                <Poster
                  musicUrl={albumArt(record.releaseGroupId, record.title, record.artistMbid, record.artist?.artistName)}
                  data={{ title: recordName(record), posterUrl: record.posterUrl }}
                />
                {recordName(record)}
              </div>
              {record.arrUrl && (
                <a href={record.arrUrl} target="_blank" rel="noreferrer" aria-label="Open release in Lidarr">
                  Open ↗
                </a>
              )}
            </dd>
          </>
        )}
      </RequestFacts>
      <Problems record={record} />
    </section>
  )
}

// The request a link names, else the URL connection's request (its artist monitor
// before its releases), else the newest.
function shownRequest(records: RequestRecord[], requestId?: string, connectionId?: string) {
  const onConnection = records.filter(record => record.connectionId === connectionId)
  return (
    records.find(record => record.id === requestId) ??
    onConnection.find(record => record.kind === "artist") ??
    onConnection[0] ??
    records.find(record => record.kind === "artist") ??
    records[0]
  )
}

// Observed counts are known only when every Plex server and library answered. A library
// that could not be read reports 0, which is unknown; one that answered without the artist adds 0.
function coverageRead(status: MusicStatus) {
  const read = (coverage: { status: string; problem?: string }) =>
    !coverage.problem && coverage.status.toLowerCase() !== "unknown"
  return read(status) && status.servers.every(server => read(server) && server.libraries.every(read))
}

// Watched counts tracks against the observed total, so a total of 0 is unknown there.
function observedTrackTotal(status?: MusicStatus | null) {
  return status && status.observedTracks > 0 && coverageRead(status) ? status.observedTracks : undefined
}

export function ArtistPage() {
  const features = useFeatures()
  const { uses, musicAvailability } = useTitleSources()
  const refresh = uses("lidarr", "refreshes")
  const { allows } = useOutsideSources()
  const { foreignArtistId = "" } = useParams({ strict: false })
  const search = useSearch({ strict: false })
  const registry = useQuery({ ...connectionOptions, enabled: features.artist })
  const list = useQuery({ ...requestList(), enabled: features.artist })
  const records =
    list.data?.filter(
      record =>
        features.allows("requests", record.connectionId) &&
        (record.kind === "artist" || record.kind === "release") &&
        record.artistMbid.toLowerCase() === foreignArtistId.toLowerCase()
    ) ?? []
  const lidarrs = registry.data?.filter(c => c.kind === "lidarr" && features.allows("requests", c.id)) ?? []
  const record = shownRequest(records, search.requestId, search.connectionId)
  const [monitorSource, setMonitorSource] = useState<string>()
  const connection =
    lidarrs.find(c => c.id === (monitorSource ?? search.connectionId)) ??
    lidarrs.find(c => c.id === record?.connectionId) ??
    lidarrs[0]
  const lookup = useQuery(artistSearch(connection?.id ?? "", foreignArtistId ? `lidarr:${foreignArtistId}` : ""))
  const artist = lookup.data?.find(item => item.foreignArtistId.toLowerCase() === foreignArtistId.toLowerCase())
  useSessionGuard(registry.error || list.error || lookup.error)
  const savedArtist = record?.kind === "artist" || record?.kind === "release" ? record.artist : undefined
  const artistName =
    artist?.artistName || savedArtist?.artistName || (record?.kind === "artist" ? record.title : undefined)
  const name = artistName || `Artist · MusicBrainz ${foreignArtistId}`
  const posterUrl =
    artist?.posterUrl || savedArtist?.posterUrl || (record?.kind === "artist" ? record.posterUrl : undefined)
  useEffect(() => {
    document.title = `${name} · curatebrr`
  }, [name])
  const ref: TitleRef = { kind: "artist", foreignArtistId }
  const status = musicAvailability ? artist?.libraryStatus : undefined
  const facts = status &&
    coverageRead(status) && [
      `${status.observedAlbums} observed ${status.observedAlbums === 1 ? "album" : "albums"}`,
      `${status.observedTracks} observed ${status.observedTracks === 1 ? "track" : "tracks"}`,
    ]
  return (
    <article className="catalog-workspace title-page" aria-labelledby="title-heading">
      <TitleBack />
      <div className="title-layout">
        <div className="title-poster">
          <Poster musicUrl={artistArt(foreignArtistId, artistName)} data={{ title: name, posterUrl }} />
        </div>
        <header className="title-head">
          <h1 id="title-heading">{name}</h1>
          {connection && (
            <p className="small muted app-label">
              <AppLogo kind={connection.kind} />
              <span>Artist · {connection.name}</span>
            </p>
          )}
          {facts && <p className="small muted">{facts.join(" · ")}</p>}
          {artist?.monitored && (
            <span className="badge green">
              <AppLogo kind="lidarr" />
              <span>Monitored in {connection?.name || "Lidarr"}</span>
            </span>
          )}
          {connection && artist && (
            <button type="button" className="btn primary" onClick={() => setMonitorSource(connection.id)}>
              Monitor artist
            </button>
          )}
        </header>
        <div className="title-body">
          <QueryStatus pending={registry.isLoading} error={registry.error} retry={registry.refetch} />
          <QueryStatus pending={lookup.isFetching && !lookup.data} error={lookup.error} retry={lookup.refetch} />
          {lookup.data && !artist && (
            <p className="notice neutral" role="status">
              {connection?.name || "Lidarr"} lookup has no match for MusicBrainz {foreignArtistId}.
            </p>
          )}
          {artist && <ArtistStatus artist={artist} />}
          <div className="title-blocks">
            <QueryStatus pending={false} error={list.error} retry={list.refetch} />
            {record && <ArtistRequestBlock record={record} records={records} foreignArtistId={foreignArtistId} />}
            {refresh && <RefreshBlock title={ref} />}
            {features.artist && features.recording && (
              <Watched title={{ ...ref, artistName }} total={observedTrackTotal(status)} />
            )}
            {refresh && <EventLogBlock title={ref} />}
          </div>
        </div>
        {allows("musicBrainz") && (
          <div className="title-providers title-links">
            <a
              className="btn ghost"
              href={`https://musicbrainz.org/artist/${encodeURIComponent(foreignArtistId)}`}
              target="_blank"
              rel="noreferrer"
            >
              MusicBrainz
            </a>
          </div>
        )}
      </div>
      {monitorSource && artist && connection && (
        <ArtistMonitorDialog
          key={`${connection.id}:${foreignArtistId}`}
          artist={artist}
          source={connection}
          lidarrs={lidarrs}
          onClose={() => setMonitorSource(undefined)}
        />
      )}
    </article>
  )
}
