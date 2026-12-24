// Package bridge lets a program on this machine stand in for a pod: the pod accepts clients and hands each to a connection the machine opened.
package bridge

import (
	"embed"

	"github.com/gugabfigueiredo/area21/internal/imagesource"
)

//go:embed bridge.go image/main.go image/Dockerfile
var source embed.FS

// WriteSource puts everything `docker build` needs for the bridge image into an empty folder.
func WriteSource(dir string) error {
	return imagesource.Write(dir, source, map[string]string{
		"bridge.go":        "internal/bridge/bridge.go",
		"image/main.go":    "internal/bridge/image/main.go",
		"image/Dockerfile": "Dockerfile",
	})
}
