import { ExternalLink } from "lucide-react"
import { useEffect, useEffectEvent, useRef, useState, type FormEvent, type MouseEvent } from "react"
import { Input } from "@/components/ui/input"
import { kindNames, type AccountPurpose, type ProfileKind } from "@/lib/accounts"
import { openApprovalWindow, reserveApproval } from "@/lib/approval-window"
import { credentialsSchema } from "@/lib/auth"
import { isUnauthorized } from "@/lib/auth-error"
import {
  browserHTTP,
  cancelProfile,
  pollQuickConnect,
  startQuickConnect,
  verifyEmby,
  type Challenge,
  type Provider,
  type QuickConnectKind,
} from "@/lib/profiles"
import { APIRequestError } from "@/lib/ui-api"

type Proof = {
  purpose: AccountPurpose
  onDone: () => void
}

const expired = "Quick Connect expired. Start again."

function failure(cause: unknown, purpose: AccountPurpose) {
  if (isUnauthorized(cause))
    return purpose === "sign-in"
      ? "Could not verify a linked profile. Sign in with your curatebrr password to check your links in Account."
      : "Could not verify your profile. Check your details and try again."
  if (cause instanceof APIRequestError) {
    if (cause.status === 410) return expired
    if (cause.status === 429) return "Too many attempts. Try again in a minute."
    if (cause.status === 409 && purpose === "link") return "Could not link this profile. Check your existing links."
    if (cause.status === 403 && purpose === "link") return cause.message
  }
  return "Profile verification is unavailable. Try again later."
}

function QuickConnect({
  purpose,
  kind,
  provider,
  reserved,
  onDone,
}: Proof & { kind: QuickConnectKind; provider: string; reserved: () => Window | null }) {
  const [challenge, setChallenge] = useState<Challenge>()
  const [error, setError] = useState("")
  const approval = useRef<Window | null>(null)
  const takeReserved = useEffectEvent(reserved)
  const finish = useEffectEvent(onDone)
  useEffect(() => {
    const run = new AbortController()
    const { signal } = run
    let timer: ReturnType<typeof setTimeout>
    let started = false
    function closeApproval() {
      approval.current?.close()
      approval.current = null
    }
    function stop() {
      clearTimeout(timer)
      run.abort()
      closeApproval()
      if (started) void cancelProfile(purpose).catch(() => undefined)
      started = false
    }
    async function check(current?: Challenge) {
      try {
        started = true
        if (!current) approval.current = takeReserved()
        const pending = current ?? (await startQuickConnect(purpose, kind, provider, signal))
        if (signal.aborted) return
        const remaining = Date.parse(pending.expiresAt) - Date.now()
        if (remaining <= 0) {
          stop()
          setError(expired)
          return
        }
        if (!current) {
          setChallenge(pending)
          const opened = approval.current
          if (opened && !opened.closed && pending.approveUrl) opened.location.replace(pending.approveUrl)
        } else if (await pollQuickConnect(purpose, kind, current.attempt, signal)) {
          if (signal.aborted) return
          started = false
          closeApproval()
          finish()
          return
        }
        if (!signal.aborted) timer = setTimeout(() => void check(pending), Math.min(remaining, pending.interval * 1000))
      } catch (cause) {
        if (signal.aborted) return
        stop()
        setError(failure(cause, purpose))
      }
    }
    // Starting after mount avoids issuing a second code during a StrictMode remount.
    timer = setTimeout(() => void check(), 0)
    function hide() {
      stop()
      setError("Quick Connect was canceled. Start again.")
    }
    window.addEventListener("pagehide", hide)
    return () => {
      window.removeEventListener("pagehide", hide)
      stop()
    }
  }, [purpose, kind, provider])

  function openSilo(event: MouseEvent<HTMLAnchorElement>, address: string) {
    const current = approval.current
    if (current && !current.closed) {
      event.preventDefault()
      current.focus()
      return
    }
    approval.current = openApprovalWindow(address)
    if (approval.current) event.preventDefault()
  }

  if (error)
    return (
      <p className="status-error" role="alert">
        {error}
      </p>
    )
  if (!challenge) return <p role="status">Starting Quick Connect…</p>
  const { approveUrl } = challenge
  if (kind === "silo" && approveUrl)
    return (
      <>
        <p>Approve your profile in the Silo window. Only approve a request you started here.</p>
        <a
          href={approveUrl}
          target="_blank"
          rel="noopener noreferrer"
          className="btn primary"
          onClick={event => openSilo(event, approveUrl)}
        >
          <ExternalLink className="icon" />
          Open Silo
        </a>
        <p className="muted" role="status">
          Waiting for approval…
        </p>
      </>
    )
  return (
    <>
      <p>In Jellyfin, open Quick Connect and enter this code. Only approve a code you requested here.</p>
      <p className="approval-code">
        <span className="sr-only">Quick Connect code </span>
        {challenge.code}
      </p>
      <p className="muted" role="status">
        Waiting for approval…
      </p>
    </>
  )
}

function EmbyForm({ purpose, provider, onDone }: Proof & { provider: string }) {
  const current = useRef<AbortController | null>(null)
  const [pending, setPending] = useState(false)
  const [error, setError] = useState("")
  const fields = useRef<HTMLFormElement>(null)
  useEffect(() => {
    function clear() {
      current.current?.abort()
      fields.current?.reset()
    }
    window.addEventListener("pagehide", clear)
    return () => {
      window.removeEventListener("pagehide", clear)
      clear()
    }
  }, [])

  async function submit(event: FormEvent<HTMLFormElement>) {
    event.preventDefault()
    if (current.current) return
    const form = event.currentTarget
    const credentials = credentialsSchema.safeParse(Object.fromEntries(new FormData(form)))
    form.reset()
    if (!credentials.success) {
      setError("Enter your Emby username and password.")
      return
    }
    const run = new AbortController()
    current.current = run
    setPending(true)
    setError("")
    try {
      await verifyEmby(purpose, provider, credentials.data, run.signal)
      if (!run.signal.aborted) onDone()
    } catch (cause) {
      if (!run.signal.aborted) setError(failure(cause, purpose))
    } finally {
      current.current = null
      setPending(false)
    }
  }

  return (
    <form ref={fields} onSubmit={submit} autoComplete="off">
      <p>Use your Emby credentials once to verify this profile. curatebrr keeps no password or token.</p>
      <label className="field" htmlFor="emby-username">
        Emby username
        <Input id="emby-username" name="username" required autoComplete="off" disabled={pending} />
      </label>
      <label className="field" htmlFor="emby-password">
        Emby password
        <Input id="emby-password" name="password" type="password" required autoComplete="off" disabled={pending} />
      </label>
      {error && (
        <p className="status-error" role="alert">
          {error}
        </p>
      )}
      <button className="btn primary" type="submit" disabled={pending}>
        {pending ? "Verifying…" : purpose === "link" ? "Link Emby" : "Sign in"}
      </button>
    </form>
  )
}

export function ProfileProof({
  kind,
  choices,
  purpose,
  approval: reserved = null,
  onDone,
  onCancel,
}: Proof & {
  kind: ProfileKind
  choices: Provider[]
  /** The window reserveApproval opened in the click that showed this proof. */
  approval?: Window | null
  onCancel: () => void
}) {
  // Pin the selected label and transport. A refetch must never send credentials to a replacement.
  const [selected, select] = useState(choices.length === 1 ? choices[0] : null)
  const [accepted, setAccepted] = useState(false)
  const approval = useRef(reserved)
  const take = () => {
    const opened = approval.current
    approval.current = null
    return opened
  }
  const mounted = useRef(false)
  useEffect(() => {
    mounted.current = true
    return () => {
      mounted.current = false
      queueMicrotask(() => {
        if (!mounted.current) approval.current?.close()
      })
    }
  }, [])
  const valid =
    selected &&
    choices.some(p => p.id === selected.id && p.label === selected.label && p.insecure === selected.insecure)
  const name = kindNames[kind]
  return (
    <div className="profile-proof">
      {choices.length === 0 || (selected && !valid) ? (
        <p role="alert">This sign-in option changed. Cancel and choose again.</p>
      ) : !selected ? (
        <>
          <p>Choose a {name} sign-in.</p>
          {choices.map(p => (
            <button
              type="button"
              className="btn"
              key={p.id}
              onClick={() => {
                approval.current = reserveApproval(kind, [p])
                select(p)
              }}
            >
              {p.label}
            </button>
          ))}
        </>
      ) : (
        <>
          <p className="muted">
            {name} · {selected.label}
          </p>
          {(selected.insecure || browserHTTP()) && !accepted ? (
            <>
              <p className="notice" role="alert">
                This connection uses unencrypted HTTP. Someone on the network could intercept{" "}
                {kind === "emby" ? "your Emby password" : "your Quick Connect approval"} and access your account.
                Continue only on a trusted network.
              </p>
              <button
                className="btn"
                type="button"
                onClick={() => {
                  if (kind === "silo") approval.current = openApprovalWindow("about:blank")
                  setAccepted(true)
                }}
              >
                Continue over HTTP
              </button>
            </>
          ) : kind === "emby" ? (
            <EmbyForm purpose={purpose} provider={selected.id} onDone={onDone} />
          ) : (
            <QuickConnect purpose={purpose} kind={kind} provider={selected.id} reserved={take} onDone={onDone} />
          )}
        </>
      )}
      <button className="btn" type="button" onClick={onCancel}>
        Cancel
      </button>
    </div>
  )
}
