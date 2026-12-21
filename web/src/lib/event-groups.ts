import type { TitleRefresh } from "@/lib/titles"

type EventRow = TitleRefresh["events"][number]
export function eventGroups(events: EventRow[]) {
  const groups: (EventRow & { events: EventRow[] })[] = []
  for (const event of events) {
    const last = groups.at(-1)
    if (
      last &&
      Math.floor(Date.parse(last.occurredAt) / 60000) === Math.floor(Date.parse(event.occurredAt) / 60000) &&
      last.server === event.server &&
      last.detail === event.detail
    )
      last.events.push(event)
    else groups.push({ ...event, events: [event] })
  }
  return groups
}

type ActivityRow = import("@/lib/ui-api").Activity["items"][number]

export function activityGroups(page: ActivityRow[]) {
  const groups: ActivityRow[][] = []
  for (const row of page) {
    const group = groups.at(-1)
    const first = group?.[0]
    if (
      group &&
      first &&
      row.titleRef &&
      (row.detail === "Import" || row.detail === "Upgrade") &&
      (first.detail === "Import" || first.detail === "Upgrade") &&
      row.title === first.title &&
      JSON.stringify(row.titleRef) === JSON.stringify(first.titleRef) &&
      row.arr === first.arr &&
      row.sourceKind === first.sourceKind &&
      row.state === first.state &&
      row.note === first.note &&
      Math.floor(Date.parse(row.occurredAt) / 60000) === Math.floor(Date.parse(first.occurredAt) / 60000)
    )
      group.push(row)
    else groups.push([row])
  }
  return groups
}
