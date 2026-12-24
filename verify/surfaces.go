package verify

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/gugabfigueiredo/area21/lab"
)

const surfacesPushJobName = "area21_surfaces"

// PublishSurfaces replaces what the lab dashboard shows as open in namespace.
func PublishSurfaces(ctx context.Context, cfg PushConfig, namespace string, found lab.Surfaces) error {
	var body strings.Builder
	body.WriteString("# HELP area21_open_surface A TCP port that accepts connections from anyone in the lab.\n# TYPE area21_open_surface gauge\n")
	for _, s := range found.Open {
		fmt.Fprintf(&body, "area21_open_surface%s 1\n", formatPromLabels(map[string]string{
			"part": s.Part, "port": strconv.Itoa(s.Port), "what": s.What, "encrypted": s.Encrypted, "login": s.Login, "opened_by": s.OpenedBy,
		}))
	}
	body.WriteString("# HELP area21_surface_unseen A part whose open ports are not, or not all, known.\n# TYPE area21_surface_unseen gauge\n")
	for _, u := range found.Unseen {
		fmt.Fprintf(&body, "area21_surface_unseen%s 1\n", formatPromLabels(map[string]string{"part": u.Part, "what": "NOT KNOWN: " + u.Reason}))
	}
	body.WriteString("# HELP area21_surface_scan_timestamp_seconds When the ports of a part were tried.\n# TYPE area21_surface_scan_timestamp_seconds gauge\n")
	for _, part := range found.Scanned {
		fmt.Fprintf(&body, "area21_surface_scan_timestamp_seconds%s %d\n", formatPromLabels(map[string]string{"part": part}), found.ScannedAt.Unix())
	}
	return sendSurfaces(ctx, cfg, http.MethodPut, namespace, body.String())
}

// ForgetSurfaces removes what the lab dashboard shows as open in namespace.
func ForgetSurfaces(ctx context.Context, cfg PushConfig, namespace string) error {
	return sendSurfaces(ctx, cfg, http.MethodDelete, namespace, "")
}

func sendSurfaces(ctx context.Context, cfg PushConfig, method, namespace, body string) error {
	if strings.TrimSpace(cfg.BaseURL) == "" {
		return errors.New("pushgateway url is required")
	}
	url := fmt.Sprintf("%s/metrics/job/%s/lab@base64/%s", strings.TrimRight(cfg.BaseURL, "/"), surfacesPushJobName, encodePushLabel(namespace))
	req, err := http.NewRequestWithContext(ctx, method, url, strings.NewReader(body))
	if err != nil {
		return fmt.Errorf("build open surfaces request: %w", err)
	}
	req.Header.Set("Content-Type", "text/plain; version=0.0.4; charset=utf-8")
	if cfg.HostHeader != "" {
		req.Host = cfg.HostHeader
	}
	resp, err := cfg.client(10 * time.Second).Do(req)
	if err != nil {
		return fmt.Errorf("send open surfaces of %s: %w", namespace, err)
	}
	defer resp.Body.Close()
	answer, err := io.ReadAll(io.LimitReader(resp.Body, maxPushResponseBytes))
	if err != nil {
		return fmt.Errorf("read open surfaces response: %w", err)
	}
	if resp.StatusCode/100 != 2 {
		return fmt.Errorf("send open surfaces of %s: status %d: %s", namespace, resp.StatusCode, bytes.TrimSpace(answer))
	}
	return nil
}
