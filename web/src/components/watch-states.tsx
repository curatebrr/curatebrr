import { useOutsideSources } from "@/lib/outside-sources"
import { useQuery, useQueryClient } from "@tanstack/react-query"
import { Link } from "@tanstack/react-router"
import { AlertTriangle, Search } from "lucide-react"
import { Children, type ReactNode, useEffect, useRef, useState } from "react"
import { z } from "zod"
import { TitleLink } from "@/components/title-link"
import { artistArt } from "@/lib/music"
import { type StatsSearch, type WatchStats, titleOf } from "@/lib/stats"
import { connectionOptions } from "@/lib/connections"
import { apiRequest } from "@/lib/ui-api"
import { artTone, initials, localTime, type titleParts } from "@/lib/watch"

// A state takes the place of the thing it explains, at that thing's size.

export function QuietLine({ children }: { children: ReactNode }) {
  return <p className="watch-quiet">{children}</p>
}

export function EmptyBlock({ title, children }: { title: string; children: ReactNode }) {
  return (
    <div className="watch-empty">
      <h3>{title}</h3>
      {children}
    </div>
  )
}

export function NoMediaServer({ children }: { children?: ReactNode }) {
  return (
    <EmptyBlock title="Connect a media server to see what is playing">
      <p>curatebrr reads streams and plays from each media server you connect.{children && <> {children}</>}</p>
      <Link className="btn" to="/connections">
        Open Connections
      </Link>
    </EmptyBlock>
  )
}

export function ServerNotAnswering({
  name,
  failedAt,
  others,
  retry,
}: {
  name: string
  failedAt: string | null
  others: string[]
  retry: string
}) {
  return (
    <div className="notice watch-notice" role="status">
      <AlertTriangle className="icon" aria-hidden="true" />
      <span>
        {name} did not answer{failedAt ? ` at ${localTime(failedAt)}` : ""}. Its streams are missing until it does.
        {others.length > 0 && ` ${new Intl.ListFormat("en").format(others)} streams still show.`} {retry}
      </span>
    </div>
  )
}

export function LiveLost({ lostAt }: { lostAt: number }) {
  return (
    <div className="notice watch-notice" role="status">
      <AlertTriangle className="icon" aria-hidden="true" />
      <span>
        Live updates lost at {localTime(new Date(lostAt).toISOString())}. These streams may have changed. curatebrr
        reconnects on its own.{" "}
        <button type="button" className="linkbutton" onClick={() => window.location.reload()}>
          Reload now
        </button>
      </span>
    </div>
  )
}

export function FailedNotice({ children, retry }: { children: ReactNode; retry: () => unknown }) {
  return (
    <div className="notice status-error watch-notice" role="alert">
      {children}{" "}
      <button type="button" className="linkbutton" onClick={() => void retry()}>
        Retry
      </button>
    </div>
  )
}

// The viewer filter's own reads. A list the filter could not read shows with a retry, and the
// filter keeps every choice it can still offer.
export function ChoicesNotice({
  viewers,
  people,
  className,
}: {
  viewers: ChoicesRead
  people: ChoicesRead
  className?: string
}) {
  const failed = [viewers, people].filter(read => read.error && read.data === undefined)
  if (failed.length === 0) return null
  const text =
    failed.length === 2
      ? "Users and people could not be read."
      : failed[0] === viewers
        ? "Users could not be read."
        : "People could not be read, so joined users are listed one by one."
  return (
    <div className={className}>
      <FailedNotice retry={() => Promise.all(failed.map(read => read.refetch()))}>{text}</FailedNotice>
    </div>
  )
}
type ChoicesRead = { error: unknown; data: unknown; refetch: () => Promise<unknown> }

const importSchema = z.object({ status: z.string(), rowsRead: z.number(), total: z.number(), cutoff: z.string() })
function ImportNotice({ id }: { id: string }) {
  const query = useQuery({
    queryKey: ["tautulli", id, "history"],
    queryFn: async () =>
      importSchema.parse(await (await apiRequest(`/api/watch/tautulli/${encodeURIComponent(id)}`)).json()),
    refetchInterval: state => (state.state.data?.status === "running" ? 5000 : false),
  })
  const progress = query.data
  const client = useQueryClient()
  const seen = useRef<number>(undefined)
  // Each page an import adds while the notice is open holds plays Play stats counts.
  useEffect(() => {
    if (progress === undefined || seen.current === progress.rowsRead) return
    void client.invalidateQueries({ queryKey: ["stats"] })
    seen.current = progress.rowsRead
  }, [client, progress])
  if (!progress || (progress.status !== "running" && progress.status !== "error")) return null
  const rows = `${progress.rowsRead.toLocaleString()} of ${progress.total.toLocaleString()} rows`
  const cutoff = progress.cutoff
    ? new Date(progress.cutoff).toLocaleDateString(undefined, { weekday: "short", day: "numeric", month: "short" })
    : ""
  return progress.status === "running" ? (
    <div className="notice watch-notice" role="status">
      Importing Plex history from Tautulli. {rows}.
      {cutoff && ` Plays before ${cutoff} stay incomplete until it finishes.`}{" "}
      <Link to="/connections">Connections</Link>
    </div>
  ) : (
    <div className="notice status-error watch-notice" role="status">
      Import paused. {rows} are in. <Link to="/connections">Resume import in Connections</Link>
    </div>
  )
}

// A running or paused Tautulli import, at the top of the card whose plays it is still filling.
export function ImportNotices({ className }: { className: string }) {
  const connections = useQuery(connectionOptions)
  return connections.data
    ?.filter(connection => connection.kind === "tautulli")
    .map(connection => (
      <div key={connection.id} className={className}>
        <ImportNotice id={connection.id} />
      </div>
    ))
}

export function RowSkeletons() {
  return (
    <div aria-hidden="true">
      {[0, 1, 2, 3].map(key => (
        <div key={key} className="history-row skeleton">
          <span className="skel-lines">
            <i />
          </span>
          <span className="watch-art skel small" />
          <span className="skel-lines">
            <i />
            <i />
          </span>
        </div>
      ))}
    </div>
  )
}

export function Avatar({ name }: { name: string }) {
  return (
    <span className="watch-avatar" aria-hidden="true">
      {initials(name)}
    </span>
  )
}

export function Art({
  name,
  square,
  small,
  poster: source,
}: {
  name: string
  square?: boolean
  small?: boolean
  poster?: string | null
}) {
  const [failed, setFailed] = useState<string>()
  const poster = useOutsideSources().image(source)
  const style = `watch-art${square ? " square" : ""}${small ? " small" : ""}`
  if (poster && poster !== failed)
    return <img className={style} src={poster} alt="" loading="lazy" onError={() => setFailed(poster)} />
  return (
    <span className={`${style} art-${artTone(name)}`} aria-hidden="true">
      {!small && Array.from(name)[0]}
    </span>
  )
}

export function Unknown({ children }: { children: ReactNode }) {
  return <span className="unknown-value">{children}</span>
}

// Segments keep each value whole, so a line breaks only after a dot separator.
export function Segments({ children }: { children: ReactNode }) {
  return Children.map(Children.toArray(children), (child, index) => (
    <>
      {index > 0 && (
        <>
          <span className="dotsep">·</span>
          <wbr />
        </>
      )}
      <span className="seg">{child}</span>
    </>
  ))
}

type TitleParts = ReturnType<typeof titleParts>

export function TitleName({ title, className }: { title: TitleParts; className?: string }) {
  return title.link && title.linkOn === "name" ? (
    <TitleLink title={title.link} className={className ? `${className} tlink` : "tlink"}>
      {title.name}
    </TitleLink>
  ) : (
    <span className={className}>{title.name}</span>
  )
}

export function TitleDetail({ title }: { title: TitleParts }) {
  return title.link && title.linkOn === "detail" ? (
    <TitleLink title={title.link} className="tlink">
      {title.detail}
    </TitleLink>
  ) : (
    title.detail
  )
}

export function StatsArt({ row }: { row: WatchStats["topTitles"][number] }) {
  const artist = row.mediaType === "track"
  return (
    <Art
      name={titleOf(row).name}
      small
      square={artist}
      poster={artist ? artistArt(row.artistId, row.name) : undefined}
    />
  )
}

export function StatsTitle({
  row,
  filters: { period = "30d", viewer, person },
  compact = false,
}: {
  row: WatchStats["topTitles"][number]
  filters: StatsSearch
  compact?: boolean
}) {
  const className = compact ? "stats-name" : ""
  const parts = titleOf(row)
  if (!parts.link && row.mediaType === "track" && row.name?.trim() && Array.from(row.name).length <= 200) {
    return (
      <Link
        className={`tlink ${className} history-match`}
        to="/watching"
        hash="history-heading"
        search={{ q: row.name, type: "track", range: period === "1y" ? "all" : period, viewer, person }}
        aria-label={`Search ${period === "1y" ? "all " : ""}music history for ${row.name}`}
      >
        {row.name}
        <span>
          <Search className="icon" />
          <span className={compact && period !== "1y" ? "sr-only" : undefined}>
            {period === "1y" ? "Search all history" : "Search history"}
          </span>
        </span>
      </Link>
    )
  }
  return parts.link ? (
    <TitleLink title={parts.link} className={`tlink ${className}`}>
      {parts.name}
    </TitleLink>
  ) : (
    <span className={className}>{parts.name}</span>
  )
}
