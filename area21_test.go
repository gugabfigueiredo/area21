package area21

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gugabfigueiredo/area21/lab"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestRenderK3dConfig(t *testing.T) {
	rendered, err := RenderK3dConfig("dev2")
	require.NoError(t, err)
	text := string(rendered)
	assert.Contains(t, text, "name: dev2")
	assert.Contains(t, text, "image: rancher/k3s:v1.32.2-k3s1")
	assert.Contains(t, text, "\nsubnet: auto\n")
	assert.Contains(t, text, "\nkubeAPI:\n  hostIP: 127.0.0.1\n")
	assert.Contains(t, text, "updateDefaultKubeconfig: false")
	assert.Contains(t, text, "switchCurrentContext: false")

	_, err = RenderK3dConfig("--all")
	require.EqualError(t, err, `area21: invalid cluster name: "--all" must match RFC-1123 (alphanumeric and hyphens, max 32 chars)`)
	_, err = RenderK3dConfig("dev\nevil: true")
	require.EqualError(t, err, "area21: invalid cluster name: \"dev\\nevil: true\" must match RFC-1123 (alphanumeric and hyphens, max 32 chars)")
}

func TestStartWithDeps(t *testing.T) {
	fixedNow := time.Date(2026, 12, 21, 17, 5, 0, 0, time.UTC)
	kc := "/tmp/area21-test-kc.yaml"
	getKey := "kubectl --kubeconfig /tmp/area21-test-kc.yaml get namespace a21-test01 -o json --ignore-not-found=true"

	tt := []struct {
		name              string
		opts              Options
		runner            *runnerStub
		expectedNamespace string
		expectedBitcoind  string
		expectedRunCalled []string
		expectedError     error
	}{
		{
			name: "valid override and teardown - should apply tag override and delete namespace on cleanup",
			opts: Options{
				Kubeconfig: kc,
				RunID:      "test01",
				Overrides:  map[string]string{"bitcoind": "30.2"},
			},
			runner: &runnerStub{
				outputs: map[string][]byte{
					getKey: []byte(`{"metadata":{"name":"a21-test01","labels":{"app.kubernetes.io/managed-by":"area21","area21.dev/ephemeral":"true"}}}`),
				},
			},
			expectedNamespace: "a21-test01",
			expectedBitcoind:  "bitcoin/bitcoin:30.2",
			expectedRunCalled: []string{
				"kubectl --kubeconfig /tmp/area21-test-kc.yaml create -f -",
				getKey,
				"kubectl --kubeconfig /tmp/area21-test-kc.yaml delete namespace a21-test01 --ignore-not-found=true --wait=true",
			},
		},
		{
			name: "unknown component override - should fail without touching cluster",
			opts: Options{
				Kubeconfig: kc,
				RunID:      "test02",
				Overrides:  map[string]string{"nope": "1.0"},
			},
			runner:        &runnerStub{},
			expectedError: errors.New("area21: apply overrides: unknown component: nope"),
		},
	}

	for _, tc := range tt {
		t.Run(tc.name, func(t *testing.T) {
			env, teardown, err := startWithDeps(context.Background(), tc.opts, startDeps{
				runner: tc.runner,
				now:    func() time.Time { return fixedNow },
			})
			if tc.expectedError != nil {
				require.EqualError(t, err, tc.expectedError.Error())
				assert.Equal(t, lab.Env{}, env)
				assert.Nil(t, teardown)
				assert.Equal(t, tc.expectedRunCalled, tc.runner.RunCalledWith)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tc.expectedNamespace, env.Namespace)
			assert.Equal(t, tc.expectedBitcoind, env.Manifest.Components["bitcoind"].Image())
			require.NoError(t, teardown(context.Background()))
			assert.Equal(t, tc.expectedRunCalled, tc.runner.RunCalledWith)
		})
	}
}

func TestStartWithDeps_Parts(t *testing.T) {
	bin := t.TempDir()
	forward := "#!/bin/sh\necho 'Forwarding from 127.0.0.1:4242 -> 7777'\nexec sleep 30\n"
	require.NoError(t, os.WriteFile(filepath.Join(bin, "kubectl"), []byte(forward), 0o700))
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))

	tt := []struct {
		name             string
		opts             Options
		expectedEndpoint string
	}{
		{name: "parts - should deploy them and forward their ports", opts: Options{Parts: []string{"khatru"}}, expectedEndpoint: "ws://127.0.0.1:4242"},
		{name: "port-forwards turned off - should only deploy them", opts: Options{Parts: []string{"khatru"}, DisablePortForward: true}},
	}
	for _, tc := range tt {
		t.Run(tc.name, func(t *testing.T) {
			tc.opts.Kubeconfig, tc.opts.RunID = "/tmp/area21-test-kc.yaml", "test01"
			env, _, err := startWithDeps(context.Background(), tc.opts, startDeps{runner: &runnerStub{outputs: map[string][]byte{
				"kubectl --kubeconfig /tmp/area21-test-kc.yaml -n a21-test01 get deployments,services -l app.kubernetes.io/name=lab-dns -o json": []byte(`{"items":[{"kind":"Deployment","status":{"readyReplicas":1}},{"kind":"Service","spec":{"clusterIP":"10.43.0.53"}}]}`),
			}}})
			require.NoError(t, err)
			defer env.Close()
			assert.Equal(t, "khatru", env.Parts.String())
			assert.Equal(t, lab.RelayKhatru, env.Relay)
			assert.Equal(t, tc.expectedEndpoint, env.Endpoints.NostrRelayWS)
		})
	}
}

func TestStartWithDeps_RefusedParts(t *testing.T) {
	tt := []struct {
		name          string
		opts          Options
		expectedError string
	}{
		{name: "empty list - should refuse instead of giving an empty lab", opts: Options{Parts: []string{}}, expectedError: "area21: invalid parts: the list is empty"},
		{name: "parts next to a profile - should refuse", opts: Options{Profile: lab.ProfileCore, Parts: []string{"strfry"}}, expectedError: "area21: invalid parts: a list of parts replaces the profile, relay and wallet"},
		{name: "parts next to a relay - should refuse", opts: Options{Relay: lab.RelayKhatru, Parts: []string{"strfry"}}, expectedError: "area21: invalid parts: a list of parts replaces the profile, relay and wallet"},
		{name: "something missing - should name it", opts: Options{Parts: []string{"cln"}}, expectedError: "area21: invalid parts: cln needs bitcoind"},
	}
	for _, tc := range tt {
		t.Run(tc.name, func(t *testing.T) {
			tc.opts.Kubeconfig = "/tmp/area21-test-kc.yaml"
			runner := &runnerStub{}
			env, teardown, err := startWithDeps(context.Background(), tc.opts, startDeps{runner: runner})
			require.EqualError(t, err, tc.expectedError)
			assert.Equal(t, lab.Env{}, env)
			assert.Nil(t, teardown)
			assert.Empty(t, runner.RunCalledWith)
		})
	}
}

type runnerStub struct {
	lab.Runner

	RunCalledWith []string
	outputs       map[string][]byte
}

func (r *runnerStub) Run(ctx context.Context, name string, args ...string) ([]byte, error) {
	return r.RunInput(ctx, nil, name, args...)
}

func (r *runnerStub) RunInput(ctx context.Context, stdin []byte, name string, args ...string) ([]byte, error) {
	key := name + " " + strings.Join(args, " ")
	r.RunCalledWith = append(r.RunCalledWith, key)
	return r.outputs[key], nil
}
