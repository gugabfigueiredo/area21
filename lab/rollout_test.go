package lab

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestManager_InstallRelease(t *testing.T) {
	tt := []struct {
		name          string
		pods          string
		logs          string
		expectedError error
	}{
		{
			name:          "container crash-loops - should stop waiting and report its last log line",
			pods:          `{"items":[{"metadata":{"name":"lnd-1"},"status":{"containerStatuses":[{"name":"lnd","restartCount":2,"state":{"waiting":{"reason":"CrashLoopBackOff"}}}]}}]}`,
			logs:          "starting\neither bitcoin.active or litecoin.active must be set\n\n",
			expectedError: errors.New("lnd keeps crashing: either bitcoin.active or litecoin.active must be set"),
		},
		{
			name: "helm finishes - should succeed",
		},
	}

	for _, tc := range tt {
		t.Run(tc.name, func(t *testing.T) {
			runner := &rolloutRunnerStub{pods: tc.pods, logs: tc.logs}
			err := NewManager(runner, Options{}).installRelease(context.Background(), "/tmp/kc.yaml", "a21-demo", "lnd", []string{"upgrade"})
			if tc.expectedError != nil {
				require.EqualError(t, err, tc.expectedError.Error())
			} else {
				require.NoError(t, err)
			}
		})
	}
}

func TestManager_InstallRelease_Interrupted(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	err := NewManager(&rolloutRunnerStub{pods: "{}"}, Options{}).installRelease(ctx, "/tmp/kc.yaml", "a21-demo", "lnd", nil)
	require.EqualError(t, err, "signal: killed")
}

func TestParsePodFailure(t *testing.T) {
	tt := []struct {
		name           string
		input          string
		expectedOutput podFailure
		expectedFound  bool
	}{
		{
			name:  "first crash - should allow a restart",
			input: `{"items":[{"metadata":{"name":"p"},"status":{"containerStatuses":[{"name":"c","restartCount":1,"state":{"waiting":{"reason":"CrashLoopBackOff"}}}]}}]}`,
		},
		{
			name:  "container is still being created - should not be a failure",
			input: `{"items":[{"metadata":{"name":"p"},"status":{"containerStatuses":[{"name":"c","state":{"waiting":{"reason":"ContainerCreating"}}}]}}]}`,
		},
		{
			name:           "init image is missing - should report the init container",
			input:          `{"items":[{"metadata":{"name":"p"},"status":{"initContainerStatuses":[{"name":"wait","state":{"waiting":{"reason":"ImagePullBackOff"}}}]}}]}`,
			expectedOutput: podFailure{pod: "p", container: "wait", reason: "ImagePullBackOff"},
			expectedFound:  true,
		},
		{name: "output is not JSON - should not be a failure", input: "oops"},
	}

	for _, tc := range tt {
		t.Run(tc.name, func(t *testing.T) {
			output, found := parsePodFailure([]byte(tc.input))
			assert.Equal(t, tc.expectedOutput, output)
			assert.Equal(t, tc.expectedFound, found)
		})
	}
}

func TestManager_CLNReplies(t *testing.T) {
	tt := []struct {
		name          string
		call          func(*Manager) (string, error)
		expectedError error
	}{
		{
			name:          "newaddr without a bech32 address - should fail",
			call:          func(m *Manager) (string, error) { return m.clnNewAddr(context.Background(), "", "ns", "cln-alice") },
			expectedError: errors.New("cln-alice newaddr returned no bech32 address"),
		},
		{
			name:          "getinfo without an id - should fail",
			call:          func(m *Manager) (string, error) { return m.clnPubKey(context.Background(), "", "ns", "cln-alice") },
			expectedError: errors.New("cln-alice getinfo returned no id"),
		},
		{
			name:          "createrune without a rune - should fail",
			call:          func(m *Manager) (string, error) { return m.clnRune(context.Background(), "", "ns", "cln-alice") },
			expectedError: errors.New("cln-alice createrune returned no rune"),
		},
	}

	for _, tc := range tt {
		t.Run(tc.name, func(t *testing.T) {
			output, err := tc.call(NewManager(&rolloutRunnerStub{pods: "{}"}, Options{}))
			require.EqualError(t, err, tc.expectedError.Error())
			assert.Empty(t, output)
		})
	}
}

type rolloutRunnerStub struct {
	Runner
	pods string
	logs string
}

func (r *rolloutRunnerStub) Run(ctx context.Context, name string, args ...string) ([]byte, error) {
	switch {
	case name == "helm" && r.pods == "":
		return nil, nil
	case name == "helm":
		<-ctx.Done()
		return nil, errors.New("signal: killed")
	case strings.Contains(strings.Join(args, " "), " logs "):
		return []byte(r.logs), nil
	default:
		return []byte(r.pods), nil
	}
}
