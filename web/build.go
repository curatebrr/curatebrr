// SPDX-License-Identifier: GPL-2.0-or-later

// Package web embeds the frontend built by Vite.
package web

import (
	"embed"
	"io/fs"
)

//go:embed all:dist
var dist embed.FS

func Assets() (fs.FS, error) { return fs.Sub(dist, "dist") }
