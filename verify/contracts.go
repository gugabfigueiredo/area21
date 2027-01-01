package verify

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"fiatjaf.com/nostr"
	"github.com/gorilla/websocket"
	"github.com/gugabfigueiredo/area21/internal/nostrwire"
	"github.com/gugabfigueiredo/area21/lab"
)

const (
	maxNIP11BodyBytes = 64 << 10
	verifyPayAmount   = int64(10000)
	payRetrySeconds   = 10
)

var errNoTip = errors.New("not proven: bitcoind gave no chain tip in this run")

var expectedDashboards = []string{
	"area21-roadmap",
	"area21-lab",
	"area21-tests",
	"area21-run",
	"area21-bitcoind",
	"area21-lightning",
	"area21-nostr",
}

var expectedScrapes = []string{"pushgateway", "lab-state", "lab-usage", "lab-logs"}

// Options tunes which optional seams RunAll executes.
type Options struct {
	RequireAuth  bool
	CheckIngress bool
	HTTPClient   *http.Client
}

// Result records the outcome and provable component metrics of one contract check.
type Result struct {
	Milestone string
	Seam      string
	Check     string
	Variant   string
	Images    string
	Passed    bool
	StartedAt time.Time
	Duration  time.Duration
	Detail    string
	Err       error
	Metrics   []MetricSample
}

// AllPassed reports whether every Result in results passed.
func AllPassed(results []Result) bool {
	for _, r := range results {
		if !r.Passed {
			return false
		}
	}
	return len(results) > 0
}

// CheckParts reports parts whose checks cannot run because the part that pays in them is missing, or nodes that have traded places.
func CheckParts(parts lab.Parts) error {
	for _, checked := range []struct {
		role     lab.Role
		software string
	}{{lab.RoleShopNode, "cln"}, {lab.RoleWalletNode, "lnd"}} {
		if got := parts.Software(checked.role); got != "" && got != checked.software {
			return fmt.Errorf("%w: verify checks %s as the %s, not %s; `a21 test` takes either", lab.ErrInvalidParts, checked.software, checked.role, got)
		}
	}
	if parts.Has(lab.RoleShopNode) {
		return nil
	}
	for _, role := range []lab.Role{lab.RoleZap, lab.RoleWallet} {
		if name := parts.Filling(role); name != "" {
			return fmt.Errorf("%w: checking %s needs cln, which pays in that check", lab.ErrInvalidParts, name)
		}
	}
	return nil
}

type contractCheck struct {
	seam    string
	name    string
	variant string
	run     func(context.Context) (string, []MetricSample, error)
}

// RunAll executes all cross-seam contracts applicable to env.Parts.
func RunAll(ctx context.Context, env lab.Env, opts Options) []Result {
	checks := contractChecks(env, opts)
	results := make([]Result, 0, len(checks))
	for _, c := range checks {
		results = append(results, runCheck(ctx, c))
	}
	return WithImages(results, env.Manifest)
}

// FailComponent reports cause as the failure of every contract of env that needs component, or that is the seam named by it.
func FailComponent(env lab.Env, opts Options, component string, cause error) []Result {
	checks := contractChecks(env, opts)
	var results []Result
	for _, c := range checks {
		if c.seam != component && !slices.Contains(contractComponents(c.seam, c.variant), component) {
			continue
		}
		results = append(results, Result{
			Milestone: MilestoneFor(c.seam, c.name),
			Seam:      c.seam,
			Check:     c.name,
			Variant:   c.variant,
			Err:       cause,
		})
	}
	return WithImages(results, env.Manifest)
}

func contractChecks(env lab.Env, opts Options) []contractCheck {
	client := opts.HTTPClient
	if client == nil {
		client = &http.Client{Timeout: 15 * time.Second}
	}
	var checks []contractCheck
	var minHeight int
	if env.Parts.Has(lab.RoleChain) {
		checks = append(checks, bitcoindChecks(client, env, &minHeight)...)
	}
	if env.Parts.Has(lab.RoleShopNode) {
		checks = append(checks,
			contractCheck{seam: "bitcoind<->cln", name: "sync-and-channel", run: needsTip(&minHeight, func(ctx context.Context) (string, []MetricSample, error) {
				return checkCLNSyncAndChannel(ctx, client, env, minHeight)
			})},
			contractCheck{seam: "cln<->cln", name: "bolt11-payment", run: needsTip(&minHeight, func(ctx context.Context) (string, []MetricSample, error) {
				return checkCLNPayment(ctx, client, env)
			})},
		)
	}
	if env.Parts.Has(lab.RoleWalletNode) {
		checks = append(checks, lndChecks(client, env, &minHeight)...)
	}
	if env.Parts.Has(lab.RoleRelay) {
		checks = append(checks, relayChecks(client, env, opts)...)
	}
	if env.Parts.Has(lab.RoleZap) {
		checks = append(checks, needsPayer(env, zapCheck(client, env, &minHeight)))
	}
	if env.Parts.Has(lab.RoleWallet) {
		checks = append(checks, needsPayer(env, nwcCheck(client, env, &minHeight)))
	}
	return checks
}

func needsPayer(env lab.Env, check contractCheck) contractCheck {
	if err := CheckParts(env.Parts); err != nil {
		check.run = func(context.Context) (string, []MetricSample, error) { return "", nil, err }
	}
	return check
}

func needsTip(minHeight *int, run func(context.Context) (string, []MetricSample, error)) func(context.Context) (string, []MetricSample, error) {
	// WHY: Lightning nodes keep answering with their cached height after bitcoind dies.
	return func(ctx context.Context) (string, []MetricSample, error) {
		if *minHeight == 0 {
			return "", nil, errNoTip
		}
		return run(ctx)
	}
}

func bitcoindChecks(client *http.Client, env lab.Env, minHeight *int) []contractCheck {
	return []contractCheck{
		{seam: "bitcoind", name: "rpc-and-mine", run: func(ctx context.Context) (string, []MetricSample, error) {
			h, detail, samples, err := checkBitcoindRPC(ctx, client, env)
			if err == nil {
				*minHeight = h
			}
			return detail, samples, err
		}},
		{seam: "bitcoind", name: "zmq-endpoints", run: func(ctx context.Context) (string, []MetricSample, error) {
			h, detail, samples, err := checkBitcoindZMQ(ctx, client, env)
			if err == nil {
				*minHeight = max(*minHeight, h)
			}
			return detail, samples, err
		}},
	}
}

func relayChecks(client *http.Client, env lab.Env, opts Options) []contractCheck {
	relay := string(env.Relay)
	if relay == "" {
		relay = string(lab.RelayStrfry)
	}
	checks := []contractCheck{
		{seam: "nostr-relay", name: "nip11-info", variant: relay, run: func(ctx context.Context) (string, []MetricSample, error) {
			return checkRelayNIP11(ctx, client, env.Endpoints.NostrRelayHTTP, "", relay)
		}},
	}
	if opts.RequireAuth {
		checks = append(checks, contractCheck{seam: "nostr-relay", name: "nip42-auth", variant: relay, run: func(ctx context.Context) (string, []MetricSample, error) {
			return checkRelayNIP42(ctx, env.Endpoints.NostrRelayWS, relay)
		}})
	} else {
		checks = append(checks, contractCheck{seam: "nostr-relay", name: "nip01-roundtrip", variant: relay, run: func(ctx context.Context) (string, []MetricSample, error) {
			return checkRelayNIP01(ctx, env.Endpoints.NostrRelayWS, relay)
		}})
	}
	if opts.CheckIngress {
		checks = append(checks, contractCheck{seam: "ingress", name: "traefik-relay-route", variant: relay, run: func(ctx context.Context) (string, []MetricSample, error) {
			host := fmt.Sprintf("%s.%s.localhost", env.Relay, env.RunID)
			return checkIngressRoute(ctx, client, "http://127.0.0.1:21080/", host, relay)
		}})
	}
	return checks
}

func runCheck(ctx context.Context, c contractCheck) Result {
	start := time.Now()
	detail, metrics, err := c.run(ctx)
	return Result{
		Milestone: MilestoneFor(c.seam, c.name),
		Seam:      c.seam,
		Check:     c.name,
		Variant:   c.variant,
		Passed:    err == nil,
		StartedAt: start,
		Duration:  time.Since(start),
		Detail:    detail,
		Err:       err,
		Metrics:   metrics,
	}
}

// CheckObservability verifies Prometheus Pushgateway scraping and all provisioned Grafana dashboards.
func CheckObservability(ctx context.Context, client *http.Client, prometheusURL, prometheusHost, grafanaURL, grafanaHost string) []Result {
	if client == nil {
		client = &http.Client{Timeout: 10 * time.Second}
	}
	return []Result{
		runCheck(ctx, contractCheck{seam: "observability", name: "prometheus-scrape", run: func(ctx context.Context) (string, []MetricSample, error) {
			detail, err := checkPrometheusScrape(ctx, client, prometheusURL, prometheusHost)
			return detail, nil, err
		}}),
		runCheck(ctx, contractCheck{seam: "observability", name: "grafana-dashboard", run: func(ctx context.Context) (string, []MetricSample, error) {
			detail, err := checkGrafanaDashboards(ctx, client, grafanaURL, grafanaHost)
			return detail, nil, err
		}}),
	}
}

func checkPrometheusScrape(ctx context.Context, client *http.Client, baseURL, hostHeader string) (string, error) {
	// WHY: Prometheus takes up to one scrape_interval (5s) after startup before target health turns up.
	deadline := time.Now().Add(20 * time.Second)
	var lastErr error
	for {
		detail, err := probePrometheusTargets(ctx, client, baseURL, hostHeader)
		if err == nil {
			return detail, nil
		}
		lastErr = err
		if time.Now().After(deadline) {
			return "", lastErr
		}
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case <-time.After(500 * time.Millisecond):
		}
	}
}

func probePrometheusTargets(ctx context.Context, client *http.Client, baseURL, hostHeader string) (string, error) {
	url := strings.TrimRight(baseURL, "/") + "/api/v1/targets"
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return "", err
	}
	if hostHeader != "" {
		req.Host = hostHeader
	}
	resp, err := client.Do(req)
	if err != nil {
		return "", fmt.Errorf("prometheus targets: %w", err)
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return "", err
	}
	if resp.StatusCode/100 != 2 {
		return "", fmt.Errorf("prometheus targets status %d: %s", resp.StatusCode, bytes.TrimSpace(body))
	}
	var payload struct {
		Status string `json:"status"`
		Data   struct {
			ActiveTargets []struct {
				Labels map[string]string `json:"labels"`
				Health string            `json:"health"`
			} `json:"activeTargets"`
		} `json:"data"`
	}
	if err := json.Unmarshal(body, &payload); err != nil {
		return "", fmt.Errorf("decode prometheus targets: %w", err)
	}
	up := map[string]bool{}
	for _, tgt := range payload.Data.ActiveTargets {
		job := tgt.Labels["job"]
		if _, seen := up[job]; !seen {
			up[job] = true
		}
		up[job] = up[job] && tgt.Health == "up"
	}
	for _, job := range expectedScrapes {
		if !up[job] {
			return "", fmt.Errorf("prometheus cannot read %s yet (activeTargets=%d)", job, len(payload.Data.ActiveTargets))
		}
	}
	refused, err := probeRefusedLogs(ctx, client, baseURL, hostHeader)
	if err != nil {
		return "", err
	}
	detail := fmt.Sprintf("activeTargets=%d up=%s", len(payload.Data.ActiveTargets), strings.Join(expectedScrapes, ","))
	if refused > 0 {
		detail += fmt.Sprintf(" (loki refused up to %.0f log lines in the last 10 minutes: lost, or read twice after a reader was replaced)", math.Ceil(refused))
	}
	return detail, nil
}

func probeRefusedLogs(ctx context.Context, client *http.Client, baseURL, hostHeader string) (float64, error) {
	target := strings.TrimRight(baseURL, "/") + "/api/v1/query?query=" + url.QueryEscape("sum(increase(loki_write_dropped_entries_total[10m]))")
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return 0, err
	}
	if hostHeader != "" {
		req.Host = hostHeader
	}
	resp, err := client.Do(req)
	if err != nil {
		return 0, fmt.Errorf("prometheus refused logs: %w", err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return 0, fmt.Errorf("read prometheus refused logs: %w", err)
	}
	if resp.StatusCode/100 != 2 {
		return 0, fmt.Errorf("prometheus refused logs status %d: %s", resp.StatusCode, bytes.TrimSpace(body))
	}
	var payload struct {
		Data struct {
			Result []struct {
				Value [2]any `json:"value"`
			} `json:"result"`
		} `json:"data"`
	}
	if err := json.Unmarshal(body, &payload); err != nil {
		return 0, fmt.Errorf("decode prometheus refused logs: %w", err)
	}
	if len(payload.Data.Result) == 0 {
		return 0, nil
	}
	refused, err := strconv.ParseFloat(fmt.Sprint(payload.Data.Result[0].Value[1]), 64)
	if err != nil {
		return 0, fmt.Errorf("decode prometheus refused logs: %w", err)
	}
	return refused, nil
}

func checkGrafanaDashboards(ctx context.Context, client *http.Client, baseURL, hostHeader string) (string, error) {
	deadline := time.Now().Add(15 * time.Second)
	var lastErr error
	for {
		detail, err := probeGrafanaDashboards(ctx, client, baseURL, hostHeader)
		if err == nil {
			return detail, nil
		}
		lastErr = err
		if time.Now().After(deadline) {
			return "", lastErr
		}
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case <-time.After(500 * time.Millisecond):
		}
	}
}

func probeGrafanaDashboards(ctx context.Context, client *http.Client, baseURL, hostHeader string) (string, error) {
	for _, uid := range expectedDashboards {
		url := strings.TrimRight(baseURL, "/") + "/api/dashboards/uid/" + uid
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
		if err != nil {
			return "", err
		}
		if hostHeader != "" {
			req.Host = hostHeader
		}
		resp, err := client.Do(req)
		if err != nil {
			return "", fmt.Errorf("grafana dashboard %s: %w", uid, err)
		}
		body, readErr := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		_ = resp.Body.Close()
		if readErr != nil {
			return "", readErr
		}
		if resp.StatusCode/100 != 2 {
			return "", fmt.Errorf("grafana dashboard %s status %d: %s", uid, resp.StatusCode, bytes.TrimSpace(body))
		}
		var doc struct {
			Dashboard struct {
				UID string `json:"uid"`
			} `json:"dashboard"`
		}
		if err := json.Unmarshal(body, &doc); err != nil {
			return "", fmt.Errorf("decode grafana dashboard %s: %w", uid, err)
		}
		if doc.Dashboard.UID != uid {
			return "", fmt.Errorf("unexpected dashboard uid %q (want %q)", doc.Dashboard.UID, uid)
		}
	}
	series, err := probeGrafanaDatasource(ctx, client, baseURL, hostHeader)
	if err != nil {
		return "", err
	}
	if err := probeGrafanaLogs(ctx, client, baseURL, hostHeader); err != nil {
		return "", err
	}
	return fmt.Sprintf("dashboards=%d (%s) contract_series=%s", len(expectedDashboards), strings.Join(expectedDashboards, ","), series), nil
}

func probeGrafanaDatasource(ctx context.Context, client *http.Client, baseURL, hostHeader string) (string, error) {
	url := strings.TrimRight(baseURL, "/") + "/api/datasources/proxy/uid/prometheus/api/v1/query?query=count(area21_contract_status)"
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return "", err
	}
	if hostHeader != "" {
		req.Host = hostHeader
	}
	resp, err := client.Do(req)
	if err != nil {
		return "", fmt.Errorf("grafana datasource query: %w", err)
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return "", fmt.Errorf("read grafana datasource query: %w", err)
	}
	if resp.StatusCode/100 != 2 {
		return "", fmt.Errorf("grafana datasource query status %d: %s", resp.StatusCode, bytes.TrimSpace(body))
	}
	var payload struct {
		Data struct {
			Result []struct {
				Value [2]any `json:"value"`
			} `json:"result"`
		} `json:"data"`
	}
	if err := json.Unmarshal(body, &payload); err != nil {
		return "", fmt.Errorf("decode grafana datasource query: %w", err)
	}
	if len(payload.Data.Result) == 0 {
		return "", errors.New("grafana sees no area21_contract_status series; run `a21 obs seed`")
	}
	return fmt.Sprint(payload.Data.Result[0].Value[1]), nil
}

func probeGrafanaLogs(ctx context.Context, client *http.Client, baseURL, hostHeader string) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(baseURL, "/")+"/api/datasources/proxy/uid/loki/loki/api/v1/labels", nil)
	if err != nil {
		return err
	}
	if hostHeader != "" {
		req.Host = hostHeader
	}
	resp, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("grafana logs query: %w", err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return fmt.Errorf("read grafana logs query: %w", err)
	}
	if resp.StatusCode/100 != 2 {
		return fmt.Errorf("grafana logs query status %d: %s", resp.StatusCode, bytes.TrimSpace(body))
	}
	return nil
}

func checkBitcoindRPC(ctx context.Context, client *http.Client, env lab.Env) (int, string, []MetricSample, error) {
	// WHY: warnings is a string in Bitcoin Core <=28 and a JSON array in v29/v30+; RawMessage accepts both.
	var info struct {
		Chain    string          `json:"chain"`
		Blocks   int             `json:"blocks"`
		Warnings json.RawMessage `json:"warnings"`
	}
	if err := bitcoinRPC(ctx, client, env, "getblockchaininfo", nil, &info); err != nil {
		return 0, "", nil, err
	}
	if info.Chain != "regtest" {
		return 0, "", nil, fmt.Errorf("expected regtest chain, got %q", info.Chain)
	}
	if info.Blocks < 101 {
		return 0, "", nil, fmt.Errorf("expected height >= 101, got %d", info.Blocks)
	}

	var addr string
	if err := bitcoinRPC(ctx, client, env, "getnewaddress", nil, &addr); err != nil {
		return 0, "", nil, err
	}
	mineStart := time.Now()
	var hashes []string
	if err := bitcoinRPC(ctx, client, env, "generatetoaddress", []any{1, addr}, &hashes); err != nil {
		return 0, "", nil, err
	}
	mineDur := time.Since(mineStart)

	var after struct {
		Blocks int `json:"blocks"`
	}
	if err := bitcoinRPC(ctx, client, env, "getblockchaininfo", nil, &after); err != nil {
		return 0, "", nil, err
	}
	if after.Blocks < info.Blocks+1 {
		return 0, "", nil, fmt.Errorf("height did not advance: before=%d after=%d", info.Blocks, after.Blocks)
	}

	var balance float64
	if err := bitcoinRPC(ctx, client, env, "getbalance", nil, &balance); err != nil {
		return 0, "", nil, err
	}

	var mempool struct {
		Size  int `json:"size"`
		Bytes int `json:"bytes"`
	}
	if err := bitcoinRPC(ctx, client, env, "getmempoolinfo", nil, &mempool); err != nil {
		return 0, "", nil, err
	}

	if err := waitTxindexSynced(ctx, client, env); err != nil {
		return 0, "", nil, err
	}

	samples := []MetricSample{
		{Component: "bitcoind", Variant: "regtest", Name: "area21_bitcoind_block_height", Help: "Verified bitcoind regtest block height.", Value: float64(after.Blocks)},
		{Component: "bitcoind", Variant: "regtest", Name: "area21_bitcoind_mine_latency_seconds", Help: "Latency to mine 1 regtest block via generatetoaddress.", Value: mineDur.Seconds()},
		{Component: "bitcoind", Variant: "regtest", Name: "area21_bitcoind_wallet_balance_btc", Help: "Verified descriptor wallet balance in BTC.", Value: balance},
		{Component: "bitcoind", Variant: "regtest", Name: "area21_bitcoind_mempool_tx_count", Help: "Transactions currently in bitcoind mempool.", Value: float64(mempool.Size)},
		{Component: "bitcoind", Variant: "regtest", Name: "area21_bitcoind_mempool_bytes", Help: "Size in bytes of bitcoind mempool.", Value: float64(mempool.Bytes)},
		{Component: "bitcoind", Variant: "regtest", Name: "area21_bitcoind_txindex_synced", Help: "Whether bitcoind -txindex=1 is synced (1=yes, 0=no).", Value: 1},
	}
	detail := fmt.Sprintf("chain=%s height=%d->%d balance=%.2fBTC txindex=true", info.Chain, info.Blocks, after.Blocks, balance)
	return after.Blocks, detail, samples, nil
}

func waitTxindexSynced(ctx context.Context, client *http.Client, env lab.Env) error {
	// WHY: bitcoind indexes a new block asynchronously, so txindex can trail the tip right after mining.
	deadline := time.Now().Add(10 * time.Second)
	for {
		var indexes map[string]struct {
			Synced bool `json:"synced"`
		}
		if err := bitcoinRPC(ctx, client, env, "getindexinfo", nil, &indexes); err != nil {
			return err
		}
		idx, ok := indexes["txindex"]
		if !ok {
			return errors.New("txindex is not enabled")
		}
		if idx.Synced {
			return nil
		}
		if time.Now().After(deadline) {
			return errors.New("txindex did not sync to the tip")
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(100 * time.Millisecond):
		}
	}
}

func checkBitcoindZMQ(ctx context.Context, client *http.Client, env lab.Env) (int, string, []MetricSample, error) {
	sub, err := dialZMQSub(ctx, env.Endpoints.BitcoindZMQBlock, "rawblock")
	if err != nil {
		return 0, "", nil, err
	}
	defer sub.Close()
	// WHY: kubectl port-forward accepts TCP even when nothing listens in the pod; only a delivered message proves the port.
	txSub, err := dialZMQSub(ctx, env.Endpoints.BitcoindZMQTx, "rawtx")
	if err != nil {
		return 0, "", nil, err
	}
	defer txSub.Close()

	var addr string
	if err := bitcoinRPC(ctx, client, env, "getnewaddress", nil, &addr); err != nil {
		return 0, "", nil, fmt.Errorf("zmq mine address: %w", err)
	}
	mineStart := time.Now()
	var hashes []string
	if err := bitcoinRPC(ctx, client, env, "generatetoaddress", []any{1, addr}, &hashes); err != nil {
		return 0, "", nil, fmt.Errorf("zmq trigger mine: %w", err)
	}
	if len(hashes) == 0 {
		return 0, "", nil, fmt.Errorf("zmq trigger mine returned no block hash")
	}
	wantHash := hashes[0]

	deadline := time.Now().Add(10 * time.Second)
	for {
		parts, err := sub.ReadMultipart(deadline)
		if err != nil {
			return 0, "", nil, fmt.Errorf("receive zmq rawblock for %.12s: %w", wantHash, err)
		}
		if len(parts) < 2 || string(parts[0]) != "rawblock" {
			continue
		}
		gotHash, err := blockHeaderHashHex(parts[1])
		if err != nil {
			return 0, "", nil, err
		}
		if gotHash != wantHash {
			continue
		}
		deliveryDur := time.Since(mineStart)
		txBytes, err := readTxInBlock(txSub, parts[1], deadline)
		if err != nil {
			return 0, "", nil, err
		}

		var after struct {
			Blocks int `json:"blocks"`
		}
		if err := bitcoinRPC(ctx, client, env, "getblockchaininfo", nil, &after); err != nil {
			return 0, "", nil, err
		}

		samples := []MetricSample{
			{Component: "bitcoind", Variant: "regtest", Name: "area21_bitcoind_zmq_block_delivery_seconds", Help: "End-to-end ZMQ rawblock delivery latency after mining a block.", Value: deliveryDur.Seconds()},
			{Component: "bitcoind", Variant: "regtest", Name: "area21_bitcoind_zmq_block_bytes", Help: "Byte size of the verified ZMQ rawblock frame.", Value: float64(len(parts[1]))},
			{Component: "bitcoind", Variant: "regtest", Name: "area21_bitcoind_zmq_verified", Help: "Whether ZMQ rawblock header hash cryptographically matched RPC block hash (1=yes).", Value: 1},
		}
		if after.Blocks > 0 {
			samples = append(samples, MetricSample{
				Component: "bitcoind", Variant: "regtest", Name: "area21_bitcoind_block_height", Help: "Verified bitcoind regtest block height.", Value: float64(after.Blocks),
			})
		}
		detail := fmt.Sprintf("rawblock verified hash=%.12s (%dB in %s) rawtx verified (%dB)", gotHash, len(parts[1]), deliveryDur.Round(time.Millisecond), txBytes)
		return after.Blocks, detail, samples, nil
	}
}

func readTxInBlock(sub *zmqSubConn, rawBlock []byte, deadline time.Time) (int, error) {
	for {
		parts, err := sub.ReadMultipart(deadline)
		if err != nil {
			return 0, fmt.Errorf("receive zmq rawtx of the mined block: %w", err)
		}
		if len(parts) < 2 || string(parts[0]) != "rawtx" || len(parts[1]) == 0 {
			continue
		}
		if bytes.Contains(rawBlock[80:], parts[1]) {
			return len(parts[1]), nil
		}
	}
}

func checkCLNSyncAndChannel(ctx context.Context, client *http.Client, env lab.Env, minHeight int) (string, []MetricSample, error) {
	aliceHeight, err := waitCLNHeight(ctx, client, env.Endpoints.CLNAliceREST, env.Credentials.CLNAliceRune, "cln-alice", minHeight)
	if err != nil {
		return "", nil, err
	}
	bobHeight, err := waitCLNHeight(ctx, client, env.Endpoints.CLNBobREST, env.Credentials.CLNBobRune, "cln-bob", minHeight)
	if err != nil {
		return "", nil, err
	}

	channels, err := listCLNChannels(ctx, client, env.Endpoints.CLNAliceREST, env.Credentials.CLNAliceRune)
	if err != nil {
		return "", nil, fmt.Errorf("cln-alice listpeerchannels: %w", err)
	}
	activeCount := 0
	var matched *clnChannel
	for i := range channels {
		ch := &channels[i]
		if ch.State != "CHANNELD_NORMAL" {
			continue
		}
		activeCount++
		if env.Credentials.CLNBobPubKey == "" || ch.PeerID == env.Credentials.CLNBobPubKey {
			if matched == nil {
				matched = ch
			}
		}
	}
	if matched == nil {
		return "", nil, fmt.Errorf("no CHANNELD_NORMAL channel to cln-bob found on cln-alice (count=%d)", len(channels))
	}

	totalSats := float64(matched.TotalMsat) / 1000.0
	localSats := float64(matched.ToUsMsat) / 1000.0
	remoteSats := float64(max(matched.TotalMsat-matched.ToUsMsat, 0)) / 1000.0
	aliceLag := max(minHeight-aliceHeight, 0)
	bobLag := max(minHeight-bobHeight, 0)

	samples := []MetricSample{
		{Component: "lightning", Variant: "cln", Name: "area21_ln_block_height", Help: "Synced block height of the Lightning node.", Labels: map[string]string{"node": "cln-alice"}, Value: float64(aliceHeight)},
		{Component: "lightning", Variant: "cln", Name: "area21_ln_block_height", Help: "Synced block height of the Lightning node.", Labels: map[string]string{"node": "cln-bob"}, Value: float64(bobHeight)},
		{Component: "lightning", Variant: "cln", Name: "area21_ln_sync_lag_blocks", Help: "Block height lag between bitcoind tip and Lightning node.", Labels: map[string]string{"node": "cln-alice"}, Value: float64(aliceLag)},
		{Component: "lightning", Variant: "cln", Name: "area21_ln_sync_lag_blocks", Help: "Block height lag between bitcoind tip and Lightning node.", Labels: map[string]string{"node": "cln-bob"}, Value: float64(bobLag)},
		{Component: "lightning", Variant: "cln", Name: "area21_ln_channels_active", Help: "Active CHANNELD_NORMAL channels on the Lightning node.", Labels: map[string]string{"node": "cln-alice"}, Value: float64(activeCount)},
		{Component: "lightning", Variant: "cln", Name: "area21_ln_channel_capacity_sats", Help: "Total capacity in sats of the verified Lightning channel.", Labels: map[string]string{"node": "cln-alice"}, Value: totalSats},
		{Component: "lightning", Variant: "cln", Name: "area21_ln_channel_local_balance_sats", Help: "Local balance in sats on the verified Lightning channel.", Labels: map[string]string{"node": "cln-alice"}, Value: localSats},
		{Component: "lightning", Variant: "cln", Name: "area21_ln_channel_remote_balance_sats", Help: "Remote balance in sats on the verified Lightning channel.", Labels: map[string]string{"node": "cln-alice"}, Value: remoteSats},
	}
	return fmt.Sprintf("alice=%d bob=%d channel=%s cap=%.0fsat local=%.0fsat", aliceHeight, bobHeight, matched.State, totalSats, localSats), samples, nil
}

func waitCLNHeight(ctx context.Context, client *http.Client, baseURL, runeToken, node string, minHeight int) (int, error) {
	deadline := time.Now().Add(15 * time.Second)
	var lastHeight int
	for {
		var info struct {
			Blockheight int    `json:"blockheight"`
			Network     string `json:"network"`
		}
		if err := clnREST(ctx, client, baseURL, runeToken, "getinfo", nil, &info); err != nil {
			return 0, fmt.Errorf("%s getinfo: %w", node, err)
		}
		if info.Network != "regtest" {
			return 0, fmt.Errorf("%s unexpected network=%q", node, info.Network)
		}
		lastHeight = info.Blockheight
		if info.Blockheight >= minHeight {
			return info.Blockheight, nil
		}
		if time.Now().After(deadline) {
			return 0, fmt.Errorf("%s blockheight=%d did not catch up to bitcoind height=%d", node, lastHeight, minHeight)
		}
		select {
		case <-ctx.Done():
			return 0, ctx.Err()
		case <-time.After(500 * time.Millisecond):
		}
	}
}

func checkCLNPayment(ctx context.Context, client *http.Client, env lab.Env) (string, []MetricSample, error) {
	beforeLocalMsat, err := findPeerLocalBalanceMsat(ctx, client, env.Endpoints.CLNAliceREST, env.Credentials.CLNAliceRune, env.Credentials.CLNBobPubKey)
	if err != nil {
		return "", nil, fmt.Errorf("cln-alice balance before payment: %w", err)
	}

	label := fmt.Sprintf("a21-verify-%d", time.Now().UnixNano())
	var inv struct {
		Bolt11      string `json:"bolt11"`
		PaymentHash string `json:"payment_hash"`
	}
	invReq := map[string]any{
		"amount_msat": verifyPayAmount,
		"label":       label,
		"description": "area21 contract verification payment",
	}
	invStart := time.Now()
	if err := clnREST(ctx, client, env.Endpoints.CLNBobREST, env.Credentials.CLNBobRune, "invoice", invReq, &inv); err != nil {
		return "", nil, fmt.Errorf("cln-bob invoice: %w", err)
	}
	invDur := time.Since(invStart)
	if inv.Bolt11 == "" {
		return "", nil, fmt.Errorf("cln-bob returned empty bolt11")
	}

	var pay struct {
		Status          string `json:"status"`
		PaymentPreimage string `json:"payment_preimage"`
	}
	payStart := time.Now()
	if err := clnREST(ctx, client, env.Endpoints.CLNAliceREST, env.Credentials.CLNAliceRune, "pay", map[string]any{"bolt11": inv.Bolt11, "retry_for": payRetrySeconds}, &pay); err != nil {
		return "", nil, fmt.Errorf("cln-alice pay: %w", err)
	}
	payDur := time.Since(payStart)
	if pay.Status != "complete" || pay.PaymentPreimage == "" {
		return "", nil, fmt.Errorf("payment did not settle: status=%q", pay.Status)
	}

	if err := waitBalanceDrop(ctx, client, env, beforeLocalMsat); err != nil {
		return "", nil, err
	}

	payLabels := map[string]string{"sender": "cln-alice", "receiver": "cln-bob"}
	samples := []MetricSample{
		{Component: "lightning", Variant: "cln", Name: "area21_ln_invoice_create_seconds", Help: "Latency to generate a BOLT11 invoice.", Labels: map[string]string{"node": "cln-bob"}, Value: invDur.Seconds()},
		{Component: "lightning", Variant: "cln", Name: "area21_ln_payment_settle_seconds", Help: "End-to-end BOLT11 payment settlement latency.", Labels: payLabels, Value: payDur.Seconds()},
		{Component: "lightning", Variant: "cln", Name: "area21_ln_payment_settled_msat", Help: "Amount settled in millisatoshis during verification.", Labels: payLabels, Value: float64(verifyPayAmount)},
		{Component: "lightning", Variant: "cln", Name: "area21_ln_balance_delta_verified", Help: "Whether sender local channel balance decreased by at least the settled payment amount (1=yes).", Labels: payLabels, Value: 1},
	}
	return fmt.Sprintf("settled %dmsat hash=%.12s delta_ok=true", verifyPayAmount, inv.PaymentHash), samples, nil
}

func waitBalanceDrop(ctx context.Context, client *http.Client, env lab.Env, beforeMsat int64) error {
	// WHY: CLN pay returns on update_fulfill_htlc slightly before commitment revocation updates to_us_msat.
	deadline := time.Now().Add(5 * time.Second)
	for {
		afterMsat, err := findPeerLocalBalanceMsat(ctx, client, env.Endpoints.CLNAliceREST, env.Credentials.CLNAliceRune, env.Credentials.CLNBobPubKey)
		if err != nil {
			return fmt.Errorf("cln-alice balance after payment: %w", err)
		}
		if beforeMsat-afterMsat >= verifyPayAmount {
			return nil
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("cln-alice channel balance did not drop by %dmsat: before=%d after=%d", verifyPayAmount, beforeMsat, afterMsat)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(100 * time.Millisecond):
		}
	}
}

type clnChannel struct {
	State     string
	PeerID    string
	TotalMsat int64
	ToUsMsat  int64
}

func listCLNChannels(ctx context.Context, client *http.Client, baseURL, runeToken string) ([]clnChannel, error) {
	var resp struct {
		Channels []struct {
			State     string          `json:"state"`
			PeerID    string          `json:"peer_id"`
			TotalMsat json.RawMessage `json:"total_msat"`
			ToUsMsat  json.RawMessage `json:"to_us_msat"`
		} `json:"channels"`
	}
	if err := clnREST(ctx, client, baseURL, runeToken, "listpeerchannels", nil, &resp); err != nil {
		return nil, err
	}
	out := make([]clnChannel, 0, len(resp.Channels))
	for _, ch := range resp.Channels {
		out = append(out, clnChannel{
			State:     ch.State,
			PeerID:    ch.PeerID,
			TotalMsat: parseCLNMsat(ch.TotalMsat),
			ToUsMsat:  parseCLNMsat(ch.ToUsMsat),
		})
	}
	return out, nil
}

func findPeerLocalBalanceMsat(ctx context.Context, client *http.Client, baseURL, runeToken, peerID string) (int64, error) {
	channels, err := listCLNChannels(ctx, client, baseURL, runeToken)
	if err != nil {
		return 0, err
	}
	for _, ch := range channels {
		if ch.State != "CHANNELD_NORMAL" {
			continue
		}
		if peerID == "" || ch.PeerID == peerID {
			return ch.ToUsMsat, nil
		}
	}
	return 0, fmt.Errorf("no CHANNELD_NORMAL channel to %s", peerID)
}

func parseCLNMsat(raw json.RawMessage) int64 {
	s := strings.TrimSpace(string(raw))
	if s == "" || s == "null" {
		return 0
	}
	if n, err := strconv.ParseInt(s, 10, 64); err == nil {
		return n
	}
	s = strings.Trim(s, `"`)
	s = strings.TrimSuffix(s, "msat")
	n, _ := strconv.ParseInt(s, 10, 64)
	return n
}

func checkIngressRoute(ctx context.Context, client *http.Client, url, hostHeader, relayName string) (string, []MetricSample, error) {
	// WHY: fast-starting pods can pass readiness before Traefik syncs the new Ingress/EndpointSlice.
	deadline := time.Now().Add(10 * time.Second)
	var lastErr error
	for {
		start := time.Now()
		detail, _, err := checkRelayNIP11(ctx, client, url, hostHeader, relayName)
		if err == nil {
			dur := time.Since(start)
			samples := []MetricSample{
				{Component: "nostr-relay", Variant: relayName, Name: "area21_nostr_ingress_latency_seconds", Help: "Traefik Ingress NIP-11 HTTP roundtrip latency.", Value: dur.Seconds()},
			}
			return detail, samples, nil
		}
		lastErr = err
		if time.Now().After(deadline) {
			return "", nil, lastErr
		}
		select {
		case <-ctx.Done():
			return "", nil, ctx.Err()
		case <-time.After(250 * time.Millisecond):
		}
	}
}

func checkRelayNIP11(ctx context.Context, client *http.Client, url, hostHeader, relayName string) (string, []MetricSample, error) {
	start := time.Now()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return "", nil, err
	}
	req.Header.Set("Accept", "application/nostr+json")
	if hostHeader != "" {
		req.Host = hostHeader
	}
	resp, err := client.Do(req)
	if err != nil {
		return "", nil, err
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(io.LimitReader(resp.Body, maxNIP11BodyBytes))
	if err != nil {
		return "", nil, err
	}
	if resp.StatusCode/100 != 2 {
		return "", nil, fmt.Errorf("status %d: %s", resp.StatusCode, bytes.TrimSpace(body))
	}
	var doc struct {
		Name          string `json:"name"`
		SupportedNIPs []int  `json:"supported_nips"`
	}
	if err := json.Unmarshal(body, &doc); err != nil {
		return "", nil, fmt.Errorf("decode nip11 json: %w", err)
	}
	if !slices.Contains(doc.SupportedNIPs, 1) || !slices.Contains(doc.SupportedNIPs, 11) {
		return "", nil, fmt.Errorf("nip11 document must advertise NIP-01 and NIP-11, got supported_nips=%v", doc.SupportedNIPs)
	}
	dur := time.Since(start)
	samples := []MetricSample{
		{Component: "nostr-relay", Variant: relayName, Name: "area21_nostr_nip11_supported_nips_count", Help: "Number of NIPs advertised by the relay NIP-11 document.", Value: float64(len(doc.SupportedNIPs))},
		{Component: "nostr-relay", Variant: relayName, Name: "area21_nostr_nip11_latency_seconds", Help: "Latency to fetch and decode the relay NIP-11 metadata document.", Value: dur.Seconds()},
	}
	return fmt.Sprintf("name=%q nips=%v", doc.Name, doc.SupportedNIPs), samples, nil
}

func checkRelayNIP01(ctx context.Context, wsURL, relayName string) (string, []MetricSample, error) {
	dialer := websocket.Dialer{HandshakeTimeout: 10 * time.Second}
	conn, _, err := dialer.DialContext(ctx, wsURL, nil)
	if err != nil {
		return "", nil, fmt.Errorf("connect %s: %w", wsURL, err)
	}
	defer conn.Close()
	_ = conn.SetReadDeadline(time.Now().Add(10 * time.Second))
	_ = conn.SetWriteDeadline(time.Now().Add(10 * time.Second))

	sk := nostr.Generate()
	ev := nostr.Event{
		CreatedAt: nostr.Now(),
		Kind:      nostr.KindTextNote,
		Content:   "area21 nip01 contract check",
	}
	if err := nostrwire.Sign(&ev, sk); err != nil {
		return "", nil, err
	}

	pubStart := time.Now()
	if err := conn.WriteJSON([]any{"EVENT", ev}); err != nil {
		return "", nil, fmt.Errorf("publish event: %w", err)
	}
	ok, msg, err := readOK(conn)
	if err != nil || !ok {
		return "", nil, fmt.Errorf("publish event rejected: ok=%t msg=%q err=%v", ok, msg, err)
	}
	pubDur := time.Since(pubStart)

	reqStart := time.Now()
	if err := conn.WriteJSON([]any{"REQ", "nip01-sub", nostr.Filter{IDs: []nostr.ID{ev.ID}}}); err != nil {
		return "", nil, fmt.Errorf("query event: %w", err)
	}
	got, err := readSubscribedEvent(conn, "nip01-sub")
	if err != nil {
		return "", nil, fmt.Errorf("query event: %w", err)
	}
	reqDur := time.Since(reqStart)
	if got.ID != ev.ID || got.Content != ev.Content {
		return "", nil, fmt.Errorf("unexpected query result id=%q content=%q", got.ID.Hex(), got.Content)
	}

	badSigRejected, err := verifyBadSigRejected(conn, ev)
	if err != nil {
		return "", nil, err
	}

	samples := []MetricSample{
		{Component: "nostr-relay", Variant: relayName, Name: "area21_nostr_event_publish_seconds", Help: "NIP-01 EVENT publish to OK confirmation latency.", Value: pubDur.Seconds()},
		{Component: "nostr-relay", Variant: relayName, Name: "area21_nostr_req_query_seconds", Help: "NIP-01 REQ query to EVENT+EOSE latency.", Value: reqDur.Seconds()},
		{Component: "nostr-relay", Variant: relayName, Name: "area21_nostr_bad_sig_rejected", Help: "Whether the relay rejected a forged/tampered event signature (1=yes).", Value: badSigRejected},
	}
	return fmt.Sprintf("published+queried id=%.12s bad_sig_rejected=%v", ev.ID.Hex(), badSigRejected == 1), samples, nil
}

func checkRelayNIP42(ctx context.Context, wsURL, relayName string) (string, []MetricSample, error) {
	dialer := websocket.Dialer{HandshakeTimeout: 10 * time.Second}
	conn, _, err := dialer.DialContext(ctx, wsURL, nil)
	if err != nil {
		return "", nil, fmt.Errorf("dial %s: %w", wsURL, err)
	}
	defer conn.Close()
	_ = conn.SetReadDeadline(time.Now().Add(10 * time.Second))

	var authFrame []json.RawMessage
	if err := conn.ReadJSON(&authFrame); err != nil || len(authFrame) < 2 {
		return "", nil, fmt.Errorf("expected initial AUTH challenge: %w", err)
	}
	var verb, challenge string
	_ = json.Unmarshal(authFrame[0], &verb)
	_ = json.Unmarshal(authFrame[1], &challenge)
	if verb != "AUTH" || challenge == "" {
		return "", nil, fmt.Errorf("expected AUTH challenge, got verb=%q", verb)
	}

	sk := nostr.Generate()
	note := nostr.Event{CreatedAt: nostr.Now(), Kind: nostr.KindTextNote, Content: "nip42 contract"}
	if err := nostrwire.Sign(&note, sk); err != nil {
		return "", nil, err
	}

	if err := conn.WriteJSON([]any{"EVENT", note}); err != nil {
		return "", nil, err
	}
	ok, msg, err := readOK(conn)
	if err != nil || ok || !strings.HasPrefix(msg, "auth-required:") {
		return "", nil, fmt.Errorf("expected auth-required EVENT rejection, got ok=%t msg=%q err=%v", ok, msg, err)
	}

	if err := conn.WriteJSON([]any{"REQ", "unauth-sub", nostr.Filter{IDs: []nostr.ID{note.ID}}}); err != nil {
		return "", nil, err
	}
	closedMsg, err := readClosed(conn, "unauth-sub")
	if err != nil || !strings.HasPrefix(closedMsg, "auth-required:") {
		return "", nil, fmt.Errorf("expected auth-required REQ CLOSED, got msg=%q err=%v", closedMsg, err)
	}

	authEv := nostr.Event{
		CreatedAt: nostr.Now(),
		Kind:      nostr.KindClientAuthentication,
		Tags:      nostr.Tags{{"relay", wsURL}, {"challenge", challenge}},
	}
	if err := nostrwire.Sign(&authEv, sk); err != nil {
		return "", nil, err
	}
	authStart := time.Now()
	if err := conn.WriteJSON([]any{"AUTH", authEv}); err != nil {
		return "", nil, err
	}
	ok, msg, err = readOK(conn)
	if err != nil || !ok {
		return "", nil, fmt.Errorf("AUTH rejected: ok=%t msg=%q err=%v", ok, msg, err)
	}
	authDur := time.Since(authStart)

	pubStart := time.Now()
	if err := conn.WriteJSON([]any{"EVENT", note}); err != nil {
		return "", nil, err
	}
	ok, msg, err = readOK(conn)
	if err != nil || !ok {
		return "", nil, fmt.Errorf("authenticated EVENT rejected: ok=%t msg=%q err=%v", ok, msg, err)
	}
	pubDur := time.Since(pubStart)

	reqStart := time.Now()
	if err := conn.WriteJSON([]any{"REQ", "authed-sub", nostr.Filter{IDs: []nostr.ID{note.ID}}}); err != nil {
		return "", nil, err
	}
	got, err := readSubscribedEvent(conn, "authed-sub")
	if err != nil || got.ID != note.ID {
		return "", nil, fmt.Errorf("authenticated REQ query failed: got=%q err=%v", got.ID.Hex(), err)
	}
	reqDur := time.Since(reqStart)

	badSigRejected, err := verifyBadSigRejected(conn, note)
	if err != nil {
		return "", nil, err
	}

	samples := []MetricSample{
		{Component: "nostr-relay", Variant: relayName, Name: "area21_nostr_event_publish_seconds", Help: "NIP-01 EVENT publish to OK confirmation latency.", Value: pubDur.Seconds()},
		{Component: "nostr-relay", Variant: relayName, Name: "area21_nostr_req_query_seconds", Help: "NIP-01 REQ query to EVENT+EOSE latency.", Value: reqDur.Seconds()},
		{Component: "nostr-relay", Variant: relayName, Name: "area21_nostr_bad_sig_rejected", Help: "Whether the relay rejected a forged/tampered event signature (1=yes).", Value: badSigRejected},
		{Component: "nostr-relay", Variant: relayName, Name: "area21_nostr_nip42_unauth_rejected", Help: "Whether the relay rejected unauthenticated EVENT and REQ before NIP-42 AUTH (1=yes).", Value: 1},
		{Component: "nostr-relay", Variant: relayName, Name: "area21_nostr_nip42_auth_latency_seconds", Help: "NIP-42 AUTH handshake confirmation latency.", Value: authDur.Seconds()},
	}
	return fmt.Sprintf("rejected-unauth-event+req + authed-roundtrip id=%.12s bad_sig_rejected=%v", note.ID.Hex(), badSigRejected == 1), samples, nil
}

func verifyBadSigRejected(conn *websocket.Conn, valid nostr.Event) (float64, error) {
	tampered := valid
	tampered.Content = valid.Content + " [tampered]"
	tampered.ID = nostrwire.EventID(tampered)
	if err := conn.WriteJSON([]any{"EVENT", tampered}); err != nil {
		return 0, fmt.Errorf("send forged event: %w", err)
	}
	ok, msg, err := readOK(conn)
	if err != nil {
		return 0, fmt.Errorf("read forged event OK: %w", err)
	}
	if ok {
		return 0, fmt.Errorf("relay accepted forged event signature: msg=%q", msg)
	}
	if !strings.HasPrefix(msg, "invalid:") {
		return 0, fmt.Errorf("forged event refused for another reason than its signature: msg=%q", msg)
	}
	return 1, nil
}

func readOK(conn *websocket.Conn) (bool, string, error) {
	var frame []json.RawMessage
	if err := conn.ReadJSON(&frame); err != nil {
		return false, "", err
	}
	if len(frame) < 4 {
		return false, "", fmt.Errorf("short OK frame len=%d", len(frame))
	}
	var verb, msg string
	var accepted bool
	_ = json.Unmarshal(frame[0], &verb)
	_ = json.Unmarshal(frame[2], &accepted)
	_ = json.Unmarshal(frame[3], &msg)
	if verb != "OK" {
		return false, "", fmt.Errorf("expected OK frame, got %q", verb)
	}
	return accepted, msg, nil
}

func readClosed(conn *websocket.Conn, wantSub string) (string, error) {
	var frame []json.RawMessage
	if err := conn.ReadJSON(&frame); err != nil {
		return "", err
	}
	if len(frame) < 3 {
		return "", fmt.Errorf("short CLOSED frame len=%d", len(frame))
	}
	var verb, sub, msg string
	_ = json.Unmarshal(frame[0], &verb)
	_ = json.Unmarshal(frame[1], &sub)
	_ = json.Unmarshal(frame[2], &msg)
	if verb != "CLOSED" || sub != wantSub {
		return "", fmt.Errorf("expected CLOSED %q, got %q %q", wantSub, verb, sub)
	}
	return msg, nil
}

func readSubscribedEvent(conn *websocket.Conn, wantSub string) (nostr.Event, error) {
	var found nostr.Event
	for {
		var frame []json.RawMessage
		if err := conn.ReadJSON(&frame); err != nil {
			return nostr.Event{}, err
		}
		if len(frame) < 2 {
			return nostr.Event{}, fmt.Errorf("short subscription frame len=%d", len(frame))
		}
		var verb, sub string
		_ = json.Unmarshal(frame[0], &verb)
		_ = json.Unmarshal(frame[1], &sub)
		if sub != wantSub {
			continue
		}
		switch verb {
		case "EVENT":
			if len(frame) >= 3 {
				var err error
				if found, err = nostrwire.DecodeEvent(frame[2]); err != nil {
					return nostr.Event{}, err
				}
			}
		case "EOSE":
			if found.ID == nostr.ZeroID {
				return nostr.Event{}, fmt.Errorf("received EOSE without matching event")
			}
			return found, nil
		case "CLOSED":
			return nostr.Event{}, fmt.Errorf("subscription closed unexpectedly")
		}
	}
}

func bitcoinRPC(ctx context.Context, client *http.Client, env lab.Env, method string, params []any, dst any) error {
	if params == nil {
		params = []any{}
	}
	payload, err := json.Marshal(map[string]any{
		"jsonrpc": "1.0",
		"id":      "area21",
		"method":  method,
		"params":  params,
	})
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, env.Endpoints.BitcoindRPC, bytes.NewReader(payload))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.SetBasicAuth(env.Credentials.BitcoindRPCUser, env.Credentials.BitcoindRPCPass)

	resp, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("bitcoind rpc %s: %w", method, err)
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return err
	}
	if resp.StatusCode/100 != 2 {
		return fmt.Errorf("bitcoind rpc %s status %d: %s", method, resp.StatusCode, bytes.TrimSpace(body))
	}
	var rpcResp struct {
		Result json.RawMessage `json:"result"`
		Error  *struct {
			Code    int    `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := json.Unmarshal(body, &rpcResp); err != nil {
		return fmt.Errorf("decode bitcoind rpc %s: %w", method, err)
	}
	if rpcResp.Error != nil {
		return fmt.Errorf("bitcoind rpc %s (%d): %s", method, rpcResp.Error.Code, rpcResp.Error.Message)
	}
	if dst != nil {
		if err := json.Unmarshal(rpcResp.Result, dst); err != nil {
			return fmt.Errorf("decode bitcoind rpc %s result: %w", method, err)
		}
	}
	return nil
}

func clnREST(ctx context.Context, client *http.Client, baseURL, runeToken, method string, params map[string]any, dst any) error {
	if params == nil {
		params = map[string]any{}
	}
	payload, err := json.Marshal(params)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(baseURL, "/")+"/v1/"+method, bytes.NewReader(payload))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Rune", runeToken)

	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return err
	}
	if resp.StatusCode/100 != 2 {
		return fmt.Errorf("status %d: %s", resp.StatusCode, bytes.TrimSpace(body))
	}
	if dst != nil {
		if err := json.Unmarshal(body, dst); err != nil {
			return fmt.Errorf("decode clnrest %s: %w", method, err)
		}
	}
	return nil
}
