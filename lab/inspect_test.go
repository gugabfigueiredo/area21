package lab

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const snmpOf = "Ip: Forwarding InReceives\nIp: 1 90\nIcmp: InMsgs InErrors InCsumErrors InDestUnreachs\nIcmp: 9 0 0 %d\nIcmpMsg: InType3\nIcmpMsg: 9\n"

func TestManager_Inspect(t *testing.T) {
	kc := filepath.Join(t.TempDir(), "area21.yaml")
	require.NoError(t, os.WriteFile(kc, []byte("current-context: k3d-area21\n"), 0o600))
	pod := func(name, uid, phase, ready string) string {
		return fmt.Sprintf(`{"metadata":{"name":%q,"uid":%q},"spec":{"nodeName":"node-1"},"status":{"phase":%q,"podIP":"10.42.0.9","conditions":[{"type":"Ready","status":%q}]}}`, name, uid, phase, ready)
	}
	leaving := strings.Replace(pod("strfry-58645f7b54-bbbbb", "u-old", "Running", "True"), `"uid"`, `"deletionTimestamp":"2026-12-24T00:00:00Z","uid"`, 1)
	strfry := deploymentJSON("a21-demo", "strfry", "strfry", "x:1")
	tt := []struct {
		name           string
		context        string
		deployments    []string
		pods           []string
		counts         map[string]string
		noRule         bool
		fail           string
		expectedOutput LabState
		expectedError  string
	}{
		{
			name: "parts in every state - should tell them apart and count for the pods that run", context: "k3d-area21",
			deployments: []string{strfry, stoppedJSON(deploymentJSON("a21-demo", "bitcoind", "", "x:1")), deploymentJSON("a21-demo", "lnd", "", "x:1"), deploymentJSON("a21-demo", "khatru", "khatru", "x:1"), deploymentJSON("a21-demo", "local-relay", "local-relay", "area21/bridge:1"), dnsJSON("a21-demo", 1)},
			pods:        []string{leaving, strings.Replace(leaving, "strfry", "lnd", 1), pod("strfry-58645f7b54-ht7m6", "u-strfry", "Running", "True"), pod("khatru-58645f7b54-ht7m6", "u-khatru", "Running", "False"), pod("local-relay-58645f7b54-ht7m6", "u-local", "Running", "True"), pod("lab-dns-58645f7b54-ht7m6", "u-dns", "Running", "True")},
			counts:      map[string]string{"u-strfry": fmt.Sprintf(snmpOf, 3), "u-khatru": fmt.Sprintf(snmpOf, 0), "u-local": "cut short", "u-dns": fmt.Sprintf(snmpOf, 5)},
			expectedOutput: LabState{Namespace: "a21-demo", NameServer: "running", Limited: true, Parts: []PartState{
				{Name: "bitcoind", State: "stopped", Uncounted: "no running pod"},
				{Name: "khatru", State: "not ready"},
				{Name: "lnd", State: "no pod", Uncounted: "no running pod"},
				{Name: "local-relay", State: "running", Uncounted: "the node gave no count of refusals", OutsideLab: true},
				{Name: "strfry", State: "running", Refused: 3},
			}},
		},
		{
			name: "cluster that is not k3d - should not ask a container that only shares the name", context: "elsewhere",
			deployments: []string{strfry}, pods: []string{pod("strfry-58645f7b54-ht7m6", "u-strfry", "Running", "True")}, counts: map[string]string{"u-strfry": fmt.Sprintf(snmpOf, 3)},
			expectedOutput: LabState{Namespace: "a21-demo", NameServer: "missing", Limited: true, Parts: []PartState{{Name: "strfry", State: "running", Uncounted: "not a local k3d cluster"}}},
		},
		{
			name: "lab without the rule - should not show a count that looks as if nothing left", context: "k3d-area21", noRule: true,
			deployments: []string{strfry}, pods: []string{pod("strfry-58645f7b54-ht7m6", "u-strfry", "Running", "True")}, counts: map[string]string{"u-strfry": fmt.Sprintf(snmpOf, 0)},
			expectedOutput: LabState{Namespace: "a21-demo", NameServer: "missing", Parts: []PartState{{Name: "strfry", State: "running", Uncounted: "not limited"}}},
		},
		{
			name: "node does not answer - should say so and not show 0", context: "k3d-area21",
			deployments: []string{strfry}, pods: []string{pod("strfry-58645f7b54-ht7m6", "u-strfry", "Running", "True")},
			expectedOutput: LabState{Namespace: "a21-demo", NameServer: "missing", Limited: true, Parts: []PartState{{Name: "strfry", State: "running", Uncounted: "node node-1 did not answer; `a21 doctor` checks docker and the cluster"}}},
		},
		{
			name: "new lab without parts - should be empty and not limited yet", context: "k3d-area21", noRule: true,
			expectedOutput: LabState{Namespace: "a21-demo", NameServer: "missing", Parts: []PartState{}},
		},
		{name: "rule cannot be read - should not claim either", context: "k3d-area21", fail: "get networkpolicies", expectedError: "read the network rule of a21-demo: refused"},
		{name: "pods cannot be listed - should say so", context: "k3d-area21", fail: "get pods", expectedError: "list the pods of a21-demo: refused"},
		{name: "parts cannot be listed - should say so", context: "k3d-area21", fail: "get deployments", expectedError: "list the parts of a21-demo: refused"},
	}
	for _, tc := range tt {
		t.Run(tc.name, func(t *testing.T) {
			runner := inspectRunnerStub{deployments: deploymentList(tc.deployments...), pods: deploymentList(tc.pods...), counts: tc.counts, noRule: tc.noRule, fail: tc.fail}
			output, err := NewManager(runner, Options{Kubeconfig: kc, Context: tc.context}).Inspect(context.Background(), "a21-demo")
			if tc.expectedError != "" {
				require.EqualError(t, err, tc.expectedError)
			} else {
				require.NoError(t, err)
			}
			assert.Equal(t, tc.expectedOutput, output)
		})
	}
}

func TestParseRefusals(t *testing.T) {
	tt := []struct {
		name           string
		input          string
		expectedOutput int
		expectedError  string
	}{
		{name: "columns in the order of the kernel - should find the count by its name", input: fmt.Sprintf(snmpOf, 7), expectedOutput: 7},
		{name: "count is not a number - should not guess", input: "Icmp: InDestUnreachs\nIcmp: x\n", expectedError: `strconv.Atoi: parsing "x": invalid syntax`},
		{name: "values are missing - should not take it for none", input: "Icmp: InMsgs InDestUnreachs\nIcmp: 1\n", expectedError: "the node gave no count of refusals"},
		{name: "column is missing - should not take it for none", input: "Icmp: InMsgs\nIcmp: 1\n", expectedError: "the node gave no count of refusals"},
		{name: "empty answer - should not take it for none", expectedError: "the node gave no count of refusals"},
	}
	for _, tc := range tt {
		t.Run(tc.name, func(t *testing.T) {
			output, err := parseRefusals(tc.input)
			if tc.expectedError != "" {
				require.EqualError(t, err, tc.expectedError)
			} else {
				require.NoError(t, err)
			}
			assert.Equal(t, tc.expectedOutput, output)
		})
	}
}

func dnsJSON(ns string, ready int) string {
	return fmt.Sprintf(`{"metadata":{"name":"lab-dns","namespace":%q},"status":{"readyReplicas":%d}}`, ns, ready)
}

type inspectRunnerStub struct {
	Runner
	deployments string
	pods        string
	counts      map[string]string
	noRule      bool
	fail        string
}

func (r inspectRunnerStub) Run(_ context.Context, name string, args ...string) ([]byte, error) {
	call := name + " " + strings.Join(args, " ")
	switch {
	case r.fail != "" && strings.Contains(call, r.fail):
		return nil, errors.New("refused")
	case strings.Contains(call, "get namespace "):
		return []byte(`{"metadata":{"labels":{"app.kubernetes.io/managed-by":"area21"}}}`), nil
	case strings.Contains(call, "get networkpolicies lab-only --ignore-not-found=true"):
		if r.noRule {
			return nil, nil
		}
		return []byte("networkpolicy.networking.k8s.io/lab-only\n"), nil
	case strings.Contains(call, "get deployments"):
		return []byte(r.deployments), nil
	case strings.Contains(call, "get pods"):
		return []byte(r.pods), nil
	case strings.HasPrefix(call, "docker exec node-1 sh -c id=$(crictl pods -q --latest --label "):
		if count, ok := r.counts[args[len(args)-1]]; ok {
			return []byte(count), nil
		}
		return nil, errors.New("no such pod")
	}
	return nil, errors.New("unexpected call: " + call)
}
