import { Library } from "lucide-react"
import type { ReactNode } from "react"

export function AuthLayout({
  title,
  description,
  children,
}: {
  title: string
  description: string
  children?: ReactNode
}) {
  return (
    <main className="auth-page">
      <div className="authwrap">
        <div className="brand authbrand">
          <Library className="icon" />
          curatebrr
        </div>
        <section className="card authcard">
          <h1>{title}</h1>
          <p className="desc">{description}</p>
          {children}
        </section>
        <p className="authnote">
          {title === "Create owner account"
            ? "Owner setup is available only before an account exists."
            : "First time here? Sign in with your curatebrr password, then link a profile in Account."}
        </p>
      </div>
    </main>
  )
}
