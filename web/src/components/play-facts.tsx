import { AppLogo } from "@/components/app-logo"
import { TitleLink } from "@/components/title-link"
import { isObserved, positionOf, serverLabels, span, titleParts, type Play } from "@/lib/watch"
const sourceLabels: Record<string, string> = {
  jellyfin: "Observed on Jellyfin",
  emby: "Observed on Emby",
  silo: "Silo playback history",
  recorder: "curatebrr Plex recorder",
  tautulli: "Tautulli import",
}

export function PlayFacts({
  play,
  bodyId,
  onViewer,
}: {
  play: Play
  bodyId?: string
  onViewer?: (id: number) => void
}) {
  const title = titleParts(play)
  return (
    <dl className="history-body" id={bodyId}>
      <div>
        <dt>Media server</dt>
        <dd>
          <span className="watch-app">
            <AppLogo kind={play.serverKind} size={14} />
            <span>{serverLabels[play.serverKind]}</span>
          </span>
        </dd>
      </div>
      <div>
        <dt>Play duration</dt>
        <dd>{play.watchedSeconds === null ? "Unknown" : span(play.watchedSeconds)}</dd>
      </div>
      <div>
        <dt>Paused time</dt>
        <dd>{play.pausedSeconds === null ? "Unknown" : span(play.pausedSeconds)}</dd>
      </div>
      <div>
        <dt>{isObserved(play.source) ? "Last position" : "Stopped at"}</dt>
        <dd>
          {play.endPositionSeconds === null
            ? "Unknown"
            : positionOf(play.endPositionSeconds, play.durationSeconds, play.source)}
        </dd>
      </div>
      <div>
        <dt>Player</dt>
        <dd>{play.player ?? "Unknown"}</dd>
      </div>
      <div>
        <dt>Platform</dt>
        <dd>{play.platform ?? "Unknown"}</dd>
      </div>
      <div>
        <dt>Location</dt>
        <dd>
          {play.streamLocation === "local" ? "Local" : play.streamLocation === "remote" ? "Remote" : "Unknown"}
          {play.clientIp && <span className="watch-meta mono">{play.clientIp}</span>}
        </dd>
      </div>
      <div>
        <dt>Recorded by</dt>
        <dd>{sourceLabels[play.source] ?? play.source}</dd>
      </div>
      {play.completed && (
        <div className="completion-note">
          <dt>Completed</dt>
          <dd>
            {isObserved(play.source)
              ? "At least 90% progress observed."
              : "Recorded as complete by the playback source."}{" "}
            Play duration can differ from the final position.
          </dd>
        </div>
      )}
      <div className="watch-actions">
        {title.link && (
          <TitleLink title={title.link} className="btn">
            {title.linkOn === "detail" ? "Open artist page" : "Open title page"}
          </TitleLink>
        )}
        {onViewer && (
          <button type="button" className="btn" onClick={() => onViewer(play.viewerId)}>
            Plays by {play.viewerName}
          </button>
        )}
      </div>
    </dl>
  )
}
