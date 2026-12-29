import { ownerGroups } from "@/test/groups"
import { GroupContext, groupKey } from "@/lib/groups"
import { QueryClient, QueryClientProvider } from "@tanstack/react-query"
import { cleanup, fireEvent, render, screen, waitFor, within } from "@testing-library/react"
import { afterEach, expect, test, vi } from "vitest"
import { ConnectionsScreen } from "@/components/connections"
import type { ProfileProvider } from "@/lib/profile-providers"

vi.mock("@tanstack/react-router", () => ({ useRouter: () => ({}), useNavigate: () => vi.fn(), useSearch: () => ({}) }))

afterEach(() => {
  cleanup()
  vi.unstubAllGlobals()
})

const path = "/api/auth/profile-providers"
const servers = [
  { kind: "jellyfin", id: "jf/1", name: "Private one" },
  { kind: "jellyfin", id: "jf2", name: "Private two" },
  { kind: "emby", id: "emby", name: "Private three" },
  { kind: "plex", id: "plex", name: "Private Plex" },
  { kind: "silo", id: "silo", name: "Private Silo" },
].map(item => ({
  ...item,
  url: "https://private.example",
  profileId: "",
  webhookURL: "",
  webhookCredentialsSet: false,
  pathMapping: { from: "", to: "" },
  libraries: [],
  selectedLibraries: [],
}))

function setup() {
  const state = {
    providers: [{ connectionId: "jf2", label: "Cabin", allowHTTP: false }] as ProfileProvider[],
    writes: [] as [string, string, unknown][],
    error: false as false | { status: number; error: string },
  }
  vi.stubGlobal("fetch", async (url: string, init: RequestInit) => {
    if (url === "/api/connections") return Response.json(servers)
    if (url === path) return Response.json({ items: state.providers })
    const body = init.body ? JSON.parse(String(init.body)) : null
    state.writes.push([url, init.method || "GET", body])
    if (state.error) return Response.json({ error: state.error.error }, { status: state.error.status })
    const connectionId = decodeURIComponent(url.split("/").at(-1) ?? "")
    state.providers = state.providers.filter(item => item.connectionId !== connectionId)
    if (body) state.providers.push({ ...body, connectionId })
    return new Response(null, { status: 204 })
  })
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  const groups = ownerGroups(Object.fromEntries(servers.map(s => [s.id, s.kind])))
  client.setQueryData(groupKey, groups)
  client.setQueryData(["ui", "profile-providers"], [])
  render(
    <GroupContext.Provider value={groups}>
      <QueryClientProvider client={client}>
        <ConnectionsScreen />
      </QueryClientProvider>
    </GroupContext.Provider>
  )
  return { state, client, groups }
}

async function settings(name: string) {
  fireEvent.click(await screen.findByRole("button", { name: `Sign-in settings for ${name}` }))
  return within(screen.getByRole("dialog", { name: `Sign-in for ${name}` }))
}

test("each saved Jellyfin, Emby or Silo connection gets its own public label and HTTP permission", async () => {
  const { state, client } = setup()
  const first = await settings("Private one")
  expect(screen.getAllByRole("button", { name: /Sign-in settings for/ })).toHaveLength(4)
  const label = first.getByRole("textbox", { name: "Public sign-in label" })
  const http = first.getByRole("checkbox", { name: "Allow unencrypted HTTP" })
  expect((label as HTMLTextAreaElement).value).toBe("")
  expect((http as HTMLInputElement).checked).toBe(false)
  expect(first.getByText(/read passwords or take over sessions/)).toBeTruthy()
  for (const value of [
    "   ",
    "-Invalid",
    "Two  spaces",
    "https://private.example",
    "site.test",
    "A\tB",
    "\u0301Mark",
    "Foo\u200bBar",
    "Foo\u202eBar",
    "A\ufe0f",
    "\nHome",
  ]) {
    fireEvent.change(label, { target: { value } })
    expect(label.getAttribute("aria-invalid")).toBe("true")
    expect(first.getByRole("button", { name: "Enable sign-in" }).hasAttribute("disabled")).toBe(true)
  }
  fireEvent.change(label, { target: { value: "  Home  " } })
  fireEvent.click(first.getByRole("button", { name: "Enable sign-in" }))
  await screen.findByText("Home")
  expect(client.getQueryState(["ui", "profile-providers"])?.isInvalidated).toBe(true)
  expect(screen.getByText("Cabin")).toBeTruthy()

  const third = await settings("Private three")
  fireEvent.change(third.getByRole("textbox"), { target: { value: "Studio" } })
  fireEvent.click(third.getByRole("checkbox"))
  fireEvent.click(third.getByRole("button", { name: "Enable sign-in" }))
  await screen.findByText("HTTP allowed")
  const reopen = await settings("Private three")
  expect((reopen.getByRole("checkbox") as HTMLInputElement).checked).toBe(true)
  expect((reopen.getByRole("textbox") as HTMLTextAreaElement).value).toBe("Studio")
  expect(reopen.getByRole("button", { name: "Save" }).hasAttribute("disabled")).toBe(true)
  fireEvent.click(reopen.getByRole("checkbox"))
  fireEvent.click(reopen.getByRole("button", { name: "Save" }))
  await waitFor(() => expect(screen.queryByText("HTTP allowed")).toBeNull())

  fireEvent.click((await settings("Private one")).getByRole("button", { name: "Disable" }))
  await waitFor(() => expect(screen.queryByText("Home")).toBeNull())
  expect(screen.getByText("Studio")).toBeTruthy()
  expect(screen.getByText("Cabin")).toBeTruthy()
  expect(state.writes).toEqual([
    [`${path}/jf%2F1`, "PUT", { label: "Home", allowHTTP: false }],
    [`${path}/emby`, "PUT", { label: "Studio", allowHTTP: true }],
    [`${path}/emby`, "PUT", { label: "Studio", allowHTTP: false }],
    [`${path}/jf%2F1`, "DELETE", null],
  ])
})

test("failed label changes and cancelled HTTP edits keep the existing owner settings", async () => {
  const { state } = setup()
  state.error = { status: 409, error: "Label already in use." }
  const editor = await settings("Private two")
  fireEvent.change(editor.getByRole("textbox"), { target: { value: "Home" } })
  fireEvent.click(editor.getByRole("checkbox"))
  fireEvent.click(editor.getByRole("button", { name: "Save" }))
  expect((await editor.findByRole("alert")).textContent).toBe("Label already in use.")
  fireEvent.click(editor.getByRole("button", { name: "Cancel" }))
  const reopened = await settings("Private two")
  expect((reopened.getByRole("textbox") as HTMLTextAreaElement).value).toBe("Cabin")
  expect((reopened.getByRole("checkbox") as HTMLInputElement).checked).toBe(false)
  expect(state.writes).toHaveLength(1)
})

test("a revoked provider cannot carry a stale label or HTTP opt-in into a new enable", async () => {
  const { client, state } = setup()
  const editor = await settings("Private two")
  fireEvent.click(editor.getByRole("checkbox"))
  state.providers = []
  await client.invalidateQueries({ queryKey: ["ui", "admin-profile-providers"] })
  await screen.findByRole("button", { name: "Enable sign-in" })
  expect((screen.getByRole("textbox") as HTMLTextAreaElement).value).toBe("")
  expect((screen.getByRole("checkbox") as HTMLInputElement).checked).toBe(false)
  expect(client.getQueryData(["ui", "profile-providers"])).toEqual([])
  expect(state.writes).toHaveLength(0)
})

test("public labels preserve international spelling and have no character cap", async () => {
  const { state } = setup()
  const editor = await settings("Private one")
  const label = editor.getByRole("textbox", { name: "Public sign-in label" })
  const enable = editor.getByRole("button", { name: "Enable sign-in" })
  expect(label.hasAttribute("maxlength")).toBe(false)
  const long = `O’Connell L'été_東京-${"बहुत".repeat(32)}`
  for (const value of ["١ بيت", "𐐀", "Café", "Cafe\u0301", long]) {
    fireEvent.change(label, { target: { value } })
    expect(label.getAttribute("aria-invalid")).toBe("false")
    expect(enable.hasAttribute("disabled")).toBe(false)
  }
  fireEvent.keyDown(label, { key: "Enter" })
  await screen.findByText(long)
  expect(state.writes).toEqual([[`${path}/jf%2F1`, "PUT", { label: long, allowHTTP: false }]])
})

test("a health update preserves a pending sign-in settings edit", async () => {
  const { client, groups } = setup()
  const editor = await settings("Private one")
  fireEvent.change(editor.getByRole("textbox"), { target: { value: "Cinema" } })
  client.setQueryData(["ui", "connections"], {
    version: groups.version,
    rows: servers.map(item => ({ ...item, health: { unhealthy: true } })),
  })
  await screen.findAllByText("Unreachable")
  expect((screen.getByRole("textbox", { name: "Public sign-in label" }) as HTMLTextAreaElement).value).toBe("Cinema")
})

test("a Silo connection enables sign-in with the same editor and shows the HTTPS refusal", async () => {
  const { state } = setup()
  expect(screen.queryByRole("button", { name: "Sign-in settings for Private Plex" })).toBeNull()
  const editor = await settings("Private Silo")
  expect(editor.getByText(/Silo's public address or its Jellyfin-compatible address/)).toBeTruthy()
  fireEvent.change(editor.getByRole("textbox", { name: "Public sign-in label" }), { target: { value: "Living room" } })
  state.error = {
    status: 400,
    error: "Use HTTPS for the browser, Silo's web address and its Jellyfin-compatible address or explicitly allow HTTP",
  }
  fireEvent.click(editor.getByRole("button", { name: "Enable sign-in" }))
  expect((await editor.findByRole("alert")).textContent).toBe(
    "Use HTTPS for the browser, Silo's web address and its Jellyfin-compatible address or explicitly allow HTTP"
  )
  state.error = false
  fireEvent.click(editor.getByRole("checkbox", { name: "Allow unencrypted HTTP" }))
  fireEvent.click(editor.getByRole("button", { name: "Enable sign-in" }))
  await screen.findByText("Living room")
  expect(state.writes).toEqual([
    [`${path}/silo`, "PUT", { label: "Living room", allowHTTP: false }],
    [`${path}/silo`, "PUT", { label: "Living room", allowHTTP: true }],
  ])
})

test.each([
  ["jellyfin", "Private one", "a server administrator"],
  ["emby", "Private three", "a server administrator or a profile allowed to remote control other users"],
])(
  "a new %s login shows its access and playback coverage and keeps the password out of the saved row",
  async (kind, name, whole) => {
    setup()
    const id = servers.find(item => item.name === name)?.id ?? ""
    const saved = `/api/connections/${encodeURIComponent(id)}`
    const calls: [string, string, Record<string, unknown>][] = []
    let account = { name: "Mara", administrator: false, everyProfile: false }
    let signOut = ""
    const inner = fetch
    vi.stubGlobal("fetch", async (url: string, init: RequestInit) => {
      if (!url.startsWith(saved)) return inner(url, init)
      calls.push([url, init.method ?? "GET", JSON.parse(String(init.body ?? "{}"))])
      if (url.endsWith("/sign-in"))
        return Response.json({ account, libraries: [{ id: "films", name: "Films", type: "movies", paths: [] }] })
      return Response.json({}, { headers: signOut ? { "Curatebrr-Sign-Out": signOut } : {} })
    })
    fireEvent.click(await screen.findByRole("button", { name: `Edit ${name}` }))
    const dialog = within(screen.getByRole("dialog"))
    expect(dialog.queryByLabelText(/token|credential/i)).toBeNull()
    expect(dialog.getByText(new RegExp(`sign in as ${whole}\\. Any other profile records only its own`))).toBeTruthy()
    const label = kind === "emby" ? "Emby" : "Jellyfin"
    const username = dialog.getByLabelText<HTMLInputElement>(`${label} username`)
    const password = dialog.getByLabelText<HTMLInputElement>(`${label} password`)
    expect(username.required).toBe(false)
    fireEvent.change(password, { target: { value: "fixture-only" } })
    expect(username.required).toBe(true)
    fireEvent.change(username, { target: { value: "Mara" } })
    fireEvent.click(dialog.getByRole("button", { name: "Next: select libraries" }))
    await dialog.findByText(
      new RegExp(`Playback covers only Mara\\. To cover every profile, go back and sign in as ${whole}`)
    )
    fireEvent.click(dialog.getByRole("button", { name: "Back" }))
    account = { name: "keeper", administrator: true, everyProfile: true }
    fireEvent.click(dialog.getByRole("button", { name: "Next: select libraries" }))
    await dialog.findByText("Playback covers every profile, only in selected libraries.")
    expect(
      dialog.getByText(/Signed in as keeper, a server administrator\. This login can manage the whole server\./)
    ).toBeTruthy()
    signOut = "incomplete"
    fireEvent.click(dialog.getByRole("button", { name: "Save connection" }))
    await screen.findByText(
      `The previous ${label} login or key still works. Remove it in ${label} if you no longer need it.`
    )
    const login = { username: "Mara", password: "fixture-only" }
    expect(calls.map(([url, method, body]) => [url, method, body.login, body.credential])).toEqual([
      [`${saved}/sign-in`, "POST", login, undefined],
      [`${saved}/sign-in`, "POST", login, undefined],
      [saved, "PUT", login, undefined],
    ])
    expect(document.body.innerHTML).not.toContain("fixture-only")
  }
)

test.each([
  ["jellyfin", "Jellyfin"],
  ["emby", "Emby"],
])("a %s login that will not sign out stays named until the owner dismisses it", async (kind, label) => {
  const { state } = setup()
  const address = "https://media.example/base"
  const replies: { status: number; body: unknown; device?: string }[] = [
    { status: 502, body: { error: "Media server libraries unavailable" }, device: "curatebrr FAIL22" },
    {
      status: 200,
      body: { account: { name: "keeper", administrator: true, everyProfile: true }, libraries: [] },
      device: "curatebrr NEXT33",
    },
    { status: 409, body: { error: "Connection changed" }, device: "curatebrr SAVE44" },
  ]
  const inner = fetch
  vi.stubGlobal("fetch", async (url: string, init: RequestInit) => {
    if (init.method !== "POST") return inner(url, init)
    const reply = replies.shift()
    if (!reply) throw new Error("Unexpected request")
    return Response.json(reply.body, {
      status: reply.status,
      headers: { "Curatebrr-Sign-Out": "incomplete", "Curatebrr-Sign-Out-Device": reply.device ?? "" },
    })
  })
  const warning = (device: string) =>
    `${label} did not confirm that curatebrr signed out, so a login may still work. In the ${label} dashboard at ${address}, open Devices and remove “${device}”. Only a server administrator can do this.`
  fireEvent.click(await screen.findByRole("button", { name: "Add connection" }))
  const dialog = within(screen.getByRole("dialog"))
  fireEvent.change(dialog.getByLabelText("Kind"), { target: { value: kind } })
  fireEvent.change(dialog.getByLabelText("Name"), { target: { value: "Lab" } })
  fireEvent.change(dialog.getByLabelText("URL"), { target: { value: address } })
  fireEvent.change(dialog.getByLabelText(`${label} username`), { target: { value: "keeper" } })
  fireEvent.change(dialog.getByLabelText(`${label} password`), { target: { value: "fixture-only" } })
  fireEvent.click(dialog.getByRole("button", { name: "Next: select libraries" }))
  await dialog.findByText(warning("curatebrr FAIL22"))
  fireEvent.click(dialog.getByRole("button", { name: "Next: select libraries" }))
  await dialog.findByText("Playback covers every profile, only in selected libraries.")
  expect(dialog.getByText(warning("curatebrr NEXT33"))).toBeTruthy()
  fireEvent.click(dialog.getByRole("button", { name: "Save connection" }))
  await dialog.findByText(warning("curatebrr SAVE44"))
  fireEvent.click(dialog.getByRole("button", { name: "Cancel" }))
  for (const device of ["FAIL22", "NEXT33", "SAVE44"])
    expect(screen.getByText(warning(`curatebrr ${device}`))).toBeTruthy()
  fireEvent.click(screen.getByRole("button", { name: "Dismiss" }))
  expect(screen.queryByText(/a login may still work/)).toBeNull()
  expect(state.writes).toEqual([])
})

test("an active login stays named when the saved connection cannot be read back", async () => {
  setup()
  const reload = vi.fn()
  vi.stubGlobal("location", { ...window.location, reload })
  const inner = fetch
  vi.stubGlobal("fetch", async (url: string, init: RequestInit) => {
    if (url === "/api/groups") return Response.json({ error: "offline" }, { status: 500 })
    if (url.endsWith("/sign-in"))
      return Response.json(
        { account: { name: "keeper", administrator: true, everyProfile: true }, libraries: [] },
        { headers: { "Curatebrr-Sign-Out": "incomplete", "Curatebrr-Sign-Out-Device": "curatebrr NEXT33" } }
      )
    if (init.method === "PUT") return Response.json({})
    return inner(url, init)
  })
  fireEvent.click(await screen.findByRole("button", { name: "Edit Private one" }))
  const dialog = within(screen.getByRole("dialog"))
  fireEvent.change(dialog.getByLabelText("Jellyfin username"), { target: { value: "keeper" } })
  fireEvent.click(dialog.getByRole("button", { name: "Next: select libraries" }))
  await dialog.findByText(/remove “curatebrr NEXT33”/)
  fireEvent.click(dialog.getByRole("button", { name: "Save connection" }))
  await screen.findByText("Connection saved. Reload this page to see the change.")
  expect(screen.queryByRole("dialog")).toBeNull()
  expect(screen.getByText(/remove “curatebrr NEXT33”/)).toBeTruthy()
  expect(reload).not.toHaveBeenCalled()
})
