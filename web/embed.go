package web

import (
	"embed"
	"io/fs"
)

//go:embed all:static
var rawFS embed.FS

// StaticFS returns the embedded PWA static directory rooted at static/.
func StaticFS() fs.FS {
	sub, err := fs.Sub(rawFS, "static")
	if err != nil {
		panic(err)
	}
	return sub
}
