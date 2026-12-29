// Package web holds the built website, so the server is a single file.
package web

import (
	"embed"
	"io/fs"
)

//go:embed all:dist
var dist embed.FS

// Files is the built website. It is empty until npm run build has been run.
func Files() fs.FS {
	f, err := fs.Sub(dist, "dist")
	if err != nil {
		panic(err) // the path is fixed, so this cannot happen
	}
	return f
}
