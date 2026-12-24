import { useFeatures } from "@/lib/groups"
import { useQuery, useQueryClient } from "@tanstack/react-query"
import { Link, useLocation, useNavigate, useRouter, useSearch } from "@tanstack/react-router"
import { useCallback, useEffect, useEffectEvent, useRef, useState } from "react"
import { StreamDetail, StreamingNow } from "@/components/now-playing"
import { PlayHistory } from "@/components/play-history"
import { Heading } from "@/components/ui-common"
import {
  resolveChoice,
  streamsOptions,
  useNow,
  type PlayFilters,
  type Stream,
  type StreamList,
  titleParts,
} from "@/lib/watch"

declare module "@tanstack/react-router" {
  interface HistoryState {
    fromPlayingList?: boolean
    fromHomeStream?: boolean
    expandedPlay?: number
  }
}

type MissingStream = { id: string; title: string; connectionId?: string }

function streamNotice({ id, title, connectionId }: MissingStream, report?: StreamList) {
  if (report?.items.some(item => item.id === id)) return `${title} is listed again in current streams.`
  const answered = connectionId
    ? report?.servers.find(item => item.connectionId === connectionId)?.available
    : report?.servers.every(item => item.available)
  return answered
    ? `${title} is no longer listed in current streams.`
    : `${title} is missing from the latest report. Playback status is unknown.`
}

export function WatchingScreen() {
  const { recording } = useFeatures()
  const router = useRouter()
  const search = useSearch({ from: "/watching" })
  const navigate = useNavigate({ from: "/watching" })
  const hash = useLocation({ select: location => location.hash })
  const streams = useQuery(streamsOptions)
  const queryClient = useQueryClient()
  const now = useNow()
  const stream = streams.data?.items.find(item => item.id === search.stream)
  const jellyfin = streams.data?.servers.some(s => s.kind === "jellyfin")
  const emby = streams.data?.servers.some(s => s.kind === "emby")
  const providers = [jellyfin && "Jellyfin", emby && "Emby"].filter(Boolean).join(" and ")
  const filters: PlayFilters = {
    viewer: search.viewer,
    person: search.person,
    server: search.server,
    type: search.type,
    range: search.range ?? "30d",
    title: search.title,
    q: search.q,
    short: search.short ?? false,
  }
  const fromHome = useLocation({ select: location => location.state.fromHomeStream })
  const listEntry = useRef<string>(undefined)
  const lastDetail = useRef<Stream>(undefined)
  const [missing, setMissing] = useState<MissingStream>()
  const notice = useRef<HTMLDivElement>(null)
  useEffect(() => {
    if (!search.stream || stream) {
      lastDetail.current = stream
      if (stream) setMissing(undefined)
      return
    }
    if (!streams.isSuccess || streams.isFetching) return
    const last = lastDetail.current
    setMissing(
      last?.id === search.stream
        ? { id: last.id, title: titleParts(last).name, connectionId: last.connectionId }
        : { id: search.stream, title: "This stream" }
    )
    void navigate({
      search: previous => ({ ...previous, stream: undefined }),
      replace: true,
      hash: true,
      state: true,
      resetScroll: false,
      hashScrollIntoView: false,
    })
  }, [search.stream, stream, streams.isSuccess, streams.isFetching, navigate])
  useEffect(() => {
    if (missing && document.activeElement === document.body) {
      notice.current?.focus({ preventScroll: true })
      notice.current?.scrollIntoView?.({ block: "nearest" })
    }
  }, [missing])
  const previousStream = useRef<string>(undefined)
  // Dismissing a notice is not a navigation back to the History fragment.
  const lostSelection = useEffectEvent((id: string) => missing?.id === id)
  useEffect(() => {
    const previous = previousStream.current
    previousStream.current = search.stream
    if (previous && lostSelection(previous)) return
    if (previous && !search.stream && (!hash || listEntry.current === router.history.location.state.__TSR_key)) {
      const card = document.getElementById(`stream-${previous}`)
      card?.focus({ preventScroll: true })
      card?.scrollIntoView?.({ block: "nearest" })
    } else if (hash === "history-heading" && !document.activeElement?.closest(".history-filters")) {
      const heading = document.getElementById(hash)
      heading?.focus({ preventScroll: true })
      heading?.scrollIntoView?.({ block: "start" })
    }
  }, [search.stream, hash, router])
  const select = useCallback(
    (id?: string) => {
      if (!id && (fromHome || router.state.location.state.fromPlayingList)) return router.history.back()
      if (!search.stream) listEntry.current = router.history.location.state.__TSR_key
      void navigate({
        search: previous => ({ ...previous, stream: id }),
        replace: !!search.stream,
        state: search.stream ? true : previous => ({ fromPlayingList: true, expandedPlay: previous.expandedPlay }),
      })
    },
    [navigate, router, search.stream, fromHome]
  )
  const change = useCallback(
    (next: Partial<PlayFilters>) =>
      void navigate({
        search: previous => {
          const merged = { ...previous, ...next }
          return {
            ...merged,
            range: merged.range === "30d" ? undefined : merged.range,
            short: merged.short ? true : undefined,
          }
        },
        replace: true,
        hash: "history-heading",
        state: previous => ({ expandedPlay: previous.expandedPlay }),
        hashScrollIntoView: false,
        resetScroll: false,
      }),
    [navigate]
  )
  const viewerPlays = (viewer: number) =>
    void resolveChoice(queryClient, viewer).then(
      choice =>
        navigate({
          search: previous => ({ ...previous, ...choice, stream: undefined }),
          hash: "history-heading",
          replace: true,
        }),
      () => undefined
    )
  return (
    <div className={`watching${stream ? " has-detail" : ""}`}>
      <Heading
        title="Playing"
        description={
          !recording
            ? "Current streams."
            : providers
              ? `For ${providers}, plays come from selected libraries and the profiles each connection covers. A play counts as completed at 90% verified progress.${
                  jellyfin ? " Jellyfin play duration can be partial or unknown." : ""
                }${emby ? " Emby reports reliable positions only while paused. Play duration stays unknown." : ""}`
              : "Current streams and recorded plays."
        }
      >
        {recording && (
          <Link className="btn" to="/watching" search={search} state={true} replace={!!stream} hash="history-heading">
            History ↓
          </Link>
        )}
      </Heading>
      <div className="watching-main">
        {missing && !stream && (
          <div className="notice watch-notice" role="status" tabIndex={-1} ref={notice}>
            <span>{streamNotice(missing, streams.data)}</span>
            {fromHome && (
              <button type="button" className="btn" onClick={() => router.history.back()}>
                Home
              </button>
            )}
            <button
              type="button"
              className="btn"
              onClick={() => {
                setMissing(undefined)
                document.getElementById("streaming-now")?.focus()
              }}
            >
              Dismiss
            </button>
          </div>
        )}
        <StreamingNow selected={search.stream} now={now} onSelect={select} />
      </div>
      {stream && (
        <StreamDetail
          key={stream.id}
          stream={stream}
          now={now}
          fromHome={fromHome}
          onClose={() => select(undefined)}
          onViewerPlays={viewerPlays}
        />
      )}
      {recording && <PlayHistory filters={filters} onChange={change} />}
    </div>
  )
}
