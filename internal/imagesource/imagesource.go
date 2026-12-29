// Package imagesource writes the embedded source of a small area21 image to a folder that docker can build.
package imagesource

import (
	"embed"
	"fmt"
	"os"
	"path/filepath"
)

const goMod = "module github.com/gugabfigueiredo/area21\n\ngo 1.25\n"

// WHY: go:embed takes no file outside its package, so these are copies, and a test compares them with the originals https://pkg.go.dev/embed
var (
	//go:embed go.mod.txt
	areaMod []byte
	//go:embed go.sum.txt
	areaSum []byte
)

// Files are embedded files and where each goes below the folder.
type Files struct {
	From embed.FS
	To   map[string]string
}

// Write copies files of a program that uses the standard library alone, and adds a go.mod.
func Write(dir string, source embed.FS, files map[string]string) error {
	if err := copyAll(dir, Files{From: source, To: files}); err != nil {
		return err
	}
	return writeFile(filepath.Join(dir, "go.mod"), []byte(goMod))
}

// WriteWithModules copies files and adds the go.mod and go.sum of area21, so an image uses the same modules as a21.
func WriteWithModules(dir string, sets ...Files) error {
	for _, set := range sets {
		if err := copyAll(dir, set); err != nil {
			return err
		}
	}
	if err := writeFile(filepath.Join(dir, "go.mod"), areaMod); err != nil {
		return err
	}
	return writeFile(filepath.Join(dir, "go.sum"), areaSum)
}

func copyAll(dir string, set Files) error {
	for from, to := range set.To {
		raw, err := set.From.ReadFile(from)
		if err != nil {
			return fmt.Errorf("read image source: %w", err)
		}
		if err := writeFile(filepath.Join(dir, filepath.FromSlash(to)), raw); err != nil {
			return err
		}
	}
	return nil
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
