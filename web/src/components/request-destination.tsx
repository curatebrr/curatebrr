import { useFeatures } from "@/lib/groups"
import { TagPicker } from "@/components/request-tags"
import type { Connection } from "@/lib/connections"
import { withoutTags, type RequestPreview, type RequestSettings } from "@/lib/requests"

export function RequestDestination({
  source,
  arrs,
  route,
  settings,
  disabled,
  onChange,
}: {
  source: Connection
  arrs: Connection[]
  route?: RequestPreview
  settings: RequestSettings
  disabled: boolean
  onChange: (next: RequestSettings) => void
}) {
  const features = useFeatures()
  const choices = route?.choices ?? []
  const target = route && (!route.problem || settings.tagConnectionId === route.connectionId) ? route.connectionId : ""
  const included = route?.tags?.filter(
    tag => !settings.tags?.some(item => item.id === tag.id && item.label === tag.label)
  )
  const name = source.kind === "lidarr" ? "Lidarr" : source.kind === "sonarr" ? "Sonarr" : "Radarr"
  return (
    <>
      {features.rules && (choices.length > 0 || settings.choice) && (
        <label className="field">
          Request choice
          <select
            disabled={disabled}
            value={settings.choice ?? ""}
            onChange={event => onChange({ choice: event.target.value || undefined })}
          >
            <option value="">Automatic</option>
            {settings.choice && !choices.includes(settings.choice) && (
              <option disabled value={settings.choice}>
                {settings.choice} (unavailable)
              </option>
            )}
            {choices.map(choice => (
              <option key={choice} value={choice}>
                {choice}
              </option>
            ))}
          </select>
        </label>
      )}
      {(arrs.length > 1 || route?.problem || settings.overrideConnectionId || settings.choice) && (
        <label className="field">
          {name} connection
          <select
            value={settings.overrideConnectionId ?? ""}
            disabled={disabled}
            onChange={event => onChange({ overrideConnectionId: event.target.value || undefined })}
          >
            <option value="">{settings.choice ? "Use request choice" : "Automatic"}</option>
            {arrs.map(item => (
              <option key={item.id} value={item.id}>
                {item.name}
              </option>
            ))}
          </select>
        </label>
      )}
      {features.tags && (target || settings.tags || !!included?.length) && (
        <TagPicker
          key={settings.tagConnectionId ?? target}
          connectionId={target}
          generation={settings.tagGeneration}
          selected={settings.tags}
          included={included}
          disabled={disabled}
          onAdd={(tag, tagGeneration) =>
            onChange({
              ...settings,
              tags: [...(settings.tags ?? []), tag],
              tagConnectionId: target,
              tagGeneration,
            })
          }
          onRemove={tags => onChange(tags.length && settings.tags ? { ...settings, tags } : withoutTags(settings))}
        />
      )}
    </>
  )
}

export function ConfirmDestination({
  name,
  tags,
  onConfirm,
}: {
  name: string
  tags: RequestPreview["tags"]
  onConfirm: () => void
}) {
  const features = useFeatures()
  return (
    <div className="notice" role="status">
      <div>
        <p>Destination changed. Review the settings for {name}.</p>
        {features.tags && !!tags?.length && <p>Request tags · {tags.map(tag => tag.label).join(", ")}</p>}
      </div>
      <button type="button" className="btn" onClick={onConfirm}>
        Confirm destination
      </button>
    </div>
  )
}
