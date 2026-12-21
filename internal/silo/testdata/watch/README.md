# Silo playback history contracts

The fixtures are copied from Silo-Server/silo-server, contracts/api/v2/fixtures/.

- build-1353.json: list_admin_playback_history_ok.json at aa8b53eb45c834330d36519d957757b6b64319b8.
- main.json: list_admin_playback_history_ok.json from main, retrieved 2026-12-05.
- capabilities.json: get_admin_playback_history_capabilities_ok.json from main, retrieved 2026-12-05.

Both contracts specify a maximum history page size of 200. The older build has no capabilities endpoint. The current shape uses nullable played_seconds for watch measurements instead of watched_seconds.
