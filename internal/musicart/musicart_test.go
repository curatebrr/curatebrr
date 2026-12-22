// SPDX-License-Identifier: GPL-2.0-or-later

package musicart

import (
	"bytes"
	"context"
	"errors"
	"image"
	"image/jpeg"
	"image/png"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/rs/zerolog"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type transport func(*http.Request) (*http.Response, error)

func (f transport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func picture(t *testing.T, width int) []byte {
	t.Helper()
	var buf bytes.Buffer
	require.NoError(t, png.Encode(&buf, image.NewGray(image.Rect(0, 0, width, 2))))
	return buf.Bytes()
}

func response(body []byte) *http.Response {
	return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Body: io.NopCloser(bytes.NewReader(body))}
}

func redirect(address string) *http.Response {
	r := response(nil)
	r.StatusCode = http.StatusTemporaryRedirect
	r.Header.Set("Location", address)
	return r
}

func TestMusicProviders(t *testing.T) {
	const (
		plex      = "http://plex.invalid:32400/library/metadata/34/thumb"
		artist    = "1cc48718-a3a3-4480-bbb7-6ff836d5a7a5"
		group     = "cd32881d-aaf8-4132-bee0-023fbaef0435"
		edition   = "6b9203b6-4bd3-46ba-833e-e12745c0667d"
		fanart    = "https://webservice.fanart.tv/v3.2/music/" + artist
		portrait  = "https://assets.fanart.tv/fanart/music/" + artist + "/artistthumb/photo.jpg"
		cover     = "https://coverartarchive.org/release-group/" + group + "/front-500"
		asRelease = "https://coverartarchive.org/release/" + group + "/front-500"
		exact     = "https://coverartarchive.org/release/" + edition + "/front-500"
		mirror    = "https://ia123.us.archive.org/download/mbid-" + edition + "/cover.jpg"
		lidarr    = "https://images.theaudiodb.com/images/media/artist/thumb/local.jpg"
	)
	art := picture(t, 3)
	var padded bytes.Buffer
	require.NoError(t, jpeg.Encode(&padded, image.NewGray(image.Rect(0, 0, 8, 8)), nil))
	padded.WriteByte(0)
	const resized = "http://plex.invalid:32400/photo/:/transcode?height=500&url=%2Flibrary%2Fmetadata%2F34%2Fthumb&width=500"
	unexpected := func(context.Context) string { t.Error("unexpected Lidarr read"); return "" }
	for _, tt := range []struct {
		name     string
		key      string
		src      Sources
		requests []string
		replies  []*http.Response
		want     []byte
	}{
		{
			name: "Plex succeeds without external lookups", key: "project",
			src:      Sources{PlexURL: plex, PlexToken: "plex-key", Fallback: func(ctx context.Context) Sources { unexpected(ctx); return Sources{} }},
			requests: []string{plex}, replies: []*http.Response{response(art)},
		},
		{
			name:     "Plex resizes an oversized original before outside lookups",
			src:      Sources{PlexURL: plex, PlexToken: "plex-key", Lidarr: unexpected},
			requests: []string{plex, resized}, replies: []*http.Response{response(make([]byte, (2<<20)+1)), response(art)},
		},
		{
			name:     "Plex JPEG with trailing padding",
			src:      Sources{PlexURL: plex, PlexToken: "plex-key", Lidarr: unexpected},
			requests: []string{plex}, replies: []*http.Response{response(padded.Bytes())}, want: padded.Bytes(),
		},
		{
			name: "Plex redirect refused and Fanart key stays on API", key: "project",
			src:      Sources{PlexURL: plex, PlexToken: "plex-key", Fallback: func(context.Context) Sources { return Sources{ArtistID: artist, Lidarr: unexpected} }},
			requests: []string{plex, fanart, portrait}, replies: []*http.Response{
				redirect("https://archive.org/"),
				response([]byte(`{"artistthumb":[{"url":"http://127.0.0.1/"},{"url":"` + portrait + `"}]}`)),
				response(art),
			},
		},
		{
			name:     "edition before release group and HTTPS archive mirror",
			src:      Sources{ReleaseID: edition, ReleaseGroupID: group, Lidarr: unexpected},
			requests: []string{exact, mirror}, replies: []*http.Response{redirect(mirror), response(art)},
		},
		{
			name: "broken edition redirects fall through to release group", key: "project",
			src:      Sources{ReleaseID: edition, ReleaseGroupID: group, Lidarr: unexpected},
			requests: []string{exact, cover}, replies: []*http.Response{redirect("https://archive.org.example.com/"), response(art)},
		},
		{
			name:     "Plex album GUID is a release group",
			src:      Sources{PlexAlbumIDs: []string{group}, Lidarr: unexpected},
			requests: []string{asRelease, cover}, replies: []*http.Response{response(nil), response(art)},
		},
		{
			name:     "Plex supplies a group and an edition",
			src:      Sources{PlexAlbumIDs: []string{group, edition}, Lidarr: unexpected},
			requests: []string{asRelease, exact}, replies: []*http.Response{response(nil), response(art)},
		},
		{
			name:     "missing project key still uses Lidarr artist thumb",
			src:      Sources{ArtistID: artist, Lidarr: func(context.Context) string { return lidarr }},
			requests: []string{lidarr}, replies: []*http.Response{response(art)},
		},
		{
			name: "only complete bounded images qualify", key: "project",
			src:      Sources{PlexURL: plex, PlexToken: "plex-key", ReleaseID: edition, ReleaseGroupID: group, LidarrURL: lidarr},
			requests: []string{plex, exact, cover, lidarr}, replies: []*http.Response{
				response(art[:len(art)-1]), response([]byte("<html>error</html>")), response(make([]byte, (2<<20)+1)), response(art),
			},
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			s := New("", tt.key, zerolog.Nop())
			var calls []string
			s.client.Transport = transport(func(r *http.Request) (*http.Response, error) {
				address := r.URL.String()
				calls = append(calls, address)
				assert.Equal(t, http.MethodGet, r.Method)
				assert.Equal(t, map[string]string{plex: "plex-key", resized: "plex-key"}[address], r.Header.Get("X-Plex-Token"))
				assert.Equal(t, map[string]string{fanart: "project"}[address], r.Header.Get("api-key"))
				if !assert.LessOrEqual(t, len(calls), len(tt.replies)) {
					return nil, errors.New("unexpected provider call")
				}
				return tt.replies[len(calls)-1], nil
			})
			body, err := s.Image(t.Context(), "test", func(context.Context) Sources { return tt.src })
			require.NoError(t, err)
			require.Equal(t, tt.requests, calls)
			want := tt.want
			if want == nil {
				want = art
			}
			require.Equal(t, want, body)
		})
	}
}

func TestRejectUntrustedURLs(t *testing.T) {
	s := New(t.TempDir(), "project", zerolog.Nop())
	s.client.Transport = transport(func(*http.Request) (*http.Response, error) {
		t.Error("unexpected request")
		return nil, nil
	})
	for _, value := range []string{"http://localhost/a", "https://assets.fanart.tv.example.com/x", "https://user:pass@assets.fanart.tv/x", "https://images.theaudiodb.com:8000/a", "https://assets.fanart.tv/x?apikey=x"} {
		_, err := s.Image(t.Context(), "test", func(context.Context) Sources {
			return Sources{ArtistID: "../../movies", LidarrURL: value}
		})
		require.Error(t, err)
	}
}

func TestCacheSurvivesRestartAndOutage(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		dir := filepath.Join(t.TempDir(), "art")
		const key = "../artist/one"
		first, second := picture(t, 1), picture(t, 2)
		var logs bytes.Buffer
		var served []byte
		load := func() []byte {
			s := New(dir, "", zerolog.New(&logs))
			s.client.Transport = transport(func(*http.Request) (*http.Response, error) {
				if served == nil {
					return nil, errors.New("private provider error")
				}
				return response(served), nil
			})
			result, err := s.Image(t.Context(), key, func(context.Context) Sources { return Sources{PlexURL: "http://plex.invalid/thumb"} })
			require.NoError(t, err)
			synctest.Wait()
			return result
		}
		served = first
		require.Equal(t, first, load())
		files, err := os.ReadDir(dir)
		require.NoError(t, err)
		require.Len(t, files, 1)
		path := filepath.Join(dir, files[0].Name())
		served = second
		require.Equal(t, first, load())
		old := time.Now().Add(-24 * time.Hour)
		require.NoError(t, os.Chtimes(path, old, old))
		served = nil
		require.Equal(t, first, load())
		require.NotContains(t, logs.String(), "private provider error")
		served = second
		require.Equal(t, first, load())
		require.Equal(t, second, load())
		require.NoError(t, os.WriteFile(path, []byte("broken"), 0o600))
		served = first
		require.Equal(t, first, load())
		require.NoError(t, os.Chtimes(path, old, old))
		s := New(dir, "", zerolog.Nop())
		conflict := func(context.Context) Sources { return Sources{Ambiguous: true} }
		_, err = s.Image(t.Context(), key, conflict)
		require.NoError(t, err)
		synctest.Wait()
		_, err = s.Image(t.Context(), key, conflict)
		require.Error(t, err)
	})
}

func TestCachedCoverDoesNotWaitOnProvider(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := New(t.TempDir(), "", zerolog.Nop())
		art := picture(t, 1)
		s.client.Transport = transport(func(*http.Request) (*http.Response, error) { return response(art), nil })
		_, err := s.Image(t.Context(), "album", func(context.Context) Sources { return Sources{PlexURL: "http://plex.invalid/thumb"} })
		require.NoError(t, err)
		files, err := os.ReadDir(s.dir)
		require.NoError(t, err)
		require.Len(t, files, 1)
		old := time.Now().Add(-4 * time.Hour)
		require.NoError(t, os.Chtimes(filepath.Join(s.dir, files[0].Name()), old, old))
		var calls atomic.Int32
		stopped := make(chan error, 2)
		start := time.Now()
		for range 2 {
			got, err := s.Image(t.Context(), "album", func(ctx context.Context) Sources {
				calls.Add(1)
				<-ctx.Done()
				stopped <- ctx.Err()
				return Sources{}
			})
			require.NoError(t, err)
			require.Equal(t, art, got)
			require.Equal(t, start, time.Now())
		}
		synctest.Wait()
		require.Equal(t, int32(1), calls.Load())
		require.ErrorIs(t, <-stopped, context.DeadlineExceeded)
		s.lookups.Wait()

		// A browser leaving must not stop a stale refresh. Shutdown must.
		caller, cancel := context.WithCancel(t.Context())
		got, err := s.Image(caller, "album", func(ctx context.Context) Sources {
			<-ctx.Done()
			stopped <- ctx.Err()
			return Sources{}
		})
		require.NoError(t, err)
		require.Equal(t, art, got)
		cancel()
		synctest.Wait()
		require.Empty(t, stopped)
		s.StopImages()
		require.ErrorIs(t, <-stopped, context.Canceled)
	})
}

func TestConcurrentReadersShareOneLookup(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := New("", "", zerolog.Nop())
		art := picture(t, 1)
		s.client.Transport = transport(func(*http.Request) (*http.Response, error) { return response(art), nil })
		var calls atomic.Int32
		release := make(chan struct{})
		results := make(chan []byte, 2)
		for range 2 {
			go func() {
				data, err := s.Image(t.Context(), "album", func(context.Context) Sources {
					calls.Add(1)
					<-release
					return Sources{PlexURL: "http://plex.invalid/thumb"}
				})
				if err != nil {
					t.Error(err)
				}
				results <- data
			}()
		}
		synctest.Wait()
		close(release)
		require.Equal(t, art, <-results)
		require.Equal(t, art, <-results)
		require.Equal(t, int32(1), calls.Load())
	})
}

func TestCancelOnlyAbandonedLookup(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := New("", "", zerolog.Nop())
		stopped, release := make(chan struct{}), make(chan struct{})
		done := make(chan error, 2)
		load := func(ctx context.Context) {
			_, err := s.Image(ctx, "artist", func(shared context.Context) Sources {
				<-shared.Done()
				close(stopped)
				<-release
				return Sources{}
			})
			done <- err
		}
		first, cancelFirst := context.WithCancel(t.Context())
		go load(first)
		synctest.Wait()
		last, cancelLast := context.WithCancel(t.Context())
		go load(last)
		synctest.Wait()
		cancelFirst()
		require.ErrorIs(t, <-done, context.Canceled)
		synctest.Wait()
		select {
		case <-stopped:
			t.Fatal("one reader still needs the artwork")
		default:
		}
		cancelLast()
		require.ErrorIs(t, <-done, context.Canceled)
		<-stopped
		joined := make(chan struct{})
		go func() { s.StopImages(); close(joined) }()
		synctest.Wait()
		select {
		case <-joined:
			t.Error("abandoned lookup still running")
		default:
		}
		close(release)
		<-joined
	})
}

func TestOptOutBetweenCoverAndRedirect(t *testing.T) {
	s := New(t.TempDir(), "", zerolog.Nop())
	var calls []string
	enabled := true
	s.client.Transport = transport(func(r *http.Request) (*http.Response, error) {
		calls = append(calls, r.URL.Host)
		enabled = false
		return redirect("https://archive.org/cover.jpg"), nil
	})
	_, err := s.Image(t.Context(), "album", func(context.Context) Sources {
		return Sources{
			ReleaseGroupID: "cd32881d-aaf8-4132-bee0-023fbaef0435",
			Allow:          func(*http.Request) bool { return enabled },
		}
	})
	require.Error(t, err)
	require.Equal(t, []string{"coverartarchive.org"}, calls)
}
