// Package imagesource writes the embedded source of a small area21 image to a folder that docker can build.
package imagesource

import (
	"embed"
	"fmt"
	"os"
	"path/filepath"
)

const goMod = "module github.com/gugabfigueiredo/area21\n\ngo 1.25\n"

// Module is a dependency of an image, with its two lines of go.sum.
type Module struct {
	Path, Version, Sum, ModSum string
}

// Write copies files, given as embedded path to path below dir, and adds a go.mod and go.sum with the modules.
func Write(dir string, source embed.FS, files map[string]string, modules ...Module) error {
	for from, to := range files {
		raw, err := source.ReadFile(from)
		if err != nil {
			return fmt.Errorf("read image source: %w", err)
		}
		if err := writeFile(filepath.Join(dir, filepath.FromSlash(to)), raw); err != nil {
			return err
		}
	}
	mod, sum := goMod, ""
	for _, m := range modules {
		mod += fmt.Sprintf("\nrequire %s %s\n", m.Path, m.Version)
		sum += fmt.Sprintf("%s %s %s\n%s %s/go.mod %s\n", m.Path, m.Version, m.Sum, m.Path, m.Version, m.ModSum)
	}
	if sum != "" {
		if err := writeFile(filepath.Join(dir, "go.sum"), []byte(sum)); err != nil {
			return err
		}
	}
	return writeFile(filepath.Join(dir, "go.mod"), []byte(mod))
}

func writeFile(path string, raw []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return fmt.Errorf("write image source: %w", err)
	}
	if err := os.WriteFile(path, raw, 0o644); err != nil {
		return fmt.Errorf("write image source: %w", err)
	}
	return nil
}
