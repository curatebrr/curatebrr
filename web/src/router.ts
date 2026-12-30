import {
  installGroups,
  groupSequence,
  readinessKey,
  features,
  groupKey,
  GroupContext,
  type GroupResponse,
  readGroups,
  type WorkspaceScreen,
} from "@/lib/groups"
import { QueryClient, QueryObserver, skipToken, useQueryClient } from "@tanstack/react-query"
import {
  createRootRouteWithContext,
  createRoute,
  lazyRouteComponent,
  Outlet,
  useMatches,
  useRouter,
  useRouterState,
  createRouter,
  redirect,
  type RouterHistory,
} from "@tanstack/react-router"
import {
  createElement,
  lazy,
  Suspense,
  useCallback,
  useLayoutEffect,
  useState,
  useSyncExternalStore,
  type ReactNode,
} from "react"
import { flushSync } from "react-dom"
import { useOwnerUpdates, watchOwnerGroups } from "@/lib/owner-updates"
import { Workspace } from "@/components/workspace"
import { AuthLayout } from "@/components/auth-layout"
import { authStatusOptions, onSessionChange, sessionSequence, signInReturnTo } from "@/lib/auth"
import { isUnauthorized } from "@/lib/auth-error"
import { useSessionExpired } from "@/lib/ui-hooks"
import { appBase, appPath } from "@/lib/app-path"
import { titleHref, type TitleSearch } from "@/components/title-link"
import type { RequestRecord } from "@/lib/requests"
import { APIRequestError } from "@/lib/ui-api"
import { additionsOptions, dateRanges, type DateRange } from "@/lib/watch"
import { statsGroups, statsPeriods, statsShows, statsSplits, type StatsSearch } from "@/lib/stats"
import type { initialStatus } from "@/lib/startup"

const missingGroups = new Error("Group settings unavailable")
type InitialStatus = typeof initialStatus
const rootRoute = createRootRouteWithContext<{
  queryClient: QueryClient
  readStatus: () => { status: InitialStatus; startup: boolean }
}>()({
  component: AppLayout,
  beforeLoad: async ({ context, location }) => {
    const read = context.readStatus()
    const status = await read.status
    const session = status.sessionSequence
    if (status.authenticated && status.requester) {
      if (location.pathname !== "/household" || location.searchStr || location.hash)
        throw redirect({ to: "/household", replace: true, search: {}, hash: "" })
      return { session, requester: status.requester }
    }
    if (status.authenticated && location.pathname === "/household") throw redirect({ to: "/", replace: true })
    if (status.setupRequired && location.pathname !== "/setup") throw redirect({ to: "/setup", replace: true })
    if (!status.setupRequired && !status.authenticated && location.pathname !== "/sign-in") {
      throw redirect({ to: "/sign-in", search: { returnTo: signInReturnTo(location.publicHref) }, replace: true })
    }
    if (status.authenticated && ["/setup", "/sign-in"].includes(location.pathname)) {
      throw redirect({ href: signInReturnTo(new URLSearchParams(location.searchStr).get("returnTo")), replace: true })
    }
    const current = context.queryClient.getQueryData<GroupResponse>(groupKey)
    const groups = status.groups && status.groupSequence !== groupSequence() && current ? current : status.groups
    if (status.authenticated && !status.groups) throw missingGroups
    if (groups && groups !== current) installGroups(context.queryClient, groups)
    const access = features(groups)
    if (groups && !groups.setupPending && location.pathname === "/" && !location.searchStr && access.landing !== "/")
      throw redirect({ to: access.landing, replace: true })
    return { session, startup: read.startup, groups }
  },
  pendingComponent: () => createElement(AuthLayout, { title: "Checking sign-in", description: "Please wait." }),
  errorComponent: ({ error }) =>
    error === missingGroups
      ? createElement(SettingsUnavailable, { startup: true })
      : createElement(AuthLayout, {
          title: "Unable to check sign-in",
          description: "Sign-in is currently unavailable.",
        }),
})
const householdRoute = createRoute({
  getParentRoute: () => rootRoute,
  path: "/household",
  component: HouseholdPage,
})

const SignIn = lazy(async () => ({ default: (await import("@/components/sign-in")).SignIn }))
const Household = lazy(async () => ({ default: (await import("@/components/household")).Household }))

const closingSession = createElement("div", { className: "boot", role: "status" }, "Closing session…")

function SignedInView({ children }: { children?: ReactNode }) {
  const checked = rootRoute.useRouteContext({ select: context => ("session" in context ? context.session : undefined) })
  const [session, setSession] = useState(sessionSequence)
  const signingIn = useRouterState({ select: state => state.location.pathname === "/sign-in" })
  // Disconnect the feed and query observers before a local or cross-tab session change clears the cache.
  useLayoutEffect(() => onSessionChange(() => flushSync(() => setSession(sessionSequence()))), [])
  return checked !== session || signingIn ? closingSession : children
}

function HouseholdPage() {
  const context = householdRoute.useRouteContext()
  const requester = "requester" in context ? context.requester : undefined
  return requester
    ? createElement(
        Suspense,
        { fallback: createElement("div", { className: "boot", role: "status" }, "Opening requests…") },
        createElement(SignedInView, null, createElement(Household, { key: requester.username, requester }))
      )
    : null
}

const GroupChooser = lazy(async () => ({ default: (await import("@/components/groups")).GroupChooser }))
function SettingsUnavailable({ startup = false }: { startup?: boolean }) {
  const router = useRouter()
  useLayoutEffect(() => {
    if (startup) return watchOwnerGroups(() => void router.invalidate())
  }, [router, startup])
  return createElement(
    "button",
    { type: "button", className: "btn", onClick: () => window.location.reload() },
    "Settings unavailable. Reload"
  )
}

function OwnerPage({ screen }: { screen: WorkspaceScreen }) {
  const client = useQueryClient()
  // Source permissions notify synchronously. A batched group update would let the old
  // screen recreate queries after installGroups evicts them.
  const [groups] = useState(() => new QueryObserver<GroupResponse>(client, { queryKey: groupKey, queryFn: skipToken }))
  const data = useSyncExternalStore(groups.subscribe, () => client.getQueryData<GroupResponse>(groupKey))
  const [failed, setFailed] = useState(false)
  const router = useRouter()
  const expire = useSessionExpired()
  const sync = useCallback(async () => {
    const before = client.getQueryData<GroupResponse>(groupKey)
    try {
      const result = await readGroups(client)
      if (!result) return
      setFailed(false)
      const after = client.getQueryData<GroupResponse>(groupKey)
      if (
        router.state.location.pathname === "/discover" &&
        features(before).discover &&
        features(after).landing === "/search"
      ) {
        void router.navigate({ to: "/search", replace: true })
      }
      return result
    } catch (error) {
      setFailed(!isUnauthorized(error))
      if (isUnauthorized(error)) expire()
    }
  }, [client, router, expire])
  const updates = useOwnerUpdates(!failed && !!data && !data.setupPending && features(data).shared, screen, sync)
  return createElement(
    GroupContext.Provider,
    { value: data },
    failed
      ? createElement(SettingsUnavailable)
      : !data
        ? closingSession
        : data.setupPending
          ? createElement(Suspense, null, createElement(GroupChooser))
          : createElement(
              Workspace,
              { screen, ...updates },
              screen === "home"
                ? undefined
                : createElement(Outlet, { key: screen === "connections" ? screen : readinessKey(data) })
            )
  )
}
function AppLayout() {
  const screen = useMatches({ select: matches => matches.at(-1)?.staticData.screen })
  if (!screen) return createElement(Outlet)
  return createElement(SignedInView, null, createElement(OwnerPage, { screen }))
}

const indexRoute = createRoute({
  getParentRoute: () => rootRoute,
  path: "/",
  validateSearch: (search: Record<string, unknown>): { added?: "all" | "movie" | "episode" | "album" } => ({
    added: oneOf(["all", "movie", "episode", "album"] as const, search.added),
  }),
  staticData: { screen: "home" },
  loaderDeps: ({ search }) => ({ added: search.added }),
  loader: ({ context, deps }) => {
    if (!("groups" in context) || context.groups?.setupPending || !features(context.groups).recentlyAdded) return
    const options = additionsOptions(deps.added ?? "all")
    if ("startup" in context && context.startup && context.queryClient.getQueryState(options.queryKey)) return
    void context.queryClient.prefetchQuery(options)
  },
})
const activityRoute = createRoute({
  getParentRoute: () => rootRoute,
  path: "/activity",
  validateSearch: (
    search: Record<string, unknown>
  ): { arr?: string; server?: string; state?: string; page?: number; find?: string; day?: string } => ({
    arr: searchText(search.arr),
    server: searchText(search.server),
    state: searchText(search.state),
    day: searchText(search.day),
    page: positive(search.page),
    find: searchText(search.find),
  }),
  staticData: { screen: "activity" },
  component: lazyRouteComponent(() => import("@/components/activity"), "ActivityScreen"),
})
function signInPage(mode: "setup" | "sign-in") {
  return () =>
    createElement(
      Suspense,
      { fallback: createElement("div", { className: "boot", role: "status" }, "Opening sign-in…") },
      createElement(SignIn, { mode })
    )
}

const setupRoute = createRoute({
  getParentRoute: () => rootRoute,
  path: "/setup",
  component: signInPage("setup"),
})
const signInRoute = createRoute({
  getParentRoute: () => rootRoute,
  path: "/sign-in",
  validateSearch: (search: Record<string, unknown>): { returnTo?: string } => ({
    returnTo: signInReturnTo(search.returnTo),
  }),
  component: signInPage("sign-in"),
})
const mismatchesRoute = createRoute({
  getParentRoute: () => rootRoute,
  path: "/mismatches",
  staticData: { screen: "mismatches" },
  component: lazyRouteComponent(() => import("@/components/mismatches"), "MismatchesScreen"),
})
const serversRoute = createRoute({
  getParentRoute: () => rootRoute,
  path: "/servers",
  staticData: { screen: "servers" },
  component: lazyRouteComponent(() => import("@/components/servers"), "ServersScreen"),
})
const connectionsRoute = createRoute({
  getParentRoute: () => rootRoute,
  path: "/connections",
  validateSearch: (search: Record<string, unknown>): { edit?: string } => ({
    edit: typeof search.edit === "string" ? search.edit : undefined,
  }),
  staticData: { screen: "connections" },
  component: lazyRouteComponent(() => import("@/components/connections"), "ConnectionsScreen"),
})
const accountRoute = createRoute({
  getParentRoute: () => rootRoute,
  path: "/account",
  staticData: { screen: "account" },
  component: lazyRouteComponent(() => import("@/components/account"), "AccountScreen"),
})
const searchText = (value: unknown) =>
  typeof value === "string" ? value : typeof value === "number" ? String(value) : undefined
const searchRoute = createRoute({
  getParentRoute: () => rootRoute,
  path: "/search",
  validateSearch: (
    search: Record<string, unknown>
  ): { term?: string; radarr?: string; sonarr?: string; lidarr?: string } => ({
    term: searchText(search.term),
    radarr: searchText(search.radarr),
    sonarr: searchText(search.sonarr),
    lidarr: searchText(search.lidarr),
  }),
  staticData: { screen: "search" },
  component: lazyRouteComponent(() => import("@/components/search"), "SearchScreen"),
})
const titleSearch = (search: Record<string, unknown>): TitleSearch => ({
  connectionId: searchText(search.connectionId),
  requestId: searchText(search.requestId),
})
const movieRoute = createRoute({
  getParentRoute: () => rootRoute,
  path: "/movie/$tmdbId",
  validateSearch: titleSearch,
  staticData: { screen: "movie" },
  component: lazyRouteComponent(() => import("@/components/title-page"), "MoviePage"),
})
const tvRoute = createRoute({
  getParentRoute: () => rootRoute,
  path: "/tv/$tvdbId",
  validateSearch: titleSearch,
  staticData: { screen: "tv" },
  component: lazyRouteComponent(() => import("@/components/title-page"), "SeriesPage"),
})
const artistRoute = createRoute({
  getParentRoute: () => rootRoute,
  path: "/artist/$foreignArtistId",
  validateSearch: titleSearch,
  staticData: { screen: "artist" },
  component: lazyRouteComponent(() => import("@/components/artist"), "ArtistPage"),
})
const discoverRoute = createRoute({
  getParentRoute: () => rootRoute,
  path: "/discover",
  staticData: { screen: "discover" },
  component: lazyRouteComponent(() => import("@/components/discover"), "DiscoverScreen"),
})
const requestsRoute = createRoute({
  getParentRoute: () => rootRoute,
  path: "/requests",
  validateSearch: (
    search: Record<string, unknown>
  ): {
    requestId?: string
    rules?: boolean
    find?: string
    stage?: "active" | "confirmed" | "watched" | "failed" | "removed"
    media?: "movie" | "tv" | "music"
  } => ({
    rules: search.rules === true ? true : undefined,
    find: searchText(search.find),
    stage: oneOf(["active", "confirmed", "watched", "failed", "removed"] as const, search.stage),
    media: oneOf(["movie", "tv", "music"] as const, search.media),
    requestId: typeof search.requestId === "string" ? search.requestId : undefined,
  }),
  beforeLoad: async ({ context, search }) => {
    if (
      !search.requestId ||
      !("groups" in context) ||
      context.groups?.setupPending ||
      !features(context.groups).screens.requests
    )
      return
    const { recordTitleRef, requestRecord } = await import("@/lib/requests")
    let record: RequestRecord
    try {
      record = await context.queryClient.fetchQuery(requestRecord(search.requestId))
    } catch (cause) {
      if (cause instanceof APIRequestError && cause.status === 404)
        throw redirect({ to: "/requests", search: {}, replace: true })
      return
    }
    throw redirect({
      href: appPath(titleHref(recordTitleRef(record), { connectionId: record.connectionId, requestId: record.id })),
      replace: true,
    })
  },
  staticData: { screen: "requests" },
  component: lazyRouteComponent(() => import("@/components/requests"), "RequestsScreen"),
})
const positive = (value: unknown) => {
  const n = typeof value === "number" ? value : typeof value === "string" ? Number(value) : Number.NaN
  return Number.isInteger(n) && n > 0 ? n : undefined
}
const oneOf = <T extends string>(values: readonly T[], value: unknown) => values.find(option => option === value)
export type WatchingSearch = {
  stream?: string
  viewer?: number
  person?: number
  server?: "plex" | "silo" | "jellyfin" | "emby"
  type?: "movie" | "episode" | "track" | "other"
  range?: DateRange
  title?: string
  q?: string
  short?: boolean
}
const watchingRoute = createRoute({
  getParentRoute: () => rootRoute,
  path: "/watching",
  validateSearch: (search: Record<string, unknown>): WatchingSearch => ({
    stream: searchText(search.stream),
    viewer: positive(search.viewer),
    person: positive(search.viewer) ? undefined : positive(search.person),
    server: oneOf(["plex", "silo", "jellyfin", "emby"], search.server),
    type: oneOf(["movie", "episode", "track", "other"], search.type),
    range: oneOf(dateRanges, search.range),
    title: searchText(search.title),
    q: searchText(search.q),
    short: search.short === true || search.short === "true" ? true : undefined,
  }),
  staticData: { screen: "watching" },
  component: lazyRouteComponent(() => import("@/components/watching"), "WatchingScreen"),
})
const statsRoute = createRoute({
  getParentRoute: () => rootRoute,
  path: "/stats",
  validateSearch: (search: Record<string, unknown>): StatsSearch => ({
    period: oneOf(statsPeriods, search.period),
    type: oneOf(["movie", "episode", "track", "other"], search.type),
    viewer: positive(search.viewer),
    person: positive(search.viewer) ? undefined : positive(search.person),
    group: oneOf(statsGroups, search.group),
    show: oneOf(statsShows, search.show),
    split: oneOf(statsSplits, search.split),
  }),
  staticData: { screen: "stats" },
  component: lazyRouteComponent(() => import("@/components/watch-stats"), "WatchStatsScreen"),
})
const viewersRoute = createRoute({
  getParentRoute: () => rootRoute,
  path: "/viewers",
  staticData: { screen: "viewers" },
  component: lazyRouteComponent(() => import("@/components/viewers"), "ViewersScreen"),
})
const missingRoute = createRoute({
  getParentRoute: () => rootRoute,
  path: "$",
  staticData: { screen: "missing" },
})
const routeTree = rootRoute.addChildren([
  missingRoute,
  indexRoute,
  householdRoute,
  activityRoute,
  setupRoute,
  signInRoute,
  mismatchesRoute,
  serversRoute,
  connectionsRoute,
  accountRoute,
  searchRoute,
  discoverRoute,
  requestsRoute,
  watchingRoute,
  statsRoute,
  viewersRoute,
  movieRoute,
  tvRoute,
  artistRoute,
])

export function createAppRouter(history?: RouterHistory, queryClient = new QueryClient(), initial?: InitialStatus) {
  const defaults = queryClient.getDefaultOptions()
  const automatic = () => !queryClient.getQueryData(groupKey)
  queryClient.setDefaultOptions({
    ...defaults,
    queries: { refetchOnWindowFocus: automatic, refetchOnReconnect: automatic, ...defaults.queries },
  })
  return createRouter({
    routeTree,
    basepath: appBase,
    history,
    context: {
      queryClient,
      readStatus: () => {
        const status = initial
        initial = undefined
        return { status: status ?? queryClient.fetchQuery(authStatusOptions), startup: !!status }
      },
    },
    scrollRestoration: true,
    scrollToTopSelectors: [".reading-pane"],
  })
}

declare module "@tanstack/react-router" {
  interface StaticDataRouteOption {
    screen?: WorkspaceScreen
  }
  interface Register {
    router: ReturnType<typeof createAppRouter>
  }
}
