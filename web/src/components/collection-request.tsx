import { useFeatures } from "@/lib/groups"
import { Poster } from "@/components/poster"
import { useEffect, useRef } from "react"
import { Link } from "@tanstack/react-router"
import { AppLogo } from "@/components/app-logo"
import type { Connection } from "@/lib/connections"
import { type RequestPreview, recordStatus, type CollectionOptions, type CollectionResult } from "@/lib/requests"

export function CollectionParts({
  collection,
  connection,
  arrs,
  routes,
}: {
  collection: Exclude<CollectionOptions, { status: string }>
  connection: string
  arrs: Connection[]
  routes: Map<number, NonNullable<RequestPreview["parts"]>[number]>
}) {
  const { rules } = useFeatures()
  return (
    <section className="collection-parts" aria-label="Collection movies">
      <p className="small muted">
        {collection.monitored
          ? `${connection} already monitors this collection and adds future movies automatically.`
          : `${connection} will monitor this collection after this request and add future movies automatically.`}
      </p>
      <ol>
        {collection.parts.map(part => {
          const route = routes.get(part.tmdbId)
          const destination = arrs.find(arr => arr.id === route?.connectionId)?.name ?? connection
          return (
            <li key={part.tmdbId}>
              <div className="collection-thumbnail" aria-hidden="true">
                <Poster data={{ title: part.title, posterUrl: part.posterUrl }} />
              </div>
              <div>
                <span className="collection-part-title">{part.title}</span>
                <span className="small muted">{part.year || "Release date unknown"}</span>
                {rules && route && (
                  <span className="small">
                    {!route.managed && destination !== connection && `${destination} · `}
                    {route.reason}
                  </span>
                )}
              </div>
              {part.managed && (
                <span className="badge green">
                  <AppLogo kind="radarr" />
                  <span>In {route?.managed ? destination : connection}</span>
                </span>
              )}
            </li>
          )
        })}
      </ol>
    </section>
  )
}

export function CollectionResults({
  result,
  connection,
  parts,
}: {
  result: CollectionResult
  connection: string
  parts?: Exclude<CollectionOptions, { status: string }>["parts"]
}) {
  const features = useFeatures()
  const resultRef = useRef<HTMLElement>(null)
  useEffect(() => {
    resultRef.current?.scrollIntoView({ block: "nearest" })
  }, [])
  const { collection } = result
  const partTitle = (id: number) => parts?.find(part => part.tmdbId === id)?.title
  const monitoring =
    collection.monitoring === "monitored"
      ? `${connection} is monitoring this collection and will add future movies.`
      : collection.monitoring === "pending"
        ? `Collection monitoring is pending. ${connection} will create the monitored collection when it refreshes the added movies.`
        : collection.problem || "Collection monitoring failed. Try again."
  return (
    <section ref={resultRef} className="request-result" aria-label="Collection request results">
      <p
        role={collection.monitoring === "failed" ? "alert" : "status"}
        className={`notice ${collection.monitoring === "failed" ? "status-error" : "neutral"}`}
      >
        {monitoring}
      </p>
      {collection.tagFailures?.map(id => (
        <p key={id} role="alert" className="notice status-error">
          Could not apply tags to {partTitle(id) || `TMDB ${id}`}. Check that the movie is still in {connection} before
          retrying.
        </p>
      ))}
      <ul className="collection-results">
        {result.requests.map(record => (
          <li key={record.id}>
            <Link to="/requests" search={{ requestId: record.id }}>
              {record.title || record.movie?.title || partTitle(record.tmdbId) || `Movie · TMDB ${record.tmdbId}`}
            </Link>
            <span className={`badge ${record.state === "failed" ? "red" : "info"}`}>
              {recordStatus(record, connection)}
            </span>
            {record.problem && <p className="small status-error">{record.problem}</p>}
          </li>
        ))}
      </ul>
      <p className="small muted">
        Each movie follows its own request. Open one to follow its progress
        {features.availability && features.confirmation ? " to the media server" : " in Radarr"}.
      </p>
    </section>
  )
}
