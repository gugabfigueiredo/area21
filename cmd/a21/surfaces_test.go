package main

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/gugabfigueiredo/area21/lab"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestPrintSurfaces(t *testing.T) {
	var output bytes.Buffer
	printSurfaces(&output, lab.Surfaces{
		Open:      []lab.Surface{{Part: "strfry", Port: 7777, What: "Nostr relay", Encrypted: "no", Login: "unknown", OpenedBy: "part"}},
		Unseen:    []lab.Unseen{{Part: "lnd", Reason: "is stopped"}},
		Scanned:   []string{"strfry"},
		ScannedAt: time.Unix(0, 0),
	})
	assert.Equal(t, `open surfaces, as an outsider without any key finds them (TCP only): 1 on 1 parts
PART    PORT  WHAT         ENCRYPTED  LOGIN    OPENED BY
strfry  7777  Nostr relay  no         unknown  part
not known: lnd is stopped
`, output.String())
}

func TestRunSurfaces(t *testing.T) {
	kc := filepath.Join(t.TempDir(), "kc.yaml")
	require.NoError(t, os.WriteFile(kc, []byte("current-context: k3d-elsewhere\n"), 0o600))
	const target = "kubectl --kubeconfig "
	outputs := map[string][]byte{
		target + kc + " get namespace a21-demo -o json --ignore-not-found=true": []byte(`{"metadata":{"name":"a21-demo","labels":{"app.kubernetes.io/managed-by":"area21","area21.dev/ephemeral":"true"}}}`),
		target + kc + " -n a21-demo get deployments -o json":                    []byte(`{"items":[]}`),
		target + kc + " -n a21-demo get pods -o json":                           []byte(`{"items":[]}`),
	}
	tt := []struct {
		name          string
		args          []string
		expectedCalls []string
		expectedError string
	}{
		{name: "empty lab by its short name - should show it on the dashboard", args: []string{"surfaces", "demo"}, expectedCalls: []string{"PUT /metrics/job/area21_surfaces/lab@base64/YTIxLWRlbW8"}},
		{name: "without metrics - should only print", args: []string{"surfaces", "a21-demo", "--no-metrics"}},
		{name: "deleted lab - should leave the dashboard", args: []string{"down", "a21-demo"}, expectedCalls: []string{"DELETE /metrics/job/area21_surfaces/lab@base64/YTIxLWRlbW8"}},
		{name: "no lab named - should refuse", args: []string{"surfaces"}, expectedError: "usage: surfaces requires exactly one <lab>"},
	}
	for _, tc := range tt {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("XDG_CACHE_HOME", t.TempDir())
			var calls []string
			srv := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { calls = append(calls, r.Method+" "+r.URL.Path) }))
			defer srv.Close()
			t.Setenv(envPushgatewayURL, srv.URL)
			err := run(context.Background(), append([]string{tc.args[0], "--kubeconfig", kc}, tc.args[1:]...), io.Discard, io.Discard, deps{labRun: &labRunnerStub{outputs: outputs}})
			if tc.expectedError != "" {
				require.EqualError(t, err, tc.expectedError)
			} else {
				require.NoError(t, err)
			}
			assert.Equal(t, tc.expectedCalls, calls)
		})
	}
}
