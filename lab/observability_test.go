package lab

import (
	"context"
	"errors"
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
	require.EqualError(t, mgr.ObservabilityDown(context.Background(), DownOptions{}), "namespace is marked persistent; pass --force to delete: a21-observability")
	assert.Equal(t, []string{getKey}, runner.calls)

	runner.calls = nil
	require.NoError(t, mgr.ObservabilityDown(context.Background(), DownOptions{Force: true}))
	assert.Equal(t, []string{
		getKey,
		"helm uninstall observability --kubeconfig " + kc + " --namespace a21-observability --ignore-not-found",
		getKey,
		"kubectl --kubeconfig " + kc + " delete namespace a21-observability --ignore-not-found=true --wait=true",
	}, runner.calls)
}

func TestManager_ObservabilityGuards(t *testing.T) {
	kc := "/tmp/area21-obs-test-kc.yaml"
	getKey := "kubectl --kubeconfig " + kc + " get namespace a21-observability -o json --ignore-not-found=true"

	t.Run("namespace not owned by area21 - should refuse before uninstalling anything", func(t *testing.T) {
		runner := &obsRunnerStub{outputs: map[string][]byte{getKey: []byte(`{"metadata":{"name":"a21-observability"}}`)}}
		err := NewManager(runner, Options{Kubeconfig: kc}).ObservabilityDown(context.Background(), DownOptions{Force: true})
		require.EqualError(t, err, "namespace is not managed by area21: a21-observability lacks label app.kubernetes.io/managed-by=area21")
		assert.Equal(t, []string{getKey}, runner.calls)
	})

	t.Run("plain down on the observability namespace - should refuse without touching the cluster", func(t *testing.T) {
		runner := &obsRunnerStub{}
		err := NewManager(runner, Options{Kubeconfig: kc}).Down(context.Background(), ObservabilityNamespace, DownOptions{Force: true})
		require.EqualError(t, err, "the observability stack is removed with `a21 obs down --force`")
		assert.Empty(t, runner.calls)
	})
}

func TestManager_ObservabilityImages(t *testing.T) {
	kc := "/tmp/area21-obs-test-kc.yaml"
	tt := []struct {
		name           string
		output         string
		expectedOutput versions.Manifest
		expectedError  error
	}{
		{
			name: "every deployment is present - should return the running images",
			output: `{"items":[
				{"metadata":{"name":"prometheus"},"spec":{"template":{"spec":{"containers":[{"name":"prometheus","image":"localhost:5000/prom/prometheus"}]}}}},
				{"metadata":{"name":"pushgateway"},"spec":{"template":{"spec":{"containers":[{"name":"pushgateway","image":"prom/pushgateway:v1.11.0@sha256:ab"}]}}}},
				{"metadata":{"name":"grafana"},"spec":{"template":{"spec":{"containers":[{"name":"grafana","image":"grafana/grafana:11.5.2"}]}}}}]}`,
			expectedOutput: versions.Manifest{Components: map[string]versions.Component{
				"prometheus":  {Repository: "localhost:5000/prom/prometheus"},
				"pushgateway": {Repository: "prom/pushgateway", Tag: "v1.11.0", Digest: "sha256:ab"},
				"grafana":     {Repository: "grafana/grafana", Tag: "11.5.2"},
			}},
		},
		{
			name:          "stack is not deployed - should fail",
			output:        `{"items":[]}`,
			expectedError: errors.New("read observability images: prometheus is not deployed in a21-observability"),
		},
	}

	for _, tc := range tt {
		t.Run(tc.name, func(t *testing.T) {
			runner := &obsRunnerStub{outputs: map[string][]byte{"kubectl --kubeconfig " + kc + " get deployments -n a21-observability -o json": []byte(tc.output)}}
			output, err := NewManager(runner, Options{Kubeconfig: kc}).ObservabilityImages(context.Background())
			if tc.expectedError != nil {
				require.EqualError(t, err, tc.expectedError.Error())
			} else {
				require.NoError(t, err)
			}
			assert.Equal(t, tc.expectedOutput, output)
		})
	}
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
