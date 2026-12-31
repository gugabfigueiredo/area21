package verify

import (
	"cmp"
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

	"github.com/gugabfigueiredo/area21/versions"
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

func TestTargetFor(t *testing.T) {
	base := versions.Manifest{Components: map[string]versions.Component{"bitcoind": {Repository: "bitcoin/bitcoin", Tag: "28.1"}, "strfry": {Repository: "dockurr/strfry", Tag: "1.0.4"}}}
	newer := versions.Manifest{Components: map[string]versions.Component{"bitcoind": {Repository: "bitcoin/bitcoin", Tag: "29.0"}, "my-relay": {Repository: "a21-part/my-relay", Tag: "1"}}}
	tt := []struct {
		name           string
		manifest       versions.Manifest
		components     []string
		outside        []string
		expectedOutput string
	}{
		{name: "pinned images - should be the baseline", manifest: base, components: []string{"bitcoind", "strfry"}, expectedOutput: "baseline"},
		{name: "another version - should name it", manifest: newer, components: []string{"bitcoind"}, expectedOutput: "override:bitcoind=29.0"},
		{name: "outside part next to pinned images - should be named after the part", manifest: base, components: []string{"bitcoind", "my-relay"}, outside: []string{"my-relay"}, expectedOutput: "my-relay"},
		{name: "outside part next to another version - should name both", manifest: newer, components: []string{"bitcoind", "my-relay"}, outside: []string{"my-relay"}, expectedOutput: "my-relay+override:bitcoind=29.0"},
	}
	for _, tc := range tt {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.expectedOutput, TargetFor(base, tc.manifest, tc.components, tc.outside))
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

	pinned := versions.Manifest{Components: map[string]versions.Component{
		"bitcoind": {Repository: "bitcoin/bitcoin", Tag: "28.1"},
		"cln":      {Repository: "elementsproject/lightningd", Tag: "v24.11.1"},
	}}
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
				"area21_contract_status": map[string]any{"metrics": []map[string]any{{"value": "1"}}},
				"area21_contract_images": map[string]any{"metrics": []map[string]any{{"labels": map[string]string{"images": "bitcoind=bitcoin/bitcoin:28.1"}, "value": "1"}}},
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

	seeded, err := SeedCatalog(context.Background(), cfg, pinned, "baseline", false)
	require.NoError(t, err)
	assert.Equal(t, len(Catalog())-1, seeded)

	pushed = nil
	results := []Result{
		{
			Seam:     "bitcoind<->cln",
			Check:    "sync-and-channel",
			Images:   "cln=x:1",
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

	assert.Contains(t, pushed[0].Body, `area21_contract_images{images="cln=x:1"} 1`+"\n")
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
						{"labels": map[string]string{"job": "lab-state"}, "health": "up"},
						{"labels": map[string]string{"job": "lab-usage"}, "health": "up"},
						{"labels": map[string]string{"job": "lab-logs"}, "health": "up"},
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
		case r.URL.Path == "/api/v1/query":
			assert.Equal(t, "prometheus.localhost", r.Host)
			assert.Equal(t, "sum(increase(loki_write_dropped_entries_total[10m]))", r.URL.Query().Get("query"))
			_, _ = w.Write([]byte(`{"data":{"result":[{"value":[1797933600,"0"]}]}}`))
		case r.URL.Path == "/api/datasources/proxy/uid/loki/loki/api/v1/labels":
			assert.Equal(t, "grafana.localhost", r.Host)
			_, _ = w.Write([]byte(`{"status":"success"}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	results := CheckObservability(context.Background(), srv.Client(), srv.URL, "prometheus.localhost", srv.URL, "grafana.localhost")
	require.Len(t, results, 2)
	assert.True(t, AllPassed(results))
	assert.Equal(t, "M2", results[0].Milestone)
	assert.Equal(t, "activeTargets=4 up=pushgateway,lab-state,lab-usage,lab-logs", results[0].Detail)
	assert.Equal(t, "M2", results[1].Milestone)
	assert.Equal(t, "dashboards=7 (area21-roadmap,area21-lab,area21-tests,area21-run,area21-bitcoind,area21-lightning,area21-nostr) contract_series=36", results[1].Detail)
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

func TestSeedCatalog_OutdatedResults(t *testing.T) {
	const proven = "strfry=dockurr/strfry:1.0.4"
	tt := []struct {
		name             string
		target           string
		status           string
		images           string
		check            string
		variant          string
		tag              string
		reset            bool
		expectedRequests []string
	}{
		{name: "proven with the pinned image - should keep the result", target: "baseline", status: "1", images: proven, tag: "1.0.4"},
		{
			name: "pin moved since the result - should return it to planned and drop its metrics", target: "baseline", status: "1", images: proven, tag: "1.0.5",
			expectedRequests: []string{"PUT area21_contracts baseline M1 nostr-relay nip11-info strfry", "DELETE area21_components baseline nostr-relay strfry"},
		},
		{
			name: "result without recorded images - should return it to planned", target: "baseline", status: "1", tag: "1.0.4",
			expectedRequests: []string{"PUT area21_contracts baseline M1 nostr-relay nip11-info strfry", "DELETE area21_components baseline nostr-relay strfry"},
		},
		{name: "already planned - should leave it", target: "baseline", status: "-1", tag: "1.0.4"},
		{name: "override of this component - should keep the result", target: "override:strfry=1.0.5", status: "1", images: "strfry=dockurr/strfry:1.0.5", tag: "1.0.4"},
		{
			name: "override whose other component was re-pinned - should remove the result and its metrics", target: "override:bitcoind=29.0", status: "1", images: "bitcoind=bitcoin/bitcoin:29.0,strfry=dockurr/strfry:1.0.4", tag: "1.0.5",
			expectedRequests: []string{"DELETE area21_contracts override:bitcoind=29.0 M1 nostr-relay nip11-info strfry", "DELETE area21_components override:bitcoind=29.0 nostr-relay strfry", "PUT area21_contracts override:bitcoind=29.0 M1 nostr-relay nip11-info strfry"},
		},
		{
			name: "override of a component whose repository moved - should remove the result", target: "override:strfry=1.0.5", status: "1", images: "strfry=old/strfry:1.0.5", tag: "1.0.4",
			expectedRequests: []string{"DELETE area21_contracts override:strfry=1.0.5 M1 nostr-relay nip11-info strfry", "DELETE area21_components override:strfry=1.0.5 nostr-relay strfry", "PUT area21_contracts override:strfry=1.0.5 M1 nostr-relay nip11-info strfry"},
		},
		{name: "override by full image - should keep the result", target: "override:strfry=mine/strfry:1", status: "1", images: "strfry=mine/strfry:1", tag: "1.0.4"},
		{
			name: "contract is no longer in the catalog - should remove the result", target: "baseline", check: "nip99-gone", status: "1", images: proven, tag: "1.0.4",
			expectedRequests: []string{"DELETE area21_contracts baseline M1 nostr-relay nip99-gone strfry", "PUT area21_contracts baseline M1 nostr-relay nip11-info strfry"},
		},
		{
			name: "result of a part area21 does not ship - should keep it", target: "my-relay", variant: "my-relay", status: "1", images: "my-relay=a21-part/my-relay:1", tag: "1.0.5",
			expectedRequests: []string{"PUT area21_contracts my-relay M1 nostr-relay nip11-info strfry"},
		},
		{
			name: "contract of such a part that is no longer in the catalog - should remove the result", target: "my-relay", variant: "my-relay", check: "nip99-gone", status: "1", images: "my-relay=a21-part/my-relay:1", tag: "1.0.4",
			expectedRequests: []string{"DELETE area21_contracts my-relay M1 nostr-relay nip99-gone my-relay", "PUT area21_contracts my-relay M1 nostr-relay nip11-info strfry"},
		},
		{
			name: "reset - should drop the metrics too", target: "baseline", status: "1", images: proven, tag: "1.0.4", reset: true,
			expectedRequests: []string{"PUT area21_contracts baseline M1 nostr-relay nip11-info strfry", "DELETE area21_components baseline nostr-relay strfry"},
		},
	}

	for _, tc := range tt {
		t.Run(tc.name, func(t *testing.T) {
			var requests []string
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method == http.MethodGet {
					_ = json.NewEncoder(w).Encode(map[string]any{"data": []map[string]any{{
						"labels":                 map[string]string{"job": pushJobName, "target": tc.target, "milestone": "M1", "seam": "nostr-relay", "check": cmp.Or(tc.check, "nip11-info"), "variant": cmp.Or(tc.variant, "strfry")},
						"area21_contract_status": map[string]any{"metrics": []map[string]any{{"value": tc.status}}},
						"area21_contract_images": map[string]any{"metrics": []map[string]any{{"labels": map[string]string{"images": tc.images}}}},
					}}})
					return
				}
				if req := r.Method + " " + decodePushPath(t, r.URL.Path); strings.HasSuffix(req, "nip11-info strfry") || r.Method == http.MethodDelete {
					requests = append(requests, req)
				}
			}))
			defer srv.Close()

			m := versions.Manifest{Components: map[string]versions.Component{"strfry": {Repository: "dockurr/strfry", Tag: tc.tag}}}
			_, err := SeedCatalog(context.Background(), PushConfig{BaseURL: srv.URL, HTTPClient: srv.Client()}, m, tc.target, tc.reset)
			require.NoError(t, err)
			assert.Equal(t, tc.expectedRequests, requests)
		})
	}
}

func TestPublishResults_FailedPush(t *testing.T) {
	results := []Result{
		{Seam: "bitcoind", Check: "rpc-and-mine", Err: errors.New("boom")},
		{Seam: "bitcoind", Check: "zmq-endpoints", Err: errors.New("boom")},
		{Seam: "cln<->cln", Check: "bolt11-payment", Err: errors.New("boom")},
	}
	ctx, cancel := context.WithCancel(context.Background())
	var requests []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		cancel()
		requests = append(requests, r.Method+" "+decodePushPath(t, r.URL.Path))
		if len(requests) == 2 {
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte("disk full"))
		}
	}))
	defer srv.Close()

	err := PublishResults(ctx, PushConfig{BaseURL: srv.URL, HTTPClient: srv.Client()}, "baseline", results)
	require.EqualError(t, err, "push metric bitcoind/zmq-endpoints status 500: disk full")
	assert.Equal(t, []string{
		"PUT area21_contracts baseline M1 bitcoind rpc-and-mine",
		"PUT area21_contracts baseline M1 bitcoind zmq-endpoints",
		"PUT area21_contracts baseline M1 cln<->cln bolt11-payment",
		"DELETE area21_components baseline bitcoind regtest",
		"DELETE area21_components baseline lightning cln",
	}, requests)
}

func TestProbeObservability_Refusals(t *testing.T) {
	t.Run("pushgateway target is down - should fail", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			_, _ = w.Write([]byte(`{"data":{"activeTargets":[{"labels":{"job":"pushgateway"},"health":"down"}]}}`))
		}))
		defer srv.Close()
		output, err := probePrometheusTargets(context.Background(), srv.Client(), srv.URL, "")
		require.EqualError(t, err, "prometheus cannot read pushgateway yet (activeTargets=1)")
		assert.Empty(t, output)
	})

	t.Run("one of two nodes does not report - should fail", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			_, _ = w.Write([]byte(`{"data":{"activeTargets":[{"labels":{"job":"pushgateway"},"health":"up"},{"labels":{"job":"lab-state"},"health":"up"},{"labels":{"job":"lab-usage"},"health":"down"},{"labels":{"job":"lab-usage"},"health":"up"}]}}`))
		}))
		defer srv.Close()
		output, err := probePrometheusTargets(context.Background(), srv.Client(), srv.URL, "")
		require.EqualError(t, err, "prometheus cannot read lab-usage yet (activeTargets=4)")
		assert.Empty(t, output)
	})

	t.Run("grafana serves another dashboard - should fail", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			_, _ = w.Write([]byte(`{"dashboard":{"uid":"home"}}`))
		}))
		defer srv.Close()
		output, err := probeGrafanaDashboards(context.Background(), srv.Client(), srv.URL, "")
		require.EqualError(t, err, `unexpected dashboard uid "home" (want "area21-roadmap")`)
		assert.Empty(t, output)
	})
}

func TestProbeGrafanaLogs_Refusal(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Path, "/uid/loki/") {
			w.WriteHeader(http.StatusBadGateway)
			_, _ = w.Write([]byte("no loki\n"))
			return
		}
		_, _ = w.Write([]byte(`{"dashboard":{"uid":"` + r.URL.Path[strings.LastIndex(r.URL.Path, "/")+1:] + `"},"data":{"result":[{"value":[1,"36"]}]}}`))
	}))
	defer srv.Close()
	output, err := probeGrafanaDashboards(context.Background(), srv.Client(), srv.URL, "")
	require.EqualError(t, err, "grafana logs query status 502: no loki")
	assert.Empty(t, output)
}

func TestProbeRefusedLogs(t *testing.T) {
	tt := []struct {
		name           string
		status         int
		body           string
		expectedOutput string
		expectedError  error
	}{
		{name: "nothing was sent yet - should pass", status: http.StatusOK, body: `{"data":{"result":[]}}`, expectedOutput: "activeTargets=4 up=pushgateway,lab-state,lab-usage,lab-logs"},
		{name: "some lines were refused - should pass and say how many", status: http.StatusOK, body: `{"data":{"result":[{"value":[1,"2.07"]}]}}`, expectedOutput: "activeTargets=4 up=pushgateway,lab-state,lab-usage,lab-logs (loki refused up to 3 log lines in the last 10 minutes: lost, or read twice after a reader was replaced)"},
		{name: "prometheus refuses the query - should fail", status: http.StatusBadRequest, body: "no", expectedError: errors.New("prometheus refused logs status 400: no")},
		{name: "answer is not json - should fail", status: http.StatusOK, body: "no", expectedError: errors.New("decode prometheus refused logs: invalid character 'o' in literal null (expecting 'u')")},
		{name: "count is not a number - should fail", status: http.StatusOK, body: `{"data":{"result":[{"value":[1,"many"]}]}}`, expectedError: errors.New(`decode prometheus refused logs: strconv.ParseFloat: parsing "many": invalid syntax`)},
	}
	for _, tc := range tt {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/api/v1/targets" {
					_, _ = w.Write([]byte(`{"data":{"activeTargets":[{"labels":{"job":"pushgateway"},"health":"up"},{"labels":{"job":"lab-state"},"health":"up"},{"labels":{"job":"lab-usage"},"health":"up"},{"labels":{"job":"lab-logs"},"health":"up"}]}}`))
					return
				}
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(tc.body))
			}))
			defer srv.Close()
			output, err := probePrometheusTargets(context.Background(), srv.Client(), srv.URL, "")
			if tc.expectedError != nil {
				require.EqualError(t, err, tc.expectedError.Error())
			} else {
				require.NoError(t, err)
			}
			assert.Equal(t, tc.expectedOutput, output)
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
