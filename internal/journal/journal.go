// Package journal writes JSON lines to Loki.
package journal

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"
)

const (
	pushPath     = "/loki/api/v1/push"
	pushTimeout  = 5 * time.Second
	mostOfAnswer = 4 << 10
)

// ErrRefused reports lines that Loki will not take, however often they are sent.
var ErrRefused = errors.New("loki refuses these lines")

// Line is one JSON line, with the labels it is found by.
type Line struct {
	At     time.Time
	Labels map[string]string
	Body   any
}

// Loki is where lines go. HostHeader is set when BaseURL is an ingress controller.
type Loki struct {
	BaseURL    string
	HostHeader string
	Client     *http.Client
}

type stream struct {
	Stream map[string]string `json:"stream"`
	Values [][2]string       `json:"values"`
}

// Write sends all lines in one request.
func (l Loki) Write(ctx context.Context, lines []Line) error {
	if l.BaseURL == "" {
		return errors.New("the address of Loki is not known")
	}
	var streams []stream
	for _, line := range lines {
		body, err := json.Marshal(line.Body)
		if err != nil {
			return fmt.Errorf("encode a line for loki: %w", err)
		}
		streams = append(streams, stream{Stream: line.Labels, Values: [][2]string{{strconv.FormatInt(line.At.UnixNano(), 10), string(body)}}})
	}
	payload, err := json.Marshal(map[string][]stream{"streams": streams})
	if err != nil {
		return fmt.Errorf("encode lines for loki: %w", err)
	}
	ctx, cancel := context.WithTimeout(ctx, pushTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(l.BaseURL, "/")+pushPath, bytes.NewReader(payload))
	if err != nil {
		return fmt.Errorf("build loki request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	if l.HostHeader != "" {
		req.Host = l.HostHeader
	}
	client := l.Client
	if client == nil {
		client = http.DefaultClient
	}
	resp, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("write to loki: %w", err)
	}
	defer resp.Body.Close()
	answer, _ := io.ReadAll(io.LimitReader(resp.Body, mostOfAnswer))
	if resp.StatusCode == http.StatusBadRequest {
		return fmt.Errorf("%w: %s", ErrRefused, bytes.TrimSpace(answer))
	}
	if resp.StatusCode/100 != 2 {
		return fmt.Errorf("write to loki: %s: %s", resp.Status, bytes.TrimSpace(answer))
	}
	return nil
}
