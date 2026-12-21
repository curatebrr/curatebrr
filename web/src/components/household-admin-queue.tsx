import { useFeatures } from "@/lib/groups"
import { useIsMutating, useMutation, useQuery, useQueryClient } from "@tanstack/react-query"
import { useId, useState } from "react"
import { Settings } from "@/components/request-defaults"
import { TagPicker } from "@/components/request-tags"
import { Badge, QueryStatus } from "@/components/ui-common"
import {
  approvalQueue,
  decideRequest,
  requesters,
  type Approval,
  type ApprovalEdits,
  type Requester,
} from "@/lib/approvals"
import { connectionOptions, type Connection } from "@/lib/connections"
import { requestOptions } from "@/lib/requests"
import { useSessionGuard } from "@/lib/ui-hooks"

export function ApprovalQueue() {
  const f = useFeatures()
  const queue = useQuery(approvalQueue)
  const pending = queue.data?.length
  const accounts = useQuery({ ...requesters, enabled: !!pending })
  const servers = useQuery({ ...connectionOptions, enabled: !!pending })
  const [message, setMessage] = useState("")
  useSessionGuard(queue.error)
  useSessionGuard(accounts.error)
  useSessionGuard(servers.error)
  return (
    <section className="household-admin household-queue" aria-labelledby="approval-heading">
      <div className="household-line">
        <h2 id="approval-heading">Household requests</h2>
        {queue.isPending && (
          <span role="status" className="small muted">
            Loading…
          </span>
        )}
        {queue.isSuccess && <Badge tone={pending ? "amber" : "gray"}>{pending} pending</Badge>}
      </div>
      {message && (
        <p role="status" className="small muted">
          {message}
        </p>
      )}
      <QueryStatus pending={false} error={queue.isError} retry={queue.refetch} />
      {queue.isSuccess && !!pending && (
        <>
          <QueryStatus
            pending={accounts.isPending || servers.isPending}
            error={accounts.isError || servers.isError}
            retry={() => {
              void accounts.refetch()
              void servers.refetch()
            }}
          />
          {accounts.isSuccess &&
            servers.isSuccess &&
            queue.data.map(item => (
              <ApprovalRow
                key={item.id}
                item={item}
                account={accounts.data.find(account => account.id === item.requesterId)}
                servers={servers.data.filter(
                  server =>
                    f.allows("requests", server.id) &&
                    server.arrGeneration !== undefined &&
                    server.kind === (item.kind === "movie" ? "radarr" : "sonarr")
                )}
                onDecision={setMessage}
              />
            ))}
        </>
      )}
    </section>
  )
}

function scope({ kind, allSeasons, seasons = [] }: Approval) {
  if (kind === "movie") return "Movie"
  const regular = seasons.filter(number => number !== 0)
  const parts = allSeasons
    ? ["All seasons"]
    : regular.length
      ? [`${regular.length === 1 ? "Season" : "Seasons"} ${regular.join(", ")}`]
      : []
  if (seasons.includes(0)) parts.push("Specials")
  return ["TV", ...parts].join(" · ")
}

type RowProps = { item: Approval; account?: Requester; servers: Connection[]; onDecision: (message: string) => void }

function ApprovalRow(props: RowProps) {
  const { item, account } = props
  const [open, setOpen] = useState(false)
  const heading = useId()
  const busy = useIsMutating({ mutationKey: [...approvalQueue.queryKey, item.id] }) > 0
  const allowed = account?.enabled && (item.kind === "movie" ? account.movies : account.tv)
  return (
    <section className="household-row household-stack" aria-labelledby={heading}>
      <div className="household-line">
        <div>
          <h3 id={heading}>{item.title}</h3>
          <p className="small muted">
            {account?.username ?? "Unknown requester"} · {scope(item)}
          </p>
          {item.state !== "pending" && <p className="small">Waiting for confirmation</p>}
        </div>
        <button type="button" aria-expanded={open} disabled={busy} className="btn" onClick={() => setOpen(!open)}>
          {open ? "Close review" : "Review request"}
        </button>
      </div>
      {open && <Review {...props} allowed={!!allowed} />}
    </section>
  )
}

function ruleTags(item: Approval) {
  return item.destination.tags?.filter(
    tag => !item.edits.tags?.some(manual => tag.id === manual.id && tag.label === manual.label)
  )
}

function Review({ item, servers, allowed, onDecision }: RowProps & { allowed: boolean }) {
  const client = useQueryClient()
  const [note, setNote] = useState(item.reason)
  const [editing, setEditing] = useState<ApprovalEdits>()
  const [revision, setRevision] = useState(item.revision)
  const changed = revision !== item.revision
  const d = item.destination
  const current = servers.find(server => server.id === d.connectionId && server.arrGeneration === d.generation)
  const recovering = item.state !== "pending"
  const decision = useMutation({
    mutationKey: [...approvalQueue.queryKey, item.id],
    mutationFn: (action: Parameters<typeof decideRequest>[1]) => decideRequest(item, action),
    onSuccess: result => {
      client.setQueryData(approvalQueue.queryKey, rows =>
        rows?.flatMap(row => {
          if (row.id !== result.id || row.revision > result.revision) return [row]
          return result.state === "approved" || result.state === "declined" ? [] : [result]
        })
      )
      setEditing(undefined)
      setRevision(result.revision)
      if (result.state === "approved" || result.state === "declined") onDecision(`${item.title} ${result.state}.`)
    },
    onSettled: () => client.invalidateQueries({ queryKey: approvalQueue.queryKey }),
  })
  useSessionGuard(decision.error)
  const busy = decision.isPending
  return (
    <div className="household-stack">
      {!allowed && <p className="notice">Request access is off. Restore access in Account to approve this request.</p>}
      {recovering && (
        <p className="notice">
          If a reply was lost, curatebrr waits for evidence on the original server before it can finish. You may need to
          restore the original profile, folder and minimum availability.
        </p>
      )}
      {changed && !busy ? (
        <div className="notice" role="status">
          The request changed. Review the latest settings before deciding.
          <button
            type="button"
            className="btn"
            onClick={() => {
              setEditing(undefined)
              setRevision(item.revision)
              decision.reset()
            }}
          >
            Review changes
          </button>
        </div>
      ) : editing ? (
        <DestinationEditor
          item={item}
          servers={servers}
          edits={editing}
          onChange={setEditing}
          busy={busy}
          onCancel={() => {
            setEditing(undefined)
            decision.reset()
          }}
          onReview={() => decision.mutate({ action: "review", edits: editing })}
        />
      ) : (
        <>
          {decision.isSuccess && decision.data.revision === item.revision && (
            <p className="notice neutral" role="status">
              Review the updated settings before confirming.
            </p>
          )}
          <div className="household-pair">
            <DestinationSummary item={item} server={current} />
            <div className="household-stack">
              {item.state === "approving" ? (
                item.reason && <p className="small">Private note · {item.reason}</p>
              ) : (
                <label className="field">
                  Private note
                  <input
                    value={note}
                    onChange={event => setNote(event.target.value)}
                    disabled={busy}
                    placeholder="Only you can see this"
                  />
                </label>
              )}
              <div className="actions">
                <button
                  type="button"
                  className="btn"
                  disabled={busy}
                  onClick={() => {
                    setEditing(
                      !current && d.connectionId
                        ? { overrideConnectionId: "", qualityProfileId: 0, rootFolderPath: "", tagConnectionId: "" }
                        : item.edits
                    )
                    decision.reset()
                  }}
                >
                  Edit destination
                </button>
                {!recovering && (
                  <button
                    type="button"
                    className="btn danger"
                    disabled={busy}
                    onClick={() => decision.mutate({ action: "decline", reason: note })}
                  >
                    Decline
                  </button>
                )}
                <button
                  type="button"
                  className="btn primary"
                  disabled={busy || !current || !allowed}
                  onClick={() => decision.mutate({ action: "approve", reason: note })}
                >
                  {recovering ? "Retry approval" : item.revision > 1 ? "Confirm approval" : "Approve"}
                </button>
              </div>
            </div>
          </div>
        </>
      )}
      {busy && (
        <p role="status" className="small muted">
          Checking request...
        </p>
      )}
      {decision.isError && (
        <p role="alert" className="notice status-error">
          Could not confirm this request. Check access, the connection and tags. Review the latest settings before
          trying again.
        </p>
      )}
    </div>
  )
}

function DestinationSummary({ item, server }: { item: Approval; server?: Connection }) {
  const d = item.destination
  const options = useQuery(requestOptions(server && !d.managed ? server.id : ""))
  useSessionGuard(options.error)
  const profile = options.data?.qualityProfiles.find(p => p.id === d.qualityProfileId)
  const { tags, rules } = useFeatures()
  const included = ruleTags(item)
  return (
    <dl>
      <dt>Reason</dt>
      <dd>
        {item.state !== "pending"
          ? "Approval incomplete"
          : d.needsReview
            ? "Check the destination"
            : "Owner approval required"}
      </dd>
      {item.choice && (
        <>
          <dt>Choice</dt>
          <dd>{item.choice}</dd>
        </>
      )}
      <dt>Route</dt>
      <dd>{d.reason || "No route yet"}</dd>
      <dt>Destination</dt>
      <dd>{server?.name ?? "Unavailable. Edit the destination."}</dd>
      {d.managed ? (
        <>
          <dt>Settings</dt>
          <dd>Already managed. Keeps existing settings.</dd>
        </>
      ) : (
        <>
          <dt>Profile</dt>
          <dd>{profile?.name || (d.qualityProfileId ? `Profile ${d.qualityProfileId}` : "Not set")}</dd>
          <dt>Folder</dt>
          <dd>
            <code>{d.rootFolderPath || "Not set"}</code>
          </dd>
          {d.minimumAvailability && (
            <>
              <dt>Availability</dt>
              <dd>{d.minimumAvailability === "inCinemas" ? "In cinemas" : d.minimumAvailability}</dd>
            </>
          )}
        </>
      )}
      {tags && rules && !!included?.length && (
        <>
          <dt>Rule tags</dt>
          <dd>{included.map(tag => tag.label).join(", ")}</dd>
        </>
      )}
      {tags && (
        <>
          <dt>Manual tags</dt>
          <dd>{item.edits.tags?.map(tag => tag.label).join(", ") || "None"}</dd>
        </>
      )}
    </dl>
  )
}

function DestinationEditor({
  item,
  servers,
  edits,
  onChange,
  busy,
  onCancel,
  onReview,
}: {
  item: Approval
  servers: Connection[]
  edits: ApprovalEdits
  onChange: (edits: ApprovalEdits) => void
  busy: boolean
  onCancel: () => void
  onReview: () => void
}) {
  const { tags, rules } = useFeatures()
  const explicit = edits.overrideConnectionId
  const id = explicit || (item.edits.overrideConnectionId ? "" : item.destination.connectionId)
  const server = servers.find(server => server.id === id)
  const options = useQuery(requestOptions(server?.id ?? ""))
  useSessionGuard(options.error)
  const recovering = item.state !== "pending"
  const original = id === item.destination.connectionId && server?.arrGeneration === item.destination.generation
  return (
    <fieldset className="household-stack" disabled={busy}>
      <div className="household-editor">
        <label className="field">
          Destination
          <select
            value={explicit}
            onChange={event =>
              onChange({
                overrideConnectionId: event.target.value,
                qualityProfileId: 0,
                rootFolderPath: "",
                tagConnectionId: "",
              })
            }
          >
            <option value="">{rules ? "Use request rules" : "Use server defaults"}</option>
            {explicit && !server && (
              <option value={explicit} disabled>
                Unavailable
              </option>
            )}
            {servers.map(option => (
              <option
                key={option.id}
                value={option.id}
                disabled={
                  recovering &&
                  (option.id !== item.destination.connectionId || option.arrGeneration !== item.destination.generation)
                }
              >
                {option.name}
              </option>
            ))}
          </select>
        </label>
        {server && <QueryStatus pending={options.isPending} error={options.isError} retry={options.refetch} />}
        {options.isSuccess && server && (
          <Settings
            defaults
            emptyLabel={explicit || !rules ? "Use server defaults" : "Use request rules"}
            options={options.data}
            profile={edits.qualityProfileId ? String(edits.qualityProfileId) : ""}
            root={edits.rootFolderPath}
            setProfile={profile => onChange({ ...edits, qualityProfileId: Number(profile) })}
            setRoot={root => onChange({ ...edits, rootFolderPath: root })}
          />
        )}
      </div>
      {tags && (server || edits.tags?.length) && (
        <TagPicker
          key={id}
          connectionId={server?.id ?? ""}
          generation={edits.tagGeneration ?? server?.arrGeneration}
          selected={edits.tags}
          included={!explicit && original ? ruleTags(item) : undefined}
          onAdd={(tag, tagGeneration) =>
            onChange({ ...edits, tags: [...(edits.tags ?? []), tag], tagConnectionId: id, tagGeneration })
          }
          onRemove={tags =>
            onChange(
              tags.length
                ? { ...edits, tags }
                : { ...edits, tags: undefined, tagConnectionId: "", tagGeneration: undefined }
            )
          }
        />
      )}
      <p className="small muted">
        Review saves the destination for this request. You still decide whether to approve it.
      </p>
      <div className="actions">
        <button type="button" className="btn" onClick={onCancel}>
          Cancel
        </button>
        <button type="button" className="btn primary" onClick={onReview}>
          Review changes
        </button>
      </div>
    </fieldset>
  )
}
