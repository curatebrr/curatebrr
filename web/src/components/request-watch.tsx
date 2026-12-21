import { recordWatchStatus, type RequestRecord } from "@/lib/requests"

export function RequestWatchProgress({ record }: { record: RequestRecord }) {
  const label = recordWatchStatus(record)
  if (!label || !record.watch) return null
  return (
    <div className="request-watch">
      <strong>{label}</strong>
      <p className="small muted">
        {record.watch.viewerName}
        {record.kind === "movie" && record.watch.viewers > 1 && ` · ${record.watch.viewers} users`}
        {" · "}
        <time dateTime={record.watch.endedAt}>{new Date(record.watch.endedAt).toLocaleString()}</time>
      </p>
    </div>
  )
}
