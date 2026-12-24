package lab

import (
	"context"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestFixNodeAddresses(t *testing.T) {
	const (
		nodes = `[
			{"name":"k3d-dev-server-0","role":"server","runtimeLabels":{"k3d.cluster":"dev"}},
			{"name":"k3d-dev-serverlb","role":"loadbalancer","runtimeLabels":{"k3d.cluster":"dev"}},
			{"name":"k3d-dev-tools","role":"noRole","runtimeLabels":{"k3d.cluster":"dev"}},
			{"name":"k3d-area21-agent-0","role":"agent","runtimeLabels":{"k3d.cluster":"area21"}}]`
		list       = "k3d node list -o json"
		inspect    = `docker inspect --format {{(index .NetworkSettings.Networks "k3d-dev").IPAddress}} `
		disconnect = "docker network disconnect k3d-dev "
		connect    = "docker network connect --ip "
	)
	outputs := map[string]string{list: nodes, inspect + "k3d-dev-server-0": "172.21.0.3\n", inspect + "k3d-dev-serverlb": "172.21.0.4\n"}
	read := []string{list, inspect + "k3d-dev-server-0", inspect + "k3d-dev-serverlb"}
	fixServer := []string{"k3d cluster stop dev", disconnect + "k3d-dev-server-0", connect + "172.21.0.3 k3d-dev k3d-dev-server-0"}
	fixBalancer := []string{disconnect + "k3d-dev-serverlb", connect + "172.21.0.4 k3d-dev k3d-dev-serverlb", "k3d cluster start dev"}
	join := func(parts ...[]string) []string {
		var all []string
		for _, p := range parts {
			all = append(all, p...)
		}
		return all
	}

	tt := []struct {
		name          string
		outputs       map[string]string
		fails         string
		expectedCalls []string
		expectedError string
	}{
		{name: "new cluster - should keep the address of its own containers and of the load balancer", outputs: outputs, expectedCalls: join(read, fixServer, fixBalancer)},
		{name: "node list fails - should change nothing", outputs: outputs, fails: list, expectedCalls: read[:1], expectedError: "list nodes of dev: boom"},
		{name: "address cannot be read - should change nothing", outputs: outputs, fails: read[1], expectedCalls: read[:2], expectedError: "read address of k3d-dev-server-0: boom"},
		{name: "container without an address - should change nothing", outputs: map[string]string{list: nodes}, expectedCalls: read[:2], expectedError: "read address of k3d-dev-server-0: it has none in k3d-dev"},
		{name: "no nodes - should change nothing", outputs: map[string]string{list: "[]"}, expectedCalls: read[:1], expectedError: "k3d cluster dev has no nodes on this machine"},
		{name: "stop fails - should return the error", outputs: outputs, fails: fixServer[0], expectedCalls: join(read, fixServer[:1]), expectedError: "stop k3d cluster dev: boom"},
		{name: "disconnect fails - should return the error", outputs: outputs, fails: fixServer[1], expectedCalls: join(read, fixServer[:2]), expectedError: "fix address of k3d-dev-server-0: boom"},
		{name: "connect fails - should return the error", outputs: outputs, fails: fixServer[2], expectedCalls: join(read, fixServer), expectedError: "fix address of k3d-dev-server-0: boom"},
		{name: "start fails - should return the error", outputs: outputs, fails: fixBalancer[2], expectedCalls: join(read, fixServer, fixBalancer), expectedError: "start k3d cluster dev: boom"},
	}
	for _, tc := range tt {
		t.Run(tc.name, func(t *testing.T) {
			runner := &answersStub{outputs: tc.outputs, errs: map[string]error{tc.fails: errors.New("boom")}}
			err := FixNodeAddresses(context.Background(), runner, "dev")
			if tc.expectedError == "" {
				require.NoError(t, err)
			} else {
				require.EqualError(t, err, tc.expectedError)
			}
			assert.Equal(t, tc.expectedCalls, runner.calls)
		})
	}
}

type answersStub struct {
	CommandRunner

	outputs map[string]string
	errs    map[string]error
	ran     atomic.Bool
	mu      sync.Mutex
	calls   []string
}

func (s *answersStub) Run(_ context.Context, name string, args ...string) ([]byte, error) {
	key := name + " " + strings.Join(args, " ")
	s.ran.Store(true)
	s.mu.Lock()
	s.calls = append(s.calls, key)
	s.mu.Unlock()
	if err := s.errs[key]; err != nil {
		return nil, err
	}
	return []byte(s.outputs[key]), nil
}
