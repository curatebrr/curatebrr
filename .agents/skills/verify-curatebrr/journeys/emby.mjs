// SPDX-License-Identifier: GPL-2.0-or-later

import { restrictedServer } from "./restricted-server.mjs"

export default function emby(context) {
  const profile = "b".repeat(32)
  return restrictedServer(context, {
    kind: "emby", name: "Emby", version: "4.10.3.0", fieldName: "Emby connection credential",
    credential: profile + ":", views: `/emby/Users/${profile}/Views`,
    identity: ["/emby/System/Info", `/emby/Users/${profile}`],
  })
}
