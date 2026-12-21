import { useQuery } from "@tanstack/react-query"
import { z } from "zod"
import { useFeatures } from "@/lib/groups"
import { useAction } from "@/lib/ui-hooks"
import { apiRequest, jsonRequest } from "@/lib/ui-api"
import { Badge, QueryStatus } from "@/components/ui-common"

const progressSchema = z.object({
  status: z.enum(["idle", "running", "done", "error"]),
  error: z.string(),
  rowsRead: z.number(),
  total: z.number(),
  imported: z.number(),
  existing: z.number(),
  skippedCutoff: z.number(),
  skippedOverlap: z.number(),
  skippedMalformed: z.number(),
  completedTrue: z.number(),
  completedFalse: z.number(),
  completedUnknown: z.number(),
  siloOverlap: z.number().nullable(),
  siloOverlapNote: z.string(),
  cutoff: z.string(),
})
export function TautulliImport({ id }: { id: string }) {
  const features = useFeatures()
  if (!features.tautulli || !features.allows("playback", id)) return null
  return <ImportProgress id={id} />
}

function ImportProgress({ id }: { id: string }) {
  const action = useAction()
  const endpoint = `/api/watch/tautulli/${encodeURIComponent(id)}`
  const query = useQuery({
    queryKey: ["tautulli", id],
    queryFn: async () => progressSchema.parse(await (await apiRequest(endpoint)).json()),
    refetchInterval: state => (state.state.data?.status === "running" ? 1000 : false),
  })
  const progress = query.data
  return (
    <section aria-label="Tautulli history import" className="webhooksetup">
      <strong>Plex history import</strong>
      <QueryStatus pending={query.isPending} error={query.error} retry={query.refetch} />
      {progress && (
        <>
          <Badge tone={progress.status === "error" ? "red" : progress.status === "done" ? "green" : undefined}>
            {
              { idle: "Ready to import", running: "Importing", done: "Import complete", error: "Import paused" }[
                progress.status
              ]
            }
          </Badge>
          {progress.status === "idle" ? (
            <p className="small muted">
              Import older Plex plays once. New plays stay with the recorder. This can resume after a restart.
            </p>
          ) : (
            <>
              <p role="status">
                {progress.rowsRead.toLocaleString()} distinct rows read. Source currently has{" "}
                {progress.total.toLocaleString()} rows. {progress.imported.toLocaleString()} new plays imported;{" "}
                {progress.existing.toLocaleString()} existing plays checked.
              </p>
              <p className="small muted">
                Skipped: {progress.skippedCutoff.toLocaleString()} at the cutoff,{" "}
                {progress.skippedOverlap.toLocaleString()} overlapping recorder plays,{" "}
                {progress.skippedMalformed.toLocaleString()} malformed.
              </p>
              <p className="small muted">
                Watched: {progress.completedTrue.toLocaleString()} yes, {progress.completedFalse.toLocaleString()} no,{" "}
                {progress.completedUnknown.toLocaleString()} unknown.
              </p>
              {progress.cutoff && (
                <p className="small muted">
                  Cutoff: <time dateTime={progress.cutoff}>{new Date(progress.cutoff).toLocaleString()}</time>
                </p>
              )}
              <p className="small muted">
                Silo imported Plex history: {progress.siloOverlap?.toLocaleString() ?? "Unknown"}.{" "}
                {progress.siloOverlapNote}
              </p>
            </>
          )}
          {progress.error && (
            <p className="status-error" role="alert">
              {progress.error}. Correct the connection and retry.
            </p>
          )}
          <button
            type="button"
            className="btn"
            disabled={action.pending || progress.status === "running"}
            onClick={() =>
              void action.run(async () => {
                await apiRequest(endpoint, jsonRequest("POST"))
                await query.refetch()
              }, "Import requested.")
            }
          >
            {progress.status === "running"
              ? "Importing..."
              : progress.status === "error"
                ? "Resume import"
                : progress.status === "done"
                  ? "Run again"
                  : "Import history"}
          </button>
        </>
      )}
      {action.feedback}
    </section>
  )
}
