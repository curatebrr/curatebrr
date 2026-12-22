// SPDX-License-Identifier: GPL-2.0-or-later

package store

import (
	"database/sql"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/curatebrr/curatebrr/internal/groups"
)

func TestRuleReplacementPreservesOrderOnFailure(t *testing.T) {
	ctx := t.Context()
	db, err := openTestStore(ctx, filepath.Join(t.TempDir(), "rules.db"))
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, db.Close()) })
	c, err := db.CreateConnection(ctx, Connection{Uses: &groups.Uses{Requests: true, Refreshes: true}, Kind: "sonarr", URL: "http://tv.invalid", Name: "TV"}, "fixture")
	require.NoError(t, err)
	rules := []RequestRule{
		{Name: "Korean", Kind: "tv", OriginalLanguage: "ko", Anime: new(false), ConnectionID: c.ID, Choice: "Home", Tags: []RequestTag{{ID: 7, Label: "family"}, {ID: 11, Label: "classic"}}, RequestTarget: RequestTarget{QualityProfileID: 7, RootFolderPath: "/tv"}},
		{Name: "All shows", Kind: "tv", ConnectionID: c.ID},
	}
	require.NoError(t, db.SaveRequestRules(ctx, rules))
	c.URL = "http://replacement.invalid"
	_, err = db.UpdateConnection(ctx, c, nil)
	require.NoError(t, err)
	require.ErrorIs(t, db.SaveRequestRules(ctx, []RequestRule{rules[1]}), ErrRuleDestinationChanged)
	got, err := db.RequestRules(ctx)
	require.NoError(t, err)
	require.Equal(t, rules, got)
	require.NoError(t, db.SaveRequestRules(ctx, nil))
	got, err = db.RequestRules(ctx)
	require.NoError(t, err)
	require.Equal(t, []RequestRule{}, got)
}

func TestTagMigrationKeepsWaitingMusic(t *testing.T) {
	ctx := t.Context()
	db, err := sql.Open("sqlite", ":memory:")
	require.NoError(t, err)
	db.SetMaxOpenConns(1)
	t.Cleanup(func() { require.NoError(t, db.Close()) })
	s := &Store{db: db}
	require.NoError(t, s.migrate(ctx, migrationsBefore(t, 44)))
	_, err = db.ExecContext(ctx, `INSERT INTO users(id,username,password_hash,role,created_at) VALUES('owner','owner','fixture','owner',CURRENT_TIMESTAMP)`)
	require.NoError(t, err)
	_, err = db.ExecContext(ctx, `INSERT INTO music_requests
	(id,owner_id,connection_id,arr_generation,target_id,artist_mbid,release_group_id,quality_profile_id,root_folder_path,artist,album,state,action,problem,created_at,updated_at)
	VALUES('pending','owner','lidarr',3,'artist:example','example','',4,'/music','{"id":7}','null','waiting','add','waiting for scan',CURRENT_TIMESTAMP,CURRENT_TIMESTAMP)`)
	require.NoError(t, err)
	require.NoError(t, s.migrate(ctx, migrations))
	rows, err := s.WaitingMusicRequests(ctx)
	require.NoError(t, err)
	require.Len(t, rows, 1)
	require.Equal(t, "pending", rows[0].ID)
	require.Equal(t, "add", rows[0].Action)
	require.Equal(t, int64(3), rows[0].ArrGeneration)
	require.JSONEq(t, `{"id":7}`, string(rows[0].Artist))
	require.Empty(t, rows[0].PendingTags)
}
