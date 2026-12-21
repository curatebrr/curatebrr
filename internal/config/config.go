// SPDX-License-Identifier: GPL-2.0-or-later

// Package config loads the server settings and generates the initial config file.
package config

import (
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
	_ "time/tzdata" // The minimal runtime image has no system time-zone database.

	"github.com/rs/zerolog"
	"github.com/spf13/viper"
)

// Config holds operator-supplied application settings.
type Config struct {
	FanartAPIKey          string        `mapstructure:"fanartAPIKey"`
	TMDBAPIKey            string        `mapstructure:"tmdbAPIKey"`
	Host                  string        `mapstructure:"host"`
	Port                  int           `mapstructure:"port"`
	LogPath               string        `mapstructure:"logPath"`
	LogLevel              string        `mapstructure:"logLevel"`
	SecureCookie          bool          `mapstructure:"secureCookie"`
	BaseURL               string        `mapstructure:"baseUrl"`
	PublicURL             string        `mapstructure:"publicURL"`
	Dir                   string        `mapstructure:"-"`
	WatchPlexPollInterval time.Duration `mapstructure:"watchPlexPollInterval"`
	WatchPollInterval     time.Duration `mapstructure:"watchPollInterval"`
	ArrPollInterval       time.Duration `mapstructure:"arrPollInterval"`
	RefreshQuietPeriod    time.Duration `mapstructure:"refreshQuietPeriod"`
	AnchorPath            string        `mapstructure:"anchorPath"`
	PassInterval          time.Duration `mapstructure:"passInterval"`
	CompareTime           string        `mapstructure:"compareTime"`
	TimeZone              string        `mapstructure:"timeZone"`
}

const defaultConfig = `# curatebrr server settings. Connections are configured in the web UI.
# Address to listen on. Docker overrides this with CURATEBRR__HOST=0.0.0.0.
host = "127.0.0.1"
# HTTP port. Override with CURATEBRR__PORT.
port = 7477
# Optional rotating log file. Empty writes JSON logs to standard output.
# Override with CURATEBRR__LOG_PATH.
logPath = ""
# Log level: ERROR, WARN, INFO, DEBUG or TRACE. Override with CURATEBRR__LOG_LEVEL.
logLevel = "INFO"
# Require HTTPS for the session cookie. Enable when serving behind HTTPS.
# Override with CURATEBRR__SECURE_COOKIE.
secureCookie = false
# Public browser URL when behind a reverse proxy, e.g. https://curatebrr.example.
# Override with CURATEBRR__PUBLIC_URL. Empty uses the incoming request origin.
publicURL = ""
# Serve the app at this path, e.g. /curatebrr/. Override with CURATEBRR__BASE_URL.
baseUrl = "/"
# Safety poll for dropped Radarr/Sonarr webhooks. Webhooks also request a poll.
# Override with CURATEBRR__ARR_POLL_INTERVAL.
arrPollInterval = "15m"
# Read Silo playback history. Override with CURATEBRR__WATCH_POLL_INTERVAL.
watchPollInterval = "5m"
# Record Plex streams. Override with CURATEBRR__WATCH_PLEX_POLL_INTERVAL.
watchPlexPollInterval = "10s"
# Wait for this much inactivity in a folder before its targeted refresh.
# Override with CURATEBRR__REFRESH_QUIET_PERIOD.
refreshQuietPeriod = "2m"
# Confirmation passes. Each refresh and retry gets at least one hour to settle.
# Override with CURATEBRR__PASS_INTERVAL.
passInterval = "1h"
# Daily catalog compare, outside the 02:00-05:00 local scan window.
# Override with CURATEBRR__COMPARE_TIME and CURATEBRR__TIME_ZONE.
compareTime = "06:00"
timeZone = "Local"
# Optional absolute path to a shared storage anchor. Empty disables the check.
# A missing anchor or a timeout holds refreshes. Override with CURATEBRR__ANCHOR_PATH.
anchorPath = ""
`

// Load creates a commented config on first run without overwriting an existing file.
// An explicit directory wins over XDG_CONFIG_HOME, then ~/.config/curatebrr.
func Load(dir string) (Config, error) {
	return load(dir, true)
}

// LoadExisting reads settings for health probes without creating files or directories.
// It resolves the directory and environment overrides in the same way as Load.
func LoadExisting(dir string) (Config, error) {
	return load(dir, false)
}

func load(dir string, create bool) (Config, error) {
	if dir == "" {
		base := os.Getenv("XDG_CONFIG_HOME")
		if base == "/config" {
			dir = base
		} else {
			if base == "" {
				home, err := os.UserHomeDir()
				if err != nil {
					return Config{}, fmt.Errorf("resolve config directory: %w", err)
				}
				base = filepath.Join(home, ".config")
			}
			dir = filepath.Join(base, "curatebrr")
		}
	}
	path := filepath.Join(dir, "config.toml")
	if create {
		if err := os.MkdirAll(dir, 0o700); err != nil { //nolint:gosec // The operator selects the local configuration directory.
			return Config{}, fmt.Errorf("create config directory: %w", err)
		}
		if err := generate(path); err != nil {
			return Config{}, err
		}
	}
	v := viper.New()
	v.SetConfigFile(path)
	v.SetDefault("host", "127.0.0.1")
	v.SetDefault("port", 7477)
	v.SetDefault("logPath", "")
	v.SetDefault("logLevel", "INFO")
	v.SetDefault("secureCookie", false)
	v.SetDefault("publicURL", "")
	v.SetDefault("baseUrl", "/")
	v.SetDefault("tmdbAPIKey", projectTMDBKey)
	v.SetDefault("fanartAPIKey", projectFanartKey)
	v.SetDefault("arrPollInterval", "15m")
	v.SetDefault("watchPollInterval", "5m")
	v.SetDefault("watchPlexPollInterval", "10s")
	v.SetDefault("refreshQuietPeriod", "2m")
	v.SetDefault("passInterval", "1h")
	v.SetDefault("compareTime", "06:00")
	v.SetDefault("timeZone", "Local")
	v.SetDefault("anchorPath", "")
	v.AllowEmptyEnv(true)
	for key, env := range map[string]string{ //nolint:gosec // These are environment variable names, not credential values.
		"host": "CURATEBRR__HOST", "port": "CURATEBRR__PORT", "logPath": "CURATEBRR__LOG_PATH",
		"logLevel":              "CURATEBRR__LOG_LEVEL",
		"secureCookie":          "CURATEBRR__SECURE_COOKIE",
		"publicURL":             "CURATEBRR__PUBLIC_URL",
		"baseUrl":               "CURATEBRR__BASE_URL",
		"arrPollInterval":       "CURATEBRR__ARR_POLL_INTERVAL",
		"watchPollInterval":     "CURATEBRR__WATCH_POLL_INTERVAL",
		"watchPlexPollInterval": "CURATEBRR__WATCH_PLEX_POLL_INTERVAL",
		"refreshQuietPeriod":    "CURATEBRR__REFRESH_QUIET_PERIOD",
		"passInterval":          "CURATEBRR__PASS_INTERVAL",
		"compareTime":           "CURATEBRR__COMPARE_TIME",
		"timeZone":              "CURATEBRR__TIME_ZONE",
		"anchorPath":            "CURATEBRR__ANCHOR_PATH",
		"tmdbAPIKey":            "CURATEBRR__TMDB_API_KEY",
		"fanartAPIKey":          "CURATEBRR__FANART_API_KEY",
	} {
		if err := v.BindEnv(key, env); err != nil {
			return Config{}, fmt.Errorf("bind config environment: %w", err)
		}
	}
	if err := v.ReadInConfig(); err != nil {
		return Config{}, fmt.Errorf("read config: %w", err)
	}
	for _, key := range []string{"host", "port"} {
		if v.GetString(key) == "" {
			return Config{}, fmt.Errorf("invalid %s %q: must not be empty", key, v.GetString(key))
		}
	}
	var cfg Config
	if err := v.Unmarshal(&cfg); err != nil {
		return Config{}, fmt.Errorf("decode config: %w", err)
	}
	if cfg.Port < 1 || cfg.Port > 65535 {
		return Config{}, fmt.Errorf("invalid port %d: must be between 1 and 65535", cfg.Port)
	}
	if _, err := ParseLogLevel(cfg.LogLevel); err != nil {
		return Config{}, err
	}
	if cfg.WatchPlexPollInterval <= 0 {
		return Config{}, errors.New("invalid watchPlexPollInterval: duration must be positive")
	}
	if cfg.WatchPollInterval <= 0 {
		return Config{}, errors.New("invalid watchPollInterval: duration must be positive")
	}
	if cfg.ArrPollInterval <= 0 {
		return Config{}, fmt.Errorf("invalid arrPollInterval %q: duration must be positive", cfg.ArrPollInterval)
	}
	if cfg.RefreshQuietPeriod <= 0 {
		return Config{}, fmt.Errorf("invalid refreshQuietPeriod %q: duration must be positive", cfg.RefreshQuietPeriod)
	}
	if cfg.PassInterval <= 0 {
		return Config{}, fmt.Errorf("invalid passInterval %q: duration must be positive", cfg.PassInterval)
	}
	clock, err := time.Parse("15:04", cfg.CompareTime)
	if err != nil || (clock.Hour() >= 2 && clock.Hour() < 5) {
		return Config{}, errors.New("invalid compareTime: use HH:MM outside 02:00-05:00")
	}
	if _, err := time.LoadLocation(cfg.TimeZone); err != nil || cfg.TimeZone == "" {
		return Config{}, errors.New("invalid timeZone: use Local or an IANA time zone")
	}
	if cfg.AnchorPath != "" && !filepath.IsAbs(cfg.AnchorPath) {
		return Config{}, errors.New("invalid anchorPath: use an absolute path or leave it empty")
	}
	cfg.BaseURL = strings.TrimRight(strings.TrimSpace(cfg.BaseURL), "/") + "/"
	if !strings.HasPrefix(cfg.BaseURL, "/") {
		cfg.BaseURL = "/" + cfg.BaseURL
	}
	if !basePath.MatchString(cfg.BaseURL) || strings.Contains(cfg.BaseURL, "/./") || strings.Contains(cfg.BaseURL, "/../") {
		return Config{}, errors.New("invalid baseUrl: use a path such as /curatebrr/ without empty or dot segments")
	}
	if cfg.PublicURL != "" {
		u, err := url.Parse(cfg.PublicURL)
		if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Hostname() == "" || u.User != nil ||
			(u.Path != "" && u.Path != "/") || u.RawQuery != "" || u.ForceQuery || strings.Contains(cfg.PublicURL, "#") || u.RawPath != "" {
			return Config{}, errors.New("invalid publicURL: use an absolute HTTP or HTTPS origin without credentials, query or fragment")
		}
	}
	cfg.Dir = dir
	return cfg, nil
}

var basePath = regexp.MustCompile(`^/([A-Za-z0-9._~-]+/)*$`)

// AppURL includes the mount path for links shared outside the application.
func (c Config) AppURL() string {
	if c.PublicURL == "" {
		return ""
	}
	return strings.TrimSuffix(c.PublicURL, "/") + strings.TrimSuffix(c.BaseURL, "/")
}

// ParseLogLevel reads qui's log level names, ignoring case.
func ParseLogLevel(name string) (zerolog.Level, error) {
	switch strings.ToUpper(name) {
	case "ERROR":
		return zerolog.ErrorLevel, nil
	case "WARN":
		return zerolog.WarnLevel, nil
	case "INFO":
		return zerolog.InfoLevel, nil
	case "DEBUG":
		return zerolog.DebugLevel, nil
	case "TRACE":
		return zerolog.TraceLevel, nil
	}
	return zerolog.NoLevel, fmt.Errorf("invalid logLevel %q: use ERROR, WARN, INFO, DEBUG or TRACE", name)
}

func generate(path string) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600) //nolint:gosec // The operator selects this local config path; exclusive creation preserves existing files.
	if errors.Is(err, os.ErrExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("create config: %w", err)
	}
	_, writeErr := f.WriteString(defaultConfig)
	closeErr := f.Close()
	if err := errors.Join(writeErr, closeErr); err != nil {
		return fmt.Errorf("write config: %w", err)
	}
	return nil
}
