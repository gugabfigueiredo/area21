package lab

import (
	"context"
	"errors"
	"strings"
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
			"prometheus":         {Repository: "prom/prometheus", Tag: "v3.2.1", Milestone: "M2"},
			"pushgateway":        {Repository: "prom/pushgateway", Tag: "v1.11.0", Milestone: "M2"},
			"grafana":            {Repository: "grafana/grafana", Tag: "11.5.2", Milestone: "M2"},
			"kube-state-metrics": {Repository: "ksm", Tag: "v2.16.0", Milestone: "M2"},
			"loki":               {Repository: "loki", Tag: "3.6.24", Milestone: "M2"},
			"alloy":              {Repository: "alloy", Tag: "v1.23.0", Milestone: "M2"},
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
	assert.Contains(t, runner.calls[3], "--set-string kubeStateMetrics.image.repository=ksm --set-string kubeStateMetrics.image.tag=v2.16.0")
	assert.Contains(t, runner.calls[3], "--set-string loki.image.repository=loki --set-string loki.image.tag=3.6.24")
	assert.Contains(t, runner.calls[3], "--set-string alloy.image.repository=alloy --set-string alloy.image.tag=v1.23.0")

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

	t.Run("namespace is a throwaway lab - should refuse to install the scorecard in it", func(t *testing.T) {
		runner := &obsRunnerStub{outputs: map[string][]byte{getKey: []byte(`{"metadata":{"labels":{"app.kubernetes.io/managed-by":"area21","area21.dev/ephemeral":"true"}}}`)}}
		err := NewManager(runner, Options{}).ensureObservabilityNamespace(context.Background(), kc)
		require.EqualError(t, err, "namespace is not managed by area21: a21-observability is a throwaway lab, so the scorecard would not be protected in it")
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
	deployment := func(name, image string) string {
		return `{"kind":"Deployment","metadata":{"labels":{"app.kubernetes.io/name":"` + name + `"}},"spec":{"template":{"spec":{"containers":[{"name":"` + name + `","image":"` + image + `"}]}}}}`
	}
	pod := func(name, image, ready, deleted string) string {
		return `{"kind":"Pod","metadata":{"labels":{"app.kubernetes.io/name":"` + name + `"},"deletionTimestamp":"` + deleted + `"},"spec":{"containers":[{"name":"` + name + `","image":"` + image + `"}]},"status":{"conditions":[{"type":"Ready","status":"` + ready + `"}]}}`
	}
	others := deployment("prometheus", "localhost:5000/prom/prometheus") + "," + deployment("pushgateway", "prom/pushgateway:v1.11.0@sha256:ab") + "," + deployment("kube-state-metrics", "ksm:v2.16.0") + "," + deployment("loki", "loki:3.6.24") + "," + strings.Replace(deployment("alloy", "alloy:v1.23.0"), "Deployment", "DaemonSet", 1)
	withGrafana := func(tag string) versions.Manifest {
		return versions.Manifest{Components: map[string]versions.Component{
			"prometheus":         {Repository: "localhost:5000/prom/prometheus"},
			"pushgateway":        {Repository: "prom/pushgateway", Tag: "v1.11.0", Digest: "sha256:ab"},
			"grafana":            {Repository: "grafana/grafana", Tag: tag},
			"kube-state-metrics": {Repository: "ksm", Tag: "v2.16.0"},
			"loki":               {Repository: "loki", Tag: "3.6.24"},
			"alloy":              {Repository: "alloy", Tag: "v1.23.0"},
		}}
	}
	tt := []struct {
		name           string
		items          string
		expectedOutput versions.Manifest
		expectedError  error
	}{
		{
			name:           "no pod is ready - should return the deployed images",
			items:          others + "," + deployment("grafana", "grafana/grafana:11.5.2") + "," + pod("grafana", "grafana/grafana:11.5.2", "False", ""),
			expectedOutput: withGrafana("11.5.2"),
		},
		{
			name: "upgrade is stuck and the old pod still serves - should return the old image",
			items: others + "," + deployment("grafana", "grafana/grafana:12.0.0") + "," +
				pod("grafana", "grafana/grafana:11.5.2", "True", "") + "," + pod("grafana", "grafana/grafana:12.0.0", "False", ""),
			expectedOutput: withGrafana("11.5.2"),
		},
		{
			name: "old pod is being deleted - should return the new image",
			items: others + "," + deployment("grafana", "grafana/grafana:12.0.0") + "," +
				pod("grafana", "grafana/grafana:11.5.2", "True", "2026-12-23T10:00:00Z") + "," + pod("grafana", "grafana/grafana:12.0.0", "True", ""),
			expectedOutput: withGrafana("12.0.0"),
		},
		{
			name: "both versions serve - should fail",
			items: others + "," + deployment("grafana", "grafana/grafana:12.0.0") + "," +
				pod("grafana", "grafana/grafana:11.5.2", "True", "") + "," + pod("grafana", "grafana/grafana:12.0.0", "True", ""),
			expectedError: errors.New("read observability images: grafana is still rolling out: both grafana/grafana:11.5.2 and grafana/grafana:12.0.0 are serving"),
		},
		{
			name:          "stack is not deployed - should fail",
			expectedError: errors.New("read observability images: prometheus is not deployed in a21-observability"),
		},
	}

	for _, tc := range tt {
		t.Run(tc.name, func(t *testing.T) {
			runner := &obsRunnerStub{outputs: map[string][]byte{"kubectl --kubeconfig " + kc + " get deployments,daemonsets,pods -n a21-observability -o json": []byte(`{"items":[` + tc.items + `]}`)}}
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
