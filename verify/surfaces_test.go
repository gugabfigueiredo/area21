package verify

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/gugabfigueiredo/area21/lab"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestPublishSurfaces(t *testing.T) {
	const group = "/metrics/job/area21_surfaces/lab@base64/YTIxLWRlbW8"
	found := lab.Surfaces{
		Open:      []lab.Surface{{Part: "strfry", Port: 7777, What: "Nostr relay", Encrypted: "no", Login: `a "b"`, OpenedBy: "part"}},
		Unseen:    []lab.Unseen{{Part: "lnd", Reason: "is stopped"}},
		Scanned:   []string{"strfry"},
		ScannedAt: time.Unix(1700000000, 0),
	}
	tt := []struct {
		name           string
		status         int
		send           func(cfg PushConfig) error
		expectedCall   string
		expectedOutput string
		expectedError  string
	}{
		{
			name: "scan of a lab - should replace what was shown", status: 200, expectedCall: "PUT " + group,
			send: func(cfg PushConfig) error { return PublishSurfaces(context.Background(), cfg, "a21-demo", found) },
			expectedOutput: "# HELP area21_open_surface A TCP port that accepts connections from anyone in the lab.\n# TYPE area21_open_surface gauge\n" +
				`area21_open_surface{encrypted="no",login="a \"b\"",opened_by="part",part="strfry",port="7777",what="Nostr relay"} 1` + "\n" +
				"# HELP area21_surface_unseen A part whose open ports are not, or not all, known.\n# TYPE area21_surface_unseen gauge\n" +
				`area21_surface_unseen{part="lnd",what="NOT KNOWN: is stopped"} 1` + "\n" +
				"# HELP area21_surface_scan_timestamp_seconds When the ports of a part were tried.\n# TYPE area21_surface_scan_timestamp_seconds gauge\n" +
				`area21_surface_scan_timestamp_seconds{part="strfry"} 1700000000` + "\n",
		},
		{
			name: "lab is deleted - should forget it", status: 202, expectedCall: "DELETE " + group,
			send: func(cfg PushConfig) error { return ForgetSurfaces(context.Background(), cfg, "a21-demo") },
		},
		{
			name: "refused - should report the answer", status: 400, expectedCall: "DELETE " + group,
			send:          func(cfg PushConfig) error { return ForgetSurfaces(context.Background(), cfg, "a21-demo") },
			expectedError: "send open surfaces of a21-demo: status 400: no",
		},
	}
	for _, tc := range tt {
		t.Run(tc.name, func(t *testing.T) {
			var call, body string
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				raw, _ := io.ReadAll(r.Body)
				call, body = r.Method+" "+r.URL.Path, string(raw)
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte("no"))
			}))
			defer srv.Close()
			err := tc.send(PushConfig{BaseURL: srv.URL})
			if tc.expectedError != "" {
				require.EqualError(t, err, tc.expectedError)
			} else {
				require.NoError(t, err)
			}
			assert.Equal(t, tc.expectedCall, call)
			assert.Equal(t, tc.expectedOutput, body)
		})
	}
	t.Run("no pushgateway - should refuse", func(t *testing.T) {
		require.EqualError(t, ForgetSurfaces(context.Background(), PushConfig{}, "a21-demo"), "pushgateway url is required")
	})
}
