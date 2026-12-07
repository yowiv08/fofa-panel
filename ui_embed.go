package main

import (
	"embed"
	"io/fs"
)

//go:embed all:web/dist
var embeddedUI embed.FS

func uiFiles() (fs.FS, error) {
	return fs.Sub(embeddedUI, "web/dist")
}
