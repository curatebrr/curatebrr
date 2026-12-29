import { useFeatures } from "@/lib/groups"
import { HouseholdAccounts } from "@/components/household-admin"
import { useSessionGuard } from "@/lib/ui-hooks"
import { useQuery, useQueryClient } from "@tanstack/react-query"
import { useNavigate } from "@tanstack/react-router"
import { KeyRound } from "lucide-react"
import { useCallback, useRef, useState } from "react"
import { Badge, Heading } from "@/components/ui-common"
import { APIKeyDialog } from "@/components/api-key-dialog"
import { ProfileLinks } from "@/components/profile-links"
import { LinkedAccounts } from "@/components/linked-accounts"
import { ownerOptions, signOut } from "@/lib/auth"
import { AuthRequestError, isUnauthorized } from "@/lib/auth-error"

export function AccountScreen() {
  const { household } = useFeatures()
  const owner = useQuery(ownerOptions)
  const navigate = useNavigate()
  const queryClient = useQueryClient()
  const [generatedKey, setGeneratedKey] = useState(false)
  const keySet = generatedKey || (owner.isError ? undefined : owner.data?.apiKeySet)
  const [keyDialog, setKeyDialog] = useState<{ rotate: boolean } | null>(null)
  const generated = useCallback(() => {
    setGeneratedKey(true)
    queryClient.setQueryData(ownerOptions.queryKey, data => (data ? { ...data, apiKeySet: true } : data))
  }, [queryClient])
  function closeKeyDialog() {
    setKeyDialog(null)
    queryClient.setQueryData(ownerOptions.queryKey, data =>
      data?.apiKeySet === false ? { ...data, apiKeySet: undefined } : data
    )
  }
  const [pending, setPending] = useState(false)
  const busy = useRef(false)
  const [error, setError] = useState<unknown>(null)
  useSessionGuard(error || owner.error)
  async function handleSignOut() {
    if (busy.current) return
    busy.current = true
    setPending(true)
    setError(null)
    try {
      await signOut()
      queryClient.clear()
      await navigate({ to: "/sign-in", replace: true })
    } catch (cause) {
      setError(cause)
    } finally {
      busy.current = false
      setPending(false)
    }
  }
  return (
    <>
      <Heading
        title="Account"
        description={owner.data ? `Signed in as ${owner.data.username}.` : "Loading your account."}
      />
      {owner.isError && !isUnauthorized(owner.error) && (
        <p className="notice status-error" role="alert">
          Could not load your account. Reload to try again.
        </p>
      )}
      <div className="account">
        <section className="card" aria-labelledby="account-api-key">
          <div className="cardhead">
            <div>
              <h2 id="account-api-key" className="app-label">
                <KeyRound className="icon" />
                Integration API key
              </h2>
              <p className="subtitle">Use the X-API-Key header for integrations.</p>
            </div>
            <Badge>{keySet ? "•••• · Set" : "Write-only"}</Badge>
          </div>
          <div className="cardbody account-body">
            <p className="small muted">
              Rotating immediately invalidates the previous key. API keys are never displayed.
            </p>
            <div className="actions">
              <button
                type="button"
                className="btn primary"
                disabled={pending}
                onClick={() => setKeyDialog({ rotate: keySet !== false })}
              >
                {keySet === false ? "Generate API key" : "Rotate API key"}
              </button>
              {keySet && (
                <p className="small muted" role="status">
                  API key set.
                </p>
              )}
            </div>
          </div>
        </section>
        <section className="card" aria-labelledby="account-session">
          <div className="cardhead">
            <div>
              <h2 id="account-session">Session</h2>
              <p className="subtitle">Sign in with your curatebrr password or a linked sign-in account.</p>
            </div>
            <button type="button" className="btn" disabled={pending} onClick={() => void handleSignOut()}>
              {pending ? "Signing out..." : "Sign out"}
            </button>
          </div>
          {error && !isUnauthorized(error) ? (
            <div className="cardbody">
              <p className="status-error" role="alert">
                {error instanceof AuthRequestError
                  ? error.message
                  : "Request failed. Check the connection and try again."}
              </p>
            </div>
          ) : null}
        </section>
        <LinkedAccounts />
        {owner.data && <ProfileLinks key={owner.data.username} username={owner.data.username} />}
        {household && <HouseholdAccounts />}
      </div>
      {keyDialog && <APIKeyDialog rotate={keyDialog.rotate} onGenerated={generated} onClose={closeKeyDialog} />}
    </>
  )
}
