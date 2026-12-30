import { useQueryClient } from "@tanstack/react-query"
import { useLayoutEffect, useState } from "react"
import { appPath } from "@/lib/app-path"
import {
  features,
  groupKey,
  groupRecovery,
  liveQueries,
  waitingForGroups,
  watchGroups,
  type GroupResponse,
  type WorkspaceScreen,
  type readGroups,
} from "@/lib/groups"
import { resetLive, setLive } from "@/lib/watch"

export function watchOwnerGroups(update: () => void, onSave = update) {
  const stop = watchGroups(update, onSave)
  window.addEventListener("online", update)
  return () => {
    window.removeEventListener("online", update)
    stop()
  }
}

export function useOwnerUpdates(enabled: boolean, screen: WorkspaceScreen, sync: () => ReturnType<typeof readGroups>) {
  const client = useQueryClient()
  const [live, setConnected] = useState<boolean>()
  const [ready, setReady] = useState(() => screen !== "home" || typeof EventSource === "undefined")
  useLayoutEffect(() => {
    let source: EventSource | undefined
    let suspended = false
    let fallback: number | undefined
    const groups = () => client.getQueryData<GroupResponse>(groupKey)
    function refresh(event: "message" | "streams", first = false) {
      const data = groups()
      if (!data || suspended) return
      const eligible = liveQueries(data, event)
      if (first) {
        void client.resetQueries({
          fetchStatus: "fetching",
          predicate: query => query.state.status === "pending" && eligible(query.queryKey),
        })
      }
      void client.invalidateQueries({
        predicate: query => (!first || query.state.data !== undefined) && eligible(query.queryKey),
      })
    }
    function connect() {
      if (!enabled || suspended || source || typeof EventSource === "undefined" || !features(groups()).shared) return
      const feed = new EventSource(appPath("/api/events"))
      source = feed
      fallback = window.setTimeout(() => setReady(true), 400)
      let opened = false
      let greeting = false
      let checking: { recovery: number } | undefined
      const catchingUp = () => checking && checking.recovery === groupRecovery(client)
      async function catchUp() {
        const check = { recovery: groupRecovery(client) }
        checking = check
        const result = await sync()
        if (source !== feed || checking !== check) return
        checking = undefined
        if (check.recovery !== groupRecovery(client)) return
        if (result === "unchanged" || result === "superseded") {
          refresh("streams")
          refresh("message")
        }
      }
      const status = (connected: boolean) => {
        window.clearTimeout(fallback)
        setReady(true)
        setLive(connected)
        setConnected(connected)
      }
      feed.onopen = () => {
        if (source !== feed) return
        greeting = true
        status(true)
        if (!opened) {
          opened = true
          refresh("message", true)
          return
        }
        void catchUp()
      }
      feed.onerror = () => {
        if (source !== feed) return
        opened = true
        status(false)
        if (feed.readyState === EventSource.CLOSED) {
          source = undefined
          void sync()
        }
      }
      feed.addEventListener("groups", () => {
        if (source !== feed) return
        if (catchingUp()) void catchUp()
        else void sync()
      })
      function update(event: "streams" | "message") {
        if (source !== feed || catchingUp()) return
        if (waitingForGroups(client)) void catchUp()
        else refresh(event)
      }
      feed.addEventListener("streams", () => update("streams"))
      feed.onmessage = () => {
        if (!greeting) update("message")
        greeting = false
      }
    }
    const resume = async (saved = false) => {
      if (suspended) return
      const result = await sync()
      if (!result || suspended) return
      if (!saved && result === "unchanged") void client.refetchQueries({ type: "active", stale: true })
      connect()
    }
    const hide = () => {
      suspended = true
      window.clearTimeout(fallback)
      const feed = source
      source = undefined
      feed?.close()
      resetLive()
    }
    const show = (event: PageTransitionEvent) => {
      if (!event.persisted) return
      suspended = false
      void resume()
    }
    const stop = watchOwnerGroups(
      () => void resume(),
      () => void resume(true)
    )
    window.addEventListener("pagehide", hide)
    window.addEventListener("pageshow", show)
    connect()
    return () => {
      stop()
      window.removeEventListener("pagehide", hide)
      window.removeEventListener("pageshow", show)
      hide()
    }
  }, [client, enabled, sync])
  return { live, ready }
}
