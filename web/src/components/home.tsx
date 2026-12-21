import { useFeatures } from "@/lib/groups"
import { useOutsideSources } from "@/lib/outside-sources"
import { Poster } from "@/components/poster"
import { queryOptions, useQuery } from "@tanstack/react-query"
import { Link, useNavigate, useSearch } from "@tanstack/react-router"
import { ChevronLeft, ChevronRight, MonitorPlay } from "lucide-react"
import { useEffect, useRef, useState, useTransition, type ReactNode } from "react"
import { AppLogo } from "@/components/app-logo"
import { PlayFacts } from "@/components/play-facts"
import { StreamBody } from "@/components/now-playing"
import { TitleLink, type TitleRef } from "@/components/title-link"
import { Heading, Modal } from "@/components/ui-common"
import {
  Art,
  EmptyBlock,
  FailedNotice,
  LiveLost,
  NoMediaServer,
  QuietLine,
  StatsArt,
  StatsTitle,
  ServerNotAnswering,
  TitleDetail,
  TitleName,
} from "@/components/watch-states"
import { Segmented } from "@/components/segmented"
import { visibleDiscovery, discoverOptions, upcomingArt, type Discovery, type UpcomingAlbum } from "@/lib/discover"
import { hours, statsOptions, untimedNote } from "@/lib/stats"
import { apiRequest } from "@/lib/ui-api"
import { displayTime, relativeTime } from "@/lib/ui-format"
import { useSessionGuard } from "@/lib/ui-hooks"
import {
  additionsOptions,
  type Addition,
  artTone,
  localTime,
  playsQuery,
  serverLabels,
  streamSummary,
  streamsOptions,
  titleParts,
  useLive,
  useNow,
  playSchema,
  type Play,
  type Stream,
} from "@/lib/watch"
import { z } from "zod"

const recentSchema = z.object({ items: z.array(playSchema) })
const recentPlaysOptions = queryOptions({
  queryKey: ["plays", "recent"],
  queryFn: async () => {
    const params = playsQuery({ range: "all", short: false })
    params.set("limit", "8")
    return recentSchema.parse(await (await apiRequest(`/api/plays?${params}`)).json()).items
  },
})

function RowHead({ id, title, note, children }: { id: string; title: string; note?: string; children?: ReactNode }) {
  return (
    <div className="watch-head home-head">
      <h2 id={id}>
        {title}
        {note && <span>{note}</span>}
      </h2>
      {children && <div className="home-head-tools">{children}</div>}
    </div>
  )
}

function Chevron() {
  return <ChevronRight className="icon" aria-hidden="true" />
}

function StreamTile({ stream, now }: { stream: Stream; now: number }) {
  const title = titleParts(stream)
  const [failedUrl, setFailedUrl] = useState<string>()
  const { image } = useOutsideSources()
  const url = image(stream.posterUrl)
  const poster = url !== failedUrl ? url : undefined
  return (
    <article className="home-tile" aria-label={`${title.name}, ${stream.viewerName}`}>
      <div className={`home-stage art-${artTone(title.name)}${poster ? " has-art" : ""}`}>
        {poster && <img className="home-stage-backdrop" src={poster} alt="" aria-hidden="true" />}
        {stream.playMethod === "transcode" && <span className="badge home-stage-tag">Transcode</span>}
        {poster ? (
          <img
            className={`watch-art home-stage-poster${stream.mediaType === "track" ? " square" : ""}`}
            src={poster}
            alt=""
            onError={() => setFailedUrl(poster)}
          />
        ) : (
          <Art name={title.name} square={stream.mediaType === "track"} />
        )}
        <span className="home-stage-text">
          <TitleName title={title} className="stream-title" />
          <span className="stream-sub">
            <TitleDetail title={title} />
          </span>
        </span>
      </div>
      <Link
        className="tile-details"
        to="/watching"
        search={{ stream: stream.id }}
        state={{ fromHomeStream: true }}
        aria-label={`Stream details for ${title.name}, ${stream.viewerName}`}
      >
        <StreamBody stream={stream} now={now} />
        <span>
          Stream details <Chevron />
        </span>
      </Link>
    </article>
  )
}

function NowPlaying({ limit }: { limit?: number }) {
  const query = useQuery(streamsOptions)
  useSessionGuard(query.error)
  const live = useLive()
  const now = useNow()
  const list = query.data
  const stale = !live.connected && live.lostAt !== undefined
  const available = [
    ...new Set(list?.servers.filter(server => server.available).map(server => serverLabels[server.kind])),
  ]
  const kinds = [...new Set(list?.servers.map(server => serverLabels[server.kind]))]
  const note = list ? streamSummary(list) : undefined
  return (
    <section className={`home-row${stale ? " stale" : ""}`} aria-labelledby="home-now">
      <RowHead id="home-now" title="Now playing" note={note}>
        <Link className="home-more" to="/watching">
          {limit !== undefined && list && list.items.length > limit ? "See all streams" : "Playing"}
          <Chevron />
        </Link>
      </RowHead>
      {stale && live.lostAt && <LiveLost lostAt={live.lostAt} />}
      {query.isPending ? (
        <p className="watch-quiet home-quiet" role="status">
          <MonitorPlay className="icon" aria-hidden="true" />
          <strong>Loading streams</strong>
        </p>
      ) : !list ? (
        <FailedNotice retry={query.refetch}>Streams could not be read.</FailedNotice>
      ) : list.servers.length === 0 ? (
        <NoMediaServer>Discovery below works without one.</NoMediaServer>
      ) : (
        <>
          {list.servers
            .filter(server => !server.available)
            .map(server => (
              <ServerNotAnswering
                key={server.connectionId}
                name={server.name}
                failedAt={server.failedAt}
                others={available}
                retry={
                  server.kind === "silo"
                    ? "curatebrr asks Silo again in 5 seconds."
                    : `curatebrr asks ${serverLabels[server.kind]} again on its next poll.`
                }
              />
            ))}
          {list.items.length === 0 && list.count === 0 && (
            <p className="watch-quiet home-quiet">
              <MonitorPlay className="icon" aria-hidden="true" />
              <span>
                <strong>Nothing is playing on {kinds.join(" or ")}.</strong>
              </span>
            </p>
          )}
          {list.items.length > 0 && (
            <div className="home-strip home-tiles">
              {list.items.slice(0, limit).map(item => (
                <StreamTile key={item.id} stream={item} now={now} />
              ))}
            </div>
          )}
        </>
      )}
    </section>
  )
}

function StatTile({
  label,
  children,
  note,
  name,
}: {
  label: string
  children: ReactNode
  note?: ReactNode
  name?: boolean
}) {
  return (
    <div className="stat card">
      <div className="label">{label}</div>
      <div className={name ? "value name" : "value"}>{children}</div>
      {note && <div className="stats-tile-note">{note}</div>}
    </div>
  )
}

type PeriodChoice = { period: "7d" | "30d"; onPeriodChange: (period: "7d" | "30d") => void }
function Plays({ period, onPeriodChange: choose }: PeriodChoice) {
  const query = useQuery(statsOptions({ period }))
  useSessionGuard(query.error)
  const stats = query.data?.period === period ? query.data : undefined
  const top = stats?.topTitles[0]
  const viewer = stats?.topViewers[0]
  const buckets = stats?.chart.buckets ?? []
  const peak = Math.max(1, ...buckets.map(bucket => bucket.plays))
  return (
    <section className="home-row" aria-labelledby="home-plays" aria-busy={query.isFetching}>
      <RowHead id="home-plays" title="Plays" note={period === "7d" ? "Last 7 days" : "Last 30 days"}>
        <Segmented
          label="Period"
          className="home-period"
          value={period}
          onChange={choose}
          options={[
            { value: "7d", name: "Week" },
            { value: "30d", name: "Month" },
          ]}
        />
        <Link className="home-more" to="/stats" search={{ period: period === "7d" ? "7d" : undefined }}>
          Play stats
          <Chevron />
        </Link>
      </RowHead>
      {stats ? (
        stats.plays === 0 ? (
          <EmptyBlock title={`No plays in the last ${period === "7d" ? "7 days" : "30 days"}`}>
            <p>Recorded plays appear here.</p>
            {period === "7d" && stats.lastPlayAt && (
              <button type="button" className="btn" onClick={() => choose("30d")}>
                Show month
              </button>
            )}
          </EmptyBlock>
        ) : (
          <div className="stats home-stats">
            <StatTile label="Plays">
              {stats.plays.toLocaleString()}
              <span className="play-trend" aria-hidden="true">
                {buckets.map(bucket => (
                  <i key={bucket.start} style={{ height: `${(bucket.plays / peak) * 100}%` }} />
                ))}
              </span>
            </StatTile>
            <StatTile label="Play duration" note={untimedNote(stats)}>
              {stats.watchedSeconds === null ? "Unknown" : `${hours(stats.watchedSeconds)} h`}
            </StatTile>
            <StatTile
              name
              label={top?.mediaType === "track" ? "Top artist" : "Top title"}
              note={top && `${top.plays.toLocaleString()} ${top.plays === 1 ? "play" : "plays"}`}
            >
              {top?.mediaType === "track" ? (
                <div className="stats-title">
                  <StatsArt row={top} />
                  <StatsTitle row={top} filters={{ period }} />
                </div>
              ) : top ? (
                <StatsTitle row={top} filters={{ period }} />
              ) : (
                "Unknown"
              )}
            </StatTile>
            <StatTile
              name
              label="Top user"
              note={
                viewer &&
                (viewer.watchedSeconds === null
                  ? "Unknown"
                  : [`${hours(viewer.watchedSeconds)} h`, untimedNote(viewer)].filter(Boolean).join(" · "))
              }
            >
              {viewer?.name ?? "Unknown"}
            </StatTile>
          </div>
        )
      ) : query.isError && !query.isFetching ? (
        <FailedNotice retry={query.refetch}>Play stats could not be read.</FailedNotice>
      ) : (
        <div className="stats home-stats" aria-hidden="true">
          {[0, 1, 2, 3].map(key => (
            <div key={key} className="stat card skeleton">
              <span className="skel-lines">
                <i />
                <i />
              </span>
            </div>
          ))}
        </div>
      )}
    </section>
  )
}

type Pick = {
  key: string
  name: string
  detail: string
  posterUrl?: string
  album?: UpcomingAlbum
  link?: TitleRef
  connectionId?: string
  managed?: { kind: "radarr" | "sonarr"; label: string }
}

function albumDay(value: string) {
  const [year, month, day] = value.slice(0, 10).split("-").map(Number)
  const date = new Date(year, month - 1, day)
  return Number.isNaN(date.getTime())
    ? "Date unknown"
    : date.toLocaleDateString(undefined, { day: "numeric", month: "short", year: "numeric" })
}

// One mixed row: trending TV, trending movies and upcoming albums, taken in turn.
function picks(discovery: Discovery): Pick[] {
  const row = (name: string) => discovery.rows.find(item => item.name === name)
  const card =
    (label: string) =>
    (item: NonNullable<ReturnType<typeof row>>["cards"][number]): Pick => {
      const arr = item.kind === "movie" ? "radarr" : "sonarr"
      return {
        key: `${item.kind}:${item.tmdbId}`,
        name: item.title,
        detail: `${item.kind === "movie" ? "Movie" : "TV"} · ${label}`,
        posterUrl: item.posterUrl,
        link:
          item.kind === "movie"
            ? { kind: "movie", tmdbId: item.tmdbId }
            : item.tvdbId
              ? { kind: "series", tvdbId: item.tvdbId }
              : undefined,
        connectionId: item.managedBy[0]?.connectionId,
        managed: item.managedBy[0] && {
          kind: arr,
          label: `In ${item.managedBy[0].name || (arr === "radarr" ? "Radarr" : "Sonarr")}`,
        },
      }
    }
  const lanes: Pick[][] = [
    (row("Trending TV")?.cards ?? []).map(card("Trending")),
    (row("Trending movies")?.cards ?? []).map(card("Trending")),
    (row("Upcoming albums")?.albums ?? []).map(album => ({
      key: `album:${album.connectionId}:${album.id}`,
      name: album.title,
      detail: `Album · ${albumDay(album.releaseDate)}`,
      posterUrl: album.posterUrl,
      album,
      link: album.artist.foreignArtistId
        ? { kind: "artist", foreignArtistId: album.artist.foreignArtistId }
        : undefined,
      connectionId: album.connectionId,
    })),
  ]
  const mixed: Pick[] = []
  for (let i = 0; mixed.length < 8 && lanes.some(lane => i < lane.length); i++)
    for (const lane of lanes) if (i < lane.length && mixed.length < 8) mixed.push(lane[i])
  return mixed
}

// The whole poster card is the link; a card with nowhere to go is not one.
function PosterCard({
  link,
  connectionId,
  label,
  children,
}: {
  link?: TitleRef
  connectionId?: string
  label: string
  children: ReactNode
}) {
  return (
    <article className="catalog-card home-card">
      {link ? (
        <TitleLink title={link} connectionId={connectionId} className="card-open home-card-open" label={label}>
          {children}
        </TitleLink>
      ) : (
        children
      )}
    </article>
  )
}

function PosterSkeletons() {
  return (
    <div className="home-strip home-posters" aria-hidden="true">
      {[0, 1, 2, 3, 4, 5, 6, 7].map(key => (
        <div key={key} className="catalog-card home-card skeleton">
          <span className="catalog-poster skel" />
          <span className="skel-lines">
            <i />
            <i />
          </span>
        </div>
      ))}
    </div>
  )
}

function additionDetail(item: Addition) {
  return item.mediaType === "episode"
    ? [
        item.seasonNumber === null ? "Season unknown" : `S${item.seasonNumber}`,
        item.episodeNumber === null ? "Episode unknown" : `E${item.episodeNumber}`,
        item.title ?? "Title unknown",
      ].join(" · ")
    : item.mediaType === "album"
      ? (item.artist ?? "Unknown")
      : "Movie"
}

function AddedCard({ items, now, lead }: { items: Addition[]; now: number; lead: boolean }) {
  const item = items[0]
  const [expanded, setExpanded] = useState(false)
  const name = (item.mediaType === "episode" ? item.seriesTitle : item.title) ?? "Unknown"
  const detail = items.length > 1 ? `Season ${item.seasonNumber} · ${items.length} episodes` : additionDetail(item)
  const link: TitleRef | undefined =
    item.mediaType === "album" && item.artistId
      ? { kind: "artist", foreignArtistId: item.artistId }
      : titleParts(item).link
  const added = relativeTime(item.addedAt, now)
  const unnamed = items.every(episode => !episode.title)
  return (
    <div className="addition">
      <PosterCard
        link={link}
        label={`${name}, ${detail}, added ${added}, ${item.servers.map(kind => serverLabels[kind]).join(" and ")}`}
      >
        <Poster
          square={item.mediaType === "album"}
          shelf={lead ? "lead" : "visible"}
          data={{ title: name, posterUrl: item.posterUrl ?? undefined }}
        >
          <div className="card-tags">
            {item.servers.map(kind => (
              <span className="addition-source" key={kind}>
                <AppLogo kind={kind} label={serverLabels[kind]} size={15} />
                <span aria-hidden="true">{serverLabels[kind]}</span>
              </span>
            ))}
          </div>
        </Poster>
        <h3>{name}</h3>
        <p className="watch-meta">{detail}</p>
        {items.length === 1 && <p className="watch-meta">Added {added}</p>}
      </PosterCard>
      {items.length > 1 && (
        <button type="button" className="episode-list" onClick={() => setExpanded(true)}>
          Episodes <Chevron />
        </button>
      )}
      {expanded && (
        <Modal
          title={name}
          onClose={() => setExpanded(false)}
          footer={
            <button type="button" className="btn" onClick={() => setExpanded(false)}>
              Close
            </button>
          }
        >
          {unnamed && <p className="muted">Episode titles unknown</p>}
          <ol className="episode-additions">
            {[...items]
              .sort((a, b) => (a.episodeNumber ?? Infinity) - (b.episodeNumber ?? Infinity))
              .map(episode => (
                <li key={episode.id}>
                  {link && (
                    <TitleLink title={link}>
                      {unnamed && episode.episodeNumber !== null
                        ? `Season ${episode.seasonNumber} · Episode ${episode.episodeNumber}`
                        : additionDetail(episode)}
                    </TitleLink>
                  )}
                  <p className="muted">
                    Added {relativeTime(episode.addedAt, now)} ·{" "}
                    {episode.servers.map(kind => serverLabels[kind]).join(" and ")}
                  </p>
                </li>
              ))}
          </ol>
        </Modal>
      )}
    </div>
  )
}

function additionGroups(items: Addition[]) {
  const groups = new Map<string, Addition[]>()
  for (const item of items) {
    const key =
      item.mediaType === "episode" && item.tvdbId && item.seasonNumber !== null
        ? JSON.stringify([item.tvdbId, item.seasonNumber, [...item.servers].sort()])
        : item.id
    const group = groups.get(key)
    if (group) group.push(item)
    else groups.set(key, [item])
  }
  return [...groups.values()]
}

function Shelf({ children, label }: { children: ReactNode; label: string }) {
  const strip = useRef<HTMLDivElement>(null)
  const [edges, setEdges] = useState({ start: true, end: true })
  useEffect(() => {
    const row = strip.current
    if (!row || typeof ResizeObserver === "undefined") return
    function update() {
      if (!row) return
      const start = row.scrollLeft < 1
      const end = row.scrollLeft + row.clientWidth >= row.scrollWidth - 1
      setEdges(previous => (previous.start === start && previous.end === end ? previous : { start, end }))
    }
    const observer = new ResizeObserver(update)
    observer.observe(row)
    const cards = new MutationObserver(update)
    cards.observe(row, { childList: true })
    row.addEventListener("scroll", update)
    return () => {
      observer.disconnect()
      cards.disconnect()
      row.removeEventListener("scroll", update)
    }
  }, [])
  function move(direction: number) {
    const row = strip.current
    if (row) row.scrollBy({ left: direction * row.clientWidth })
  }
  return (
    <div className="shelf">
      <div className="home-strip home-posters" data-scroll-restoration-id={label} ref={strip}>
        {children}
      </div>
      {!(edges.start && edges.end) && (
        <div className="shelf-buttons">
          <button type="button" disabled={edges.start} aria-label={`Previous ${label}`} onClick={() => move(-1)}>
            <ChevronLeft className="icon" />
          </button>
          <button type="button" disabled={edges.end} aria-label={`Next ${label}`} onClick={() => move(1)}>
            <Chevron />
          </button>
        </div>
      )}
    </div>
  )
}

function RecentlyAdded() {
  const { landing } = useFeatures()
  const filter = useSearch({ from: "/" }).added ?? "all"
  const navigate = useNavigate({ from: "/" })
  const [changing, startChange] = useTransition()
  const setFilter = (next: Addition["mediaType"] | "all") =>
    startChange(() =>
      navigate({
        search: { added: next === "all" && landing === "/" ? undefined : next },
        replace: true,
        resetScroll: false,
      })
    )
  const query = useQuery({ ...additionsOptions(filter), refetchOnMount: false })
  useSessionGuard(query.error)
  const now = useNow(60_000)
  const data = query.data
  const unavailable = data?.unavailable.map(kind => serverLabels[kind]).join(" and ")
  return (
    <section className="home-row" aria-labelledby="home-added" aria-busy={changing || query.isPending}>
      <RowHead id="home-added" title="Recently added">
        <Segmented
          label="Recently added media type"
          className="home-added-filter"
          value={filter}
          onChange={setFilter}
          options={[
            { value: "all", name: "All" },
            { value: "movie", name: "Movies" },
            { value: "episode", name: "TV" },
            { value: "album", name: "Music" },
          ]}
        />
      </RowHead>
      {query.isPending && <PosterSkeletons />}
      {query.isError ? (
        <FailedNotice retry={query.refetch}>Recently added could not be read.</FailedNotice>
      ) : data && unavailable ? (
        <FailedNotice retry={query.refetch}>
          {data.items.length
            ? `Some additions from ${unavailable} could not be read.`
            : `No additions from ${unavailable} could be read.`}
        </FailedNotice>
      ) : (
        data?.items.length === 0 && <QuietLine>No recent additions.</QuietLine>
      )}
      {data && data.items.length > 0 && (
        <Shelf key={filter} label="additions">
          {additionGroups(data.items).map((items, index) => (
            <AddedCard key={items[0].id} items={items} now={now} lead={index === 0} />
          ))}
        </Shelf>
      )}
    </section>
  )
}

const lanes = ["Trending TV", "Trending movies", "Upcoming albums"]

// Each lane that is empty, failed or incomplete keeps its reason, grouped when lanes share one.
function laneNotes(discovery: Discovery, empty: boolean) {
  const notes = new Map<string, string[]>()
  for (const name of lanes) {
    const reason = discovery.rows.find(row => row.name === name)?.reason
    if (reason) {
      if (reason.includes("application credential") && empty && discovery.status === "unavailable") continue
      const message = reason.includes("application credential") ? "TMDB unavailable" : reason
      notes.set(message, [...(notes.get(message) ?? []), name])
    }
  }
  return [...notes].map(([reason, names]) => ({ reason, names: names.join(" and ") }))
}

function NewAndTrending({ ready }: { ready: boolean }) {
  const f = useFeatures()
  const video = f.movie && f.tv ? "movies and TV" : f.movie ? "movies" : "TV"
  const kinds = [
    f.tv && f.videoDiscovery && "TV",
    f.movie && f.videoDiscovery && "movies",
    f.albumDiscovery && "upcoming albums",
  ].filter(Boolean)
  const query = useQuery({ ...discoverOptions, enabled: ready, select: data => visibleDiscovery(data, f) })
  useSessionGuard(query.error)
  const items = query.data && picks(query.data)
  const notes = query.data ? laneNotes(query.data, !items?.length) : []
  return (
    <section className="home-row" aria-labelledby="home-new">
      <RowHead
        id="home-new"
        title="New and trending"
        note={kinds.length === 3 ? "TV, movies and upcoming albums" : kinds.join(" and ")}
      >
        <Link className="home-more" to="/discover">
          More in Discover
          <Chevron />
        </Link>
      </RowHead>
      {query.isPending ? (
        <PosterSkeletons />
      ) : !items ? (
        <FailedNotice retry={query.refetch}>Discovery could not be read.</FailedNotice>
      ) : items.length === 0 && query.data.status === "unavailable" ? (
        <p className="notice neutral" role="status">
          Discovery unavailable for {video}. <Link to="/search">Search {video}</Link>
        </p>
      ) : items.length === 0 ? (
        <QuietLine>Nothing new or trending to show right now.</QuietLine>
      ) : (
        <Shelf label="discovery titles">
          {items.map(item => (
            <PosterCard key={item.key} link={item.link} connectionId={item.connectionId} label={item.name}>
              <Poster
                shelf="visible"
                musicUrl={item.album && upcomingArt(item.album)}
                square={!!item.album}
                data={{ title: item.name, posterUrl: item.posterUrl }}
              >
                {item.managed && (
                  <div className="card-tags">
                    <AppLogo kind={item.managed.kind} label={item.managed.label} size={22} />
                  </div>
                )}
              </Poster>
              <h3>{item.name}</h3>
              <p className="watch-meta">{item.detail}</p>
            </PosterCard>
          ))}
        </Shelf>
      )}
      {notes.length > 0 && (
        <ul className="home-lane-notes" aria-label="Discovery notes">
          {notes.map(note => (
            <li key={note.reason}>
              <strong>{note.names}.</strong> {note.reason}.
            </li>
          ))}
        </ul>
      )}
    </section>
  )
}

function playedWhen(play: Play) {
  const ended = new Date(play.endedAt)
  if (Number.isNaN(ended.getTime())) return "Unknown"
  return ended.toDateString() === new Date().toDateString()
    ? localTime(play.endedAt)
    : ended.toLocaleDateString(undefined, { day: "numeric", month: "short", year: "numeric" })
}

function RecentlyPlayed() {
  const query = useQuery(recentPlaysOptions)
  useSessionGuard(query.error)
  const plays = query.data
  const [selected, select] = useState<Play>()
  return (
    <section className="home-row" aria-labelledby="home-recent">
      <RowHead id="home-recent" title="Recently played">
        <Link className="home-more" to="/watching" hash="history-heading">
          History
          <Chevron />
        </Link>
      </RowHead>
      {query.isPending ? (
        <PosterSkeletons />
      ) : !plays ? (
        <FailedNotice retry={query.refetch}>Recently played could not be read.</FailedNotice>
      ) : plays.length === 0 ? (
        <QuietLine>No plays yet. Recorded plays appear here.</QuietLine>
      ) : (
        <Shelf label="recent plays">
          {plays.map(play => {
            const title = titleParts(play)
            return (
              <article
                key={play.id}
                className={`catalog-card home-card recent-play${play.mediaType === "track" ? " record" : ""}`}
              >
                <button
                  className="card-open"
                  type="button"
                  aria-label={`Play details for ${title.name} by ${play.viewerName}`}
                  onClick={() => select(play)}
                >
                  <Poster shelf="visible" data={{ title: title.name, posterUrl: play.posterUrl ?? undefined }} />
                </button>
                <h3>
                  {title.link && title.linkOn === "name" ? (
                    <TitleLink title={title.link} className="home-card-open">
                      {title.name}
                    </TitleLink>
                  ) : (
                    title.name
                  )}
                </h3>
                {title.link && title.linkOn === "detail" && (
                  <TitleLink title={title.link} className="home-card-open">
                    {title.detail}
                  </TitleLink>
                )}
                {title.detail && (!title.link || title.linkOn !== "detail") && (
                  <p className="watch-meta">{title.detail}</p>
                )}
                <p className="watch-meta">
                  {play.viewerName} · {playedWhen(play)}
                </p>
                <button
                  type="button"
                  className="episode-list"
                  aria-label={`Details for ${title.name} by ${play.viewerName}`}
                  onClick={() => select(play)}
                >
                  <span>Details</span> <Chevron />
                </button>
              </article>
            )
          })}
        </Shelf>
      )}
      {selected && (
        <Modal title={titleParts(selected).name} onClose={() => select(undefined)}>
          <p className="stats-title">
            {selected.mediaType === "track" && (
              <Art name={titleParts(selected).name} square poster={selected.posterUrl} />
            )}
            {selected.viewerName} · {displayTime(selected.startedAt)}
          </p>
          <PlayFacts play={selected} />
          <Link className="btn" to="/watching" hash="history-heading">
            Open history
          </Link>
        </Modal>
      )}
    </section>
  )
}

export function HomeScreen({ discoveryReady, ...choice }: PeriodChoice & { discoveryReady: boolean }) {
  const f = useFeatures()
  const streams = useQuery({ ...streamsOptions, enabled: f.playback })
  const noServer = streams.data?.servers.length === 0
  const [wide] = useState(() => window.matchMedia?.("(min-width: 1200px)"))
  const [desktop, setDesktop] = useState(wide?.matches ?? false)
  useEffect(() => {
    const resize = (event: MediaQueryListEvent) => setDesktop(event.matches)
    wide?.addEventListener("change", resize)
    return () => wide?.removeEventListener("change", resize)
  }, [wide])
  return (
    <section className="catalog-workspace home">
      <Heading
        title="Home"
        description={f.recording && f.discover ? "What is playing, what the household played, and what is new." : ""}
      >
        {f.recording && (
          <Link className="home-more" to="/watching" hash="history-heading">
            History <Chevron />
          </Link>
        )}
      </Heading>
      {f.playback && !desktop && <NowPlaying />}
      {f.recentlyAdded && (!noServer || !f.playback) && <RecentlyAdded />}
      {f.recording && !noServer && <Plays {...choice} />}
      {f.discover && <NewAndTrending ready={discoveryReady} />}
      {f.playback && (desktop || f.recording) && (
        <div className="home-playback">
          {desktop && <NowPlaying limit={2} />}
          {f.recording && !noServer && <RecentlyPlayed />}
        </div>
      )}
    </section>
  )
}
