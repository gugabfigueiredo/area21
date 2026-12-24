package lab

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const fourNodes = `[{"name":"n1","role":"agent","runtimeLabels":{"k3d.cluster":"area21"}},{"name":"lb","role":"loadbalancer","runtimeLabels":{"k3d.cluster":"area21"}},{"name":"n0","role":"server","runtimeLabels":{"k3d.cluster":"area21"}},{"name":"other","role":"server","runtimeLabels":{"k3d.cluster":"other"}}]`

func TestCheckPodIPv6(t *testing.T) {
	try := func(node string) string { return "docker exec " + node + " sh -c " + tryPodIPv6 }
	tt := []struct {
		name          string
		context       string
		nodes         string
		n0            scriptedReply
		n1            scriptedReply
		expectedError string
		untried       bool
	}{
		{name: "rule on every node and nobody reached - should be content", nodes: fourNodes, n0: scriptedReply{out: "tried\n"}, n1: scriptedReply{out: "tried\n"}},
		{name: "one node open - should name it and what was reached", nodes: fourNodes, n0: scriptedReply{out: "tried\n"}, n1: scriptedReply{out: "it has no rule against it\na pod reached the node\ntried\n"}, expectedError: "parts can get past the network rules over IPv6: n1: it has no rule against it, a pod reached the node"},
		{name: "rule missing on a node without pods - should not call that untried", nodes: fourNodes, n0: scriptedReply{out: "it has no rule against it\n"}, n1: scriptedReply{out: "tried\n"}, expectedError: "parts can get past the network rules over IPv6: n0: it has no rule against it"},
		{name: "nobody to ask on one node - should not call it closed", nodes: fourNodes, n0: scriptedReply{out: ""}, n1: scriptedReply{out: "tried\n"}, expectedError: "IPv6 between pods not tried: it takes a running pod on n0", untried: true},
		{name: "one node does not answer and the other is open - should report the open one", nodes: fourNodes, n0: scriptedReply{err: errors.New("refused")}, n1: scriptedReply{out: "a pod reached another pod\ntried\n"}, expectedError: "parts can get past the network rules over IPv6: n1: a pod reached another pod"},
		{name: "a node does not answer - should not call it closed", nodes: fourNodes, n0: scriptedReply{err: errors.New("refused")}, n1: scriptedReply{out: "tried\n"}, expectedError: "check IPv6 between pods: refused"},
		{name: "nodes cannot be listed - should say so", nodes: "[", expectedError: "check IPv6 between pods: decode nodes of area21: unexpected end of JSON input"},
		{name: "cluster that is not k3d - should not touch containers", context: "homelab", expectedError: "IPv6 between pods not tried: this is not a local k3d cluster", untried: true},
	}
	for _, tc := range tt {
		t.Run(tc.name, func(t *testing.T) {
			kc := filepath.Join(t.TempDir(), "kc.yaml")
			require.NoError(t, os.WriteFile(kc, []byte("current-context: k3d-area21\n"), 0o600))
			runner := &scriptedRunner{replies: map[string][]scriptedReply{"k3d node list -o json": {{out: tc.nodes}}, try("n0"): {tc.n0}, try("n1"): {tc.n1}}}
			err := CheckPodIPv6(context.Background(), runner, kc, tc.context)
			if tc.expectedError != "" {
				require.EqualError(t, err, tc.expectedError)
			} else {
				require.NoError(t, err)
			}
			assert.Equal(t, tc.untried, errors.Is(err, ErrPodIPv6Untried))
		})
	}
}

func TestKeepPodIPv6Out(t *testing.T) {
	install := func(node string) string {
		return "docker exec " + node + " sh -c " + installPodIPv6 + " sh " + keepPodIPv6Out
	}
	runner := &scriptedRunner{replies: map[string][]scriptedReply{"k3d node list -o json": {{out: fourNodes}}, install("n1"): {{}}, install("n0"): {{}}}}
	require.NoError(t, KeepPodIPv6Out(context.Background(), runner, "area21"))
	assert.Equal(t, []string{"k3d node list -o json", install("n1"), install("n0")}, runner.calls)
}

func TestKeepPodIPv6Out_NodeWithoutIP6Tables(t *testing.T) {
	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("no sh here")
	}
	cmd := exec.Command(sh, "-c", keepPodIPv6Out)
	cmd.Env = []string{"PATH=" + t.TempDir()}
	out, err := cmd.Output()
	require.NoError(t, err, "a start script that fails keeps the node from starting")
	assert.Equal(t, "pods can use IPv6\n", string(out))
}
