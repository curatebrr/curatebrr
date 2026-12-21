import type { TitleRefresh } from "@/lib/titles"

export function EventBatch({ events }: { events: TitleRefresh["events"] }) {
  const states = new Map<string, number>()
  for (const event of events) states.set(event.state, (states.get(event.state) ?? 0) + 1)
  return (
    <details className="event-batch">
      <summary>
        {events.length} events · {[...states].map(([state, count]) => `${state} × ${count}`).join(" · ")}
      </summary>
      {events.map(event => (
        <p key={event.id}>
          <time dateTime={event.occurredAt}>{new Date(event.occurredAt).toLocaleTimeString()}</time> · {event.state}
        </p>
      ))}
    </details>
  )
}
