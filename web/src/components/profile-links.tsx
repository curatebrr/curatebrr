import { useQuery, useQueryClient } from "@tanstack/react-query"
import { UserRound } from "lucide-react"
import { useState } from "react"
import emby from "@/assets/emby.svg"
import jellyfin from "@/assets/jellyfin.svg"
import { ProfileProof } from "@/components/profile-proof"
import { Modal, QueryStatus } from "@/components/ui-common"
import { kindNames, profileKinds, type ProfileKind } from "@/lib/accounts"
import { appPath } from "@/lib/app-path"
import { reserveApproval } from "@/lib/approval-window"
import { myProfiles, publicProviders, unlinkProfile, type ProfileLink } from "@/lib/profiles"
import { useAction } from "@/lib/ui-hooks"
import "./profile-links.css"

const marks = { emby, jellyfin, silo: appPath("/silo.png") }
const proofTitles = { emby: "Verify Emby", jellyfin: "Quick Connect", silo: "Approve in Silo" }

export function ProfileSignIn({ disabled, onDone }: { disabled: boolean; onDone: () => void }) {
  const providers = useQuery(publicProviders)
  const [kind, setKind] = useState<ProfileKind>()
  const [approval, setApproval] = useState<Window | null>(null)
  const close = () => setKind(undefined)
  const choices = (k: ProfileKind) => (providers.isSuccess ? providers.data.filter(p => p.kind === k) : [])
  if (providers.isError && !kind)
    return (
      <p className="small muted" role="status">
        Additional sign-in options are unavailable.
      </p>
    )
  return (
    <>
      {profileKinds
        .filter(k => providers.data?.some(p => p.kind === k))
        .map(k => (
          <button
            type="button"
            key={k}
            className="btn"
            disabled={disabled}
            onClick={() => {
              setApproval(reserveApproval(k, choices(k)))
              setKind(k)
            }}
          >
            <img src={marks[k]} alt="" width="20" height="20" />
            Sign in with {kindNames[k]}
          </button>
        ))}
      {kind && (
        <Modal title={proofTitles[kind]} onClose={close}>
          <ProfileProof
            kind={kind}
            purpose="sign-in"
            choices={choices(kind)}
            approval={approval}
            onCancel={close}
            onDone={onDone}
          />
        </Modal>
      )}
    </>
  )
}

/** Browser sessions see only their own profiles. A disabled installation can still be unlinked. */
export function ProfileLinks({ username, panel = false }: { username: string; panel?: boolean }) {
  const client = useQueryClient()
  const links = useQuery(myProfiles(username))
  const providers = useQuery(publicProviders)
  const [selection, select] = useState<ProfileKind | ProfileLink>()
  const [approval, setApproval] = useState<Window | null>(null)
  const action = useAction()
  const close = () => select(undefined)
  const choices =
    links.isSuccess && providers.isSuccess
      ? providers.data.filter(p => !links.data.some(l => l.providers.includes(p.id)))
      : []
  const kinds = profileKinds.filter(k => choices.some(p => p.kind === k))
  const siloNote = !panel && (kinds.includes("silo") || links.data?.some(l => l.kind === "silo"))

  const title = !selection
    ? ""
    : typeof selection === "string"
      ? `Link ${kindNames[selection]}`
      : `Unlink ${kindNames[selection.kind]}?`
  const detail =
    typeof selection === "string" ? (
      <ProfileProof
        kind={selection}
        purpose="link"
        choices={choices.filter(p => p.kind === selection)}
        approval={approval}
        onCancel={close}
        onDone={() => {
          close()
          void client.invalidateQueries({ queryKey: ["ui"] })
        }}
      />
    ) : (
      selection && (
        <div className="profile-proof">
          <p>
            {selection.label} · {selection.name}
          </p>
          <p>You won’t be able to sign in with this profile. Your curatebrr password will still work.</p>
          <button
            className="btn danger"
            type="button"
            disabled={action.pending}
            onClick={() =>
              void action.run(() => unlinkProfile(selection.id), `${kindNames[selection.kind]} unlinked.`, close)
            }
          >
            Unlink {kindNames[selection.kind]}
          </button>
          <button className="btn" type="button" disabled={action.pending} onClick={close}>
            Cancel
          </button>
          {action.feedback}
        </div>
      )
    )

  if (panel && selection)
    return (
      <>
        <h2>{title}</h2>
        {detail}
      </>
    )
  return (
    <>
      <section className={panel ? "profile-panel" : "card linked-accounts"} aria-labelledby="profile-heading">
        <div className="cardhead">
          <div>
            <h2 id="profile-heading" className="app-label">
              <UserRound className="icon" /> Linked profiles
            </h2>
            <p className="subtitle">
              Link your own profiles to sign in as {username}. To change a profile, unlink it first.
            </p>
            {siloNote && (
              <p className="subtitle">
                Silo sign-in is separate from your Silo account under Linked accounts, which counts your plays.
              </p>
            )}
          </div>
        </div>
        <QueryStatus pending={links.isPending} error={links.error} retry={links.refetch} />
        {links.isSuccess &&
          links.data.map(link => (
            <div className="linkrow" key={link.id}>
              <div className="linkkind">{kindNames[link.kind]}</div>
              <div className="linkdetails">
                <span className="linkname">{link.name}</span>
                <span className="muted">{link.label}</span>
                {providers.isSuccess && !providers.data.some(p => link.providers.includes(p.id)) && (
                  <span className="muted">Sign-in unavailable</span>
                )}
              </div>
              <div className="actions linkactions">
                <button
                  type="button"
                  className="btn danger"
                  aria-label={`Unlink ${kindNames[link.kind]} · ${link.label} · ${link.name}`}
                  disabled={action.pending}
                  onClick={() => select(link)}
                >
                  Unlink {kindNames[link.kind]}
                </button>
              </div>
            </div>
          ))}
        <QueryStatus pending={providers.isPending} error={providers.error} retry={providers.refetch} />
        {links.isSuccess &&
          providers.isSuccess &&
          kinds.map(kind => (
            <div className="linkrow" key={kind}>
              <div className="linkkind">{kindNames[kind]}</div>
              <div className="linkdetails">
                <span className="muted">
                  {choices
                    .filter(p => p.kind === kind)
                    .map(p => p.label)
                    .join(", ")}
                </span>
              </div>
              <div className="actions linkactions">
                <button
                  type="button"
                  className="btn primary"
                  disabled={action.pending}
                  onClick={() => {
                    setApproval(
                      reserveApproval(
                        kind,
                        choices.filter(p => p.kind === kind)
                      )
                    )
                    select(kind)
                  }}
                >
                  Link {kindNames[kind]}
                </button>
              </div>
            </div>
          ))}
        {links.isSuccess && providers.isSuccess && !links.data.length && !kinds.length && (
          <p className="cardbody small muted">No profiles are available to link.</p>
        )}
        {!selection && <div className="linkfeedback">{action.feedback}</div>}
      </section>
      {selection && (
        <Modal title={title} onClose={close} busy={action.pending}>
          {detail}
        </Modal>
      )}
    </>
  )
}
