import { GroupCheck, ManageGroups, SetupHints } from "@/components/groups"
import { refreshGroups, useGroups, useFeatures, type Settings, type Uses } from "@/lib/groups"
import { useNavigate, useSearch } from "@tanstack/react-router"
import { defaultMinimumAvailability, requestOptions, saveRequestDefaults, type RequestDefaults } from "@/lib/requests"
import { RequestDefaultsFields } from "@/components/request-defaults"
import { ProfileProviderEditor } from "@/components/profile-providers"
import { profileProviderOptions, type ProfileProvider } from "@/lib/profile-providers"
import { TautulliImport } from "@/components/tautulli-import"
import { AppLogo } from "@/components/app-logo"
import { useAction, useSessionGuard } from "@/lib/ui-hooks"
import { type InvalidateQueryFilters, useQuery, useQueryClient } from "@tanstack/react-query"
import { KeyRound, Link as LinkIcon, Plus } from "lucide-react"
import { useCallback, useEffect, useId, useRef, useState, type FormEvent, type ReactNode } from "react"
import { z } from "zod"
import { Badge, Heading, Modal, QueryStatus } from "@/components/ui-common"
import {
  availableKind,
  groupKeys,
  groupNames,
  newUses,
  supportedGroups,
  connectionKinds,
  connectionRegistry,
  kindLabels,
  librarySchema,
  plexPINSchema,
  profileSchema,
  loginCheckSchema,
  type Account,
  type Connection,
  type ConnectionInput,
  type Library,
  type PlexPIN,
  type Profile,
} from "@/lib/connections"
import { APIRequestError, apiRequest, jsonRequest } from "@/lib/ui-api"

function isFileServer(kind: Connection["kind"]) {
  return kind === "jellyfin" || kind === "emby"
}

type Server = Pick<Connection, "kind" | "url">

function activeLogin(headers: Headers | undefined, { kind, url }: Server) {
  if (!headers?.get("Curatebrr-Sign-Out")) return null
  const name = kindLabels[kind]
  const device = headers.get("Curatebrr-Sign-Out-Device")
  return device
    ? `${name} did not confirm that curatebrr signed out, so a login may still work. In the ${name} dashboard at ${url}, open Devices and remove “${device}”. Only a server administrator can do this.`
    : `The previous ${name} login or key still works. Remove it in ${name} if you no longer need it.`
}

function ActiveLogins({ warnings, dismiss }: { warnings: string[]; dismiss: () => void }) {
  return (
    <div className="notice" role="alert">
      <div className="wrap-anywhere" style={{ display: "grid", gap: 8 }}>
        {warnings.map(warning => (
          <p key={warning}>{warning}</p>
        ))}
      </div>
      <button type="button" className="btn" onClick={dismiss}>
        Dismiss
      </button>
    </div>
  )
}

function wholeServerLogin(kind: Connection["kind"]) {
  return kind === "emby"
    ? "a server administrator or a profile allowed to remote control other users"
    : "a server administrator"
}

function LoginAccess({ account }: { account: Account }) {
  return (
    <span className="wrap-anywhere">
      Signed in as {account.name}
      {account.administrator && ", a server administrator. This login can manage the whole server"}.
    </span>
  )
}

function PlaybackScope({ kind, account, step }: { kind: Connection["kind"]; account?: Account; step: string }) {
  if (account?.everyProfile) return <span>Playback covers every profile, only in selected libraries.</span>
  return (
    <span className="wrap-anywhere">
      Playback covers only {account?.name ?? "the connected profile"}. To cover every profile, {step} and sign in as{" "}
      {wholeServerLogin(kind)}.
    </span>
  )
}

function signsIn(kind: Connection["kind"]) {
  return kind === "silo" || isFileServer(kind)
}
function isMedia(kind: Connection["kind"]) {
  return kind === "silo" || kind === "plex" || isFileServer(kind)
}
function sameOrigin(left: string, right: string) {
  try {
    return new URL(left).origin === new URL(right).origin
  } catch {
    return false
  }
}
function ConnectionUses({
  kind,
  settings,
  uses,
  change,
}: {
  kind: Connection["kind"]
  settings: Settings
  uses: Uses
  change: (value: Uses) => void
}) {
  function check(key: keyof Uses, label: string, off = false) {
    return (
      <GroupCheck
        key={key}
        label={label}
        checked={uses[key]}
        change={value => change({ ...uses, [key]: value })}
        hint={off ? "Group off" : undefined}
      />
    )
  }
  return (
    <fieldset className="connection-uses">
      <legend>Used for</legend>
      <div>
        {supportedGroups(kind).map(key => check(key, groupNames[key], !settings.groups[key].enabled))}
        {(kind === "plex" || kind === "silo") && check("recentlyAdded", "Recently added")}
        {check("paused", "Pause")}
      </div>
      {uses.paused && (
        <p className="small muted">
          Pause keeps these choices. You can still test the connection.
          {signsIn(kind) && " Profile sign-in stays available."}
        </p>
      )}
    </fieldset>
  )
}

// A successful connection write changes the settings version. Connections
// refreshes its list once per version, whether the save or its event arrives first.
const afterConnectionWrite: InvalidateQueryFilters = {
  queryKey: ["ui"],
  predicate: query => query.queryKey[1] !== "connections",
}

function ConnectionEditor({
  connection,
  onClose,
  afterWrite,
  rowVersion,
  profileSignIn,
  warnings,
  warn,
}: {
  connection: Connection | null
  profileSignIn: boolean
  warnings: ReactNode
  warn: (message: string | null) => void
  onClose: () => void
  afterWrite: () => Promise<void>
  rowVersion?: string
}) {
  const client = useQueryClient()
  const formId = useId()
  const current = useGroups()
  const features = useFeatures()
  const [snapshot] = useState(() => ({ ...current, version: rowVersion ?? current.version }))
  const [kind, setKind] = useState<Connection["kind"]>(connection?.kind ?? "silo")
  function initialUses(value: Connection["kind"]) {
    if (connection?.kind === value) return snapshot.settings.connections[connection.id]
    return newUses(value, snapshot.settings)
  }
  const [uses, setUses] = useState(() => initialUses(kind))
  const [name, setName] = useState(connection?.name ?? "")
  const [url, setURL] = useState(connection?.url ?? "")
  const [profiles, setProfiles] = useState<Profile[] | null>(null)
  const [profileId, setProfileId] = useState(connection?.profileId ?? "")
  const [mapping, setMapping] = useState(connection?.pathMapping ?? { from: "", to: "" })
  const [credential, setCredential] = useState("")
  const [username, setUsername] = useState("")
  const [password, setPassword] = useState("")
  const [account, setAccount] = useState(connection?.account)
  const [webhookUsername, setWebhookUsername] = useState("")
  const [webhookPassword, setWebhookPassword] = useState("")
  const [clearWebhook, setClearWebhook] = useState(false)
  const [pin, setPin] = useState<PlexPIN | null>(null)
  const [authURL, setAuthURL] = useState("")
  const [libraries, setLibraries] = useState<Library[] | null>(null)
  const [selected, setSelected] = useState(connection?.selectedLibraries ?? [])
  const [pending, setPending] = useState(false)
  const [error, setError] = useState<unknown>(null)
  const [notice, setNotice] = useState("")
  const busy = useRef(false)
  useSessionGuard(error)
  const media = isMedia(kind)
  const fileServer = isFileServer(kind)
  const newLogin = username !== "" || password !== ""
  const credentialLabel = kind === "silo" ? "Silo API key" : "API key"
  const canKeepCredential =
    connection?.kind === kind && (fileServer ? connection.url === url : sameOrigin(connection.url, url))
  const arr = kind === "radarr" || kind === "sonarr" || kind === "lidarr"
  const settings = snapshot.settings
  const requests = settings.groups.requests.enabled && !!uses?.requests && !uses.paused
  const refreshes = settings.groups.refreshes.enabled && !!uses?.refreshes && !uses.paused
  const playback = settings.groups.playback.enabled && !!uses?.playback && !uses.paused
  const mappingEnabled = groupKeys.some(
    key => uses?.[key] && settings.groups[key].enabled && settings.groups[key].options.mapping
  )
  const webhookEnabled = arr && (refreshes || (requests && kind !== "lidarr"))
  const defaultsEditable =
    !!connection &&
    arr &&
    requests &&
    kind === connection.kind &&
    url === connection.url &&
    features.allows("requests", connection.id)
  const options = useQuery({ ...requestOptions(connection?.id || ""), enabled: defaultsEditable })
  const [defaultsDraft, setDefaultsDraft] = useState<{ saved: RequestDefaults; value: RequestDefaults } | null>(null)
  const [defaultsError, setDefaultsError] = useState("")
  const defaults = defaultsDraft?.saved === options.data?.defaults ? defaultsDraft?.value : options.data?.defaults
  function defaultsInput(value: RequestDefaults): RequestDefaults {
    return {
      qualityProfileId: value.qualityProfileId,
      rootFolderPath: value.rootFolderPath,
      ...(kind === "radarr" ? { minimumAvailability: value.minimumAvailability || defaultMinimumAvailability } : {}),
      ...(kind === "sonarr" &&
      (options.data?.defaults.anime || value.anime?.qualityProfileId || value.anime?.rootFolderPath)
        ? { anime: value.anime || { qualityProfileId: 0, rootFolderPath: "" } }
        : {}),
    }
  }
  const savedProfile =
    connection?.kind === "silo" && profileId === connection.profileId && url === connection.url && credential === ""
  const profileChosen = profileId !== "" && (savedProfile || profiles?.some(profile => profile.id === profileId))
  function invalidateProfiles() {
    setProfiles(null)
    setProfileId("")
    setLibraries(null)
  }
  function input(): ConnectionInput {
    const webhook = !webhookEnabled
      ? {}
      : clearWebhook
        ? { webhookUsername: "", webhookPassword: "" }
        : {
            ...(webhookUsername ? { webhookUsername } : {}),
            ...(webhookPassword ? { webhookPassword } : {}),
          }
    return {
      kind,
      name,
      url: kind === "discord" ? "" : url,
      profileId: kind === "silo" ? profileId : "",
      pathMapping: media ? mapping : { from: "", to: "" },
      selectedLibraries: media ? selected : [],
      ...(credential ? { credential } : {}),
      ...(fileServer && newLogin ? { login: { username, password } } : {}),
      ...webhook,
      ...(kind === "plex" && pin ? { plexPin: pin } : {}),
    }
  }
  async function perform(action: () => Promise<void>) {
    if (busy.current) return
    busy.current = true
    setPending(true)
    setError(null)
    setNotice("")
    try {
      await action()
    } catch (cause) {
      setError(cause)
    } finally {
      busy.current = false
      setPending(false)
    }
  }
  async function loadProfiles() {
    setProfiles(null)
    const discovery = connection
      ? `/api/connections/${encodeURIComponent(connection.id)}/profiles`
      : "/api/connections/profiles"
    const response = await apiRequest(discovery, jsonRequest("POST", { ...input(), selectedLibraries: [] }))
    const available = z.array(profileSchema).parse(await response.json())
    setProfiles(available)
    setProfileId(current => (available.some(profile => profile.id === current) || savedProfile ? current : ""))
  }
  async function send(path: string, init: RequestInit) {
    try {
      return await apiRequest(path, init)
    } catch (cause) {
      if (cause instanceof APIRequestError) warn(activeLogin(cause.headers, { kind, url }))
      throw cause
    }
  }
  async function save() {
    const changedDefaults =
      defaultsEditable &&
      options.data &&
      defaults &&
      JSON.stringify(defaultsInput(defaults)) !== JSON.stringify(defaultsInput(options.data.defaults))
        ? defaults
        : null
    if (changedDefaults && (!changedDefaults.qualityProfileId || !changedDefaults.rootFolderPath)) {
      setDefaultsError("choose a quality profile and root folder")
      return
    }
    const response = await send(
      connection ? `/api/connections/${encodeURIComponent(connection.id)}` : "/api/connections",
      jsonRequest(connection ? "PUT" : "POST", {
        ...input(),
        uses,
        groupVersion: snapshot.version,
      })
    )
    if (response.status === 202) {
      setNotice("Waiting for Plex authorization. Authorize on Plex, then try again.")
      return
    }
    const replaced = connection && activeLogin(response.headers, connection)
    warn(replaced)
    try {
      await afterWrite()
    } catch {
      if (!replaced && !warnings) window.location.reload()
      else {
        warn("Connection saved. Reload this page to see the change.")
        onClose()
      }
      return
    }
    await client.invalidateQueries(afterConnectionWrite)
    if (connection && (kind !== connection.kind || url !== connection.url))
      client.removeQueries({ queryKey: ["requests", "options", connection.id] })
    if (connection && changedDefaults) {
      await saveRequestDefaults(connection.id, defaultsInput(changedDefaults))
      await client.invalidateQueries({ queryKey: ["requests", "options", connection.id] })
    }
    onClose()
  }
  function next(event: FormEvent<HTMLFormElement>) {
    event.preventDefault()
    void perform(async () => {
      if (!media) {
        await save()
        return
      }
      if (kind === "silo" && !profileChosen) {
        setNotice("Load profiles and choose a Silo profile.")
        return
      }
      if (kind === "plex" && !pin && (connection?.kind !== "plex" || !sameOrigin(connection.url, url))) {
        setNotice("Connect with Plex before selecting libraries.")
        return
      }
      const signIn = fileServer && newLogin
      const step = signIn ? "sign-in" : "libraries"
      const discovery = connection
        ? `/api/connections/${encodeURIComponent(connection.id)}/${step}`
        : `/api/connections/${step}`
      const response = await send(discovery, jsonRequest("POST", { ...input(), selectedLibraries: [] }))
      warn(activeLogin(response.headers, { kind, url }))
      if (response.status === 202) {
        setNotice("Waiting for Plex authorization. Authorize on Plex, then try again.")
        return
      }
      const body: unknown = await response.json()
      let available: Library[]
      if (signIn) {
        const checked = loginCheckSchema.parse(body)
        setAccount(checked.account)
        available = checked.libraries
      } else {
        setAccount(connection?.account)
        available = z.array(librarySchema).parse(body)
      }
      setSelected(selected.filter(id => available.some(library => library.id === id)))
      setLibraries(available)
    })
  }
  function changeKind(value: string) {
    const parsed = z.enum(connectionKinds).safeParse(value)
    if (!parsed.success) return
    setKind(parsed.data)
    setUses(initialUses(parsed.data))
    invalidateProfiles()
    setCredential("")
    setUsername("")
    setPassword("")
    setWebhookUsername("")
    setWebhookPassword("")
    setClearWebhook(false)
    setPin(null)
    setAuthURL("")
    setSelected([])
    setLibraries(null)
    setMapping({ from: "", to: "" })
    setNotice("")
    setError(null)
  }
  const hint = connection ? "Set, leave blank to keep" : "Write-only. Saved credentials are never revealed."
  return (
    <Modal
      title={libraries !== null ? "Select libraries" : connection ? `Edit ${connection.name}` : "Add connection"}
      busy={pending}
      onClose={onClose}
      footer={
        <>
          {libraries !== null && (
            <button type="button" className="btn" disabled={pending} onClick={() => setLibraries(null)}>
              Back
            </button>
          )}
          <button type="button" className="btn" disabled={pending} onClick={onClose}>
            Cancel
          </button>
          {libraries === null && (
            <button
              className="btn primary"
              type="submit"
              form={formId}
              disabled={pending || (kind === "silo" && !profileChosen)}
            >
              {pending ? "Working..." : media ? "Next: select libraries" : "Save connection"}
            </button>
          )}
          {libraries !== null && (
            <button type="button" className="btn primary" disabled={pending} onClick={() => void perform(save)}>
              {pending ? "Saving..." : "Save connection"}
            </button>
          )}
        </>
      }
    >
      {warnings}
      {error ? (
        <p className="notice status-error" role="alert">
          {error instanceof APIRequestError && error.status === 409 ? (
            <>
              Settings changed. Reload Connections before editing again.{" "}
              <button type="button" className="btn" onClick={() => window.location.reload()}>
                Reload
              </button>
            </>
          ) : error instanceof APIRequestError ? (
            error.message
          ) : (
            "Connection request failed. Check the details and try again."
          )}
        </p>
      ) : null}
      {notice && (
        <p className="notice neutral" role="status">
          {notice}
        </p>
      )}
      {libraries !== null ? (
        <>
          <p className="small muted">
            Step 2 of 2 · {kindLabels[kind]}
            <br />
            Choose which libraries curatebrr can use. You can change these selections later.
          </p>
          {fileServer && (
            <div className="notice neutral" role="status" style={{ marginTop: 12 }}>
              <KeyRound className="icon" />
              <span>
                {account && <LoginAccess account={account} />}{" "}
                {playback && <PlaybackScope kind={kind} account={account} step="go back" />}
              </span>
            </div>
          )}
          {libraries.map(library => (
            <label className="library" key={library.id}>
              <input
                type="checkbox"
                checked={selected.includes(library.id)}
                disabled={pending}
                onChange={event =>
                  setSelected(
                    event.target.checked ? [...selected, library.id] : selected.filter(id => id !== library.id)
                  )
                }
              />
              <span>
                <strong className="small">{library.name || "Unnamed library"}</strong>
                {library.paths.map(path => (
                  <small className="mono" key={path}>
                    {path}
                  </small>
                ))}
              </span>
            </label>
          ))}
          {libraries.length === 0 && <p className="empty">This server returned no libraries.</p>}
          {refreshes && (
            <div className="notice neutral" style={{ marginTop: 18 }}>
              {fileServer
                ? "Only verified paths receive updates. The server may also check nearby files."
                : "Only selected libraries receive targeted refreshes."}
            </div>
          )}
        </>
      ) : (
        <form id={formId} onSubmit={next}>
          <fieldset disabled={pending} className="connection-fields">
            <div className="formgrid">
              <label className="field">
                Kind
                <select aria-label="Kind" value={kind} onChange={event => changeKind(event.target.value)}>
                  {connectionKinds
                    .filter(value => value === connection?.kind || availableKind(value, settings))
                    .map(value => (
                      <option key={value} value={value}>
                        {kindLabels[value]}
                      </option>
                    ))}
                </select>
              </label>
              <label className="field">
                Name
                <input value={name} onChange={event => setName(event.target.value)} required />
              </label>
            </div>
            {uses && <ConnectionUses settings={settings} uses={uses} kind={kind} change={setUses} />}
            {kind === "discord" ? (
              <label className="field">
                Discord webhook URL
                <input
                  aria-label="Discord webhook URL"
                  type="password"
                  value={credential}
                  onChange={event => setCredential(event.target.value)}
                  autoComplete="off"
                  required={connection?.kind !== "discord"}
                />
                <span className="hint">{hint}</span>
              </label>
            ) : (
              <label className="field">
                URL
                <input
                  aria-label="URL"
                  type="url"
                  value={url}
                  onChange={event => {
                    if (fileServer) setPassword("")
                    setURL(event.target.value)
                    invalidateProfiles()
                  }}
                  required
                />
                <span className="hint">
                  {fileServer
                    ? "Use the address curatebrr can reach, with any base path. HTTP sends your password and login unencrypted. Use HTTPS or a protected network."
                    : "Saved URLs hide credentials, query strings and fragments. Resupply the complete URL to retain those parts."}
                </span>
              </label>
            )}
            {kind === "plex" ? (
              <>
                <div className="notice neutral">
                  <KeyRound className="icon" />
                  <span>
                    Use the Plex owner's account to authorize this connection. It does not sign you in to curatebrr.
                  </span>
                </div>
                <button
                  type="button"
                  className="btn"
                  onClick={() =>
                    void perform(async () => {
                      const result = plexPINSchema.parse(
                        await (await apiRequest("/api/connections/plex/pins", jsonRequest("POST"))).json()
                      )
                      const address = new URL(result.authUrl)
                      if (address.protocol !== "https:" || address.hostname !== "app.plex.tv")
                        throw new Error("Invalid Plex authorization URL")
                      setPin({ id: result.id, code: result.code, clientId: result.clientId })
                      setAuthURL(result.authUrl)
                    })
                  }
                >
                  Connect with Plex
                </button>
                {authURL ? (
                  <p className="small muted">
                    <a href={authURL} target="_blank" rel="noopener noreferrer" className="btn">
                      Authorize on Plex
                    </a>{" "}
                    Return here and select libraries after approval.
                  </p>
                ) : (
                  <p className="small muted">
                    {connection?.kind === "plex"
                      ? "Saved owner token retained unless replaced."
                      : "Plex authorization required before library selection."}
                  </p>
                )}
              </>
            ) : fileServer ? (
              <>
                <div className="notice neutral">
                  <KeyRound className="icon" />
                  <span>
                    To record every profile, sign in as {wholeServerLogin(kind)}. Any other profile records only its own
                    playback. An administrator login can manage the whole server. curatebrr uses only the libraries you
                    select next.
                  </span>
                </div>
                <div className="formgrid">
                  <label className="field">
                    {kindLabels[kind]} username
                    <input
                      value={username}
                      onChange={event => setUsername(event.target.value)}
                      autoComplete="off"
                      autoCapitalize="none"
                      spellCheck={false}
                      required={!canKeepCredential || password !== ""}
                    />
                  </label>
                  <label className="field">
                    {kindLabels[kind]} password
                    <input
                      type="password"
                      value={password}
                      onChange={event => setPassword(event.target.value)}
                      autoComplete="off"
                    />
                  </label>
                </div>
                <p className="small muted">
                  {canKeepCredential && "Leave both blank to keep the saved login. "}
                  curatebrr never saves the password. It keeps its own encrypted login.
                </p>
                {profileSignIn && (newLogin || !canKeepCredential) && (
                  <p className="notice neutral" role="status">
                    Saving a new login turns off profile sign-in for this connection. Turn it back on in Sign-in
                    settings.
                  </p>
                )}
              </>
            ) : (
              kind !== "discord" && (
                <label className="field">
                  {credentialLabel}
                  <input
                    aria-label={credentialLabel}
                    type="password"
                    value={credential}
                    onChange={event => {
                      setCredential(event.target.value)
                      invalidateProfiles()
                    }}
                    autoComplete="off"
                    required={!canKeepCredential}
                  />
                  <span className="hint">{hint}</span>
                </label>
              )
            )}
            {kind === "silo" && (
              <>
                <button
                  type="button"
                  className="btn"
                  disabled={!url || (!credential && (connection?.kind !== "silo" || !sameOrigin(connection.url, url)))}
                  onClick={() => void perform(loadProfiles)}
                >
                  Load profiles
                </button>
                {pending && (
                  <p className="small muted" role="status">
                    Loading connection details...
                  </p>
                )}
                {(profiles !== null || savedProfile) && (
                  <label className="field">
                    Silo profile
                    <select
                      aria-label="Silo profile"
                      value={profileId}
                      required
                      onChange={event => setProfileId(event.target.value)}
                    >
                      <option value="" disabled>
                        Choose a profile
                      </option>
                      {savedProfile && !profiles?.some(profile => profile.id === profileId) && (
                        <option value={profileId}>Saved profile: {profileId}</option>
                      )}
                      {profiles?.map(profile => (
                        <option key={profile.id} value={profile.id}>
                          {profile.name}
                        </option>
                      ))}
                    </select>
                    <span className="hint">Choose the profile curatebrr should use for Silo requests.</span>
                  </label>
                )}
                {profiles?.length === 0 && (
                  <p className="small muted" role="status">
                    This server returned no profiles.
                  </p>
                )}
              </>
            )}
            {media && mappingEnabled && (
              <>
                <div className="formgrid">
                  <label className="field">
                    Path mapping from
                    <input
                      value={mapping.from}
                      onChange={event => setMapping({ ...mapping, from: event.target.value })}
                    />
                  </label>
                  <label className="field">
                    Path mapping to
                    <input value={mapping.to} onChange={event => setMapping({ ...mapping, to: event.target.value })} />
                  </label>
                </div>
                <p className="small muted">
                  An empty mapping leaves paths unchanged. Library roots come from the server.
                </p>
              </>
            )}
            {webhookEnabled && (
              <>
                <div className="formgrid">
                  <label className="field">
                    Webhook username
                    <input
                      aria-label="Webhook username"
                      type="password"
                      value={webhookUsername}
                      onChange={event => setWebhookUsername(event.target.value)}
                      autoComplete="off"
                      disabled={clearWebhook}
                    />
                    <span className="hint">{hint}</span>
                  </label>
                  <label className="field">
                    Webhook password
                    <input
                      aria-label="Webhook password"
                      type="password"
                      value={webhookPassword}
                      onChange={event => setWebhookPassword(event.target.value)}
                      autoComplete="off"
                      disabled={clearWebhook}
                    />
                    <span className="hint">{hint}</span>
                  </label>
                </div>
                {connection && (
                  <>
                    <label className="library">
                      <input
                        type="checkbox"
                        checked={clearWebhook}
                        onChange={event => setClearWebhook(event.target.checked)}
                      />
                      <span>Clear webhook credentials</span>
                    </label>
                    <p className="small muted">
                      Saving with this checked removes webhook credentials. Webhooks will be refused until new
                      credentials are set.
                    </p>
                  </>
                )}
                <p className="small muted">
                  {kind === "lidarr"
                    ? "Lidarr refreshes need a webhook. Album confirmation needs Plex."
                    : "Imports are polled automatically. Whole-title deletions need a webhook."}
                </p>
              </>
            )}
            {arr &&
              requests &&
              (defaultsEditable ? (
                <section className="detail-section">
                  <h3>Request defaults</h3>
                  <QueryStatus pending={options.isPending} error={options.error} retry={options.refetch} />
                  {options.data && defaults && (
                    <RequestDefaultsFields
                      kind={kind}
                      options={options.data}
                      value={defaults}
                      error={defaultsDraft?.saved === options.data.defaults ? defaultsError : ""}
                      onChange={value => {
                        setDefaultsDraft({ saved: options.data.defaults, value })
                        setDefaultsError("")
                      }}
                    />
                  )}
                </section>
              ) : (
                <p className="small muted">Set request defaults after saving this connection.</p>
              ))}
          </fieldset>
        </form>
      )}
    </Modal>
  )
}
function WebhookSetup({ connection }: { connection: Connection }) {
  const [copyState, setCopyState] = useState<"idle" | "copied" | "failed">("idle")
  async function copy() {
    try {
      await navigator.clipboard.writeText(connection.webhookURL)
      setCopyState("copied")
    } catch {
      setCopyState("failed")
    }
  }
  return (
    <div className="webhooksetup">
      <div className="tags">
        <Badge tone={connection.webhookCredentialsSet ? "green" : undefined}>
          {connection.webhookCredentialsSet ? "Webhook credentials set" : "Webhook credentials not set"}
        </Badge>
      </div>
      {connection.webhookURL ? (
        <>
          <span className="label">Webhook URL</span>
          <code>{connection.webhookURL}</code>
          <button
            type="button"
            className="btn"
            aria-label={`Copy ${connection.name} webhook URL`}
            onClick={() => void copy()}
          >
            Copy webhook URL
          </button>
          {copyState === "copied" && <span role="status">Webhook URL copied.</span>}
          {copyState === "failed" && (
            <span className="status-error" role="alert">
              Could not copy the webhook URL. Select and copy it manually.
            </span>
          )}
        </>
      ) : (
        <span>Set publicURL in config.toml to show this connection's webhook URL.</span>
      )}
    </div>
  )
}
function FileServerHealth({ health }: { health: NonNullable<Connection["health"]> }) {
  if (health.lastError || health.unhealthy) return <Badge tone="red">{health.lastError || "Unreachable"}</Badge>
  if (!health.build) return <Badge>Not checked</Badge>
  return <Badge tone="green">Last check passed · {health.build}</Badge>
}

function ConnectionRow({
  connection,
  providers,
  onSignInSettings,
  onEdit,
  onRemove,
}: {
  connection: Connection
  providers?: ProfileProvider[]
  onSignInSettings: () => void
  onEdit: () => void
  onRemove: () => void
}) {
  const action = useAction()
  const client = useQueryClient()
  const data = useGroups()
  const features = useFeatures()
  const uses = data.settings.connections[connection.id]
  const refreshes = features.allows("refreshes", connection.id)
  const requests = features.allows("requests", connection.id)
  const active =
    refreshes || requests || features.allows("playback", connection.id) || data.resolved.recentlyAdded[connection.id]
  const polls = (connection.kind === "radarr" || connection.kind === "sonarr") && (requests || refreshes)
  const webhook =
    polls ||
    (connection.kind === "lidarr" && !uses?.paused && !!uses?.refreshes && data.settings.groups.refreshes.enabled)
  const mapped = groupKeys.some(key => features.allows(key, connection.id) && data.settings.groups[key].options.mapping)
  const provider = providers?.find(item => item.connectionId === connection.id)
  return (
    <article className="connectionrow">
      <div>
        <div className="connectionname">
          {connection.kind === "discord" ? <LinkIcon className="icon" /> : <AppLogo kind={connection.kind} />}
          <span>{connection.name}</span>
        </div>
        <div className="subtitle">{kindLabels[connection.kind]}</div>
      </div>
      <div className="connectiondetails">
        <span className="mono">{connection.kind === "discord" ? "Webhook URL write-only" : connection.url}</span>
        <div className="tags">
          <Badge>Credentials write-only</Badge>
          {uses?.paused && <Badge tone="amber">Paused</Badge>}
          {uses && !uses.paused && !active && <Badge>{provider ? "Sign-in only" : "No active uses"}</Badge>}
          {active && isFileServer(connection.kind) && connection.health && (
            <FileServerHealth health={connection.health} />
          )}
          {polls && connection.health && (
            <Badge tone={connection.health.unhealthy ? "red" : "green"}>
              {connection.health.unhealthy ? "Poll failed" : "Poll healthy"}
            </Badge>
          )}
          {active && isMedia(connection.kind) ? (
            connection.libraries
              .filter(library => connection.selectedLibraries.includes(library.id))
              .map(library => <Badge key={library.id}>{library.name || "Unnamed library"}</Badge>)
          ) : connection.kind === "lidarr" && webhook ? (
            <Badge>Webhook refreshes</Badge>
          ) : connection.kind === "discord" ? (
            <Badge>Webhook</Badge>
          ) : null}
          {active && isMedia(connection.kind) && connection.selectedLibraries.length === 0 && (
            <Badge>No libraries selected</Badge>
          )}
        </div>
        {isFileServer(connection.kind) && connection.account && <LoginAccess account={connection.account} />}
        {isFileServer(connection.kind) && features.allows("playback", connection.id) && (
          <PlaybackScope kind={connection.kind} account={connection.account} step="choose Edit" />
        )}
        {refreshes && isFileServer(connection.kind) && (
          <span>Test checks access. Refresh depends on library coverage and permissions.</span>
        )}
        {mapped && isMedia(connection.kind) && (
          <span>
            <span className="label">Path mapping:</span>{" "}
            <span className="mono">
              {connection.pathMapping.from
                ? `${connection.pathMapping.from} → ${connection.pathMapping.to}`
                : "Unchanged paths"}
            </span>
          </span>
        )}
        {connection.kind === "silo" && (
          <span>
            <span className="label">Silo profile ID:</span> <code>{connection.profileId}</code>
          </span>
        )}
        {signsIn(connection.kind) && providers && (
          <div className="actions wrap-anywhere">
            <button
              type="button"
              className="btn"
              aria-label={`Sign-in settings for ${connection.name}`}
              disabled={action.pending}
              onClick={onSignInSettings}
            >
              Sign-in settings
            </button>
            {provider ? (
              <>
                <Badge tone="green">{provider.label}</Badge>
                {provider.allowHTTP && <Badge tone="amber">HTTP allowed</Badge>}
              </>
            ) : (
              <span>Off</span>
            )}
          </div>
        )}
        {webhook && <WebhookSetup connection={connection} />}
        {connection.kind === "tautulli" && <TautulliImport id={connection.id} />}
        {polls && connection.health?.unhealthy && (
          <span className="status-error" role="status">
            {connection.health.lastError || "Arr poll failed"}
          </span>
        )}
        {action.feedback}
      </div>
      <div className="actions">
        <button
          type="button"
          className="btn"
          aria-label={`Test ${connection.name}`}
          disabled={action.pending}
          onClick={() =>
            void action.run(
              async () => {
                const response = await apiRequest(
                  `/api/connections/${encodeURIComponent(connection.id)}/test`,
                  jsonRequest("POST", {})
                ).catch(async error => {
                  if (isFileServer(connection.kind))
                    await client.invalidateQueries({ queryKey: connectionRegistry.queryKey })
                  throw error
                })
                const result = z.object({ ok: z.boolean() }).parse(await response.json())
                if (!result.ok) throw new Error("Connection test failed")
              },
              connection.kind === "discord"
                ? "Connection test passed. No Discord message posted."
                : "Connection test passed. No refresh sent."
            )
          }
        >
          {action.pending ? "Testing..." : "Test"}
        </button>
        <button
          type="button"
          className="btn"
          aria-label={`Edit ${connection.name}`}
          onClick={onEdit}
          disabled={action.pending}
        >
          Edit
        </button>
        <button
          type="button"
          className="btn danger"
          aria-label={`Remove ${connection.name}`}
          onClick={onRemove}
          disabled={action.pending}
        >
          Remove
        </button>
      </div>
    </article>
  )
}

function useConnectionRefresh(version: string) {
  const client = useQueryClient()
  // The save and its event can arrive in either order. Share one read per version.
  const list = useRef({ version, done: Promise.resolve() })
  const refresh = useCallback(
    (next: string) => {
      if (list.current.version === next) return
      // Cancel even an initial read so its older result cannot win the race.
      const registry = { queryKey: connectionRegistry.queryKey, type: "active" } as const
      void client.cancelQueries(registry)
      list.current = { version: next, done: client.refetchQueries(registry) }
    },
    [client]
  )
  useEffect(() => refresh(version), [refresh, version])

  return async () => {
    const saved = await refreshGroups(client)
    if (saved) refresh(saved)
    // Keep the editor busy until the saved row arrives, even if another
    // settings event cancels the first read and starts a replacement.
    let pending: Promise<void>
    do {
      pending = list.current.done
      await pending
    } while (pending !== list.current.done)
  }
}

export function ConnectionsScreen() {
  const groups = useGroups()
  const query = useQuery(connectionRegistry)
  const rows = query.data?.rows
  const current = query.data?.version === groups.version
  const afterWrite = useConnectionRefresh(groups.version)
  const hasProfileServers = rows?.some(item => signsIn(item.kind)) ?? false
  const providers = useQuery({ ...profileProviderOptions, enabled: hasProfileServers })
  const [signInId, setSignIn] = useState<string>()
  const signIn = rows?.find(item => item.id === signInId && signsIn(item.kind))
  const selectedProvider = providers.data?.find(item => item.connectionId === signIn?.id)
  const [editor, setEditor] = useState<{ connection: Connection | null } | null>(null)
  const { edit } = useSearch({ from: "/connections" })
  const navigate = useNavigate({ from: "/connections" })
  const linkedConnection = rows?.find(connection => connection.id === edit)
  const activeEditor = editor || (linkedConnection ? { connection: linkedConnection } : null)
  function closeEditor() {
    setEditor(null)
    void navigate({ search: {}, replace: true })
  }
  const [remove, setRemove] = useState<Connection | null>(null)
  const [warnings, setWarnings] = useState<string[]>([])
  function warn(message: string | null) {
    if (message) setWarnings(current => [...current.filter(item => item !== message), message])
  }
  const activeLogins = warnings.length > 0 && <ActiveLogins warnings={warnings} dismiss={() => setWarnings([])} />
  const action = useAction(afterConnectionWrite)
  const showSources =
    rows?.some(item => !isMedia(item.kind)) ||
    connectionKinds.some(kind => !isMedia(kind) && availableKind(kind, groups.settings))
  return (
    <>
      <Heading title="Connections" description="Choose groups, outside sources and how each connection is used.">
        <div className="actions connection-actions">
          <ManageGroups />
          <button type="button" className="btn primary" onClick={() => setEditor({ connection: null })}>
            <Plus className="icon" />
            Add connection
          </button>
        </div>
      </Heading>
      <SetupHints />
      <QueryStatus
        pending={query.isPending || (!current && query.isFetching)}
        error={query.error}
        retry={query.refetch}
      />
      {hasProfileServers && providers.error && (
        <QueryStatus pending={false} error={providers.error} retry={providers.refetch} />
      )}
      {action.feedback}
      {!activeEditor && activeLogins}
      {current &&
        rows &&
        (showSources ? [true, false] : [true]).map(media => (
          <div key={String(media)}>
            <h2 className="sectionlabel">
              {media ? (
                <>
                  Media servers <span className="muted">· Selected libraries only</span>
                </>
              ) : !availableKind("discord", groups.settings) && !rows.some(item => item.kind === "discord") ? (
                "Sources"
              ) : (
                "Sources & notifications"
              )}
            </h2>
            <section className="card">
              {rows
                .filter(connection => isMedia(connection.kind) === media)
                .map(connection => (
                  <ConnectionRow
                    key={connection.id}
                    connection={connection}
                    providers={providers.isSuccess ? providers.data : undefined}
                    onSignInSettings={() => setSignIn(connection.id)}
                    onEdit={() => setEditor({ connection })}
                    onRemove={() => setRemove(connection)}
                  />
                ))}
              {!rows.some(connection => isMedia(connection.kind) === media) && (
                <p className="empty">{media ? "No media servers connected." : "No sources connected."}</p>
              )}
            </section>
          </div>
        ))}
      {!query.isPending && (
        <div className="notice neutral" style={{ marginTop: 20 }}>
          <KeyRound className="icon" />
          <span>
            Credentials are write-only. Tests check access without changing your library.
            {rows?.some(item => item.kind === "discord") && " Discord tests do not post a message."}
          </span>
        </div>
      )}
      {activeEditor && (
        <ConnectionEditor
          key={activeEditor.connection?.id || "new"}
          connection={activeEditor.connection}
          rowVersion={activeEditor.connection ? query.data?.version : undefined}
          afterWrite={afterWrite}
          profileSignIn={providers.data?.some(item => item.connectionId === activeEditor.connection?.id) ?? false}
          warnings={activeLogins}
          warn={warn}
          onClose={closeEditor}
        />
      )}
      {signIn && providers.isSuccess && (
        <ProfileProviderEditor
          key={JSON.stringify([signIn.id, signIn.kind, signIn.url, selectedProvider])}
          connection={signIn}
          provider={selectedProvider}
          onClose={() => setSignIn(undefined)}
        />
      )}
      {remove && (
        <Modal
          title={`Remove ${remove.name}?`}
          busy={action.pending}
          onClose={() => setRemove(null)}
          footer={
            <>
              <button type="button" className="btn" disabled={action.pending} onClick={() => setRemove(null)}>
                Cancel
              </button>
              <button
                type="button"
                className="btn danger"
                disabled={action.pending}
                onClick={() =>
                  void action.run(
                    async () => {
                      const response = await apiRequest(
                        `/api/connections/${encodeURIComponent(remove.id)}`,
                        jsonRequest("DELETE")
                      )
                      warn(activeLogin(response.headers, remove))
                      await afterWrite()
                    },
                    "Connection removed.",
                    () => setRemove(null)
                  )
                }
              >
                Remove connection
              </button>
            </>
          }
        >
          <p className="small muted">
            {isFileServer(remove.kind)
              ? `curatebrr signs out of the ${kindLabels[remove.kind]} login it created. A login or key supplied another way stays active. Recorded plays are kept and return to History if you reconnect this server.`
              : isMedia(remove.kind)
                ? "This server will no longer be available to curatebrr."
                : remove.kind === "discord"
                  ? "Discord notifications stop."
                  : "Ingestion stops. Existing event logs are retained."}
          </p>
          {action.feedback}
        </Modal>
      )}
    </>
  )
}
