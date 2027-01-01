package waitingshop

import (
	"embed"

	"github.com/gugabfigueiredo/area21/internal/imagesource"
)

//go:embed shop.go lnd.go image/main.go image/Dockerfile
var source embed.FS

// WriteSource puts everything `docker build` needs for the image of the shop into an empty folder.
func WriteSource(dir string) error {
	return imagesource.Write(dir, source, map[string]string{
		"shop.go":          "internal/waitingshop/shop.go",
		"lnd.go":           "internal/waitingshop/lnd.go",
		"image/main.go":    "internal/waitingshop/image/main.go",
		"image/Dockerfile": "Dockerfile",
	})
}
