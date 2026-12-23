package verify

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestTargetLabel(t *testing.T) {
	tt := []struct {
		name           string
		overrides      map[string]string
		expectedOutput string
	}{
		{
			name:           "no overrides - should return baseline",
			overrides:      nil,
			expectedOutput: "baseline",
		},
		{
			name:           "multiple overrides - should sort keys deterministically",
			overrides:      map[string]string{"cln": "v25.02", "bitcoind": "29.0"},
			expectedOutput: "override:bitcoind=29.0,cln=v25.02",
		},
	}

	for _, tc := range tt {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.expectedOutput, TargetLabel(tc.overrides))
		})
	}
}

func TestSeedCatalogAndPublishResults(t *testing.T) {
	type pushedEntry struct {
		Path string
		Body string
	}
	var (
		mu     sync.Mutex
		pushed []pushedEntry
	)

	existingResp := map[string]any{
		"status": "success",
		"data": []map[string]any{
			{
				"labels": map[string]string{
					"job":       pushJobName,
					"target":    "baseline",
					"milestone": "M1",
					"seam":      "bitcoind",
					"check":     "rpc-and-mine",
				},
			},
		},
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "pushgateway.localhost", r.Host)
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/-/ready":
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("OK"))
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/metrics":
			_ = json.NewEncoder(w).Encode(existingResp)
		case r.Method == http.MethodPut && strings.HasPrefix(r.URL.Path, "/metrics/job/"):
			body, err := io.ReadAll(r.Body)
			require.NoError(t, err)
			mu.Lock()
			pushed = append(pushed, pushedEntry{Path: r.URL.Path, Body: string(body)})
			mu.Unlock()
			w.WriteHeader(http.StatusOK)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	fixedNow := time.Date(2026, 12, 22, 10, 0, 0, 0, time.UTC)
	cfg := PushConfig{
		BaseURL:    srv.URL,
		HostHeader: "pushgateway.localhost",
		HTTPClient: srv.Client(),
		Now:        func() time.Time { return fixedNow },
	}

	assert.True(t, PushgatewayReady(context.Background(), cfg))

	seeded, err := SeedCatalog(context.Background(), cfg, "baseline", false)
	require.NoError(t, err)
	assert.Equal(t, len(Catalog())-1, seeded)

	pushed = nil
	results := []Result{
		{
			Seam:     "bitcoind<->cln",
			Check:    "sync-and-channel",
			Passed:   true,
			Duration: 250 * time.Millisecond,
			Metrics: []MetricSample{
				{Component: "lightning", Variant: "cln", Name: "area21_ln_channels_active", Labels: map[string]string{"node": "cln-alice"}, Value: 1},
			},
		},
		{Seam: "cln<->cln", Check: "bolt11-payment", Passed: false, Duration: 1500 * time.Millisecond, Err: errors.New("boom")},
	}
	require.NoError(t, PublishResults(context.Background(), cfg, "baseline", results))
	require.Len(t, pushed, 3)

	wantSeamB64 := base64.RawURLEncoding.EncodeToString([]byte("bitcoind<->cln"))
	assert.Contains(t, pushed[0].Path, "/seam@base64/"+wantSeamB64+"/")
	assert.Contains(t, pushed[0].Body, "area21_contract_status 1\n")
	assert.Contains(t, pushed[0].Body, "area21_contract_duration_seconds 0.250000\n")
	assert.Contains(t, pushed[0].Body, "area21_contract_last_run_timestamp_seconds 1797933600\n")

	assert.Contains(t, pushed[1].Body, "area21_contract_status 0\n")
	assert.Contains(t, pushed[1].Body, "area21_contract_duration_seconds 1.500000\n")

	assert.Contains(t, pushed[2].Path, "/metrics/job/area21_components/")
	assert.Contains(t, pushed[2].Body, `area21_ln_channels_active{node="cln-alice"} 1.000000`+"\n")
}

func TestCheckObservability(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/api/v1/targets":
			assert.Equal(t, "prometheus.localhost", r.Host)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"status": "success",
				"data": map[string]any{
					"activeTargets": []map[string]any{
						{"labels": map[string]string{"job": "pushgateway"}, "health": "up"},
					},
				},
			})
		case strings.HasPrefix(r.URL.Path, "/api/dashboards/uid/"):
			assert.Equal(t, "grafana.localhost", r.Host)
			uid := strings.TrimPrefix(r.URL.Path, "/api/dashboards/uid/")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"dashboard": map[string]any{
					"uid":   uid,
					"title": uid,
				},
			})
		case r.URL.Path == "/api/datasources/proxy/uid/prometheus/api/v1/query":
			_, _ = w.Write([]byte(`{"data":{"result":[{"value":[1797933600,"36"]}]}}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	results := CheckObservability(context.Background(), srv.Client(), srv.URL, "prometheus.localhost", srv.URL, "grafana.localhost")
	require.Len(t, results, 2)
	assert.True(t, AllPassed(results))
	assert.Equal(t, "M2", results[0].Milestone)
	assert.Equal(t, "activeTargets=1 pushgateway=up", results[0].Detail)
	assert.Equal(t, "M2", results[1].Milestone)
	assert.Equal(t, "dashboards=4 (area21-roadmap,area21-bitcoind,area21-lightning,area21-nostr) contract_series=36", results[1].Detail)
}

func TestPublishResults_LeavesNoStaleGreen(t *testing.T) {
	tt := []struct {
		name             string
		results          []Result
		expectedRequests []string
	}{
		{
			name: "same check on two relays - should keep a separate status per relay",
			results: []Result{
				{Seam: "nostr-relay", Check: "nip11-info", Variant: "nostr-rs-relay", Err: errors.New("boom")},
				{Seam: "nostr-relay", Check: "nip11-info", Variant: "strfry", Passed: true},
			},
			expectedRequests: []string{
				"PUT area21_contracts baseline M1 nostr-relay nip11-info nostr-rs-relay",
				"PUT area21_contracts baseline M1 nostr-relay nip11-info strfry",
				"DELETE area21_components baseline nostr-relay nostr-rs-relay",
			},
		},
		{
			name: "every check of a component failed - should delete its previous metrics",
			results: []Result{
				{Seam: "bitcoind", Check: "rpc-and-mine", Err: errors.New("boom")},
				{Seam: "bitcoind", Check: "zmq-endpoints", Err: errors.New("boom")},
				{Seam: "cln<->cln", Check: "bolt11-payment", Err: errors.New("boom")},
			},
			expectedRequests: []string{
				"PUT area21_contracts baseline M1 bitcoind rpc-and-mine",
				"PUT area21_contracts baseline M1 bitcoind zmq-endpoints",
				"PUT area21_contracts baseline M1 cln<->cln bolt11-payment",
				"DELETE area21_components baseline bitcoind regtest",
				"DELETE area21_components baseline lightning cln",
			},
		},
		{
			name: "one check of a component failed - should replace its metrics with the ones just measured",
			results: []Result{
				{Seam: "bitcoind", Check: "rpc-and-mine", Passed: true, Metrics: []MetricSample{{Component: "bitcoind", Variant: "regtest", Name: "area21_bitcoind_block_height", Value: 102}}},
				{Seam: "bitcoind", Check: "zmq-endpoints", Err: errors.New("boom")},
			},
			expectedRequests: []string{
				"PUT area21_contracts baseline M1 bitcoind rpc-and-mine",
				"PUT area21_contracts baseline M1 bitcoind zmq-endpoints",
				"PUT area21_components baseline bitcoind regtest",
			},
		},
	}

	for _, tc := range tt {
		t.Run(tc.name, func(t *testing.T) {
			var requests []string
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				requests = append(requests, r.Method+" "+decodePushPath(t, r.URL.Path))
				w.WriteHeader(http.StatusAccepted)
			}))
			defer srv.Close()

			cfg := PushConfig{BaseURL: srv.URL, HTTPClient: srv.Client()}
			require.NoError(t, PublishResults(context.Background(), cfg, "baseline", tc.results))
			assert.Equal(t, tc.expectedRequests, requests)
		})
	}
}

func decodePushPath(t *testing.T, path string) string {
	t.Helper()
	parts := strings.Split(strings.TrimPrefix(path, "/metrics/job/"), "/")
	out := parts[:1:1]
	for i := 2; i < len(parts); i += 2 {
		v, err := base64.RawURLEncoding.DecodeString(parts[i])
		require.NoError(t, err)
		out = append(out, string(v))
	}
	return strings.Join(out, " ")
}
