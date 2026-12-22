// SPDX-License-Identifier: GPL-2.0-or-later

package store

import (
	"context"
	"database/sql"
	"fmt"
	"strconv"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestCurrentRefreshesSkipUnrelatedRecords(t *testing.T) {
	ctx := t.Context()
	db, server, row := newPlexPass(t)
	rt, err := db.Runtime(ctx)
	require.NoError(t, err)
	scope := QueueScope{SourceID: row.ConnectionID, Title: &row.Title}
	want, err := db.CurrentRefreshes(ctx, rt, scope, false)
	require.NoError(t, err)
	require.Len(t, want, 1)
	_, err = db.db.ExecContext(ctx, `WITH RECURSIVE numbers(n) AS (SELECT 1 UNION ALL SELECT n+1 FROM numbers WHERE n<1000)
 INSERT INTO refresh_confirmations(server_id,connection_id,folder,title_id,target_revision,server_revision,state,record)
 SELECT ?,?,CASE WHEN n=1 THEN '/movies/one extra' ELSE '/movies/one/' || n END,n,'rev',?,'pending','invalid if decoded'
 FROM numbers`, server.ID, row.ConnectionID, server.Revision)
	require.NoError(t, err)
	for _, step := range []string{"before", "after"} {
		t.Run(step, func(t *testing.T) {
			if step == "after" {
				_, err := db.db.ExecContext(ctx, "ANALYZE")
				require.NoError(t, err)
			}
			got, err := db.CurrentRefreshes(ctx, rt, scope, false)
			require.NoError(t, err)
			require.Equal(t, want, got)
			missing, err := db.CurrentRefreshes(ctx, rt, QueueScope{SourceID: row.ConnectionID, Title: &ArrTitle{ID: 1001, Path: row.Title.Path}}, false)
			require.NoError(t, err)
			require.Empty(t, missing)
			mismatches, err := db.CurrentRefreshes(ctx, rt, QueueScope{}, true)
			require.NoError(t, err)
			require.Empty(t, mismatches)
		})
	}
}

type receiptQueries struct {
	queryer
	count int
}

func (q *receiptQueries) QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error) {
	q.count++
	return q.queryer.QueryContext(ctx, query, args...)
}

func TestRetryReceiptBatches(t *testing.T) {
	ctx := t.Context()
	db, server, row := newPlexPass(t)
	folders := make([]string, 1001)
	for i := range folders {
		folders[i] = fmt.Sprintf("/mapped/%d", i)
	}
	for _, i := range []int{0, 399, 400, 1000} {
		require.NoError(t, db.SaveRetryReceipt(ctx, server, folders[i], row.FirstSentAt.Add(time.Duration(i)*time.Nanosecond)))
	}
	for _, tc := range []struct{ n, queries int }{{0, 0}, {1, 1}, {400, 1}, {401, 2}, {1001, 3}} {
		t.Run(strconv.Itoa(tc.n), func(t *testing.T) {
			counter := &receiptQueries{queryer: db.db}
			got, err := retryReceipts(ctx, counter, server, folders[:tc.n])
			require.NoError(t, err)
			require.Equal(t, tc.queries, counter.count)
			want := map[string]time.Time{}
			for _, i := range []int{0, 399, 400, 1000} {
				if i < tc.n {
					want[folders[i]] = row.FirstSentAt.Add(time.Duration(i) * time.Nanosecond)
				}
			}
			require.Equal(t, want, got)
		})
	}
	server.Revision = "other"
	stale, err := db.RetryReceipts(ctx, server, folders)
	require.NoError(t, err)
	require.Empty(t, stale)
}
