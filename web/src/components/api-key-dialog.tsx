import { useCallback, useEffect, useRef, useState } from "react"
import { Modal } from "@/components/ui-common"
import { generateAPIKey } from "@/lib/auth"
import { useSessionGuard } from "@/lib/ui-hooks"

export function APIKeyDialog({ rotate, onGenerated, onClose }: { rotate: boolean, onGenerated: () => void, onClose: () => void }) {
  const secret = useRef<string | null>(null)
  const mounted = useRef(true)
  const started = useRef(false)
  const [stage, setStage] = useState<"confirm" | "pending" | "ready" | "error">(rotate ? "confirm" : "pending")
  const [error, setError] = useState<unknown>(null)
  const [copied, setCopied] = useState(false)
  const [download, setDownload] = useState(false)
  useSessionGuard(error)
  useEffect(() => {
    mounted.current = true
    return () => { mounted.current = false; secret.current = null }
  }, [])
  const generate = useCallback(async () => {
    try {
      const key = await generateAPIKey()
      if (!mounted.current) return
      secret.current = key
      setStage("ready")
      onGenerated()
    } catch (cause) {
      if (!mounted.current) return
      setError(cause)
      setStage("error")
    }
  }, [onGenerated])
  useEffect(() => {
    if (!rotate && !started.current) {
      started.current = true
      void generate()
    }
  }, [rotate, generate])
  function close() { secret.current = null; onClose() }
  async function copy() {
    if (!secret.current) return
    try {
      if (!navigator.clipboard?.writeText) { setDownload(true); return }
      await navigator.clipboard.writeText(secret.current)
      if (mounted.current) setCopied(true)
    } catch {
      if (mounted.current) setDownload(true)
    }
  }
  function downloadKey() {
    if (!secret.current) return
    const address = URL.createObjectURL(new Blob([secret.current + "\n"], { type: "text/plain" }))
    const link = document.createElement("a")
    link.href = address
    link.download = "curatebrr-api-key.txt"
    link.click()
    URL.revokeObjectURL(address)
  }
  return <Modal title={stage === "confirm" ? "Rotate API key?" : stage === "pending" ? "Generating API key" : "API key"} busy={stage === "pending"} onClose={close} footer={<>
    {stage === "confirm" && <><button className="btn" onClick={close}>Cancel</button><button className="btn primary" onClick={() => { setStage("pending"); void generate() }}>Rotate API key</button></>}
    {stage === "ready" && <><button className="btn primary" onClick={() => void copy()}>Copy API key</button>{download && <button className="btn" onClick={downloadKey}>Download key</button>}</>}
  </>}>
    {stage === "confirm" && <p className="small muted">The previous integration key stops working immediately.</p>}
    {stage === "pending" && <p role="status">Generating key...</p>}
    {stage === "ready" && <><p className="small muted">This key won't be shown again. Copy it now.</p>{copied && <p role="status">Copied</p>}{download && <p className="small muted">Clipboard unavailable. Download the key before closing this dialog.</p>}</>}
    {stage === "error" && <p className="status-error" role="alert">Could not generate an API key. Close this dialog and try again.</p>}
  </Modal>
}
