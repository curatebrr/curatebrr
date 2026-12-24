// SPDX-License-Identifier: GPL-2.0-or-later

import { fileServer } from "./file-server.mjs"

export default function emby(context) {
  const profile = "b".repeat(32)
  return fileServer(context, {
    kind: "emby", name: "Emby", version: "4.10.3.0", views: `/emby/Users/${profile}/Views`,
    identity: ["/emby/System/Info", `/emby/Users/${profile}`],
  })
}
