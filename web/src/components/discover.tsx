import { useFeatures } from "@/lib/groups"
import { Poster } from "@/components/poster"
import { AppLogo } from "@/components/app-logo"
import { useQuery } from "@tanstack/react-query"
import { Link } from "@tanstack/react-router"
import { useState } from "react"
import { RequestDialog } from "@/components/request-dialog"
import { ArtistMonitorDialog } from "@/components/artist"
import type { TitleTarget } from "@/components/catalog"
import { TitleLink, type TitleRef } from "@/components/title-link"
import { Heading, QueryStatus } from "@/components/ui-common"
import { connectionOptions } from "@/lib/connections"
import { useSessionGuard } from "@/lib/ui-hooks"
import { visibleDiscovery, discoverOptions, upcomingArt, type DiscoveryCard, type UpcomingAlbum } from "@/lib/discover"

function AlbumCard({ album, onMonitor }: { album: UpcomingAlbum; onMonitor?: () => void }) {
  return (
    <article className="catalog-card album-card">
      <Poster square musicUrl={upcomingArt(album)} data={{ title: album.title, posterUrl: album.posterUrl }}>
        {album.artist.monitored && (
          <div className="card-tags">
            <span className="badge">Artist monitored</span>
          </div>
        )}
      </Poster>
      <h3>{album.title}</h3>
      <p className="small muted">
        {album.artist.foreignArtistId ? (
          <TitleLink
            title={{ kind: "artist", foreignArtistId: album.artist.foreignArtistId }}
            connectionId={album.connectionId}
          >
            {album.artist.artistName}
          </TitleLink>
        ) : (
          album.artist.artistName
        )}{" "}
        · <time dateTime={album.releaseDate}>{album.releaseDate.slice(0, 10)}</time>
      </p>
      {album.artist.foreignArtistId && onMonitor && (
        <button type="button" className="btn" onClick={onMonitor}>
          Monitor artist
        </button>
      )}
    </article>
  )
}

export function DiscoverScreen() {
  const [request, setRequest] = useState<TitleTarget>()
  const [album, setAlbum] = useState<UpcomingAlbum>()
  const features = useFeatures()
  const discovery = useQuery({
    ...discoverOptions,
    enabled: features.discover,
    select: data => visibleDiscovery(data, features),
  })
  const albumsOnly =
    !features.videoDiscovery || (discovery.data?.rows.length === 1 && discovery.data.rows[0].name === "Upcoming albums")
  const video = features.movie && features.tv ? "movies and TV" : features.movie ? "movies" : "TV"
  const upcoming = [features.movie && "movies", features.albumDiscovery && "albums"].filter(Boolean).join(" and ")
  const registry = useQuery({ ...connectionOptions, enabled: features.discover })
  const lidarrs = registry.data?.filter(c => c.kind === "lidarr" && features.allows("requests", c.id)) ?? []
  const source = lidarrs.find(c => c.id === album?.connectionId)
  useSessionGuard(discovery.error || registry.error)
  const target = (card: DiscoveryCard, connectionId?: string) => {
    const id = card.kind === "movie" ? card.tmdbId : card.tvdbId
    return id ? { kind: card.kind, id, connectionId } : undefined
  }
  const arrName = (connectionId: string, kind: DiscoveryCard["kind"]) =>
    registry.data?.find(c => c.id === connectionId)?.name || (kind === "movie" ? "Radarr" : "Sonarr")
  if (!features.discover) return null
  return (
    <section className="catalog-workspace">
      <Heading
        title="Discover"
        description={
          albumsOnly ? "Upcoming albums from Lidarr." : `Trending ${video}${upcoming ? `, upcoming ${upcoming}` : ""}.`
        }
      />
      <QueryStatus pending={discovery.isPending} error={discovery.error} retry={discovery.refetch} />
      {discovery.data?.status === "unavailable" && (
        <div className="search-intro" role="status">
          <h2>Discovery unavailable for {video}.</h2>
          <p className="muted">TMDB is unavailable. You can still search by title and make requests.</p>
          <Link className="btn primary" to="/search">
            Search {video}
          </Link>
        </div>
      )}
      {discovery.data?.rows
        .filter(
          row =>
            row.cards.length ||
            row.albums?.length ||
            row.name === "Upcoming albums" ||
            discovery.data.status !== "unavailable"
        )
        .map(row => (
          <section className="result-group" key={row.name} aria-label={row.name}>
            <h2>{row.name}</h2>
            {(row.coverage || row.window) && (
              <details className="calendar-scope">
                <summary>Calendar dates and coverage</summary>
                {row.coverage && <p className="small muted">{row.coverage}</p>}
                {row.window && <p className="small muted">{row.window}</p>}
              </details>
            )}
            {row.reason && (
              <p className="small muted">
                {row.reason.includes("application credential") ? "TMDB unavailable" : row.reason}
              </p>
            )}
            <div className="poster-grid">
              {row.albums?.map(album => (
                <AlbumCard
                  key={`${album.connectionId}:${album.id}`}
                  album={album}
                  onMonitor={lidarrs.some(c => c.id === album.connectionId) ? () => setAlbum(album) : undefined}
                />
              ))}
              {row.cards.map(card => {
                const managed = card.managedBy[0] && `In ${arrName(card.managedBy[0].connectionId, card.kind)}`
                const poster = (
                  <Poster data={card}>
                    {managed && (
                      <div className="card-tags">
                        <AppLogo
                          kind={
                            registry.data?.find(c => c.id === card.managedBy[0].connectionId)?.kind ??
                            (card.kind === "movie" ? "radarr" : "sonarr")
                          }
                          label={managed}
                          size={22}
                        />
                      </div>
                    )}
                  </Poster>
                )
                const page: TitleRef | undefined =
                  card.kind === "movie"
                    ? { kind: "movie", tmdbId: card.tmdbId }
                    : card.tvdbId
                      ? { kind: "series", tvdbId: card.tvdbId }
                      : undefined
                return (
                  <article className="catalog-card" key={card.tmdbId}>
                    {page ? (
                      <TitleLink
                        className="card-open"
                        label={`View ${card.kind === "movie" ? "movie" : "TV"}: ${card.title}`}
                        title={page}
                        connectionId={card.managedBy[0]?.connectionId}
                      >
                        {poster}
                      </TitleLink>
                    ) : (
                      poster
                    )}
                    <h3>{card.title}</h3>
                    {card.reason && <p className="small muted">{card.reason}</p>}
                    {card.targets.flatMap(arr => {
                      const request = target(card, arr.connectionId)
                      return request
                        ? [
                            <button
                              type="button"
                              className="btn"
                              key={arr.connectionId}
                              onClick={() => setRequest(request)}
                            >
                              <AppLogo kind={registry.data?.find(c => c.id === arr.connectionId)?.kind} />
                              {card.targets.length > 1
                                ? `Request through ${arrName(arr.connectionId, card.kind)}`
                                : "Request"}
                            </button>,
                          ]
                        : []
                    })}
                  </article>
                )
              })}
            </div>
          </section>
        ))}
      {features.albumDiscovery && album && source && (
        <ArtistMonitorDialog
          artist={album.artist}
          source={source}
          lidarrs={lidarrs}
          onClose={() => setAlbum(undefined)}
        />
      )}
      {features.videoDiscovery && request && features[request.kind] && (
        <RequestDialog {...request} onClose={() => setRequest(undefined)} />
      )}
    </section>
  )
}
