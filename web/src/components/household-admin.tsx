import { useFeatures } from "@/lib/groups"
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query"
import { Users } from "lucide-react"
import { useState } from "react"
import { QueryStatus } from "@/components/ui-common"
import {
  createRequester,
  householdSources,
  requesters,
  saveHouseholdSource,
  updateRequester,
  type HouseholdSource,
  type Requester,
  type RequestPermissions,
} from "@/lib/approvals"
import { isUnauthorized } from "@/lib/auth-error"
import { connectionOptions, type Connection } from "@/lib/connections"
import type { HouseholdKind } from "@/lib/household"
import { useSessionGuard } from "@/lib/ui-hooks"
import "./household-admin.css"

export { ApprovalQueue } from "./household-admin-queue"

const kinds = [
  { kind: "movie", server: "radarr", grant: "movies", auto: "autoMovies", label: "Movie" },
  { kind: "tv", server: "sonarr", grant: "tv", auto: "autoTV", label: "TV" },
] as const

export function HouseholdAccounts() {
  const accounts = useQuery(requesters)
  const [adding, setAdding] = useState(false)
  const [message, setMessage] = useState("")
  return (
    <section className="card household-admin" aria-labelledby="household-heading">
      <div className="cardhead">
        <div>
          <h2 id="household-heading" className="app-label">
            <Users className="icon" />
            Household accounts
          </h2>
          <p className="subtitle">Requesters can follow their own requests and downloads.</p>
        </div>
        {!adding && (
          <button
            type="button"
            className="btn"
            onClick={() => {
              setAdding(true)
              setMessage("")
            }}
          >
            Add requester
          </button>
        )}
      </div>
      <div className="cardbody household-stack">
        {adding && (
          <AccountForm
            onClose={result => {
              setAdding(false)
              setMessage(result)
            }}
          />
        )}
        {message && (
          <p className="small muted" role="status">
            {message}
          </p>
        )}
        <QueryStatus
          pending={accounts.isPending}
          error={isUnauthorized(accounts.error) ? accounts.error : accounts.isError}
          retry={accounts.refetch}
        />
        {accounts.isSuccess && accounts.data.map(account => <AccountRow key={account.id} account={account} />)}
        {accounts.isSuccess && !accounts.data.length && !adding && <p className="small muted">No requesters yet.</p>}
        <HouseholdDefaults />
      </div>
    </section>
  )
}

function AccountRow({ account }: { account: Requester }) {
  const [editing, setEditing] = useState(false)
  const [message, setMessage] = useState("")
  const permissions = kinds
    .filter(item => account[item.grant])
    .map(item => `${item.label === "Movie" ? "Movies" : item.label} · ${account[item.auto] ? "Automatic" : "Manual"}`)
  return (
    <section className="household-stack household-row" aria-label={account.username}>
      <div className="household-line">
        <div>
          <h3>{account.username}</h3>
          <p className="small muted">
            {account.enabled ? permissions.join(" / ") || "No request access" : "Account disabled"}
          </p>
        </div>
        {!editing && (
          <button
            type="button"
            className="btn"
            onClick={() => {
              setEditing(true)
              setMessage("")
            }}
          >
            Edit access
          </button>
        )}
      </div>
      {editing && (
        <AccountForm
          key={JSON.stringify(account)}
          account={account}
          onClose={result => {
            setEditing(false)
            setMessage(result)
          }}
        />
      )}
      {message && (
        <p className="small muted" role="status">
          {message}
        </p>
      )}
    </section>
  )
}

function AccountForm({ account, onClose }: { account?: Requester; onClose: (message: string) => void }) {
  const [grants, setGrants] = useState<RequestPermissions>(
    account ?? {
      enabled: true,
      movies: false,
      tv: false,
      autoMovies: false,
      autoTV: false,
    }
  )
  const client = useQueryClient()
  const [pending, setPending] = useState(false)
  const [error, setError] = useState<unknown>(null)
  useSessionGuard(error)
  async function save(request: Promise<Requester>) {
    setPending(true)
    setError(null)
    try {
      const result = await request
      await client.cancelQueries({ queryKey: requesters.queryKey })
      await client.invalidateQueries({ queryKey: requesters.queryKey })
      onClose(account ? (result.enabled ? "Access saved." : "Account disabled.") : `Created ${result.username}.`)
    } catch (cause) {
      setError(cause)
    } finally {
      setPending(false)
    }
  }
  return (
    <form
      onSubmit={event => {
        event.preventDefault()
        const form = new FormData(event.currentTarget)
        void save(
          account
            ? updateRequester(account.id, grants)
            : createRequester(String(form.get("username")), String(form.get("password")), grants)
        )
      }}
    >
      <fieldset className="household-stack" disabled={pending}>
        {!account && (
          <div className="household-pair">
            <label className="field">
              Username
              <input name="username" required autoComplete="off" />
            </label>
            <label className="field">
              Password
              <input name="password" type="password" autoComplete="new-password" required minLength={12} />
              <span className="hint">At least 12 characters</span>
            </label>
          </div>
        )}
        <div className="household-pair">
          {kinds.map(({ kind, label, grant, auto }) => (
            <div key={kind}>
              <PermissionSwitch
                label={`Allow ${kind === "movie" ? "movie" : label} requests`}
                checked={grants[grant]}
                onChange={allowed => setGrants({ ...grants, [grant]: allowed, [auto]: allowed && grants[auto] })}
              />
              <PermissionSwitch
                label={`Auto-approve ${kind === "movie" ? "movies" : label}`}
                checked={grants[auto]}
                disabled={!grants[grant]}
                onChange={allowed => setGrants({ ...grants, [auto]: allowed })}
              />
            </div>
          ))}
        </div>
        <p className="small muted">
          Auto-approval applies to new requests only. Pending requests still need your decision.
        </p>
        {!!error && (
          <p className="notice status-error" role="alert">
            {account
              ? "Could not save access. Reload the account and try again."
              : "Could not create this account. Check the username and password."}
          </p>
        )}
        <div className="actions">
          {account && (
            <button
              type="button"
              className={account.enabled ? "btn danger" : "btn"}
              onClick={() => void save(updateRequester(account.id, { ...grants, enabled: !grants.enabled }))}
            >
              {account.enabled ? "Disable account" : "Enable account"}
            </button>
          )}
          <button className="btn" type="button" onClick={() => onClose("")}>
            Cancel
          </button>
          <button className="btn primary" type="submit">
            {pending ? "Saving..." : account ? "Save changes" : "Create account"}
          </button>
        </div>
      </fieldset>
    </form>
  )
}

function PermissionSwitch({
  label,
  checked,
  disabled,
  onChange,
}: {
  label: string
  checked: boolean
  disabled?: boolean
  onChange: (checked: boolean) => void
}) {
  return (
    <label className="watch-switch">
      <input
        type="checkbox"
        role="switch"
        aria-checked={checked}
        checked={checked}
        disabled={disabled}
        onChange={event => onChange(event.target.checked)}
      />
      <span className="toggle" aria-hidden="true" />
      {label}
    </label>
  )
}

function HouseholdDefaults() {
  const f = useFeatures()
  const sources = useQuery(householdSources)
  const servers = useQuery(connectionOptions)
  useSessionGuard(sources.error)
  useSessionGuard(servers.error)
  return (
    <section className="household-row household-stack" aria-labelledby="source-heading">
      <div>
        <h3 id="source-heading">Household defaults</h3>
        <p className="small muted">
          Choose where to look up titles. {f.rules && "Request rules can send a title to another server."}
        </p>
      </div>
      <QueryStatus
        pending={sources.isPending || servers.isPending}
        error={sources.isError || servers.isError}
        retry={() => {
          void sources.refetch()
          void servers.refetch()
        }}
      />
      {sources.isSuccess && servers.isSuccess && (
        <div className="household-pair">
          {kinds.map(({ kind, label, server }) => {
            if (!f[kind]) return null
            const saved = sources.data[kind]
            return (
              <SourceField
                key={kind}
                kind={kind}
                label={label}
                saved={saved}
                servers={servers.data.filter(item => item.kind === server && f.allows("requests", item.id))}
              />
            )
          })}
        </div>
      )}
    </section>
  )
}

function SourceField({
  kind,
  label,
  saved,
  servers,
}: {
  kind: HouseholdKind
  label: string
  saved?: HouseholdSource
  servers: Connection[]
}) {
  const [choice, setChoice] = useState<HouseholdSource>()
  const client = useQueryClient()
  const save = useMutation({
    mutationFn: (source: HouseholdSource) => saveHouseholdSource(kind, source),
    onSuccess: async () => {
      await client.invalidateQueries({ queryKey: householdSources.queryKey })
      setChoice(undefined)
    },
    onError: () => client.invalidateQueries({ queryKey: connectionOptions.queryKey }),
  })
  useSessionGuard(save.error)
  const selection = choice ?? saved
  const stale =
    !!selection?.connectionId &&
    !servers.some(server => server.id === selection.connectionId && server.arrGeneration === selection.arrGeneration)
  const only = servers.length === 1 && servers[0].arrGeneration !== undefined ? servers[0] : undefined
  const automatic = only ? `Automatic · ${only.name}` : servers.length ? "No default" : "No connection"
  const changed =
    choice &&
    (choice.connectionId !== (saved?.connectionId ?? "") || choice.arrGeneration !== (saved?.arrGeneration ?? 0))
  return (
    <div className="household-stack">
      <label className="field">
        {label} source
        <select
          disabled={save.isPending || (!servers.length && !saved)}
          value={stale ? "stale" : (selection?.connectionId ?? "")}
          onChange={event => {
            save.reset()
            const server = servers.find(item => item.id === event.target.value)
            if (!event.target.value) setChoice({ connectionId: "", arrGeneration: 0 })
            else if (server && server.arrGeneration !== undefined)
              setChoice({ connectionId: server.id, arrGeneration: server.arrGeneration })
          }}
        >
          {stale && (
            <option disabled value="stale">
              Unavailable
            </option>
          )}
          <option value="">{automatic}</option>
          {servers.map(item => (
            <option key={item.id} value={item.id} disabled={item.arrGeneration === undefined}>
              {item.name}
              {item.arrGeneration === undefined && " (unavailable)"}
            </option>
          ))}
        </select>
      </label>
      {stale ? (
        <p className="small status-error" role="alert">
          This server changed or was removed. Choose a source again.
        </p>
      ) : (
        !selection?.connectionId &&
        !only && (
          <p className="small muted">
            {servers.length === 1
              ? "This connection is unavailable."
              : servers.length
                ? "Choose a default when more than one server is connected."
                : `Add a ${kind === "movie" ? "Radarr" : "Sonarr"} connection first.`}
          </p>
        )
      )}
      {changed && !stale && (
        <button type="button" className="btn" disabled={save.isPending} onClick={() => save.mutate(choice)}>
          Save {kind === "tv" ? "TV" : "movie"} source
        </button>
      )}
      {save.isError && (
        <p className="small status-error" role="alert">
          Could not save this source. Check the connection and choose again.
        </p>
      )}
      {save.isSuccess && (
        <p className="small muted" role="status">
          Source saved.
        </p>
      )}
    </div>
  )
}
