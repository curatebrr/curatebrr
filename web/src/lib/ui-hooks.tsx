import { type InvalidateQueryFilters, useQueryClient } from "@tanstack/react-query"
import { useNavigate } from "@tanstack/react-router"
import { useEffect, useRef, useState } from "react"
import { AuthRequestError, isUnauthorized } from "@/lib/auth"
import { APIRequestError } from "@/lib/ui-api"

export function useSessionGuard(error: unknown) {
  const navigate = useNavigate()
  const client = useQueryClient()
  useEffect(() => {
    if (isUnauthorized(error)) {
      client.clear()
      void navigate({ to: "/sign-in", replace: true })
    }
  }, [error, navigate, client])
}
export function useAction(invalidate: InvalidateQueryFilters = { queryKey: ["ui"] }) {
  const [pending, setPending] = useState(false)
  const [message, setMessage] = useState("")
  const [error, setError] = useState<unknown>(null)
  const busy = useRef(false)
  const client = useQueryClient()
  useSessionGuard(error)
  async function run(action: () => Promise<unknown>, success: string, after?: () => void) {
    if (busy.current) return
    busy.current = true
    setPending(true)
    setMessage("")
    setError(null)
    try {
      await action()
      setMessage(success)
      after?.()
      await client.invalidateQueries(invalidate)
    } catch (cause) {
      setError(cause)
    } finally {
      busy.current = false
      setPending(false)
    }
  }
  return {
    pending,
    run,
    feedback: (
      <>
        {error && !isUnauthorized(error) ? (
          <p className="notice status-error" role="alert">
            {error instanceof APIRequestError || error instanceof AuthRequestError
              ? error.message
              : "Request failed. Check the connection and try again."}
          </p>
        ) : null}
        {message && (
          <p className="notice neutral" role="status">
            {message}
          </p>
        )}
      </>
    ),
  }
}
