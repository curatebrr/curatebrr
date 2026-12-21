import { useFeatures } from "@/lib/groups"
import { useOutsideSources } from "@/lib/outside-sources"
import { useQuery } from "@tanstack/react-query"
import { ChevronLeft, ChevronRight, Loader, Pause, Play as PlayIcon, X } from "lucide-react"
import { useEffect, useRef, type ReactNode } from "react"
import { AppLogo } from "@/components/app-logo"
import { TitleLink } from "@/components/title-link"
import {
  Art,
  Avatar,
  FailedNotice,
  LiveLost,
  NoMediaServer,
  QuietLine,
  Segments,
  ServerNotAnswering,
  TitleDetail,
  TitleName,
  Unknown,
} from "@/components/watch-states"
import { useSessionGuard } from "@/lib/ui-hooks"
import {
  clock,
  isObserved,
  localTime,
  playMethodLabels,
  positionOf,
  serverLabels,
  span,
  startedLabel,
  streamPosition,
  streamsOptions,
  titleParts,
  useLive,
  streamSummary,
  type Stream,
} from "@/lib/watch"

const stateLabels = { playing: "Playing", paused: "Paused", buffering: "Buffering" }

function StateLabel({ state }: { state: Stream["state"] }) {
  if (state === null)
    return (
      <span className="stream-state">
        <Unknown>State unknown</Unknown>
      </span>
    )
  const Icon = state === "playing" ? PlayIcon : state === "paused" ? Pause : Loader
  return (
    <span className={`stream-state ${state}`}>
      <Icon className="icon" aria-hidden="true" />
      {stateLabels[state]}
    </span>
  )
}

function Bar({ value, total, tone }: { value: number | null; total: number | null; tone?: string }) {
  if (value === null || total === null || total <= 0) return <div className="watch-bar unknown" aria-hidden="true" />
  return (
    <div className={`watch-bar${tone ? ` ${tone}` : ""}`} aria-hidden="true">
      <i style={{ width: `${Math.min(100, (value / total) * 100)}%` }} />
    </div>
  )
}

function MetaLine({ stream }: { stream: Stream }) {
  return (
    <span className="watch-meta">
      <Segments>
        {stream.playMethod ? (
          <span className={stream.playMethod === "transcode" ? "em" : undefined}>
            {playMethodLabels[stream.playMethod] ?? stream.playMethod}
          </span>
        ) : (
          <Unknown>Play method unknown</Unknown>
        )}
        {stream.player ?? <Unknown>Player unknown</Unknown>}
        {(stream.platform === null || stream.platform !== stream.player) &&
          (stream.platform ?? <Unknown>Platform unknown</Unknown>)}
        {stream.streamLocation === "local" ? (
          "Local"
        ) : stream.streamLocation === "remote" ? (
          "Remote"
        ) : (
          <Unknown>Location unknown</Unknown>
        )}
      </Segments>
    </span>
  )
}

function Position({ stream, now }: { stream: Stream; now: number }) {
  const position = streamPosition(stream, now)
  return (
    <span>
      {position === null ? "Unknown" : clock(position)} /{" "}
      {stream.durationSeconds === null ? "Unknown" : clock(stream.durationSeconds)}
    </span>
  )
}

// Viewer and media server, progress, then play method · player · platform · location.
export function StreamBody({ stream, now }: { stream: Stream; now: number }) {
  return (
    <div className="stream-body">
      <div className="stream-who">
        <span className="watch-who">
          <Avatar name={stream.viewerName} />
          <span>{stream.viewerName}</span>
        </span>
        <span className="watch-app">
          <AppLogo kind={stream.serverKind} size={14} />
          <span>{serverLabels[stream.serverKind]}</span>
        </span>
      </div>
      <div className="stream-progress">
        <div className="row">
          <StateLabel state={stream.state} />
          <Position stream={stream} now={now} />
        </div>
        <Bar
          value={streamPosition(stream, now)}
          total={stream.durationSeconds}
          tone={stream.state === "paused" ? "paused" : stream.state === "buffering" ? "buffer" : undefined}
        />
      </div>
      <MetaLine stream={stream} />
    </div>
  )
}

function StreamCard({
  stream,
  now,
  selected,
  onSelect,
}: {
  stream: Stream
  now: number
  selected: boolean
  onSelect: () => void
}) {
  const title = titleParts(stream)
  const poster = useOutsideSources().image(stream.posterUrl)
  return (
    <article className={`stream-card${selected ? " selected" : ""}`} aria-current={selected || undefined}>
      {poster && <img className="home-stage-backdrop" src={poster} alt="" />}
      <Art poster={stream.posterUrl} name={title.name} square={stream.mediaType === "track"} />
      <div className="stream-text">
        <TitleName title={title} className="stream-title" />
        <span className="stream-sub">
          <TitleDetail title={title} />
        </span>
        <StreamBody stream={stream} now={now} />
      </div>
      <button
        type="button"
        className="stream-open"
        id={`stream-${stream.id}`}
        aria-label={`Open stream details for ${title.name}, ${stream.viewerName}`}
        aria-expanded={selected}
        onClick={onSelect}
      >
        <span>
          Stream details <ChevronRight className="icon" />
        </span>
      </button>
    </article>
  )
}

function Field({ label, children }: { label: string; children: ReactNode }) {
  return (
    <>
      <dt>{label}</dt>
      <dd>{children}</dd>
    </>
  )
}

export function StreamDetail({
  stream,
  now,
  fromHome,
  onClose,
  onViewerPlays,
}: {
  stream: Stream
  now: number
  fromHome?: boolean
  onClose: () => void
  onViewerPlays: (viewerId: number) => void
}) {
  const title = titleParts(stream)
  const { recording } = useFeatures()
  const ref = useRef<HTMLElement>(null)
  const position = streamPosition(stream, now)
  useEffect(() => {
    ref.current?.focus({ preventScroll: true })
  }, [])
  useEffect(() => {
    function closeOnEscape(event: KeyboardEvent) {
      if (event.key === "Escape" && !event.defaultPrevented) onClose()
    }
    document.addEventListener("keydown", closeOnEscape)
    return () => document.removeEventListener("keydown", closeOnEscape)
  }, [onClose])
  return (
    <aside className="stream-detail" aria-label={`Stream: ${title.name}`} tabIndex={-1} ref={ref}>
      <div className="slide-header">
        <span className="muted desktop-only">Playing / Stream</span>
        <button type="button" className="btn phone-only" onClick={onClose}>
          <ChevronLeft className="icon" />
          {fromHome ? "Home" : "Playing"}
        </button>
        <button type="button" className="btn ghost desktop-only" aria-label="Close stream details" onClick={onClose}>
          <X className="icon" />
        </button>
      </div>
      <div className="stream-hero">
        <Art poster={stream.posterUrl} name={title.name} square={stream.mediaType === "track"} />
        <div>
          <h2>
            <TitleName title={title} />
          </h2>
          <p className="muted">
            <TitleDetail title={title} />
          </p>
          <StateLabel state={stream.state} />
        </div>
      </div>
      <dl className="watch-kv">
        <Field label="User">
          <span className="watch-who">
            <Avatar name={stream.viewerName} />
            <span>{stream.viewerName}</span>
          </span>
        </Field>
        <Field label="Media server">
          <span className="watch-app">
            <AppLogo kind={stream.serverKind} size={14} />
            <span>{stream.serverName}</span>
          </span>
        </Field>
        <Field label={isObserved(stream.recordedBy) ? "First seen" : "Started"}>
          {stream.startedAt ? startedLabel(stream.startedAt) : "Unknown"}
        </Field>
        <Field label="Position">
          {positionOf(position, stream.durationSeconds, stream.recordedBy)}
          <Bar
            value={position}
            total={stream.durationSeconds}
            tone={stream.state === "paused" ? "paused" : stream.state === "buffering" ? "buffer" : undefined}
          />
        </Field>
        <Field label="Paused time">
          {stream.pausedSeconds === null ? "Unknown" : span(stream.pausedSeconds)}
          {stream.state === "paused" ? ", paused now" : ""}
        </Field>
        <Field label="Play method">
          {stream.playMethod ? (
            <span className={stream.playMethod === "transcode" ? "em" : undefined}>
              {playMethodLabels[stream.playMethod] ?? stream.playMethod}
            </span>
          ) : (
            "Unknown"
          )}
        </Field>
        <Field label="Player">{stream.player ?? "Unknown"}</Field>
        <Field label="Platform">{stream.platform ?? "Unknown"}</Field>
        <Field label="Location">
          {stream.streamLocation === "local" ? "Local" : stream.streamLocation === "remote" ? "Remote" : "Unknown"}
          {stream.clientIp && <span className="watch-meta mono">{stream.clientIp}</span>}
        </Field>
        {recording && (
          <Field label="Recorded by">
            {stream.recordedBy === "recorder"
              ? "curatebrr Plex recorder"
              : `${serverLabels[stream.serverKind]} sessions`}
            <span className="watch-meta">
              {isObserved(stream.recordedBy) ? "Saved when first seen" : "Becomes a play when the stream ends"}
            </span>
          </Field>
        )}
      </dl>
      <div className="watch-actions">
        {title.link && (
          <TitleLink title={title.link} className="btn">
            {title.linkOn === "detail" ? "Open artist page" : "Open title page"}
          </TitleLink>
        )}
        {recording && stream.viewerId !== null && (
          <button type="button" className="btn" onClick={() => onViewerPlays(stream.viewerId as number)}>
            Plays by {stream.viewerName}
          </button>
        )}
      </div>
    </aside>
  )
}

export function StreamingNow({
  selected,
  now,
  onSelect,
}: {
  selected?: string
  now: number
  onSelect: (id?: string) => void
}) {
  const query = useQuery(streamsOptions)
  useSessionGuard(query.error)
  const live = useLive()
  const list = query.data
  const stale = !live.connected && live.lostAt !== undefined
  const available = list?.servers.filter(server => server.available).map(server => serverLabels[server.kind]) ?? []
  const kinds = [...new Set(list?.servers.map(server => serverLabels[server.kind]))]
  const heading =
    stale && live.lostAt ? `As of ${localTime(new Date(live.lostAt).toISOString())}` : list ? streamSummary(list) : ""
  return (
    <section className={`streaming-now${stale ? " stale" : ""}`} aria-labelledby="streaming-now">
      <div className="watch-head">
        <h2 id="streaming-now" tabIndex={-1}>
          Streaming now
          {heading && <span>{heading}</span>}
        </h2>
      </div>
      {stale && live.lostAt && <LiveLost lostAt={live.lostAt} />}
      {query.isPending ? (
        <QuietLine>Checking current streams…</QuietLine>
      ) : query.error && !list ? (
        <FailedNotice retry={query.refetch}>Streams could not be read.</FailedNotice>
      ) : list && list.servers.length === 0 ? (
        <NoMediaServer />
      ) : (
        list && (
          <>
            {list.servers
              .filter(server => !server.available)
              .map(server => (
                <ServerNotAnswering
                  key={server.connectionId}
                  name={server.name}
                  failedAt={server.failedAt}
                  others={[...new Set(available)]}
                  retry={
                    server.kind === "silo"
                      ? "curatebrr asks Silo again in 5 seconds."
                      : `curatebrr asks ${serverLabels[server.kind]} again on its next poll.`
                  }
                />
              ))}
            {list.items.length === 0 && list.count === 0 && (
              <QuietLine>
                Nothing is playing on {new Intl.ListFormat("en", { type: "disjunction" }).format(kinds)}. Streams show
                here as they start.
              </QuietLine>
            )}
            {list.items.length > 0 && (
              <div className="watch-grid">
                {list.items.map(item => (
                  <StreamCard
                    key={item.id}
                    stream={item}
                    now={now}
                    selected={item.id === selected}
                    onSelect={() => onSelect(item.id === selected ? undefined : item.id)}
                  />
                ))}
              </div>
            )}
          </>
        )
      )}
    </section>
  )
}
