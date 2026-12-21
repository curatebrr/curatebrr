# Group settings

The owner can read and preview group choices. The running app keeps its existing behavior, including Home and connections saved before upgrade.

## Sub-features

- `groups-upgrade` opens the previous binary's database with setup closed, preserving the same connections.
- `groups-preview` checks all eight combinations against the local connections. Reloading the settings shows no saved changes.
- `groups-home` checks the nine baseline Home reads at 1440 and 390 pixels for no connections, Radarr, Silo and both.

## How to get to it (user POV)

Set up the owner and add connections in Connections on the old binary. Sign in on the upgraded binary. Home opens as before. The preview is available only through the owner API.

## Driving it with verify.mjs

Save the pre-0052 binary before switching to the candidate. Set `BASE` to its absolute path. Run from the repository root with no other instance in this checkout.

```sh
set -e
V=.agents/skills/verify-curatebrr/scripts/verify.mjs
make build
for GROUP_FIXTURE in none radarr silo both
do
  export GROUP_FIXTURE
  node "$V" start --no-build --empty --tmdb --upgrade-from "$BASE"
  trap 'node "$V" stop' EXIT
  node "$V" doctor
  node "$V" drive groups
  node "$V" stop
  trap - EXIT
done
```

## Gotchas

Use the same fixture for start and drive. Start runs `groups-setup` against the old binary, then shuts it down and starts the candidate on its database. The test uses the loopback TMDB fake. Count paths 1.5 seconds after the headings appear to match the original Home sample. Keep the two journey reports with their binary hashes.
