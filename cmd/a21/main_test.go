package main

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gugabfigueiredo/area21/lab"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestRun(t *testing.T) {
	tmp := t.TempDir()
	kc := filepath.Join(tmp, "dev2.yaml")
	area21KC := filepath.Join(tmp, "area21.yaml")
	remoteKC := filepath.Join(tmp, "homelab.yaml")
	stagingKC := filepath.Join(tmp, "staging.yaml")
	require.NoError(t, os.WriteFile(remoteKC, []byte("current-context: homelab\nclusters:\n- name: homelab\ncontexts:\n- name: homelab\n  context:\n    cluster: homelab\n"), 0o600))
	require.NoError(t, os.WriteFile(stagingKC, []byte("current-context: k3d-area21-staging\nclusters:\n- name: k3d-area21-staging\ncontexts:\n- name: k3d-area21-staging\n  context:\n    cluster: k3d-area21-staging\n"), 0o600))

	getDemoKey := "kubectl --kubeconfig " + area21KC + " get namespace a21-demo1 -o json --ignore-not-found=true"

	tt := []struct {
		name              string
		args              []string
		runner            *labRunnerStub
		expectedOutput    string
		expectedRunCalled []string
		expectedError     error
	}{
		{
			name:           "versions with bitcoind override - should print overridden image",
			args:           []string{"versions", "--override", "bitcoind=30.2"},
			runner:         &labRunnerStub{},
			expectedOutput: "bitcoind         bitcoin/bitcoin:30.2",
		},
		{
			name: "cluster init with explicit config - should pass isolation flags and export kubeconfig",
			args: []string{"cluster", "init", "--name", "dev2", "--config", "custom.yaml", "--kubeconfig", kc},
			runner: &labRunnerStub{
				outputs: map[string][]byte{
					"k3d cluster list -o json": []byte(`[]`),
					"k3d kubeconfig get dev2":  []byte("current-context: k3d-dev2\nclusters:\n- name: k3d-dev2\ncontexts:\n- name: k3d-dev2\n  context:\n    cluster: k3d-dev2\n"),
				},
			},
			expectedOutput: "cluster=dev2 kubeconfig=" + kc + "\n",
			expectedRunCalled: []string{
				"k3d cluster list -o json",
				"k3d cluster create dev2 --config custom.yaml --kubeconfig-update-default=false --kubeconfig-switch-context=false",
				"k3d kubeconfig get dev2",
			},
		},
		{
			name: "cluster init when running cluster already exists - should skip create and refresh kubeconfig",
			args: []string{"cluster", "init", "--name", "area21", "--kubeconfig", area21KC},
			runner: &labRunnerStub{
				outputs: map[string][]byte{
					"k3d cluster list -o json":  []byte(`[{"name":"area21","serversRunning":1}]`),
					"k3d kubeconfig get area21": []byte("current-context: k3d-area21\nclusters:\n- name: k3d-area21\ncontexts:\n- name: k3d-area21\n  context:\n    cluster: k3d-area21\n"),
				},
			},
			expectedOutput: "cluster=area21 kubeconfig=" + area21KC + "\n",
			expectedRunCalled: []string{
				"k3d cluster list -o json",
				"k3d kubeconfig get area21",
			},
		},
		{
			name: "cluster init when existing cluster is stopped - should report stopped cluster error",
			args: []string{"cluster", "init", "--name", "area21", "--kubeconfig", area21KC},
			runner: &labRunnerStub{
				outputs: map[string][]byte{
					"k3d cluster list -o json": []byte(`[{"name":"area21","serversRunning":0}]`),
				},
			},
			expectedRunCalled: []string{"k3d cluster list -o json"},
			expectedError:     errors.New("k3d cluster \"area21\" exists but is stopped; run `k3d cluster start area21` or `a21 cluster destroy --name area21`"),
		},
		{
			name:          "cluster init targeting existing foreign kubeconfig - should refuse without calling k3d",
			args:          []string{"cluster", "init", "--name", "area21", "--kubeconfig", remoteKC},
			runner:        &labRunnerStub{},
			expectedError: errors.New("refusing to overwrite " + remoteKC + ": existing kubeconfig is not owned by k3d-area21"),
		},
		{
			name:          "cluster destroy with stray positional arg - should return usage error without deleting default cluster",
			args:          []string{"cluster", "destroy", "dev2"},
			runner:        &labRunnerStub{},
			expectedError: errors.New(`usage: cluster destroy takes no positional arguments, got "dev2"`),
		},
		{
			name:          "cluster destroy with flag-like cluster name --all - should reject before calling k3d",
			args:          []string{"cluster", "destroy", "--name", "--all"},
			runner:        &labRunnerStub{},
			expectedError: errors.New(`invalid cluster name: "--all" must match RFC-1123 (alphanumeric and hyphens, max 32 chars)`),
		},
		{
			name:           "cluster destroy with prefix-colliding staging kubeconfig - should skip removing staging file",
			args:           []string{"cluster", "destroy", "--name", "area21", "--kubeconfig", stagingKC},
			runner:         &labRunnerStub{},
			expectedOutput: "destroyed cluster=area21 removed=skipped\n",
			expectedRunCalled: []string{
				"k3d cluster delete area21",
			},
		},
		{
			name:           "up with explicit run id - should atomically create namespace using isolated kubeconfig",
			args:           []string{"up", "--kubeconfig", area21KC, "--run-id", "demo1"},
			runner:         &labRunnerStub{},
			expectedOutput: "namespace=a21-demo1 run_id=demo1 profile=none relay=strfry persistent=false\n",
			expectedRunCalled: []string{
				"kubectl --kubeconfig " + area21KC + " create -f -",
			},
		},
		{
			name:           "relay build - should build Dockerfile.relay and import into k3d",
			args:           []string{"relay", "build", "--dir", "/tmp/repo", "--cluster", "area21"},
			runner:         &labRunnerStub{},
			expectedOutput: "image=ghcr.io/gugabfigueiredo/area21-relay:0.1.0 cluster=area21\n",
			expectedRunCalled: []string{
				"docker build -f /tmp/repo/Dockerfile.relay -t ghcr.io/gugabfigueiredo/area21-relay:0.1.0 /tmp/repo",
				"k3d image import ghcr.io/gugabfigueiredo/area21-relay:0.1.0 -c area21",
			},
		},
		{
			name:          "fund with +Inf amount - should return usage error",
			args:          []string{"fund", "--kubeconfig", area21KC, "a21-demo1", "bcrt1qtest", "Inf"},
			runner:        &labRunnerStub{},
			expectedError: errors.New(`usage: btc amount must be a finite positive number, got "Inf"`),
		},
		{
			name:          "logs against kube-system - should refuse unmanaged namespace",
			args:          []string{"logs", "--kubeconfig", area21KC, "kube-system"},
			runner:        &labRunnerStub{},
			expectedError: errors.New(`namespace is not managed by area21: "kube-system" must match a21-<run-id>`),
		},
		{
			name: "down with valid managed namespace - should inspect and delete using isolated kubeconfig",
			args: []string{"down", "--kubeconfig", area21KC, "a21-demo1"},
			runner: &labRunnerStub{
				outputs: map[string][]byte{
					getDemoKey: []byte(`{"metadata":{"name":"a21-demo1","labels":{"app.kubernetes.io/managed-by":"area21","area21.dev/ephemeral":"true"}}}`),
				},
			},
			expectedOutput: "deleted a21-demo1\n",
			expectedRunCalled: []string{
				getDemoKey,
				"kubectl --kubeconfig " + area21KC + " delete namespace a21-demo1 --ignore-not-found=true --wait=true",
			},
		},
		{
			name:          "unknown subcommand - should return usage error",
			args:          []string{"nope"},
			runner:        &labRunnerStub{},
			expectedError: errors.New(`usage: unknown command "nope"`),
		},
	}

	for _, tc := range tt {
		t.Run(tc.name, func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			err := run(context.Background(), tc.args, &stdout, &stderr, deps{labRun: tc.runner})
			if tc.expectedError != nil {
				require.EqualError(t, err, tc.expectedError.Error())
			} else {
				require.NoError(t, err)
			}
			if tc.expectedOutput != "" {
				assert.Contains(t, stdout.String(), tc.expectedOutput)
			} else {
				assert.Empty(t, stdout.String())
			}
			assert.Equal(t, tc.expectedRunCalled, tc.runner.RunCalledWith)
		})
	}

	_, err := os.Stat(remoteKC)
	assert.NoError(t, err)
	_, err = os.Stat(stagingKC)
	assert.NoError(t, err)
}

func TestRunClusterInit_EmbeddedTemplate(t *testing.T) {
	kc := filepath.Join(t.TempDir(), "embedded-kc.yaml")
	runner := &labRunnerStub{
		outputs: map[string][]byte{
			"k3d cluster list -o json":  []byte(`[]`),
			"k3d kubeconfig get area21": []byte("current-context: k3d-area21\nclusters:\n- name: k3d-area21\ncontexts:\n- name: k3d-area21\n  context:\n    cluster: k3d-area21\n"),
		},
	}

	var stdout, stderr bytes.Buffer
	err := run(context.Background(), []string{"cluster", "init", "--kubeconfig", kc}, &stdout, &stderr, deps{labRun: runner})
	require.NoError(t, err)
	require.Len(t, runner.RunCalledWith, 3)
	assert.Equal(t, "k3d cluster list -o json", runner.RunCalledWith[0])
	assert.True(t, strings.HasPrefix(runner.RunCalledWith[1], "k3d cluster create area21 --config "))
	assert.Contains(t, runner.RunCalledWith[1], "--kubeconfig-update-default=false --kubeconfig-switch-context=false")
	assert.Equal(t, "k3d kubeconfig get area21", runner.RunCalledWith[2])
}

type labRunnerStub struct {
	lab.Runner

	RunCalledWith []string
	outputs       map[string][]byte
}

func (r *labRunnerStub) Run(ctx context.Context, name string, args ...string) ([]byte, error) {
	return r.RunInput(ctx, nil, name, args...)
}

func (r *labRunnerStub) RunInput(ctx context.Context, stdin []byte, name string, args ...string) ([]byte, error) {
	key := name + " " + strings.Join(args, " ")
	r.RunCalledWith = append(r.RunCalledWith, key)
	return r.outputs[key], nil
}
