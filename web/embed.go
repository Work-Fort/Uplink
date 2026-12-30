// SPDX-License-Identifier: Apache-2.0

//go:build !ui

// Package web holds the web UI, a module that Scope loads. Without the "ui" tag
// it is a stub, so that Go alone can build and test the service. Releases have
// the tag: see `mise run build:release`.
package web

import (
	"embed"
	"io/fs"
)

//go:embed all:stub
var stub embed.FS

// Files are the files of the UI, rooted at remoteEntry.js.
func Files() fs.FS {
	files, err := fs.Sub(stub, "stub")
	if err != nil {
		panic(err) // the name is a valid one
	}
	return files
}
