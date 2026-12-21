// SPDX-License-Identifier: GPL-2.0-or-later

export const groupNames = ["Requests", "Playback", "Refreshes"]
export const sourceLabels = {
  tmdbApi: "TMDB API", tmdbImages: "TMDB images", tvdbImages: "TVDB images",
  musicBrainz: "MusicBrainz", fanart: "Fanart.tv", coverArtArchive: "Cover Art Archive",
  remotePosters: "Other remote poster URLs",
}
export const check = (form, name) => form.getByRole("checkbox", { name, exact: true })
export async function editGroups(page) {
  await page.getByRole("button", { name: "Manage groups" }).click()
  const dialog = page.getByRole("dialog", { name: "Groups and sources" })
  await dialog.waitFor()
  return dialog
}
export async function selectGroups(dialog, mask) {
  for (const [index, name] of groupNames.entries()) await check(dialog, name).setChecked(!!(mask & (1 << index)))
}
export async function saveGroups(page, dialog) {
  const response = page.waitForResponse(r => r.url().endsWith("/api/groups") && r.request().method() === "PUT")
  await dialog.getByRole("button", { name: "Save changes" }).click()
  const result = await response
  if (!result.ok()) throw Error("Group save returned " + result.status())
  await dialog.waitFor({ state: "hidden" })
  return result.json()
}

export async function chooseSignInOnly(page) {
  await page.getByRole("heading", { name: "What should curatebrr do?" }).waitFor()
  await selectGroups(page, 0)
  await page.getByRole("button", { name: "Continue", exact: true }).click()
  await page.getByRole("heading", { name: "Connections", exact: true }).waitFor()
}
