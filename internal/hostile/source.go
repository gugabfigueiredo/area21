package hostile

import (
	"embed"

	"github.com/gugabfigueiredo/area21/internal/imagesource"
)

//go:embed relay.go queue.go steps.go message.go image/main.go image/Dockerfile
var source embed.FS

var websocketModule = imagesource.Module{
	Path: "github.com/gorilla/websocket", Version: "v1.5.3",
	Sum: "h1:saDtZ6Pbx/0u+bgYQ3q96pZgCzfhKXGPqt7kZ72aNNg=", ModSum: "h1:YR8l580nyteQvAITg2hZ9XVh4b55+EU/adAjf1fMHhE=",
}

// WriteSource puts everything `docker build` needs for the image of the relay into an empty folder.
func WriteSource(dir string) error {
	return imagesource.Write(dir, source, map[string]string{
		"relay.go":         "internal/hostile/relay.go",
		"queue.go":         "internal/hostile/queue.go",
		"steps.go":         "internal/hostile/steps.go",
		"message.go":       "internal/hostile/message.go",
		"image/main.go":    "internal/hostile/image/main.go",
		"image/Dockerfile": "Dockerfile",
	}, websocketModule)
}
