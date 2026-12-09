//go:build !embedweb

package web

import "io/fs"

// Assets leaves frontend serving to Vite in development builds.
func Assets() fs.FS { return nil }
