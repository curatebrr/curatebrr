// SPDX-License-Identifier: GPL-2.0-or-later

package webui

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type source struct{ issued []chan struct{} }

func (s *source) next() <-chan struct{} {
	ch := make(chan struct{})
	s.issued = append(s.issued, ch)
	return ch
}

func (s *source) fire() { close(s.issued[len(s.issued)-1]) }

func TestFeedSendsEveryChangeThatLandedTogether(t *testing.T) {
	for _, tc := range []struct {
		name        string
		ui, streams bool
		live        bool
		want        string
	}{
		{"UI change", true, false, true, "data: {}\n\n"},
		{"stream change", false, true, true, "event: streams\ndata: {}\n\n"},
		{"both at once, as when a poll writes while streams change", true, true, true, "data: {}\n\nevent: streams\ndata: {}\n\n"},
		{"no live streams", true, false, false, "data: {}\n\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var ui, streams source
			f := feed{ui: ui.next}
			if tc.live {
				f.streams = streams.next
			}
			f.subscribe()
			if tc.ui {
				ui.fire()
			}
			if tc.streams {
				streams.fire()
			}
			require.Equal(t, tc.want, f.ready())
		})
	}
}

func TestFeedKeepsAStreamChannelUntilItFires(t *testing.T) {
	var ui, streams source
	f := feed{ui: ui.next, streams: streams.next}
	f.subscribe()

	ui.fire()
	require.Equal(t, "data: {}\n\n", f.ready())
	close(streams.issued[0])

	assert.Len(t, streams.issued, 1, "the stream channel that has not fired is kept")
	assert.Equal(t, "event: streams\ndata: {}\n\n", f.ready(), "the stream change is still sent")
}
