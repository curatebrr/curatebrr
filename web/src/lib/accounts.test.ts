import { expect, test } from "vitest"
import { accountServers } from "@/lib/accounts"

test("accountServers keeps servers that share a name apart", () => {
  const viewer = (serverId: string, name: string) => ({
    serverId,
    serverName: "Plex",
    name,
    viewerId: null,
    serverRecorded: true,
  })
  const servers = accountServers({
    kind: "silo",
    name: "soren",
    linkedAt: "2026-12-11T12:00:00Z",
    viewers: [viewer("a", "Soren"), viewer("b", "Soren"), viewer("a", "Office")],
  })
  expect(servers.map(server => [server.id, server.viewers.map(v => v.name)])).toEqual([
    ["a", ["Soren", "Office"]],
    ["b", ["Soren"]],
  ])
})
