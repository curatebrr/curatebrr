// SPDX-License-Identifier: GPL-2.0-or-later

import { execFileSync } from 'node:child_process'
import { readFileSync, writeFileSync } from 'node:fs'
import { join } from 'node:path'
import { fileURLToPath } from 'node:url'
import { editGroups, check as checkbox, saveGroups } from './settings.mjs'
import { proxyAuth } from '../scripts/swizzin.mjs'

const fixture = fileURLToPath(new URL('../scripts/request-watch-seed.py', import.meta.url))
const seed = mode => execFileSync('python3', [fixture, mode])
const button = (scope, name) => scope.getByRole('button', { name, exact: true })
const region = (scope, name) => scope.getByRole('region', { name, exact: true })
const heading = (scope, name) => scope.getByRole('heading', { name, exact: true }).waitFor()
const sizes = [{ width: 390, height: 844 }, { width: 1440, height: 900 }]

export default async function ({ page, capture, navigate, origin, appURL, api, upstream, assert }) {
  const movie = { id: 6, tmdbId: 157336, title: 'Interstellar', year: 2014, monitored: true, hasFile: true,
    movieFile: { id: 345 }, overview: 'owner-only-story', tags: [3948], posterUrl: 'http://owner-only.invalid' }
  const series = { id: 3, tvdbId: 393189, title: 'Andor', year: 2022, seriesType: 'standard', titleSlug: 'andor', monitored: true, seasons: [{ seasonNumber: 1, monitored: true }] }
  const fresh = { tmdbId: 81011, title: 'New Snow', year: 2024 }
  const added = { ...fresh, id: 9041, monitored: true, hasFile: false }
  for (const item of [movie, fresh]) upstream.route("GET /tmdb/3/movie/" + item.tmdbId, 200, { id: item.tmdbId, title: item.title, original_language: "en" })
  upstream.route("GET /tmdb/3/find/393189", 200, { tv_results: [{ id: 83867 }] })
  upstream.route("GET /tmdb/3/tv/83867", 200, { id: 83867, name: series.title, original_language: "en" })
  upstream.route('GET /radarr/api/v3/movie/lookup', 200, [movie, fresh])
  upstream.route('GET /radarr/api/v3/movie', 200, [movie])
  upstream.route('GET /radarr/api/v3/movie?tmdbId=81011', 200, [])
  upstream.route('GET /sonarr/api/v3/series/lookup', 200, [series])
  upstream.route('GET /sonarr/api/v3/series', 200, [series])
  upstream.route('GET /sonarr/api/v3/episode', 200, [{ id: 1, seasonNumber: 1, airDateUtc: '2026-01-01T00:00:00Z', monitored: true, hasFile: true, episodeFileId: 202 }])
  upstream.route('GET /plex-down/identity', 200, { MediaContainer: { machineIdentifier: 'plex-requests' } })
  upstream.route('GET /plex-down/library/sections/*', 200, { MediaContainer: { size: 0, Metadata: [] } })
  const writes = () => upstream.requests().filter(r => r.method !== 'GET' && r.path.includes('arr/')).map(r => r.path)
  const run = JSON.parse(readFileSync('.evidence/verify/instance.json', 'utf8'))
  const addition = { type: 'movie', content_id: 'movie-tmdb-329865', title: 'Private Arrival', added_at: new Date().toISOString() }
  writeFileSync(join(run.scratch, 'additions.json'), JSON.stringify({ silo: { movies: [addition] } }))
  assert.match((await api('GET', '/api/recently-added')).text, /Private Arrival/)
  const users = ['alex', 'casey']
  const secret = (await api('GET', '/api/connections')).json.find(c => c.kind === 'radarr').id
  const password = 'fixture-only-password'
  const errors = []
  const readers = []
  const shot = async (p, label, expected) => {
    assert(await p.evaluate(() => document.documentElement.scrollWidth <= innerWidth), label)
    await capture(label, expected, p.locator('body'))
  }
  async function login(p, user) {
    await p.getByLabel('Username', { exact: true }).fill(user)
    await p.getByLabel('Password', { exact: true }).fill(password)
    await button(p, 'Sign in').click()
    await heading(p, 'Discover')
    assert.equal(p.url(), appURL + '/household')
  }
  const tab = (p, name) => button(p.getByRole('navigation'), name).click()
  const find = async (p, name) => {
    await tab(p, 'Search')
    const search = p.getByRole('searchbox')
    await search.fill(name)
    await search.press('Enter')
    await button(p, 'View ' + name).click()
    return p.getByRole('dialog')
  }
  const submit = async (p, name) => {
    const dialog = await find(p, name)
    if (name === series.title) await dialog.getByLabel('Season 1').check()
    if (name === series.title) await shot(p, 'season-selection', 'Requester chooses only seasons')
    await button(dialog, 'Request').click()
    await heading(p, 'My requests')
    await p.getByRole('listitem').filter({ hasText: name }).getByText('Pending').waitFor()
  }
  const decide = async (i, title, action) => {
    const row = region(region(page, 'Household requests'), title).filter({ hasText: users[i] })
    await button(row, 'Review request').click()
    if (action !== 'Retry approval') await row.getByLabel('Private note').fill('owner-only-note')
    await shot(page, 'review-' + i + '-' + title.replaceAll(' ', '-'), 'Owner checks scope, destination and private note')
    await button(row, action).click()
    await row.waitFor({ state: 'hidden' })
  }

  await navigate('Account')
  for (const [i, user] of users.entries()) {
    await page.setViewportSize(sizes[i])
    await button(page, 'Add requester').click()
    await page.locator('input[name=username]').fill(user)
    await page.locator('input[name=password]').fill(password)
    await page.getByText('Allow movie requests', { exact: true }).click()
    if (i) await page.getByText('Allow TV requests', { exact: true }).click()
    assert.equal(await page.getByRole('switch', { name: 'Auto-approve movies' }).isChecked(), false)
    await button(page, 'Create account').click()
    await region(page, user).waitFor()
    await shot(page, 'accounts-' + i, 'Owner sees separate grants and household defaults')
    const context = await page.context().browser().newContext({ viewport: sizes[i], ignoreHTTPSErrors: true,
      ...(origin.startsWith('https:') ? { httpCredentials: { ...proxyAuth, origin } } : {}) })
    context.setDefaultTimeout(8000)
    await context.route('https://image.tmdb.org/**', route => route.abort())
    const p = await context.newPage()
    readers.push(p)
    p.on('pageerror', error => errors.push(error.message))
    p.on('request', request => {
      const url = request.url()
      if (url.startsWith(appURL + '/api/') && !url.startsWith(appURL + '/api/household/')) errors.push(url)
    })
    p.on('response', async response => {
      if (!response.url().startsWith(appURL + '/api/household/') || !response.ok()) return
      const body = await response.text().catch(() => '')
      if (body.includes(secret) || /Private Arrival|owner-only|radarr|sonarr|viewer|tautulli|connectionId|tags|watched|profile|folder|reason|automatic|plex|silo|queue/i.test(body)) errors.push(response.url())
    })
    await p.goto(appURL + '/connections?edit=private-link')
    await login(p, user)
    await button(p, 'View Sinners').waitFor()
    await shot(p, 'discover-' + i, 'Private Discover and permitted movie or TV browsing')
    await p.goto(appURL + '/requests?requestId=private-link')
    await heading(p, 'Discover')
    assert.equal(p.url(), appURL + '/household')
    await submit(p, movie.title)
    if (i) await submit(p, series.title)
    await submit(p, fresh.title)
    await shot(p, 'pending-' + i, 'Separate pending requests with no retry actions')
    assert.deepEqual(writes(), [])
  }
  await navigate('Connections')
  for (const [requests, discover, landing] of [[true, false, 'Search'], [false, false, 'Requests are paused'], [true, true, 'Discover']]) {
    const dialog = await editGroups(page)
    await checkbox(dialog, 'Requests').setChecked(requests)
    if (requests) await checkbox(dialog, 'Discover').setChecked(discover)
    await saveGroups(page, dialog)
    for (const p of readers) {
      if (!requests) {
        const reads = []
        const collect = r => {
          if (r.url().startsWith(appURL + '/api/')) reads.push(r.url().slice(appURL.length))
        }
        p.on('request', collect)
        const checked = p.waitForResponse(r => r.url() === appURL + '/api/household/screens' && r.ok())
        await p.evaluate(() => document.dispatchEvent(new Event('visibilitychange', { bubbles: true })))
        await checked
        await heading(p, landing)
        p.off('request', collect)
        assert.deepEqual([...new Set(reads)], ['/api/household/screens'])
      }
      await p.goto(appURL + '/activity')
      await heading(p, landing)
      assert.equal(p.url(), appURL + '/household')
      if (!discover) assert.equal(await button(p, 'Discover').count(), 0)
      if (!requests) assert.equal(await p.locator('search, .private-list').count(), 0)
      await shot(p, 'landing-' + Number(requests) + Number(discover) + '-' + p.viewportSize().width, landing)
    }
  }
  await navigate('Requests')
  await page.getByText('5 pending').waitFor()
  await decide(1, movie.title, 'Decline')
  assert.deepEqual(writes(), [])
  await decide(0, movie.title, 'Approve')
  await decide(1, series.title, 'Approve')
  assert.deepEqual(writes(), [])
  await page.setViewportSize(sizes[0])
  upstream.route('POST /radarr/api/v3/movie', 503, { error: 'owner-only-lost-reply' })
  const interrupted = region(page, fresh.title).filter({ hasText: users[0] })
  await button(interrupted, 'Review request').click()
  await button(interrupted, 'Approve').click()
  await interrupted.getByText('Waiting for confirmation').waitFor()
  await readers[0].reload()
  const held = await find(readers[0], fresh.title)
  await held.getByText('Pending').waitFor()
  assert.equal(await button(held, 'Request').count(), 0)
  await button(held, 'Close panel').click()
  await page.reload()
  await heading(page, 'Requests')
  upstream.route('GET /radarr/api/v3/movie?tmdbId=81011', 200, [added])
  upstream.route('GET /radarr/api/v3/movie/lookup', 200, [movie, added])
  await decide(0, fresh.title, 'Retry approval')
  await decide(1, fresh.title, 'Approve')
  assert.deepEqual(writes(), ['/radarr/api/v3/movie'])
  seed('seed')
  seed('plex')
  async function check(phase) {
    const result = []
    for (const [i, p] of readers.entries()) {
      for (const size of sizes) {
        await page.setViewportSize(size)
        await p.setViewportSize(size)
        await p.reload()
        await heading(p, 'Discover')
        const downloads = region(p, 'New downloads')
        await downloads.getByText(i ? series.title : movie.title).waitFor()
        assert.equal(await downloads.getByRole('listitem').count(), 1)
        assert.equal(await downloads.getByText(i ? movie.title : series.title).count(), 0)
        result.push(await downloads.innerText())
        if (phase === 'after') await shot(p, 'downloads-' + i + '-' + size.width, 'Only this requester’s confirmed title appears')
        await tab(p, 'My requests')
        await p.getByText('Available').waitFor()
        await p.getByText('Approved').waitFor()
        assert.equal(await p.getByText('Declined').count(), i)
        assert.equal(await p.getByRole('listitem').count(), 2 + i)
        const body = await p.locator('body').innerText()
        assert.doesNotMatch(body, /retry|try again|owner-only|radarr|sonarr|watched|plex|silo|queue|server|autoscan/i)
        assert(!body.includes(users[1-i]))
        result.push(body)
        if (phase === 'after') await shot(p, 'history-' + i + '-' + size.width, 'Private statuses unchanged after a play')
      }
    }
    return result
  }
  const before = await check('before')
  seed('complete')
  assert.equal((await api('GET', '/api/requests/w7-movie')).json.watch.watched, 1)
  assert.deepEqual(await check('after'), before)
  const previews = Array.from({ length: 8 }, (_, i) => ({
    id: 'fixture-' + i, kind: 'movie', titleId: 500 + i, title: 'Test movie ' + (i + 1), status: 'available',
  }))
  const preview = readers[0]
  const historyURL = appURL + '/api/household/requests'
  await preview.route(historyURL, route => route.fulfill({ json: previews }))
  for (const size of sizes) {
    await page.setViewportSize(size)
    await preview.setViewportSize(size)
    await preview.reload()
    const downloads = region(preview, 'New downloads')
    const more = downloads.getByText('7 more downloads')
    await more.waitFor()
    const poster = button(preview, 'View Sinners')
    await poster.waitFor()
    assert((await poster.boundingBox()).y < size.height - 64)
    assert.equal(await downloads.getByRole('listitem').count(), 1)
    await shot(preview, 'compact-' + size.width, 'Eight synthetic downloads leave the catalog visible')
    await more.click()
    assert.equal(await downloads.getByRole('listitem').count(), 8)
    await shot(preview, 'expanded-' + size.width, 'All eight synthetic titles are accessible')
  }
  await preview.unroute(historyURL)
  for (const p of readers) {
    await p.route('**/api/household/discover?*', route => route.fulfill({ status: 503, body: 'owner-only' }))
    await p.reload()
    await p.getByText(/Trending titles are unavailable/).first().waitFor()
    assert.doesNotMatch(await p.locator('body').innerText(), /owner-only|connected|retry|try again/i)
    const dialog = await find(p, movie.title)
    await dialog.getByText('This request is already in My requests.').waitFor()
    assert.equal(await button(dialog, 'Request').count(), 0)
    await button(dialog, 'Close panel').click()
    await tab(p, 'My requests')
    await p.getByText('Available').waitFor()
  }
  const tv = await find(readers[1], series.title)
  await tv.getByLabel('Season 1').check()
  assert.equal(await button(tv, 'Request').count(), 0)
  await button(tv, 'Close panel').click()
  upstream.route('GET /radarr/api/v3/movie?tmdbId=81011', 200, [])
  upstream.route('GET /radarr/api/v3/movie/lookup', 200, [movie, fresh])
  const replacement = await find(readers[0], fresh.title)
  await replacement.getByText(/Previous request/).waitFor()
  await button(replacement, 'Request').waitFor()
  await button(replacement, 'Close panel').click()
  const otherTab = await readers[0].context().newPage()
  await otherTab.goto(appURL + '/stats')
  await heading(otherTab, 'Discover')
  await button(readers[0], 'Sign out').click()
  await heading(otherTab, 'Sign in')
  await heading(readers[0], 'Sign in')
  await login(readers[0], users[1])
  await region(readers[0], 'New downloads').getByText(series.title).waitFor()
  assert.equal(await region(readers[0], 'New downloads').getByText(movie.title).count(), 0)
  await region(otherTab, 'New downloads').getByText(series.title).waitFor()
  await navigate('Account')
  const account = region(page, users[1])
  await button(account, 'Edit access').click()
  await button(account, 'Disable account').click()
  await account.getByText('Account disabled', {exact:true}).waitFor()
  for (const p of readers) {
    await tab(p, 'My requests')
    await heading(p, 'Sign in')
    assert.equal(await p.getByText(series.title).count(), 0)
    await p.context().close()
  }
  assert.deepEqual(writes(), ['/radarr/api/v3/movie'])
  assert.deepEqual(errors, [])
}
