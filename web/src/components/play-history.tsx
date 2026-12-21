import { useInfiniteQuery, useQueryClient } from "@tanstack/react-query"
import { useLocation, useNavigate } from "@tanstack/react-router"
import { Check, ChevronDown, ChevronRight, Filter, Search, X } from "lucide-react"
import { Fragment, useRef, useEffect, useId, useState, type ReactNode } from "react"
import { PlayFacts } from "@/components/play-facts"

import {
  Art,
  Avatar,
  EmptyBlock,
  ChoicesNotice,
  FailedNotice,
  ImportNotices,
  RowSkeletons,
  Segments,
  TitleDetail,
  TitleName,
  Unknown,
} from "@/components/watch-states"
import { useSessionGuard } from "@/lib/ui-hooks"
import {
  dateRanges,
  dayLabel,
  localTime,
  mediaTypeLabels,
  resolveChoice,
  shortPlaysHidden,
  playDay,
  playMethodLabels,
  playsOptions,
  playPercent,
  rangeLabels,
  isObserved,
  serverLabels,
  span,
  titleParts,
  viewerChoice,
  useViewerChoices,
  viewerValue,
  type Play,
  type PlayDay,
  type PlayFilters,
} from "@/lib/watch"

export function Result({ play }: { play: Play }) {
  if (play.completed)
    return (
      <span className="completion">
        <span className="badge green">
          <Check className="icon" aria-hidden="true" />
          <span>Completed</span>
        </span>
        <span className="watch-meta">
          {isObserved(play.source) ? "Last seen" : "Ended"}{" "}
          {play.endPositionSeconds !== null && play.durationSeconds
            ? `at ${playPercent(play.endPositionSeconds, play.durationSeconds, play.source)}%`
            : "· Position unknown"}
        </span>
      </span>
    )
  if (play.endPositionSeconds !== null && play.durationSeconds)
    return (
      <span className="watch-meta">
        {isObserved(play.source) ? "Seen" : "Stopped"} at{" "}
        {playPercent(play.endPositionSeconds, play.durationSeconds, play.source)}%
      </span>
    )
  return <span className="badge gray">Unknown</span>
}

function playTiming(play: Play) {
  return (
    <>
      <span>{play.watchedSeconds === null ? "Play duration unknown" : `${span(play.watchedSeconds)} played`}</span>{" "}
      <span className="muted">
        {play.durationSeconds === null ? "Runtime unknown" : `${span(play.durationSeconds)} runtime`}
      </span>
    </>
  )
}

function method(play: Play): ReactNode {
  if (!play.playMethod) return <Unknown>Unknown</Unknown>
  const label = playMethodLabels[play.playMethod] ?? play.playMethod
  return play.playMethod === "transcode" ? <span className="em">{label}</span> : label
}

function PlayRow({
  play,
  open,
  onToggle,
  onViewer,
}: {
  play: Play
  open: boolean
  onToggle: () => void
  onViewer: (id: number) => void
}) {
  const title = titleParts(play)
  const bodyId = useId()
  const row = useRef<HTMLDivElement>(null)
  useEffect(() => {
    if (!open) return
    row.current?.scrollIntoView?.({ block: "nearest" })
  }, [open])
  useEffect(() => {
    if (!open) return
    const element = row.current
    function collapse(event: KeyboardEvent) {
      if (event.key !== "Escape" || event.defaultPrevented || !element?.contains(document.activeElement)) return
      event.preventDefault()
      onToggle()
      element.querySelector<HTMLButtonElement>(".history-open")?.focus()
    }
    document.addEventListener("keydown", collapse, true)
    return () => document.removeEventListener("keydown", collapse, true)
  }, [open, onToggle])
  const watchedBar =
    play.watchedSeconds !== null && play.durationSeconds ? (
      <div className={`watch-bar ${play.completed ? "done" : "paused"}`} aria-hidden="true">
        <i style={{ width: `${Math.min(100, (play.watchedSeconds / play.durationSeconds) * 100)}%` }} />
      </div>
    ) : (
      <div className="watch-bar unknown" aria-hidden="true" />
    )
  return (
    <div ref={row} className={`history-item${open ? " open" : ""}`}>
      <div className="history-row">
        <span className="history-time">
          {localTime(play.startedAt)}
          <span className="watch-meta">
            {isObserved(play.source) ? "Last seen" : "to"} {localTime(play.endedAt)}
          </span>
        </span>
        <div className="history-cell-title">
          <Art poster={play.posterUrl} name={title.name} square={play.mediaType === "track"} small />
          <span className="history-text">
            <span className="history-subject">
              <TitleName title={title} className="history-title" />
              <span className="stream-sub">
                <TitleDetail title={title} />
              </span>
            </span>
            <span className="stream-sub phone-only">
              <Segments>
                {play.viewerName}
                {method(play)}
              </Segments>
              <span className="play-timing">{playTiming(play)}</span>
            </span>
          </span>
        </div>
        <span className="desktop-only watch-who">
          <Avatar name={play.viewerName} />
          <span>{play.viewerName}</span>
        </span>
        <span className="desktop-only history-watched">
          <span className="play-timing">{playTiming(play)}</span>
          {watchedBar}
        </span>
        <span className="desktop-only seg">{method(play)}</span>
        <span className="history-result">
          <Result play={play} />
        </span>
        <button
          type="button"
          className="history-open"
          aria-expanded={open}
          aria-controls={bodyId}
          aria-label={`${open ? "Close" : "Open"} play of ${title.name} by ${play.viewerName}`}
          onClick={onToggle}
        >
          {open ? <ChevronDown className="icon" /> : <ChevronRight className="icon" />}
        </button>
      </div>
      {play.completed &&
        !isObserved(play.source) &&
        play.endPositionSeconds !== null &&
        play.durationSeconds !== null &&
        play.endPositionSeconds < play.durationSeconds * 0.9 && (
          <p className="position-note">
            {play.source === "recorder"
              ? "The Plex recorder"
              : play.source === "tautulli"
                ? "Tautulli"
                : serverLabels[play.serverKind]}{" "}
            marked this play complete. The last position is below 90%.
          </p>
        )}
      {open && <PlayFacts play={play} bodyId={bodyId} onViewer={onViewer} />}
    </div>
  )
}

function dayTotal(day: PlayDay | undefined) {
  if (!day) return ""
  const plays = `${day.plays.toLocaleString()} ${day.plays === 1 ? "play" : "plays"}`
  if (day.unknownWatched === day.plays) return `${plays} · duration unknown`
  return `${plays} · ${span(day.watchedSeconds)}${day.unknownWatched ? " known" : ""}`
}

function Select({
  label,
  value,
  onChange,
  options,
  pending,
}: {
  label: string
  value: string
  onChange: (value: string) => void
  options: [string, string][]
  pending?: boolean
}) {
  const id = useId()
  return (
    <span className="watch-field">
      <label htmlFor={id}>{label}</label>
      <select id={id} disabled={pending} value={value} onChange={event => onChange(event.target.value)}>
        {options.map(([option, name]) => (
          <option key={option} value={option}>
            {name}
          </option>
        ))}
      </select>
    </span>
  )
}

export function PlayHistory({
  filters,
  onChange,
}: {
  filters: PlayFilters
  onChange: (next: Partial<PlayFilters>) => void
}) {
  const query = useInfiniteQuery(playsOptions(filters))
  useSessionGuard(query.error)
  const queryClient = useQueryClient()
  const open = useLocation({ select: location => location.state.expandedPlay })
  const navigate = useNavigate({ from: "/watching" })
  const setOpen = (expandedPlay?: number) =>
    void navigate({
      replace: true,
      resetScroll: false,
      hashScrollIntoView: false,
      search: true,
      hash: true,
      state: previous => ({ ...previous, expandedPlay }),
    })
  const [filtersOpen, setFiltersOpen] = useState(false)
  const [search, setSearch] = useState(filters.q ?? "")
  const searchId = useId()
  const [searchFor, setSearchFor] = useState(filters.q)
  if (searchFor !== filters.q) {
    setSearchFor(filters.q)
    setSearch(filters.q ?? "")
  }
  useEffect(() => {
    if (search === (filters.q ?? "")) return
    const timer = window.setTimeout(() => onChange({ q: search || undefined }), 300)
    return () => window.clearTimeout(timer)
  }, [search, filters.q, onChange])
  const pages = query.data?.pages ?? []
  const plays = pages.flatMap(page => page.items)
  const first = pages[0]
  const days = new Map(pages.flatMap(page => page.days).map(day => [day.date, day]))
  const chosen = viewerValue(filters)
  const { viewers, people, pending, options, names } = useViewerChoices(chosen, plays[0]?.viewerName)
  const activeFilters = [
    filters.viewer,
    filters.person,
    filters.server,
    filters.type,
    filters.title,
    filters.q,
    filters.range !== "30d",
  ].filter(Boolean).length
  const filtered = activeFilters > 0
  const shortPlays = first?.shortPlays ?? 0
  const viewerName = chosen ? names.get(chosen) : undefined
  const describe: [string, boolean][] = [
    [
      first?.total === null || first?.total === undefined
        ? "Counting plays"
        : `${first.total.toLocaleString()} ${first.total === 1 ? "play" : "plays"}`,
      false,
    ],
    ...[viewerName, filters.server && serverLabels[filters.server], filters.type && mediaTypeLabels[filters.type]]
      .filter((value): value is string => !!value)
      .map(value => [value, true] as [string, boolean]),
    [rangeLabels[filters.range], false],
    ["Newest first", false],
  ]
  const titleName = filters.title ? (plays[0] ? titleParts(plays[0]).subject : filters.title) : undefined
  const controls = (
    <>
      <Select
        label="User or person"
        value={chosen}
        onChange={value => onChange(viewerChoice(value))}
        pending={pending}
        options={options}
      />
      <Select
        label="Media server"
        value={filters.server ?? ""}
        onChange={value => onChange({ server: (value || undefined) as PlayFilters["server"] })}
        options={[
          ["", "All media servers"],
          ["plex", "Plex"],
          ["silo", "Silo"],
          ["jellyfin", "Jellyfin"],
          ["emby", "Emby"],
        ]}
      />
      <Select
        label="Media type"
        value={filters.type ?? ""}
        onChange={value => onChange({ type: (value || undefined) as PlayFilters["type"] })}
        options={[["", "All media"], ...(Object.entries(mediaTypeLabels) as [string, string][])]}
      />
      <Select
        label="Dates"
        value={filters.range}
        onChange={value => onChange({ range: value as PlayFilters["range"] })}
        options={dateRanges.map(range => [range, rangeLabels[range]])}
      />
    </>
  )
  const shortSwitch = (
    <label className="watch-switch">
      <input
        type="checkbox"
        role="switch"
        aria-checked={filters.short}
        checked={filters.short}
        onChange={event => onChange({ short: event.target.checked })}
      />
      <span className="toggle" aria-hidden="true" />
      <span>
        <span className="desktop-only">Show short video plays</span>
        <span className="phone-only">Short plays</span>
      </span>
      {first?.shortPlays !== null && first?.shortPlays !== undefined && (
        <span className="watch-meta">
          {shortPlays.toLocaleString()} {filters.short ? "shown" : "hidden"}
        </span>
      )}
    </label>
  )
  return (
    <section className="history-card" aria-labelledby="history-heading">
      <div className="history-head">
        <h2 id="history-heading" tabIndex={-1}>
          History<span>Recorded plays and observed sessions</span>
        </h2>
      </div>
      <ImportNotices className="history-notices" />
      <ChoicesNotice className="history-notices" viewers={viewers} people={people} />
      <div className="history-filters">
        <span className="watch-field watch-search">
          <label htmlFor={searchId} className="desktop-only">
            {filters.type === "track" ? "Track or artist" : "Title"}
          </label>
          <span className="watch-input">
            <Search className="icon" aria-hidden="true" />
            <input
              id={searchId}
              type="search"
              placeholder={filters.type === "track" ? "Track or artist" : "Search titles"}
              aria-label="Search titles"
              value={search}
              onChange={event => setSearch(event.target.value)}
            />
          </span>
        </span>
        <div className="history-controls desktop-controls">{controls}</div>
        <div className="history-phone-bar">
          <button
            type="button"
            className="btn"
            aria-label={filtered ? `Filters, ${activeFilters} active` : "Filters"}
            aria-expanded={filtersOpen}
            aria-controls="history-phone-filters"
            onClick={() => setFiltersOpen(!filtersOpen)}
          >
            <Filter className="icon" aria-hidden="true" />
            Filters{filtered && <span className="filter-count">{activeFilters}</span>}
          </button>
          {shortSwitch}
        </div>
        {filtersOpen && (
          <div className="history-controls phone-controls" id="history-phone-filters">
            {controls}
          </div>
        )}
        <div className="history-result-line">
          <span className="desktop-only">{shortSwitch}</span>
          {filters.title && (
            <span className="watch-chip">
              Only {titleName}
              <button type="button" aria-label="Show every title" onClick={() => onChange({ title: undefined })}>
                <X className="icon" />
              </button>
            </span>
          )}
          <span className="watch-meta history-count" role="status">
            {describe.map(([text, phone], index) => (
              <span key={text} className={phone ? "phone-only" : undefined}>
                {index > 0 && (
                  <>
                    <span className="dotsep">·</span>
                    <wbr />
                  </>
                )}
                <span className="seg">{text}</span>
              </span>
            ))}
          </span>
        </div>
      </div>
      {query.isPending ? (
        <RowSkeletons />
      ) : query.error && !query.data ? (
        <div className="history-notices">
          <FailedNotice retry={query.refetch}>History could not be read.</FailedNotice>
        </div>
      ) : plays.length === 0 ? (
        <div className="history-notices">
          <EmptyBlock title={filtered ? "No plays match these filters" : "No plays yet"}>
            <p>
              {!filters.short && shortPlays > 0
                ? `${shortPlaysHidden(shortPlays)} Music is never hidden.`
                : filtered
                  ? "Try a wider date range or fewer filters."
                  : "Recorded plays appear here."}
            </p>
            <span className="watch-actions">
              {!filters.short && shortPlays > 0 && (
                <button type="button" className="btn" onClick={() => onChange({ short: true })}>
                  Show short plays
                </button>
              )}
              {filtered && (
                <button
                  type="button"
                  className="btn"
                  onClick={() =>
                    onChange({
                      viewer: undefined,
                      person: undefined,
                      server: undefined,
                      type: undefined,
                      title: undefined,
                      q: undefined,
                      range: "30d",
                    })
                  }
                >
                  Clear filters
                </button>
              )}
            </span>
          </EmptyBlock>
        </div>
      ) : (
        <div className="history-list">
          {plays.map((play, index) => {
            const day = playDay(play)
            const band = index === 0 || playDay(plays[index - 1]) !== day
            return (
              <Fragment key={play.id}>
                {band && (
                  <div className="history-day">
                    <h3>{dayLabel(day)}</h3>
                    <span>{dayTotal(days.get(day))}</span>
                  </div>
                )}
                <PlayRow
                  play={play}
                  open={open === play.id}
                  onToggle={() => setOpen(open === play.id ? undefined : play.id)}
                  onViewer={id => void resolveChoice(queryClient, id).then(onChange, () => undefined)}
                />
              </Fragment>
            )
          })}
          {query.hasNextPage && (
            <div className="history-more">
              <button
                type="button"
                className="btn"
                disabled={query.isFetchingNextPage}
                onClick={() => void query.fetchNextPage()}
              >
                {query.isFetchingNextPage ? "Loading older plays" : "Show older plays"}
              </button>
            </div>
          )}
        </div>
      )}
      {!query.isPending && (
        <p className="history-foot watch-meta">
          Times in your local time<span className="dotsep">·</span>Open a play for player, location and how it was
          recorded
        </p>
      )}
    </section>
  )
}
