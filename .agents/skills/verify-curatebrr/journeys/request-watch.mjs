// SPDX-License-Identifier: GPL-2.0-or-later

import { execFileSync } from 'node:child_process'
import { fileURLToPath } from 'node:url'
const seed = fileURLToPath(new URL('../scripts/request-watch-seed.py', import.meta.url))

export default async function ({ page, capture, navigate, api, upstream, assert }) {
  await navigate('Requests')
  for (const stage of ['before', 'incomplete', 'partial', 'complete']) {
    if (stage !== 'before') execFileSync('python3', [seed, stage])
    for (const width of [390, 1440]) {
      await page.setViewportSize({ width, height: width === 390 ? 844 : 900 })
      await page.reload()
      await page.getByRole('heading', { name: 'Requests', exact: true }).waitFor()
      const movie = page.getByRole('link', { name: 'View request: Interstellar', exact: true })
      await movie.waitFor()
      const records = (await api('GET', '/api/requests')).json
      assert.equal(records.length, 2)
      if (stage === 'before' || stage === 'incomplete') {
        assert(records.every(record => !record.watch))
        assert.equal(await page.locator('.request-watch').count(), 0)
      } else {
        const summary = records.find(record => record.id === 'w7-series').watch
        assert.equal(summary.watched, stage === 'partial' ? 1 : 2)
        assert.equal(summary.total, 2)
        const film = records.find(record => record.id === 'w7-movie').watch
        assert.equal(film.viewerName, 'Alex')
        assert.equal(film.viewers, 2)
      }
      await capture(`${stage}-grid-${width}`, `${stage}: completed plays only; acquisition evidence retained`)
      if (stage === 'partial' || stage === 'complete') {
        for (const [title, expected] of [['Interstellar', 'Watched'], ['Andor', stage === 'partial' ? '1 of 2 episodes watched' : 'Watched']]) {
          await page.getByRole('link', { name: `View request: ${title}`, exact: true }).click()
          const timeline = page.locator('.catalog-timeline')
          await timeline.getByText(expected, { exact: true }).waitFor()
          assert.equal(await timeline.locator('.request-watch time').count(), 1)
          await capture(`${stage}-${title.toLowerCase()}-${width}`, `${expected}, latest viewer and play time after acquisition`, timeline.locator('..'))
          const close = page.getByRole('button', { name: 'Close', exact: true })
          if (await close.count()) await close.click()
          else await page.goto(new URL('/requests', page.url()).href)
          await movie.waitFor()
        }
      }
    }
  }
  assert((await upstream.requests()).every(request => request.method === 'GET'))
}
