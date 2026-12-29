package main

import (
	"cmp"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"time"

	"github.com/gugabfigueiredo/area21/internal/hostile"
)

func main() {
	if err := run(); err != nil {
		fmt.Fprintf(os.Stderr, "a21-hostile-relay: %v\n", err)
		os.Exit(1)
	}
}

func run() error {
	var steps hostile.Steps
	if raw := os.Getenv(hostile.StepsEnv); raw != "" {
		if err := json.Unmarshal([]byte(raw), &steps); err != nil {
			return fmt.Errorf("read %s: %w", hostile.StepsEnv, err)
		}
	}
	relay, err := hostile.New(os.Getenv(hostile.UpstreamEnv), steps, os.Stdout)
	if err != nil {
		return err
	}
	server := &http.Server{Addr: cmp.Or(os.Getenv(hostile.ListenEnv), fmt.Sprintf(":%d", hostile.Port)), Handler: relay, ReadHeaderTimeout: 10 * time.Second}
	return server.ListenAndServe()
}
