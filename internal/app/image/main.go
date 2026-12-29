package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/signal"
	"syscall"

	"github.com/gugabfigueiredo/area21/internal/app"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, os.Interrupt)
	defer stop()
	if err := run(ctx); err != nil {
		fmt.Fprintf(os.Stderr, "a21-app: %v\n", err)
		os.Exit(1)
	}
}

func run(ctx context.Context) error {
	raw, err := os.ReadFile(os.Getenv(app.SettingsEnv))
	if err != nil {
		return fmt.Errorf("read %s: %w", app.SettingsEnv, err)
	}
	var settings app.Settings
	if err := json.Unmarshal(raw, &settings); err != nil {
		return fmt.Errorf("read %s: %w", app.SettingsEnv, err)
	}
	a, err := app.New(settings, os.Getenv(app.BookEnv), os.Stdout)
	if err != nil {
		return err
	}
	return a.Run(ctx)
}
