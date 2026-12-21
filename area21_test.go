package area21

import (
	"context"
	"errors"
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
