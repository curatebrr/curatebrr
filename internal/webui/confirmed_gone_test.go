// SPDX-License-Identifier: GPL-2.0-or-later

package webui_test

import (
	"testing"
	"time"

	"github.com/curatebrr/curatebrr/internal/store"
)

func TestConfirmedFileGoneFromBothSides(t *testing.T) {
	for _, kind := range []string{"silo", "plex"} {
		for _, reportOnly := range []bool{false, true} {
			t.Run(kind+map[bool]string{false: " normal", true: " report only"}[reportOnly], func(t *testing.T) {
				f := confirmed(t, kind)
				f.reportOnly(t, reportOnly)
				files := f.title.Files

				// One file remains on both sides, so the title is still confirmed.
				f.title.Files = files[:1]
				f.compare(t, time.Hour, confirmedOne)
				f.shows(t, "Confirmed")

				unreadable := f.title
				unreadable.Files, unreadable.FilesUnavailable = nil, true
				f.save(t, 2*time.Hour, store.CompareSource{Titles: []store.ArrTitle{unreadable}}, nil)
				f.shows(t, "Confirmed")

				f.title.Files = nil
				for i := range 2 {
					f.compare(t, time.Duration(3+i)*time.Hour)
					f.shows(t, "Unknown")
					f.logs(t, true)
					f.idle(t)
				}

				f.title.Files = files
				f.compare(t, 5*time.Hour, confirmedOne, confirmedTwo)
				f.shows(t, "Confirmed")
				f.logs(t, true)
				f.idle(t)
			})
		}
	}
}

func TestUnmeasuredPlexConfirmationFollowsCatalog(t *testing.T) {
	f := delivered(t, "plex", func(r *store.RefreshConfirmation, at time.Time) {
		r.Seen = []store.ArrFile{{Path: confirmedOne}, {Path: confirmedTwo}}
		r.State, r.FinishedAt = store.ConfirmationConfirmed, at
	})
	files := f.title.Files
	for hour := 0; hour < 4; hour += 2 {
		f.title.Files = files
		f.compare(t, time.Duration(hour+1)*time.Hour, confirmedOne, confirmedTwo)
		f.shows(t, "Confirmed")
		f.title.Files = nil
		f.compare(t, time.Duration(hour+2)*time.Hour)
		f.shows(t, "Unknown")
		f.idle(t)
	}
}
