import { useFeatures } from "@/lib/groups"
import { useOutsideSources } from "@/lib/outside-sources"
import "./title-page.css"
import { Poster } from "@/components/poster"
import { AppLogo } from "@/components/app-logo"
import { useQuery } from "@tanstack/react-query"
import { Link, useCanGoBack, useParams, useRouter, useSearch } from "@tanstack/react-router"
import { ChevronLeft } from "lucide-react"
import { useEffect, useState } from "react"
import { RequestServices } from "@/components/catalog"
import { QueryStatus } from "@/components/ui-common"
import { RequestDialog } from "@/components/request-dialog"
import { EventLogBlock, RefreshBlock, RequestBlock } from "@/components/title-blocks"
import type { TitleRef } from "@/components/title-link"
import { Watched } from "@/components/watched"
import { appPath } from "@/lib/app-path"
import { arrTitleHref, requestRecord, titleData, titleStatus, tmdbDetails, type CatalogTitle } from "@/lib/requests"
import { useRequestTitle } from "@/lib/request-title"
import { useSessionGuard } from "@/lib/ui-hooks"

export function TitleBack() {
  const router = useRouter()
  const { landing } = useFeatures()
  const destinations: Record<string, string> = {
    "/": "Home",
    "/discover": "Discover",
    "/search": "Search",
    "/watching": "Playing",
    "/activity": "Activity",
    "/connections": "Connections",
  }
  return (
    <div className="title-back">
      {useCanGoBack() ? (
        <button type="button" className="btn ghost" onClick={() => router.history.back()}>
          <ChevronLeft className="icon" />
          Back
        </button>
      ) : (
        <Link className="btn ghost" to={landing}>
          <ChevronLeft className="icon" />
          {destinations[landing]}
        </Link>
      )}
    </div>
  )
}

function runtime(minutes: number) {
  const hours = Math.floor(minutes / 60)
  return hours ? `${hours}h ${String(minutes % 60).padStart(2, "0")}m` : `${minutes}m`
}

export function MoviePage() {
  return <TitlePage kind="movie" />
}
export function SeriesPage() {
  return <TitlePage kind="tv" />
}
function TitlePage({ kind }: { kind: CatalogTitle["kind"] }) {
  const features = useFeatures()
  const params = useParams({ strict: false })
  const search = useSearch({ strict: false })
  const router = useRouter()
  const raw = Number(kind === "movie" ? params.tmdbId : params.tvdbId)
  const id = Number.isSafeInteger(raw) && raw > 0 ? raw : 0
  const arr = kind === "movie" ? "Radarr" : "Sonarr"
  const source = kind === "movie" ? "TMDB" : "TVDB"
  const [failedBackdrop, setFailedBackdrop] = useState<string>()
  const [requestOpen, setRequestOpen] = useState(false)
  const { refresh, statusSource, registry, connection, lookup, title, saved, records, list } = useRequestTitle(
    kind,
    id,
    search.connectionId,
    search.requestId
  )
  const listed = saved ?? records[0]
  const record = useQuery(requestRecord(listed?.id ?? "")).data ?? listed
  const ref: TitleRef = kind === "movie" ? { kind: "movie", tmdbId: id } : { kind: "series", tvdbId: id }
  const episodeSeasons = title?.kind === "tv" ? title.series.seasons.filter(s => s.seasonNumber > 0) : []
  const episodeTotal =
    episodeSeasons.length && episodeSeasons.every(s => s.statistics?.totalEpisodeCount !== undefined)
      ? episodeSeasons.reduce((sum, s) => sum + (s.statistics?.totalEpisodeCount ?? 0), 0)
      : undefined
  const { allows, image } = useOutsideSources()
  const tmdb = features.tmdb && allows("tmdbApi")
  const details = useQuery({ ...tmdbDetails(kind, id), enabled: id > 0 && tmdb })
  const data = title && titleData(title)
  const status = useQuery(
    titleStatus(statusSource?.id ?? "", kind, id, statusSource === connection ? data?.titleSlug : undefined)
  )
  const arrReason =
    lookup.error?.message || (lookup.isSuccess && !title ? `No matching title returned by ${arr}.` : undefined)
  useSessionGuard(details.error || status.error)
  const info = tmdb && details.data?.status === "available" ? details.data : undefined
  const managed = !!data && data.id > 0
  const arrHref = managed && connection ? arrTitleHref(connection.url, kind, data.titleSlug) : undefined
  const knownName = info?.title || status.data?.title || data?.title || record?.title || listed?.title
  const [initialConnectionErrors] = useState(registry?.errorUpdateCount ?? 0)
  const recovering = registry && registry.errorUpdateCount > initialConnectionErrors
  const loading =
    !knownName &&
    !recovering &&
    (registry?.isLoading ||
      (!connection && status.isLoading) ||
      lookup.isLoading ||
      details.isLoading ||
      list.isLoading)
  const name = knownName || (loading ? "Loading title…" : `${kind === "movie" ? "Movie" : "TV"} · ${source} ${id}`)
  useEffect(() => {
    document.title = `${name} · curatebrr`
  }, [name])
  if (loading && !requestOpen)
    return (
      <article className="catalog-workspace title-page" aria-busy="true">
        <TitleBack />
        <div className="title-layout">
          <div className="title-poster">
            <div className="catalog-poster skel" />
          </div>
          <div className="title-head">
            <p role="status">{name}</p>
            <span className="skel-lines">
              <i />
              <i />
            </span>
          </div>
          <div className="title-body skel" />
        </div>
      </article>
    )
  const year = info?.year || data?.year
  const seasons =
    info?.seasons || (title?.kind === "tv" ? title.series.seasons.filter(s => s.seasonNumber > 0).length : 0)
  const facts = [
    year,
    info?.runtime && runtime(info.runtime),
    kind === "tv" && seasons > 0 && `${seasons} season${seasons === 1 ? "" : "s"}`,
    info?.genres.join(", "),
  ].filter(Boolean)
  const rating = [info?.score && `TMDB ${info.score}%`, info?.releaseStatus].filter(Boolean)
  const imdb = info?.imdbId || (title?.kind === "movie" ? title.movie.imdbId : "")
  const providers = [
    {
      key: "tmdb",
      name: "Open in TMDB",
      href: `https://www.themoviedb.org/${kind}/${info?.tmdbId}`,
      logo: "/tmdb-stacked.svg",
      visible: !!info,
    },
    {
      key: "imdb",
      name: "Open in IMDb",
      href: `https://www.imdb.com/title/${imdb}/`,
      logo: "/imdb.svg",
      visible: !!imdb,
    },
    {
      key: "tvdb",
      name: "Open in TVDB",
      href: `https://thetvdb.com/dereferrer/series/${id}`,
      logo: "/tvdb.svg",
      visible: allows("tvdbImages") && kind === "tv" && id > 0,
    },
  ].filter(provider => provider.visible)
  const overview = info?.overview || data?.overview
  const posterUrl = [info?.posterUrl, data?.posterUrl, record?.posterUrl, listed?.posterUrl].map(image).find(Boolean)
  const url = image(info?.backdropUrl)
  const backdrop = url !== failedBackdrop ? url : undefined
  return (
    <article
      className={`catalog-workspace title-page title-record${backdrop ? " has-hero" : ""}`}
      aria-labelledby="title-heading"
    >
      {!backdrop && posterUrl && <img className="title-glow" alt="" src={posterUrl} />}
      {backdrop && (
        <div className="title-hero">
          <img src={backdrop} alt="" onError={() => setFailedBackdrop(backdrop)} />
        </div>
      )}
      <div className="title-tools">
        <TitleBack />
        {providers.length > 0 && (
          <div className="title-providers title-links">
            {providers.map(provider => (
              <a
                key={provider.key}
                className="btn ghost"
                aria-label={provider.name}
                href={provider.href}
                target="_blank"
                rel="noreferrer"
              >
                <img src={appPath(provider.logo)} alt="" />
              </a>
            ))}
          </div>
        )}
      </div>
      <div className="title-layout">
        <div className="title-poster">
          <Poster
            data={{
              title: name,
              posterUrl,
            }}
          />
        </div>
        <header className="title-head">
          <h1 id="title-heading">{name}</h1>
          {facts.length > 0 && <p className="small muted">{facts.join(" · ")}</p>}
          {rating.length > 0 && <p className="small muted">{rating.join(" · ")}</p>}
          {managed && connection && (
            <span className="badge green">
              <AppLogo kind={connection.kind} />
              <span>In {connection.name}</span>
            </span>
          )}
          {connection && !lookup.isLoading && (
            <button
              type="button"
              className={record || managed ? "btn" : "btn primary"}
              disabled={!id}
              onClick={() => setRequestOpen(true)}
            >
              {record || managed ? "Request options" : "Request"}
            </button>
          )}
          {list.isLoading && (
            <span className="request-jump muted" role="status">
              Checking requests…
            </span>
          )}
          {record && (
            <button
              type="button"
              className="linkbutton request-jump"
              onClick={() => {
                const heading = document.getElementById("request-heading")
                heading?.focus({ preventScroll: true })
                heading?.scrollIntoView({ block: "start" })
              }}
            >
              View request progress ↓
            </button>
          )}
        </header>
        <div className="source-overview">
          {status.isLoading && (
            <section className="detail-section status-loading" role="status">
              <h2>Current status</h2>
              <p className="muted">Checking library status…</p>
            </section>
          )}
          {status.data && (
            <RequestServices
              record={{
                ...status.data,
                kind,
                arrUrl: status.data.arrUrl || (statusSource === connection ? arrHref : undefined),
              }}
              arrReason={statusSource === connection ? arrReason : undefined}
            />
          )}
        </div>
        <div className="title-body">
          {info?.tagline && <p className="title-tagline">{info.tagline}</p>}
          {overview && <p className="overview">{overview}</p>}
          {info?.collection && <p className="small muted">Part of {info.collection.name}</p>}
          {registry && <QueryStatus pending={registry.isLoading} error={registry.error} retry={registry.refetch} />}
          <QueryStatus pending={false} error={status.error} retry={status.refetch} />
          {tmdb && details.data?.status === "unavailable" && (
            <p className="small muted">
              {details.data.reason.includes("application credential")
                ? "TMDB details unavailable"
                : details.data.reason}
              .
            </p>
          )}
          {list.isLoading && (
            <div className="skel status-loading" role="status">
              Loading request progress…
            </div>
          )}
          <div className="title-blocks" hidden={list.isLoading}>
            <QueryStatus pending={false} error={list.error} retry={list.refetch} />
            {record && (
              <RequestBlock
                registry={registry}
                lookupMissing={lookup.isSuccess && !title && record.connectionId === connection?.id}
                record={record}
                collection={info?.collection?.name}
              />
            )}
            <div className="title-evidence">
              {refresh && <RefreshBlock title={ref} />}
              {features.recording && <Watched title={ref} total={kind === "tv" ? episodeTotal : undefined} />}
              {refresh && <EventLogBlock title={ref} />}
            </div>
          </div>
        </div>
      </div>
      {requestOpen && connection && (
        <RequestDialog
          kind={kind}
          id={id}
          connectionId={connection?.id}
          onClose={() => setRequestOpen(false)}
          onConnectionChange={connectionId =>
            void router.navigate({ to: ".", search: { connectionId }, replace: true })
          }
        />
      )}
    </article>
  )
}
