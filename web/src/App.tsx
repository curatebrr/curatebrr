import { QueryClientProvider } from "@tanstack/react-query"
import { RouterProvider } from "@tanstack/react-router"
import { documentSession, queryClient, initialStatus } from "@/lib/startup"
import { createAppRouter } from "@/router"

const router = createAppRouter(undefined, queryClient, initialStatus)
if (!documentSession.aborted) void router.load()

export default function App() {
  return (
    <QueryClientProvider client={queryClient}>
      <RouterProvider router={router} />
    </QueryClientProvider>
  )
}
