package journal

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestLoki_Write(t *testing.T) {
	at := time.Unix(1, 5)
	lines := []Line{
		{At: at, Labels: map[string]string{"record": "result", "test": `a "b"`}, Body: map[string]int{"n": 1}},
		{At: at.Add(time.Second), Labels: map[string]string{"record": "light"}, Body: "x\ny"},
	}
	const payload = `{"streams":[{"stream":{"record":"result","test":"a \"b\""},"values":[["1000000005","{\"n\":1}"]]},{"stream":{"record":"light"},"values":[["2000000005","\"x\\ny\""]]}]}`
	for _, tc := range []struct {
		name            string
		lines           []Line
		status          int
		expectedPayload string
		expectedError   string
		expectedRefused bool
	}{
		{name: "loki takes them - should send every line with its labels and time", lines: lines, status: http.StatusNoContent, expectedPayload: payload},
		{name: "loki refuses them - should say that trying again is no use", lines: lines, status: http.StatusBadRequest, expectedPayload: payload, expectedError: "loki refuses these lines: too old", expectedRefused: true},
		{name: "loki is not there - should fail", lines: lines, status: http.StatusNotFound, expectedPayload: payload, expectedError: "write to loki: 404 Not Found: too old"},
		{name: "line that is not json - should send nothing", lines: []Line{{At: at, Body: func() {}}}, expectedError: "encode a line for loki: json: unsupported type: func()"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := ""
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				body, _ := io.ReadAll(r.Body)
				got = string(body)
				assert.Equal(t, "POST /loki/api/v1/push loki.localhost application/json", r.Method+" "+r.URL.Path+" "+r.Host+" "+r.Header.Get("Content-Type"))
				w.WriteHeader(tc.status)
				if tc.status != http.StatusNoContent {
					_, _ = io.WriteString(w, "too old\n")
				}
			}))
			defer server.Close()
			err := Loki{BaseURL: server.URL + "/", HostHeader: "loki.localhost"}.Write(context.Background(), tc.lines)
			assert.Equal(t, tc.expectedPayload, got)
			if tc.expectedError == "" {
				require.NoError(t, err)
				return
			}
			require.EqualError(t, err, tc.expectedError)
			assert.Equal(t, tc.expectedRefused, errors.Is(err, ErrRefused))
		})
	}
	t.Run("no address - should say so", func(t *testing.T) {
		require.EqualError(t, Loki{}.Write(context.Background(), lines), "the address of Loki is not known")
	})
}
