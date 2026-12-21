// SPDX-License-Identifier: GPL-2.0-or-later

export default async function ({ page, navigate, upstream, assert, api, capture }) {
  const fixture = process.env.GROUP_FIXTURE ?? "both"
  assert.ok(["none", "radarr", "silo", "both"].includes(fixture))
  await navigate("Connections")
  for (const kind of ["radarr", "silo"]) {
    if (fixture !== "both" && fixture !== kind) continue
    await page.getByRole("button", { name: "Add connection", exact: true }).click()
    const form = page.getByRole("dialog")
    const field = name => form.getByLabel(name, { exact: true })
    await field("Kind").selectOption(kind)
    await field("Name").fill(kind)
    await field("URL").fill(upstream.origin + "/" + kind)
    await field(kind === "silo" ? "Silo API key" : "API key").fill("fixture-key")
    if (kind === "silo") {
      await form.getByRole("button", { name: "Load profiles" }).click()
      await field("Silo profile").selectOption("admin-profile")
      await form.getByRole("button", { name: "Next: select libraries" }).click()
      await form.getByRole("checkbox", { name: /Movies/ }).check()
    }
    await form.getByRole("button", { name: "Save connection" }).click()
    await form.waitFor({ state: "hidden" })
    await page.getByRole("button", { name: "Edit " + kind, exact: true }).waitFor()
  }
  assert.equal((await api("GET", "/api/connections")).json.length, fixture === "both" ? 2 : fixture === "none" ? 0 : 1)
  await capture("before-upgrade", "Saved connections on the previous binary")
}
