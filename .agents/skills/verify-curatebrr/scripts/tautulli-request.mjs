// SPDX-License-Identifier: GPL-2.0-or-later

export async function request(url, options = {}, timeout = 15000, deadline = Infinity) {
  const remaining = deadline - Date.now()
  if (remaining <= 0) throw new DOMException("Request deadline exceeded", "TimeoutError")
  const response = await fetch(url, {
    ...options,
    signal: AbortSignal.timeout(Math.floor(Math.min(timeout, remaining))),
  })
  const text = await response.text()
  return { status: response.status, ok: response.ok, headers: response.headers, text, json: () => JSON.parse(text) }
}

export async function until(check, seconds = 300, deadline = Infinity) {
  const end = Math.min(deadline, Date.now() + seconds * 1000)
  while (Date.now() < end) {
    if (await check(end)) return
    await new Promise(resolve => setTimeout(resolve, Math.max(0, Math.min(100, end - Date.now()))))
  }
  throw new Error("Tautulli proof timed out")
}
