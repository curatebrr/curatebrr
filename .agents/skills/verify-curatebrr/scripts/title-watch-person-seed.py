# SPDX-License-Identifier: GPL-2.0-or-later

# Adds one 60-second Existing movie play by Theo on Plex Video and one 60-second Signal lost
# episode by Mara on Silo, beside the title-watch fixture's plays, and one 60-second Brief movie
# play by Theo, its only play, in this checkout's instance.
import json
import sqlite3
from datetime import datetime, timezone
from pathlib import Path

root = Path(__file__).resolve().parents[4]
instance = json.loads((root / '.evidence/verify/instance.json').read_text())
db = sqlite3.connect(Path(instance['scratch']) / 'curatebrr.db')
def viewer(kind, native):
    return db.execute('SELECT id, server_id FROM watch_viewers WHERE server_kind=? AND native_id=?', (kind, native)).fetchone()
theo, theo_server = viewer('plex', 'theo')
mara, mara_server = viewer('silo', 'mara')
latest = db.execute("SELECT MAX(ended_unix) FROM watch_plays WHERE tmdb_id=70001 OR tvdb_id=1234").fetchone()[0]
def stamp(unix):
    return datetime.fromtimestamp(unix, timezone.utc).strftime('%Y-%m-%dT%H:%M:%S.000000000Z')


rows = [
    ('plex', theo_server, 'short-movie', 'recorder', theo, 'movie', 70001, None, None, None, 'Existing movie', None, latest + 600),
    ('silo', mara_server, 'short-episode', 'silo', mara, 'episode', None, 1234, 1, 3, 'Episode 3', 'Signal lost', latest + 900),
    ('plex', theo_server, 'short-brief', 'recorder', theo, 'movie', 70002, None, None, None, 'Brief movie', None, latest + 1200),
]
for kind, server, native, source, who, media, tmdb, tvdb, season, number, title, series, ended in rows:
    db.execute('''INSERT INTO watch_plays(server_kind,server_id,native_id,source,viewer_id,media_type,tmdb_id,tvdb_id,season_number,episode_number,title,series_title,
 started_at,ended_at,started_unix,ended_unix,watched_seconds,duration_seconds,end_position_seconds,completed) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)''',
               (kind, server, native, source, who, media, tmdb, tvdb, season, number, title, series, stamp(ended - 60), stamp(ended), ended - 60, ended, 60.0, 6000.0, 60.0, 0))
db.commit()
