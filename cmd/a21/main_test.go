package main

import (
	"bytes"
	"cmp"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gugabfigueiredo/area21/internal/bridge"
	"github.com/gugabfigueiredo/area21/lab"
	"github.com/gugabfigueiredo/area21/verify"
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

	dev3KC := filepath.Join(tmp, "dev3.yaml")
	require.NoError(t, os.WriteFile(dev3KC, []byte("current-context: k3d-dev3\nclusters:\n- name: k3d-dev3\ncontexts:\n- name: k3d-dev3\n  context:\n    cluster: k3d-dev3\n"), 0o600))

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
					"k3d node list -o json":    []byte(strings.ReplaceAll(oneNode, "area21", "dev2")),
					"k3d kubeconfig get dev2":  []byte("current-context: k3d-dev2\nclusters:\n- name: k3d-dev2\ncontexts:\n- name: k3d-dev2\n  context:\n    cluster: k3d-dev2\n"),
				},
			},
			expectedOutput: "cluster=dev2 kubeconfig=" + kc + "\n",
			expectedRunCalled: []string{
				"k3d cluster list -o json",
				"k3d cluster create dev2 --config custom.yaml --kubeconfig-update-default=false --kubeconfig-switch-context=false",
				"k3d node list -o json",
				keepIPv6OutOfN0,
				"k3d kubeconfig get dev2",
			},
		},
		{
			name: "cluster init when running cluster already exists - should skip create and refresh kubeconfig",
			args: []string{"cluster", "init", "--name", "area21", "--kubeconfig", area21KC},
			runner: &labRunnerStub{
				outputs: map[string][]byte{
					"k3d cluster list -o json":  []byte(`[{"name":"area21","serversRunning":1}]`),
					"k3d node list -o json":     []byte(oneNode),
					"k3d kubeconfig get area21": []byte("current-context: k3d-area21\nclusters:\n- name: k3d-area21\ncontexts:\n- name: k3d-area21\n  context:\n    cluster: k3d-area21\n"),
				},
			},
			expectedOutput: "cluster=area21 kubeconfig=" + area21KC + "\n",
			expectedRunCalled: []string{
				"k3d cluster list -o json",
				"k3d node list -o json",
				keepIPv6OutOfN0,
				"k3d kubeconfig get area21",
			},
		},
		{
			name: "cluster init on a running cluster nobody can tie to a21 - should leave its nodes alone",
			args: []string{"cluster", "init", "--name", "work", "--kubeconfig", filepath.Join(tmp, "work.yaml")},
			runner: &labRunnerStub{outputs: map[string][]byte{
				"k3d cluster list -o json": []byte(`[{"name":"work","serversRunning":1}]`),
				"k3d kubeconfig get work":  []byte("current-context: k3d-work\nclusters:\n- name: k3d-work\ncontexts:\n- name: k3d-work\n  context:\n    cluster: k3d-work\n"),
			}},
			expectedOutput:    "cluster=work kubeconfig=" + filepath.Join(tmp, "work.yaml") + "\n",
			expectedRunCalled: []string{"k3d cluster list -o json", "k3d kubeconfig get work"},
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
			expectedError:     errors.New("k3d cluster \"area21\" exists but is stopped; run `k3d cluster start area21` or `a21 cluster destroy --name area21 --kubeconfig " + area21KC + " --force`, which also deletes the scorecard and its history"),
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
			args:           []string{"cluster", "destroy", "--name", "area21", "--kubeconfig", stagingKC, "--force"},
			runner:         &labRunnerStub{},
			expectedOutput: "destroyed cluster=area21 removed=skipped\n",
			expectedRunCalled: []string{
				"k3d cluster delete area21",
			},
		},
		{
			name:          "cluster destroy without force - should refuse without calling k3d",
			args:          []string{"cluster", "destroy", "--kubeconfig", stagingKC},
			runner:        &labRunnerStub{},
			expectedError: errors.New("destroying cluster area21 also deletes the scorecard, its history and every lab; pass --force to confirm"),
		},
		{
			name:          "cluster destroy of a cluster area21 did not set up - should refuse even with force",
			args:          []string{"cluster", "destroy", "--name", "homelab", "--kubeconfig", stagingKC, "--force"},
			runner:        &labRunnerStub{},
			expectedError: errors.New("refusing to destroy cluster homelab: " + stagingKC + " does not belong to it, so area21 may not have created it"),
		},
		{
			name:              "cluster destroy of another area21 cluster - should delete it and its kubeconfig",
			args:              []string{"cluster", "destroy", "--name", "dev3", "--kubeconfig", dev3KC, "--force"},
			runner:            &labRunnerStub{},
			expectedOutput:    "destroyed cluster=dev3 removed=" + dev3KC + "\n",
			expectedRunCalled: []string{"k3d cluster delete dev3"},
		},
		{
			name:           "up with explicit run id - should atomically create namespace using isolated kubeconfig",
			args:           []string{"up", "--kubeconfig", area21KC, "--run-id", "demo1"},
			runner:         &labRunnerStub{},
			expectedOutput: "namespace=a21-demo1 run_id=demo1 profile=none relay=none persistent=false\n",
			expectedRunCalled: []string{
				"kubectl --kubeconfig " + area21KC + " create -f -",
				"k3d node list -o json",
				"kubectl --kubeconfig " + area21KC + " get nodes,networkpolicies,pods -n a21-observability -o json",
			},
		},
		{
			name: "relay build - should build Dockerfile.relay and import into k3d",
			args: []string{"relay", "build", "--dir", "/tmp/repo", "--cluster", "area21"},
			runner: &labRunnerStub{outputs: map[string][]byte{
				"k3d node list -o json": []byte(oneNode),
				"docker image inspect --format {{.Id}} ghcr.io/gugabfigueiredo/area21-relay:0.2.0":           []byte("sha256:new"),
				"docker exec n0 ctr -n k8s.io images ls -q name==ghcr.io/gugabfigueiredo/area21-relay:0.2.0": []byte("ghcr.io/gugabfigueiredo/area21-relay:0.2.0"),
				"docker exec n0 ctr -n k8s.io images ls name==ghcr.io/gugabfigueiredo/area21-relay:0.2.0":    []byte("ghcr.io/gugabfigueiredo/area21-relay:0.2.0 application/x sha256:new 9 MiB"),
			}},
			expectedOutput: "image=ghcr.io/gugabfigueiredo/area21-relay:0.2.0 cluster=area21\n",
			expectedRunCalled: []string{
				"docker build -f /tmp/repo/Dockerfile.relay -t ghcr.io/gugabfigueiredo/area21-relay:0.2.0 /tmp/repo",
				"k3d node list -o json",
				"docker image inspect --format {{.Id}} ghcr.io/gugabfigueiredo/area21-relay:0.2.0",
				"k3d image import ghcr.io/gugabfigueiredo/area21-relay:0.2.0 -c area21",
				"docker exec n0 ctr -n k8s.io images ls -q name==ghcr.io/gugabfigueiredo/area21-relay:0.2.0",
				"docker exec n0 ctr -n k8s.io images ls name==ghcr.io/gugabfigueiredo/area21-relay:0.2.0",
			},
		},
		{
			name: "zap build - should build Dockerfile.zap and import into k3d",
			args: []string{"zap", "build", "--dir", "/tmp/repo", "--cluster", "area21"},
			runner: &labRunnerStub{outputs: map[string][]byte{
				"k3d node list -o json": []byte(oneNode),
				"docker image inspect --format {{.Id}} ghcr.io/gugabfigueiredo/area21-zap:0.2.0":           []byte("sha256:new"),
				"docker exec n0 ctr -n k8s.io images ls -q name==ghcr.io/gugabfigueiredo/area21-zap:0.2.0": []byte("ghcr.io/gugabfigueiredo/area21-zap:0.2.0"),
				"docker exec n0 ctr -n k8s.io images ls name==ghcr.io/gugabfigueiredo/area21-zap:0.2.0":    []byte("ghcr.io/gugabfigueiredo/area21-zap:0.2.0 application/x sha256:new 9 MiB"),
			}},
			expectedOutput: "image=ghcr.io/gugabfigueiredo/area21-zap:0.2.0 cluster=area21\n",
			expectedRunCalled: []string{
				"docker build -f /tmp/repo/Dockerfile.zap -t ghcr.io/gugabfigueiredo/area21-zap:0.2.0 /tmp/repo",
				"k3d node list -o json",
				"docker image inspect --format {{.Id}} ghcr.io/gugabfigueiredo/area21-zap:0.2.0",
				"k3d image import ghcr.io/gugabfigueiredo/area21-zap:0.2.0 -c area21",
				"docker exec n0 ctr -n k8s.io images ls -q name==ghcr.io/gugabfigueiredo/area21-zap:0.2.0",
				"docker exec n0 ctr -n k8s.io images ls name==ghcr.io/gugabfigueiredo/area21-zap:0.2.0",
			},
		},
		{
			name:          "zap without a subcommand - should return usage error",
			args:          []string{"zap"},
			runner:        &labRunnerStub{},
			expectedError: errors.New("usage: zap requires subcommand (build)"),
		},
		{
			name:          "zap with an unknown subcommand - should return usage error",
			args:          []string{"zap", "push"},
			runner:        &labRunnerStub{},
			expectedError: errors.New(`usage: unknown zap subcommand "push"`),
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
			name:           "obs status when not installed - should report installed=false",
			args:           []string{"obs", "status", "--kubeconfig", area21KC},
			runner:         &labRunnerStub{},
			expectedOutput: "namespace=a21-observability installed=false\n",
			expectedRunCalled: []string{
				"kubectl --kubeconfig " + area21KC + " get namespace a21-observability -o json --ignore-not-found=true",
			},
		},
		{
			name: "obs down - should uninstall helm release before deleting namespace",
			args: []string{"obs", "down", "--force", "--kubeconfig", area21KC},
			runner: &labRunnerStub{
				outputs: map[string][]byte{
					"kubectl --kubeconfig " + area21KC + " get namespace a21-observability -o json --ignore-not-found=true": []byte(`{"metadata":{"name":"a21-observability","labels":{"app.kubernetes.io/managed-by":"area21","area21.dev/ephemeral":"false"}}}`),
				},
			},
			expectedOutput: "deleted a21-observability\n",
			expectedRunCalled: []string{
				"kubectl --kubeconfig " + area21KC + " get namespace a21-observability -o json --ignore-not-found=true",
				"helm uninstall observability --kubeconfig " + area21KC + " --namespace a21-observability --ignore-not-found",
				"kubectl --kubeconfig " + area21KC + " get namespace a21-observability -o json --ignore-not-found=true",
				"kubectl --kubeconfig " + area21KC + " delete namespace a21-observability --ignore-not-found=true --wait=true",
			},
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
	const inspect = `docker inspect --format {{(index .NetworkSettings.Networks "k3d-area21").IPAddress}} n0`
	kc := filepath.Join(t.TempDir(), "embedded-kc.yaml")
	runner := &labRunnerStub{
		outputs: map[string][]byte{
			"k3d cluster list -o json":  []byte(`[]`),
			"k3d node list -o json":     []byte(oneNode),
			inspect:                     []byte("172.21.0.2\n"),
			"k3d kubeconfig get area21": []byte("current-context: k3d-area21\nclusters:\n- name: k3d-area21\ncontexts:\n- name: k3d-area21\n  context:\n    cluster: k3d-area21\n"),
		},
	}

	var stdout, stderr bytes.Buffer
	err := run(context.Background(), []string{"cluster", "init", "--kubeconfig", kc}, &stdout, &stderr, deps{labRun: runner})
	require.NoError(t, err)
	require.Len(t, runner.RunCalledWith, 11)
	assert.True(t, strings.HasPrefix(runner.RunCalledWith[1], "k3d cluster create area21 --config "))
	assert.Contains(t, runner.RunCalledWith[1], "--kubeconfig-update-default=false --kubeconfig-switch-context=false")
	assert.Equal(t, []string{
		"k3d cluster list -o json", "k3d node list -o json", inspect, "k3d cluster stop area21",
		"docker network disconnect k3d-area21 n0", "docker network connect --ip 172.21.0.2 k3d-area21 n0", "k3d cluster start area21", "k3d node list -o json", keepIPv6OutOfN0, "k3d kubeconfig get area21",
	}, slices.Delete(slices.Clone(runner.RunCalledWith), 1, 2))
}

func TestRunClusterInit_IPv6CannotBeKeptOut(t *testing.T) {
	kc := filepath.Join(t.TempDir(), "kc.yaml")
	for _, tc := range []struct {
		name         string
		listed       string
		expectedLast string
	}{
		{name: "new cluster - should not leave one behind that is open", listed: `[]`, expectedLast: "k3d cluster delete area21"},
		{name: "cluster that was there - should never delete it", listed: `[{"name":"area21","serversRunning":1}]`, expectedLast: keepIPv6OutOfN0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			runner := &openNodeRunnerStub{labRunnerStub{outputs: map[string][]byte{"k3d cluster list -o json": []byte(tc.listed), "k3d node list -o json": []byte(oneNode)}}}
			err := run(context.Background(), []string{"cluster", "init", "--config", "c.yaml", "--kubeconfig", kc}, io.Discard, io.Discard, deps{labRun: runner})
			require.EqualError(t, err, "keep the pods of n0 off IPv6: refused")
			assert.Equal(t, tc.expectedLast, runner.RunCalledWith[len(runner.RunCalledWith)-1])
			assert.NoFileExists(t, kc)
		})
	}
}

type openNodeRunnerStub struct{ labRunnerStub }

func (r *openNodeRunnerStub) Run(ctx context.Context, name string, args ...string) ([]byte, error) {
	out, err := r.labRunnerStub.Run(ctx, name, args...)
	if name == "docker" && args[0] == "exec" {
		return nil, errors.New("refused")
	}
	return out, err
}

func TestRunClusterInit_AddressesCannotBeFixed(t *testing.T) {
	kc := filepath.Join(t.TempDir(), "kc.yaml")
	runner := &labRunnerStub{outputs: map[string][]byte{"k3d cluster list -o json": []byte(`[]`), "k3d node list -o json": []byte(`[]`)}}
	err := run(context.Background(), []string{"cluster", "init", "--kubeconfig", kc}, io.Discard, io.Discard, deps{labRun: runner})
	require.EqualError(t, err, "k3d cluster area21 has no nodes on this machine")
	assert.Equal(t, "k3d cluster delete area21", runner.RunCalledWith[len(runner.RunCalledWith)-1])
	assert.NoFileExists(t, kc)
}

func TestRunClusterInit_InterruptedWhileFixingAddresses(t *testing.T) {
	kc := filepath.Join(t.TempDir(), "kc.yaml")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	runner := &interruptedRunnerStub{interruptAt: "k3d node list -o json", interrupt: cancel, listed: []byte(`[]`)}
	err := run(ctx, []string{"cluster", "init", "--kubeconfig", kc}, io.Discard, io.Discard, deps{labRun: runner})
	require.EqualError(t, err, "list nodes of area21: context canceled")
	assert.Equal(t, []string{"k3d cluster delete area21"}, runner.ranAfter)
	assert.NoFileExists(t, kc)
}

type interruptedRunnerStub struct {
	lab.Runner

	interruptAt string
	interrupt   func()
	listed      []byte
	interrupted bool
	ranAfter    []string
}

func (r *interruptedRunnerStub) Run(ctx context.Context, name string, args ...string) ([]byte, error) {
	key := name + " " + strings.Join(args, " ")
	if key == r.interruptAt {
		r.interrupted = true
		r.interrupt()
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if r.interrupted {
		r.ranAfter = append(r.ranAfter, key)
	}
	return r.listed, nil
}

func TestWarnNetworkRules(t *testing.T) {
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	kc := filepath.Join(t.TempDir(), "kc.yaml")
	require.NoError(t, os.WriteFile(kc, []byte("current-context: k3d-area21\n"), 0o600))
	reader := func(node, ip string) string {
		return `{"kind":"Pod","metadata":{"labels":{"app.kubernetes.io/name":"alloy"}},"spec":{"nodeName":"` + node + `"},"status":{"phase":"Running","podIP":"` + ip + `"}}`
	}
	for name, tc := range map[string]struct {
		pods           string
		nodes          string
		ipv6           string
		expectedOutput string
	}{
		"a pod gets out over IPv6 - should name the repair": {
			pods: `{"items":[]}`, ipv6: "it has no rule against it\na pod reached the node\ntried\n",
			expectedOutput: "a21: warning: parts can get past the network rules over IPv6: n0: it has no rule against it, a pod reached the node; run `a21 cluster init --name area21 --kubeconfig " + kc + "`, which interrupts nothing\n",
		},
		"IPv6 cannot be judged - should say why":           {pods: `{"items":[]}`, nodes: "[", expectedOutput: "a21: warning: check IPv6 between pods: decode nodes of area21: unexpected end of JSON input\n"},
		"no pod to ask over IPv6 yet - should stay silent": {pods: `{"items":[]}`, ipv6: "\n"},
		"rules that do not hold - should name the open routes and the repair": {
			pods:           `{"items":[{"kind":"NetworkPolicy"},{"kind":"Node","metadata":{"name":"n0"}},{"kind":"Node","metadata":{"name":"n1"}},` + reader("n0", "10.0.0.1") + "," + reader("n1", "10.0.1.1") + `]}`,
			expectedOutput: "a21: warning: network rules do not hold, open against a rule: n0 -> n1, n1 -> n0; parts can reach what a rule forbids until you run `docker restart n0 n1`, which interrupts every lab and empties parts that keep their data in memory\n",
		},
		"a node without a log reader - should say it was not asked": {
			pods:           `{"items":[{"kind":"NetworkPolicy"},{"kind":"Node","metadata":{"name":"n0"}},{"kind":"Node","metadata":{"name":"n1"}},` + reader("n0", "10.0.0.1") + `]}`,
			expectedOutput: "a21: warning: network rules not checked: no running log reader on n1\n",
		},
		"nothing to ask - should stay silent":    {pods: `{"items":[]}`},
		"answer cannot be read - should say why": {pods: `{`, expectedOutput: "a21: warning: check network rules: decode pods: unexpected end of JSON input\n"},
	} {
		t.Run(name, func(t *testing.T) {
			var output bytes.Buffer
			runner := &quietRunnerStub{outputs: map[string][]byte{
				"kubectl --kubeconfig " + kc + " get nodes,networkpolicies,pods -n a21-observability -o json": []byte(tc.pods),
				"k3d node list -o json":     []byte(cmp.Or(tc.nodes, oneNode)),
				"docker exec n0 (try IPv6)": []byte(cmp.Or(tc.ipv6, "tried\n")),
			}}
			warnNetworkRules(context.Background(), &output, runner, kc, "")
			assert.Equal(t, tc.expectedOutput, output.String())
		})
	}
}

func TestRunAdd_RulesCannotBeJudged(t *testing.T) {
	kc := filepath.Join(t.TempDir(), "kc.yaml")
	require.NoError(t, os.WriteFile(kc, []byte("current-context: k3d-area21\n"), 0o600))
	runner := &labRunnerStub{outputs: map[string][]byte{
		"kubectl --kubeconfig " + kc + " get namespace a21-demo -o json --ignore-not-found=true":      []byte(`{"metadata":{"labels":{"app.kubernetes.io/managed-by":"area21","area21.dev/ephemeral":"true"}}}`),
		"kubectl --kubeconfig " + kc + " -n a21-demo get deployments -o json":                         []byte(`{"items":[]}`),
		"kubectl --kubeconfig " + kc + " get nodes,networkpolicies,pods -n a21-observability -o json": []byte(`{`),
	}}
	var stderr bytes.Buffer
	require.NoError(t, run(context.Background(), []string{"add", "--kubeconfig", kc, "demo", "khatru"}, io.Discard, &stderr, deps{labRun: runner}))
	assert.Equal(t, "a21: warning: check IPv6 between pods: decode nodes of area21: unexpected end of JSON input\n"+
		"a21: warning: check network rules: decode pods: unexpected end of JSON input\n", stderr.String())
}

type quietRunnerStub struct {
	lab.CommandRunner

	outputs map[string][]byte
}

func (r *quietRunnerStub) Run(_ context.Context, name string, args ...string) ([]byte, error) {
	key := name + " " + strings.Join(args, " ")
	if strings.HasPrefix(key, "docker exec n0 sh -c if ! ip6tables") {
		key = "docker exec n0 (try IPv6)"
	}
	return r.outputs[key], nil
}

type labRunnerStub struct {
	lab.Runner

	RunCalledWith []string
	outputs       map[string][]byte
}

func (r *labRunnerStub) Run(ctx context.Context, name string, args ...string) ([]byte, error) {
	return r.RunInput(ctx, nil, name, args...)
}

const keepIPv6OutOfN0 = "docker exec n0 (keep the pods off IPv6)"

type namelessRunnerStub struct {
	labRunnerStub
	losesNames bool
	lost       atomic.Bool
}

func (r *namelessRunnerStub) Run(ctx context.Context, name string, args ...string) ([]byte, error) {
	if name == "helm" && slices.Contains(args, "strfry") {
		r.lost.Store(r.losesNames)
	}
	if r.lost.Load() && slices.Contains(args, "deployments,services") {
		return []byte(`{"items":[{"kind":"Deployment","status":{}}]}`), nil
	}
	return r.labRunnerStub.Run(ctx, name, args...)
}

func (r *labRunnerStub) RunInput(ctx context.Context, stdin []byte, name string, args ...string) ([]byte, error) {
	if out, ok := networkReply(name, args); ok {
		return out, nil
	}
	key := name + " " + strings.Join(args, " ")
	if strings.HasPrefix(key, `docker exec n0 sh -c printf %s "$1" > /bin/k3d-entrypoint-a21-no-pod-ipv6.sh.new `) {
		key = keepIPv6OutOfN0
	}
	r.RunCalledWith = append(r.RunCalledWith, key)
	return r.outputs[key], nil
}

func TestRunVerify_DeployFailure(t *testing.T) {
	tmp := t.TempDir()
	kc := filepath.Join(tmp, "area21.yaml")
	raw, err := os.ReadFile("../../versions.yaml")
	require.NoError(t, err)
	edited := filepath.Join(tmp, "versions.yaml")
	require.NoError(t, os.WriteFile(edited, bytes.Replace(raw, []byte(`tag: "1.1.4"`), []byte(`tag: "1.1.5"`), 1), 0o600))

	tt := []struct {
		name           string
		args           []string
		cancelled      bool
		helmError      error
		expectedTarget string
		expectedChecks []string
	}{
		{
			name:           "overridden relay never becomes ready - should publish FAIL for every contract of the run",
			args:           []string{"--override", "strfry=1.1.5"},
			expectedTarget: "override:strfry=1.1.5",
			expectedChecks: []string{"nip11-info 0", "nip01-roundtrip 0", "traefik-relay-route 0"},
		},
		{
			name:           "manifest file with another relay version - should not publish under baseline",
			args:           []string{"--file", edited},
			expectedTarget: "override:strfry=1.1.5",
			expectedChecks: []string{"nip11-info 0", "nip01-roundtrip 0", "traefik-relay-route 0"},
		},
		{
			name:      "run interrupted by the user - should publish nothing",
			args:      []string{"--override", "strfry=1.1.5"},
			cancelled: true,
		},
		{
			name:      "registry is down - should publish nothing",
			args:      []string{"--override", "strfry=1.1.5"},
			helmError: lab.ErrLabFault,
		},
		{
			name:      "helm is not installed - should publish nothing",
			args:      []string{"--override", "strfry=1.1.5"},
			helmError: &exec.Error{Name: "helm", Err: exec.ErrNotFound},
		},
	}

	for _, tc := range tt {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()

			var target string
			var checks []string
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodPut {
					return
				}
				labels := strings.Split(r.URL.Path, "/")
				for i, l := range labels {
					switch l {
					case "target@base64":
						target = decodeLabel(t, labels[i+1])
					case "check@base64":
						body, _ := io.ReadAll(r.Body)
						_, status, _ := strings.Cut(string(body), "\narea21_contract_status ")
						checks = append(checks, decodeLabel(t, labels[i+1])+" "+strings.SplitN(status, "\n", 2)[0])
					}
				}
			}))
			defer srv.Close()

			helmErr := errors.New("context deadline exceeded")
			if tc.helmError != nil {
				helmErr = tc.helmError
			}
			runner := &failingHelmStub{err: helmErr, onHelm: func() {
				if tc.cancelled {
					cancel()
				}
			}}
			args := append([]string{"verify", "--profile", "nostr", "--check-ingress", "--kubeconfig", kc, "--pushgateway", srv.URL}, tc.args...)
			var stdout, stderr bytes.Buffer
			err := run(ctx, args, &stdout, &stderr, deps{labRun: runner, newID: func() (string, error) { return "demo1", nil }})

			require.ErrorContains(t, err, "helm install strfry: "+helmErr.Error())
			assert.Equal(t, tc.expectedTarget, target)
			assert.Equal(t, tc.expectedChecks, checks)
		})
	}
}

func TestRunVerify_CompletedRun(t *testing.T) {
	relay := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"name":"fake","supported_nips":[1,11]}`))
	}))
	defer relay.Close()
	bin := t.TempDir()
	forward := "#!/bin/sh\necho \"Forwarding from 127.0.0.1:" + relay.URL[strings.LastIndex(relay.URL, ":")+1:] + " -> 7777\"\nexec sleep 30\n"
	require.NoError(t, os.WriteFile(filepath.Join(bin, "kubectl"), []byte(forward), 0o700))
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))

	tt := []struct {
		name           string
		pushStatus     int
		noMetrics      bool
		losesNames     bool
		expectedOutput []string
		expectedError  string
		expectedStderr string
	}{
		{
			name:           "name server stops before the checks - should publish what passed and blame no part",
			pushStatus:     http.StatusAccepted,
			losesNames:     true,
			expectedOutput: []string{"nip11-info 1"},
			expectedError:  "the lab itself failed: it lost its name server lab-dns during 1 checks",
			expectedStderr: "a21: not judged and not published: nostr-relay nip01-roundtrip failed while the lab had lost its name server lab-dns: ",
		},
		{
			name:           "one contract fails - should publish each result and exit with an error",
			pushStatus:     http.StatusAccepted,
			expectedOutput: []string{"nip11-info 1", "nip01-roundtrip 0"},
			expectedError:  "contract verification failed",
		},
		{
			name:           "scorecard refuses the results - should say so in the error",
			pushStatus:     http.StatusInternalServerError,
			expectedOutput: []string{"nip11-info 1", "nip01-roundtrip 0"},
			expectedError:  "publish verify metrics: push metric nostr-relay/nip11-info status 500: ",
		},
		{
			name:          "metrics are turned off - should publish nothing",
			noMetrics:     true,
			expectedError: "contract verification failed",
		},
	}

	for _, tc := range tt {
		t.Run(tc.name, func(t *testing.T) {
			var output []string
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				labels := strings.Split(r.URL.Path, "/")
				if i := slices.Index(labels, "check@base64"); i > 0 {
					body, _ := io.ReadAll(r.Body)
					_, status, _ := strings.Cut(string(body), "\narea21_contract_status ")
					output = append(output, decodeLabel(t, labels[i+1])+" "+strings.SplitN(status, "\n", 2)[0])
				}
				w.WriteHeader(tc.pushStatus)
			}))
			defer srv.Close()

			args := []string{"verify", "--profile", "nostr", "--check-ingress=false", "--override", "strfry=1.1.5",
				"--kubeconfig", filepath.Join(t.TempDir(), "area21.yaml"), "--pushgateway", srv.URL, "--no-metrics=" + strconv.FormatBool(tc.noMetrics)}
			getNamespace := "kubectl --kubeconfig " + args[7] + " get namespace a21-demo1 -o json --ignore-not-found=true"
			runner := &namelessRunnerStub{losesNames: tc.losesNames, labRunnerStub: labRunnerStub{outputs: map[string][]byte{getNamespace: []byte(`{"metadata":{"labels":{"app.kubernetes.io/managed-by":"area21","area21.dev/ephemeral":"true"}}}`)}}}
			var stdout, stderr bytes.Buffer
			err := run(context.Background(), args, &stdout, &stderr, deps{labRun: runner, newID: func() (string, error) { return "demo1", nil }})
			require.ErrorContains(t, err, tc.expectedError)
			assert.Equal(t, tc.expectedOutput, output)
			assert.Contains(t, stderr.String(), tc.expectedStderr)
			assert.Contains(t, runner.RunCalledWith, "kubectl --kubeconfig "+args[7]+" delete namespace a21-demo1 --ignore-not-found=true --wait=true")
		})
	}
}

func TestPublishVerifyResults_OutdatedBaseline(t *testing.T) {
	var output []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			_, _ = w.Write([]byte(`{"data":[{"labels":{"job":"area21_contracts","target":"baseline","milestone":"M1","seam":"bitcoind","check":"rpc-and-mine"},
				"area21_contract_status":{"metrics":[{"value":"1"}]},
				"area21_contract_images":{"metrics":[{"labels":{"images":"bitcoind=bitcoin/bitcoin:1.0"},"value":"1"}]}}]}`))
			return
		}
		labels := strings.Split(r.URL.Path, "/")
		if i := slices.Index(labels, "check@base64"); i > 0 && decodeLabel(t, labels[i+1]) == "rpc-and-mine" {
			body, _ := io.ReadAll(r.Body)
			_, status, _ := strings.Cut(string(body), "\narea21_contract_status ")
			output = append(output, strings.SplitN(status, "\n", 2)[0])
		}
	}))
	defer srv.Close()

	results := []verify.Result{{Seam: "nostr-relay", Check: "nip11-info", Variant: "strfry", Passed: true}}
	cfg := verify.PushConfig{BaseURL: srv.URL, HTTPClient: srv.Client()}
	require.NoError(t, publishVerifyResults(context.Background(), io.Discard, io.Discard, cfg, true, "baseline", results))
	assert.Equal(t, []string{"-1"}, output)
}

func TestRunVerify_MisleadingFlags(t *testing.T) {
	tt := []struct {
		name          string
		args          []string
		expectedError error
	}{
		{
			name:          "baseline target with another version - should refuse",
			args:          []string{"--override", "strfry=1.1.5", "--target", "baseline"},
			expectedError: errors.New("usage: --target baseline is only for the parts and versions area21 pins; this run is override:strfry=1.1.5"),
		},
		{
			name:          "target names a version the run does not use - should refuse",
			args:          []string{"--target", "override:strfry=9.9.9"},
			expectedError: errors.New("usage: --target override:strfry=9.9.9 names versions this run does not use; this run is baseline"),
		},
		{
			name:          "override of a component the profile does not deploy - should refuse",
			args:          []string{"--override", "bitcoind=99.9"},
			expectedError: errors.New("usage: --override bitcoind has no effect: profile nostr deploys only strfry"),
		},
		{
			name:          "override of the name server - should say it is no part",
			args:          []string{"--override", "coredns=99.9"},
			expectedError: errors.New("usage: --override coredns: the name server is equipment of the lab, not a part that verify judges; `a21 up` and `a21 add` take it"),
		},
		{
			name:          "wallet for a profile without one - should refuse",
			args:          []string{"--wallet", "alby-hub"},
			expectedError: errors.New("usage: --wallet has no effect: profile nostr deploys no wallet service"),
		},
		{
			name:          "profile that deploys nothing - should refuse",
			args:          []string{"--profile", "none", "--relay", "nope"},
			expectedError: errors.New("usage: verify requires a profile with modules (core, bitcoin, nostr, lightning, zaps, nwc)"),
		},
		{
			name:          "unknown wallet - should list the valid ones",
			args:          []string{"--profile", "nwc", "--wallet", "lnbits"},
			expectedError: errors.New(`unknown wallet variant: "lnbits" (valid: alby-hub)`),
		},
	}

	for _, tc := range tt {
		t.Run(tc.name, func(t *testing.T) {
			runner := &labRunnerStub{}
			args := append([]string{"verify", "--profile", "nostr", "--kubeconfig", filepath.Join(t.TempDir(), "area21.yaml")}, tc.args...)
			err := run(context.Background(), args, io.Discard, io.Discard, deps{labRun: runner})
			require.EqualError(t, err, tc.expectedError.Error())
			assert.Empty(t, runner.RunCalledWith)
		})
	}
}

func TestRunVerify_Parts(t *testing.T) {
	kc := filepath.Join(t.TempDir(), "area21.yaml")
	tt := []struct {
		name          string
		args          []string
		expectedError string
	}{
		{name: "parts next to a profile - should refuse", args: []string{"--parts", "strfry", "--profile", "nostr"}, expectedError: "usage: --parts already names every part; drop --profile"},
		{name: "parts next to a relay - should refuse", args: []string{"--parts", "strfry", "--relay", "strfry"}, expectedError: "usage: --parts already names every part; drop --relay"},
		{name: "parts next to a wallet - should refuse", args: []string{"--parts", "strfry", "--wallet", "alby-hub"}, expectedError: "usage: --parts already names every part; drop --wallet"},
		{name: "empty list - should refuse", args: []string{"--parts", ""}, expectedError: "invalid parts: the list is empty"},
		{name: "something missing - should name it", args: []string{"--parts", "lnd"}, expectedError: "invalid parts: lnd needs bitcoind"},
		{name: "nobody to pay a zap - should name who is missing", args: []string{"--parts", "bitcoind,lnd,strfry,zap"}, expectedError: "invalid parts: checking zap needs cln, which pays in that check"},
		{name: "override of a part not listed - should refuse", args: []string{"--parts", "bitcoind,strfry", "--override", "lnd=v1"}, expectedError: "usage: --override lnd has no effect: --parts bitcoind,strfry deploys only bitcoind, strfry"},
		{name: "required login without khatru - should refuse", args: []string{"--parts", "bitcoind,strfry", "--require-auth"}, expectedError: "invalid relay option: --require-auth needs khatru among the parts, got bitcoind,strfry"},
	}
	for _, tc := range tt {
		t.Run(tc.name, func(t *testing.T) {
			runner := &labRunnerStub{}
			err := run(context.Background(), append([]string{"verify", "--kubeconfig", kc}, tc.args...), io.Discard, io.Discard, deps{labRun: runner})
			require.EqualError(t, err, tc.expectedError)
			assert.Empty(t, runner.RunCalledWith)
		})
	}
}

func TestRunUp_Parts(t *testing.T) {
	kc := filepath.Join(t.TempDir(), "area21.yaml")
	runner := &labRunnerStub{}
	var stdout bytes.Buffer
	err := run(context.Background(), []string{"up", "--kubeconfig", kc, "--run-id", "demo1", "--parts", "KHATRU"}, &stdout, io.Discard, deps{labRun: runner})
	require.NoError(t, err)
	assert.Equal(t, "namespace=a21-demo1 run_id=demo1 parts=khatru persistent=false\n"+
		"relay=ws://khatru.example.com:7777\nrelay_ingress=ws://khatru.demo1.localhost:21080\n"+
		"port_forward_relay=kubectl --kubeconfig "+kc+" -n a21-demo1 port-forward svc/khatru :7777\n", stdout.String())
	assert.Contains(t, strings.Join(runner.RunCalledWith, "\n"), "variant=khatru")
}

func TestRunUp_EmptyLab(t *testing.T) {
	kc := filepath.Join(t.TempDir(), "area21.yaml")
	var stdout bytes.Buffer
	err := run(context.Background(), []string{"up", "--kubeconfig", kc, "--run-id", "demo1"}, &stdout, io.Discard, deps{labRun: &labRunnerStub{}})
	require.NoError(t, err)
	assert.Equal(t, "namespace=a21-demo1 run_id=demo1 profile=none relay=none persistent=false\n", stdout.String())
}

func TestRunUp_OutsideRelay(t *testing.T) {
	kc := filepath.Join(t.TempDir(), "area21.yaml")
	require.NoError(t, os.WriteFile(kc, []byte("current-context: k3d-area21\n"), 0o600))
	var stderr bytes.Buffer
	err := run(context.Background(), []string{"up", "--kubeconfig", kc, "--parts", "image:me/my-relay:1"}, io.Discard, &stderr, deps{labRun: &outsideRelayStub{}})
	require.ErrorContains(t, err, "start my-relay: crashed")
	assert.Equal(t, "a21: preparing my-relay from image:me/my-relay:1; a first build or pull can take minutes\n", stderr.String())
}

func TestRunVerify_PartsFail(t *testing.T) {
	kc := filepath.Join(t.TempDir(), "area21.yaml")
	tt := []struct {
		name           string
		parts          string
		expectedOutput []string
	}{
		{name: "chain fails next to a relay - should fail only what needs the chain", parts: "khatru,bitcoind", expectedOutput: []string{"rpc-and-mine", "zmq-endpoints"}},
		{name: "relay fails - should name the relay in its rows", parts: "khatru", expectedOutput: []string{"nip11-info/khatru", "nip01-roundtrip/khatru"}},
		{
			name:  "chain fails under a wallet - should name the wallet and relay in its row",
			parts: "bitcoind,cln,lnd,khatru,alby-hub",
			expectedOutput: []string{
				"rpc-and-mine", "zmq-endpoints", "sync-and-channel", "bolt11-payment", "rpc-and-sync", "cross-impl-payment", "nip47-pay-invoice/alby-hub/khatru",
			},
		},
	}
	for _, tc := range tt {
		t.Run(tc.name, func(t *testing.T) {
			var stdout bytes.Buffer
			err := run(context.Background(), []string{"verify", "--no-metrics", "--check-ingress=false", "--kubeconfig", kc, "--parts", tc.parts},
				&stdout, io.Discard, deps{labRun: &failingHelmStub{err: errors.New("refused"), onHelm: func() {}}, newID: func() (string, error) { return "demo1", nil }})
			require.ErrorContains(t, err, ": refused")
			var output []string
			for line := range strings.Lines(stdout.String()) {
				if fields := strings.Fields(line); len(fields) > 2 && fields[0] == "[FAIL]" {
					output = append(output, fields[2])
				}
			}
			assert.Equal(t, tc.expectedOutput, output)
		})
	}
}

func TestRunVerify_OutsideRelayFails(t *testing.T) {
	kc := filepath.Join(t.TempDir(), "area21.yaml")
	require.NoError(t, os.WriteFile(kc, []byte("current-context: k3d-area21\n"), 0o600))
	var output []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPut {
			return
		}
		labels := strings.Split(r.URL.Path, "/")
		row := map[string]string{}
		for i, l := range labels {
			if name, ok := strings.CutSuffix(l, "@base64"); ok {
				row[name] = decodeLabel(t, labels[i+1])
			}
		}
		body, _ := io.ReadAll(r.Body)
		_, images, _ := strings.Cut(string(body), `images="`)
		images, _, _ = strings.Cut(images, `"`)
		output = append(output, row["target"]+" "+row["check"]+" "+row["variant"]+" "+images)
	}))
	defer srv.Close()

	var stderr bytes.Buffer
	err := run(context.Background(), []string{"verify", "--profile", "nostr", "--relay", "image:me/my-relay:1", "--check-ingress=false", "--kubeconfig", kc, "--pushgateway", srv.URL},
		io.Discard, &stderr, deps{labRun: &outsideRelayStub{}, newID: func() (string, error) { return "demo1", nil }})
	require.ErrorContains(t, err, "start my-relay: crashed")
	assert.Contains(t, stderr.String(), "a21: preparing my-relay from image:me/my-relay:1; a first build or pull can take minutes\n")
	assert.Equal(t, []string{
		"my-relay nip11-info my-relay my-relay=a21-part/my-relay:0123456789abcdef",
		"my-relay nip01-roundtrip my-relay my-relay=a21-part/my-relay:0123456789abcdef",
	}, output)

	err = run(context.Background(), []string{"verify", "--profile", "nostr", "--relay", "image:me/my-relay:1", "--target", "baseline", "--kubeconfig", kc}, io.Discard, io.Discard, deps{labRun: &outsideRelayStub{}})
	require.EqualError(t, err, "usage: --target baseline is only for the parts and versions area21 pins; this run is my-relay")
}

func TestRunVerify_LocalRelay(t *testing.T) {
	tt := []struct {
		name           string
		bridgeLives    bool
		stopsAfterUp   bool
		expectedError  string
		expectedStderr string
		expectedPushes int
	}{
		{
			name: "relay stops during the checks - should publish the failure and say it refused", bridgeLives: true, stopsAfterUp: true,
			expectedError: "contract verification failed", expectedStderr: "a21: local-relay did not accept every connection: dial tcp ", expectedPushes: 2,
		},
		{
			name:          "connection to the lab is lost during the checks - should not judge the relay",
			expectedError: "the lab itself failed: it lost its connection to local-relay during 2 checks", expectedStderr: "a21: not judged and not published: nostr-relay nip11-info failed while the lab had lost its connection to local-relay: ",
		},
	}
	for _, tc := range tt {
		t.Run(tc.name, func(t *testing.T) {
			relay := listen(t)
			clients, tunnels := &droppable{Listener: listen(t)}, &droppable{Listener: listen(t)}
			kc := fakeKubectl(t, clients, tunnels)

			var pushes atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
				if r.Method == http.MethodPut {
					pushes.Add(1)
				}
			}))
			defer srv.Close()

			go func() {
				conn, err := relay.Accept()
				if err != nil {
					return
				}
				_ = conn.Close()
				if tc.stopsAfterUp {
					_ = relay.Close()
				}
			}()
			runner := &localRelayStub{clients: clients, tunnels: tunnels}
			if !tc.bridgeLives {
				runner.afterInstall = func() {
					time.AfterFunc(300*time.Millisecond, func() { tunnels.drop(); clients.drop() })
				}
			}
			var stderr bytes.Buffer
			err := run(context.Background(), []string{"verify", "--profile", "nostr", "--relay", "local:" + relay.Addr().String(), "--check-ingress=false", "--kubeconfig", kc, "--pushgateway", srv.URL},
				io.Discard, &stderr, deps{labRun: runner, newID: func() (string, error) { return "demo1", nil }})
			require.ErrorContains(t, err, tc.expectedError)
			assert.Equal(t, tc.stopsAfterUp, strings.Contains(err.Error(), "contract verification failed"))
			assert.Contains(t, stderr.String(), tc.expectedStderr)
			assert.Contains(t, stderr.String(), "a21: the results above do not say what is open in this lab: ")
			assert.Equal(t, tc.expectedPushes, int(pushes.Load()))
		})
	}
}

func TestSplitUnjudged(t *testing.T) {
	at := func(second int) time.Time { return time.Date(2026, 12, 23, 12, 0, second, 0, time.UTC) }
	early := verify.Result{Check: "early", StartedAt: at(1), Duration: time.Second}
	during := verify.Result{Check: "during", StartedAt: at(9), Duration: 5 * time.Second}
	passed := verify.Result{Check: "passed", Passed: true, StartedAt: at(10), Duration: time.Second}
	late := verify.Result{Check: "late", StartedAt: at(30), Duration: time.Second}

	judged, unjudged := splitUnjudged([]verify.Result{early, during, passed, late}, []lab.Outage{{From: at(10), To: at(20)}})
	assert.Equal(t, []verify.Result{early, passed, late}, judged)
	assert.Equal(t, []verify.Result{during}, unjudged)
}

func TestRunUp_LocalRelay(t *testing.T) {
	relay := listen(t)
	clients, tunnels := listen(t), listen(t)
	kc := fakeKubectl(t, clients, tunnels)

	ctx, cancel := context.WithCancel(context.Background())
	runner := &localRelayStub{clients: clients, tunnels: tunnels}
	stderr := &watchedBuffer{until: "Ctrl-C takes the lab down", then: func() {
		time.AfterFunc(100*time.Millisecond, func() {
			assert.False(t, runner.deleted.Load())
			cancel()
		})
	}}
	start := time.Now()
	err := run(ctx, []string{"up", "--profile", "nostr", "--relay", "local:" + relay.Addr().String(), "--run-id", "demo1", "--kubeconfig", kc}, io.Discard, stderr, deps{labRun: runner})
	require.NoError(t, err)
	assert.True(t, runner.deleted.Load())
	assert.GreaterOrEqual(t, time.Since(start), 100*time.Millisecond)
	assert.Contains(t, stderr.String(), "a21: deleted a21-demo1\n")
}

func TestRunObsUp_Target(t *testing.T) {
	t.Parallel()
	stack := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/targets"):
			_, _ = w.Write([]byte(`{"data":{"activeTargets":[{"labels":{"job":"pushgateway"},"health":"up"},{"labels":{"job":"lab-state"},"health":"up"},{"labels":{"job":"lab-usage"},"health":"up"},{"labels":{"job":"lab-logs"},"health":"up"}]}}`))
		case strings.HasSuffix(r.URL.Path, "/uid/prometheus/api/v1/query"):
			_, _ = w.Write([]byte(`{"data":{"result":[{"value":[1,"36"]}]}}`))
		default:
			_, _ = w.Write([]byte(`{"dashboard":{"uid":"` + filepath.Base(r.URL.Path) + `"}}`))
		}
	}))
	defer stack.Close()
	empty := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"dashboard":{"uid":"` + filepath.Base(r.URL.Path) + `"},"data":{"result":[]}}`))
	}))
	defer empty.Close()

	m, err := loadManifest("", nil)
	require.NoError(t, err)
	pinned := "alloy=" + m.Components["alloy"].Image() + ",grafana=" + m.Components["grafana"].Image() + ",kube-state-metrics=" + m.Components["kube-state-metrics"].Image() + ",loki=" + m.Components["loki"].Image() + ",prometheus=" + m.Components["prometheus"].Image() + ",pushgateway=" + m.Components["pushgateway"].Image()

	tt := []struct {
		name           string
		args           []string
		expectedOutput string
		expectedError  error
	}{
		{name: "pinned versions - should publish under baseline", expectedOutput: "baseline"},
		{name: "another grafana - should publish under its override", args: []string{"--override", "grafana=9.9.9"}, expectedOutput: "override:grafana=9.9.9"},
		{name: "grafana serves no contract series - should fail", args: []string{"--grafana", empty.URL}, expectedOutput: "baseline", expectedError: errors.New("observability verification failed")},
	}
	for _, tc := range tt {
		t.Run(tc.name, func(t *testing.T) {
			var output string
			var resetToPlanned bool
			push := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method == http.MethodGet {
					_, _ = w.Write([]byte(`{"data":[{"labels":{"job":"area21_contracts","target":"baseline","milestone":"M2","seam":"observability","check":"grafana-dashboard"},
						"area21_contract_status":{"metrics":[{"value":"1"}]},"area21_contract_images":{"metrics":[{"labels":{"images":"` + pinned + `"}}]}}]}`))
					return
				}
				body, _ := io.ReadAll(r.Body)
				labels := strings.Split(r.URL.Path, "/")
				if i := slices.Index(labels, "check@base64"); i > 0 && decodeLabel(t, labels[i+1]) == "grafana-dashboard" && strings.Contains(string(body), "\narea21_contract_status -1\n") {
					resetToPlanned = true
				}
				if strings.Contains(string(body), "\narea21_contract_status 1\n") {
					output = decodeLabel(t, labels[slices.Index(labels, "target@base64")+1])
				}
			}))
			defer push.Close()

			args := append([]string{"obs", "up", "--kubeconfig", filepath.Join(t.TempDir(), "area21.yaml"),
				"--pushgateway", push.URL, "--prometheus", stack.URL, "--grafana", stack.URL}, tc.args...)
			err := run(context.Background(), args, io.Discard, io.Discard, deps{labRun: &labRunnerStub{}})
			if tc.expectedError != nil {
				require.EqualError(t, err, tc.expectedError.Error())
			} else {
				require.NoError(t, err)
			}
			assert.Equal(t, tc.expectedOutput, output)
			assert.False(t, resetToPlanned)
		})
	}
}

func TestRunObsVerify(t *testing.T) {
	t.Parallel()
	stack := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/targets"):
			_, _ = w.Write([]byte(`{"data":{"activeTargets":[{"labels":{"job":"pushgateway"},"health":"up"},{"labels":{"job":"lab-state"},"health":"up"},{"labels":{"job":"lab-usage"},"health":"up"},{"labels":{"job":"lab-logs"},"health":"up"}]}}`))
		case strings.HasSuffix(r.URL.Path, "/uid/prometheus/api/v1/query"):
			_, _ = w.Write([]byte(`{"data":{"result":[{"value":[1,"36"]}]}}`))
		default:
			_, _ = w.Write([]byte(`{"dashboard":{"uid":"` + filepath.Base(r.URL.Path) + `"}}`))
		}
	}))
	defer stack.Close()
	m, err := loadManifest("", nil)
	require.NoError(t, err)

	tt := []struct {
		name           string
		grafana        string
		grafanaURL     string
		expectedOutput []string
		expectedError  error
	}{
		{
			name: "pinned grafana serves - should publish under baseline", grafana: m.Components["grafana"].Image(), grafanaURL: stack.URL,
			expectedOutput: []string{"baseline 1 true", "baseline 1 true"},
		},
		{
			name: "another grafana serves - should publish under its override with its image", grafana: "grafana/grafana:9.9.9", grafanaURL: stack.URL,
			expectedOutput: []string{"override:grafana=9.9.9 1 true", "override:grafana=9.9.9 1 true"},
		},
		{
			name: "grafana does not answer - should publish the failure and exit with an error", grafana: m.Components["grafana"].Image(), grafanaURL: "http://127.0.0.1:1",
			expectedOutput: []string{"baseline 1 true", "baseline 0 true"}, expectedError: errors.New("observability verification failed"),
		},
	}
	for _, tc := range tt {
		t.Run(tc.name, func(t *testing.T) {
			var output []string
			push := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
				labels := strings.Split(r.URL.Path, "/")
				i := slices.Index(labels, "target@base64")
				if r.Method != http.MethodPut || i < 0 {
					return
				}
				body, _ := io.ReadAll(r.Body)
				_, status, _ := strings.Cut(string(body), "\narea21_contract_status ")
				output = append(output, decodeLabel(t, labels[i+1])+" "+strings.SplitN(status, "\n", 2)[0]+" "+strconv.FormatBool(strings.Contains(string(body), "grafana="+tc.grafana)))
			}))
			defer push.Close()

			var items []string
			for name, image := range map[string]string{"loki": m.Components["loki"].Image(), "alloy": m.Components["alloy"].Image(), "prometheus": m.Components["prometheus"].Image(), "pushgateway": m.Components["pushgateway"].Image(), "kube-state-metrics": m.Components["kube-state-metrics"].Image(), "grafana": tc.grafana} {
				items = append(items, `{"kind":"Deployment","metadata":{"labels":{"app.kubernetes.io/name":"`+name+`"}},"spec":{"template":{"spec":{"containers":[{"name":"`+name+`","image":"`+image+`"}]}}}}`)
			}
			kc := filepath.Join(t.TempDir(), "area21.yaml")
			runner := &labRunnerStub{outputs: map[string][]byte{"kubectl --kubeconfig " + kc + " get deployments,daemonsets,pods -n a21-observability -o json": []byte(`{"items":[` + strings.Join(items, ",") + `]}`)}}
			err := run(context.Background(), []string{"obs", "verify", "--kubeconfig", kc, "--pushgateway", push.URL, "--prometheus", stack.URL, "--grafana", tc.grafanaURL}, io.Discard, io.Discard, deps{labRun: runner})
			if tc.expectedError != nil {
				require.EqualError(t, err, tc.expectedError.Error())
			} else {
				require.NoError(t, err)
			}
			assert.Equal(t, tc.expectedOutput, output)
		})
	}
}

func TestRunObs_Interrupted(t *testing.T) {
	for name, args := range map[string][]string{
		"obs up is interrupted during its checks - should publish no result":     {"obs", "up"},
		"obs verify is interrupted during its checks - should publish no result": {"obs", "verify"},
	} {
		t.Run(name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			stack := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { cancel() }))
			defer stack.Close()
			var output []string
			push := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method == http.MethodGet {
					_, _ = w.Write([]byte(`{"data":[]}`))
					return
				}
				body, _ := io.ReadAll(r.Body)
				if !strings.Contains(string(body), "\narea21_contract_status -1\n") {
					output = append(output, string(body))
				}
			}))
			defer push.Close()

			args = append(args, "--kubeconfig", filepath.Join(t.TempDir(), "area21.yaml"), "--pushgateway", push.URL, "--prometheus", stack.URL, "--grafana", stack.URL)
			err := run(ctx, args, io.Discard, io.Discard, deps{labRun: &labRunnerStub{}})
			require.EqualError(t, err, "run interrupted; observability checks not published: context canceled")
			assert.Empty(t, output)
		})
	}
}

func TestPublishVerifyResults_FailedReset(t *testing.T) {
	var output []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		output = append(output, r.Method)
	}))
	defer srv.Close()

	cfg := verify.PushConfig{BaseURL: srv.URL, HTTPClient: srv.Client()}
	err := publishVerifyResults(context.Background(), io.Discard, io.Discard, cfg, true, "baseline", []verify.Result{{Seam: "ingress", Check: "x", Passed: true}})
	require.EqualError(t, err, "reset outdated contracts: list pushgateway metrics status 500: ")
	assert.Equal(t, []string{http.MethodPut}, output)
}

func TestRunObsUp_FailedUpgrade(t *testing.T) {
	var output []string
	push := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			_, _ = w.Write([]byte(`{"data":[{"labels":{"job":"area21_contracts","target":"baseline","milestone":"M2","seam":"observability","check":"grafana-dashboard"},
				"area21_contract_status":{"metrics":[{"value":"1"}]},
				"area21_contract_images":{"metrics":[{"labels":{"images":"grafana=grafana/grafana:1.0"},"value":"1"}]}}]}`))
			return
		}
		labels := strings.Split(r.URL.Path, "/")
		if i := slices.Index(labels, "check@base64"); i > 0 && decodeLabel(t, labels[i+1]) == "grafana-dashboard" {
			body, _ := io.ReadAll(r.Body)
			_, status, _ := strings.Cut(string(body), "\narea21_contract_status ")
			output = append(output, strings.SplitN(status, "\n", 2)[0])
		}
	}))
	defer push.Close()

	runner := &failingHelmStub{err: errors.New("timed out"), onHelm: func() {}}
	err := run(context.Background(), []string{"obs", "up", "--kubeconfig", filepath.Join(t.TempDir(), "area21.yaml"), "--pushgateway", push.URL}, io.Discard, io.Discard, deps{labRun: runner})
	require.EqualError(t, err, "helm install observability: timed out")
	assert.Equal(t, []string{"-1"}, output)
}

func decodeLabel(t *testing.T, raw string) string {
	t.Helper()
	v, err := base64.RawURLEncoding.DecodeString(raw)
	require.NoError(t, err)
	return string(v)
}

type failingHelmStub struct {
	lab.Runner
	onHelm func()
	err    error
}

func (r *failingHelmStub) Run(_ context.Context, name string, args ...string) ([]byte, error) {
	if out, ok := networkReply(name, args); ok {
		return out, nil
	}
	if name == "helm" {
		r.onHelm()
		return nil, r.err
	}
	return nil, nil
}

func (r *failingHelmStub) RunInput(context.Context, []byte, string, ...string) ([]byte, error) {
	return nil, nil
}

const oneNode = `[{"name":"n0","role":"server","runtimeLabels":{"k3d.cluster":"area21"}}]`

type outsideRelayStub struct{ lab.Runner }

func (outsideRelayStub) Run(_ context.Context, name string, args ...string) ([]byte, error) {
	if out, ok := networkReply(name, args); ok {
		return out, nil
	}
	call := name + " " + strings.Join(args, " ")
	switch {
	case name == "helm":
		return nil, errors.New("crashed")
	case strings.HasPrefix(call, "docker image inspect"):
		return []byte(`[{"Id":"sha256:0123456789abcdef0123","Config":{"ExposedPorts":{"7000/tcp":{}}}}]`), nil
	case strings.HasPrefix(call, "k3d node list"):
		return []byte(oneNode), nil
	case strings.HasPrefix(call, "docker exec n0"):
		return []byte("docker.io/a21-part/my-relay:0123456789abcdef\n"), nil
	}
	return nil, nil
}

func (outsideRelayStub) RunInput(context.Context, []byte, string, ...string) ([]byte, error) {
	return nil, nil
}

type localRelayStub struct {
	outsideRelayStub
	clients, tunnels net.Listener
	owner            atomic.Value
	afterInstall     func()
	deleted          atomic.Bool
}

func (r *localRelayStub) install(call string) {
	_, after, _ := strings.Cut(call, `"A21_BRIDGE_OWNER":"`)
	owner, _, _ := strings.Cut(after, `"`)
	r.owner.Store(owner)
	go func() { _ = bridge.Serve(r.clients, r.tunnels, owner) }()
}

func (r *localRelayStub) relay() []byte {
	owner, _ := r.owner.Load().(string)
	return []byte(`{"items":[{"metadata":{"name":"local-relay","namespace":"a21-demo1"},"spec":{"template":{"metadata":{"labels":{"app.kubernetes.io/managed-by":"area21","area21.dev/relay-variant":"local-relay"}},"spec":{"containers":[{"image":"area21/bridge:1","env":[{"name":"A21_BRIDGE_OWNER","value":"` + owner + `"}]}]}}}}]}`)
}

func (r *localRelayStub) Run(ctx context.Context, name string, args ...string) ([]byte, error) {
	if out, ok := networkReply(name, args); ok {
		return out, nil
	}
	call := name + " " + strings.Join(args, " ")
	switch {
	case name == "helm":
		r.install(call)
		if r.afterInstall != nil {
			r.afterInstall()
		}
		return nil, nil
	case strings.Contains(call, "get deployments"):
		return r.relay(), nil
	case name == "env":
		return []byte("sha256:0123456789abcdef0123"), nil
	case strings.HasPrefix(call, "docker exec n0"):
		return []byte("docker.io/area21/bridge:0123456789abcdef"), nil
	case name == "kubectl" && strings.Contains(call, " get namespace "):
		return []byte(`{"metadata":{"name":"a21-demo1","labels":{"app.kubernetes.io/managed-by":"area21","area21.dev/ephemeral":"true"}}}`), nil
	case name == "kubectl" && strings.Contains(call, " delete namespace "):
		r.deleted.Store(true)
	}
	return r.outsideRelayStub.Run(ctx, name, args...)
}

type droppable struct {
	net.Listener
	mu    sync.Mutex
	conns []net.Conn
}

func (d *droppable) Accept() (net.Conn, error) {
	conn, err := d.Listener.Accept()
	if err == nil {
		d.mu.Lock()
		d.conns = append(d.conns, conn)
		d.mu.Unlock()
	}
	return conn, err
}

func (d *droppable) drop() {
	_ = d.Close()
	d.mu.Lock()
	defer d.mu.Unlock()
	for _, conn := range d.conns {
		_ = conn.Close()
	}
}

type watchedBuffer struct {
	bytes.Buffer
	until string
	then  func()
}

func (b *watchedBuffer) Write(p []byte) (int, error) {
	n, err := b.Buffer.Write(p)
	if strings.Contains(string(p), b.until) {
		b.then()
	}
	return n, err
}

func listen(t *testing.T) net.Listener {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	t.Cleanup(func() { _ = l.Close() })
	return l
}

// WHY: a port-forward names its service as svc/<name> https://kubernetes.io/docs/reference/kubectl/generated/kubectl_port-forward/
func fakeKubectl(t *testing.T, clients, tunnels net.Listener) string {
	dir := t.TempDir()
	port := func(l net.Listener) int { return l.Addr().(*net.TCPAddr).Port }
	script := fmt.Sprintf("#!/bin/sh\ncase \"$*\" in *svc/local-relay*) ;; *) echo no such service >&2; exit 1 ;; esac\nfor last; do :; done\nport=%d\n[ \"$last\" = 0:%d ] && port=%d\necho \"Forwarding from 127.0.0.1:$port -> 1\"\nexec sleep 60\n", port(clients), bridge.TunnelPort, port(tunnels))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "kubectl"), []byte(script), 0o700))
	t.Setenv("PATH", dir+":"+os.Getenv("PATH"))
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	kc := filepath.Join(dir, "area21.yaml")
	require.NoError(t, os.WriteFile(kc, []byte("current-context: k3d-area21\n"), 0o600))
	return kc
}

func TestRunAddRemove(t *testing.T) {
	kc := filepath.Join(t.TempDir(), "area21.yaml")
	stepsFile := filepath.Join(t.TempDir(), "steps.yaml")
	require.NoError(t, os.WriteFile(stepsFile, []byte("steps: [{do: delay, from: relay}]"), 0o600))
	appSteps := filepath.Join(t.TempDir(), "app.yaml")
	require.NoError(t, os.WriteFile(appSteps, []byte("steps: [{pay: 21}]"), 0o600))
	deployment := func(name, variant string) string {
		return `{"metadata":{"name":"` + name + `","namespace":"a21-demo"},"spec":{"template":{"metadata":{"labels":{"app.kubernetes.io/managed-by":"area21","area21.dev/relay-variant":"` + variant + `"}}}}}`
	}
	usagePart := "usage: add takes <lab> <part>; parts: " + strings.Join(lab.PartNames(), ", ") + ", hostile-relay, waiting-shop, app, or your own as in up --relay"

	tt := []struct {
		name           string
		args           []string
		running        []string
		expectedOutput string
		expectedStderr string
		expectedError  string
		expectedUsage  bool
	}{
		{
			name: "relay by run id - should print how to reach it", args: []string{"add", "--kubeconfig", kc, "demo", "khatru"},
			expectedOutput: "namespace=a21-demo run_id=demo added=khatru\nrelay=ws://khatru.example.com:7777\nrelay_ingress=ws://khatru.demo.localhost:21080\n" +
				"port_forward_relay=kubectl --kubeconfig " + kc + " -n a21-demo port-forward svc/khatru :7777\n",
		},
		{name: "no part named - should explain the form", args: []string{"add", "demo"}, expectedError: usagePart},
		{name: "three parts named - should explain the form", args: []string{"add", "demo", "khatru", "strfry"}, expectedError: usagePart},
		{name: "unknown flag after the part - should refuse", args: []string{"add", "demo", "khatru", "--nope"}, expectedError: "flag provided but not defined: -nope", expectedUsage: true},
		{
			name: "flags around the part - should read them all", args: []string{"add", "--kubeconfig", kc, "demo", "khatru", "--name", "mine"}, running: []string{deployment("khatru", "khatru")},
			expectedOutput: "namespace=a21-demo run_id=demo added=mine\nrelay=ws://mine.example.com:7777\nrelay_ingress=ws://mine.demo.localhost:21080\n" +
				"port_forward_relay=kubectl --kubeconfig " + kc + " -n a21-demo port-forward svc/mine :7777\n",
		},
		{
			name: "wallet on two relays, one unknown - should pass the list on", args: []string{"add", "--kubeconfig", kc, "demo", "alby-hub", "--relay", "strfry,nope"}, running: []string{deployment("lnd", ""), deployment("strfry", "strfry")},
			expectedError: `a21-demo has no relay called "nope" (it has: strfry)`,
		},
		{
			name: "wallet on an unknown node - should pass the name on", args: []string{"add", "--kubeconfig", kc, "demo", "alby-hub", "--node", "nope"}, running: []string{deployment("lnd", ""), deployment("strfry", "strfry")},
			expectedError: `invalid parts: a21-demo has no wallet-node called "nope" (it has: lnd)`,
		},
		{
			name: "app on an unknown wallet - should pass the name on", args: []string{"add", "--kubeconfig", kc, "demo", "app", "--steps", appSteps, "--wallet", "nope"}, running: []string{deployment("cln-alice", ""), deployment("lnd", ""), deployment("alby-hub", "")},
			expectedError: `invalid parts: a21-demo has no wallet called "nope" (it has: alby-hub)`, expectedStderr: "a21: preparing app; a first build can take a minute\n",
		},
		{
			name: "hostile relay in front of an unknown one - should pass the name on", args: []string{"add", "--kubeconfig", kc, "demo", "hostile-relay", "--in-front-of", "nope"}, running: []string{deployment("strfry", "strfry")},
			expectedError: `a21-demo has no relay called "nope" (it has: strfry)`, expectedStderr: "a21: preparing hostile-relay; a first build can take a minute\n",
		},
		{
			name: "hostile relay with a wrong steps file - should read the file", args: []string{"add", "--kubeconfig", kc, "demo", "hostile-relay", "--steps", stepsFile}, running: []string{deployment("strfry", "strfry")},
			expectedError: "invalid steps: step 1: delay needs wait, such as 5s", expectedStderr: "a21: preparing hostile-relay; a first build can take a minute\n",
		},
		{
			name: "waiting shop for a shop on cln - should pass the time on and say what it needs", args: []string{"add", "--kubeconfig", kc, "demo", "waiting-shop", "--hold", "20s"}, running: []string{deployment("cln-alice", "")},
			expectedError: "invalid parts: waiting-shop works with lnd only, and the shop's node in a21-demo is cln; use shop-node=lnd", expectedStderr: "a21: preparing waiting-shop; a first build can take a minute\n",
		},
		{name: "steps file that is not there - should say so", args: []string{"add", "--kubeconfig", kc, "demo", "hostile-relay", "--steps", kc + ".none"}, expectedError: "read steps: open " + kc + ".none: no such file or directory"},
		{name: "stop a hostile relay - should not speak of data", args: []string{"stop", "--kubeconfig", kc, "demo", "front"}, running: []string{deployment("front", "hostile-relay")}, expectedOutput: "stopped front in a21-demo\n"},
		{name: "unknown override - should refuse", args: []string{"add", "--override", "nope=1", "demo", "khatru"}, expectedError: "unknown component: nope"},
		{name: "relay nobody uses - should only confirm", args: []string{"rm", "--kubeconfig", kc, "a21-demo", "strfry"}, running: []string{deployment("strfry", "strfry")}, expectedOutput: "removed strfry from a21-demo\n"},
		{
			name: "relay a wallet uses - should say how to take over its address", args: []string{"rm", "--kubeconfig", kc, "demo", "strfry"}, running: []string{deployment("strfry", "strfry"), strings.Replace(deployment("alby-hub", ""), `}}}}}`, `}},"spec":{"containers":[{"env":[{"name":"RELAY","value":"ws://strfry.example.com:7777"}]}]}}}}`, 1)},
			expectedOutput: "removed strfry from a21-demo\n", expectedStderr: "a21: alby-hub is set to use ws://strfry.example.com:7777; a relay you add with --name strfry takes over that address and starts empty\n",
		},
		{
			name: "chain under nodes - should say it cannot be replaced", args: []string{"rm", "--kubeconfig", kc, "demo", "bitcoind"}, running: []string{deployment("bitcoind", ""), deployment("cln-bob", ""), deployment("lnd", "")},
			expectedOutput: "removed bitcoind from a21-demo\n", expectedStderr: "a21: cln and lnd depended on it and cannot use a new bitcoind, so remove them before you add one\n",
		},
		{
			name: "stop a relay without a volume - should say it forgets", args: []string{"stop", "--kubeconfig", kc, "demo", "khatru"}, running: []string{deployment("khatru", "khatru")},
			expectedOutput: "stopped khatru in a21-demo\n", expectedStderr: "a21: khatru keeps its data in memory only, so it comes back without it\n",
		},
		{
			name: "stop the chain under nodes - should name them", args: []string{"stop", "--kubeconfig", kc, "demo", "bitcoind"}, running: []string{strings.Replace(deployment("bitcoind", ""), `}}}}}`, `}},"spec":{"volumes":[{"name":"data","persistentVolumeClaim":{}}]}}}}`, 1), deployment("lnd", "")},
			expectedOutput: "stopped bitcoind in a21-demo\n", expectedStderr: "a21: still running without bitcoind: lnd\n",
		},
		{name: "start - should confirm", args: []string{"start", "demo", "khatru", "--kubeconfig", kc}, running: []string{deployment("khatru", "khatru")}, expectedOutput: "started khatru in a21-demo\n"},
		{name: "start without a part - should explain the form", args: []string{"start", "demo"}, expectedError: "usage: start takes <lab> <part>"},
		{name: "nothing named - should explain the form", args: []string{"rm", "demo"}, expectedError: "usage: rm takes <lab> <part>"},
	}
	for _, tc := range tt {
		t.Run(tc.name, func(t *testing.T) {
			runner := &labRunnerStub{outputs: map[string][]byte{
				"kubectl --kubeconfig " + kc + " get namespace a21-demo -o json --ignore-not-found=true": []byte(`{"metadata":{"labels":{"app.kubernetes.io/managed-by":"area21","area21.dev/ephemeral":"true"}}}`),
				"kubectl --kubeconfig " + kc + " -n a21-demo get deployments -o json":                    []byte(`{"items":[` + strings.Join(tc.running, ",") + `]}`),
			}}
			var stdout, stderr bytes.Buffer
			err := run(context.Background(), tc.args, &stdout, &stderr, deps{labRun: runner})
			if tc.expectedError != "" {
				require.ErrorContains(t, err, tc.expectedError)
			} else {
				require.NoError(t, err)
			}
			assert.Equal(t, tc.expectedOutput, stdout.String())
			if !tc.expectedUsage {
				assert.Equal(t, tc.expectedStderr, stderr.String())
			}
		})
	}
}

func TestRunDown_WhileAnotherCommandHoldsTheLab(t *testing.T) {
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	args := []string{"down", "--kubeconfig", filepath.Join(t.TempDir(), "area21.yaml"), "a21-demo"}
	entered, release, waiting := make(chan struct{}), make(chan struct{}), make(chan struct{})
	first := make(chan error, 1)
	go func() {
		first <- run(context.Background(), args, io.Discard, io.Discard, deps{labRun: &blockedRunner{entered: entered, release: release}})
	}()
	<-entered
	stderr := &watchedBuffer{until: "a21: waiting for another a21 command that is changing a21-demo\n", then: func() { close(waiting) }}
	second := make(chan error, 1)
	go func() {
		second <- run(context.Background(), args, io.Discard, stderr, deps{labRun: &labRunnerStub{}})
	}()
	select {
	case <-waiting:
	case <-time.After(5 * time.Second):
		t.Error("waited in silence")
	}
	close(release)
	require.NoError(t, <-first)
	require.NoError(t, <-second)
}

type blockedRunner struct {
	labRunnerStub
	entered, release chan struct{}
	once             sync.Once
}

func (r *blockedRunner) Run(ctx context.Context, name string, args ...string) ([]byte, error) {
	r.once.Do(func() { close(r.entered) })
	<-r.release
	return r.labRunnerStub.Run(ctx, name, args...)
}

func TestRunAdd_LocalRelay(t *testing.T) {
	tt := []struct {
		name               string
		goneBefore         bool
		expectedUninstalls int32
		expectedStderr     string
	}{
		{name: "Ctrl-C - should remove the relay and keep the lab", expectedUninstalls: 2, expectedStderr: "a21: removed local-relay from a21-demo1\n"},
		{name: "somebody removed it before Ctrl-C - should say that nothing changed", goneBefore: true, expectedUninstalls: 1, expectedStderr: "a21: local-relay was removed from a21-demo1 before; nothing changed\n"},
	}
	for _, tc := range tt {
		t.Run(tc.name, func(t *testing.T) {
			relay := listen(t)
			clients, tunnels := listen(t), listen(t)
			kc := fakeKubectl(t, clients, tunnels)

			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			runner := &addedRelayStub{localRelayStub: localRelayStub{clients: clients, tunnels: tunnels}}
			held := "Ctrl-C removes it from the lab\n"
			stderr := &watchedBuffer{until: held, then: func() {
				time.AfterFunc(100*time.Millisecond, func() {
					assert.Equal(t, int32(1), runner.uninstalls.Load())
					runner.installed.Store(!tc.goneBefore)
					cancel()
				})
			}}
			err := run(ctx, []string{"add", "--kubeconfig", kc, "demo1", "local:" + relay.Addr().String()}, io.Discard, stderr, deps{labRun: runner})
			require.NoError(t, err)
			assert.Equal(t, tc.expectedUninstalls, runner.uninstalls.Load())
			assert.False(t, runner.deleted.Load())
			_, after, _ := strings.Cut(stderr.String(), held)
			assert.Equal(t, tc.expectedStderr, after)
		})
	}
}

type addedRelayStub struct {
	localRelayStub
	installed  atomic.Bool
	uninstalls atomic.Int32
}

func (r *addedRelayStub) Run(ctx context.Context, name string, args ...string) ([]byte, error) {
	if out, ok := networkReply(name, args); ok {
		return out, nil
	}
	switch call := strings.Join(args, " "); {
	case name == "helm" && args[0] == "uninstall":
		r.uninstalls.Add(1)
		return nil, nil
	case name == "helm" && args[0] == "upgrade":
		r.installed.Store(true)
	case name == "helm", strings.Contains(call, "get deployments --ignore-not-found"):
		return nil, nil
	case strings.Contains(call, "get deployments") && r.installed.Load():
		return r.relay(), nil
	case strings.Contains(call, "get deployments"):
		return []byte(`{"items":[]}`), nil
	}
	return r.localRelayStub.Run(ctx, name, args...)
}

func TestPrintParts_Lightning(t *testing.T) {
	parts, err := lab.NewParts("bitcoind", "cln", "lnd")
	require.NoError(t, err)
	var stdout bytes.Buffer
	printParts(&stdout, lab.Env{Parts: parts, Namespace: "a21-demo", Kubeconfig: "kc", Credentials: lab.Credentials{
		BitcoindRPCUser: "__cookie__", BitcoindRPCPass: "secret", CLNAlicePubKey: "02a", CLNAliceRune: "ra", CLNBobPubKey: "02b", CLNBobRune: "rb", LNDPubKey: "02l",
	}})
	assert.Equal(t, strings.Join([]string{
		"bitcoind_rpc_user=__cookie__ bitcoind_rpc_pass=secret",
		"bitcoind_rpc_login=kubectl --kubeconfig kc -n a21-demo exec deploy/bitcoind -- cat /home/bitcoin/.bitcoin/regtest/.cookie",
		"port_forward_bitcoind=kubectl --kubeconfig kc -n a21-demo port-forward deployment/bitcoind :18443 :28332 :28333",
		"cln_alice_pubkey=02a cln_alice_rune=ra",
		"cln_bob_pubkey=02b cln_bob_rune=rb",
		"port_forward_cln=kubectl --kubeconfig kc -n a21-demo port-forward deployment/cln-alice :7171",
		"lnd_pubkey=02l",
		`lnd_macaroon_hex=kubectl --kubeconfig kc -n a21-demo exec deploy/lnd -c lnd -- cat /root/.lnd/data/chain/bitcoin/regtest/admin.macaroon | od -An -v -tx1 | tr -d ' \n'`,
		"lnd_tls_cert=kubectl --kubeconfig kc -n a21-demo exec deploy/lnd -c lnd -- cat /root/.lnd/tls.cert",
		"port_forward_lnd=kubectl --kubeconfig kc -n a21-demo port-forward svc/lnd :10009 :8080",
		"",
	}, "\n"), stdout.String())
}

func TestPrintParts_PlacesTraded(t *testing.T) {
	parts, err := lab.NewParts("bitcoind", "shop-node=lnd", "wallet-node=cln")
	require.NoError(t, err)
	var stdout bytes.Buffer
	printParts(&stdout, lab.Env{Parts: parts, Namespace: "a21-demo", Kubeconfig: "kc"})
	assert.NotContains(t, stdout.String(), "cln_")
	assert.NotContains(t, stdout.String(), "lnd_")
}

func networkReply(name string, args []string) ([]byte, bool) {
	call := strings.Join(args, " ")
	switch {
	case name == "helm" && strings.HasPrefix(call, "upgrade --install lab-dns "):
		return nil, true
	case name == "kubectl" && strings.Contains(call, "get deployments,services -l app.kubernetes.io/name=lab-dns "):
		return []byte(`{"items":[{"kind":"Deployment","status":{"readyReplicas":1}},{"kind":"Service","spec":{"clusterIP":"10.43.0.53"}}]}`), true
	case name == "kubectl" && strings.Contains(call, "get pods ") && strings.Contains(call, "name=lab-dns "):
		return []byte(`{"items":[{"metadata":{"name":"lab-dns-1"}}]}`), true
	}
	return nil, false
}
