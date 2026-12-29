import { type InvalidateQueryFilters, useQueryClient } from "@tanstack/react-query"
import { useRouter } from "@tanstack/react-router"
import { useCallback, useEffect, useRef, useState } from "react"
import { signInReturnTo } from "@/lib/auth"
import { AuthRequestError, isUnauthorized } from "@/lib/auth-error"
import { APIRequestError } from "@/lib/ui-api"

export function useSessionExpired() {
  const router = useRouter()
  const client = useQueryClient()
  return useCallback(() => {
    const { pathname, publicHref } = router.latestLocation
    if (pathname === "/sign-in") return
    client.clear()
    void router.navigate({ to: "/sign-in", search: { returnTo: signInReturnTo(publicHref) }, replace: true })
  }, [client, router])
}

export function useSessionGuard(error: unknown) {
  const expire = useSessionExpired()
  useEffect(() => {
    if (isUnauthorized(error)) expire()
  }, [error, expire])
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
