package hostile

import (
	"embed"

	"github.com/gugabfigueiredo/area21/internal/imagesource"
	"github.com/gugabfigueiredo/area21/internal/wait"
)

//go:embed relay.go handover.go queue.go steps.go message.go image/main.go image/Dockerfile
var source embed.FS

// WriteSource puts everything `docker build` needs for the image of the relay into an empty folder.
func WriteSource(dir string) error {
	return imagesource.WriteWithModules(dir,
		imagesource.Files{From: source, To: map[string]string{
			"relay.go":         "internal/hostile/relay.go",
			"handover.go":      "internal/hostile/handover.go",
			"queue.go":         "internal/hostile/queue.go",
			"steps.go":         "internal/hostile/steps.go",
			"message.go":       "internal/hostile/message.go",
			"image/main.go":    "internal/hostile/image/main.go",
			"image/Dockerfile": "Dockerfile",
		}},
		imagesource.Files{From: wait.Source, To: map[string]string{"wait.go": "internal/wait/wait.go"}},
	)
}
