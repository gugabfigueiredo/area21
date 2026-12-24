package lab

import (
	"context"
	"os/exec"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestPortForwarder_ForwardAndClose(t *testing.T) {
	pf := NewPortForwarder("/tmp/kc.yaml", "", "a21-test")
	pf.makeCmd = func(ctx context.Context, _ string, _ ...string) *exec.Cmd {
		return exec.CommandContext(ctx, "sh", "-c", "echo 'Forwarding from 127.0.0.1:41234 -> 7777'; sleep 30")
	}

	port, err := pf.Forward(context.Background(), "nostr-relay", 7777)
	require.NoError(t, err)
	assert.Equal(t, 41234, port)
	require.NoError(t, pf.Close())

	_, err = pf.Forward(context.Background(), "nostr-relay", 7777)
	require.EqualError(t, err, "port-forwarder is closed")
}

func TestPortForwarder_EarlyExitCapturesStderr(t *testing.T) {
	pf := NewPortForwarder("/tmp/kc.yaml", "", "a21-test")
	pf.makeCmd = func(ctx context.Context, _ string, _ ...string) *exec.Cmd {
		return exec.CommandContext(ctx, "sh", "-c", "echo 'services \"nostr-relay\" not found' >&2; exit 1")
	}

	port, err := pf.Forward(context.Background(), "nostr-relay", 7777)
	assert.Equal(t, 0, port)
	require.EqualError(t, err, `port-forward nostr-relay:7777: services "nostr-relay" not found`)
	require.NoError(t, pf.Close())
}

func TestPortForwarder_Target(t *testing.T) {
	for name, tc := range map[string]struct{ target, expectedOutput string }{
		"plain name - should go through the Service":         {target: "strfry", expectedOutput: "svc/strfry"},
		"deployment - should go into the pod past a Service": {target: "deployment/bitcoind", expectedOutput: "deployment/bitcoind"},
	} {
		t.Run(name, func(t *testing.T) {
			var output []string
			pf := NewPortForwarder("kc", "", "a21-test")
			pf.makeCmd = func(ctx context.Context, _ string, args ...string) *exec.Cmd {
				output = args
				return exec.CommandContext(ctx, "sh", "-c", "exit 1")
			}
			_, err := pf.Forward(context.Background(), tc.target, 1)
			require.Error(t, err)
			assert.Equal(t, []string{"--kubeconfig", "kc", "-n", "a21-test", "port-forward", tc.expectedOutput, "0:1"}, output)
		})
	}
}

func TestCappedWriter(t *testing.T) {
	w := newCappedWriter(10)
	n, err := w.Write([]byte(strings.Repeat("x", 100)))
	require.NoError(t, err)
	assert.Equal(t, 100, n)
	assert.Equal(t, strings.Repeat("x", 10), w.String())
}
