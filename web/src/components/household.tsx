import { watchGroups } from "@/lib/groups"
import { Poster } from "@/components/poster"
import { useQuery, useQueryClient } from "@tanstack/react-query"
import { useNavigate, useRouter } from "@tanstack/react-router"
import { Compass, Film, Library, Search } from "lucide-react"
import { useEffect, useRef, useState } from "react"
import { ProfileLinks } from "@/components/profile-links"
import { Modal } from "@/components/ui-common"
import { TMDBAttribution } from "@/components/tmdb-attribution"
import { announceSessionChange, type RequesterSession } from "@/lib/auth"
import { AuthRequestError } from "@/lib/auth-error"
import {
  householdCatalog,
  householdScreens,
  type HouseholdScreens,
  householdHistory,
  householdTitle,
  requestTitle,
  signOutRequester,
  type HouseholdKind,
  type HouseholdRequest,
  type HouseholdTitle,
} from "@/lib/household"
import "./household.css"

const tabs = { Search, Discover: Compass, "My requests": Film }
type Tab = keyof typeof tabs
const labels = { pending: "Pending", declined: "Declined", available: "Available", approved: "Approved" }
const seasonName = (n: number) => (n === 0 ? "Specials" : `Season ${n}`)

function useAccessCheck(error: unknown) {
  const router = useRouter()
  const client = useQueryClient()
  useEffect(() => {
    if (!(error instanceof AuthRequestError)) return
    client.clear()
    void router.invalidate()
  }, [error, client, router])
}

function PrivateList({ rows, pastRequests }: { rows: HouseholdRequest[]; pastRequests?: string[] }) {
  return (
    <ul className="private-list">
      {rows.map(row => (
        <li key={row.id}>
          <div>
            <strong>{row.title}</strong>
            <div className="muted small">
              {pastRequests?.includes(row.id) && "Previous request · "}
              {row.kind === "movie"
                ? "Movie"
                : ["TV", row.allSeasons && "All regular seasons", ...(row.seasons?.map(seasonName) ?? [])]
                    .filter(Boolean)
                    .join(" · ")}
            </div>
          </div>
          <span className={`badge ${row.status}`}>{labels[row.status]}</span>
        </li>
      ))}
    </ul>
  )
}

function Catalog({
  username,
  kind,
  term,
  choose,
}: {
  username: string
  kind: HouseholdKind
  term?: string
  choose: (item: HouseholdTitle) => void
}) {
  const result = useQuery(householdCatalog(username, kind, term))
  useAccessCheck(result.error)
  const media = kind === "movie" ? "Movies" : "TV"
  const heading = term ? media : `Trending ${kind === "movie" ? "movies" : "TV"}`
  return (
    <section className="result-group" aria-label={heading}>
      <h2>{heading}</h2>
      {result.isPending ? (
        <p role="status">Loading titles…</p>
      ) : result.isError ? (
        <p className="muted" role="status">
          {term ? "Search is unavailable right now." : "Trending titles are unavailable. You can still search by name."}
        </p>
      ) : result.data.length === 0 ? (
        <p className="muted">{term ? "No matching titles." : "No trending titles today."}</p>
      ) : (
        <div className="poster-grid">
          {result.data.map(item => (
            <article key={item.titleId} className="catalog-card">
              <button
                type="button"
                className="card-open"
                aria-label={`View ${item.title}`}
                onClick={() => choose(item)}
              >
                <Poster data={{ title: item.title, posterUrl: item.poster }} />
              </button>
              <h3>{item.title}</h3>
              <p className="muted small">
                {kind === "movie" ? "Movie" : "TV"}
                {item.year ? ` · ${item.year}` : ""}
              </p>
            </article>
          ))}
        </div>
      )}
    </section>
  )
}

function RequestForm({
  username,
  title,
  rows,
  close,
  done,
}: {
  username: string
  title: HouseholdTitle
  rows?: HouseholdRequest[]
  close: () => void
  done: (row: HouseholdRequest) => void
}) {
  const { kind, titleId } = title
  const detail = useQuery(householdTitle(username, kind, titleId))
  const [seasons, setSeasons] = useState<number[]>([])
  const [all, setAll] = useState(false)
  const [pending, setPending] = useState(false)
  const [failure, setFailure] = useState<unknown>()
  const sent = useRef(false)
  const client = useQueryClient()
  useAccessCheck(detail.error ?? failure)
  const history = rows?.filter(row => row.kind === kind && row.titleId === titleId)
  const previous = history?.find(
    row =>
      !detail.data?.pastRequests?.includes(row.id) &&
      (!all || row.allSeasons) &&
      seasons.every(n => (n !== 0 && row.allSeasons) || row.seasons?.includes(n))
  )
  const selected = kind === "movie" || all || seasons.length > 0
  async function send() {
    if (sent.current || previous || !selected || !rows) return
    const queryKey = householdHistory(username).queryKey
    const cache = client.getQueryCache()
    const active = cache.find({ queryKey })
    if (!active) return
    const stillActive = () => cache.find({ queryKey }) === active
    sent.current = true
    setPending(true)
    try {
      const receipt = await requestTitle({
        kind,
        titleId,
        submissionId: Array.from(crypto.getRandomValues(new Uint32Array(4))).join("-"),
        ...(kind === "tv" && { seasons, allSeasons: all }),
      })
      if (stillActive()) done(receipt)
    } catch (cause) {
      if (stillActive()) setFailure(cause)
    } finally {
      setPending(false)
      if (stillActive()) void client.invalidateQueries({ queryKey })
    }
  }
  return (
    <Modal title={title.title} onClose={close} busy={pending}>
      {!rows || detail.isError ? (
        <p role="alert">Request details are unavailable. Please contact the owner.</p>
      ) : detail.isFetching || detail.isPending ? (
        <p role="status">Looking up title…</p>
      ) : (
        <>
          <p className="muted">
            {kind === "movie" ? "Movie" : "TV"}
            {detail.data.year ? ` · ${detail.data.year}` : ""}
          </p>
          {!!history?.length && <PrivateList rows={history} pastRequests={detail.data.pastRequests} />}
          {kind === "tv" && (
            <fieldset className="private-seasons" disabled={pending || !!failure}>
              <legend>Choose seasons</legend>
              <label>
                <input
                  type="checkbox"
                  checked={all}
                  onChange={e => {
                    setAll(e.target.checked)
                    setSeasons(seasons.filter(n => n === 0))
                  }}
                />
                All current and future regular seasons
              </label>
              {detail.data.seasons?.map(n => (
                <label key={n}>
                  <input
                    type="checkbox"
                    checked={(all && n !== 0) || seasons.includes(n)}
                    disabled={all && n !== 0}
                    onChange={e => setSeasons(e.target.checked ? [...seasons, n] : seasons.filter(s => s !== n))}
                  />
                  {seasonName(n)}
                </label>
              ))}
            </fieldset>
          )}
          {failure ? (
            <p className="notice neutral" role="alert">
              Could not confirm your request. Check My requests or contact the owner.
            </p>
          ) : selected && previous ? (
            <p className="muted">This request is already in My requests.</p>
          ) : (
            <button className="btn primary" type="button" disabled={!selected || pending} onClick={send}>
              {pending ? "Sending…" : "Request"}
            </button>
          )}
        </>
      )}
    </Modal>
  )
}

export function Household({ requester }: { requester: RequesterSession }) {
  const client = useQueryClient()
  const queryKey = ["screens", requester.username]
  const screens = useQuery({
    queryKey,
    queryFn: async ({ signal }) => {
      const next = await householdScreens(signal)
      const previous = client.getQueryData<HouseholdScreens>(queryKey)
      if (signal.aborted || !previous) return next
      const scope = { queryKey: ["household", requester.username] }
      if (JSON.stringify(previous) !== JSON.stringify(next)) client.removeQueries(scope)
      else if (!next.paused) void client.refetchQueries({ ...scope, type: "active", stale: true })
      return next
    },
    retry: false,
    refetchOnWindowFocus: false,
  })
  useAccessCheck(screens.error)
  const refresh = screens.refetch
  useEffect(() => watchGroups(() => void refresh()), [refresh])
  if (screens.error)
    return (
      <div className="household">
        <button type="button" onClick={() => void refresh()}>
          Requests unavailable. Try again
        </button>
      </div>
    )
  if (!screens.data) return <div role="status">Loading requests…</div>
  return <PrivateWorkspace key={JSON.stringify(screens.data)} requester={requester} screens={screens.data} />
}
function PrivateWorkspace({ requester, screens }: { requester: RequesterSession; screens: HouseholdScreens }) {
  const { username } = requester
  const { movies, tv, paused, discover, downloads } = screens
  const [tab, setTab] = useState<Tab>(discover ? "Discover" : "Search")
  const [term, setTerm] = useState("")
  const [search, setSearch] = useState("")
  const [chosen, choose] = useState<HouseholdTitle>()
  const [error, setError] = useState<unknown>()
  const [account, setAccount] = useState(false)
  const [leaving, setLeaving] = useState(false)
  const client = useQueryClient()
  const navigate = useNavigate()
  const router = useRouter()
  const history = useQuery({ ...householdHistory(username), enabled: !paused })
  useAccessCheck(history.error ?? error)
  const rows = history.isError ? undefined : history.data?.filter(row => (row.kind === "movie" ? movies : tv))
  const available = rows?.filter(row => row.status === "available")
  const input = useRef<HTMLInputElement>(null)
  useEffect(() => {
    document.title = `${paused ? "Requests are paused" : tab} · curatebrr`
    if (tab === "Search") input.current?.focus()
  }, [tab, paused])
  useEffect(() => {
    const check = () => {
      if (!document.hidden) void router.invalidate()
    }
    document.addEventListener("visibilitychange", check)
    return () => document.removeEventListener("visibilitychange", check)
  }, [router])
  function open(next: Tab) {
    setTab(next)
    choose(undefined)
    if (next !== "Search") void client.invalidateQueries({ queryKey: householdHistory(username).queryKey })
    window.scrollTo(0, 0)
  }
  async function leave() {
    setLeaving(true)
    try {
      await signOutRequester()
      announceSessionChange()
      client.clear()
      await navigate({ to: "/sign-in", replace: true })
    } catch (cause) {
      setError(cause)
      setLeaving(false)
    }
  }
  return (
    <div className="household">
      <header>
        <strong>
          <Library className="icon" />
          curatebrr
        </strong>
        <div>
          <span>{username}</span>
          <button type="button" onClick={() => setAccount(true)} disabled={leaving}>
            Account
          </button>
          <button type="button" onClick={leave} disabled={leaving}>
            Sign out
          </button>
        </div>
      </header>
      {!paused && (
        <nav aria-label="Household navigation">
          {(Object.keys(tabs) as Tab[])
            .filter(name => name !== "Discover" || discover)
            .map(name => {
              const Icon = tabs[name]
              return (
                <button
                  type="button"
                  key={name}
                  aria-current={name === tab ? "page" : undefined}
                  onClick={() => open(name)}
                >
                  <Icon className="icon" />
                  {name}
                </button>
              )
            })}
        </nav>
      )}
      <main className="catalog-workspace">
        <h1>{paused ? "Requests are paused" : tab}</h1>
        {!!error && <p role="alert">Sign-out failed. This account is still signed in.</p>}
        {paused ? null : tab === "My requests" ? (
          history.isPending ? (
            <p role="status">Loading requests…</p>
          ) : !rows ? (
            <p role="alert">Your request history is unavailable.</p>
          ) : rows.length ? (
            <PrivateList rows={rows} />
          ) : (
            <p className="muted">No requests to show.</p>
          )
        ) : !movies && !tv ? (
          <p className="muted">Ask the owner to enable movie or TV requests.</p>
        ) : (
          <>
            <search>
              <form
                onSubmit={event => {
                  event.preventDefault()
                  if (tab === "Search" && term === search.trim()) {
                    void client.refetchQueries({ queryKey: ["household", username, "catalog"], type: "active" })
                  }
                  setTerm(search.trim())
                  open("Search")
                }}
              >
                <Search className="icon" />
                <input
                  type="search"
                  ref={input}
                  aria-label="Search titles"
                  placeholder={movies && tv ? "Movies and TV" : movies ? "Movies" : "TV"}
                  value={search}
                  onChange={e => setSearch(e.target.value)}
                  required
                />
                <button type="submit" className="btn primary" disabled={!search.trim()}>
                  Search
                </button>
              </form>
            </search>
            {downloads && (tab === "Discover" || (!discover && !term)) && !!available?.length && (
              <section className="result-group" aria-label="New downloads">
                <h2>New downloads</h2>
                <PrivateList rows={available.slice(0, 1)} />
                {available.length > 1 && (
                  <details className="more-downloads">
                    <summary>
                      {available.length - 1} more {available.length === 2 ? "download" : "downloads"}
                    </summary>
                    <PrivateList rows={available.slice(1)} />
                  </details>
                )}
              </section>
            )}
            {(tab === "Discover" || !!term) && (
              <>
                {movies && (
                  <Catalog
                    kind="movie"
                    username={username}
                    term={tab === "Search" ? term : undefined}
                    choose={choose}
                  />
                )}
                {tv && (
                  <Catalog kind="tv" username={username} term={tab === "Search" ? term : undefined} choose={choose} />
                )}
              </>
            )}
            {tab === "Discover" && <TMDBAttribution />}
          </>
        )}
      </main>
      {account && (
        <Modal title="Account" onClose={() => setAccount(false)} panel>
          <ProfileLinks key={username} username={username} panel />
        </Modal>
      )}
      {chosen && (
        <RequestForm
          title={chosen}
          username={username}
          rows={rows}
          close={() => choose(undefined)}
          done={row => {
            client.setQueryData(householdHistory(username).queryKey, current =>
              !current || current.some(r => r.id === row.id) ? current : [row, ...current]
            )
            open("My requests")
          }}
        />
      )}
    </div>
  )
}
