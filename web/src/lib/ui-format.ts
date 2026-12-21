export function displayTime(value: string | null) {
  if (!value) return "Not recorded"
  const date = new Date(value)
  return Number.isNaN(date.getTime())
    ? "Not recorded"
    : date.toLocaleString(undefined, { dateStyle: "medium", timeStyle: "short", hourCycle: "h23" })
}
// "Today, 21:10" or "Thu 3 Dec, 08:04" in the viewer's locale, with the year only when it is not this year.
export function shortTime(value: string) {
  const date = new Date(value)
  if (Number.isNaN(date.getTime())) return "Not recorded"
  const now = new Date()
  const day =
    date.toDateString() === now.toDateString()
      ? "Today"
      : date.toLocaleDateString(
          undefined,
          date.getFullYear() === now.getFullYear()
            ? { weekday: "short", day: "numeric", month: "short" }
            : { day: "numeric", month: "short", year: "numeric" }
        )
  return `${day}, ${clockTime(value)}`
}
export function clockTime(value: string) {
  const date = new Date(value)
  return Number.isNaN(date.getTime())
    ? "Unknown"
    : date.toLocaleTimeString(undefined, { hour: "2-digit", minute: "2-digit", hourCycle: "h23" })
}

const relative = new Intl.RelativeTimeFormat("en", { style: "narrow" })

export function relativeTime(value: string | null, now: number) {
  if (!value) return "Unknown"
  const minutes = Math.floor((now - Date.parse(value)) / 60_000)
  if (!Number.isFinite(minutes)) return "Unknown"
  if (minutes < 1) return "just now"
  if (minutes < 60) return relative.format(-minutes, "minute")
  if (minutes < 1440) return relative.format(-Math.floor(minutes / 60), "hour")
  return relative.format(-Math.floor(minutes / 1440), "day")
}
