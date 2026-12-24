package scan

import (
	"embed"

	"github.com/gugabfigueiredo/area21/internal/imagesource"
)

//go:embed scan.go image/main.go image/Dockerfile
var source embed.FS

// WriteSource puts everything `docker build` needs for the scanner image into an empty folder.
func WriteSource(dir string) error {
	return imagesource.Write(dir, source, map[string]string{
		"scan.go":          "internal/scan/scan.go",
		"image/main.go":    "internal/scan/image/main.go",
		"image/Dockerfile": "Dockerfile",
	})
}
