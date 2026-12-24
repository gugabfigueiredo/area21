package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"

	"github.com/gugabfigueiredo/area21/internal/scan"
)

func main() {
	if err := run(); err != nil {
		fmt.Fprintf(os.Stderr, "a21-scan: %v\n", err)
		os.Exit(1)
	}
}

func run() error {
	var targets []scan.Target
	if err := json.Unmarshal([]byte(os.Getenv(scan.TargetsEnv)), &targets); err != nil {
		return fmt.Errorf("read %s: %w", scan.TargetsEnv, err)
	}
	return json.NewEncoder(os.Stdout).Encode(scan.Scan(context.Background(), targets))
}
