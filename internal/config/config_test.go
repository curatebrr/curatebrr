// SPDX-License-Identifier: GPL-2.0-or-later

package config

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/rs/zerolog"
	"github.com/spf13/viper"
	"github.com/stretchr/testify/require"
)

func TestLoadGeneratesConfigAndPreservesEdits(t *testing.T) {
	dir := t.TempDir()
	cfg, err := Load(dir)
	require.NoError(t, err)
	require.Equal(t, "127.0.0.1", cfg.Host)
	require.Equal(t, 7477, cfg.Port)
	level, err := ParseLogLevel(cfg.LogLevel)
	require.NoError(t, err)
	require.Equal(t, zerolog.InfoLevel, level)
	path := filepath.Join(dir, "config.toml")
	generated := viper.New()
	generated.SetConfigFile(path)
	require.NoError(t, generated.ReadInConfig())
	require.Empty(t, generated.GetString("anchorPath"))
	require.Equal(t, cfg.Port, generated.GetInt("port"), "the generated file records the defaults")
	edited := "# keep my settings\nhost = 'localhost'\nport = 8181\nlogPath = ''\n"
	require.NoError(t, os.WriteFile(path, []byte(edited), 0o600))
	cfg, err = Load(dir)
	require.NoError(t, err)
	require.Equal(t, 8181, cfg.Port)
	content, err := os.ReadFile(path) //nolint:gosec // The test reads its own temporary config file.
	require.NoError(t, err)
	require.Equal(t, edited, string(content))
}

func TestLoadEnvironmentOverrides(t *testing.T) {
	t.Setenv("CURATEBRR__HOST", "0.0.0.0")
	t.Setenv("CURATEBRR__PORT", "8182")
	t.Setenv("CURATEBRR__FANART_API_KEY", "artwork-key")
	t.Setenv("CURATEBRR__LOG_PATH", "/tmp/curatebrr-test.log")
	t.Setenv("CURATEBRR__SECURE_COOKIE", "true")
	cfg, err := Load(t.TempDir())
	require.NoError(t, err)
	require.Equal(t, "0.0.0.0", cfg.Host)
	require.Equal(t, 8182, cfg.Port)
	require.Equal(t, "artwork-key", cfg.FanartAPIKey)
	require.Equal(t, "/tmp/curatebrr-test.log", cfg.LogPath)
	require.True(t, cfg.SecureCookie)
}

func TestAnchorPathSettings(t *testing.T) {
	t.Setenv("CURATEBRR__ANCHOR_PATH", "")
	require.NoError(t, os.Unsetenv("CURATEBRR__ANCHOR_PATH"))
	for _, tc := range []struct {
		name, settings, want string
	}{
		{"omitted", "", ""},
		{"disabled", `anchorPath = ""`, ""},
		{"configured", `anchorPath = "/storage/ready"`, "/storage/ready"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			require.NoError(t, os.WriteFile(filepath.Join(dir, "config.toml"), []byte(tc.settings), 0o600))
			cfg, err := Load(dir)
			require.NoError(t, err)
			require.Equal(t, tc.want, cfg.AnchorPath)

			for _, path := range []string{"/media/ready", ""} {
				t.Setenv("CURATEBRR__ANCHOR_PATH", path)
				cfg, err = LoadExisting(dir)
				require.NoError(t, err)
				require.Equal(t, path, cfg.AnchorPath)
			}
		})
	}
}

func TestAnchorPathRejectsRelativePath(t *testing.T) {
	t.Setenv("CURATEBRR__ANCHOR_PATH", "storage/ready")
	_, err := Load(t.TempDir())
	require.ErrorContains(t, err, "anchorPath")
}

func TestSecureCookieDefaultsAndFile(t *testing.T) {
	dir := t.TempDir()
	cfg, err := Load(dir)
	require.NoError(t, err)
	require.False(t, cfg.SecureCookie)
	require.NoError(t, os.WriteFile(filepath.Join(dir, "config.toml"), []byte("secureCookie = true\n"), 0o600))
	cfg, err = Load(dir)
	require.NoError(t, err)
	require.True(t, cfg.SecureCookie)
	t.Setenv("CURATEBRR__SECURE_COOKIE", "false")
	cfg, err = Load(dir)
	require.NoError(t, err)
	require.False(t, cfg.SecureCookie)
}

func TestLoadDefaultDirectory(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", dir)
	cfg, err := Load("")
	require.NoError(t, err)
	require.Equal(t, filepath.Join(dir, "curatebrr"), cfg.Dir)
	require.FileExists(t, filepath.Join(cfg.Dir, "config.toml"))
}

func TestLoadRejectsMalformedConfig(t *testing.T) {
	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "config.toml"), []byte("port = ["), 0o600))
	_, err := Load(dir)
	require.ErrorContains(t, err, "read config")
}

func TestLoadEmptyLogPathEnvironmentOverridesFile(t *testing.T) {
	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "config.toml"), []byte("logPath = '/x.log'\n"), 0o600))
	t.Setenv("CURATEBRR__LOG_PATH", "")
	cfg, err := Load(dir)
	require.NoError(t, err)
	require.Empty(t, cfg.LogPath)
}

func TestLoadRejectsInvalidPort(t *testing.T) {
	for _, port := range []string{"0", "65536"} {
		t.Run(port, func(t *testing.T) {
			t.Setenv("CURATEBRR__PORT", port)
			_, err := Load(t.TempDir())
			require.ErrorContains(t, err, "port")
		})
	}
}

func TestLoadRejectsNonpositiveDurations(t *testing.T) {
	for _, row := range []struct{ key, env string }{
		{"arrPollInterval", "CURATEBRR__ARR_POLL_INTERVAL"},
		{"watchPollInterval", "CURATEBRR__WATCH_POLL_INTERVAL"},
		{"watchPlexPollInterval", "CURATEBRR__WATCH_PLEX_POLL_INTERVAL"},
		{"refreshQuietPeriod", "CURATEBRR__REFRESH_QUIET_PERIOD"},
		{"passInterval", "CURATEBRR__PASS_INTERVAL"},
	} {
		for _, value := range []string{"0s", "-1m", "", "invalid"} {
			t.Run(row.key+"="+value, func(t *testing.T) {
				t.Setenv(row.env, value)
				_, err := Load(t.TempDir())
				require.ErrorContains(t, err, row.key)
			})
		}
	}
}

func TestLoadRejectsEmptyAddressEnvironment(t *testing.T) {
	for _, key := range []string{"HOST", "PORT"} {
		t.Run(key, func(t *testing.T) {
			t.Setenv("CURATEBRR__"+key, "")
			_, err := Load(t.TempDir())
			require.Error(t, err)
			require.Contains(t, err.Error(), "must not be empty")
		})
	}
}

func TestLoadExistingDoesNotCreateConfig(t *testing.T) {
	for _, missingDir := range []bool{false, true} {
		t.Run(fmt.Sprintf("missingDir=%t", missingDir), func(t *testing.T) {
			dir := t.TempDir()
			if missingDir {
				dir = filepath.Join(dir, "missing")
			}
			_, err := LoadExisting(dir)
			require.ErrorContains(t, err, "read config")
			require.ErrorIs(t, err, os.ErrNotExist)
			_, err = os.Stat(filepath.Join(dir, "config.toml"))
			require.ErrorIs(t, err, os.ErrNotExist)
			if missingDir {
				require.NoDirExists(t, dir)
			} else {
				entries, err := os.ReadDir(dir)
				require.NoError(t, err)
				require.Empty(t, entries)
			}
		})
	}
}

func TestLoadExistingUsesSameSettings(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	for _, dir := range []string{"", t.TempDir()} {
		t.Run(dir, func(t *testing.T) {
			cfg, err := Load(dir)
			require.NoError(t, err)
			require.NoError(t, os.WriteFile(filepath.Join(cfg.Dir, "config.toml"), []byte("host = 'localhost'\nport = 8181\nlogPath = '/x.log'\n"), 0o600))
			t.Setenv("CURATEBRR__PORT", "8182")
			t.Setenv("CURATEBRR__LOG_PATH", "")
			cfg, err = Load(dir)
			require.NoError(t, err)
			existing, err := LoadExisting(dir)
			require.NoError(t, err)
			require.Equal(t, cfg, existing)
		})
	}
}

func TestLogLevel(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("CURATEBRR__LOG_LEVEL", "debug")
	cfg, err := Load(dir)
	require.NoError(t, err)
	level, err := ParseLogLevel(cfg.LogLevel)
	require.NoError(t, err)
	require.Equal(t, zerolog.DebugLevel, level)
	for _, name := range []string{"", "verbose"} {
		t.Setenv("CURATEBRR__LOG_LEVEL", name)
		_, err = Load(dir)
		require.ErrorContains(t, err, "logLevel")
	}
}

func TestBaseURL(t *testing.T) {
	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "config.toml"), []byte("baseUrl = '/apps/curatebrr'\npublicURL = 'https://box.example/'\n"), 0o600))
	cfg, err := Load(dir)
	require.NoError(t, err)
	require.Equal(t, "/apps/curatebrr/", cfg.BaseURL)
	require.Equal(t, "https://box.example/apps/curatebrr", cfg.AppURL())
	t.Setenv("CURATEBRR__BASE_URL", " other/ ")
	t.Setenv("CURATEBRR__PUBLIC_URL", "")
	cfg, err = LoadExisting(dir)
	require.NoError(t, err)
	require.Equal(t, "/other/", cfg.BaseURL)
	require.Empty(t, cfg.AppURL())
	t.Setenv("CURATEBRR__BASE_URL", "")
	cfg, err = LoadExisting(dir)
	require.NoError(t, err)
	require.Equal(t, "/", cfg.BaseURL)
	for _, path := range []string{"https://elsewhere", "//host/", "/./", "/a/../b", "/a//b", "/%2f", "/app?q", "/app#x", `/app\foo`, `/"><script>`, "/a;b"} {
		t.Setenv("CURATEBRR__BASE_URL", path)
		_, err := LoadExisting(dir)
		require.ErrorContains(t, err, "baseUrl", path)
	}
}

func TestProjectKeys(t *testing.T) {
	tmdb, fanart := "", ""
	if os.Getenv("CURATEBRR_TEST_PROJECT_KEYS") == "1" {
		tmdb, fanart = "snapshotTMDB", "snapshotFanart"
	}
	for _, name := range []string{"CURATEBRR__TMDB_API_KEY", "CURATEBRR__FANART_API_KEY"} {
		t.Setenv(name, "")
		require.NoError(t, os.Unsetenv(name))
	}
	dir := t.TempDir()
	cfg, err := Load(dir)
	require.NoError(t, err)
	require.Equal(t, tmdb, cfg.TMDBAPIKey)
	require.Equal(t, fanart, cfg.FanartAPIKey)

	path := filepath.Join(dir, "config.toml")
	data, err := os.ReadFile(path) //nolint:gosec // The test reads its own temporary config file.
	require.NoError(t, err)
	require.NotContains(t, string(data), "snapshotTMDB")
	require.NotContains(t, string(data), "snapshotFanart")

	require.NoError(t, os.WriteFile(path, []byte("tmdbAPIKey = 'local'\nfanartAPIKey = ''\n"), 0o600))
	cfg, err = Load(dir)
	require.NoError(t, err)
	require.Equal(t, "local", cfg.TMDBAPIKey)
	require.Empty(t, cfg.FanartAPIKey)

	t.Setenv("CURATEBRR__TMDB_API_KEY", "")
	t.Setenv("CURATEBRR__FANART_API_KEY", "alternate")
	cfg, err = Load(dir)
	require.NoError(t, err)
	require.Empty(t, cfg.TMDBAPIKey)
	require.Equal(t, "alternate", cfg.FanartAPIKey)
}
