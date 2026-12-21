// SPDX-License-Identifier: GPL-2.0-or-later

export function plexampSession({ track = "3120", viewer = "1", state = "playing", offset = 0, sessionId } = {}) {
  const item = {
    Genre: [{ tag: "Rock" }], Media: [{ audioCodec: "flac" }],
    Player: { product: "Plexamp", machineIdentifier: "proof-phone", state, local: true, address: "192.0.2.1" },
    User: { id: viewer, title: viewer === "1" ? "Owner listener" : "Shared listener" },
    addedAt: 1700000000, art: "/art", duration: 180000, grandparentArt: "/artist/art",
    grandparentGuid: "plex://artist/proof", grandparentKey: "/library/metadata/3000", grandparentRatingKey: "3000",
    grandparentThumb: "/artist/thumb", grandparentTitle: "Proof artist", guid: `plex://track/${track}`, index: 1,
    key: `/library/metadata/${track}`, lastRatedAt: 1700000000, lastViewedAt: 1700000000,
    librarySectionID: "4", librarySectionKey: "/library/sections/4", librarySectionTitle: "Music",
    parentGuid: "plex://album/proof", parentIndex: 1, parentKey: "/library/metadata/3100", parentRatingKey: "3100",
    parentStudio: "Proof", parentThumb: "/album/thumb", parentTitle: "Proof album", parentYear: 2026,
    ratingCount: 1, ratingKey: track, sessionKey: "39", skipCount: 0, thumb: "/track/thumb",
    title: `Proof track ${track}`, type: "track", updatedAt: 1700000000, userRating: 8, viewCount: 1, viewOffset: offset * 1000,
  }
  if (sessionId) item.Session = { id: sessionId, location: "lan" }
  return item
}
