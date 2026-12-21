import { StrictMode } from "react"
import { documentSession } from "@/lib/startup"
import "@/index.css"

const root = document.getElementById("root")
if (!root) throw new Error("Application root element is missing")

const [{ default: App }, { createRoot }] = await Promise.all([import("@/App"), import("react-dom/client")])
if (!documentSession.aborted) {
  const app = createRoot(root)
  documentSession.addEventListener("abort", () => app.unmount(), { once: true })
  app.render(
    <StrictMode>
      <App />
    </StrictMode>
  )
}
