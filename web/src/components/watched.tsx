import { useFeatures } from "@/lib/groups"
import { useQuery } from "@tanstack/react-query"
import { AppLogo } from "@/components/app-logo"
import type { TitleRef } from "@/components/title-link"
import { Art } from "@/components/watch-states"
import { appPath } from "@/lib/app-path"
import { albumArt } from "@/lib/music"
import { titleKey, titleWatch, type TitlePlay, type TitleWatch } from "@/lib/titles"
import { useSessionGuard } from "@/lib/ui-hooks"
import { playPercent, isObserved, serverLabels, shortPlaysHidden } from "@/lib/watch"

const units = {
  movie: { disclosure: "Plays by date", one: "movie", many: "movies", unknown: "" },
  series: { disclosure: "Plays by episode", one: "episode", many: "episodes", unknown: "Episode total unknown" },
  artist: { disclosure: "Plays by album", one: "track", many: "tracks", unknown: "Track total unknown" },
} as const

function playedAt(value: string | null) {
  if (!value) return "Never"
  const date = new Date(value)
  if (Number.isNaN(date.getTime())) return "Unknown"
  const now = new Date()
  if (date.toDateString() === now.toDateString())
    return `Today, ${date.toLocaleTimeString(undefined, { hour: "2-digit", minute: "2-digit" })}`
  return date.toLocaleDateString(
    undefined,
    date.getFullYear() === now.getFullYear()
      ? { weekday: "short", day: "numeric", month: "short" }
      : { day: "numeric", month: "short", year: "numeric" }
  )
}
function clock(seconds: number) {
  const whole = Math.round(seconds)
  const h = Math.floor(whole / 3600)
  const m = String(Math.floor((whole % 3600) / 60)).padStart(2, "0")
  const s = String(whole % 60).padStart(2, "0")
  return `${h}:${m}:${s}`
}
function percent(play: TitlePlay) {
  return play.positionSeconds !== null && play.durationSeconds
    ? playPercent(play.positionSeconds, play.durationSeconds, play.source)
    : undefined
}
function episode(play: TitlePlay) {
  return play.seasonNumber !== null && play.episodeNumber !== null
    ? `S${play.seasonNumber} · E${play.episodeNumber}`
    : undefined
}
function count(n: number, one: string, many: string) {
  return `${n} ${n === 1 ? one : many}`
}

function PlayProgress({ play }: { play: TitlePlay }) {
  if (play.completed) return <span className="badge green">Completed</span>
  const share = percent(play)
  return share === undefined ? (
    <span className="muted">Progress unknown</span>
  ) : (
    <span>
      {isObserved(play.source) ? "Seen" : "Stopped"} at {share}%
    </span>
  )
}

type Viewer = TitleWatch["viewers"][number]
function viewerProgress(kind: TitleRef["kind"], viewer: Viewer, total: number | undefined) {
  const latest = viewer.latest
  if (kind === "movie") {
    if (viewer.completed) return { main: <span className="badge green">Completed</span> }
    const share = percent(latest)
    if (share === undefined) return { main: "Progress unknown", sub: "Duration unknown" }
    return {
      main: `${isObserved(latest.source) ? "Seen" : "Stopped"} at ${share}%`,
      sub: `${clock(latest.positionSeconds ?? 0)} of ${clock(latest.durationSeconds ?? 0)}`,
    }
  }
  const unit = units[kind]
  if (viewer.units === null) return { main: "Progress unknown", sub: episode(latest) && `Last ${episode(latest)}` }
  const done = kind === "series" ? "watched" : "played"
  const main =
    total === undefined
      ? `${count(viewer.units, unit.one, unit.many)} ${done}`
      : `${viewer.units} of ${count(total, unit.one, unit.many)}`
  if (total === undefined) return { main, sub: unit.unknown }
  if (kind === "artist") return { main, sub: count(viewer.plays, "track play", "track plays") }
  const at = episode(latest)
  const share = percent(latest)
  return {
    main,
    sub:
      at &&
      (viewer.units === 0 && share !== undefined
        ? `${isObserved(latest.source) ? "Seen" : "Stopped"} ${at} at ${share}%`
        : `On ${at}`),
  }
}

const albumUnknown = "Album unknown"

// Track plays grouped by album, albums in order of their latest play, Album unknown last.
function byAlbum(plays: TitlePlay[]) {
  const albums = new Map<string, TitlePlay[]>()
  for (const play of plays) {
    const album = play.album ?? albumUnknown
    albums.set(album, [...(albums.get(album) ?? []), play])
  }
  return [...albums].sort(([a], [b]) => Number(a === albumUnknown) - Number(b === albumUnknown))
}

type WatchedTitle = TitleRef & { artistName?: string }

function Disclosure({ title, plays }: { title: WatchedTitle; plays: TitlePlay[] }) {
  if (!plays.length) return null
  const { kind } = title
  if (kind === "artist")
    return (
      <details className="watched-units">
        <summary>{units.artist.disclosure}</summary>
        {byAlbum(plays).map(([album, tracks]) => (
          <div className="watched-album" key={album}>
            <h3>
              {album !== albumUnknown && title.artistName && (
                <Art
                  name={album}
                  square
                  small
                  poster={albumArt("unknown", album, title.foreignArtistId, title.artistName)}
                />
              )}
              {album}
            </h3>
            <ul>
              {tracks.map(play => (
                <li key={`${play.endedAt}:${play.title}`}>
                  <span>
                    <span className="watched-unit-name">{play.title ?? "Track unknown"}</span>
                    <span className="small muted">
                      {playedAt(play.endedAt)}
                      {play.source === "tautulli" && " · Tautulli import"}
                    </span>
                  </span>
                  <span className="muted">{count(play.plays, "play", "plays")}</span>
                </li>
              ))}
            </ul>
          </div>
        ))}
      </details>
    )
  return (
    <details className="watched-units">
      <summary>{units[kind].disclosure}</summary>
      <ul>
        {plays.map(play => (
          <li key={`${play.endedAt}:${play.viewerName}:${play.title}:${episode(play)}`}>
            <span className="watched-unit-name">
              {kind === "movie"
                ? playedAt(play.endedAt)
                : [episode(play) ?? "Episode unknown", play.title].filter(Boolean).join(" · ")}
            </span>
            <span>{play.viewerName}</span>
            <span className="muted">
              {kind === "movie" ? (
                <>
                  {new Date(play.startedAt).toLocaleTimeString(undefined, { hour: "2-digit", minute: "2-digit" })} to{" "}
                  {new Date(play.endedAt).toLocaleTimeString(undefined, { hour: "2-digit", minute: "2-digit" })}
                </>
              ) : (
                playedAt(play.endedAt)
              )}
              {play.source === "tautulli" && " · Tautulli import"}
            </span>
            <span>{play.plays > 1 ? count(play.plays, "play", "plays") : <PlayProgress play={play} />}</span>
          </li>
        ))}
      </ul>
    </details>
  )
}

// The column's name for assistive technology on a phone, where the rows stop being a table;
// the comp shows no label there, so it stays visually hidden.
function ColumnLabel({ children }: { children: string }) {
  return <span className="watched-label">{children}</span>
}

export function WatchedView({
  title,
  total,
  watch,
  pending = false,
  failed,
  onRetry,
}: {
  title: WatchedTitle
  total?: number
  watch?: TitleWatch
  pending?: boolean
  /** Why the plays did not load; set only when the read failed. */
  failed?: string
  onRetry?: () => void
}) {
  const { tautulli } = useFeatures()
  return (
    <section className="detail-section watched" aria-labelledby="watched-heading">
      <h2 id="watched-heading">{title.kind === "artist" ? "Played" : "Watched"}</h2>
      {failed ? (
        <div className="notice status-error" role="alert">
          <span>
            <strong>Plays did not load.</strong> {/[.!?]$/.test(failed) ? failed : `${failed}.`}
          </span>
          <button type="button" className="btn" onClick={onRetry}>
            Retry
          </button>
        </div>
      ) : pending || !watch ? (
        <div className="watched-skeleton" role="status" aria-label="Loading plays">
          <i />
          <i />
          <i />
        </div>
      ) : (
        <>
          <dl className="watched-summary">
            <div>
              <dt>Plays</dt>
              <dd>{watch.plays}</dd>
            </div>
            <div>
              <dt>Users</dt>
              <dd>{watch.viewers.length}</dd>
            </div>
            <div>
              <dt>Last played</dt>
              <dd>{playedAt(watch.lastPlayedAt)}</dd>
            </div>
          </dl>
          {watch.viewers.length === 0 ? (
            <div className="watched-empty">
              {watch.shortPlays > 0 ? (
                <p>{shortPlaysHidden(watch.shortPlays)}</p>
              ) : (
                <>
                  <p>No plays yet.</p>
                  <p className="small muted">
                    Recorded plays appear here.{tautulli && " Older Plex plays arrive with the Tautulli import."}
                  </p>
                </>
              )}
            </div>
          ) : (
            <table className="watched-table">
              <thead>
                <tr>
                  <th scope="col">User</th>
                  <th scope="col">Progress</th>
                  <th scope="col">Last played</th>
                  <th scope="col">Media server</th>
                </tr>
              </thead>
              <tbody>
                {watch.viewers.map(viewer => {
                  const progress = viewerProgress(title.kind, viewer, total)
                  return (
                    <tr key={viewer.key}>
                      <th scope="row">
                        <span className="avatar" aria-hidden="true">
                          {viewer.name.slice(0, 1).toUpperCase()}
                        </span>
                        <span>{viewer.name}</span>
                      </th>
                      <td>
                        <ColumnLabel>Progress</ColumnLabel>
                        <span className="watched-progress">{progress.main}</span>
                        {progress.sub && <span className="small muted">{progress.sub}</span>}
                      </td>
                      <td>
                        <ColumnLabel>Last played</ColumnLabel>
                        <span>{playedAt(viewer.latest.endedAt)}</span>
                        {viewer.latest.source === "tautulli" && <span className="small muted">Tautulli import</span>}
                      </td>
                      <td>
                        <ColumnLabel>Media server</ColumnLabel>
                        {viewer.servers.map(server => (
                          <span className="app-label" key={`${server.kind}:${server.name}`}>
                            <AppLogo kind={server.kind} />
                            <span>{server.name ?? serverLabels[server.kind]}</span>
                          </span>
                        ))}
                      </td>
                    </tr>
                  )
                })}
              </tbody>
            </table>
          )}
          <Disclosure title={title} plays={watch.units} />
          {watch.plays + watch.shortPlays > 0 && (
            <a
              className="tlink watched-history"
              href={appPath(`/watching?${new URLSearchParams({ title: titleKey(title) })}`)}
            >
              All plays in History
            </a>
          )}
        </>
      )}
    </section>
  )
}

export function Watched({ title, total }: { title: WatchedTitle; total?: number }) {
  const query = useQuery(titleWatch(title))
  useSessionGuard(query.error)
  return (
    <WatchedView
      title={title}
      total={total}
      watch={query.data}
      pending={query.isPending}
      failed={query.error?.message}
      onRetry={() => void query.refetch()}
    />
  )
}
