import { useFeatures } from "@/lib/groups"
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query"
import { ArrowDown, ArrowUp } from "lucide-react"
import { useRef, useState } from "react"
import { TagPicker } from "@/components/request-tags"
import { Settings } from "@/components/request-defaults"
import { Heading, QueryStatus } from "@/components/ui-common"
import { connectionOptions, type Connection } from "@/lib/connections"
import { requestRules, saveRules, unavailableSettings, type RequestRule } from "@/lib/request-rules"
import { requestOptions } from "@/lib/requests"
import { APIRequestError } from "@/lib/ui-api"
import { useSessionGuard } from "@/lib/ui-hooks"
import "./request-rules.css"

const emptyTarget = {
  connectionId: "",
  qualityProfileId: 0,
  rootFolderPath: "",
  arrGeneration: undefined,
  tags: undefined,
}
type Row = { key: string; rule: RequestRule }

export function RequestRules({ onBack }: { onBack: () => void }) {
  const features = useFeatures()
  const client = useQueryClient()
  const rules = useQuery(requestRules)
  const registry = useQuery(connectionOptions)
  const nextKey = useRef(0)
  const [draft, setDraft] = useState<{ rows: Row[]; revision: string }>()
  const rows = draft?.rows ?? rules.data?.rules.map((rule, index) => ({ key: `saved-${index}`, rule })) ?? []
  const changed = new Set(rules.data?.rules.filter(rule => rule.destinationChanged).map(rule => rule.connectionId))
  const save = useMutation({
    mutationFn: saveRules,
    onMutate: () => client.cancelQueries({ queryKey: requestRules.queryKey }),
    onError: async error => {
      if (error instanceof APIRequestError && (error.status === 409 || error.status === 400 || error.status === 412)) {
        if (error.status === 409) void client.invalidateQueries({ queryKey: ["requests", "tags"] })
        await Promise.all([rules.refetch(), registry.refetch()])
      }
    },
    onSuccess: async () => {
      await rules.refetch()
      setDraft(undefined)
    },
  })
  useSessionGuard(save.error)
  function edit(next: Row[] | undefined) {
    save.reset()
    if (rules.data) setDraft(next && { rows: next, revision: draft?.revision ?? rules.data.revision })
  }
  function move(index: number, to: number) {
    const next = [...rows]
    next.splice(to, 0, ...next.splice(index, 1))
    edit(next)
  }
  function add() {
    const rule: RequestRule = {
      ...emptyTarget,
      name: "",
      kind: features.movie ? "movie" : features.tv ? "tv" : "music",
      originalLanguage: "",
    }
    edit([...rows, { key: `new-${nextKey.current++}`, rule }])
  }
  function reload() {
    save.reset()
    void rules.refetch()
    void registry.refetch()
    void client.invalidateQueries({ queryKey: ["requests", "options"] })
  }
  return (
    <section className="catalog-workspace request-rules">
      <Heading
        title="Request rules"
        description="Leave the choice blank for automatic routing. Give rules the same choice label to group them. The first matching rule in that group wins."
      >
        <button type="button" className="btn" disabled={save.isPending} onClick={onBack}>
          {draft ? "Discard and go back" : "Back to requests"}
        </button>
      </Heading>
      <QueryStatus
        pending={rules.isPending || registry.isPending}
        error={rules.error || registry.error}
        retry={reload}
      />
      {rules.data && registry.data && (
        <form
          onSubmit={event => {
            event.preventDefault()
            if (draft && !save.isPending)
              save.mutate({ rules: draft.rows.map(row => row.rule), revision: draft.revision })
          }}
        >
          <fieldset className="connection-fields" disabled={save.isPending}>
            {rows.length === 0 && (
              <p className="muted small">No rules. Requests use the selected connection and its defaults.</p>
            )}
            {rows.map(({ key, rule }, index) => (
              <section className="rule-row" key={key} aria-label={`Rule ${index + 1}`}>
                <div className="section-heading">
                  <h2>Rule {index + 1}</h2>
                  <div className="actions">
                    <button
                      type="button"
                      className="btn"
                      aria-label="Move up"
                      disabled={index === 0}
                      onClick={() => move(index, index - 1)}
                    >
                      <ArrowUp className="icon" />
                    </button>
                    <button
                      type="button"
                      className="btn"
                      aria-label="Move down"
                      disabled={index === rows.length - 1}
                      onClick={() => move(index, index + 1)}
                    >
                      <ArrowDown className="icon" />
                    </button>
                    <button
                      type="button"
                      className="btn danger"
                      onClick={() => edit(rows.filter(row => row.key !== key))}
                    >
                      Remove
                    </button>
                  </div>
                </div>
                <RuleFields
                  rule={rule}
                  changed={rule.arrGeneration !== undefined && changed.has(rule.connectionId)}
                  connections={registry.data.filter(item => features.allows("requests", item.id))}
                  change={fields =>
                    edit(rows.map(row => (row.key === key ? { key, rule: { ...rule, ...fields } } : row)))
                  }
                />
              </section>
            ))}
            <div className="actions">
              <button type="button" className="btn" onClick={add}>
                Add rule
              </button>
              {draft ? (
                <button type="button" className="btn" onClick={() => edit(undefined)}>
                  Discard changes
                </button>
              ) : (
                <button
                  type="button"
                  className="btn"
                  disabled={rules.isFetching || registry.isFetching}
                  onClick={reload}
                >
                  Reload rules
                </button>
              )}
              <button type="submit" className="btn primary" disabled={!draft}>
                {save.isPending ? "Saving..." : "Save rules"}
              </button>
            </div>
            {save.isError && (
              <p className="notice status-error" role="alert">
                {save.error instanceof APIRequestError
                  ? save.error.message
                  : "Could not save request rules. Try again."}
              </p>
            )}
            {save.isSuccess && (
              <p className="small muted" role="status">
                Request rules saved.
              </p>
            )}
          </fieldset>
        </form>
      )}
    </section>
  )
}

function RuleFields({
  rule,
  changed,
  connections,
  change,
}: {
  rule: RequestRule
  changed: boolean
  connections: Connection[]
  change: (fields: Partial<RequestRule>) => void
}) {
  const features = useFeatures()
  const tv = rule.kind === "tv"
  const music = rule.kind === "music"
  const arr = music ? "Lidarr" : tv ? "Sonarr" : "Radarr"
  const choices = connections.filter(item => item.kind === arr.toLowerCase())
  const selected = choices.find(item => item.id === rule.connectionId)
  const connectionId = changed ? "" : selected?.id || ""
  const options = useQuery(requestOptions(connectionId))
  const missing = options.data ? unavailableSettings(rule, options.data) : []
  return (
    <>
      <div className="rule-conditions">
        <label className="field">
          Rule name
          <input required value={rule.name} onChange={event => change({ name: event.target.value })} />
        </label>
        <label className="field">
          Media type
          <select
            value={rule.kind}
            onChange={event =>
              change({
                ...emptyTarget,
                kind: event.target.value as RequestRule["kind"],
                anime: undefined,
                originalLanguage: event.target.value === "music" ? "" : rule.originalLanguage,
              })
            }
          >
            {features.movie && <option value="movie">Movie</option>}
            {features.tv && <option value="tv">TV series</option>}
            {features.artist && <option value="music">Music</option>}
            {!(music ? features.artist : tv ? features.tv : features.movie) && (
              <option value={rule.kind} disabled>
                {arr} unavailable
              </option>
            )}
          </select>
        </label>
        <label className="field">
          Choice label
          <input
            value={rule.choice ?? ""}
            placeholder="Automatic"
            onChange={event => change({ choice: event.target.value || undefined })}
          />
        </label>
        {!music && (features.tmdb || rule.originalLanguage) && (
          <label className="field">
            Original language
            <input
              value={rule.originalLanguage}
              placeholder="Any, or a code like ja"
              pattern="[a-zA-Z]{2}"
              title="Use a two-letter language code, such as ja for Japanese."
              onChange={event => change({ originalLanguage: event.target.value })}
            />
          </label>
        )}
        {tv && (
          <label className="field">
            Anime
            <select
              value={rule.anime === undefined ? "" : String(rule.anime)}
              onChange={event =>
                change({ anime: event.target.value === "" ? undefined : event.target.value === "true" })
              }
            >
              <option value="">Any series</option>
              <option value="true">Anime only</option>
              <option value="false">Exclude anime</option>
            </select>
          </label>
        )}
      </div>
      <div className="rule-destination">
        <label className="field">
          {arr} connection
          <select
            required
            value={connectionId}
            onChange={event => change({ ...emptyTarget, connectionId: event.target.value })}
          >
            <option value="">Choose {arr}</option>
            {choices.map(item => (
              <option key={item.id} value={item.id}>
                {item.name}
              </option>
            ))}
          </select>
        </label>
        {options.data && (
          <Settings
            defaults
            emptyLabel="Use connection default"
            options={options.data}
            profile={rule.qualityProfileId ? String(rule.qualityProfileId) : ""}
            root={rule.rootFolderPath}
            setProfile={value => change({ qualityProfileId: Number(value) })}
            setRoot={rootFolderPath => change({ rootFolderPath })}
          />
        )}
      </div>
      {features.tags && connectionId && (
        <TagPicker
          key={connectionId}
          connectionId={connectionId}
          generation={rule.arrGeneration}
          selected={rule.tags}
          onAdd={(tag, arrGeneration) => change({ tags: [...(rule.tags ?? []), tag], arrGeneration })}
          onRemove={tags => change({ tags: tags.length ? tags : undefined })}
        />
      )}
      {rule.connectionId && !connectionId ? (
        <p className="notice status-error" role="alert">
          {selected
            ? `${selected.name} has changed.`
            : `The saved ${arr} connection ${rule.connectionId} is unavailable.`}{" "}
          Choose a destination again or remove this rule.
        </p>
      ) : (
        !choices.length && <p className="small muted">Add a {arr} connection in Connections to use this rule.</p>
      )}
      {connectionId && <QueryStatus pending={options.isPending} error={options.error} retry={options.refetch} />}
      {missing.length > 0 && (
        <p className="notice status-error" role="alert">
          Unavailable {missing.join(", ")}. Choose a replacement or update the connection defaults.
        </p>
      )}
    </>
  )
}
