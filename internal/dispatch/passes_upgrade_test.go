// SPDX-License-Identifier: GPL-2.0-or-later

package dispatch_test

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/curatebrr/curatebrr/internal/store"
)

func TestUpgradeConfirmsReplacementWithoutWaitingForOldVersion(t *testing.T) {
	for _, reason := range []string{"Upgrade", "Manual"} {
		for _, order := range []string{"delete first", "import first"} {
			t.Run(reason+"/"+order, func(t *testing.T) {
				f := newAcceptanceFixture(t, "silo", time.Hour)
				title := f.title()
				old := title.Files[0].Path
				title.Files[0].Path = title.Path + "/replacement.mkv"
				f.files = []store.ArrFile{{Path: "/media/Movies/Old {tmdb-7}/movie.mkv", Size: 10}, {Path: "/media/Movies/Old {tmdb-7}/replacement.mkv", Size: 123}}
				deleted := func() {
					f.save(t, 1, "movieFileDeleted", title, map[string]any{"sourceTitle": old, "data": map[string]string{"reason": reason}})
				}
				imported := func() {
					f.save(t, 2, "downloadFolderImported", title, map[string]any{"data": map[string]string{"importedPath": title.Files[0].Path}})
				}
				if order == "delete first" {
					deleted()
					imported()
				} else {
					imported()
					deleted()
				}
				f.dispatch(t)
				f.now = f.now.Add(time.Hour)
				require.NoError(t, f.service.Pass(t.Context(), f.now))
				want, refreshes := store.ConfirmationConfirmed, 1
				if reason == "Manual" {
					want, refreshes = store.ConfirmationRetry, 2
				}
				require.Equal(t, want, f.records(t)[0].State)
				require.Equal(t, refreshes, f.refreshCount())
			})
		}
	}
}
