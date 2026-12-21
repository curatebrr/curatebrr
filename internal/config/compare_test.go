// SPDX-License-Identifier: GPL-2.0-or-later

package config

import (
	"os"
	"path/filepath"
	"testing"
)

func TestCompareSettings(t *testing.T) {
	for _, tc := range []struct {
		name, settings string
		valid          bool
	}{
		{"default", "", true},
		{"iana", `compareTime = "05:00"
timeZone = "America/New_York"`, true},
		{"window", `compareTime = "02:00"`, false},
		{"end", `compareTime = "04:59"`, false},
		{"badclock", `compareTime = "6am"`, false},
		{"badzone", `timeZone = "Not/AZone"`, false},
		{"emptyzone", `timeZone = ""`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			if err := os.WriteFile(filepath.Join(dir, "config.toml"), []byte(tc.settings), 0600); err != nil {
				t.Fatal(err)
			}
			cfg, err := Load(dir)
			if (err == nil) != tc.valid {
				t.Fatalf("valid %t config %#v err %v", tc.valid, cfg, err)
			}
			if tc.name == "default" && (cfg.CompareTime != "06:00" || cfg.TimeZone != "Local") {
				t.Fatalf("defaults %#v", cfg)
			}
		})
	}
}
