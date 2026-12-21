import { appPath } from "@/lib/app-path"

const appLogos: Readonly<Partial<Record<string, string>>> = {
  radarr: "/radarr.svg",
  sonarr: "/sonarr.svg",
  lidarr: "/lidarr.svg",
  plex: "/plex.svg",
  silo: "/silo.png",
}

export function AppLogo({ kind, label, size = 16 }: { kind?: string; label?: string; size?: number }) {
  const src = kind && Object.hasOwn(appLogos, kind) ? appLogos[kind] : undefined
  return src ? (
    <img
      fetchPriority="low"
      className="app-logo"
      src={appPath(src)}
      width={size}
      height={size}
      alt={label ?? ""}
      title={label}
    />
  ) : null
}
