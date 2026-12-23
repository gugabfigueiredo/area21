// Package bridge lets a program on this machine stand in for a pod: the pod accepts clients and hands each to a connection the machine opened.
package bridge

import (
	"embed"
	"fmt"
	"os"
	"path/filepath"
)

//go:embed bridge.go image/main.go image/Dockerfile
var source embed.FS

const goMod = "module github.com/gugabfigueiredo/area21\n\ngo 1.25\n"

// WriteSource puts everything `docker build` needs for the bridge image into an empty folder.
func WriteSource(dir string) error {
	files := map[string]string{
		"bridge.go":        "internal/bridge/bridge.go",
		"image/main.go":    "internal/bridge/image/main.go",
		"image/Dockerfile": "Dockerfile",
	}
	for from, to := range files {
		raw, err := source.ReadFile(from)
		if err != nil {
			return fmt.Errorf("read bridge source: %w", err)
		}
		if err := writeFile(filepath.Join(dir, filepath.FromSlash(to)), raw); err != nil {
			return err
		}
	}
	return writeFile(filepath.Join(dir, "go.mod"), []byte(goMod))
}

func writeFile(path string, raw []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return fmt.Errorf("write bridge source: %w", err)
	}
	if err := os.WriteFile(path, raw, 0o644); err != nil {
		return fmt.Errorf("write bridge source: %w", err)
	}
	return nil
}
