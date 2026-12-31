package main

import (
	"bytes"
	"context"
	"io"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/gugabfigueiredo/area21/lab"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestPrintLight(t *testing.T) {
	at := time.Date(2026, 12, 30, 12, 0, 1, 0, time.Local)
	for _, tc := range []struct {
		name           string
		input          lab.Light
		expectedOutput string
	}{
		{name: "danger - should say when, who, what shows it and what may follow", input: lab.Light{Level: "danger", At: at, What: "paid, not told", Who: "the app", Evidence: []string{"one", "two"}, Next: "pays again"}, expectedOutput: `12:00:01  DANGER  paid, not told
          who:   the app
          shows: one
          shows: two
          next:  pays again
`},
		{name: "text from outside that steers a terminal - should be harmless", input: lab.Light{Level: "blind", At: at, What: "a\x1b[2Jb", Who: "c\rd", Evidence: []string{"e\nf ü"}, Next: "g"}, expectedOutput: `12:00:01  BLIND   a?[2Jb
          who:   c?d
          shows: e?f ü
          next:  g
`},
		{name: "about another app - should say so first", input: lab.Light{Level: "harm", At: at, What: "paid twice", Aside: true, Next: "gone"}, expectedOutput: `12:00:01  HARM    (aside, not about the app under test) paid twice
          next:  gone
`},
		{name: "about nobody - should leave out who", input: lab.Light{Level: "watch", At: at, What: "strfry is gone", Evidence: []string{"one"}, Next: "misses it"}, expectedOutput: `12:00:01  WATCH   strfry is gone
          shows: one
          next:  misses it
`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var output bytes.Buffer
			printLight(&output, tc.input)
			assert.Equal(t, tc.expectedOutput, output.String())
		})
	}
}

func TestPrintWatchSummary(t *testing.T) {
	for _, tc := range []struct {
		name           string
		input          lab.WatchSummary
		app            string
		expectedOutput string
	}{
		{name: "lights came on - should count them", input: lab.WatchSummary{Requests: 7, Watch: 3, Danger: 2, Harm: 1}, expectedOutput: "requests to a wallet: 7; lights: 1 harm, 2 danger, 3 watch\n"},
		{name: "nobody asked for anything - should not pass for a good result", expectedOutput: "requests to a wallet: 0; lights: 0 harm, 0 danger, 0 watch\nno app asked a wallet for anything, so this says nothing about payments\n"},
		{name: "the app asked for nothing - should name it", app: "app-2", expectedOutput: "requests to a wallet: 0; lights: 0 harm, 0 danger, 0 watch\nthe app \"app-2\" asked no wallet for anything, so this says nothing about payments\n"},
		{name: "lights came before the app was known - should say which are not counted", app: "app", input: lab.WatchSummary{Requests: 1, Unmarked: 2}, expectedOutput: "requests to a wallet: 1; lights: 0 harm, 0 danger, 0 watch\nlights above that came on when a21 could not tell yet, and turned out to be about others: 2 (not counted)\n"},
		{name: "something was hidden - should say so", input: lab.WatchSummary{Requests: 1, Blinds: 2}, expectedOutput: "requests to a wallet: 1; lights: 0 harm, 0 danger, 0 watch\na21 could not see everything: 2 times, listed above as BLIND\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var output bytes.Buffer
			printWatchSummary(&output, tc.input, tc.app)
			assert.Equal(t, tc.expectedOutput, output.String())
		})
	}
}

func TestRunWatch(t *testing.T) {
	kc := filepath.Join(t.TempDir(), "kc.yaml")
	require.NoError(t, os.WriteFile(kc, []byte("current-context: k3d-elsewhere\n"), 0o600))
	call := "kubectl --kubeconfig " + kc
	namespace := func(phase string) []byte {
		return []byte(`{"metadata":{"name":"a21-demo","labels":{"app.kubernetes.io/managed-by":"area21"}},"status":{"phase":"` + phase + `"}}`)
	}
	const nothing = "requests to a wallet: 0; lights: 0 harm, 0 danger, 0 watch\nno app asked a wallet for anything, so this says nothing about payments\n"
	for _, tc := range []struct {
		name           string
		args           []string
		phase          string
		expectedOutput string
		expectedError  string
	}{
		{name: "time is over - should end well and say what it saw", args: []string{"watch", "demo", "--for", "100ms"}, phase: "Active", expectedOutput: nothing},
		{name: "lab is being deleted - should end and still say what it saw", args: []string{"watch", "a21-demo"}, phase: "Terminating", expectedOutput: nothing, expectedError: "the watch ends here: a21-demo is being deleted"},
		{name: "no lab named - should refuse", args: []string{"watch"}, expectedError: "usage: watch requires exactly one <lab>"},
		{name: "negative number of purchases - should refuse", args: []string{"watch", "demo", "--purchases", "-1"}, expectedError: "usage: --purchases and --for cannot be negative"},
		{name: "negative time - should refuse", args: []string{"watch", "demo", "--for", "-1s"}, expectedError: "usage: --purchases and --for cannot be negative"},
		{name: "observability - should refuse and not print a result", args: []string{"watch", "observability"}, expectedError: "namespace is not managed by area21: a21-observability is the observability stack, not a lab"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			runner := &labRunnerStub{outputs: map[string][]byte{
				call + " get namespace a21-demo -o json --ignore-not-found=true": namespace(tc.phase),
				call + " -n a21-demo get deployments -o json":                    []byte(`{"items":[]}`),
				call + " -n a21-demo get pods -o json":                           []byte(`{"items":[]}`),
			}}
			args := tc.args
			if len(args) > 1 {
				args = append(args, "--kubeconfig", kc)
			}
			var output bytes.Buffer
			err := run(context.Background(), args, &output, io.Discard, deps{labRun: runner})
			if tc.expectedError != "" {
				require.EqualError(t, err, tc.expectedError)
			} else {
				require.NoError(t, err)
			}
			assert.Equal(t, tc.expectedOutput, output.String())
		})
	}
}

func TestRunWatch_Keeps(t *testing.T) {
	kc := filepath.Join(t.TempDir(), "kc.yaml")
	require.NoError(t, os.WriteFile(kc, []byte("current-context: k3d-elsewhere\n"), 0o600))
	call := "kubectl --kubeconfig " + kc
	watch := func(args ...string) (string, error) {
		runner := &labRunnerStub{outputs: map[string][]byte{
			call + " get namespace a21-demo -o json --ignore-not-found=true": []byte(`{"metadata":{"name":"a21-demo","labels":{"app.kubernetes.io/managed-by":"area21"}},"status":{"phase":"Active"}}`),
			call + " -n a21-demo get deployments -o json":                    []byte(`nonsense`),
		}}
		var stderr bytes.Buffer
		err := run(context.Background(), append([]string{"watch", "demo", "--for", "700ms", "--kubeconfig", kc}, args...), io.Discard, &stderr, deps{labRun: runner})
		return stderr.String(), err
	}
	t.Run("light comes on - should keep it with its lab", func(t *testing.T) {
		loki := newFakeLoki(t)
		_, err := watch("--loki", loki.URL)
		require.NoError(t, err)
		require.NotEmpty(t, loki.kept)
		assert.Equal(t, map[string]string{"record": "light", "level": "blind", "lab": "a21-demo"}, loki.kept[0].Labels)
	})
	t.Run("loki is away - should say so and end as before", func(t *testing.T) {
		loki := newFakeLoki(t, 503, 503, 503, 503, 503, 503)
		stderr, err := watch("--loki", loki.URL)
		require.NoError(t, err)
		assert.Contains(t, stderr, "a21: Grafana does not show every light (start or update the monitoring with `a21 obs up`, or pass --no-metrics): write to loki: 503 Service Unavailable: \n")
	})
	t.Run("switched off - should keep and say nothing", func(t *testing.T) {
		loki := newFakeLoki(t)
		stderr, err := watch("--loki", loki.URL, "--no-metrics")
		require.NoError(t, err)
		assert.Empty(t, loki.kept)
		assert.NotContains(t, stderr, "Grafana")
	})
}
