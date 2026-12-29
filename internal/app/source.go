package app

import (
	"embed"

	"github.com/gugabfigueiredo/area21/internal/imagesource"
	"github.com/gugabfigueiredo/area21/internal/nostrwire"
	"github.com/gugabfigueiredo/area21/internal/nwc"
	"github.com/gugabfigueiredo/area21/internal/wait"
)

//go:embed app.go relays.go book.go steps.go image/main.go image/Dockerfile
var source embed.FS

// WriteSource puts everything `docker build` needs for the image of the app into an empty folder.
func WriteSource(dir string) error {
	return imagesource.WriteWithModules(dir,
		imagesource.Files{From: source, To: map[string]string{
			"app.go":           "internal/app/app.go",
			"relays.go":        "internal/app/relays.go",
			"book.go":          "internal/app/book.go",
			"steps.go":         "internal/app/steps.go",
			"image/main.go":    "internal/app/image/main.go",
			"image/Dockerfile": "Dockerfile",
		}},
		imagesource.Files{From: nwc.Source, To: map[string]string{"nwc.go": "internal/nwc/nwc.go"}},
		imagesource.Files{From: nostrwire.Source, To: map[string]string{"event.go": "internal/nostrwire/event.go", "sign.go": "internal/nostrwire/sign.go"}},
		imagesource.Files{From: wait.Source, To: map[string]string{"wait.go": "internal/wait/wait.go"}},
	)
}
