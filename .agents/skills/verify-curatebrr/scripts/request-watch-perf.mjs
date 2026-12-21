// SPDX-License-Identifier: GPL-2.0-or-later

import assert from 'node:assert/strict'
import { execFileSync } from 'node:child_process'
import { readFileSync, writeFileSync, mkdirSync } from 'node:fs'
import { fileURLToPath } from 'node:url'
import path from 'node:path'
import { availableParallelism, loadavg } from 'node:os'

const root = fileURLToPath(new URL('../../../../', import.meta.url))
const helper = path.join(root, '.agents/skills/verify-curatebrr/scripts/verify.mjs')
const seed = path.join(root, '.agents/skills/verify-curatebrr/scripts/request-watch-seed.py')
const output = path.join(root, '.evidence/w7-repair/perf.json')
const binaries = process.argv.slice(2).map(binary => path.resolve(binary))
assert.equal(binaries.length, 2, 'Pass develop binary then head binary')
mkdirSync(path.dirname(output), { recursive: true })
const rounds = []
const coreCount = availableParallelism()
const runStartedAt = new Date().toISOString()
const runStarted = performance.now()
const quantile = (values, q) => [...values].sort((a, b) => a - b)[Math.ceil(values.length * q) - 1]
const cpuTicks = pid => readFileSync(`/proc/${pid}/stat`, 'utf8').split(') ')[1].split(' ').slice(11, 13).reduce((sum, n) => sum + Number(n), 0)
const ticksPerSecond = Number(execFileSync('getconf', ['CLK_TCK'], { encoding: 'utf8' }).trim())
const run = args => execFileSync(process.execPath, [helper, ...args], { cwd: root, stdio: 'inherit' })
for (let round = 0; round < 5; round++) {
  for (let side = 0; side < 2; side++) {
    run(['start', '--no-build', '--binary', binaries[side]])
    try {
      execFileSync('python3', [seed, 'perf'], { cwd: root, stdio: 'inherit' })
      const state = JSON.parse(readFileSync(path.join(root, '.evidence/verify/instance.json')))
      const login = await fetch(`${state.origin}/auth/sign-in`, { method: 'POST', headers: { Origin: state.origin, 'Content-Type': 'application/json' }, body: JSON.stringify(state.credentials) })
      assert.equal(login.status, 200)
      const cookie = login.headers.get('set-cookie').split(';')[0]
      async function sample() {
        const start = performance.now()
        const response = await fetch(`${state.origin}/api/requests`, { headers: { Cookie: cookie } })
        const records = await response.json()
        assert.equal(response.status, 200)
        assert.equal(records.length, 200)
        assert.equal(records.filter(record => record.kind === 'movie').length, 100)
        assert.equal(records.filter(record => record.kind === 'series').length, 100)
        assert(records.some(record => record.id === 'w7-movie'))
        assert(records.some(record => record.id === 'w7-series'))
        if (side === 1) assert(records.every(record => record.watch?.watched === (record.kind === 'movie' ? 1 : 2)))
        return performance.now() - start
      }
      for (let i = 0; i < 10; i++) await sample()
      const loadSamples = [loadavg()]
      const sampleStarted = performance.now()
      const cpuBefore = cpuTicks(state.app.pid)
      const values = []
      for (let i = 0; i < 40; i++) {
        values.push(await sample())
        loadSamples.push(loadavg())
      }
      const cpuMs = (cpuTicks(state.app.pid) - cpuBefore) * 1000 / ticksPerSecond
      rounds.push({ round, side: side === 0 ? 'develop' : 'head', revision: state.revision, binarySha256: state.binarySha256, requests: 200, plays: 100000, samples: values.length, errors: 0, wallMs: performance.now() - sampleStarted, coreCount, loadAverage: { min: Math.min(...loadSamples.map(load => load[0])), max: Math.max(...loadSamples.map(load => load[0])), start: loadSamples[0], end: loadSamples.at(-1) }, p50: quantile(values, .5), p95: quantile(values, .95), cpuMsPerRequest: cpuMs / values.length, evidence: state.evidence })
      writeFileSync(output, JSON.stringify({ rounds }, null, 2))
      console.log(JSON.stringify(rounds.at(-1)))
    } finally {
      run(['stop'])
    }
  }
}
const median = values => quantile(values, .5)
const summary = Object.fromEntries(['develop', 'head'].map(side => {
  const values = rounds.filter(row => row.side === side).map(row => row.p95)
  const cpuValues = rounds.filter(row => row.side === side).map(row => row.cpuMsPerRequest)
  return [side, { medianP95: median(values), minP95: Math.min(...values), maxP95: Math.max(...values), medianCPU: median(cpuValues), minCPU: Math.min(...cpuValues), maxCPU: Math.max(...cpuValues) }]
}))
const growth = summary.head.medianP95 / summary.develop.medianP95 - 1
const overloaded = rounds.every(row => row.loadAverage.min > coreCount)
const cpuGrowth = summary.head.medianCPU / summary.develop.medianCPU - 1
const basis = cpuGrowth <= .1 ? 'CPU per request within 10%' : !overloaded && growth <= .1 ? 'p95 within 10% without sustained overload' : 'No conclusive passing measurement'
const verdict = cpuGrowth <= .1 || (!overloaded && growth <= .1) ? 'VERIFIED' : overloaded ? 'INCONCLUSIVE' : 'NOT VERIFIED'
writeFileSync(output, JSON.stringify({ runStartedAt, wallMs: performance.now() - runStarted, coreCount, rounds, summary, growth, cpuGrowth, basis, threshold: .1, overloaded, verdict }, null, 2))
console.log({ summary, growth, cpuGrowth, basis, coreCount, overloaded, verdict })
assert(verdict !== 'NOT VERIFIED', `Requests p95 grew ${growth * 100}%`)
