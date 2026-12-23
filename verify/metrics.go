package verify

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/gugabfigueiredo/area21/versions"
)

const (
	StatusPlanned = -1
	StatusFail    = 0
	StatusPass    = 1

	pushJobName          = "area21_contracts"
	componentPushJobName = "area21_components"
	defaultMetricsTarget = "baseline"
	maxPushResponseBytes = 64 << 10
	publishTimeout       = time.Minute
)

// MetricSample records a single provable component metric emitted by a verification check.
type MetricSample struct {
	Component string
	Variant   string
	Name      string
	Help      string
	Labels    map[string]string
	Value     float64
}

// PushConfig configures pushing contract status metrics to a Prometheus Pushgateway.
type PushConfig struct {
	BaseURL    string
	HostHeader string
	HTTPClient *http.Client
	Now        func() time.Time
}

type contractKey struct {
	Target    string
	Milestone string
	Seam      string
	Check     string
	Variant   string
}

// TargetLabel formats overrides into a stable Prometheus target label ("baseline" or "override:k=v,...").
func TargetLabel(overrides map[string]string) string {
	if len(overrides) == 0 {
		return defaultMetricsTarget
	}
	keys := make([]string, 0, len(overrides))
	for k := range overrides {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	parts := make([]string, 0, len(keys))
	for _, k := range keys {
		parts = append(parts, k+"="+overrides[k])
	}
	return "override:" + strings.Join(parts, ",")
}

// TargetFor labels a run by its outside parts and by how the images of the other components in m differ from the pinned ones in base.
func TargetFor(base, m versions.Manifest, components, outside []string) string {
	changed := make(map[string]string)
	for _, name := range components {
		if slices.Contains(outside, name) {
			continue
		}
		c, pinned := m.Components[name], base.Components[name]
		if c.Image() == pinned.Image() {
			continue
		}
		changed[name] = c.Image()
		if c.Repository == pinned.Repository && c.Digest == pinned.Digest {
			changed[name] = c.Tag
		}
	}
	if len(outside) == 0 {
		return TargetLabel(changed)
	}
	target := strings.Join(outside, "+")
	if len(changed) > 0 {
		target += "+" + TargetLabel(changed)
	}
	return target
}

// PushgatewayReady reports whether the configured Pushgateway responds HTTP 200 on /-/ready.
func PushgatewayReady(ctx context.Context, cfg PushConfig) bool {
	if strings.TrimSpace(cfg.BaseURL) == "" {
		return false
	}
	client := cfg.client(2 * time.Second)
	url := strings.TrimRight(cfg.BaseURL, "/") + "/-/ready"
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return false
	}
	if cfg.HostHeader != "" {
		req.Host = cfg.HostHeader
	}
	resp, err := client.Do(req)
	if err != nil {
		return false
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, maxPushResponseBytes))
	return resp.StatusCode/100 == 2
}

// SeedCatalog marks every catalog contract as planned unless target already holds a current result for it.
func SeedCatalog(ctx context.Context, cfg PushConfig, m versions.Manifest, target string, reset bool) (int, error) {
	if strings.TrimSpace(cfg.BaseURL) == "" {
		return 0, fmt.Errorf("pushgateway url is required")
	}
	if strings.TrimSpace(target) == "" {
		target = defaultMetricsTarget
	}

	existing, err := listExistingContracts(ctx, cfg)
	if err != nil {
		return 0, err
	}

	if err := removeOutdated(ctx, cfg, m, existing); err != nil {
		return 0, err
	}

	seeded := 0
	for _, c := range Catalog() {
		key := contractKey{Target: target, Milestone: c.Milestone, Seam: c.Seam, Check: c.Check, Variant: c.Variant}
		prev, ok := existing[key]
		current := ok && (prev.planned || target != defaultMetricsTarget || prev.images == contractImages(m, c.Seam, c.Variant))
		if current && !reset {
			continue
		}
		if err := pushContractMetric(ctx, cfg, key, contractSample{status: StatusPlanned}); err != nil {
			return seeded, err
		}
		if gk, hasGroup := componentGroupOf(Result{Seam: c.Seam, Variant: c.Variant}); hasGroup && ok && !prev.planned {
			if err := pushComponentGroup(ctx, cfg, target, gk, nil); err != nil {
				return seeded, err
			}
		}
		seeded++
	}
	return seeded, nil
}

func removeOutdated(ctx context.Context, cfg PushConfig, m versions.Manifest, existing map[contractKey]existingContract) error {
	known := make(map[contractKey]bool)
	for _, c := range Catalog() {
		known[contractKey{Milestone: c.Milestone, Seam: c.Seam, Check: c.Check, Variant: c.Variant}] = true
	}
	for key, prev := range existing {
		contract := key
		contract.Target = ""
		if isOutsideTarget(key.Target) && MilestoneFor(key.Seam, key.Check) == key.Milestone {
			continue
		}
		if known[contract] && (prev.planned || !overrideOutdated(m, key.Target, prev.images)) {
			continue
		}
		if err := pushContractMetric(ctx, cfg, key, contractSample{remove: true}); err != nil {
			return err
		}
		if gk, ok := componentGroupOf(Result{Seam: key.Seam, Variant: key.Variant}); ok && known[contract] {
			if err := pushComponentGroup(ctx, cfg, key.Target, gk, nil); err != nil {
				return err
			}
		}
		delete(existing, key)
	}
	return nil
}

func isOutsideTarget(target string) bool {
	return target != defaultMetricsTarget && !strings.HasPrefix(target, "override:")
}

func overrideOutdated(m versions.Manifest, target, images string) bool {
	label, isOverride := strings.CutPrefix(target, "override:")
	if !isOverride {
		return false
	}
	overridden := make(map[string]string)
	for _, part := range strings.Split(label, ",") {
		name, version, _ := strings.Cut(part, "=")
		overridden[name] = version
	}
	for _, part := range strings.Split(images, ",") {
		name, image, _ := strings.Cut(part, "=")
		expected, ok := m.Components[name]
		if !ok {
			return true
		}
		if version, isOverridden := overridden[name]; isOverridden && version != image {
			expected.Tag = version
		} else if isOverridden {
			continue
		}
		if expected.Image() != image {
			return true
		}
	}
	return false
}

// PublishResults pushes PASS/FAIL metrics for each Result to Pushgateway under target.
// It attempts every push even after a failure or a cancelled ctx, so one run is never half published.
func PublishResults(ctx context.Context, cfg PushConfig, target string, results []Result) error {
	if strings.TrimSpace(cfg.BaseURL) == "" {
		return fmt.Errorf("pushgateway url is required")
	}
	if strings.TrimSpace(target) == "" {
		target = defaultMetricsTarget
	}
	nowFn := cfg.Now
	if nowFn == nil {
		nowFn = time.Now
	}
	ts := nowFn().UTC().Unix()
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), publishTimeout)
	defer cancel()

	var errs []error

	for _, r := range results {
		ms := r.Milestone
		if ms == "" {
			ms = MilestoneFor(r.Seam, r.Check)
		}
		status := StatusFail
		if r.Passed {
			status = StatusPass
		}
		key := contractKey{
			Target:    target,
			Milestone: ms,
			Seam:      r.Seam,
			Check:     r.Check,
			Variant:   r.Variant,
		}
		sample := contractSample{status: status, durationSec: r.Duration.Seconds(), timestampSec: ts, images: r.Images}
		errs = append(errs, pushContractMetric(ctx, cfg, key, sample))
	}
	errs = append(errs, publishComponentSamples(ctx, cfg, target, results))
	return errors.Join(errs...)
}

type componentGroupKey struct {
	Component string
	Variant   string
}

func publishComponentSamples(ctx context.Context, cfg PushConfig, target string, results []Result) error {
	grouped := make(map[componentGroupKey][]MetricSample)
	var keys []componentGroupKey
	for _, r := range results {
		for _, s := range r.Metrics {
			if s.Component == "" || s.Name == "" {
				continue
			}
			variant := s.Variant
			if variant == "" {
				variant = "default"
			}
			gk := componentGroupKey{Component: s.Component, Variant: variant}
			if _, exists := grouped[gk]; !exists {
				keys = append(keys, gk)
			}
			grouped[gk] = append(grouped[gk], s)
		}
		// WHY: Pushgateway keeps a group until it is replaced, so a failed check must not leave the last good values up.
		if gk, ok := componentGroupOf(r); ok && !r.Passed {
			if _, exists := grouped[gk]; !exists {
				keys = append(keys, gk)
				grouped[gk] = nil
			}
		}
	}
	slices.SortFunc(keys, func(a, b componentGroupKey) int {
		if a.Component != b.Component {
			return strings.Compare(a.Component, b.Component)
		}
		return strings.Compare(a.Variant, b.Variant)
	})
	var errs []error
	for _, gk := range keys {
		errs = append(errs, pushComponentGroup(ctx, cfg, target, gk, grouped[gk]))
	}
	return errors.Join(errs...)
}

func componentGroupOf(r Result) (componentGroupKey, bool) {
	switch r.Seam {
	case "bitcoind":
		return componentGroupKey{Component: "bitcoind", Variant: "regtest"}, true
	case "bitcoind<->cln", "cln<->cln":
		return componentGroupKey{Component: "lightning", Variant: "cln"}, true
	case "lnd", "cln<->lnd":
		return componentGroupKey{Component: "lightning", Variant: "lnd"}, true
	case "lnurl<->nostr":
		return componentGroupKey{Component: "zap", Variant: r.Variant}, true
	case "nwc":
		return componentGroupKey{Component: "wallet", Variant: r.Variant}, true
	case "nostr-relay", "ingress":
		return componentGroupKey{Component: "nostr-relay", Variant: r.Variant}, true
	default:
		return componentGroupKey{}, false
	}
}

func pushComponentGroup(ctx context.Context, cfg PushConfig, target string, gk componentGroupKey, samples []MetricSample) error {
	url := fmt.Sprintf(
		"%s/metrics/job/%s/target@base64/%s/component@base64/%s/variant@base64/%s",
		strings.TrimRight(cfg.BaseURL, "/"),
		componentPushJobName,
		encodePushLabel(target),
		encodePushLabel(gk.Component),
		encodePushLabel(gk.Variant),
	)

	var body strings.Builder
	byName := make(map[string][]MetricSample)
	var names []string
	for _, s := range samples {
		if _, ok := byName[s.Name]; !ok {
			names = append(names, s.Name)
		}
		byName[s.Name] = append(byName[s.Name], s)
	}
	slices.Sort(names)
	for _, name := range names {
		series := byName[name]
		help := series[0].Help
		if help == "" {
			help = "area21 component verification metric."
		}
		// WHY: Pushgateway rejects duplicate (metric, labelset) lines in one payload; keep latest value.
		dedup := make(map[string]MetricSample, len(series))
		var labelKeys []string
		for _, s := range series {
			lk := formatPromLabels(s.Labels)
			if _, ok := dedup[lk]; !ok {
				labelKeys = append(labelKeys, lk)
			}
			dedup[lk] = s
		}
		slices.Sort(labelKeys)
		fmt.Fprintf(&body, "# HELP %s %s\n# TYPE %s gauge\n", name, help, name)
		for _, lk := range labelKeys {
			fmt.Fprintf(&body, "%s%s %.6f\n", name, lk, dedup[lk].Value)
		}
	}

	method := http.MethodPut
	if len(samples) == 0 {
		method = http.MethodDelete
	}
	req, err := http.NewRequestWithContext(ctx, method, url, strings.NewReader(body.String()))
	if err != nil {
		return fmt.Errorf("build component push request: %w", err)
	}
	req.Header.Set("Content-Type", "text/plain; version=0.0.4; charset=utf-8")
	if cfg.HostHeader != "" {
		req.Host = cfg.HostHeader
	}
	resp, err := cfg.client(10 * time.Second).Do(req)
	if err != nil {
		return fmt.Errorf("push component metrics %s/%s: %w", gk.Component, gk.Variant, err)
	}
	defer resp.Body.Close()

	respBody, err := io.ReadAll(io.LimitReader(resp.Body, maxPushResponseBytes))
	if err != nil {
		return fmt.Errorf("read component push response: %w", err)
	}
	if resp.StatusCode/100 != 2 {
		return fmt.Errorf("push component metrics %s/%s status %d: %s", gk.Component, gk.Variant, resp.StatusCode, bytes.TrimSpace(respBody))
	}
	return nil
}

func formatPromLabels(labels map[string]string) string {
	if len(labels) == 0 {
		return ""
	}
	keys := make([]string, 0, len(labels))
	for k := range labels {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	parts := make([]string, 0, len(keys))
	for _, k := range keys {
		escaped := strings.NewReplacer(`\`, `\\`, `"`, `\"`, "\n", `\n`).Replace(labels[k])
		parts = append(parts, fmt.Sprintf(`%s="%s"`, k, escaped))
	}
	return "{" + strings.Join(parts, ",") + "}"
}

func (c PushConfig) client(defaultTimeout time.Duration) *http.Client {
	if c.HTTPClient != nil {
		return c.HTTPClient
	}
	return &http.Client{Timeout: defaultTimeout}
}

type contractSample struct {
	status       int
	durationSec  float64
	timestampSec int64
	images       string
	remove       bool
}

func pushContractMetric(ctx context.Context, cfg PushConfig, key contractKey, s contractSample) error {
	url := fmt.Sprintf(
		"%s/metrics/job/%s/target@base64/%s/milestone@base64/%s/seam@base64/%s/check@base64/%s",
		strings.TrimRight(cfg.BaseURL, "/"),
		pushJobName,
		encodePushLabel(key.Target),
		encodePushLabel(key.Milestone),
		encodePushLabel(key.Seam),
		encodePushLabel(key.Check),
	)
	if key.Variant != "" {
		url += "/variant@base64/" + encodePushLabel(key.Variant)
	}
	body := fmt.Sprintf(
		"# HELP area21_contract_status Latest contract verification status (1=pass, 0=fail, -1=planned).\n"+
			"# TYPE area21_contract_status gauge\n"+
			"area21_contract_status %d\n"+
			"# HELP area21_contract_duration_seconds Duration of the latest contract verification check in seconds.\n"+
			"# TYPE area21_contract_duration_seconds gauge\n"+
			"area21_contract_duration_seconds %.6f\n"+
			"# HELP area21_contract_last_run_timestamp_seconds Unix timestamp of the latest contract verification run.\n"+
			"# TYPE area21_contract_last_run_timestamp_seconds gauge\n"+
			"area21_contract_last_run_timestamp_seconds %d\n",
		s.status,
		s.durationSec,
		s.timestampSec,
	)
	if s.images != "" {
		body += "# HELP area21_contract_images Images the latest contract verification ran against.\n" +
			"# TYPE area21_contract_images gauge\n" +
			"area21_contract_images" + formatPromLabels(map[string]string{"images": s.images}) + " 1\n"
	}

	method := http.MethodPut
	if s.remove {
		method, body = http.MethodDelete, ""
	}
	req, err := http.NewRequestWithContext(ctx, method, url, strings.NewReader(body))
	if err != nil {
		return fmt.Errorf("build pushgateway request: %w", err)
	}
	req.Header.Set("Content-Type", "text/plain; version=0.0.4; charset=utf-8")
	if cfg.HostHeader != "" {
		req.Host = cfg.HostHeader
	}

	resp, err := cfg.client(10 * time.Second).Do(req)
	if err != nil {
		return fmt.Errorf("push metric %s/%s: %w", key.Seam, key.Check, err)
	}
	defer resp.Body.Close()

	respBody, err := io.ReadAll(io.LimitReader(resp.Body, maxPushResponseBytes))
	if err != nil {
		return fmt.Errorf("read pushgateway response: %w", err)
	}
	if resp.StatusCode/100 != 2 {
		return fmt.Errorf("push metric %s/%s status %d: %s", key.Seam, key.Check, resp.StatusCode, bytes.TrimSpace(respBody))
	}
	return nil
}

type existingContract struct {
	planned bool
	images  string
}

func listExistingContracts(ctx context.Context, cfg PushConfig) (map[contractKey]existingContract, error) {
	url := strings.TrimRight(cfg.BaseURL, "/") + "/api/v1/metrics"
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, fmt.Errorf("build pushgateway list request: %w", err)
	}
	if cfg.HostHeader != "" {
		req.Host = cfg.HostHeader
	}
	resp, err := cfg.client(10 * time.Second).Do(req)
	if err != nil {
		return nil, fmt.Errorf("list pushgateway metrics: %w", err)
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return nil, fmt.Errorf("read pushgateway metrics: %w", err)
	}
	if resp.StatusCode/100 != 2 {
		return nil, fmt.Errorf("list pushgateway metrics status %d: %s", resp.StatusCode, bytes.TrimSpace(body))
	}

	var payload struct {
		Status string `json:"status"`
		Data   []struct {
			Labels map[string]string `json:"labels"`
			Status pushedMetric      `json:"area21_contract_status"`
			Images pushedMetric      `json:"area21_contract_images"`
		} `json:"data"`
	}
	if err := json.Unmarshal(body, &payload); err != nil {
		return nil, fmt.Errorf("decode pushgateway metrics: %w", err)
	}

	out := make(map[contractKey]existingContract, len(payload.Data))
	for _, group := range payload.Data {
		if group.Labels["job"] != pushJobName {
			continue
		}
		key := contractKey{
			Target:    group.Labels["target"],
			Milestone: group.Labels["milestone"],
			Seam:      group.Labels["seam"],
			Check:     group.Labels["check"],
			Variant:   group.Labels["variant"],
		}
		if key.Seam != "" && key.Check != "" {
			var found existingContract
			if len(group.Status.Metrics) > 0 {
				found.planned = group.Status.Metrics[0].Value == strconv.Itoa(StatusPlanned)
			}
			if len(group.Images.Metrics) > 0 {
				found.images = group.Images.Metrics[0].Labels["images"]
			}
			out[key] = found
		}
	}
	return out, nil
}

type pushedMetric struct {
	Metrics []struct {
		Labels map[string]string `json:"labels"`
		Value  string            `json:"value"`
	} `json:"metrics"`
}

func encodePushLabel(v string) string {
	if v == "" {
		return "="
	}
	return base64.RawURLEncoding.EncodeToString([]byte(v))
}
