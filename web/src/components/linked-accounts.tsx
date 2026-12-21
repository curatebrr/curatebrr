import { useFeatures } from "@/lib/groups"
import { useQuery, useQueryClient } from "@tanstack/react-query"
import { Users } from "lucide-react"
import { useState } from "react"
import { AccountApproval } from "@/components/account-approval"
import { QueryStatus } from "@/components/ui-common"
import {
  accountKinds,
  accountServers,
  chooseSiloProfiles,
  kindNames,
  linkedAccountsOptions,
  unlinkAccount,
  type AccountKind,
  type LinkedAccount,
  type SiloChoice,
} from "@/lib/accounts"
import { useAction } from "@/lib/ui-hooks"

/** The Account page's Plex and Silo links: link one by signing in to it, or unlink it. */
export function LinkedAccounts() {
  const { recording } = useFeatures()
  const accounts = useQuery(linkedAccountsOptions)
  const client = useQueryClient()
  const [approving, setApproving] = useState<AccountKind | null>(null)
  const [choice, setChoice] = useState<SiloChoice | null>(null)
  const [selected, setSelected] = useState<string[]>([])
  const action = useAction()
  const linked = (items: LinkedAccount[]) => client.setQueryData(linkedAccountsOptions.queryKey, items)
  const busy = action.pending || approving !== null || choice !== null

  function details(kind: AccountKind, account: LinkedAccount | undefined) {
    if (!account) return <span className="muted">Not linked</span>
    const servers = accountServers(account)
    const what =
      kind === "plex"
        ? servers.length
          ? `on ${servers.map(server => server.name).join(", ")}`
          : "on no Plex server yet"
        : `${account.viewers.map(viewer => viewer.name.trim()).join(", ")} on ${servers.map(server => server.name).join(", ")}`
    return (
      <>
        <span className="linkname">{account.name}</span>
        <span className="muted">{what}</span>
      </>
    )
  }

  return (
    <section className="card linked-accounts" aria-labelledby="account-linked">
      <div className="cardhead">
        <div>
          <h2 id="account-linked" className="app-label">
            <Users className="icon" />
            Linked accounts
          </h2>
          <p className="subtitle">
            Sign in to Plex or Silo to link your own account.{" "}
            {recording && "Play stats then count your plays on both as one person. "} A linked Plex account can sign you
            in. curatebrr keeps no Plex or Silo token.
          </p>
        </div>
      </div>
      <QueryStatus pending={accounts.isPending} error={accounts.error} retry={accounts.refetch} />
      {accounts.data &&
        accountKinds.map(kind => {
          const account = accounts.data.find(item => item.kind === kind)
          const name = kindNames[kind]
          return (
            <div key={kind} className="linkrow">
              <div className="linkkind">{name}</div>
              <div className="linkdetails">
                {details(kind, account)}
                {kind === "silo" && choice && (
                  <fieldset className="linkchoice">
                    <legend>
                      Signed in to {choice.serverName} as {choice.username}. Which profiles are yours?
                    </legend>
                    {choice.profiles.map(profile => (
                      <label key={profile.id} className="library">
                        <input
                          type="checkbox"
                          checked={selected.includes(profile.id)}
                          onChange={event =>
                            setSelected(current =>
                              event.target.checked ? [...current, profile.id] : current.filter(id => id !== profile.id)
                            )
                          }
                        />
                        <span>{profile.name.trim()}</span>
                      </label>
                    ))}
                    <div className="actions">
                      <button
                        type="button"
                        className="btn primary"
                        disabled={!selected.length || action.pending}
                        onClick={() =>
                          void action.run(
                            async () => linked(await chooseSiloProfiles(selected)),
                            "Silo linked.",
                            () => setChoice(null)
                          )
                        }
                      >
                        Link {selected.length === 1 ? "profile" : "profiles"}
                      </button>
                      <button type="button" className="btn" disabled={action.pending} onClick={() => setChoice(null)}>
                        Cancel
                      </button>
                    </div>
                  </fieldset>
                )}
              </div>
              <div className="actions linkactions">
                {(approving === null || approving === kind) &&
                  !(kind === "silo" && choice) &&
                  (!account || kind === "silo") && (
                    <AccountApproval
                      purpose="link"
                      kind={kind}
                      label={account ? "Change profiles" : `Link ${name}`}
                      primary={!account}
                      disabled={action.pending}
                      onActive={active => setApproving(current => (active ? kind : current === kind ? null : current))}
                      onDone={result => {
                        if (result.state === "linked") linked(result.accounts)
                        if (result.state === "choose") {
                          setSelected([])
                          setChoice(result.choice)
                        }
                        void client.invalidateQueries({ queryKey: ["ui"] })
                      }}
                    />
                  )}
                {account && approving !== kind && (
                  <button
                    type="button"
                    className="btn danger"
                    disabled={busy}
                    onClick={() => void action.run(() => unlinkAccount(kind), `${name} unlinked.`)}
                  >
                    Unlink {name}
                  </button>
                )}
              </div>
            </div>
          )
        })}
      <div className="linkfeedback">{action.feedback}</div>
    </section>
  )
}
