import { useFeatures } from "@/lib/groups"
import "./activity.css"
import { EventBatch } from "@/components/event-batch"
import { activityGroups, eventGroups } from "@/lib/event-groups"
import { AppLogo } from "@/components/app-logo"
import { displayTime, clockTime } from "@/lib/ui-format"
import { useQuery } from "@tanstack/react-query"
import { ChevronDown, ChevronRight, Film, Music, Server, Tv } from "lucide-react"
import { Fragment, useLayoutEffect, useRef, useTransition, useId, useState } from "react"
import { Link, useSearch, useNavigate } from "@tanstack/react-router"
import { type Activity, activityOptions, activityStates, eventOptions } from "@/lib/ui-api"
import { TitleLink } from "@/components/title-link"
import { Heading, Modal, QueryStatus, StateBadge } from "@/components/ui-common"

export function EventLog({ id, onClose, receipt = false }: { id: string; onClose: () => void; receipt?: boolean }) {
  const f = useFeatures()
  const query = useQuery(eventOptions(id))
  return (
    <Modal
      title={receipt ? "Refresh receipt" : "Event log"}
      panel
      onClose={onClose}
      footer={
        <button type="button" className="btn" onClick={onClose}>
          Close
        </button>
      }
    >
      <QueryStatus pending={query.isPending} error={query.error} retry={query.refetch} />
      {query.data && (
        <>
          <h2>{query.data.title}</h2>
          <p className="subtitle">{query.data.detail}</p>
          <p className="small muted" style={{ marginTop: 14 }}>
            Newest first · Times shown in your local time
          </p>
          <ol className="timeline">
            {eventGroups(query.data.events).map(event => (
              <li key={event.id}>
                <time dateTime={event.occurredAt}>
                  {displayTime(event.occurredAt)} · {event.server}
                </time>
                {event.events.length > 1 ? <EventBatch events={event.events} /> : <h3>{event.state}</h3>}
                <p>{event.detail === "Arr event recorded." ? "Reported by the source app." : event.detail}</p>
              </li>
            ))}
          </ol>
          {query.data.events.length === 0 && <p className="empty">No events recorded for this title.</p>}
          {(receipt || f.mismatches) && (
            <div className="notice neutral">
              {receipt
                ? "Lidarr reports the import through its webhook."
                : "Event log only. Expected and observed files are shown on Mismatches."}
            </div>
          )}
        </>
      )}
    </Modal>
  )
}
function localDay(row: ActivityRow) {
  const date = new Date(row.occurredAt)
  return [
    date.getFullYear(),
    String(date.getMonth() + 1).padStart(2, "0"),
    String(date.getDate()).padStart(2, "0"),
  ].join("-")
}

export function ActivityScreen() {
  const f = useFeatures()
  const states = activityStates.filter(state =>
    state === "Confirmed"
      ? f.confirmation
      : state === "Retried"
        ? f.retries
        : state === "Mismatch" || state === "Unknown"
          ? f.mismatches
          : true
  )
  const search = useSearch({ from: "/activity" })
  const navigate = useNavigate({ from: "/activity" })
  const [filtering, startFilter] = useTransition()
  const filters = {
    arr: search.arr ?? "",
    server: search.server ?? "",
    state: states.find(state => state === search.state) ?? "",
  }
  function setFilter(key: Exclude<keyof typeof search, "page">, value?: string) {
    startFilter(() =>
      navigate({
        search: previous => ({ ...previous, [key]: value || undefined, page: undefined }),
        resetScroll: false,
      })
    )
  }
  const [eventId, setEventId] = useState<{ id: string; receipt: boolean } | null>(null)
  const query = useQuery({
    ...activityOptions(filters),
    placeholderData: previous => previous && { ...previous, items: [] },
  })
  const data = query.data
  const term = search.find?.toLowerCase()
  const matching =
    data?.items.filter(
      row => !term || [row.title, row.detail, row.note].some(text => text.toLowerCase().includes(term))
    ) ?? []
  const days = new Map<string, ActivityRow[]>()
  for (const event of matching) {
    const day = localDay(event)
    const entries = days.get(day)
    if (entries) entries.push(event)
    else days.set(day, [event])
  }
  const dates = [...days.keys()]
  const dayFilter = search.day ?? ""
  const items = dayFilter ? (days.get(dayFilter) ?? []) : matching
  const older = dayFilter ? dates.find(day => day < dayFilter) : dates[0]
  const newer = dayFilter ? dates.filter(day => day > dayFilter).at(-1) : undefined
  const perPage = 40
  const pages = Math.max(1, Math.ceil(items.length / perPage))
  const page = Math.min(search.page ?? 1, pages)
  const start = (page - 1) * perPage
  const groups = activityGroups(items.slice(start, start + perPage))
  const paging = pages > 1 && (
    <div className="event-pages">
      <button
        type="button"
        className="btn"
        disabled={page === 1}
        onClick={() => void navigate({ search: previous => ({ ...previous, page: page - 1 }), hash: "events" })}
      >
        Previous
      </button>
      <label>
        Page{" "}
        <select
          aria-label="Page"
          value={page}
          onChange={event => {
            const page = Number(event.target.value)
            void navigate({ search: previous => ({ ...previous, page }), hash: "events" })
          }}
        >
          {Array.from({ length: pages }, (_, i) => i + 1).map(number => (
            <option key={number}>{number}</option>
          ))}
        </select>{" "}
        of {pages}
      </label>
      <button
        type="button"
        className="btn"
        disabled={page === pages}
        onClick={() => void navigate({ search: previous => ({ ...previous, page: page + 1 }), hash: "events" })}
      >
        Next
      </button>
    </div>
  )
  return (
    <>
      <Heading title="Activity" description="Current totals across servers." />
      {query.isPending && (
        <div className="activity-loading" role="status">
          <span>Loading...</span>
          <div className="stats">
            {[1, 2, 3, 4].map(n => (
              <div className="stat skel" key={n} />
            ))}
          </div>
          <div className="card skel" />
        </div>
      )}
      <QueryStatus pending={false} error={query.error} retry={query.refetch} />
      {data && (
        <>
          <div className="stats">
            {[
              ...(f.confirmation
                ? [
                    { label: "Confirmed today (UTC)", count: data.summary.confirmedToday },
                    { label: "Awaiting confirmation", count: data.summary.awaitingConfirmation },
                  ]
                : []),
              { label: "Held refreshes", count: data.summary.held, to: "/servers" },
              ...(f.mismatches
                ? [{ label: "Open mismatches", count: data.summary.mismatches, to: "/mismatches" }]
                : []),
            ].map(({ label, count, to }) => {
              const content = (
                <>
                  <div className="label">{label}</div>
                  <div className="value">{count}</div>
                </>
              )
              return to ? (
                <Link className="card stat" key={label} to={to}>
                  {content}
                </Link>
              ) : (
                <div className="card stat" key={label}>
                  {content}
                </div>
              )
            })}
          </div>
          {data.summary.held > 0 && (
            <div className="notice">
              <Server className="icon" />
              <span>
                <strong>{data.summary.held} refreshes are held.</strong> Held work waits for recovery and its folder's
                quiet period. <Link to="/servers">View media servers</Link>
              </span>
            </div>
          )}
          <section id="events" className="card" aria-label="Activity events">
            <div className="filters">
              <label>
                Arr
                <select aria-label="Arr" value={filters.arr} onChange={event => setFilter("arr", event.target.value)}>
                  <option value="">All arrs</option>
                  {data.arrs.map(arr => (
                    <option key={arr}>{arr}</option>
                  ))}
                </select>
              </label>
              <label>
                Server
                <select
                  aria-label="Server"
                  value={filters.server}
                  onChange={event => setFilter("server", event.target.value)}
                >
                  <option value="">All servers</option>
                  {data.servers.map(server => (
                    <option key={server.id} value={server.id}>
                      {server.name}
                    </option>
                  ))}
                </select>
              </label>
              <label>
                State
                <select
                  aria-label="State"
                  value={filters.state}
                  onChange={event => setFilter("state", event.target.value)}
                >
                  <option value="">All states</option>
                  {states.map(state => (
                    <option key={state}>{state}</option>
                  ))}
                </select>
              </label>
              <form
                className="find-events"
                onSubmit={event => {
                  event.preventDefault()
                  const find = new FormData(event.currentTarget).get("find")?.toString().trim()
                  setFilter("find", find)
                }}
              >
                <label>
                  Title or event
                  <input type="search" name="find" key={search.find} defaultValue={search.find} />
                </label>
                <button type="submit" className="btn" disabled={filtering}>
                  {filtering ? "Finding…" : "Find"}
                </button>
              </form>
            </div>
            <div className="event-days">
              <div className="date-step">
                <button
                  type="button"
                  className="btn ghost"
                  aria-label="Older day with events"
                  disabled={!older}
                  onClick={() => setFilter("day", older)}
                >
                  ‹
                </button>
                <select
                  aria-label="Event day"
                  value={search.day ?? ""}
                  onChange={event => setFilter("day", event.target.value)}
                >
                  <option value="">All dates</option>
                  {search.day && !days.has(search.day) && <option value={search.day}>{search.day} · 0</option>}
                  {dates.map(day => (
                    <option key={day} value={day}>
                      {new Date(`${day}T12:00:00`).toLocaleDateString(undefined, { dateStyle: "short" })} ·{" "}
                      {days.get(day)?.length}
                    </option>
                  ))}
                </select>
                <button
                  type="button"
                  className="btn ghost"
                  aria-label="Newer day with events"
                  disabled={!newer}
                  onClick={() => setFilter("day", newer)}
                >
                  ›
                </button>
              </div>
              {f.mismatches && (
                <button
                  className="btn mismatch-filter"
                  type="button"
                  aria-pressed={filters.state === "Mismatch"}
                  onClick={() => setFilter("state", filters.state === "Mismatch" ? "" : "Mismatch")}
                >
                  Mismatch events
                </button>
              )}
            </div>
            <div className="event-toolbar">
              <span role="status">
                {filtering || query.isPlaceholderData
                  ? "Filtering events…"
                  : `${items.length.toLocaleString()} ${items.length === 1 ? "event" : "events"} · Newest first`}
              </span>
              {(term || search.day || filters.arr || filters.server || filters.state) && (
                <Link to="/activity" className="btn ghost" resetScroll={false}>
                  Clear filters
                </Link>
              )}
              {paging}
            </div>
            <div className="tablehead">
              <span>Title / event</span>
              <span>Source</span>
              <span>Media server / state</span>
              <span>Time</span>
            </div>
            {groups.map((rows, index) => (
              <Fragment key={rows[0].id}>
                {(!index ||
                  new Date(groups[index - 1][0].occurredAt).toDateString() !==
                    new Date(rows[0].occurredAt).toDateString()) && (
                  <h2 className="event-date">
                    {new Date(rows[0].occurredAt).toLocaleDateString(undefined, {
                      weekday: "long",
                      month: "short",
                      day: "numeric",
                      year: "numeric",
                    })}
                  </h2>
                )}
                <ActivityEntry
                  rows={rows}
                  onOpen={row => setEventId({ id: row.id, receipt: row.sourceKind === "lidarr" })}
                />
              </Fragment>
            ))}
            {paging}
            {!query.isPlaceholderData && items.length === 0 && <p className="empty">No events match these filters.</p>}
            <div className="cardfoot">
              {f.confirmation && "Several events can share one confirmation. "}Local times · Consecutive imports and
              upgrades can share a row within a minute. Expand for individual logs.
            </div>
          </section>
        </>
      )}
      {eventId !== null && <EventLog id={eventId.id} receipt={eventId.receipt} onClose={() => setEventId(null)} />}
    </>
  )
}

type ActivityRow = Activity["items"][number]
function ActivityEntry({ rows, onOpen }: { rows: ActivityRow[]; onOpen: (event: ActivityRow) => void }) {
  const [open, setOpen] = useState(false)
  const id = useId()
  const logs = useRef<HTMLDivElement>(null)
  useLayoutEffect(() => {
    if (open) logs.current?.firstElementChild?.scrollIntoView?.({ block: "center" })
  }, [open])
  const row = rows[0]
  const grouped = rows.length > 1
  const actions = [...new Set(rows.map(event => event.detail))]
  const receipt = row.sourceKind === "lidarr"
  const action = receipt ? "Refresh receipt" : "Event log"
  const servers = new Map<string, { name: string; count: number }>()
  for (const event of rows) {
    const existing = servers.get(event.serverId)
    if (existing) existing.count++
    else servers.set(event.serverId, { name: event.server, count: 1 })
  }
  return (
    <article className="activityrow" data-expanded={open}>
      <div className="titlebutton activitytitle">
        <span className="tile">
          {row.sourceKind === "lidarr" ? (
            <Music className="icon" />
          ) : row.sourceKind === "sonarr" ? (
            <Tv className="icon" />
          ) : (
            <Film className="icon" />
          )}
        </span>
        <span>
          {row.titleRef ? (
            <TitleLink className="titletext tlink" title={row.titleRef}>
              {row.title}
            </TitleLink>
          ) : (
            <span className="titletext">{row.title}</span>
          )}
          <button
            type="button"
            className="eventbutton subtitle"
            onClick={() => (grouped ? setOpen(!open) : onOpen(row))}
            aria-expanded={grouped ? open : undefined}
            aria-controls={grouped ? id : undefined}
            aria-label={
              grouped
                ? `${open ? "Hide" : "Show"} ${rows.length} events for ${row.title}`
                : `${action} for ${row.title}`
            }
          >
            {actions.join(" + ")}
            <span>
              {grouped ? `${rows.length} events` : receipt ? "Receipt" : action}
              {open ? <ChevronDown className="icon" /> : <ChevronRight className="icon" />}
            </span>
          </button>
        </span>
      </div>
      <span className="source muted app-label">
        <AppLogo kind={row.sourceKind} />
        <span>
          {row.arr}
          {row.sourceKind === "lidarr" && " · Webhook"}
        </span>
      </span>
      <div className="state">
        <div className="serverstate">
          <span className="servername">
            {grouped ? [...servers.values()].map(({ name, count }) => `${name} × ${count}`).join(" · ") : row.server}
          </span>
          <StateBadge state={row.state} />
        </div>
        {row.note && <p className="subtitle">{row.note}</p>}
      </div>
      <time className="age" dateTime={row.occurredAt} title={displayTime(row.occurredAt)}>
        {clockTime(row.occurredAt)}
      </time>
      {grouped && (
        <div ref={logs} id={id} className="event-logs" hidden={!open}>
          {open &&
            rows.map((event, index) => (
              <button
                type="button"
                key={event.id}
                aria-label={`${action} for ${row.title}, ${event.server}, event ${index + 1}`}
                onClick={() => onOpen(event)}
              >
                <span className="muted">{index + 1}</span>
                <time dateTime={event.occurredAt}>
                  {new Date(event.occurredAt).toLocaleTimeString(undefined, { hourCycle: "h23" })}
                </time>
                <strong>{event.server}</strong>
                <span>
                  {actions.length > 1 && `${event.detail} · `}
                  {action} ›
                </span>
              </button>
            ))}
        </div>
      )}
    </article>
  )
}
