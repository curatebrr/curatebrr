import { features } from "@/lib/groups"
import { QueryClient } from "@tanstack/react-query"
import { authStatusOptions, watchSessionChanges } from "@/lib/auth"
import { appBase } from "@/lib/app-path"
import { additionsOptions } from "@/lib/watch"

export const queryClient = new QueryClient()

// A replacement document may still be in flight when the router or React finishes loading.
const lifetime = new AbortController()
export const documentSession = lifetime.signal
const stopWatching = watchSessionChanges(() => {
  lifetime.abort()
  document.body.hidden = true
  queryClient.clear()
  window.location.replace(appBase)
})
if (import.meta.hot) import.meta.hot.dispose(stopWatching)

export const initialStatus = queryClient.fetchQuery(authStatusOptions)
void initialStatus.then(
  status => {
    if (
      status.authenticated &&
      !status.requester &&
      !status.setupRequired &&
      !status.groups?.setupPending &&
      features(status.groups).landing === "/" &&
      features(status.groups).recentlyAdded &&
      location.pathname === appBase &&
      !location.search &&
      !documentSession.aborted
    ) {
      void queryClient.prefetchQuery(additionsOptions("all"))
    }
  },
  () => undefined
)
