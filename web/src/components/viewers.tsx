import { useQuery } from "@tanstack/react-query"
import { Link } from "@tanstack/react-router"
import { useEffect } from "react"
import { Badge, Heading, QueryStatus } from "@/components/ui-common"
import { EmptyBlock } from "@/components/watch-states"
import { accountServers, kindNames, linkedPeopleOptions, type LinkedAccount } from "@/lib/accounts"
import { artTone, initials } from "@/lib/watch"

function AccountServers({ account }: { account: LinkedAccount }) {
  const servers = accountServers(account)
  const recorded = servers.filter(server => server.recorded)
  const elsewhere = servers.filter(server => !server.recorded)
  return (
    <>
      {recorded.length > 0 && (
        <ul className="viewer-servers">
          {recorded.map(server => (
            <li key={server.id}>
              <span>
                {server.name}
                {account.kind === "silo" && (
                  <span className="muted"> · {server.viewers.map(viewer => viewer.name.trim()).join(", ")}</span>
                )}
              </span>
              {server.viewers.some(viewer => viewer.viewerId !== null) ? (
                <Badge tone="green">Recorded</Badge>
              ) : (
                <Badge>No plays yet</Badge>
              )}
            </li>
          ))}
        </ul>
      )}
      {elsewhere.length > 0 && (
        <p className="small muted viewer-elsewhere">
          Also covers {elsewhere.map(server => server.name).join(", ")}; curatebrr has recorded no plays there.
        </p>
      )}
    </>
  )
}

export function ViewersScreen() {
  useEffect(() => {
    document.title = "Users · curatebrr"
  }, [])
  const people = useQuery(linkedPeopleOptions)
  return (
    <>
      <Heading
        title="Users"
        description="People who linked their own accounts. Play stats count each person once across recorded servers."
      />
      <QueryStatus pending={people.isPending} error={people.error} retry={people.refetch} />
      {people.data?.length === 0 && (
        <EmptyBlock title="No one has linked accounts yet">
          <p>Link your own accounts from Account to appear here. Play stats cover Plex and Silo.</p>
          <Link className="btn" to="/account">
            Open Account
          </Link>
        </EmptyBlock>
      )}
      <div className="viewer-list">
        {people.data?.map(person => (
          <section key={person.id} className="card viewer-person" aria-labelledby={`person-${person.id}`}>
            <div className="cardhead">
              <div className="viewer-who">
                <span className={`viewer-avatar art-${artTone(person.name)}`} aria-hidden="true">
                  {initials(person.name)}
                </span>
                <h2 id={`person-${person.id}`}>{person.name}</h2>
              </div>
              {person.accounts.some(account => account.viewers.some(viewer => viewer.viewerId !== null)) && (
                <div className="actions">
                  <Link className="btn" to="/stats" search={{ person: person.id }}>
                    Play stats
                  </Link>
                  <Link className="btn" to="/watching" search={{ person: person.id }}>
                    History
                  </Link>
                </div>
              )}
            </div>
            {person.accounts.map(account => (
              <div
                key={JSON.stringify([account.kind, account.viewers[0]?.serverId, account.linkedAt])}
                className="viewer-account"
              >
                <p className="viewer-identity">
                  <span className="linkname">{account.name}</span>
                  <span className="small muted">{kindNames[account.kind]} account</span>
                </p>
                {account.viewers.length === 0 && <p className="small muted">No media server yet</p>}
                <AccountServers account={account} />
              </div>
            ))}
          </section>
        ))}
      </div>
    </>
  )
}
