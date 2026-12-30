import { useFeatures } from "@/lib/groups"
import "./mismatches.css"
import { AppLogo } from "@/components/app-logo"
import { displayTime } from "@/lib/ui-format"
import { useAction } from "@/lib/ui-hooks"
import { useQuery } from "@tanstack/react-query"
import { RefreshCw } from "lucide-react"
import { useRef, useState } from "react"
import { EventLog } from "@/components/activity"
import { Badge, Heading, Modal, QueryStatus } from "@/components/ui-common"
import { apiRequest, jsonRequest, mismatchOptions, type Mismatch, type UnansweredList } from "@/lib/ui-api"

type MediaFile = Mismatch["expected"][number]

function fileSize(file: MediaFile) {
  if (file.size <= 0) return "Size unknown"
  if (file.size < 1024) return `${file.size} bytes`
  const unit = file.size >= 1024 ** 3 ? 3 : file.size >= 1024 ** 2 ? 2 : 1
  return `${(file.size / 1024 ** unit).toFixed(1)} ${["KiB", "MiB", "GiB"][unit - 1]}`
}

function splitPath(path: string, other: string) {
  const chars = [...path]
  const compare = [...other]
  const limit = Math.min(chars.length, compare.length)
  let start = 0
  while (start < limit && chars[start] === compare[start]) start++
  let end = 0
  while (start + end < limit && chars.at(-end - 1) === compare.at(-end - 1)) end++
  const stop = chars.length - end
  return {
    prefix: chars.slice(0, start).join(""),
    change: chars.slice(start, stop).join(""),
    suffix: chars.slice(stop).join(""),
  }
}

function markedPath(path: string, other?: string) {
  if (!other || path === other) return path
  const { prefix, change, suffix } = splitPath(path, other)
  return (
    <>
      {prefix}
      {change && <mark>{change}</mark>}
      {suffix}
    </>
  )
}

export function FileList({ files, other }: { files: MediaFile[]; other?: string }) {
  const seen = new Map<string, number>()
  return files.length ? (
    files.map(file => {
      const key = JSON.stringify([file.path, file.size])
      const occurrence = (seen.get(key) ?? 0) + 1
      seen.set(key, occurrence)
      return (
        <div key={`${key}:${occurrence}`} className="file-line">
          <p className="mono">{markedPath(file.path, other)}</p>
          <span className="small muted">
            {fileSize(file)}
            {file.size >= 1024 && ` · ${file.size.toLocaleString()} bytes`}
          </span>
        </div>
      )
    })
  ) : (
    <p>No file at the expected path</p>
  )
}

type Comparison = { key: string; label: string; expected: MediaFile[]; actual: MediaFile[] }

function compareFiles(expected: MediaFile[], actual: MediaFile[]) {
  const groups = new Map<string, Comparison>()
  const matched: MediaFile[] = []
  const paths = new Map<string, MediaFile[]>()
  for (const file of actual) {
    const list = paths.get(file.path) ?? []
    list.push(file)
    paths.set(file.path, list)
  }
  const missing: MediaFile[] = []
  for (const file of expected) {
    const candidates = paths.get(file.path)
    const match = candidates?.findIndex(other => other.size === file.size) ?? -1
    if (candidates && match >= 0 && file.size > 0) {
      matched.push(file)
      candidates.splice(match, 1)
    } else missing.push(file)
  }
  const single = missing.length === 1 && actual.length - matched.length === 1
  const add = (file: MediaFile, side: "expected" | "actual") => {
    const name = file.path.split(/[\\/]/).pop() || file.path
    const episode = name
      .replaceAll("_", " ")
      .match(/\bS\d+E\d+(?:[-E]+\d+)*\b/i)?.[0]
      ?.toUpperCase()
    const key = episode ?? (single ? "" : file.path)
    const group: Comparison = groups.get(key) ?? { key, label: episode ?? name, expected: [], actual: [] }
    group[side].push(file)
    groups.set(key, group)
  }
  for (const file of missing) add(file, "expected")
  for (const files of paths.values()) for (const file of files) add(file, "actual")
  return { matched, groups: [...groups.values()] }
}

export function FileComparison({
  expected,
  actual,
  arr,
  server,
  sourceKind,
  serverKind,
}: Pick<Mismatch, "expected" | "actual" | "arr" | "server" | "sourceKind"> & { serverKind?: string }) {
  const list = useRef<HTMLDivElement>(null)
  const { matched, groups } = compareFiles(expected, actual)
  const onlyArr = groups.filter(group => !group.actual.length).length
  const onlyServer = groups.filter(group => !group.expected.length).length
  const paired = groups.length - onlyArr - onlyServer
  return (
    <div className="file-comparison" ref={list}>
      <div className="file-sources">
        <span className="app-label">
          {sourceKind && <AppLogo kind={sourceKind} />}
          <span>Expected from {arr}</span>
        </span>
        <span className="app-label">
          {serverKind && <AppLogo kind={serverKind} />}
          <span>What {server} has</span>
        </span>
      </div>
      {groups.length > 1 && (
        <div className="difference-index">
          <div>
            <strong>{groups.length} differences</strong>
            <p>
              {[
                paired && `${paired} on both`,
                onlyArr && `${onlyArr} only in ${arr}`,
                onlyServer && `${onlyServer} only on ${server}`,
              ]
                .filter(Boolean)
                .join(" · ")}
            </p>
          </div>
          <select
            aria-label="Jump to difference"
            value=""
            onChange={event => {
              const selected =
                list.current?.querySelectorAll<HTMLDetailsElement>(".difference")[Number(event.target.value)]
              if (!selected || !event.target.value) return
              selected.open = true
              selected.querySelector("summary")?.focus({ preventScroll: true })
              selected.scrollIntoView({ block: "start" })
            }}
          >
            <option value="" disabled>
              Jump to file…
            </option>
            {groups.map((group, index) => (
              <option key={group.key} value={index}>
                {group.label} ·{" "}
                {!group.expected.length ? `Only on ${server}` : !group.actual.length ? `Only in ${arr}` : "Compare"}
              </option>
            ))}
          </select>
        </div>
      )}
      {groups.map(group => {
        const left = group.expected[0]
        const right = group.actual[0]
        const pair = group.expected.length === 1 && group.actual.length === 1
        const delta = pair && left.size > 0 && right.size > 0 ? right.size - left.size : undefined
        const showBytes = !!delta && fileSize(left) === fileSize(right)
        const size = (file: MediaFile) => (showBytes ? `${file.size.toLocaleString()} B` : fileSize(file))
        const difference = !left
          ? `Only on ${server}`
          : !right
            ? `Only in ${arr}`
            : !pair
              ? "Multiple files"
              : left.path !== right.path
                ? delta
                  ? "Path and size differ"
                  : "Different paths"
                : left.size <= 0 || right.size <= 0
                  ? "Size unverified"
                  : "Size differs"
        return (
          <details
            key={group.key}
            className="difference"
            onToggle={event => {
              if (event.currentTarget.open) event.currentTarget.scrollIntoView?.({ block: "nearest" })
            }}
          >
            <summary>
              <span>{group.label}</span>
              <span className="file-difference">{difference}</span>
              <span className="file-sizes">
                <span>
                  <b>{arr}</b> {left ? group.expected.map(size).join(", ") : "No file"}
                </span>
                <span>
                  <b>{server}</b> {right ? group.actual.map(size).join(", ") : "No file"}
                </span>
              </span>
              {delta !== undefined && (
                <span className="file-delta">
                  {delta === 0
                    ? "Same size"
                    : `${server} is ${Math.abs(delta).toLocaleString()} bytes ${delta > 0 ? "larger" : "smaller"}`}
                </span>
              )}
            </summary>
            {pair && left.path !== right.path && (
              <div className="path-changes">
                <h4>What changed in the path</h4>
                <div>
                  <strong>{arr}</strong>
                  <code>{splitPath(left.path, right.path).change || "No text here"}</code>
                </div>
                <div>
                  <strong>{server}</strong>
                  <code>{splitPath(right.path, left.path).change || "No text here"}</code>
                </div>
              </div>
            )}
            <div className="compare">
              <div>
                <strong>{arr}</strong>
                {left ? (
                  <FileList files={group.expected} other={pair ? right.path : undefined} />
                ) : (
                  <p>No file listed by {arr}</p>
                )}
              </div>
              <div>
                <strong>{server}</strong>
                <FileList files={group.actual} other={pair ? left.path : undefined} />
              </div>
            </div>
          </details>
        )
      })}
      {matched.length > 0 && (
        <details className="matching">
          <summary>
            {matched.length} matching {matched.length === 1 ? "file" : "files"}
          </summary>
          <FileList files={matched} />
        </details>
      )}
    </div>
  )
}

function UnansweredNotice({ lists }: { lists: UnansweredList[] }) {
  if (!lists.length) return null
  const names = lists.map(list =>
    list.library === undefined ? list.name : `${list.library || "Unnamed library"} on ${list.name}`
  )
  return (
    <div className="notice" role="status">
      <strong>{new Intl.ListFormat("en").format(names)} listed no files at the last check.</strong> Whether the expected
      files are there is Unknown, so the check kept their last results and queued no refreshes for them. Make sure the
      files are still there, then use Check now.
      {lists.some(list => list.library !== undefined) &&
        " If you emptied a library on purpose, deselect it or remove its titles from the arr."}
    </div>
  )
}

export function MismatchesScreen() {
  const { comparison, retries, reportOnly, discord } = useFeatures()
  const repair = retries && !reportOnly
  const query = useQuery(mismatchOptions)
  const action = useAction()
  const [refresh, setRefresh] = useState<Mismatch | null>(null)
  const [eventId, setEventId] = useState<string | null>(null)
  return (
    <>
      <Heading
        title="Mismatches"
        description={
          repair
            ? "Differences still present after a retry and the next pass."
            : "File differences in selected libraries."
        }
      >
        {comparison && (
          <button
            type="button"
            className="btn"
            disabled={action.pending}
            onClick={() =>
              void action.run(
                () => apiRequest("/api/compare", jsonRequest("POST")),
                "Comparison queued for selected libraries. No refreshes or library scans sent."
              )
            }
          >
            <RefreshCw className="icon" />
            Check now
          </button>
        )}
      </Heading>
      {comparison && (
        <div className="notice neutral">
          Check now compares paths and sizes on Silo and Plex.{" "}
          {repair && "Open a difference before refreshing an old file."}
        </div>
      )}
      {!refresh && action.feedback}
      <QueryStatus pending={query.isPending} error={query.error} retry={query.refetch} />
      {comparison && query.data && <UnansweredNotice lists={query.data.unanswered} />}
      {query.data && (
        <section className="card">
          <div className="cardhead">
            <h2>
              Needs attention{" "}
              <span className="muted small">
                {query.data.items.length} {query.data.items.length === 1 ? "title" : "titles"}
              </span>
            </h2>
            {comparison && (
              <span className="small muted">
                <span className="label">Last check:</span> {displayTime(query.data.lastCompare)}
              </span>
            )}
          </div>
          {query.data.items.map(item => (
            <article className="mismatch" key={item.id}>
              <div className="mismatchtop">
                <div className="mismatchtitle">
                  {item.sourceKind && (
                    <span className="tile">
                      <AppLogo kind={item.sourceKind} />
                    </span>
                  )}
                  <div>
                    <h3>{item.title}</h3>
                    <p className="subtitle">{[item.detail, item.server].filter(Boolean).join(" · ")}</p>
                  </div>
                </div>
                <Badge tone="red">{item.actual.length ? "Different file" : "Missing on server"}</Badge>
              </div>
              <FileComparison {...item} />
              <div className="mismatchbottom">
                <span className="small muted">
                  Since {displayTime(item.since)}
                  {!discord
                    ? ""
                    : item.notified === true
                      ? " · Discord notified"
                      : item.notified === false
                        ? " · Discord not notified"
                        : ""}
                </span>
                <div className="actions">
                  <button type="button" className="btn" onClick={() => setEventId(item.activityId)}>
                    Event log
                  </button>
                  {repair && (
                    <button type="button" className="btn" disabled={action.pending} onClick={() => setRefresh(item)}>
                      <RefreshCw className="icon" />
                      Refresh now
                    </button>
                  )}
                </div>
              </div>
            </article>
          ))}
          {query.data.items.length === 0 && <p className="empty">No open mismatches.</p>}
        </section>
      )}
      {refresh && (
        <Modal
          title={`Refresh ${refresh.title}?`}
          onClose={() => setRefresh(null)}
          busy={action.pending}
          footer={
            <>
              <button type="button" className="btn" disabled={action.pending} onClick={() => setRefresh(null)}>
                Cancel
              </button>
              <button
                type="button"
                className="btn primary"
                disabled={action.pending}
                onClick={() =>
                  void action.run(
                    () => apiRequest(`/api/mismatches/${encodeURIComponent(refresh.id)}/refresh`, jsonRequest("POST")),
                    "Targeted refresh requested. Confirmation waits for normal hourly passes.",
                    () => setRefresh(null)
                  )
                }
              >
                {action.pending ? "Sending..." : "Refresh now"}
              </button>
            </>
          }
        >
          <p className="small muted">Retry this mismatch on {refresh.server}. Hourly checks verify the result.</p>
          <p className="small muted">
            Refresh now targets the folder on Silo and Plex or the changed files on Jellyfin and Emby.
          </p>
          {action.feedback}
        </Modal>
      )}
      {eventId !== null && <EventLog id={eventId} onClose={() => setEventId(null)} />}
    </>
  )
}
