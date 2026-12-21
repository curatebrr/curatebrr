import { useQuery } from "@tanstack/react-query"
import { RefreshCw, X } from "lucide-react"
import { useState } from "react"
import { QueryStatus } from "@/components/ui-common"
import { requestTags, type RequestTag } from "@/lib/requests"
import "./request-tags.css"

export function TagPicker({
  connectionId,
  generation,
  selected = [],
  included = [],
  disabled,
  onAdd,
  onRemove,
}: {
  connectionId: string
  generation?: number
  selected?: RequestTag[]
  included?: RequestTag[]
  disabled?: boolean
  onAdd: (tag: RequestTag, generation: number) => void
  onRemove: (remaining: RequestTag[]) => void
}) {
  const [open, setOpen] = useState(false)
  const query = useQuery({ ...requestTags(connectionId), enabled: open && !!connectionId })
  const data = open && query.isSuccess && !query.isFetching ? query.data : undefined
  const replaced = data && generation !== undefined && data.arrGeneration !== generation
  const available = data?.tags.filter(
    tag => !selected.some(item => item.id === tag.id) && !included.some(item => item.id === tag.id)
  )
  return (
    <fieldset className="request-tags" disabled={disabled}>
      <legend className="small">Request tags</legend>
      {included.length > 0 && (
        <p className="small" aria-live="polite">
          Rule tags · {included.map(tag => tag.label).join(", ")}
        </p>
      )}
      <div className="actions">
        {selected.map(tag => {
          const missing = data && (replaced || !data.tags.some(item => item.id === tag.id && item.label === tag.label))
          return (
            <button
              key={tag.id}
              type="button"
              className={missing ? "btn danger" : "btn"}
              aria-label={`Remove tag ${tag.label}`}
              onClick={() => onRemove(selected.filter(item => item.id !== tag.id))}
            >
              <span>
                {tag.label}
                {missing && " (unavailable)"}
              </span>
              <X className="icon" />
            </button>
          )
        })}
        {connectionId && !open && (
          <button type="button" className="btn" onClick={() => setOpen(true)}>
            Choose tags
          </button>
        )}
      </div>
      {connectionId && open && (
        <>
          <QueryStatus pending={query.isFetching} error={query.error} retry={query.refetch} />
          {replaced && (
            <p className="small status-error" role="alert">
              The connection changed. Choose the destination again.
            </p>
          )}
          {data && available && (
            <div className="tag-options">
              <select
                aria-label="Add tag"
                disabled={replaced || !available.length}
                value=""
                onChange={event => {
                  const tag = available.find(item => item.id === Number(event.target.value))
                  if (tag) onAdd(tag, data.arrGeneration)
                }}
              >
                <option value="">
                  {available.length ? "Add tag" : data.tags.length ? "All tags selected" : "No tags available"}
                </option>
                {available.map(tag => (
                  <option key={tag.id} value={tag.id}>
                    {tag.label}
                  </option>
                ))}
              </select>
              <button type="button" className="btn" aria-label="Reload tags" onClick={() => void query.refetch()}>
                <RefreshCw className="icon" />
              </button>
            </div>
          )}
        </>
      )}
    </fieldset>
  )
}
