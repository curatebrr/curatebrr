import { Segmented } from "@/components/segmented"
import { useQuery } from "@tanstack/react-query"
import { Link, useNavigate, useSearch } from "@tanstack/react-router"
import { AlertTriangle, Check, ChevronDown, ChevronLeft, ChevronRight } from "lucide-react"
import { type KeyboardEvent, type ReactNode, useEffect, useTransition, useId, useRef, useState } from "react"
import { Heading } from "@/components/ui-common"
import {
  StatsArt,
  Avatar,
  ChoicesNotice,
  EmptyBlock,
  FailedNotice,
  ImportNotices,
  NoMediaServer,
  StatsTitle,
} from "@/components/watch-states"
import { connectionOptions } from "@/lib/connections"
import {
  allUnknown,
  hours,
  hoursColumn,
  percents,
  periodLabels,
  periodReaching,
  splitLabels,
  statsGroups,
  statsOptions,
  statsPeriods,
  statsShows,
  statsSplits,
  titleOf,
  type StatsCount,
  type StatsOff,
  type StatsSearch,
  type StatsSplit,
  type WatchStats,
  untimedNote,
} from "@/lib/stats"
import { useSessionGuard } from "@/lib/ui-hooks"
import {
  mediaTypeLabels,
  playMethodLabels,
  serverLabels,
  startedLabel,
  viewerChoice,
  useViewerChoices,
  viewerValue,
} from "@/lib/watch"

const ramp = ["#f7c46d", "#89d69d", "#f48d81", "#d6a6c7"]
const rest = "#a1a1a1"
const grey = "#c6c6c6"
const signal = "var(--accent)"
const methodColors: Record<string, string> = { direct_play: "#d0d0d0", direct_stream: "#89d69d", transcode: "#f7c46d" }
const groupNames = { day: "Day", week: "Week", month: "Month" } as const
const groupRules = {
  day: "Day needs 90 days or less.",
  week: "Week needs 30 days to 1 year.",
  month: "Month needs 90 days or more.",
} as const
const weekdays = ["Monday", "Tuesday", "Wednesday", "Thursday", "Friday", "Saturday", "Sunday"]
const typeNames: Record<string, string> = { ...mediaTypeLabels, unknown: "Unknown" }

// viewerNames tells apart viewers who share a name on Plex and Silo, keyed like the stats.
type Filters = { type?: string; person: boolean; viewerName?: string; viewerNames: Map<string, string> }

function splitReason(split: StatsSplit, off: StatsOff, filters: Filters) {
  if (off === "one-server") return "Only one media server is connected."
  return split === "type"
    ? `Media type is set to ${typeNames[filters.type ?? ""] ?? filters.type}.`
    : `${filters.person ? "Person" : "User"} is set to ${filters.viewerName ?? "one user"}.`
}

// The open Split by menu adds what clears a filter that turns a split off.
const splitRemedies: Partial<Record<StatsSplit, string>> = {
  type: "Choose All media to split by type.",
  viewer: "Choose All users to split by user.",
}

function metric(value: number | null, show: WatchStats["show"]) {
  if (value === null) return "Unknown"
  return show === "hours" ? `${hours(value)} h` : `${value.toLocaleString()} ${value === 1 ? "play" : "plays"}`
}

function localDate(day: string) {
  const [year, month, date] = day.split("-").map(Number)
  return new Date(year, month - 1, date)
}

function bucketName(start: string, group: WatchStats["groupBy"]) {
  const date = localDate(start)
  if (group === "month") return date.toLocaleDateString(undefined, { month: "long", year: "numeric" })
  const day = date.toLocaleDateString(undefined, { weekday: "short", day: "numeric", month: "short", year: "numeric" })
  return group === "week" ? `Week of ${day}` : day
}

function Field({ label, children }: { label: string; children: (id: string) => ReactNode }) {
  const id = useId()
  return (
    <span className="watch-field">
      <label htmlFor={id}>{label}</label>
      {children(id)}
    </span>
  )
}

type SplitOption = { value: StatsSplit; note?: string; off: boolean }

function SplitMenu({
  value,
  options,
  onChange,
}: {
  value: StatsSplit
  options: SplitOption[]
  onChange: (value: StatsSplit) => void
}) {
  const id = useId()
  const root = useRef<HTMLDivElement>(null)
  const list = useRef<HTMLDivElement>(null)
  const [active, setActive] = useState<StatsSplit | null>(null)
  const open = active !== null
  const on = options.filter(option => !option.off).map(option => option.value)
  useEffect(() => {
    if (!open) return
    list.current?.scrollIntoView({ block: "nearest" })
    const outside = (event: PointerEvent) => {
      if (!root.current?.contains(event.target as Node)) setActive(null)
    }
    document.addEventListener("pointerdown", outside)
    return () => document.removeEventListener("pointerdown", outside)
  }, [open])
  const choose = (next: StatsSplit) => {
    setActive(null)
    if (next !== value && on.includes(next)) onChange(next)
  }
  const keyDown = (event: KeyboardEvent) => {
    if (active === null) {
      if (["Enter", " ", "ArrowDown", "ArrowUp"].includes(event.key)) {
        event.preventDefault()
        setActive(value)
      }
      return
    }
    const at = on.indexOf(active)
    const moves: Record<string, number> = { ArrowDown: at + 1, ArrowUp: at - 1, Home: 0, End: on.length - 1 }
    if (event.key in moves) {
      event.preventDefault()
      setActive(on[Math.min(Math.max(moves[event.key], 0), on.length - 1)])
    } else if (event.key === "Enter" || event.key === " ") {
      event.preventDefault()
      choose(active)
    } else if (event.key === "Escape") {
      event.preventDefault()
      setActive(null)
    } else if (event.key === "Tab") setActive(null)
  }
  return (
    <div className="stats-tool stats-split" ref={root}>
      <span className="stats-tool-label" id={`${id}-label`}>
        Split by
      </span>
      <button
        type="button"
        role="combobox"
        className="stats-menu-trigger"
        aria-labelledby={`${id}-label`}
        aria-haspopup="listbox"
        aria-expanded={open}
        aria-controls={open ? `${id}-list` : undefined}
        aria-activedescendant={open ? `${id}-${active}` : undefined}
        onClick={() => setActive(open ? null : value)}
        onKeyDown={keyDown}
        // A button clicks on Space keyup, which would reopen the menu Space just closed.
        onKeyUp={event => event.key === " " && event.preventDefault()}
      >
        {splitLabels[value]}
        <ChevronDown className="icon" aria-hidden="true" />
      </button>
      {open && (
        <div
          ref={list}
          className="stats-menu"
          role="listbox"
          id={`${id}-list`}
          aria-labelledby={`${id}-label`}
          tabIndex={-1}
        >
          {options.map(option => (
            <button
              type="button"
              tabIndex={-1}
              key={option.value}
              id={`${id}-${option.value}`}
              role="option"
              className={option.value === active ? "stats-option active" : "stats-option"}
              aria-selected={option.value === value}
              aria-disabled={option.off}
              aria-labelledby={`${id}-${option.value}-name`}
              aria-describedby={option.note && `${id}-${option.value}-note`}
              onMouseDown={event => event.preventDefault()}
              onPointerMove={() => !option.off && setActive(option.value)}
              onClick={() => !option.off && choose(option.value)}
            >
              {option.value === value ? <Check className="icon" aria-hidden="true" /> : <span />}
              <span id={`${id}-${option.value}-name`}>{splitLabels[option.value]}</span>
              {option.note && <small id={`${id}-${option.value}-note`}>{option.note}</small>}
            </button>
          ))}
        </div>
      )}
    </div>
  )
}

type Bar = { values: number[]; title: string }

// Bars share one scale; a zero is a hairline so an empty day still reads as a day.
function BarChart({
  bars,
  series,
  colors,
  label,
  height,
  axis,
  stacked = false,
  scaleLabel,
}: {
  bars: Bar[]
  series: string[]
  colors: (bar: number, series: number) => string
  label: string
  height: number
  axis: { index: number; text: string }[]
  stacked?: boolean
  scaleLabel?: string
}) {
  const top = Math.max(1, ...bars.map(bar => bar.values.reduce((sum, value) => sum + value, 0)))
  const width = bars.length * 10
  const [selected, setSelected] = useState<number>()
  const index = selected === undefined ? undefined : Math.min(selected, bars.length - 1)
  return (
    <div className="stats-chart">
      <div className="chart-plot">
        {scaleLabel && (
          <span className="chart-scale" aria-hidden="true">
            {scaleLabel}
          </span>
        )}
        <input
          type="range"
          aria-label={`Inspect ${label}`}
          aria-valuetext={bars[index ?? 0]?.title}
          min={0}
          max={bars.length - 1}
          value={index ?? 0}
          onChange={event => setSelected(Number(event.target.value))}
          onFocus={() => setSelected(index ?? 0)}
          onPointerMove={event => {
            if (event.pointerType !== "mouse") return
            const box = event.currentTarget.getBoundingClientRect()
            setSelected(
              Math.min(bars.length - 1, Math.max(0, Math.floor(((event.clientX - box.left) * bars.length) / box.width)))
            )
          }}
        />
        <svg viewBox={`0 0 ${width} 100`} preserveAspectRatio="none" style={{ height }} role="img" aria-label={label}>
          <line
            x1="0"
            x2={width}
            y1="52"
            y2="52"
            stroke="#727272"
            strokeDasharray="4 4"
            vectorEffect="non-scaling-stroke"
          />
          <line x1="0" x2={width} y1="99.5" y2="99.5" stroke="#767676" vectorEffect="non-scaling-stroke" />
          {bars.map((bar, i) => {
            const total = bar.values.reduce((sum, value) => sum + value, 0)
            let y = 100
            return (
              <g key={bar.title} opacity={index === undefined || index === i ? 1 : 0.55}>
                <title>{bar.title}</title>
                {total === 0 ? (
                  <rect className="chart-zero" x={i * 10 + 1.5} y={98.5} width={7} height={1.5} fill="#727272" />
                ) : (
                  bar.values.map((value, s) => {
                    const h = (value / top) * 96
                    y -= h
                    return (
                      value > 0 && (
                        <rect
                          key={series[s]}
                          x={i * 10 + 1.5}
                          y={y}
                          width={7}
                          height={h}
                          fill={colors(i, s)}
                          {...(stacked && {
                            stroke: "var(--void)",
                            strokeWidth: 1,
                            vectorEffect: "non-scaling-stroke",
                          })}
                        />
                      )
                    )
                  })
                )}
              </g>
            )
          })}
        </svg>
      </div>
      <ul className="sr-only" aria-label={label}>
        {bars.map(bar => (
          <li key={bar.title}>{bar.title}</li>
        ))}
      </ul>
      <div className="stats-axis" aria-hidden="true">
        {axis.map(({ index, text }, n) => (
          <span
            key={index}
            style={
              n === axis.length - 1 && index === bars.length - 1
                ? { right: 0 }
                : n === 0 && index === 0
                  ? { left: 0 }
                  : { left: `${((index + 0.5) / bars.length) * 100}%`, transform: "translateX(-50%)" }
            }
          >
            {text}
          </span>
        ))}
      </div>
      <div className="chart-value">
        <button
          type="button"
          className="btn ghost"
          aria-label={`Previous bar in ${label}`}
          disabled={index === 0}
          onClick={() => setSelected(index === undefined ? bars.length - 1 : index - 1)}
        >
          <ChevronLeft className="icon" />
        </button>
        <span role="status">{index === undefined ? "Select a bar to inspect its values" : bars[index]?.title}</span>
        <button
          type="button"
          className="btn ghost"
          aria-label={`Next bar in ${label}`}
          disabled={index === bars.length - 1}
          onClick={() => setSelected(index === undefined ? 0 : index + 1)}
        >
          <ChevronRight className="icon" />
        </button>
      </div>
    </div>
  )
}

function chartAxis(stats: WatchStats) {
  const buckets = stats.chart.buckets
  const last = buckets.length - 1
  const name = (start: string) => {
    const date = localDate(start)
    if (stats.groupBy === "month")
      return date.toLocaleDateString(
        undefined,
        buckets.length > 13 ? { month: "short", year: "numeric" } : { month: "short" }
      )
    if (stats.groupBy === "day" && buckets.length <= 7) return date.toLocaleDateString(undefined, { weekday: "short" })
    return date.toLocaleDateString(undefined, { day: "numeric", month: "short" })
  }
  const step =
    stats.groupBy === "day"
      ? buckets.length <= 7
        ? 1
        : Math.max(7, Math.round(buckets.length / 4 / 7) * 7)
      : stats.groupBy === "week"
        ? Math.ceil(buckets.length / 4)
        : buckets.length <= 13
          ? 3
          : Math.ceil(buckets.length / 4 / 12) * 12
  const axis: { index: number; text: string }[] = []
  for (let index = 0; index < last - step / 2; index += step) axis.push({ index, text: name(buckets[index].start) })
  axis.push({
    index: last,
    text:
      stats.groupBy === "day"
        ? "Today"
        : stats.groupBy === "week"
          ? "This week"
          : localDate(buckets[last].start).toLocaleDateString(undefined, { month: "short", year: "numeric" }),
  })
  return axis
}

function seriesName(stats: WatchStats, series: WatchStats["chart"]["series"][number], filters: Filters) {
  if (stats.splitBy === "type") return typeNames[series.key] ?? series.key
  if (stats.splitBy === "server") return serverLabels[series.key as keyof typeof serverLabels] ?? series.key
  if (stats.splitBy === "viewer")
    return series.key === "others"
      ? "Everyone else"
      : (filters.viewerNames.get(series.key) ?? series.name ?? "Unknown user")
  return stats.show === "hours" ? "Play duration" : "Plays"
}

function seriesColor(stats: WatchStats, index: number) {
  const key = stats.chart.series[index]?.key
  return key === "others" || key === "unknown" ? rest : (ramp[index] ?? rest)
}

function Callout({ children }: { children: ReactNode }) {
  return <p className="stats-callout">{children}</p>
}

function ChartCard({ stats, filters, onChange }: { stats: WatchStats; filters: Filters; onChange: Change }) {
  const reasonId = useId()
  const buckets = stats.chart.buckets
  const totals = buckets.map(bucket => bucket.values.reduce<number>((sum, value) => sum + (value ?? 0), 0))
  const bucketText = (i: number) =>
    stats.show === "hours" && allUnknown(buckets[i]) ? "Unknown" : metric(totals[i], stats.show)
  const currentName =
    stats.groupBy === "day"
      ? "today so far"
      : stats.groupBy === "week"
        ? "this week so far"
        : `${localDate(buckets.at(-1)?.start ?? "2000-01-01").toLocaleDateString(undefined, { month: "long" })} so far`
  const split = stats.splitBy !== "none"
  const peakIndex = totals.indexOf(Math.max(...totals))
  const unit = groupNames[stats.groupBy].toLowerCase()
  let callout: ReactNode
  if (split) {
    const leader = stats.chart.series[0]
    const active = buckets.filter((_, i) => totals[i] > 0)
    const led = active.filter(bucket => {
      const values = bucket.values.map(value => value ?? 0)
      return values[0] > 0 && values[0] === Math.max(...values)
    }).length
    const verb = stats.splitBy === "viewer" && leader?.key !== "others" ? "played the most" : "leads"
    const span = led === active.length ? `every ${unit}` : `in ${led} of ${active.length} ${unit}s`
    callout = (
      <>
        {leader && led > 0 && (
          <>
            {`${seriesName(stats, leader, filters)} ${verb} ${span}`}
            <span className="dotsep">·</span>
          </>
        )}
        {currentName} <b>{bucketText(buckets.length - 1)}</b>
      </>
    )
  } else if (filters.type) {
    const sum = totals.reduce((total, value) => total + value, 0)
    callout = (
      <>
        {typeNames[filters.type]} only<span className="dotsep">·</span>
        <b>{stats.show === "hours" && stats.watchedSeconds === null ? "Unknown" : metric(sum, stats.show)}</b> in{" "}
        {stats.period === "all" ? "all time" : periodLabels[stats.period]}
      </>
    )
  } else if (stats.show === "hours" && stats.watchedSeconds === null) {
    callout = <>No play in this range reported a play duration.</>
  } else {
    callout = (
      <>
        Peak <b>{bucketText(peakIndex)}</b> {stats.groupBy === "month" ? "in" : "on"}{" "}
        {bucketName(buckets[peakIndex].start, stats.groupBy).replace("Week of", "the week of")}
        <span className="dotsep">·</span>
        {currentName} <b>{bucketText(buckets.length - 1)}</b>
      </>
    )
  }
  const offGroups = stats.groupOptions.filter(option => option.off)
  const offSplits = stats.splitOptions.filter(option => option.off)
  const title = `${stats.show === "hours" ? "Play duration" : "Plays"} per ${unit}`
  const meta = [
    stats.period === "all" ? "All time" : periodLabels[stats.period],
    split && `by ${splitLabels[stats.splitBy].toLowerCase()}`,
    filters.type && `${typeNames[filters.type]} only`,
  ].filter(Boolean)
  const unknown = buckets.reduce((sum, bucket) => sum + bucket.unknownWatched, 0)
  return (
    <section className="card stats-span2" aria-labelledby={`${reasonId}-title`}>
      <div className="cardhead">
        <h2 id={`${reasonId}-title`}>
          {title}
          <span>{meta.join(" · ")}</span>
        </h2>
        <strong className="trend-total">
          {stats.show === "hours"
            ? stats.watchedSeconds === null
              ? "Unknown"
              : `${hours(stats.watchedSeconds)} h`
            : `${stats.plays.toLocaleString()} ${stats.plays === 1 ? "play" : "plays"}`}
        </strong>
      </div>
      <ImportNotices className="stats-notices" />
      <div className="cardbody">
        <Callout>{callout}</Callout>
        <BarChart
          bars={buckets.map((bucket, i) => ({
            values: bucket.values.map(value => value ?? 0),
            title: [
              `${bucketName(bucket.start, stats.groupBy)}: ${bucketText(i)}`,
              ...(split
                ? stats.chart.series.map(
                    (series, s) => `${seriesName(stats, series, filters)} ${metric(bucket.values[s], stats.show)}`
                  )
                : []),
            ].join("\n"),
          }))}
          series={stats.chart.series.map(series => series.key)}
          colors={(bar, s) => (split ? seriesColor(stats, s) : bar === peakIndex ? signal : grey)}
          label={`${title}, ${meta.join(", ")}`}
          height={150}
          axis={chartAxis(stats)}
          scaleLabel={
            totals[peakIndex] > 0
              ? stats.show === "hours"
                ? `${hours(totals[peakIndex])} h`
                : totals[peakIndex].toLocaleString()
              : undefined
          }
          stacked={split}
        />
        {split && (
          <ul className="stats-legend" aria-label="Series">
            {stats.chart.series.map((series, s) => (
              <li key={series.key}>
                <i className="stats-swatch" style={{ background: seriesColor(stats, s) }} />
                {seriesName(stats, series, filters)} <b>{metric(series.total, stats.show)}</b>
              </li>
            ))}
          </ul>
        )}
        {stats.show === "hours" && unknown > 0 && (
          <p className="stats-note">
            {unknown.toLocaleString()} {unknown === 1 ? "play has" : "plays have"} no play duration, so{" "}
            {unknown === 1 ? "it is" : "they are"} not in this total.
          </p>
        )}
      </div>
      <div className="stats-tools">
        <div className="stats-tool">
          <span className="stats-tool-label">Group by</span>
          <Segmented
            label="Group by"
            value={stats.groupBy}
            onChange={group => onChange({ group })}
            options={statsGroups.map(value => ({
              value,
              name: groupNames[value],
              off: stats.groupOptions.some(option => option.value === value && option.off),
              describedBy: `${reasonId}-${value}`,
            }))}
          />
        </div>
        <div className="stats-tool">
          <span className="stats-tool-label">Show</span>
          <Segmented
            label="Show"
            value={stats.show}
            onChange={show => onChange({ show: show === "plays" ? undefined : show })}
            options={statsShows.map(value => ({ value, name: value === "plays" ? "Plays" : "Duration" }))}
          />
        </div>
        <SplitMenu
          value={stats.splitBy}
          onChange={split => onChange({ split })}
          options={statsSplits.map(value => {
            const off = stats.splitOptions.find(option => option.value === value)?.off
            const note = off
              ? [splitReason(value, off, filters), off === "filtered" && splitRemedies[value]].filter(Boolean).join(" ")
              : value === "viewer"
                ? "Top four users, then Everyone else"
                : undefined
            return { value, off: !!off, note }
          })}
        />
      </div>
      {(offGroups.length > 0 || offSplits.length > 0) && (
        <ul className="stats-why">
          {offGroups.map(option => (
            <li key={option.value} id={`${reasonId}-${option.value}`}>
              <AlertTriangle className="icon" aria-hidden="true" />
              <span>
                <b>{groupNames[option.value]}</b> is off. {groupRules[option.value]}
              </span>
            </li>
          ))}
          {offSplits.map(option => (
            <li key={option.value}>
              <AlertTriangle className="icon" aria-hidden="true" />
              <span>
                <b>{splitLabels[option.value]}</b> split is off.{" "}
                {splitReason(option.value, option.off as StatsOff, filters)}
              </span>
            </li>
          ))}
        </ul>
      )}
    </section>
  )
}

function countHours(count: StatsCount) {
  return count.watchedSeconds === null ? "Unknown" : `${hoursColumn(count.watchedSeconds)} h`
}

function TitleName({ row }: { row: WatchStats["topTitles"][number] }) {
  const search = useSearch({ from: "/stats" })
  return <StatsTitle row={row} filters={search} compact />
}

function Leaderboard({ name, unit, children }: { name: string; unit: string; children: ReactNode }) {
  const id = useId()
  return (
    <section className="card" aria-labelledby={id}>
      <div className="cardhead">
        <h3 id={id}>{name}</h3>
        <span className="watch-meta">{unit}</span>
      </div>
      <ol aria-label={unit}>{children}</ol>
    </section>
  )
}

const boardTypes = [
  ["movie", "movies"],
  ["episode", "shows"],
  ["track", "artists"],
] as const

function Leaderboards({ stats }: { stats: WatchStats }) {
  const [ranking, setRanking] = useState<"played" | "popular" | "compare">("played")
  const { played, popular, libraries } = stats.leaderboards
  const duration = stats.show === "hours"
  const unit = duration ? "Duration" : "Plays"
  const value = (row: StatsCount) => (duration ? countHours(row) : row.plays.toLocaleString())
  const titles = (boards: typeof played, byPeople: boolean) =>
    boardTypes.map(([type, label]) => {
      const rows = boards[type]
      if (!rows?.length) return null
      const name = `Most ${byPeople ? "popular" : "played"} ${label}`
      return (
        <Leaderboard key={name} name={name} unit={byPeople ? "People" : unit}>
          {rows.map(row => (
            <li key={`${row.tmdbId}:${row.tvdbId}:${row.name}`}>
              {type === "track" ? (
                <span className="stats-title">
                  <StatsArt row={row} />
                  <TitleName row={row} />
                </span>
              ) : (
                <TitleName row={row} />
              )}
              <span>{byPeople ? row.people.toLocaleString() : value(row)}</span>
            </li>
          ))}
        </Leaderboard>
      )
    })
  return (
    <section className="leaderboards" aria-labelledby="stats-leaders">
      <h2 id="stats-leaders" tabIndex={-1}>
        Leaderboards
      </h2>
      <Segmented
        label="Ranking"
        value={ranking}
        onChange={setRanking}
        options={[
          { value: "played", name: "Most played" },
          { value: "popular", name: "Most popular" },
          { value: "compare", name: "Compare" },
        ]}
      />
      <p className="board-key">
        Most played ranks by {duration ? "play duration" : "play count"}. Popularity counts distinct people.{" "}
        {stats.topTitles.some(row => row.mediaType === "track" && !row.artistId) &&
          "The search icon opens music history by name."}
      </p>
      <div className="stats-grid">
        {ranking !== "popular" && titles(played, false)}
        {ranking !== "played" && titles(popular, true)}
        {libraries.length > 0 && (
          <Leaderboard name="Most active libraries" unit={unit}>
            {libraries.map(row => {
              const duplicate = libraries.some(
                other =>
                  other.serverKind === row.serverKind && other.serverId !== row.serverId && other.name === row.name
              )
              const fallback = row.libraryId === null ? row.name : null
              return (
                <li key={JSON.stringify([row.serverKind, row.serverId, row.libraryId, fallback])}>
                  <span className="stats-name">
                    {row.name ?? "Unknown library"}{" "}
                    <span className="watch-meta">
                      {serverLabels[row.serverKind]}
                      {duplicate && ` · ${row.serverId}`}
                    </span>
                  </span>
                  <span>{value(row)}</span>
                </li>
              )
            })}
          </Leaderboard>
        )}
      </div>
    </section>
  )
}

function TopTitles({ stats }: { stats: WatchStats }) {
  const artists = stats.topTitles.length > 0 && stats.topTitles.every(item => item.mediaType === "track")
  return (
    <section className="card" aria-labelledby="stats-titles">
      <div className="cardhead">
        <h2 id="stats-titles">{artists ? "Top artists" : "Top titles"}</h2>
        <span className="watch-meta">By plays</span>
      </div>
      <table className="stats-table">
        <thead>
          <tr>
            <th scope="col">
              <span className="sr-only">Rank</span>
            </th>
            <th scope="col">{artists ? "Artist" : "Title"}</th>
            <th scope="col">Plays</th>
            <th scope="col">Duration</th>
          </tr>
        </thead>
        <tbody>
          {stats.topTitles.map((title, index) => {
            const parts = titleOf(title)
            return (
              <tr key={`${title.mediaType}:${title.tmdbId}:${title.tvdbId}:${title.name}`}>
                <td className="stats-rank">{index + 1}</td>
                <td>
                  <span className="stats-title">
                    <StatsArt row={title} />
                    <span className="stats-title-text">
                      <TitleName row={title} />
                      <span className="watch-meta">{parts.kind}</span>
                    </span>
                  </span>
                </td>
                <td>{title.plays.toLocaleString()}</td>
                <td>{countHours(title)}</td>
              </tr>
            )
          })}
        </tbody>
      </table>
    </section>
  )
}

function TopViewers({ stats, filters }: { stats: WatchStats; filters: Filters }) {
  return (
    <section className="card" aria-labelledby="stats-viewers">
      <div className="cardhead">
        <h2 id="stats-viewers" tabIndex={-1}>
          Top users
        </h2>
        <span className="watch-meta">By play duration</span>
      </div>
      <table className="stats-table viewers">
        <thead>
          <tr>
            <th scope="col">User</th>
            <th scope="col">Plays</th>
            <th scope="col">Duration</th>
          </tr>
        </thead>
        <tbody>
          {stats.topViewers.map(viewer => (
            <tr key={viewer.key}>
              <td>
                <span className="watch-who">
                  <Avatar name={viewer.name} />
                  {filters.viewerNames.has(viewer.key) && viewer.key ? (
                    <Link
                      className="tlink"
                      to="/stats"
                      search={previous => ({ ...previous, ...viewerChoice(viewer.key) })}
                    >
                      {filters.viewerNames.get(viewer.key)}
                    </Link>
                  ) : (
                    <span>{viewer.name}</span>
                  )}
                </span>
              </td>
              <td>{viewer.plays.toLocaleString()}</td>
              <td>{countHours(viewer)}</td>
            </tr>
          ))}
        </tbody>
      </table>
    </section>
  )
}

function busiest(counts: StatsCount[], value: (count: StatsCount) => number) {
  const values = counts.map(value)
  return values.indexOf(Math.max(...values))
}

function HourCard({ stats }: { stats: WatchStats }) {
  const top = busiest(stats.hours, count => count.plays)
  const hour = `${String(top).padStart(2, "0")}:00`
  const plays = stats.hours[top].plays
  return (
    <section className="card" aria-labelledby="stats-hours">
      <div className="cardhead">
        <h2 id="stats-hours">By hour of day</h2>
      </div>
      <div className="cardbody">
        <Callout>
          Busiest hour <b>{hour}</b> with {metric(plays, "plays")}
        </Callout>
        <BarChart
          bars={stats.hours.map((count, i) => ({
            values: [count.plays],
            title: `${String(i).padStart(2, "0")}:00: ${metric(count.plays, "plays")}`,
          }))}
          series={["value"]}
          colors={bar => (bar === top ? signal : grey)}
          label={`Plays by the hour they started. Busiest hour ${hour} with ${metric(plays, "plays")}.`}
          height={100}
          axis={[0, 6, 12, 18].map(index => ({ index, text: String(index).padStart(2, "0") }))}
        />
      </div>
    </section>
  )
}

function WeekdayCard({ stats }: { stats: WatchStats }) {
  const show = stats.watchedSeconds === null ? "plays" : "hours"
  const value = (count: StatsCount) => (show === "hours" ? count.watchedSeconds : count.plays)
  const top = busiest(stats.weekdays, count => value(count) ?? 0)
  return (
    <section className="card" aria-labelledby="stats-weekdays">
      <div className="cardhead">
        <h2 id="stats-weekdays">By weekday</h2>
      </div>
      <div className="cardbody">
        <Callout>
          Busiest day <b>{weekdays[top]}</b>, {metric(value(stats.weekdays[top]), show)}
        </Callout>
        <BarChart
          bars={stats.weekdays.map((count, i) => ({
            values: [value(count) ?? 0],
            title: `${weekdays[i]}: ${metric(value(count), show)}`,
          }))}
          series={["value"]}
          colors={bar => (bar === top ? signal : grey)}
          label={`${show === "hours" ? "Play duration" : "Plays"} by the weekday they started. Busiest day ${weekdays[top]}.`}
          height={100}
          axis={weekdays.map((day, index) => ({ index, text: day.slice(0, 3) }))}
        />
      </div>
    </section>
  )
}

function Platforms({ stats }: { stats: WatchStats }) {
  const top = Math.max(1, ...stats.platforms.map(platform => platform.plays))
  return (
    <section className="card" aria-labelledby="stats-platforms">
      <div className="cardhead">
        <h2 id="stats-platforms">By platform</h2>
      </div>
      <ul className="cardbody stats-bars">
        {stats.platforms.map(platform => (
          <li key={platform.value ?? ""}>
            <span className={platform.value === null ? "muted" : undefined}>{platform.value ?? "Unknown"}</span>
            <span className="stats-track" aria-hidden="true">
              <i style={{ width: `${(platform.plays / top) * 100}%` }} />
            </span>
            <span>{metric(platform.plays, "plays")}</span>
          </li>
        ))}
      </ul>
    </section>
  )
}

function PlayMethods({ stats }: { stats: WatchStats }) {
  const total = stats.playMethods.reduce((sum, method) => sum + method.plays, 0)
  const shares = percents(stats.playMethods.map(method => method.plays))
  const name = (value: string | null) => (value === null ? "Unknown" : (playMethodLabels[value] ?? value))
  return (
    <section className="card" aria-labelledby="stats-methods">
      <div className="cardhead">
        <h2 id="stats-methods">By play method</h2>
      </div>
      <div className="cardbody">
        <div className="stats-stackbar" aria-hidden="true">
          {stats.playMethods.map(method => (
            <i
              key={method.value ?? ""}
              style={{
                width: `${(method.plays / total) * 100}%`,
                background: method.value === null ? rest : methodColors[method.value],
              }}
            />
          ))}
        </div>
        <ul className="stats-legend">
          {stats.playMethods.map((method, i) => (
            <li key={method.value ?? ""}>
              <i
                className="stats-swatch"
                style={{ background: method.value === null ? rest : methodColors[method.value] }}
              />
              {name(method.value)} <b>{shares[i]}%</b>
              <span className="muted">{method.plays.toLocaleString()}</span>
            </li>
          ))}
        </ul>
        <p className="stats-note">Transcode is the media server converting the file for the player.</p>
      </div>
    </section>
  )
}

function TileValue({ value }: { value: string | number | null }) {
  return value === null ? <div className="value unknown">Unknown</div> : <div className="value">{value}</div>
}

function Tiles({ stats }: { stats: WatchStats }) {
  return (
    <div className="stats">
      <div className="stat card">
        <div className="label">Plays</div>
        <TileValue value={stats.plays.toLocaleString()} />
        <Link className="stats-jump" to="/stats" search={true} hash="stats-leaders">
          Leaderboards ↓
        </Link>
      </div>
      <div className="stat card">
        <div className="label">Play duration</div>
        <TileValue value={stats.watchedSeconds === null ? null : `${hours(stats.watchedSeconds)} h`} />
        {untimedNote(stats) && <div className="stats-tile-note">{untimedNote(stats)}</div>}
      </div>
      <div className="stat card">
        <div className="label">Users</div>
        <TileValue value={stats.viewers.toLocaleString()} />
        <Link className="stats-jump" to="/stats" search={true} hash="stats-viewers">
          Top users ↓
        </Link>
      </div>
      <div className="stat card">
        <div className="label">Most streams at once</div>
        <TileValue value={stats.peak?.streams ?? null} />
        {stats.peak && (
          <div className="stats-tile-note">
            <div>
              {stats.peak.directPlay ?? "Unknown"} direct play · {stats.peak.transcode ?? "Unknown"} transcode
            </div>
            {startedLabel(stats.peak.at)}
          </div>
        )}
      </div>
    </div>
  )
}

function Skeleton() {
  return (
    <div className="stats-overview" aria-hidden="true">
      <div className="card stats-skeleton" />
      <div className="stats">
        {[0, 1, 2, 3].map(key => (
          <div key={key} className="stat card">
            <span className="skel-lines">
              <i />
              <i />
            </span>
          </div>
        ))}
      </div>
    </div>
  )
}

type Change = (next: Partial<StatsSearch>) => void

function EmptyRange({ stats, filtered, onChange }: { stats: WatchStats; filtered: boolean; onChange: Change }) {
  const connections = useQuery(connectionOptions)
  const noServer =
    !stats.lastPlayAt && !!connections.data && !connections.data.some(connection => connection.kind in serverLabels)
  const suggest = stats.lastPlayAt ? periodReaching(stats.lastPlayAt) : undefined
  const since = stats.lastPlayAt
    ? new Date(stats.lastPlayAt).toLocaleDateString(undefined, {
        weekday: "short",
        day: "numeric",
        month: "short",
        year: "numeric",
      })
    : undefined
  return (
    <section className="card stats-empty" aria-label="Play stats">
      <ImportNotices className="stats-notices" />
      <div className="cardbody">
        {noServer ? (
          <NoMediaServer />
        ) : (
          <EmptyBlock
            title={
              stats.period === "all"
                ? filtered
                  ? "No plays match these filters"
                  : "No plays yet"
                : `No plays in the last ${periodLabels[stats.period]}`
            }
          >
            <p>
              {since && suggest
                ? `No plays recorded${filtered ? " for these filters" : ""} since ${since}. Try ${periodLabels[suggest].toLowerCase()}.`
                : filtered
                  ? "No play matches these filters yet."
                  : "Recorded plays appear here."}
            </p>
            <span className="watch-actions">
              {suggest && suggest !== stats.period && (
                <button type="button" className="btn" onClick={() => onChange({ period: suggest })}>
                  Show {periodLabels[suggest].toLowerCase()}
                </button>
              )}
              {filtered && (
                <button
                  type="button"
                  className="btn"
                  onClick={() => onChange({ type: undefined, viewer: undefined, person: undefined })}
                >
                  Clear filters
                </button>
              )}
            </span>
          </EmptyBlock>
        )}
      </div>
    </section>
  )
}

export function WatchStatsScreen() {
  const search = useSearch({ from: "/stats" })
  const navigate = useNavigate({ from: "/stats" })
  const query = useQuery(statsOptions(search))
  useSessionGuard(query.error)
  const stats = query.data
  const [changing, startChange] = useTransition()
  const change: Change = next =>
    startChange(() =>
      navigate({
        resetScroll: false,
        search: previous => {
          const merged = { ...previous, ...next }
          return {
            ...merged,
            period: merged.period === "30d" ? undefined : merged.period,
            show: merged.show === "plays" ? undefined : merged.show,
            split: merged.split === "none" ? undefined : merged.split,
          }
        },
        replace: true,
      })
    )
  const chosen = viewerValue(search)
  const { viewers, people, pending, options, names } = useViewerChoices(chosen)
  const filters: Filters = {
    type: search.type,
    person: !!search.person,
    viewerName: names.get(chosen),
    viewerNames: names,
  }
  const period = stats?.period ?? search.period ?? "30d"
  return (
    <div className="stats-page">
      {(changing || query.isPlaceholderData) && (
        <span className="loading-label" role="status">
          Updating play stats…
        </span>
      )}
      <Heading
        title="Play stats"
        description="Recorded plays and observed viewing time. Short video plays under 2 minutes are left out."
      >
        <Segmented
          label="Period"
          className="stats-period"
          value={search.period ?? "30d"}
          onChange={period => change({ period })}
          options={statsPeriods.map(value => ({ value, name: periodLabels[value] }))}
        />
      </Heading>
      <div className="stats-filters">
        <Field label="Media type">
          {id => (
            <select
              id={id}
              value={search.type ?? ""}
              onChange={event => change({ type: (event.target.value || undefined) as StatsSearch["type"] })}
            >
              <option value="">All media</option>
              {Object.entries(mediaTypeLabels).map(([value, name]) => (
                <option key={value} value={value}>
                  {name}
                </option>
              ))}
            </select>
          )}
        </Field>
        <Field label="User or person">
          {id => (
            <select
              id={id}
              disabled={pending}
              value={chosen}
              onChange={event => change(viewerChoice(event.target.value))}
            >
              {options.map(([value, name]) => (
                <option key={value} value={value}>
                  {name}
                </option>
              ))}
            </select>
          )}
        </Field>
      </div>
      <ChoicesNotice viewers={viewers} people={people} />
      {!stats ? (
        query.error ? (
          <FailedNotice retry={query.refetch}>Play stats could not be read.</FailedNotice>
        ) : (
          <Skeleton />
        )
      ) : (
        <div
          className={changing || query.isPlaceholderData ? "stats-body stale" : "stats-body"}
          aria-busy={changing || query.isFetching}
        >
          {query.error && <FailedNotice retry={query.refetch}>Play stats could not be read.</FailedNotice>}
          {stats.plays === 0 ? (
            <EmptyRange
              stats={stats}
              filtered={!!search.type || !!search.viewer || !!search.person}
              onChange={change}
            />
          ) : (
            <>
              <div className="stats-overview">
                <ChartCard stats={stats} filters={filters} onChange={change} />
                <Tiles stats={stats} />
              </div>
              <Leaderboards stats={stats} />
              <div
                className={
                  stats.topTitles.length > stats.topViewers.length + 4 ? "stats-grid tall-titles" : "stats-grid"
                }
              >
                <TopTitles stats={stats} />
                <TopViewers stats={stats} filters={filters} />
                <HourCard stats={stats} />
                <WeekdayCard stats={stats} />
                <Platforms stats={stats} />
                <PlayMethods stats={stats} />
              </div>
            </>
          )}
        </div>
      )}
      <span className="sr-only" role="status">
        {stats ? `${periodLabels[period]}: ${metric(stats.plays, "plays")}` : "Loading play stats"}
      </span>
    </div>
  )
}
