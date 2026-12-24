package lab

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestCheckNetworkRules(t *testing.T) {
	const (
		rule   = `{"kind":"Node","metadata":{"name":"n0"}},{"kind":"Node","metadata":{"name":"n1"}},{"kind":"NetworkPolicy"}`
		server = `{"kind":"Node","metadata":{"name":"s0","labels":{"node-role.kubernetes.io/control-plane":"true"}}}`
		third  = `{"kind":"Node","metadata":{"name":"n2"}}`
		n0     = `{"kind":"Pod","metadata":{"labels":{"app.kubernetes.io/name":"alloy"}},"spec":{"nodeName":"n0"},"status":{"phase":"Running","podIP":"10.0.0.1"}}`
		n1     = `{"kind":"Pod","metadata":{"labels":{"app.kubernetes.io/name":"alloy"}},"spec":{"nodeName":"n1"},"status":{"phase":"Running","podIP":"10.0.1.1"}}`
		leaves = `{"kind":"Pod","metadata":{"labels":{"app.kubernetes.io/name":"alloy"},"deletionTimestamp":"x"},"spec":{"nodeName":"n1"},"status":{"phase":"Running","podIP":"10.0.1.9"}}`
		starts = `{"kind":"Pod","metadata":{"labels":{"app.kubernetes.io/name":"alloy"}},"spec":{"nodeName":"n1"},"status":{"phase":"Pending"}}`
		failed = `{"kind":"Pod","metadata":{"labels":{"app.kubernetes.io/name":"alloy"}},"spec":{"nodeName":"n1"},"status":{"phase":"Failed","podIP":"10.0.1.7"}}`
		loki   = `{"kind":"Pod","metadata":{"labels":{"app.kubernetes.io/name":"loki"}},"spec":{"nodeName":"n1"},"status":{"phase":"Running","podIP":"10.0.1.8"}}`
	)
	ask := func(node, ip string) string {
		return "docker exec " + node + " wget -T 3 -q -O /dev/null http://" + ip + ":12345/-/ready"
	}
	refused := errors.New("wget: can't connect to remote host: Connection refused")
	bothRefuse := map[string]error{ask("n0", "10.0.1.1"): refused, ask("n1", "10.0.0.1"): refused}

	tt := []struct {
		name           string
		context        string
		pods           string
		errs           map[string]error
		expectedError  string
		expectedRepair string
		expectedNotRun bool
	}{
		{name: "other nodes refused, own node answered - should hold", pods: rule + "," + n0 + "," + n1, errs: bothRefuse},
		{name: "pods that leave, start, failed or do not read logs - should not be asked", pods: strings.Join([]string{rule, leaves, starts, failed, loki, n0, n1}, ","), errs: bothRefuse},
		{
			name: "one way open - should name it and the repair", pods: rule + "," + n0 + "," + n1,
			errs:           map[string]error{ask("n0", "10.0.1.1"): refused},
			expectedError:  "network rules do not hold, open against a rule: n1 -> n0",
			expectedRepair: "docker restart n0 n1",
		},
		{
			name: "both ways open - should name both", pods: rule + "," + n0 + "," + n1,
			expectedError:  "network rules do not hold, open against a rule: n0 -> n1, n1 -> n0",
			expectedRepair: "docker restart n0 n1",
		},
		{
			name: "own node gets no answer - should not pass for a rule that holds", pods: rule + "," + n0 + "," + n1,
			errs:          map[string]error{ask("n0", "10.0.0.1"): refused, ask("n0", "10.0.1.1"): refused, ask("n1", "10.0.0.1"): refused},
			expectedError: "check network rules: n0 got no answer from its own log reader: wget: can't connect to remote host: Connection refused",
		},
		{
			name: "other node times out - should not pass for a refusal", pods: rule + "," + n0 + "," + n1,
			errs:          map[string]error{ask("n0", "10.0.1.1"): errors.New("wget: download timed out"), ask("n1", "10.0.0.1"): refused},
			expectedError: "check network rules: n0 was neither answered nor refused by n1: wget: download timed out",
		},
		{name: "monitoring not installed - should say it was not checked", pods: third, expectedError: "network rules not checked: the monitoring is not installed"},
		{name: "monitoring without a rule - should say it was not checked", pods: strings.ReplaceAll(rule, "NetworkPolicy", "Service") + "," + n0 + "," + n1, expectedError: "network rules not checked: the monitoring has no rule yet, run `a21 obs up`"},
		{name: "node without a log reader - should name it instead of passing", pods: strings.Join([]string{rule, third, n0, n1}, ","), errs: bothRefuse, expectedError: "network rules not checked: no running log reader on n2"},
		{
			name: "node without a log reader and a way open - should report the way and restart every node", pods: strings.Join([]string{rule, third, n0, n1}, ","),
			errs:           map[string]error{ask("n0", "10.0.1.1"): refused},
			expectedError:  "network rules do not hold, open against a rule: n1 -> n0",
			expectedRepair: "docker restart n0 n1 n2",
		},
		{
			name: "server listed after its agents - should be restarted first", pods: strings.Join([]string{rule, server, n0, n1}, ","),
			expectedError:  "network rules do not hold, open against a rule: n0 -> n1, n1 -> n0",
			expectedRepair: "docker restart s0 n0 n1",
		},
		{
			name: "one node silent and another way open - should report the open way", pods: rule + "," + n0 + "," + n1,
			errs:           map[string]error{ask("n0", "10.0.0.1"): errors.New("wget: download timed out")},
			expectedError:  "network rules do not hold, open against a rule: n0 -> n1, n1 -> n0",
			expectedRepair: "docker restart n0 n1",
		},
		{name: "cluster of one node - should say it was not checked", pods: `{"kind":"NetworkPolicy"},{"kind":"Node","metadata":{"name":"n0"}},` + n0, expectedError: "network rules not checked: it takes two nodes, found 1"},
		{name: "cluster elsewhere - should not ask it", context: "homelab", expectedError: "network rules not checked: this is not a local k3d cluster", expectedNotRun: true},
	}
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	for _, tc := range tt {
		t.Run(tc.name, func(t *testing.T) {
			kc := filepath.Join(t.TempDir(), "kc.yaml")
			require.NoError(t, os.WriteFile(kc, []byte("current-context: k3d-area21\n"), 0o600))
			get := "kubectl --kubeconfig " + kc + " get nodes,networkpolicies,pods -n a21-observability -o json"
			runner := &answersStub{outputs: map[string]string{get: `{"items":[` + tc.pods + `]}`}, errs: tc.errs}
			err := CheckNetworkRules(context.Background(), runner, kc, tc.context)
			if tc.expectedError == "" {
				require.NoError(t, err)
			} else {
				require.EqualError(t, err, tc.expectedError)
			}
			var broken *BrokenRulesError
			if errors.As(err, &broken) {
				assert.Equal(t, tc.expectedRepair, broken.Repair())
			} else {
				assert.Empty(t, tc.expectedRepair)
			}
			assert.Equal(t, strings.Contains(tc.expectedError, "not checked"), errors.Is(err, ErrRulesUnchecked))
			assert.Equal(t, tc.expectedNotRun, !runner.ran.Load())
		})
	}
}

func TestCheckNetworkRules_UnreadableCluster(t *testing.T) {
	kc := filepath.Join(t.TempDir(), "kc.yaml")
	require.NoError(t, os.WriteFile(kc, []byte("current-context: k3d-area21\n"), 0o600))
	get := "kubectl --kubeconfig " + kc + " --context k3d-area21 get nodes,networkpolicies,pods -n a21-observability -o json"
	for name, tc := range map[string]struct {
		runner        *answersStub
		expectedError string
	}{
		"kubectl fails - should return its error":          {runner: &answersStub{errs: map[string]error{get: errors.New("down")}}, expectedError: "check network rules: down"},
		"kubectl prints nothing - should not be checked":   {runner: &answersStub{}, expectedError: "network rules not checked: the monitoring is not installed"},
		"kubectl prints no json - should return its error": {runner: &answersStub{outputs: map[string]string{get: "{"}}, expectedError: "check network rules: decode pods: unexpected end of JSON input"},
	} {
		t.Run(name, func(t *testing.T) {
			require.EqualError(t, CheckNetworkRules(context.Background(), tc.runner, kc, "k3d-area21"), tc.expectedError)
		})
	}
}
