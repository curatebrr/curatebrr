import type { Connection } from "@/lib/connections"
import { defaultMinimumAvailability, type RequestDefaults, type RequestOptions } from "@/lib/requests"

export function Settings({
  options,
  profile,
  root,
  setProfile,
  setRoot,
  defaults = false,
  emptyLabel,
}: {
  options: RequestOptions
  profile: string
  root: string
  setProfile: (value: string) => void
  setRoot: (value: string) => void
  defaults?: boolean
  emptyLabel?: string
}) {
  return (
    <div className="settings-fields">
      <label className="field">
        Quality profile
        <select aria-label="Quality profile" value={profile} onChange={event => setProfile(event.target.value)}>
          {(defaults || !options.defaults.qualityProfileId || profile === "") && (
            <option value="">{emptyLabel || "Choose quality profile"}</option>
          )}
          {profile && !options.qualityProfiles.some(item => String(item.id) === profile) && (
            <option value={profile}>
              Profile {profile}
              {!defaults && Number(profile) === options.defaults.qualityProfileId ? " (default)" : ""}
            </option>
          )}
          {options.qualityProfiles.map(item => (
            <option key={item.id} value={item.id}>
              {item.name}
              {!defaults && item.id === options.defaults.qualityProfileId ? " (default)" : ""}
            </option>
          ))}
        </select>
      </label>
      <label className="field">
        Root folder
        <select aria-label="Root folder" value={root} onChange={event => setRoot(event.target.value)}>
          {(defaults || !options.defaults.rootFolderPath || root === "") && (
            <option value="">{emptyLabel || "Choose root folder"}</option>
          )}
          {root && !options.rootFolders.some(item => item.path === root) && (
            <option value={root}>
              {root}
              {!defaults && root === options.defaults.rootFolderPath ? " (default)" : ""}
            </option>
          )}
          {options.rootFolders.map(item => (
            <option key={item.id} value={item.path}>
              {item.path}
              {!defaults && item.path === options.defaults.rootFolderPath ? " (default)" : ""}
            </option>
          ))}
        </select>
      </label>
    </div>
  )
}

export function RequestDefaultsFields({
  kind,
  options,
  value,
  onChange,
  error,
}: {
  kind: Connection["kind"]
  options: RequestOptions
  value: RequestDefaults
  onChange: (value: RequestDefaults) => void
  error: string
}) {
  return (
    <>
      <p className="small muted">Requests can use different settings.</p>
      {error && (
        <p className="notice status-error" role="alert">
          {error}
        </p>
      )}
      <fieldset className="connection-fields">
        {kind === "sonarr" && <legend>Series</legend>}
        <Settings
          defaults
          options={options}
          profile={value.qualityProfileId ? String(value.qualityProfileId) : ""}
          root={value.rootFolderPath}
          setProfile={profile => onChange({ ...value, qualityProfileId: Number(profile) })}
          setRoot={root => onChange({ ...value, rootFolderPath: root })}
        />
      </fieldset>
      {kind === "sonarr" && (
        <fieldset className="connection-fields">
          <legend>Anime</legend>
          <Settings
            defaults
            emptyLabel="Same as series"
            options={options}
            profile={value.anime?.qualityProfileId ? String(value.anime.qualityProfileId) : ""}
            root={value.anime?.rootFolderPath || ""}
            setProfile={profile =>
              onChange({
                ...value,
                anime: {
                  qualityProfileId: Number(profile),
                  rootFolderPath: value.anime?.rootFolderPath || "",
                },
              })
            }
            setRoot={root =>
              onChange({
                ...value,
                anime: {
                  qualityProfileId: value.anime?.qualityProfileId || 0,
                  rootFolderPath: root,
                },
              })
            }
          />
        </fieldset>
      )}
      {kind === "radarr" && (
        <label className="field">
          Minimum availability
          <select
            aria-label="Minimum availability"
            value={value.minimumAvailability || defaultMinimumAvailability}
            onChange={event => {
              const availability = event.target.value
              if (availability === "announced" || availability === "inCinemas" || availability === "released")
                onChange({ ...value, minimumAvailability: availability })
            }}
          >
            <option value="announced">Announced</option>
            <option value="inCinemas">In cinemas</option>
            <option value="released">Released</option>
          </select>
        </label>
      )}
    </>
  )
}
