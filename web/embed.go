// SPDX-License-Identifier: Apache-2.0

// Package web holds the web UI, a module that Scope loads. Until that is built
// it is a stub, which only gives the service a ui_hash.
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
