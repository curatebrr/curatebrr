import { browserHTTP, type Provider } from "@/lib/profiles"
import type { ProfileKind } from "@/lib/accounts"

/**
 * Opens a window for the person to approve curatebrr. Call it inside a click so no popup blocker
 * stops it. It keeps its opener, because browsers refuse to let this page close a window it cut loose.
 */
export function openApprovalWindow(address: string) {
  return window.open(address, "_blank", "popup,width=520,height=720")
}

/**
 * Silo's approval page opens in a window, which only the click that starts Quick Connect may open.
 * That click comes before Silo's address is known, so the window opens blank and moves there later.
 * Quick Connect starts at once only for one choice over HTTPS; otherwise a later click starts it.
 */
export function reserveApproval(kind: ProfileKind, choices: Provider[]) {
  const [only] = choices
  return kind === "silo" && choices.length === 1 && !only.insecure && !browserHTTP()
    ? openApprovalWindow("about:blank")
    : null
}
