//go:build web

package xuan

import (
	"embed"
	"io/fs"
)

//go:embed apps/web/dist
var bundle embed.FS

func Web() fs.FS {
	web, err := fs.Sub(bundle, "apps/web/dist")
	if err != nil {
		panic(err)
	}
	return web
}
