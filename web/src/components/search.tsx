import { AppLogo } from "@/components/app-logo"
import { useQueries, useQuery } from "@tanstack/react-query"
import { useState, useTransition, useRef, useLayoutEffect, type FormEvent } from "react"
import { Link, useNavigate, useSearch } from "@tanstack/react-router"
import { Search } from "lucide-react"
import { ArtistCard } from "@/components/artist"
import { CatalogCard } from "@/components/catalog"
import { FailedNotice } from "@/components/watch-states"
import { Heading, QueryStatus } from "@/components/ui-common"
import { connectionOptions } from "@/lib/connections"
import { artistSearch } from "@/lib/music"
import { requestList, requestSearch, titleKey } from "@/lib/requests"
import { useSessionGuard } from "@/lib/ui-hooks"

export function SearchScreen() {
  const registry = useQuery(connectionOptions)
  const connections = registry.data || []
  const chosen = useSearch({ from: "/search" })
  const term = chosen.term ?? ""
  const requests = useQuery({ ...requestList(), enabled: !!term })
  const navigate = useNavigate({ from: "/search" })
  const field = useRef<HTMLInputElement>(null)
  useLayoutEffect(() => {
    if (!term) field.current?.focus({ preventScroll: true })
  }, [term])
  const [input, setInput] = useState(term)
  const [shownTerm, setShownTerm] = useState(term)
  if (shownTerm !== term) {
    setShownTerm(term)
    setInput(term)
  }
  const groups = (["radarr", "sonarr", "lidarr"] as const).map(kind => {
    const items = connections.filter(item => item.kind === kind)
    return { kind, items, connection: items.find(item => item.id === chosen[kind]) || items[0] }
  })
  const [radarr, sonarr, lidarr] = groups.map(group => group.connection)
  const results = useQueries({
    queries: [requestSearch(radarr?.id || "", "movie", term), requestSearch(sonarr?.id || "", "tv", term)],
  })
  const artists = useQuery(artistSearch(lidarr?.id || "", term))
  useSessionGuard(requests.error || registry.error || results[0].error || results[1].error || artists.error)
  const [submitting, startSearch] = useTransition()
  function submit(event: FormEvent) {
    event.preventDefault()
    const next = input.trim()
    if (next === term && next) {
      if (requests.isError) void requests.refetch()
      if (radarr) void results[0].refetch()
      if (sonarr) void results[1].refetch()
      if (lidarr) void artists.refetch()
    } else startSearch(() => navigate({ search: current => ({ ...current, term: next || undefined }) }))
  }
  const fetching =
    submitting || (!!term && registry.isPending) || results.some(result => result.isFetching) || artists.isFetching
  return (
    <section className="catalog-workspace search-page">
      <Heading title="Search" description="Find movies, TV series and artists." />
      <form className="catalog-search" aria-label="Catalog search" onSubmit={submit}>
        <Search className="icon" />
        <input
          ref={field}
          type="search"
          aria-label="Search titles"
          placeholder="Movies, TV, artists"
          value={input}
          onChange={event => setInput(event.target.value)}
          required
        />
        <button
          type="submit"
          className="btn primary"
          disabled={!input.trim() || fetching || (!radarr && !sonarr && !lidarr)}
        >
          {fetching ? "Searching…" : "Search"}
        </button>
      </form>
      <QueryStatus pending={registry.isPending} error={registry.error} retry={registry.refetch} />
      {term && requests.isError && (
        <FailedNotice retry={requests.refetch}>Saved request statuses could not be read.</FailedNotice>
      )}
      {groups.some(group => group.items.length > 1) && (
        <div className="catalog-connections">
          {groups.map(
            ({ kind, items, connection }) =>
              items.length > 1 && (
                <label className="field" key={kind}>
                  <span className="app-label">
                    <AppLogo kind={kind} />
                    <span>{kind === "radarr" ? "Radarr" : kind === "sonarr" ? "Sonarr" : "Lidarr"} connection</span>
                  </span>
                  <select
                    value={connection?.id}
                    onChange={event => {
                      void navigate({
                        search: current => ({ ...current, [kind]: event.target.value }),
                        replace: true,
                        resetScroll: false,
                      })
                    }}
                  >
                    {items.map(item => (
                      <option key={item.id} value={item.id}>
                        {item.name}
                      </option>
                    ))}
                  </select>
                </label>
              )
          )}
        </div>
      )}
      {registry.data && !radarr && !sonarr && !lidarr && (
        <p className="empty">
          Add a search source in <Link to="/connections">Connections</Link> to search.
        </p>
      )}
      {!term && !submitting && (radarr || sonarr || lidarr) && (
        <div className="search-intro">
          <h2>Search by title or artist</h2>
          <p className="muted">
            Search sources · {groups.flatMap(group => (group.connection ? [group.connection.name] : [])).join(" · ")}
          </p>
          <Link className="btn" to="/discover">
            Browse Discover
          </Link>
        </div>
      )}
      {submitting && (
        <div className="search-intro" role="status">
          Searching for “{input.trim()}”…
        </div>
      )}
      {term && registry.data && !submitting && (
        <div className="catalog-layout search-layout">
          <div className="catalog-groups">
            {(["Movies", "TV"] as const).map((name, index) => {
              const result = results[index]
              const connection = index === 0 ? radarr : sonarr
              return (
                <section className="result-group" key={name} aria-label={name}>
                  <div className="section-heading">
                    <h2 aria-label={name}>
                      {name} <span className="muted">{result.data?.length}</span>
                    </h2>
                  </div>
                  {connection && term ? (
                    <>
                      {result.isFetching && !result.data && (
                        <div className="search-pending" role="status">
                          Searching {name}…
                        </div>
                      )}
                      <QueryStatus pending={false} error={result.error} retry={result.refetch} />
                      {result.error && <p className="small muted">Availability unknown</p>}
                      <div className="poster-grid">
                        {result.data?.map(title => (
                          <CatalogCard
                            key={`${connection.id}:${titleKey(title)}`}
                            title={title}
                            requests={requests.data}
                            connectionId={connection.id}
                          />
                        ))}
                      </div>
                      {result.data?.length === 0 && (
                        <p className="catalog-empty">
                          {name === "Movies"
                            ? "No movies found in Radarr lookup."
                            : "No TV series found in Sonarr lookup."}
                        </p>
                      )}
                    </>
                  ) : (
                    <p className="catalog-empty">
                      {connection
                        ? "Search for a title to see results."
                        : `Connect ${index === 0 ? "Radarr" : "Sonarr"} to search ${name === "Movies" ? "movies" : "TV"}.`}
                    </p>
                  )}
                </section>
              )
            })}
            <section className="result-group" aria-label="Artists">
              <div className="section-heading">
                <h2>
                  Artists <span className="muted">{artists.data?.length} · Lidarr</span>
                </h2>
              </div>
              {lidarr && term ? (
                <>
                  <QueryStatus
                    pending={artists.isFetching && !artists.data}
                    error={artists.error}
                    retry={artists.refetch}
                  />
                  {artists.error && <p className="small muted">Plex: Unknown</p>}
                  <div className="poster-grid">
                    {artists.data?.map(item => (
                      <ArtistCard key={item.foreignArtistId} artist={item} connectionId={lidarr.id} />
                    ))}
                  </div>
                  {artists.data?.length === 0 && <p className="catalog-empty">No artists found in Lidarr lookup.</p>}
                </>
              ) : (
                <p className="catalog-empty">
                  {lidarr ? "Search for an artist to see results." : "Connect Lidarr to search artists."}
                </p>
              )}
            </section>
          </div>
        </div>
      )}
    </section>
  )
}
