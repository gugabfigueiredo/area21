package doctor

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestChecker_Run(t *testing.T) {
	home, _ := os.UserHomeDir()
	defaultKC := filepath.Join(home, ".kube", "config")
	presentStat := func(string) (os.FileInfo, error) { return nil, nil }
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
	if err, ok := r.errs[key]; ok {
		return nil, err
	}
	return r.outputs[key], nil
}
