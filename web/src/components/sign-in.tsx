import { useQueryClient } from "@tanstack/react-query"
import { Link, useNavigate, useSearch } from "@tanstack/react-router"
import { useEffect, useState, type FormEvent } from "react"
import { AuthLayout } from "@/components/auth-layout"
import { Button } from "@/components/ui/button"
import { Input } from "@/components/ui/input"
import { ProfileSignIn } from "@/components/profile-links"
import { AccountApproval } from "@/components/account-approval"
import { kindNames, signInKinds, type AccountKind } from "@/lib/accounts"
import { announceSessionChange, credentialsSchema, submitCredentials } from "@/lib/auth"
import { AuthRequestError } from "@/lib/auth-error"
import { appBase } from "@/lib/app-path"

export function SignIn({ mode }: { mode: "setup" | "sign-in" }) {
  const setup = mode === "setup"
  useEffect(() => {
    document.title = `${setup ? "Set up" : "Sign in"} · curatebrr`
  }, [setup])
  const navigate = useNavigate()
  const search = useSearch({ strict: false })
  const queryClient = useQueryClient()
  const [pending, setPending] = useState(false)
  const [error, setError] = useState("")
  const [ownerExists, setOwnerExists] = useState(false)
  const [approving, setApproving] = useState<AccountKind | null>(null)

  async function finishSignIn() {
    queryClient.clear()
    announceSessionChange()
    await navigate({ href: setup ? appBase : (search.returnTo ?? appBase), replace: true })
  }

  async function handleSubmit(event: FormEvent<HTMLFormElement>) {
    event.preventDefault()
    if (pending || approving !== null) return
    const form = event.currentTarget
    const values = new FormData(form)
    const credentials = credentialsSchema.safeParse({
      username: values.get("username"),
      password: values.get("password"),
    })
    setError("")
    if (!credentials.success) {
      setError(credentials.error.issues[0].message)
      return
    }
    if (setup && values.get("confirmPassword") !== credentials.data.password) {
      setError("Passwords do not match.")
      return
    }
    setPending(true)
    try {
      await submitCredentials(mode, credentials.data)
      form.reset()
      await finishSignIn()
    } catch (cause) {
      if (cause instanceof AuthRequestError && cause.status === 401) {
        setError("Username or password is incorrect.")
      } else if (cause instanceof AuthRequestError && cause.status === 409) {
        setOwnerExists(true)
        setError("An owner account already exists. Sign in with that account.")
      } else {
        setError(setup ? "Could not create the owner account. Try again." : "Could not sign in.")
      }
    } finally {
      setPending(false)
    }
  }

  return (
    <AuthLayout
      title={setup ? "Create owner account" : "Sign in"}
      description={
        setup ? "Set up the local account that manages curatebrr." : "Use your curatebrr password or a linked account."
      }
    >
      <form onSubmit={handleSubmit} className="space-y-4">
        <div className="space-y-2">
          <label htmlFor="username" className="text-sm font-medium">
            Username
          </label>
          <Input id="username" name="username" autoComplete="username" required disabled={pending} />
        </div>
        <div className="space-y-2">
          <label htmlFor="password" className="text-sm font-medium">
            Password
          </label>
          <Input
            id="password"
            name="password"
            type="password"
            minLength={setup ? 12 : undefined}
            autoComplete={setup ? "new-password" : "current-password"}
            required
            disabled={pending}
          />
          {setup && <p className="small muted">At least 12 characters.</p>}
        </div>
        {setup && (
          <div className="space-y-2">
            <label htmlFor="confirm-password" className="text-sm font-medium">
              Confirm password
            </label>
            <Input
              id="confirm-password"
              name="confirmPassword"
              minLength={12}
              type="password"
              autoComplete="new-password"
              required
              disabled={pending}
            />
          </div>
        )}
        {error && (
          <p role="alert" className="rounded-md border border-red-400/40 bg-red-400/10 p-3 text-sm text-red-200">
            {error}
          </p>
        )}
        <Button type="submit" className="w-full" disabled={pending || ownerExists || approving !== null}>
          {pending ? (setup ? "Creating account…" : "Signing in…") : setup ? "Create owner account" : "Sign in"}
        </Button>
        {ownerExists && (
          <Link to="/sign-in" className="block text-center text-sm underline underline-offset-4">
            Go to sign-in
          </Link>
        )}
      </form>
      {!setup && (
        <div className="signin-accounts">
          <p className="signin-or">or</p>
          {signInKinds
            .filter(kind => approving === null || approving === kind)
            .map(kind => (
              <AccountApproval
                key={kind}
                purpose="sign-in"
                kind={kind}
                label={`Sign in with ${kindNames[kind]}`}
                disabled={pending}
                onActive={active => setApproving(current => (active ? kind : current === kind ? null : current))}
                onDone={finishSignIn}
              />
            ))}
          {approving === null && <ProfileSignIn disabled={pending} onDone={finishSignIn} />}
        </div>
      )}
    </AuthLayout>
  )
}
