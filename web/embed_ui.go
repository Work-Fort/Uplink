// SPDX-License-Identifier: Apache-2.0

//go:build ui

// Package web holds the web UI, a module that Scope loads.
package web

import (
	"embed"
	"io/fs"
)

//go:embed all:dist
var dist embed.FS

// Files are what `mise run web:build` built.
func Files() fs.FS {
	files, err := fs.Sub(dist, "dist")
	if err != nil {
		panic(err) // the name is a valid one
	}
	return files
}
