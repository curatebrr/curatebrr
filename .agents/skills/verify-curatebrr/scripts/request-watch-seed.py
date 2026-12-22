# SPDX-License-Identifier: GPL-2.0-or-later

import json
import sqlite3
import sys
from pathlib import Path

root = Path(__file__).resolve().parents[4]
instance = json.loads((root / '.evidence/verify/instance.json').read_text())
assert instance['seeded'] and instance['origin'].startswith('http://127.0.0.1:')
db = sqlite3.connect(Path(instance['scratch']) / 'curatebrr.db')
servers = dict(db.execute("""SELECT c.kind,COALESCE(w.server_id,c.id) FROM connections c
    LEFT JOIN watch_sync w ON w.connection_id=c.id WHERE c.kind IN ('silo','plex')"""))
mode = sys.argv[1]
at = '2026-12-04T12:00:00Z'
if mode in ('seed', 'perf'):
    db.execute("""INSERT INTO watch_sync(connection_id,server_id,last_status,updated_at)
        SELECT id,id,'ok',? FROM connections WHERE kind IN ('silo','plex')
        ON CONFLICT(connection_id) DO UPDATE SET server_id=COALESCE(watch_sync.server_id,excluded.server_id)""", (at,))
    owner = db.execute("SELECT id FROM users WHERE role='owner'").fetchone()[0]
    radarr = db.execute("SELECT id,arr_generation FROM connections WHERE kind='radarr'").fetchone()
    sonarr = db.execute("SELECT id,arr_generation FROM connections WHERE kind='sonarr'").fetchone()
    movie = json.dumps(dict(id=6, tmdbId=157336, title='Interstellar', year=2014, titleSlug='interstellar', hasFile=True))
    series = json.dumps(dict(id=3, tvdbId=393189, title='Andor', year=2022, titleSlug='andor', seasons=[]))
    progress = json.dumps(dict(total=2, current=0, downloading=0, episodes=[dict(id=i, season=1, airDateUtc=at) for i in (1, 2)]))
    db.execute('INSERT INTO requests VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?)', ('w7-movie', owner, *radarr, 157336, 1, '/server/library/Movies', movie, 'accepted', '', '', at, at))
    db.execute('INSERT INTO series_requests VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)', ('w7-series', owner, *sonarr, 393189, 1, '/server/library/TV Shows', series, '[1]', 0, progress, 1, '[]', 'accepted', '', '', at, at))
    db.execute("UPDATE arr_titles SET external_id='tmdb:157336' WHERE name='Interstellar'")
    db.execute("UPDATE arr_titles SET external_id='tvdb:393189' WHERE name='Andor'")
    for i, name, kind in [(1, 'Soren', 'silo'), (2, 'Alex', 'plex')]:
        db.execute('INSERT INTO watch_viewers(id,server_kind,server_id,native_id,name,first_seen_at,last_seen_at) VALUES(?,?,?,?,?,?,?)', (i, kind, servers[kind], str(i), name, at, at))
    if mode == 'perf':
        for i in range(1, 100):
            movie_record = dict(id=0, tmdbId=900000 + i, title=f'W7 movie {i}', year=2026)
            series_record = dict(id=0, tvdbId=800000 + i, title=f'W7 series {i}', year=2026, seasons=[])
            db.execute('INSERT INTO requests VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?)', (f'w7-movie-{i}', owner, *radarr, 900000 + i, 1, '/server/library/Movies', json.dumps(movie_record), 'accepted', '', '', at, at))
            db.execute('INSERT INTO series_requests VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)', (f'w7-series-{i}', owner, *sonarr, 800000 + i, 1, '/server/library/TV Shows', json.dumps(series_record), '[1]', 0, progress, 1, '[]', 'accepted', '', '', at, at))
        db.executemany('INSERT INTO watch_plays(server_kind,server_id,native_id,source,viewer_id,media_type,tmdb_id,tvdb_id,season_number,episode_number,started_at,ended_at,completed) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?)',
                       (('silo', servers['silo'], str(i), 'silo', 1, 'movie' if i % 200 < 100 else 'episode', (157336 if i % 200 == 0 else 900000 + i % 200) if i % 200 < 100 else None, (393189 if i % 200 == 100 else 800000 + i % 200 - 100) if i % 200 >= 100 else None, 1, (i // 200) % 2 + 1, at, at, 1) for i in range(100000)))
elif mode in ('incomplete', 'partial', 'complete'):
    completed = mode != 'incomplete'
    plays = [('movie', 1, 157336, None, None, None), ('episode-1', 1, None, 393189, 1, 1)]
    if completed:
        plays += [('movie-alex', 2, 157336, None, None, None), ('episode-repeat', 2, None, 393189, 1, 1), ('episode-outside', 2, None, 393189, 2, 1)]
    if mode == 'complete':
        plays += [('episode-2', 2, None, 393189, 1, 2)]
    for i, (native, viewer, tmdb, tvdb, season, episode) in enumerate(plays):
        kind = 'silo' if viewer == 1 else 'plex'
        ended = f'2026-12-05T{10+i:02}:00:00.000000000Z'
        db.execute('INSERT INTO watch_plays(server_kind,server_id,native_id,source,viewer_id,media_type,tmdb_id,tvdb_id,season_number,episode_number,started_at,ended_at,completed) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?) ON CONFLICT(server_kind,server_id,native_id) DO UPDATE SET completed=excluded.completed',
                   (kind, servers[kind], native, 'silo' if kind == 'silo' else 'recorder', viewer, 'movie' if tmdb else 'episode', tmdb, tvdb, season, episode, at, ended, completed))
elif mode == 'repair-confirmed':
    for server, connection, folder, title_id, encoded in db.execute('SELECT server_id,connection_id,folder,title_id,record FROM refresh_confirmations WHERE title_id=6').fetchall():
        record = json.loads(encoded)
        record['Title']['ExternalID'] = 'tmdb:157336'
        db.execute('UPDATE refresh_confirmations SET record=? WHERE server_id=? AND connection_id=? AND folder=? AND title_id=?', (json.dumps(record), server, connection, folder, title_id))
elif mode in ('jellyfin', 'emby'):
    server, revision, library = db.execute('''SELECT c.id,c.revision,l.id FROM connections c
        JOIN connection_libraries l ON l.connection_id=c.id WHERE c.kind=? AND l.selected=1''', (mode,)).fetchone()
    db.execute("UPDATE connection_libraries SET selected=0 WHERE connection_id IN (SELECT id FROM connections WHERE kind='silo')")
    receipt = json.loads(db.execute("SELECT record FROM refresh_confirmations WHERE title_id=6").fetchone()[0])
    receipt.update(ServerID=server, ServerRevision=revision, LibraryID=library, Seen=receipt['Expected'])
    receipt['Title']['ExternalID'] = 'tmdb:157336'
    db.execute("UPDATE refresh_confirmations SET server_id=?,server_revision=?,record=? WHERE title_id=6",
               (server, revision, json.dumps(receipt)))
elif mode == 'plex':
    from datetime import datetime, timezone

    now = datetime.now(timezone.utc).isoformat().replace('+00:00', 'Z')
    plex, revision = db.execute("SELECT id, revision FROM connections WHERE kind='plex'").fetchone()
    db.execute("UPDATE connections SET name='Plex Video' WHERE id=?", (plex,))
    db.execute("UPDATE server_health SET unhealthy=0, failures=0 WHERE connection_id=?", (plex,))
    db.execute("""INSERT INTO connection_libraries(connection_id,id,name,paths,selected,type)
                  SELECT ?,id,name,paths,1,CASE id WHEN 'movies' THEN 'movie' ELSE 'show' END
                  FROM connection_libraries WHERE connection_id IN (SELECT id FROM connections WHERE kind='silo')""", (plex,))
    db.execute("UPDATE connection_libraries SET selected=0 WHERE connection_id IN (SELECT id FROM connections WHERE kind='silo')")
    receipt = json.loads(db.execute("SELECT record FROM refresh_confirmations WHERE title_id=6").fetchone()[0])
    receipt.update(ServerID=plex, ServerRevision=revision, LibraryID='movies')
    receipt['Title']['ExternalID'] = 'tmdb:157336'
    db.execute("""UPDATE refresh_confirmations SET server_id=?,server_revision=?,record=? WHERE title_id=6""",
               (plex, revision, json.dumps(receipt)))
    source, generation = db.execute("SELECT id,arr_generation FROM connections WHERE kind='sonarr'").fetchone()
    episode = json.loads(db.execute("SELECT files FROM arr_titles WHERE external_id='tvdb:393189'").fetchone()[0])[0]
    progress = dict(total=1, current=1, downloading=0, episodes=[dict(id=1, season=1, airDateUtc=at, file=episode)])
    db.execute("UPDATE series_requests SET progress=? WHERE tvdb_id=393189 AND seasons='[1]'", (json.dumps(progress),))
    db.execute("INSERT INTO library_compares VALUES(?,?,?,?,?)", (plex, revision, now, now[:10], json.dumps({source: generation})))
    db.execute("""INSERT INTO library_files(server_id,library_id,path,size,observed_at,identities,series)
                  VALUES(?,'tv',?,?,?,'["tvdb:393189"]',1)""", (plex, episode['path'], episode['size'], now))
    db.execute("""INSERT INTO library_file_identities(server_id,series,identity,library_id,path)
                  VALUES(?,1,'tvdb:393189','tv',?)""", (plex, episode['path']))
elif mode == 'plex-zero':
    receipt = json.loads(db.execute("SELECT record FROM refresh_confirmations WHERE title_id=6").fetchone()[0])
    assert receipt['State'] == 'confirmed' and receipt['ServerID'] == db.execute("SELECT id FROM connections WHERE kind='plex'").fetchone()[0]
    for files in (receipt['Expected'], receipt['Seen'], receipt['Title']['Files']):
        files[0]['size'] = 0
    db.execute("UPDATE arr_titles SET files=? WHERE external_id='tmdb:157336'", (json.dumps(receipt['Expected']),))
    db.execute("UPDATE refresh_confirmations SET record=? WHERE title_id=6", (json.dumps(receipt),))
elif mode == 'restore-plex':
    db.execute("UPDATE connection_libraries SET selected=0 WHERE connection_id IN (SELECT id FROM connections WHERE kind='silo')")
elif mode == 'offline-silo':
    db.execute("UPDATE connection_libraries SET selected=1 WHERE connection_id IN (SELECT id FROM connections WHERE kind='silo')")
    db.execute("UPDATE server_health SET unhealthy=1,failures=3 WHERE connection_id IN (SELECT id FROM connections WHERE kind='silo')")
elif mode == 'repair-unknown':
    progress = dict(total=0, current=0, downloading=0, episodes=[])
    db.execute("UPDATE series_requests SET progress=? WHERE id='w7-series'", (json.dumps(progress),))
elif mode == 'repair-capped':
    progress = dict(total=2, current=0, downloading=0, episodes=[dict(id=i, season=1, airDateUtc=at) for i in (1, 2)])
    db.execute("UPDATE series_requests SET progress=? WHERE id='w7-series'", (json.dumps(progress),))
    db.execute('INSERT INTO watch_plays(server_kind,server_id,native_id,source,viewer_id,media_type,tvdb_id,season_number,episode_number,started_at,ended_at,completed) VALUES(?,?,?,?,?,?,?,?,?,?,?,?)', ('silo', servers['silo'], 'episode-zero', 'silo', 1, 'episode', 393189, 1, 0, at, '2026-12-05T16:00:00.000000000Z', True))
else:
    raise ValueError(mode)
db.commit()
if mode == 'perf':
    assert db.execute('SELECT count(*) FROM watch_plays').fetchone()[0] == 100000
    assert db.execute('SELECT count(*) FROM requests').fetchone()[0] == 100
    assert db.execute('SELECT count(*) FROM series_requests').fetchone()[0] == 100
    print('Seeded 100 movie requests, 100 series requests and exactly 100,000 plays')
db.close()
