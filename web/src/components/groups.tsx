import { useMutation, useQueryClient } from "@tanstack/react-query"
import { Library, SlidersHorizontal } from "lucide-react"
import { useId, useState } from "react"
import { Modal } from "@/components/ui-common"
import { appBase } from "@/lib/app-path"
import { isUnauthorized } from "@/lib/auth-error"
import { saveGroups, useGroups, type Group, type GroupResponse, type missingSetup, type Settings } from "@/lib/groups"
import { groupKeys as groups, groupNames as names } from "@/lib/connections"
import { useSessionGuard } from "@/lib/ui-hooks"
import "./groups.css"

const requirements = {
  requests: "Search and request titles through Radarr, Sonarr or Lidarr.",
  playback: "See current streams and record plays on a media server.",
  refreshes: "Refresh a media server when an Arr imports a file.",
}
const setupHints = {
  requests: "Choose Requests on a Radarr, Sonarr or Lidarr connection.",
  playback: "Choose Playback on a media server. Select libraries for Jellyfin or Emby.",
  refreshes:
    "Choose Refreshes on an Arr and a media server with selected libraries. Lidarr needs a webhook and Plex or Silo.",
}

type Option = { key: string; label: string; requires?: string; hint?: string }
const discover = {
  key: "discover",
  label: "Discover",
  hint: "Use the TMDB API for movies and TV, or Lidarr for upcoming albums. Search works without either.",
}
const options: Record<Group, Option[]> = {
  requests: [
    discover,
    {
      key: "availability",
      label: "Availability",
      hint: "Select libraries on a media server used for Requests. Albums need Plex.",
    },
    {
      key: "household",
      label: "Household access",
      hint: "Connect Radarr or Sonarr. New requesters need approval by default.",
    },
    { key: "tags", label: "Tags" },
    { key: "rules", label: "Rules" },
  ],
  playback: [
    {
      key: "recording",
      label: "Recording",
      hint: "Turning recording off keeps live streams and past plays. Gaps stay Unknown.",
    },
    {
      key: "tautulli",
      label: "Tautulli import",
      requires: "recording",
      hint: "Choose Playback on Tautulli and its matching Plex server.",
    },
  ],
  refreshes: [
    {
      key: "confirmation",
      label: "Confirmation",
      hint: "Check the current file after a refresh. Album confirmation needs Plex.",
    },
    { key: "retries", label: "Retries", requires: "confirmation" },
    { key: "comparison", label: "Comparison", hint: "Compare Radarr and Sonarr files with Plex or Silo libraries." },
    {
      key: "reportOnly",
      label: "Report only",
      requires: "comparison",
      hint: "Report differences without starting repairs.",
    },
  ],
}
const shared: Option[] = [
  {
    key: "recentlyAdded",
    label: "Recently added",
    hint: "Select Recently added and libraries on Plex or Silo. Recording is optional.",
  },
  { key: "discord", label: "Discord", hint: "Choose this group on a Discord connection for supported alerts." },
  { key: "anchor", label: "Storage anchor", hint: "Set anchorPath in config.toml." },
  { key: "mapping", label: "Path mapping", hint: "Set both paths on the media server connection." },
]
const sources = [
  ["tmdbApi", "TMDB API"],
  ["tmdbImages", "TMDB images"],
  ["tvdbImages", "TVDB images"],
  ["musicBrainz", "MusicBrainz"],
  ["fanart", "Fanart.tv"],
  ["coverArtArchive", "Cover Art Archive"],
  ["remotePosters", "Other remote poster URLs"],
] as const

export function GroupCheck({
  label,
  name = label,
  checked,
  change,
  hint,
}: {
  label: string
  name?: string
  checked: boolean
  change: (value: boolean) => void
  hint?: string
}) {
  const hintId = useId()
  return (
    <label className="group-check">
      <input
        type="checkbox"
        aria-label={name}
        aria-describedby={hint ? hintId : undefined}
        checked={checked}
        onChange={event => change(event.target.checked)}
      />
      <span>
        {label}
        {hint && <small id={hintId}>{hint}</small>}
      </span>
    </label>
  )
}

function GroupEditor({ initial, onClose }: { initial: GroupResponse; onClose?: () => void }) {
  const client = useQueryClient()
  const [snapshot] = useState(initial)
  const [draft, setDraft] = useState(snapshot.settings)
  const [discoverChosen, setDiscoverChosen] = useState(false)
  const setup = !onClose
  const save = useMutation({
    mutationFn: () => saveGroups(draft, snapshot.version, client),
    onSuccess: () => {
      if (onClose) onClose()
      else window.location.replace(appBase)
    },
  })
  useSessionGuard(save.error)
  function edit(update: (next: Settings) => void) {
    const next = structuredClone(draft)
    update(next)
    setDraft(next)
  }
  function toggle(group: Group, enabled: boolean) {
    edit(next => {
      next.groups[group].enabled = enabled
      if (setup && !discoverChosen) {
        const { requests, playback, refreshes } = next.groups
        requests.options.discover = requests.enabled && !playback.enabled && !refreshes.enabled
      }
    })
  }
  function option(group: Group, item: Option, common = false) {
    const values = draft.groups[group].options
    if (item.requires && !values[item.requires]) return null
    return (
      <GroupCheck
        key={item.key}
        label={item.label}
        name={common ? `${item.label} for ${names[group]}` : item.label}
        checked={values[item.key]}
        change={value => {
          if (item.key === "discover") setDiscoverChosen(true)
          edit(next => {
            next.groups[group].options[item.key] = value
          })
        }}
        hint={
          !common || (values[item.key] && snapshot.resolved.groups[group].options[item.key] === "needsSetup")
            ? item.hint
            : undefined
        }
      />
    )
  }
  const choices = groups.map(group => (
    <GroupCheck
      key={group}
      label={names[group]}
      checked={draft.groups[group].enabled}
      change={enabled => toggle(group, enabled)}
      hint={setup ? requirements[group] : undefined}
    />
  ))
  const error = save.isError && !isUnauthorized(save.error) && (
    <div role="alert" className="notice status-error">
      {save.error.message}
      <button type="button" className="btn" onClick={() => window.location.reload()}>
        Reload
      </button>
    </div>
  )
  const submit = (
    <button type="button" className="btn primary" disabled={save.isPending} onClick={() => save.mutate()}>
      {save.isPending ? "Saving..." : setup ? "Continue" : "Save changes"}
    </button>
  )
  if (setup)
    return (
      <main className="auth-page">
        <div className="authwrap">
          <div className="brand authbrand">
            <Library className="icon" />
            curatebrr
          </div>
          <section className="card authcard">
            <h1>What should curatebrr do?</h1>
            <p className="desc">Choose any combination. You can change it later in Connections.</p>
            <fieldset className="chooser-options" disabled={save.isPending}>
              {choices}
              {draft.groups.requests.enabled && option("requests", discover)}
            </fieldset>
            {error}
            {submit}
          </section>
          <p className="authnote">Outside sources stay off until you enable them in Connections.</p>
        </div>
      </main>
    )
  const active = groups.filter(group => draft.groups[group].enabled)
  return (
    <Modal
      title="Groups and sources"
      busy={save.isPending}
      onClose={onClose}
      footer={
        <>
          {error}
          <button type="button" className="btn" disabled={save.isPending} onClick={onClose}>
            Cancel
          </button>
          {submit}
        </>
      }
    >
      <fieldset className="group-options" disabled={save.isPending}>
        <div className="group-switches">{choices}</div>
        <p className="small muted">
          Turning a group off keeps its settings and records. Gaps in recording stay Unknown.
        </p>
        {active.map(group => (
          <section className="group-section" key={group}>
            <h3>{names[group]}</h3>
            {snapshot.resolved.groups[group].state === "needsSetup" && (
              <p className="small muted">{setupHints[group]}</p>
            )}
            <div className="group-grid">
              {options[group].map(item => option(group, item))}
              {shared.map(item => option(group, item, true))}
            </div>
          </section>
        ))}
        {groups.some(group => draft.groups[group].options.recentlyAdded) && (
          <button
            type="button"
            className="btn"
            onClick={() =>
              edit(next => {
                for (const group of groups) next.groups[group].options.recentlyAdded = false
              })
            }
          >
            Turn off Recently added everywhere
          </button>
        )}
        <section className="group-section">
          <h3>Outside sources</h3>
          <p className="small muted">Allow each service separately. No outside sources run when all groups are off.</p>
          <div className="group-grid">
            {sources.map(([key, label]) => (
              <GroupCheck
                key={key}
                label={label}
                checked={draft.sources[key]}
                change={value =>
                  edit(next => {
                    next.sources[key] = value
                  })
                }
                hint={
                  draft.sources[key] &&
                  (key === "tmdbApi" || key === "fanart") &&
                  snapshot.resolved.sources[key] === "needsSetup"
                    ? "Requires a configured API key."
                    : undefined
                }
              />
            ))}
          </div>
        </section>
      </fieldset>
    </Modal>
  )
}

export function GroupChooser() {
  const data = useGroups()
  return <GroupEditor initial={data} />
}

export function ManageGroups() {
  const data = useGroups()
  const [open, setOpen] = useState(false)
  return (
    <>
      <button type="button" className="btn" onClick={() => setOpen(true)}>
        <SlidersHorizontal className="icon" />
        Manage groups
      </button>
      {open && <GroupEditor initial={data} onClose={() => setOpen(false)} />}
    </>
  )
}

export function SetupHints() {
  const data = useGroups()
  const missing = groups.filter(group => data.resolved.groups[group].state === "needsSetup")
  if (!missing.length) return null
  return (
    <div className="notice neutral">
      {missing.map(group => (
        <p key={group}>
          <strong>{names[group]} needs setup. </strong>
          {setupHints[group]}
        </p>
      ))}
    </div>
  )
}

export function MissingSetup({ groups, options: keys }: ReturnType<typeof missingSetup>) {
  const features = [...Object.values(options).flat(), ...shared]
  const hints = [...groups.map(group => setupHints[group]), ...keys.map(key => features.find(o => o.key === key)?.hint)]
  return hints.map(hint => <p key={hint}>{hint}</p>)
}
