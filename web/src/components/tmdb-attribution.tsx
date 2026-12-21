import { useOutsideSources } from "@/lib/outside-sources"
import { appPath } from "@/lib/app-path"

export function TMDBAttribution() {
  const { allows } = useOutsideSources()
  if (!allows("tmdbApi") && !allows("tmdbImages")) return null
  return (
    <section className="tmdb-attribution" aria-label="TMDB attribution">
      <a href="https://www.themoviedb.org" target="_blank" rel="noreferrer">
        <img src={appPath("/tmdb.svg")} alt="TMDB" width="92" height="12" />
      </a>
      <p className="small muted">This product uses the TMDB API but is not endorsed or certified by TMDB.</p>
    </section>
  )
}
