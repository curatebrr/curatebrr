// SPDX-License-Identifier: GPL-2.0-or-later

package discord_test

import (
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf16"

	"github.com/stretchr/testify/require"

	"github.com/curatebrr/curatebrr/internal/discord"
)

func TestPublicURLLinksSurviveDiscordContentLimits(t *testing.T) {
	for _, publicURL := range []string{"https://curatebrr.example/", "https://box.example/apps/curatebrr", "https://" + strings.Repeat("curatebrr.", 24) + "example"} {
		t.Run(publicURL, func(t *testing.T) {
			e := fakeDiscord(t)
			db := openStore(t, filepath.Join(t.TempDir(), "curatebrr.db"))
			c := saveDiscord(t, db, e.server.URL+"/api/webhooks/curatebrr/secret", "")
			n := discord.New(db, c.ID, nil, discord.WithPublicURL(publicURL))
			server := discord.MediaServer{ID: "silo", Name: strings.Repeat("server", 1000)}
			require.NoError(t, n.Mismatch(t.Context(), discord.Mismatch{
				TitleKey: "single", Server: server, Title: strings.Repeat("😀", 3000),
				Expected: strings.Repeat("😀", 3000), Seen: strings.Repeat("é", 3000),
			}))
			pass := make([]discord.Mismatch, 11)
			for i := range pass {
				pass[i] = discord.Mismatch{TitleKey: fmt.Sprintf("fold-%02d", i), Server: server,
					Title: fmt.Sprintf("title-%02d %s", i, strings.Repeat("😀", 3000))}
			}
			require.NoError(t, n.Mismatches(t.Context(), pass))
			summary := discord.Summary{Server: server, Titles: 24, Mismatches: 24}
			for i := range 24 {
				summary.Examples = append(summary.Examples, fmt.Sprintf("example-%02d %s", i, strings.Repeat("😀", 3000)))
			}
			require.NoError(t, n.FirstRun(t.Context(), summary))
			messages := e.messages()
			require.Len(t, messages, 3)
			pointer := "[See the Mismatches screen](" + strings.TrimRight(publicURL, "/") + "/mismatches)"
			for _, content := range messages {
				require.LessOrEqual(t, len(utf16.Encode([]rune(content))), 2000)
				require.True(t, strings.HasSuffix(content, pointer), content)
				require.Equal(t, 1, strings.Count(content, pointer))
			}
		})
	}
}
