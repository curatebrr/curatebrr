import { useMutation, useQueryClient } from "@tanstack/react-query"
import { useId, useState } from "react"
import { Modal } from "@/components/ui-common"
import { kindLabels, type Connection } from "@/lib/connections"
import { profileProviderOptions, saveProfileProvider, type ProfileProvider } from "@/lib/profile-providers"
import { APIRequestError } from "@/lib/ui-api"
import { useSessionGuard } from "@/lib/ui-hooks"
import "./profile-links.css"

export function ProfileProviderEditor({
  connection,
  provider,
  onClose,
}: {
  connection: Connection
  provider?: ProfileProvider
  onClose: () => void
}) {
  const client = useQueryClient()
  const form = useId()
  const [label, setLabel] = useState(provider?.label ?? "")
  const [allowHTTP, setAllowHTTP] = useState(provider?.allowHTTP ?? false)
  const save = useMutation({
    mutationFn: (settings: Pick<ProfileProvider, "label" | "allowHTTP"> | null) =>
      saveProfileProvider(connection.id, settings),
    onSuccess: async () => {
      await Promise.all([
        client.invalidateQueries({ queryKey: profileProviderOptions.queryKey }),
        client.invalidateQueries({ queryKey: ["ui", "profile-providers"] }),
      ])
      onClose()
    },
  })
  useSessionGuard(save.error)
  const trimmedLabel = label.trim()
  const changed = trimmedLabel !== provider?.label || allowHTTP !== provider?.allowHTTP
  // Keep the original spelling. The server handles Unicode normalization and uniqueness.
  const valid =
    /^[\p{L}\p{Nd}]/u.test(trimmedLabel) &&
    !/[^\p{L}\p{M}\p{Nd} _'’-]|\p{Default_Ignorable_Code_Point}/u.test(label) &&
    !trimmedLabel.includes("  ")
  const canSave = changed && valid && !save.isPending
  return (
    <Modal
      title={`Sign-in for ${connection.name}`}
      busy={save.isPending}
      onClose={onClose}
      footer={
        <>
          {provider && (
            <button type="button" className="btn danger" disabled={save.isPending} onClick={() => save.mutate(null)}>
              Disable
            </button>
          )}
          <button type="button" className="btn" disabled={save.isPending} onClick={onClose}>
            Cancel
          </button>
          <button type="submit" form={form} className="btn primary" disabled={!canSave}>
            {provider ? "Save" : "Enable sign-in"}
          </button>
        </>
      }
    >
      <form
        id={form}
        onSubmit={event => {
          event.preventDefault()
          if (canSave) save.mutate({ label: trimmedLabel, allowHTTP })
        }}
      >
        <p className="small muted">
          Owners and enabled requesters must first link their {kindLabels[connection.kind]} profile from Account.
          Signing in never creates an account.
        </p>
        <label className="field">
          <span id={`${form}-label`}>Public sign-in label</span>
          <textarea
            className="profile-label"
            rows={1}
            required
            autoComplete="off"
            onKeyDown={event => {
              if (event.key === "Enter" && !event.nativeEvent.isComposing) {
                event.preventDefault()
                event.currentTarget.form?.requestSubmit()
              }
            }}
            aria-invalid={label.length > 0 && !valid}
            value={label}
            onChange={event => setLabel(event.target.value)}
            disabled={save.isPending}
            aria-labelledby={`${form}-label`}
            aria-describedby={`${form}-hint`}
          />
          <span className="hint" id={`${form}-hint`}>
            Everyone can see this label. Choose a name unique to {kindLabels[connection.kind]}. Start with a letter or
            digit. You can also use single spaces, hyphens, underscores and apostrophes.
            {label && !valid && (
              <span className="status-error" role="status">
                {" "}
                Check the first character and remove extra spaces, hidden characters or other punctuation.
              </span>
            )}
          </span>
        </label>
        <label className="library">
          <input
            type="checkbox"
            className="shrink-0"
            checked={allowHTTP}
            disabled={save.isPending}
            onChange={event => setAllowHTTP(event.target.checked)}
            aria-labelledby={`${form}-http`}
            aria-describedby={`${form}-risk`}
          />
          <span>
            <span id={`${form}-http`}>Allow unencrypted HTTP</span>
            <small id={`${form}-risk`}>
              {connection.kind === "silo"
                ? "Allow the browser, Silo's public address or its Jellyfin-compatible address to use HTTP."
                : `Allow the browser or ${kindLabels[connection.kind]} connection to use HTTP.`}{" "}
              Others on the network could read passwords or take over sessions. Keep{" "}
              {connection.kind === "silo" ? "all three" : "both connections"} on HTTPS when possible.
            </small>
          </span>
        </label>
        <p className="small muted">After editing this connection, you may need to enable sign-in again.</p>
        {save.error && (
          <p role="alert" className="notice status-error">
            {save.error instanceof APIRequestError ? save.error.message : "Could not save sign-in settings."}
          </p>
        )}
      </form>
    </Modal>
  )
}
