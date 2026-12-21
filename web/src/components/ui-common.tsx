import { X } from "lucide-react"
import { useEffect, useId, useLayoutEffect, useRef, type ReactNode } from "react"
import { useSessionGuard } from "@/lib/ui-hooks"
import { APIRequestError } from "@/lib/ui-api"

export function Badge({ children, tone = "gray" }: { children: ReactNode; tone?: string }) {
  return <span className={`badge ${tone}`}>{children}</span>
}
export function StateBadge({ state }: { state: string }) {
  const tone =
    state === "Confirmed"
      ? "green"
      : state === "Mismatch"
        ? "red"
        : ["Waiting", "Held", "Retried"].includes(state)
          ? "amber"
          : state.startsWith("Sent")
            ? "info"
            : "gray"
  return <Badge tone={tone}>{state}</Badge>
}
export function Heading({
  title,
  description,
  children,
}: {
  title: string
  description: string
  children?: ReactNode
}) {
  return (
    <div className="heading">
      <div>
        <h1>{title}</h1>
        <p>{description}</p>
      </div>
      {children}
    </div>
  )
}
export function QueryStatus({ pending, error, retry }: { pending: boolean; error: unknown; retry: () => unknown }) {
  useSessionGuard(error)
  if (pending)
    return (
      <p className="status-loading" role="status">
        Loading...
      </p>
    )
  if (error)
    return (
      <div className="notice status-error" role="alert">
        {error instanceof APIRequestError ? error.message : "Could not load this information."}
        <button type="button" className="btn" onClick={() => void retry()}>
          Try again
        </button>
      </div>
    )
  return null
}
const openDialogs: HTMLElement[] = []

export function Modal({
  title,
  children,
  footer,
  panel = false,
  onClose,
  busy = false,
}: {
  title: string
  children: ReactNode
  footer?: ReactNode
  panel?: boolean
  onClose: () => void
  busy?: boolean
}) {
  const id = useId()
  const ref = useRef<HTMLElement>(null)
  const closeRef = useRef(onClose)
  const busyRef = useRef(busy)
  useLayoutEffect(() => {
    closeRef.current = onClose
    if (busyRef.current === busy) return
    busyRef.current = busy
    const dialog = ref.current
    const active = document.activeElement
    if (dialog && openDialogs.at(-1) === dialog && (!dialog.contains(active) || active?.matches(":disabled")))
      dialog.focus()
  }, [busy, onClose])
  useEffect(() => {
    const previous = document.activeElement
    const dialog = ref.current
    if (!dialog) return
    const above = openDialogs.findIndex(open => dialog.compareDocumentPosition(open) & Node.DOCUMENT_POSITION_FOLLOWING)
    if (above === -1) openDialogs.push(dialog)
    else openDialogs.splice(above, 0, dialog)
    if (openDialogs.at(-1) === dialog) dialog.focus()
    document.body.classList.add("modalopen")
    function keydown(event: KeyboardEvent) {
      if (openDialogs.at(-1) !== dialog) return
      if (event.key === "Escape" && !busyRef.current) closeRef.current()
      if (event.key !== "Tab") return
      const focusable = Array.from(
        dialog.querySelectorAll<HTMLElement>(
          "button:not(:disabled),input:not(:disabled),select:not(:disabled),textarea:not(:disabled),a[href],summary"
        )
      ).filter(element => {
        const container = element.matches("summary") ? element.parentElement?.parentElement : element
        return !container?.closest("details:not([open])")
      })
      const first = focusable[0]
      const last = focusable.at(-1)
      if (!first) {
        event.preventDefault()
        return
      }
      const outside = document.activeElement === dialog || !dialog.contains(document.activeElement)
      if (event.shiftKey && (document.activeElement === first || outside)) {
        event.preventDefault()
        last?.focus()
      } else if (!event.shiftKey && (document.activeElement === last || outside)) {
        event.preventDefault()
        first.focus()
      }
    }
    document.addEventListener("keydown", keydown)
    return () => {
      const wasTop = openDialogs.at(-1) === dialog
      openDialogs.splice(openDialogs.indexOf(dialog), 1)
      if (openDialogs.length === 0) document.body.classList.remove("modalopen")
      document.removeEventListener("keydown", keydown)
      if (!wasTop) return
      if (previous instanceof HTMLElement && previous.isConnected && previous !== document.body) previous.focus()
      else openDialogs.at(-1)?.focus()
    }
  }, [])
  return (
    <>
      <button
        type="button"
        aria-label="Dismiss dialog"
        tabIndex={-1}
        className="backdrop"
        onClick={() => {
          if (!busy) onClose()
        }}
      />
      <section
        className={`dialog ${panel ? "panel" : ""}`}
        role="dialog"
        aria-modal="true"
        aria-labelledby={id}
        tabIndex={-1}
        ref={ref}
      >
        <div className="dialoghead">
          <h2 id={id}>{title}</h2>
          <button type="button" className="btn ghost" aria-label="Close panel" onClick={onClose} disabled={busy}>
            <X className="icon" />
          </button>
        </div>
        <div className="dialogbody">{children}</div>
        {footer && <div className="dialogfoot">{footer}</div>}
      </section>
    </>
  )
}
