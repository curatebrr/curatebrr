// SPDX-License-Identifier: GPL-2.0-or-later

import { fileServer } from "./file-server.mjs"

export default function jellyfin(context) {
  return fileServer(context, {
    kind: "jellyfin", name: "Jellyfin", version: "12.4.0", views: "/jellyfin/UserViews",
    identity: ["/jellyfin/System/Info", "/jellyfin/Users/Me"],
  })
}
