// SPDX-License-Identifier: GPL-2.0-or-later

package dispatch_test

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/curatebrr/curatebrr/internal/groups"
	"github.com/curatebrr/curatebrr/internal/store"
)

const secondFallback = "/arr/Movies/Second {tmdb-8}"
const secondMapped = "/media/Movies/Second {tmdb-8}"

func multipleMixedRetries(t *testing.T, entry string) (*acceptanceFixture, *renameRetryTransport, []store.RefreshConfirmation) {
	t.Helper()
	f, remote := newRenameRetryFixture(t, true)
	title := f.title()
	title.ID, title.ExternalID = 8, "tmdb:8"
	title.Path, title.Key = secondFallback, secondFallback
	title.Files[0].Path = secondFallback + "/second.mkv"
	f.save(t, 2, "movieFileRenamed", title, map[string]any{"data": map[string]string{"sourcePath": renameOldFolder + "/second.mkv", "path": title.Files[0].Path}})
	f.now = f.now.Add(2 * time.Minute)
	require.Error(t, f.service.Dispatch(t.Context(), f.now))
	f.now = f.now.Add(time.Hour)
	var retries []store.RefreshConfirmation
	for _, row := range f.records(t) {
		if row.Folder != renameOldFolder {
			continue
		}
		next := row
		next.State = store.ConfirmationRetry
		connection, err := f.db.Connection(t.Context(), row.ServerID)
		require.NoError(t, err)
		previous := row
		previous.CredentialRevision = connection.CredentialRevision
		changed, err := f.db.AdvanceConfirmation(t.Context(), previous, next)
		require.NoError(t, err)
		require.True(t, changed)
		retries = append(retries, next)
	}
	require.Len(t, retries, 2)
	server, err := f.db.Connection(t.Context(), retries[0].ServerID)
	require.NoError(t, err)
	require.NoError(t, f.db.HoldRefresh(t.Context(), server, renameOldFolder, f.now))
	f.source, err = f.db.CreateConnection(t.Context(), store.Connection{Uses: &groups.Uses{Refreshes: true}, Kind: "radarr", URL: "http://third-arr.invalid"}, "third-token")
	require.NoError(t, err)
	ordinary := f.title()
	ordinary.ID = 9
	ordinary.Files = nil
	f.save(t, 1, "movieFileDeleted", ordinary, map[string]any{"data": map[string]string{"path": renameOldFolder + "/ordinary.mkv"}})
	if entry == "refreshHeld" {
		pending, err := f.db.PendingRefreshFolder(t.Context(), renameOldFolder)
		require.NoError(t, err)
		require.NoError(t, f.db.HoldPendingRefresh(t.Context(), server, pending))
		require.NoError(t, f.db.CompleteRefresh(t.Context(), pending, nil))
	}
	f.now = f.now.Add(2 * time.Minute)
	return f, remote, retries
}

func TestAllRetryFallbacksAttemptedAfterOneAnswers400(t *testing.T) {
	for _, entry := range []string{"refreshHeld", "refreshServer"} {
		t.Run(entry, func(t *testing.T) {
			f, remote, _ := multipleMixedRetries(t, entry)
			var paths []string
			secondSent := false
			transport := dispatchTransport(func(r *http.Request) (*http.Response, error) {
				if r.Method == http.MethodPost {
					data, err := io.ReadAll(r.Body)
					require.NoError(t, err)
					r.Body = io.NopCloser(bytes.NewReader(data))
					var p struct {
						Path string `json:"path"`
					}
					require.NoError(t, json.Unmarshal(data, &p))
					paths = append(paths, p.Path)
					if p.Path == secondMapped {
						secondSent = true
					}
					if p.Path == renameNewMapped {
						return recoveryResponse(http.StatusBadRequest, `{"detail":"Path does not exist"}`), nil
					}
				}
				if r.Method == http.MethodGet {
					files := []map[string]any{{"file_path": renameNewMapped + "/new.mkv", "file_size": 123}, {"file_path": secondMapped + "/second.mkv", "file_size": 123}}
					if !secondSent {
						files = append(files, map[string]any{"file_path": "/media/Movies/Old {tmdb-7}/second.mkv", "file_size": 123})
					}
					data, err := json.Marshal(map[string]any{"versions": files})
					require.NoError(t, err)
					return recoveryResponse(http.StatusOK, string(data)), nil
				}
				return remote.RoundTrip(r)
			})
			f.service = newRecoveryService(f, f.db, transport)
			_ = f.service.Dispatch(t.Context(), f.now)
			require.ElementsMatch(t, []string{"/media/Movies/Old {tmdb-7}", renameNewMapped, secondMapped}, paths, "each fallback must be attempted once even after another fallback returns 400")
			f.now = f.now.Add(time.Hour)
			require.NoError(t, f.service.Pass(t.Context(), f.now))
			require.Equal(t, store.ConfirmationConfirmed, oldFolderRecord(t, f, 8).State, "a successful second fallback clears its stale old path")
		})
	}
}

func TestEachRetryFallbackKeepsItsOwnReceiptGrace(t *testing.T) {
	for _, entry := range []string{"refreshHeld", "refreshServer"} {
		t.Run(entry, func(t *testing.T) {
			f, remote, retries := multipleMixedRetries(t, entry)
			server, err := f.db.Connection(t.Context(), retries[0].ServerID)
			require.NoError(t, err)
			fresh := f.now
			older := fresh.Add(-time.Minute)
			require.NoError(t, f.db.SaveRetryReceipt(t.Context(), server, secondMapped, older))
			_ = f.service.Dispatch(t.Context(), f.now)
			require.Equal(t, fresh, oldFolderRecord(t, f, 7).RetryAt, "a fresh retry keeps its own receipt time")
			require.Equal(t, older, oldFolderRecord(t, f, 8).RetryAt, "the reused receipt retains its own time")
			require.Equal(t, 1, remote.count(secondMapped), "receipt reuse must not repeat the second folder's send")
			f.now = fresh.Add(time.Hour - 30*time.Second)
			require.NoError(t, f.service.Pass(t.Context(), f.now))
			require.Equal(t, store.ConfirmationRetry, oldFolderRecord(t, f, 7).State, "the first fallback still has 30 seconds of confirmation grace")
		})
	}
}

func oldFolderRecord(t *testing.T, f *acceptanceFixture, titleID int64) store.RefreshConfirmation {
	t.Helper()
	for _, row := range f.records(t) {
		if row.Folder == renameOldFolder && row.TitleID == titleID {
			return row
		}
	}
	require.FailNow(t, "no old-folder confirmation", "title %d", titleID)
	return store.RefreshConfirmation{}
}

type failNewTransport struct {
	*renameRetryTransport
	status int
}

func (r *failNewTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	resp, err := r.renameRetryTransport.RoundTrip(request)
	if request.Method == http.MethodPost && r.count(renameNewMapped) == 2 {
		return recoveryResponse(r.status, `{"detail":"boom"}`), nil
	}
	return resp, err
}

func TestFallbackFailureKeepsOrdinaryConfirmation(t *testing.T) {
	for _, entry := range []string{"refreshHeld", "refreshServer"} {
		t.Run(entry, func(t *testing.T) {
			for _, status := range []int{http.StatusForbidden, http.StatusServiceUnavailable} {
				t.Run(http.StatusText(status), func(t *testing.T) {
					f, remote, retry := mixedRenameHold(t, entry, true)
					f.service = newRecoveryService(f, f.db, &failNewTransport{remote, status})
					require.Error(t, f.service.Dispatch(t.Context(), f.now))
					require.Equal(t, 2, remote.count(renameNewMapped))
					require.Equal(t, 2, remote.count("/media/Movies/Old {tmdb-7}"))
					found := false
					for _, row := range f.records(t) {
						if row.Folder == renameOldFolder && row.ConnectionID != retry.ConnectionID {
							found = true
							require.Equal(t, store.ConfirmationPending, row.State)
							require.Equal(t, f.now, row.FirstSentAt)
							require.True(t, row.DailyScanAfter.After(f.now))
						}
						if row.Folder == renameOldFolder && row.ConnectionID == retry.ConnectionID {
							require.Zero(t, row.RetryAt, "a rejected fallback is not recorded as sent")
						}
					}
					require.True(t, found, "the ordinary old-folder send was answered (400 path not found); its confirmation must still be recorded")
					held, err := f.db.HeldRefresh(t.Context(), retry.ServerID, renameOldFolder)
					require.NoError(t, err)
					if status == http.StatusServiceUnavailable {
						require.NotNil(t, held, "a transient fallback failure still owes recovery")
					} else {
						require.Nil(t, held, "a non-transient failure keeps the completed-delivery policy")
					}
					pending, err := f.db.PendingRefreshFolder(t.Context(), renameOldFolder)
					require.NoError(t, err)
					require.Empty(t, pending)
				})
			}
		})
	}
}
