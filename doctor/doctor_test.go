package doctor

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestChecker_Run(t *testing.T) {
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	home, _ := os.UserHomeDir()
	defaultKC := filepath.Join(home, ".kube", "config")
	presentStat := func(string) (os.FileInfo, error) { return nil, nil }
	localKC := filepath.Join(t.TempDir(), "kc.yaml")
	require.NoError(t, os.WriteFile(localKC, []byte("current-context: k3d-area21\n"), 0o600))
	tools := lookupStub{paths: map[string]string{"docker": "/bin/docker", "k3d": "/bin/k3d", "kubectl": "/bin/kubectl", "helm": "/bin/helm"}}
	healthy := func(pods string) map[string][]byte {
		return map[string][]byte{
			"docker info --format {{.ServerVersion}}":                                                          []byte("27.5.1"),
			"kubectl --kubeconfig " + localKC + " config current-context":                                      []byte("k3d-area21"),
			"kubectl --kubeconfig " + localKC + " get --raw=/readyz":                                           []byte("ok"),
			"kubectl --kubeconfig " + localKC + " get nodes,networkpolicies,pods -n a21-observability -o json": []byte(pods),
			"k3d node list -o json":     []byte(`[{"name":"n0","role":"server","runtimeLabels":{"k3d.cluster":"area21"}}]`),
			"docker exec n0 (try IPv6)": []byte("tried\n"),
		}
	}
	healthyThen := func(last Finding, dropped int) []Finding {
		checks := []Finding{
			{Severity: SeverityOK, Component: "docker", Message: "/bin/docker"},
			{Severity: SeverityOK, Component: "k3d", Message: "/bin/k3d"},
			{Severity: SeverityOK, Component: "kubectl", Message: "/bin/kubectl"},
			{Severity: SeverityOK, Component: "helm", Message: "/bin/helm"},
			{Severity: SeverityOK, Component: "docker-daemon", Message: "server 27.5.1"},
			{Severity: SeverityOK, Component: "kubeconfig", Message: localKC},
			{Severity: SeverityOK, Component: "kube-context", Message: "k3d-area21"},
			{Severity: SeverityOK, Component: "cluster", Message: "readyz ok"},
		}
		return append(checks[:len(checks)-dropped], last)
	}
	const monitoring = `{"items":[{"kind":"NetworkPolicy"},{"kind":"Node","metadata":{"name":"n0"}},{"kind":"Node","metadata":{"name":"n1"}},
		{"kind":"Pod","metadata":{"labels":{"app.kubernetes.io/name":"alloy"}},"spec":{"nodeName":"n0"},"status":{"phase":"Running","podIP":"10.0.0.1"}},
		{"kind":"Pod","metadata":{"labels":{"app.kubernetes.io/name":"alloy"}},"spec":{"nodeName":"n1"},"status":{"phase":"Running","podIP":"10.0.1.1"}}]}`
	ask := func(node, ip string) string {
		return "docker exec " + node + " wget -T 3 -q -O /dev/null http://" + ip + ":12345/-/ready"
	}
	refused := errors.New("Connection refused")
	rules := Finding{Severity: SeverityOK, Component: "network-rules", Message: "every node applies them"}
	closed := Finding{Severity: SeverityOK, Component: "pod-ipv6", Message: "no part gets past the rules over IPv6"}
	open := healthy(monitoring)
	open["docker exec n0 (try IPv6)"] = []byte("it has no rule against it\na pod reached the node\ntried\n")
	unknown := healthy(monitoring)
	unknown["k3d node list -o json"] = nil
	refusing := map[string]error{ask("n0", "10.0.1.1"): refused, ask("n1", "10.0.0.1"): refused}
	missingStat := func(string) (os.FileInfo, error) { return nil, os.ErrNotExist }

	tt := []struct {
		name           string
		opts           Options
		lookup         Lookup
		runner         Runner
		expectedOutput []Finding
	}{
		{
			name: "all binaries present and isolated cluster healthy - should report ok for every check",
			opts: Options{
				Kubeconfig: "/tmp/area21-kc.yaml",
				Stat:       presentStat,
			},
			lookup: lookupStub{
				paths: map[string]string{
					"docker":  "/usr/bin/docker",
					"k3d":     "/usr/local/bin/k3d",
					"kubectl": "/usr/bin/kubectl",
					"helm":    "/usr/local/bin/helm",
				},
			},
			runner: runnerStub{
				outputs: map[string][]byte{
					"docker info --format {{.ServerVersion}}":                         []byte("27.5.1\n"),
					"kubectl --kubeconfig /tmp/area21-kc.yaml config current-context": []byte("k3d-area21\n"),
					"kubectl --kubeconfig /tmp/area21-kc.yaml get --raw=/readyz":      []byte("ok"),
				},
			},
			expectedOutput: []Finding{
				{Severity: SeverityOK, Component: "docker", Message: "/usr/bin/docker"},
				{Severity: SeverityOK, Component: "k3d", Message: "/usr/local/bin/k3d"},
				{Severity: SeverityOK, Component: "kubectl", Message: "/usr/bin/kubectl"},
				{Severity: SeverityOK, Component: "helm", Message: "/usr/local/bin/helm"},
				{Severity: SeverityOK, Component: "docker-daemon", Message: "server 27.5.1"},
				{Severity: SeverityOK, Component: "kubeconfig", Message: "/tmp/area21-kc.yaml"},
				{Severity: SeverityOK, Component: "kube-context", Message: "k3d-area21"},
				{Severity: SeverityOK, Component: "cluster", Message: "readyz ok"},
				{Severity: SeverityWarn, Component: "network-rules", Message: "network rules not checked: this is not a local k3d cluster"},
				{Severity: SeverityWarn, Component: "pod-ipv6", Message: "IPv6 between pods not tried: this is not a local k3d cluster"},
			},
		},
		{
			name: "every node refuses the other - should report ok", opts: Options{Kubeconfig: localKC, Stat: presentStat}, lookup: tools,
			runner:         runnerStub{outputs: healthy(monitoring), errs: map[string]error{ask("n0", "10.0.1.1"): refused, ask("n1", "10.0.0.1"): refused}},
			expectedOutput: append(healthyThen(rules, 0), closed),
		},
		{
			name: "a node answers the other - should fail and name the repair", opts: Options{Kubeconfig: localKC, Stat: presentStat}, lookup: tools,
			runner: runnerStub{outputs: healthy(monitoring), errs: map[string]error{ask("n0", "10.0.1.1"): refused}},
			expectedOutput: append(healthyThen(Finding{
				Severity: SeverityError, Component: "network-rules", Message: "network rules do not hold, open against a rule: n1 -> n0",
				Hint: "run `docker restart n0 n1`; it interrupts every lab, keeps volumes, and empties parts that keep their data in memory",
			}, 0), closed),
		},
		{
			name: "rules cannot be judged - should fail with the reason", opts: Options{Kubeconfig: localKC, Stat: presentStat}, lookup: tools,
			runner:         runnerStub{outputs: healthy("{")},
			expectedOutput: append(healthyThen(Finding{Severity: SeverityError, Component: "network-rules", Message: "check network rules: decode pods: unexpected end of JSON input", Hint: "if the cluster has just started, run it again in half a minute; if that does not help, `docker restart` the node that `kubectl --kubeconfig " + localKC + " get nodes` shows as NotReady"}, 0), closed),
		},
		{
			name: "a pod gets out over IPv6 - should fail and name the repair", opts: Options{Kubeconfig: localKC, Stat: presentStat}, lookup: tools,
			runner: runnerStub{outputs: open, errs: refusing},
			expectedOutput: append(healthyThen(rules, 0), Finding{
				Severity: SeverityError, Component: "pod-ipv6", Message: "parts can get past the network rules over IPv6: n0: it has no rule against it, a pod reached the node",
				Hint: "run `a21 cluster init --name area21 --kubeconfig " + localKC + "`; it adds the rule and interrupts nothing",
			}),
		},
		{
			name: "IPv6 cannot be judged - should fail and not call it closed", opts: Options{Kubeconfig: localKC, Stat: presentStat}, lookup: tools,
			runner:         runnerStub{outputs: unknown, errs: refusing},
			expectedOutput: append(healthyThen(rules, 0), Finding{Severity: SeverityError, Component: "pod-ipv6", Message: "check IPv6 between pods: decode nodes of area21: unexpected end of JSON input", Hint: "check that docker and every node of the cluster run"}),
		},
		{
			name: "cluster unreachable - should not go on to the rules", opts: Options{Kubeconfig: localKC, Stat: presentStat}, lookup: tools,
			runner: runnerStub{outputs: healthy(monitoring), errs: map[string]error{"kubectl --kubeconfig " + localKC + " get --raw=/readyz": errors.New("down")}},
			expectedOutput: healthyThen(Finding{
				Severity: SeverityError, Component: "cluster", Message: "unreachable: down",
				Hint: "ensure the k3d cluster is running (`k3d cluster list`) or check A21_KUBECONFIG",
			}, 1),
		},
		{
			name: "remote cluster that is ready - should not ask its nodes", opts: Options{Kubeconfig: localKC, Remote: true, Stat: presentStat}, lookup: tools,
			runner: runnerStub{outputs: healthy(monitoring)},
			expectedOutput: []Finding{
				{Severity: SeverityOK, Component: "kubectl", Message: "/bin/kubectl"},
				{Severity: SeverityOK, Component: "helm", Message: "/bin/helm"},
				{Severity: SeverityOK, Component: "kubeconfig", Message: localKC},
				{Severity: SeverityOK, Component: "kube-context", Message: "k3d-area21"},
				{Severity: SeverityOK, Component: "cluster", Message: "readyz ok"},
			},
		},
		{
			name: "remote mode without docker or k3d and missing explicit context - should skip local tools and fail context check",
			opts: Options{
				Kubeconfig: "/tmp/homelab-kc.yaml",
				Context:    "nonexistent",
				Remote:     true,
				Stat:       presentStat,
			},
			lookup: lookupStub{
				paths: map[string]string{
					"kubectl": "/usr/bin/kubectl",
					"helm":    "/usr/local/bin/helm",
				},
			},
			runner: runnerStub{
				outputs: map[string][]byte{
					"kubectl --kubeconfig /tmp/homelab-kc.yaml config get-contexts -o name": []byte("homelab\n"),
				},
			},
			expectedOutput: []Finding{
				{Severity: SeverityOK, Component: "kubectl", Message: "/usr/bin/kubectl"},
				{Severity: SeverityOK, Component: "helm", Message: "/usr/local/bin/helm"},
				{Severity: SeverityOK, Component: "kubeconfig", Message: "/tmp/homelab-kc.yaml"},
				{Severity: SeverityError, Component: "kube-context", Message: `context "nonexistent" not found in /tmp/homelab-kc.yaml`},
			},
		},
		{
			name: "isolated kubeconfig missing - should skip kubectl cluster probes and suggest cluster init",
			opts: Options{
				Kubeconfig: "/tmp/missing-kc.yaml",
				Stat:       missingStat,
			},
			lookup: lookupStub{
				paths: map[string]string{
					"docker":  "/usr/bin/docker",
					"kubectl": "/usr/bin/kubectl",
				},
			},
			runner: runnerStub{
				outputs: map[string][]byte{
					"docker info --format {{.ServerVersion}}": []byte("27.5.1\n"),
				},
			},
			expectedOutput: []Finding{
				{Severity: SeverityOK, Component: "docker", Message: "/usr/bin/docker"},
				{Severity: SeverityError, Component: "k3d", Message: "not found on PATH", Hint: "run `mise install` in the area21 repo"},
				{Severity: SeverityOK, Component: "kubectl", Message: "/usr/bin/kubectl"},
				{Severity: SeverityError, Component: "helm", Message: "not found on PATH", Hint: "run `mise install` in the area21 repo"},
				{Severity: SeverityOK, Component: "docker-daemon", Message: "server 27.5.1"},
				{Severity: SeverityError, Component: "kubeconfig", Message: "/tmp/missing-kc.yaml not found", Hint: "run `a21 cluster init` to create the isolated k3d cluster without touching ~/.kube/config"},
			},
		},
		{
			name: "default ~/.kube/config passed - should refuse without probing cluster",
			opts: Options{
				Kubeconfig: defaultKC,
				Stat:       presentStat,
			},
			lookup: lookupStub{
				paths: map[string]string{
					"docker":  "/usr/bin/docker",
					"k3d":     "/usr/local/bin/k3d",
					"kubectl": "/usr/bin/kubectl",
					"helm":    "/usr/local/bin/helm",
				},
			},
			runner: runnerStub{
				outputs: map[string][]byte{
					"docker info --format {{.ServerVersion}}": []byte("27.5.1\n"),
				},
			},
			expectedOutput: []Finding{
				{Severity: SeverityOK, Component: "docker", Message: "/usr/bin/docker"},
				{Severity: SeverityOK, Component: "k3d", Message: "/usr/local/bin/k3d"},
				{Severity: SeverityOK, Component: "kubectl", Message: "/usr/bin/kubectl"},
				{Severity: SeverityOK, Component: "helm", Message: "/usr/local/bin/helm"},
				{Severity: SeverityOK, Component: "docker-daemon", Message: "server 27.5.1"},
				{Severity: SeverityError, Component: "kubeconfig", Message: "refusing to use default ~/.kube/config: set A21_KUBECONFIG or pass --kubeconfig to an isolated file", Hint: "area21 uses an isolated kubeconfig (default ~/.config/area21/kubeconfig.yaml); never ~/.kube/config"},
			},
		},
	}

	for _, tc := range tt {
		t.Run(tc.name, func(t *testing.T) {
			chk := NewChecker(tc.lookup, tc.runner, tc.opts)
			output := chk.Run(context.Background())
			assert.Equal(t, tc.expectedOutput, output)
		})
	}
}

type lookupStub struct {
	Lookup

	paths map[string]string
}

func (l lookupStub) LookPath(file string) (string, error) {
	if p, ok := l.paths[file]; ok {
		return p, nil
	}
	return "", errors.New("not found")
}

type runnerStub struct {
	Runner

	outputs map[string][]byte
	errs    map[string]error
}

func (r runnerStub) Run(ctx context.Context, name string, args ...string) ([]byte, error) {
	key := name + " " + strings.Join(args, " ")
	if node, isTry := strings.CutSuffix(strings.Split(key, " -c if ! ip6tables")[0], " sh"); isTry {
		key = node + " (try IPv6)"
	}
	if err, ok := r.errs[key]; ok {
		return nil, err
	}
	return r.outputs[key], nil
}
