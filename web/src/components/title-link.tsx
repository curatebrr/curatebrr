import { Link } from "@tanstack/react-router"
import type { ReactNode } from "react"

export type TitleRef =
  | { kind: "movie"; tmdbId: number }
  | { kind: "series"; tvdbId: number }
  | { kind: "artist"; foreignArtistId: string }

// A connection ID opens the title through that arr connection; without one the page picks it.
// A request ID shows that request on the page.
export type TitleSearch = { connectionId?: string; requestId?: string }

// biome-ignore lint/style/useComponentExportOnlyModules: W5 imports titleHref from this module by contract.
export function titleHref(title: TitleRef, search: TitleSearch = {}): string {
  const page =
    title.kind === "movie"
      ? `/movie/${title.tmdbId}`
      : title.kind === "series"
        ? `/tv/${title.tvdbId}`
        : `/artist/${encodeURIComponent(title.foreignArtistId)}`
  const query = new URLSearchParams(Object.entries(search).filter((entry): entry is [string, string] => !!entry[1]))
  return query.size ? `${page}?${query}` : page
}

export function TitleLink({
  title,
  connectionId,
  requestId,
  children,
  className,
  label,
  describedBy,
}: {
  title: TitleRef
  children: ReactNode
  className?: string
  label?: string
  describedBy?: string
} & TitleSearch) {
  const style = className ?? "tlink"
  const search = { connectionId, requestId }
  if (title.kind === "movie")
    return (
      <Link
        className={style}
        aria-label={label}
        aria-describedby={describedBy}
        to="/movie/$tmdbId"
        params={{ tmdbId: String(title.tmdbId) }}
        search={search}
      >
        {children}
      </Link>
    )
  if (title.kind === "series")
    return (
      <Link
        className={style}
        aria-label={label}
        aria-describedby={describedBy}
        to="/tv/$tvdbId"
        params={{ tvdbId: String(title.tvdbId) }}
        search={search}
      >
        {children}
      </Link>
    )
  return (
    <Link
      className={style}
      aria-label={label}
      aria-describedby={describedBy}
      to="/artist/$foreignArtistId"
      params={{ foreignArtistId: title.foreignArtistId }}
      search={search}
    >
      {children}
    </Link>
  )
}
