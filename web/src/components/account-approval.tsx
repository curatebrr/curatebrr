import { ExternalLink, LoaderCircle } from "lucide-react"
import { useEffect, useEffectEvent, useRef, useState, type MouseEvent } from "react"
import { appPath } from "@/lib/app-path"
import { openApprovalWindow } from "@/lib/approval-window"
import { isUnauthorized } from "@/lib/auth-error"
import {
  cancelAccount,
  kindNames,
  pollAccount,
  startAccount,
  type AccountKind,
  type AccountPurpose,
  type AccountStart,
  type PollResult,
} from "@/lib/accounts"
import { useSessionGuard } from "@/lib/ui-hooks"
import { APIRequestError } from "@/lib/ui-api"

const plexPollMs = 2000

type Step =
  | { step: "idle" }
  | { step: "starting" }
  | { step: "waiting"; start: AccountStart; polls: number; opened: boolean }
  | { step: "failed"; cause: unknown }

function message(cause: unknown, kind: AccountKind) {
  return cause instanceof APIRequestError ? cause.message : `Could not reach ${kindNames[kind]}. Try again.`
}

/**
 * Signs in to Plex or Silo and checks until the server answers. Plex opens in a window of its
 * own whose address carries the code, so the person only allows curatebrr there; Silo shows
 * its pairing code. Only one runs at a time on a page.
 */
export function AccountApproval({
  purpose,
  kind,
  label,
  primary,
  disabled,
  onActive,
  onDone,
}: {
  purpose: AccountPurpose
  kind: AccountKind
  label: string
  primary?: boolean
  disabled?: boolean
  onActive?: (active: boolean) => void
  onDone: (result: Exclude<PollResult, { state: "pending" }>) => void | Promise<void>
}) {
  const [state, setState] = useState<Step>({ step: "idle" })
  const approvalWindow = useRef<Window | null>(null)
  useSessionGuard(state.step === "failed" ? state.cause : null)
  const finish = useEffectEvent(onDone)
  const activeChange = useEffectEvent((active: boolean) => onActive?.(active))
  const active = state.step === "starting" || state.step === "waiting"
  useEffect(() => {
    if (!active) return
    activeChange(true)
    return () => {
      activeChange(false)
      approvalWindow.current?.close()
      approvalWindow.current = null
    }
  }, [active])

  useEffect(() => {
    if (state.step !== "waiting") return
    let stopped = false
    const delay = state.polls === 0 ? 0 : (state.start.interval ?? 0) * 1000 || plexPollMs
    const timer = setTimeout(() => {
      void pollAccount(purpose, kind).then(
        async result => {
          if (stopped) return
          if (result.state === "pending") {
            setState({ ...state, polls: state.polls + 1 })
            return
          }
          setState({ step: "idle" })
          await finish(result)
        },
        (cause: unknown) => {
          if (!stopped) setState({ step: "failed", cause })
        }
      )
    }, delay)
    return () => {
      stopped = true
      clearTimeout(timer)
    }
  }, [state, purpose, kind])

  async function begin() {
    const opened = kind === "plex" ? openApprovalWindow("about:blank") : null
    approvalWindow.current = opened
    setState({ step: "starting" })
    try {
      const start = await startAccount(purpose, kind)
      if (opened && !opened.closed) opened.location.href = start.authUrl
      setState({ step: "waiting", start, polls: 0, opened: opened !== null })
    } catch (cause) {
      setState({ step: "failed", cause })
    }
  }

  function reopen(event: MouseEvent) {
    const opened = approvalWindow.current
    if (!opened || opened.closed) return
    event.preventDefault()
    opened.focus()
  }

  function cancel() {
    setState({ step: "idle" })
    void cancelAccount(purpose).catch(() => undefined)
  }

  if (state.step === "waiting" && kind === "silo") {
    return (
      <div className="approval">
        <p className="small muted">Open Silo, sign in, and approve this code. This page continues on its own.</p>
        <p className="approval-code">
          <span className="sr-only">Silo code </span>
          {state.start.code}
        </p>
        <p className="small muted approval-warning">Only approve codes you started here.</p>
        <div className="actions">
          <a href={state.start.authUrl} target="_blank" rel="noopener noreferrer" className="btn primary">
            <ExternalLink className="icon" />
            Open Silo
          </a>
          <button type="button" className="btn" onClick={cancel}>
            Cancel
          </button>
        </div>
        <p className="small muted" role="status">
          Waiting for approval…
        </p>
      </div>
    )
  }
  if (state.step === "waiting") {
    const blocked = !state.opened
    return (
      <div className="approval">
        <p className="approval-status" role="status">
          <LoaderCircle className="icon approval-spin" aria-hidden="true" />
          Waiting for Plex…
        </p>
        <p className="small muted">
          {blocked ? "Open Plex and allow curatebrr." : "Allow curatebrr in the Plex window."} This page continues on
          its own.
        </p>
        <div className="actions">
          <a
            href={state.start.authUrl}
            target="_blank"
            rel="noopener noreferrer"
            className={blocked ? "btn primary" : "btn"}
            onClick={reopen}
          >
            <ExternalLink className="icon" />
            {blocked ? "Open Plex" : "Show Plex"}
          </a>
          <button type="button" className="btn" onClick={cancel}>
            Cancel
          </button>
        </div>
      </div>
    )
  }
  return (
    <div className="approval-start">
      <button
        type="button"
        className={primary ? "btn primary" : "btn"}
        disabled={disabled || state.step === "starting"}
        onClick={() => void begin()}
      >
        {kind === "plex" && purpose === "sign-in" && <img src={appPath("/plex.svg")} alt="" width="20" height="20" />}
        {state.step === "starting" ? `Starting ${kindNames[kind]} sign-in…` : label}
      </button>
      {state.step === "failed" && !isUnauthorized(state.cause) && (
        <p className="status-error small" role="alert">
          {message(state.cause, kind)}
        </p>
      )}
    </div>
  )
}
