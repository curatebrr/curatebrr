import { useFeatures, useGroups, readinessKey } from "@/lib/groups"
import { useAction, useSessionGuard } from "@/lib/ui-hooks"
import { useQuery } from "@tanstack/react-query"
import { Link, useLocation, useNavigate, useRouter, useRouterState, useSearch } from "@tanstack/react-router"
import {
  Activity,
  AlertTriangle,
  ChartColumn,
  Compass,
  Film,
  House,
  Library,
  Link as LinkIcon,
  Menu,
  LogOut,
  MonitorPlay,
  PanelLeftClose,
  PanelLeftOpen,
  Search,
  Server,
  User,
  Users,
  X,
} from "lucide-react"
import { type ReactNode, type MouseEvent, useEffect, useLayoutEffect, useRef, useState } from "react"
import { HomeScreen } from "@/components/home"
import { TMDBAttribution } from "@/components/tmdb-attribution"
import { setLive, resetLive, streamsOptions } from "@/lib/watch"
import { mismatchOptions, serverOptions } from "@/lib/ui-api"
import { ownerOptions, signOut } from "@/lib/auth"
import { useQueryClient } from "@tanstack/react-query"
import { appPath } from "@/lib/app-path"

type Period = "7d" | "30d"
const periodKey = "curatebrr.home.period"

function storedPeriod(): Period {
  try {
    return localStorage.getItem(periodKey) === "7d" ? "7d" : "30d"
  } catch {
    return "30d"
  }
}

function storePeriod(period: Period) {
  try {
    localStorage.setItem(periodKey, period)
  } catch {
    // Blocked storage keeps the choice for this visit only.
  }
}

const destinations = [
  { path: "/", name: "Home", icon: House, tab: true },
  { path: "/discover", name: "Discover", icon: Compass, tab: true },
  { path: "/search", name: "Search", icon: Search },
  { path: "/requests", name: "Requests", icon: Film, tab: true },
  { path: "/watching", name: "Playing", icon: MonitorPlay, group: true },
  { path: "/stats", name: "Play stats", icon: ChartColumn, tab: true },
  { path: "/viewers", name: "Users", icon: Users },
  { path: "/activity", name: "Activity", icon: Activity, tab: true, group: true },
  { path: "/mismatches", name: "Mismatches", icon: AlertTriangle },
  { path: "/servers", name: "Media servers", icon: Server },
  { path: "/connections", name: "Connections", icon: LinkIcon, group: true },
  { path: "/account", name: "Account", icon: User },
] as const

export type WorkspaceScreen =
  | "home"
  | "activity"
  | "discover"
  | "search"
  | "requests"
  | "watching"
  | "stats"
  | "viewers"
  | "mismatches"
  | "servers"
  | "connections"
  | "account"
  | "movie"
  | "tv"
  | "artist"
  | "missing"
const names = {
  home: "Home",
  discover: "Discover",
  search: "Search",
  activity: "Activity",
  requests: "Requests",
  watching: "Playing",
  stats: "Play stats",
  viewers: "Users",
  mismatches: "Mismatches",
  servers: "Media servers",
  connections: "Connections",
  account: "Account",
  movie: "Movie",
  tv: "TV",
  artist: "Artist",
  missing: "Page not found",
}
function LiveUpdates({ setReady, sync }: { setReady: (ready: boolean) => void; sync: () => Promise<boolean> }) {
  const client = useQueryClient()
  const [live, setConnected] = useState<boolean>()
  useEffect(() => {
    if (typeof EventSource === "undefined") return
    const source = new EventSource(appPath("/api/events"))
    const fallback = window.setTimeout(() => setReady(true), 400)
    const refresh = (first: boolean) => {
      for (const queryKey of [
        ["ui"],
        ["requests", "record"],
        ["requests", "title"],
        ["requests", "list"],
        ["requests", "approvals"],
        ["requests", "artists"],
        ["discover"],
      ]) {
        if (first) {
          void client.resetQueries({
            queryKey,
            fetchStatus: "fetching",
            predicate: query => query.state.status === "pending",
          })
        }
        void client.invalidateQueries({ queryKey, predicate: query => !first || query.state.data !== undefined })
      }
    }
    let opened = false
    let initialMessage = false
    let checking = false
    const streams = () => {
      void client.invalidateQueries({ queryKey: ["streams"] })
      void client.invalidateQueries({ queryKey: ["plays"] })
      void client.invalidateQueries({ queryKey: ["stats"] })
    }
    const reconnect = async () => {
      checking = true
      if (await sync()) {
        streams()
        refresh(false)
      }
      checking = false
    }
    source.onopen = () => {
      initialMessage = true
      if (!opened) refresh(true)
      window.clearTimeout(fallback)
      setReady(true)
      setLive(true)
      setConnected(true)
      if (opened) void reconnect()
      opened = true
    }
    source.onerror = () => {
      opened = true
      window.clearTimeout(fallback)
      setReady(true)
      setLive(false)
      setConnected(false)
      if (source.readyState === EventSource.CLOSED) void sync()
    }
    source.addEventListener("streams", () => {
      if (!checking) streams()
    })
    source.addEventListener("groups", () => void sync())
    source.onmessage = () => {
      if (initialMessage) {
        initialMessage = false
        return
      }
      if (!checking) refresh(false)
    }
    return () => {
      window.clearTimeout(fallback)
      source.close()
      resetLive()
    }
  }, [client, setReady, sync])
  return (
    <span className="live-status" data-live={live} role="status">
      <span className="live-label">
        {live === undefined
          ? "Connecting live updates…"
          : live
            ? "Live updates connected"
            : "Live updates disconnected"}
      </span>
      <span className="live-short" aria-hidden="true">
        {live === undefined ? "Connecting" : live ? "Live" : "Offline"}
      </span>
    </span>
  )
}
function SkipLink() {
  const pageHref = useLocation({ select: location => location.publicHref.split("#")[0] })
  return (
    <a className="skip-link" href={`${pageHref}#content`}>
      Skip to content
    </a>
  )
}

type ReturnLink = { href: string; index: number }
function matchingLinks(root: Element, href: string) {
  return Array.from(root.querySelectorAll<HTMLAnchorElement>("a[href]")).filter(link => link.href === href)
}

function useReturnFocus() {
  const router = useRouter()
  const links = useRef(new Map<string, ReturnLink>())
  const key = useRouterState({ select: state => state.resolvedLocation?.state.__TSR_key })
  useLayoutEffect(() => {
    if (!key) return
    const target = links.current.get(key)
    if (!target) return
    const main = document.getElementById("content")
    if (!main) return
    const restore = () => {
      if (router.history.location.state.__TSR_key !== key || document.activeElement !== document.body) {
        observer.disconnect()
        return
      }
      const link = matchingLinks(main, target.href)[target.index]
      if (!link) return
      observer.disconnect()
      links.current.delete(key)
      link.focus({ preventScroll: true })
      link.scrollIntoView?.({ block: "nearest", inline: "nearest", behavior: "instant" })
    }
    const observer = new MutationObserver(restore)

    const frame = requestAnimationFrame(() => {
      observer.observe(main, { childList: true, subtree: true })
      restore()
    })
    return () => {
      cancelAnimationFrame(frame)
      observer.disconnect()
    }
  }, [router, key])
  return (event: MouseEvent<HTMLElement>) => {
    if (!key || event.metaKey || event.ctrlKey || event.shiftKey || event.altKey || !(event.target instanceof Element))
      return
    const link = event.target.closest("a")
    if (!link || link.target || link.origin !== window.location.origin || link.pathname === window.location.pathname)
      return
    const index = matchingLinks(event.currentTarget, link.href).indexOf(link)
    links.current.set(key, { href: link.href, index })
  }
}

export function Workspace({
  screen,
  children,
  sync,
}: {
  screen: WorkspaceScreen
  children?: ReactNode
  sync: () => Promise<boolean>
}) {
  const router = useRouter()
  const rememberLink = useReturnFocus()
  const [period, setPeriod] = useState(storedPeriod)
  const loading = useRouterState({ select: state => state.isLoading })
  const destination = useRouterState({ select: state => state.location.pathname })
  const f = useFeatures()
  const groups = useGroups()
  const visible = {
    home: f.home,
    discover: f.discover,
    search: f.requests,
    requests: f.requests,
    watching: f.playback,
    stats: f.recording,
    viewers: f.recording,
    activity: f.refreshes,
    mismatches: f.mismatches,
    servers: f.servers,
    connections: true,
    account: true,
    movie: f.shared,
    tv: f.shared,
    artist: f.shared,
    missing: true,
  }
  const pages = destinations.filter(page =>
    page.path === "/"
      ? f.home && (f.landing === "/" || f.recentlyAdded)
      : visible[page.path.slice(1) as WorkspaceScreen]
  )
  const tabs = pages.filter(
    page => "tab" in page || (page.path === "/watching" && !f.recording) || (page.path === "/connections" && !f.shared)
  )
  const opening = pages.find(page => page.path === destination)
  const watching = useSearch({ from: "/watching", shouldThrow: false })
  const statsSearch = screen === "home" && period === "7d" ? { period } : {}
  const owner = useQuery(ownerOptions)
  const [ready, setReady] = useState(() => screen !== "home" || typeof EventSource === "undefined")
  const mismatches = useQuery({ ...mismatchOptions, enabled: ready && f.mismatches })
  const servers = useQuery({ ...serverOptions, enabled: ready && f.refreshes })
  const streams = useQuery({ ...streamsOptions, enabled: f.playback })
  const streamCount = streams.data ? streams.data.count : streams.error ? null : undefined
  const mismatchCount = f.mismatches ? (mismatches.data?.items.length ?? 0) : 0
  const heldCount = f.refreshes
    ? (servers.data?.items.reduce(
        (total, server) => total + (f.allows("refreshes", server.id) ? server.heldCount : 0),
        0
      ) ?? 0)
    : 0
  const unknown = {
    "/mismatches": f.mismatches && !mismatches.data && !!mismatches.error,
    "/servers": f.refreshes && !servers.data && !!servers.error,
  }
  const needsAttention = mismatchCount > 0 || heldCount > 0 || unknown["/mismatches"] || unknown["/servers"]
  const moreActive = pages.some(
    page => !tabs.includes(page) && page.path === `/${screen}` && page.path !== "/search" && page.path !== "/watching"
  )
  useSessionGuard(owner.error || mismatches.error || servers.error)
  useEffect(() => {
    if (screen !== "movie" && screen !== "tv" && screen !== "artist") document.title = `${names[screen]} · curatebrr`
  }, [screen])
  const action = useAction()
  const navigate = useNavigate()
  const client = useQueryClient()
  const [menuOpen, setMenuOpen] = useState(false)
  const [collapsed, setCollapsed] = useState(false)
  const menuButton = useRef<HTMLButtonElement>(null)
  const sidebar = useRef<HTMLElement>(null)
  useEffect(() => {
    if (!menuOpen) return
    const phone = window.matchMedia?.("(max-width: 650px)")
    const leavePhone = () => {
      if (!phone?.matches) setMenuOpen(false)
    }
    const unsubscribe = router.history.subscribe(() => {
      setMenuOpen(false)
      menuButton.current?.focus({ preventScroll: true })
    })
    phone?.addEventListener("change", leavePhone)
    sidebar.current?.querySelector<HTMLAnchorElement>(".nav a")?.focus()
    document.body.classList.add("modalopen")
    function keydown(event: KeyboardEvent) {
      if (event.key === "Escape") {
        event.preventDefault()
        event.stopImmediatePropagation()
        setMenuOpen(false)
        menuButton.current?.focus()
      }
      if (event.key !== "Tab") return
      const focusable = Array.from(
        sidebar.current?.querySelectorAll<HTMLElement>("button:not(:disabled),a[href]") || []
      ).filter(element => element.getClientRects().length > 0)
      const first = focusable[0]
      const last = focusable.at(-1)
      if (event.shiftKey && document.activeElement === first) {
        event.preventDefault()
        last?.focus()
      } else if (!event.shiftKey && document.activeElement === last) {
        event.preventDefault()
        first?.focus()
      }
    }
    document.addEventListener("keydown", keydown, true)
    return () => {
      document.removeEventListener("keydown", keydown, true)
      unsubscribe()
      phone?.removeEventListener("change", leavePhone)
      document.body.classList.remove("modalopen")
    }
  }, [menuOpen, router])
  const closeMenu = (event: MouseEvent<HTMLAnchorElement>, to: string) => {
    setMenuOpen(false)
    if (!menuOpen) return
    menuButton.current?.focus()
    if (event.button !== 0 || event.metaKey || event.ctrlKey || event.shiftKey || event.altKey) return
    event.preventDefault()
    void navigate({
      to,
      search: to === "/stats" ? statsSearch : to === "/" && f.landing !== "/" ? { added: "all" } : {},
    }).then(() => {
      if (to !== "/search" && !document.querySelector(".workspace.menu-open"))
        document.querySelector<HTMLButtonElement>(".tabbar>button")?.focus()
    })
  }
  const watchingLink = (page: (typeof pages)[number]) => {
    const label =
      streamCount === null
        ? `${page.name}, stream count unknown`
        : streamCount
          ? `${page.name}, ${streamCount} ${streamCount === 1 ? "stream" : "streams"} now`
          : page.name
    return (
      <Link
        key={page.path}
        to={page.path}
        title={label}
        aria-label={label}
        onClick={event => closeMenu(event, page.path)}
        className="group"
        activeOptions={{ exact: true, includeSearch: false }}
        activeProps={{ className: "active group", "aria-current": "page" }}
      >
        <page.icon className="icon" />
        <span className="nav-copy">{page.name}</span>
        {streamCount === null ? (
          <span className="count unknown watching" aria-hidden="true">
            ?
          </span>
        ) : (
          !!streamCount && (
            <span className="count live" aria-hidden="true">
              {streamCount}
            </span>
          )
        )}
      </Link>
    )
  }
  const pageLink = (page: (typeof pages)[number]) => {
    const count = page.path === "/mismatches" ? mismatchCount : page.path === "/servers" ? heldCount : 0
    const failed = (page.path === "/mismatches" || page.path === "/servers") && unknown[page.path]
    const attention = failed
      ? ", status unavailable"
      : count > 0
        ? `, ${count} ${page.path === "/mismatches" ? "open" : "held"}`
        : ""
    return (
      <Link
        key={page.path}
        to={page.path}
        search={page.path === "/stats" ? statsSearch : page.path === "/" && f.landing !== "/" ? { added: "all" } : {}}
        title={`${page.name}${attention}`}
        aria-label={`${page.name}${attention}`}
        onClick={event => closeMenu(event, page.path)}
        className={"group" in page ? "group" : undefined}
        activeOptions={{ exact: true, includeSearch: false }}
        activeProps={{ className: `active${"group" in page ? " group" : ""}`, "aria-current": "page" }}
      >
        <page.icon className="icon" />
        <span className="nav-copy">{page.name}</span>
        {failed ? (
          <span className="count unknown" aria-hidden="true">
            ?
          </span>
        ) : (
          count > 0 && (
            <span className={`count${page.path === "/servers" ? " amber" : ""}`} aria-hidden="true">
              {count}
            </span>
          )
        )}
      </Link>
    )
  }
  const navigation = () => pages.flatMap(page => (page.path === "/watching" ? watchingLink(page) : pageLink(page)))
  return (
    <div
      data-screen={screen}
      className={`workspace${collapsed ? " sidebar-collapsed" : ""}${menuOpen ? " menu-open" : ""}`}
    >
      <SkipLink />
      {menuOpen && (
        <button
          type="button"
          className="nav-scrim"
          aria-label="Close navigation"
          onClick={() => {
            setMenuOpen(false)
            menuButton.current?.focus()
          }}
        />
      )}
      <aside ref={sidebar} className="sidebar" id="workspace-navigation">
        <div
          className="sidebar-content"
          {...(menuOpen ? { role: "dialog", "aria-modal": true, "aria-label": "Navigation" } : {})}
        >
          <div className="brand">
            <Library className="icon" />
            <span className="nav-copy">curatebrr</span>
            <button
              type="button"
              className="btn ghost collapse-sidebar"
              aria-label={collapsed ? "Expand sidebar" : "Collapse sidebar"}
              title={collapsed ? "Expand sidebar" : "Collapse sidebar"}
              onClick={() => setCollapsed(!collapsed)}
            >
              {collapsed ? <PanelLeftOpen className="icon" /> : <PanelLeftClose className="icon" />}
            </button>
            <button
              type="button"
              className="btn ghost mobile-menu-close"
              aria-label="Close menu"
              onClick={() => {
                setMenuOpen(false)
                menuButton.current?.focus()
              }}
            >
              <X className="icon" />
            </button>
          </div>
          <nav className="nav" aria-label="Workspace navigation">
            {navigation()}
          </nav>
          <div className="sidebarfoot">
            <div className="actions">
              <span className="avatar">{owner.data?.username.slice(0, 1).toUpperCase()}</span>
              <span className="small nav-copy">
                {owner.data?.username}
                <br />
                <span className="muted">Owner</span>
              </span>
            </div>
            <button
              type="button"
              className="btn ghost sidebar-sign-out"
              aria-label="Sign out"
              disabled={action.pending}
              onClick={() => {
                setMenuOpen(false)
                void action.run(async () => {
                  await signOut()
                  client.clear()
                  await navigate({ to: "/sign-in", replace: true })
                }, "")
              }}
            >
              <LogOut className="icon" />
              <span className="nav-copy">Sign out</span>
            </button>
          </div>
        </div>
      </aside>
      <div className="shell">
        <header className="topbar">
          <span className="compact-brand">
            <Library className="icon" aria-label="curatebrr" />
          </span>
          {f.requests && (
            <Link to="/search" className="phone-search" aria-label="Search">
              <Search className="icon" /> Search
            </Link>
          )}
          {f.requests &&
            (screen === "search" ? (
              <span className="search-location">
                <Search className="icon" /> Catalog search
              </span>
            ) : (
              <form
                className="quick-search"
                key={screen}
                aria-label="Catalog search"
                onSubmit={event => {
                  event.preventDefault()
                  const term = new FormData(event.currentTarget).get("term")?.toString().trim()
                  if (term) void navigate({ to: "/search", search: { term } })
                }}
              >
                <Search className="icon" />
                <input
                  type="search"
                  name="term"
                  aria-label="Quick search"
                  placeholder={f.movie && f.tv && f.artist ? "Search movies, TV and artists" : "Search titles"}
                  required
                />
              </form>
            ))}
          {f.mismatches && (
            <Link
              className="phone-alerts"
              data-attention={mismatchCount > 0 || unknown["/mismatches"]}
              title="Mismatches"
              to="/mismatches"
              aria-label={
                unknown["/mismatches"]
                  ? "Open mismatches, count unavailable"
                  : `Open file differences${mismatches.data ? `, ${mismatchCount} open` : ""}`
              }
            >
              <AlertTriangle className="icon" />
              <span>{mismatches.data ? mismatchCount : unknown["/mismatches"] ? "?" : "…"}</span>
            </Link>
          )}
          <div className="right">
            {f.shared && <LiveUpdates setReady={setReady} sync={sync} />}
            {f.recording && (
              <Link
                className="history-link"
                activeOptions={{ includeSearch: false, includeHash: true }}
                to="/watching"
                search={
                  watching
                    ? () => ({
                        ...watching,
                        stream: window.matchMedia?.("(max-width: 1099px)").matches ? undefined : watching.stream,
                      })
                    : {}
                }
                state={watching ? true : {}}
                replace={!!watching?.stream}
                hash="history-heading"
                aria-label="Open play history"
              >
                History
              </Link>
            )}
            {f.playback && (
              <Link
                className="monitor-link"
                activeOptions={{ includeSearch: false, includeHash: true }}
                to="/watching"
                aria-label="View current streams"
              >
                <MonitorPlay className="icon" />
                {streamCount === 0
                  ? "Playing"
                  : streamCount == null
                    ? "Streams"
                    : `${streamCount} ${streamCount === 1 ? "stream" : "streams"}`}
              </Link>
            )}
          </div>
        </header>
        <div className="reading-pane" data-scroll-restoration-id="workspace">
          <main className="content" id="content" tabIndex={-1} onClickCapture={rememberLink}>
            {loading && (
              <div className="route-loading" role="status">
                {opening && opening.path !== (screen === "home" ? "/" : `/${screen}`) ? (
                  <strong className="loading-label">Opening {opening.name}…</strong>
                ) : (
                  <span className="sr-only">Loading page</span>
                )}
              </div>
            )}
            {action.feedback}
            {!visible[screen] ? (
              <section className="search-intro">
                <h1>Turned off</h1>
                <p>This page is unavailable with your current settings.</p>
                <Link className="btn primary" to="/connections">
                  Connections
                </Link>
              </section>
            ) : screen === "missing" ? (
              <section className="search-intro">
                <h1>Page not found</h1>
                <p>This link may be outdated.</p>
                <div className="actions">
                  <Link className="btn primary" to="/">
                    {f.landing === "/" ? "Return home" : "Continue"}
                  </Link>
                  {f.requests && (
                    <Link className="btn" to="/search">
                      Search titles
                    </Link>
                  )}
                </div>
              </section>
            ) : (
              (children ?? (
                <HomeScreen
                  key={readinessKey(groups)}
                  discoveryReady={ready}
                  period={period}
                  onPeriodChange={next => {
                    setPeriod(next)
                    storePeriod(next)
                  }}
                />
              ))
            )}
          </main>
          {f.shared && (
            <footer className="workspace-footer">
              <TMDBAttribution />
            </footer>
          )}
        </div>
        <nav
          style={{ gridTemplateColumns: `repeat(${tabs.length + 1}, minmax(0,1fr))` }}
          className="tabbar"
          aria-label="Primary"
        >
          {tabs.map(page => (
            <Link
              key={page.path}
              to={page.path}
              search={
                page.path === "/stats" ? statsSearch : page.path === "/" && f.landing !== "/" ? { added: "all" } : {}
              }
              aria-label={page.name}
              activeOptions={{ exact: true, includeSearch: false }}
              activeProps={{ className: "active", "aria-current": "page" }}
            >
              <span className="tab-icon">
                <page.icon className="icon" />
              </span>
              <span>{page.path === "/stats" ? "Stats" : page.name}</span>
            </Link>
          ))}
          <button
            type="button"
            ref={menuButton}
            className={moreActive ? "active" : undefined}
            aria-current={moreActive ? "page" : undefined}
            aria-label={needsAttention ? "More, needs attention" : "More"}
            aria-expanded={menuOpen}
            aria-controls="workspace-navigation"
            onClick={() => setMenuOpen(!menuOpen)}
          >
            <span className="tab-icon">
              <Menu className="icon" />
              {needsAttention && <span className="nav-attention" aria-hidden="true" />}
            </span>
            <span>More</span>
          </button>
        </nav>
      </div>
    </div>
  )
}
