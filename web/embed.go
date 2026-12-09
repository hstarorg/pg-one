//go:build embedweb

package web

import (
	"embed"
	"io/fs"
)

//go:embed dist
var embedded embed.FS

// Assets serves the Vite build embedded in the production binary.
func Assets() fs.FS {
	dist, err := fs.Sub(embedded, "dist")
	if err != nil {
		panic(err)
	}
	return dist
}
