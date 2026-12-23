package lab

import (
	"context"
	"testing"
	"testing/fstest"

	"github.com/gugabfigueiredo/area21/versions"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestManager_ObservabilityLifecycle(t *testing.T) {
	kc := "/tmp/area21-obs-test-kc.yaml"
	getKey := "kubectl --kubeconfig " + kc + " get namespace a21-observability -o json --ignore-not-found=true"
	obsManifest := versions.Manifest{
		SchemaVersion: 1,
		Components: map[string]versions.Component{
			"prometheus":  {Repository: "prom/prometheus", Tag: "v3.2.1", Milestone: "M2"},
			"pushgateway": {Repository: "prom/pushgateway", Tag: "v1.11.0", Milestone: "M2"},
			"grafana":     {Repository: "grafana/grafana", Tag: "11.5.2", Milestone: "M2"},
		},
	}
	chartsFS := fstest.MapFS{
		"charts/observability/Chart.yaml": &fstest.MapFile{Data: []byte("apiVersion: v2\nname: observability\nversion: 0.1.0\n")},
	}

	runner := &obsRunnerStub{
		outputs: map[string][]byte{},
	}
	mgr := NewManager(runner, Options{Kubeconfig: kc})

	info, err := mgr.ObservabilityStatus(context.Background())
	require.NoError(t, err)
	assert.False(t, info.Installed)

	info, err = mgr.ObservabilityUp(context.Background(), ObservabilityOptions{
		Manifest: obsManifest,
		ChartsFS: chartsFS,
	})
	require.NoError(t, err)
	assert.True(t, info.Installed)
	assert.Equal(t, ObservabilityNamespace, info.Namespace)
	assert.Equal(t, "http://grafana.localhost:21080", info.GrafanaURL)
	require.GreaterOrEqual(t, len(runner.calls), 3)
	assert.Equal(t, "kubectl --kubeconfig "+kc+" create -f -", runner.calls[2])
	assert.Contains(t, runner.calls[3], "helm upgrade --install observability ")
	assert.Contains(t, runner.calls[3], "--set-string grafana.image.tag=11.5.2")

	runner.outputs[getKey] = []byte(`{"metadata":{"name":"a21-observability","labels":{"app.kubernetes.io/managed-by":"area21","area21.dev/ephemeral":"false"}}}`)
	info, err = mgr.ObservabilityStatus(context.Background())
	require.NoError(t, err)
	assert.True(t, info.Installed)

	runner.calls = nil
	require.NoError(t, mgr.ObservabilityDown(context.Background()))
	assert.Equal(t, []string{
		"helm uninstall observability --kubeconfig " + kc + " --namespace a21-observability --ignore-not-found",
		getKey,
		"kubectl --kubeconfig " + kc + " delete namespace a21-observability --ignore-not-found=true --wait=true",
	}, runner.calls)
}

type obsRunnerStub struct {
	Runner
	calls   []string
	outputs map[string][]byte
}

func (r *obsRunnerStub) Run(ctx context.Context, name string, args ...string) ([]byte, error) {
	return r.RunInput(ctx, nil, name, args...)
}

func (r *obsRunnerStub) RunInput(ctx context.Context, stdin []byte, name string, args ...string) ([]byte, error) {
	key := name
	for _, a := range args {
		key += " " + a
	}
	r.calls = append(r.calls, key)
	return r.outputs[key], nil
}
