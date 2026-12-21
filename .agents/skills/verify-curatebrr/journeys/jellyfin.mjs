// SPDX-License-Identifier: GPL-2.0-or-later

import { restrictedServer } from "./restricted-server.mjs"

export default function jellyfin(context) {
  return restrictedServer(context, {
    kind: "jellyfin", name: "Jellyfin", version: "12.4.0", fieldName: "Jellyfin access token",
    credential: "", views: "/jellyfin/UserViews", identity: ["/jellyfin/System/Info"],
  })
}
