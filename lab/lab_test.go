package lab

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gugabfigueiredo/area21/versions"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestValidateKubeconfig(t *testing.T) {
	home, err := os.UserHomeDir()
	require.NoError(t, err)
	defaultKC := filepath.Join(home, ".kube", "config")
	defaultKubeDir := filepath.Join(home, ".kube")

	tmp := t.TempDir()
	symlinkToDefault := filepath.Join(tmp, "sneaky.yaml")
	require.NoError(t, os.Symlink(defaultKC, symlinkToDefault))
	symlinkToKubeDir := filepath.Join(tmp, "kubedir")
	require.NoError(t, os.Symlink(defaultKubeDir, symlinkToKubeDir))

	tt := []struct {
		name           string
		input          string
		expectedOutput string
		expectedError  error
	}{
		{
			name:           "isolated path - should return cleaned absolute path",
			input:          "/tmp/area21/kubeconfig.yaml",
			expectedOutput: "/tmp/area21/kubeconfig.yaml",
		},
		{
			name:          "empty path - should reject missing kubeconfig",
			input:         "",
			expectedError: errors.New("isolated kubeconfig path is required"),
		},
		{
			name:          "directory path - should reject directory",
			input:         tmp,
			expectedError: errors.New("kubeconfig path must be a file, not a directory: " + tmp),
		},
		{
			name:          "colon-separated kubeconfig list - should reject multi-file list",
			input:         "/tmp/a.yaml:/tmp/b.yaml",
			expectedError: errors.New(`kubeconfig must be a single file path, not a list: "/tmp/a.yaml:/tmp/b.yaml"`),
		},
		{
			name:          "tilde default kubeconfig - should expand home and refuse",
			input:         "~/.kube/config",
			expectedError: errors.New("refusing to use default ~/.kube/config: set A21_KUBECONFIG or pass --kubeconfig to an isolated file"),
		},
		{
			name:          "symlink pointing to default kubeconfig - should resolve symlink and refuse",
			input:         symlinkToDefault,
			expectedError: errors.New("refusing to use default ~/.kube/config: set A21_KUBECONFIG or pass --kubeconfig to an isolated file"),
		},
		{
			name:          "symlinked ancestor pointing to ~/.kube - should resolve ancestor symlink and refuse",
			input:         filepath.Join(symlinkToKubeDir, "config"),
			expectedError: errors.New("refusing to use default ~/.kube/config: set A21_KUBECONFIG or pass --kubeconfig to an isolated file"),
		},
	}

	for _, tc := range tt {
		t.Run(tc.name, func(t *testing.T) {
			output, err := ValidateKubeconfig(tc.input)
			if tc.expectedError != nil {
				require.EqualError(t, err, tc.expectedError.Error())
			} else {
				require.NoError(t, err)
			}
			assert.Equal(t, tc.expectedOutput, output)
		})
	}
}

func TestKubeconfigOwnedByCluster(t *testing.T) {
	tmp := t.TempDir()
	writeFile := func(name, body string) string {
		p := filepath.Join(tmp, name)
		require.NoError(t, os.WriteFile(p, []byte(body), 0o600))
		return p
	}

	owned := writeFile("owned.yaml", `apiVersion: v1
current-context: k3d-area21
clusters:
- name: k3d-area21
contexts:
- name: k3d-area21
  context:
    cluster: k3d-area21
`)
	prefixCollision := writeFile("staging.yaml", `apiVersion: v1
current-context: k3d-area21-staging
clusters:
- name: k3d-area21-staging
contexts:
- name: k3d-area21-staging
  context:
    cluster: k3d-area21-staging
`)
	multiContext := writeFile("multi.yaml", `apiVersion: v1
current-context: k3d-area21
clusters:
- name: k3d-area21
- name: gke-prod
contexts:
- name: k3d-area21
  context:
    cluster: k3d-area21
`)

	tt := []struct {
		name           string
		path           string
		clusterName    string
		expectedOutput bool
		expectedError  error
	}{
		{
			name:           "single-cluster kubeconfig matching k3d-area21 - should return true",
			path:           owned,
			clusterName:    "area21",
			expectedOutput: true,
		},
		{
			name:           "prefix collision k3d-area21-staging - should return false",
			path:           prefixCollision,
			clusterName:    "area21",
			expectedOutput: false,
		},
		{
			name:           "multi-cluster kubeconfig including gke-prod - should return false",
			path:           multiContext,
			clusterName:    "area21",
			expectedOutput: false,
		},
		{
			name:          "flag-like cluster name --all - should return validation error",
			path:          owned,
			clusterName:   "--all",
			expectedError: errors.New(`invalid cluster name: "--all" must match RFC-1123 (alphanumeric and hyphens, max 32 chars)`),
		},
	}

	for _, tc := range tt {
		t.Run(tc.name, func(t *testing.T) {
			output, err := KubeconfigOwnedByCluster(tc.path, tc.clusterName)
			if tc.expectedError != nil {
				require.EqualError(t, err, tc.expectedError.Error())
			} else {
				require.NoError(t, err)
			}
			assert.Equal(t, tc.expectedOutput, output)
		})
	}
}

func TestScrubbedEnv(t *testing.T) {
	t.Setenv("KUBECONFIG", "/tmp/work-gke.yaml")
	t.Setenv("HELM_KUBECONTEXT", "gke-prod")
	t.Setenv("HELM_NAMESPACE", "prod")

	env := ScrubbedEnv("KUBECONFIG=/tmp/noop.yaml")
	for _, kv := range env {
		assert.NotEqual(t, "KUBECONFIG=/tmp/work-gke.yaml", kv)
		assert.False(t, strings.HasPrefix(kv, "HELM_KUBE"))
		assert.False(t, strings.HasPrefix(kv, "HELM_NAMESPACE="))
	}
	assert.Contains(t, env, "KUBECONFIG=/tmp/noop.yaml")
}

func TestManager_Up(t *testing.T) {
	fixedNow := time.Date(2026, 12, 21, 17, 0, 0, 0, time.UTC)
	manifest := versions.Manifest{SchemaVersion: 1}
	kc := "/tmp/area21-kc.yaml"

	tt := []struct {
		name              string
		opts              Options
		upOpts            UpOptions
		runner            *runnerStub
		expectedOutput    Env
		expectedRunCalled []string
		expectedRunID     string
		expectedError     error
	}{
		{
			name: "all-digit hex run id - should encode namespace manifest as JSON with string label",
			opts: Options{
				Kubeconfig: kc,
				Context:    "k3d-area21",
				Now:        func() time.Time { return fixedNow },
				NewID:      func() (string, error) { return "12345678", nil },
			},
			upOpts: UpOptions{Manifest: manifest},
			runner: &runnerStub{},
			expectedOutput: Env{
				RunID:      "12345678",
				Namespace:  "a21-12345678",
				Profile:    ProfileNone,
				Relay:      RelayStrfry,
				Kubeconfig: kc,
				Context:    "k3d-area21",
				Manifest:   manifest,
				CreatedAt:  fixedNow,
				Persistent: false,
			},
			expectedRunCalled: []string{
				"kubectl --kubeconfig /tmp/area21-kc.yaml --context k3d-area21 create -f -",
			},
			expectedRunID: "12345678",
		},
		{
			name:          "missing kubeconfig - should fail without calling kubectl",
			opts:          Options{Now: func() time.Time { return fixedNow }},
			upOpts:        UpOptions{RunID: "deadbeef", Manifest: manifest},
			runner:        &runnerStub{},
			expectedError: errors.New("isolated kubeconfig path is required"),
		},
		{
			name: "require-auth with strfry relay - should reject invalid relay option",
			opts: Options{
				Kubeconfig: kc,
				Now:        func() time.Time { return fixedNow },
			},
			upOpts: UpOptions{
				RunID:       "deadbeef",
				Profile:     ProfileNostr,
				Relay:       RelayStrfry,
				RequireAuth: true,
				Manifest:    manifest,
			},
			runner:        &runnerStub{},
			expectedError: errors.New(`invalid relay option: --require-auth is only supported with --relay khatru, got "strfry"`),
		},
		{
			name:          "require-auth with the zap service - should reject before calling kubectl",
			opts:          Options{Kubeconfig: kc},
			upOpts:        UpOptions{RunID: "deadbeef", Profile: ProfileZaps, Relay: RelayKhatru, RequireAuth: true, Manifest: manifest},
			runner:        &runnerStub{},
			expectedError: errors.New("invalid relay option: --require-auth does not work with profile zaps: its services cannot log in to a relay"),
		},
		{
			name:          "require auth with the nwc profile - should reject before calling kubectl",
			opts:          Options{Kubeconfig: kc},
			upOpts:        UpOptions{RunID: "deadbeef", Profile: ProfileNWC, Relay: RelayKhatru, RequireAuth: true, Manifest: manifest},
			runner:        &runnerStub{},
			expectedError: errors.New("invalid relay option: --require-auth does not work with profile nwc: its services cannot log in to a relay"),
		},
		{
			name:          "wallet nobody can deploy - should reject before calling kubectl",
			opts:          Options{Kubeconfig: kc},
			upOpts:        UpOptions{RunID: "deadbeef", Profile: ProfileNWC, Wallet: "lnbits", Manifest: manifest},
			runner:        &runnerStub{},
			expectedError: errors.New(`unknown wallet variant: "lnbits" (valid: alby-hub)`),
		},
		{
			name: "invalid run id - should reject before calling kubectl",
			opts: Options{
				Kubeconfig: kc,
				Now:        func() time.Time { return fixedNow },
			},
			upOpts: UpOptions{
				RunID:    "Bad_ID!",
				Manifest: manifest,
			},
			runner:        &runnerStub{},
			expectedError: errors.New(`invalid run id: "Bad_ID!" must match DNS label rules`),
		},
		{
			name:          "run id of the observability namespace - should reject before calling kubectl",
			opts:          Options{Kubeconfig: kc},
			upOpts:        UpOptions{RunID: "observability", Manifest: manifest},
			runner:        &runnerStub{},
			expectedError: errors.New(`invalid run id: "observability" is reserved for the observability stack`),
		},
	}

	for _, tc := range tt {
		t.Run(tc.name, func(t *testing.T) {
			mgr := NewManager(tc.runner, tc.opts)
			output, err := mgr.Up(context.Background(), tc.upOpts)
			if tc.expectedError != nil {
				require.EqualError(t, err, tc.expectedError.Error())
			} else {
				require.NoError(t, err)
			}
			assert.Equal(t, tc.expectedOutput, output)
			assert.Equal(t, tc.expectedRunCalled, tc.runner.RunCalledWith)
			if tc.expectedRunID != "" {
				var parsed k8sNamespace
				require.NoError(t, json.Unmarshal(tc.runner.LastStdin, &parsed))
				assert.Equal(t, tc.expectedRunID, parsed.Metadata.Labels[RunIDLabel])
				assert.Equal(t, ManagedByValue, parsed.Metadata.Labels[ManagedByLabel])
			}
		})
	}
}

func TestManager_Down(t *testing.T) {
	kc := "/tmp/area21-kc.yaml"
	getKey := "kubectl --kubeconfig /tmp/area21-kc.yaml get namespace a21-deadbeef -o json --ignore-not-found=true"

	tt := []struct {
		name              string
		namespace         string
		downOpts          DownOptions
		runner            *runnerStub
		expectedRunCalled []string
		expectedError     error
	}{
		{
			name:      "managed ephemeral namespace - should verify label and delete with wait",
			namespace: "a21-deadbeef",
			runner: &runnerStub{
				outputs: map[string][]byte{
					getKey: []byte(`{"metadata":{"name":"a21-deadbeef","labels":{"app.kubernetes.io/managed-by":"area21","area21.dev/ephemeral":"true"}}}`),
				},
			},
			expectedRunCalled: []string{
				getKey,
				"kubectl --kubeconfig /tmp/area21-kc.yaml delete namespace a21-deadbeef --ignore-not-found=true --wait=true",
			},
		},
		{
			name:      "a21-prefixed namespace lacking area21 label - should refuse deletion",
			namespace: "a21-deadbeef",
			runner: &runnerStub{
				outputs: map[string][]byte{
					getKey: []byte(`{"metadata":{"name":"a21-deadbeef","labels":{"app.kubernetes.io/managed-by":"someone-else"}}}`),
				},
			},
			expectedRunCalled: []string{getKey},
			expectedError:     errors.New("namespace is not managed by area21: a21-deadbeef lacks label app.kubernetes.io/managed-by=area21"),
		},
		{
			name:      "persistent namespace without force - should refuse deletion",
			namespace: "a21-deadbeef",
			runner: &runnerStub{
				outputs: map[string][]byte{
					getKey: []byte(`{"metadata":{"name":"a21-deadbeef","labels":{"app.kubernetes.io/managed-by":"area21","area21.dev/ephemeral":"false"}}}`),
				},
			},
			expectedRunCalled: []string{getKey},
			expectedError:     errors.New("namespace is marked persistent; pass --force to delete: a21-deadbeef"),
		},
		{
			name:      "persistent namespace with force - should delete namespace",
			namespace: "a21-deadbeef",
			downOpts:  DownOptions{Force: true},
			runner: &runnerStub{
				outputs: map[string][]byte{
					getKey: []byte(`{"metadata":{"name":"a21-deadbeef","labels":{"app.kubernetes.io/managed-by":"area21","area21.dev/ephemeral":"false"}}}`),
				},
			},
			expectedRunCalled: []string{
				getKey,
				"kubectl --kubeconfig /tmp/area21-kc.yaml delete namespace a21-deadbeef --ignore-not-found=true --wait=true",
			},
		},
		{
			name:          "non-area21 namespace - should refuse before calling kubectl",
			namespace:     "kube-system",
			runner:        &runnerStub{},
			expectedError: errors.New(`namespace is not managed by area21: "kube-system" must match a21-<run-id>`),
		},
		{
			name:          "malformed suffix after a21- - should refuse before calling kubectl",
			namespace:     "a21-Bad_ID!",
			runner:        &runnerStub{},
			expectedError: errors.New(`namespace is not managed by area21: "a21-Bad_ID!" must match a21-<run-id>`),
		},
	}

	for _, tc := range tt {
		t.Run(tc.name, func(t *testing.T) {
			mgr := NewManager(tc.runner, Options{Kubeconfig: kc})
			err := mgr.Down(context.Background(), tc.namespace, tc.downOpts)
			if tc.expectedError != nil {
				require.EqualError(t, err, tc.expectedError.Error())
			} else {
				require.NoError(t, err)
			}
			assert.Equal(t, tc.expectedRunCalled, tc.runner.RunCalledWith)
		})
	}
}

func TestManager_List(t *testing.T) {
	kc := "/tmp/area21-kc.yaml"

	tt := []struct {
		name           string
		runner         *runnerStub
		expectedOutput []NamespaceInfo
		expectedError  error
	}{
		{
			name: "multiple area21 namespaces - should decode and return sorted list",
			runner: &runnerStub{
				outputs: map[string][]byte{
					"kubectl --kubeconfig /tmp/area21-kc.yaml get namespaces -l app.kubernetes.io/managed-by=area21 -o json": []byte(`{
						"items": [
							{"metadata":{"name":"a21-old","labels":{"area21.dev/run-id":"old","area21.dev/ephemeral":"true"}},"status":{"phase":"Active"}},
							{"metadata":{"name":"a21-zzz","labels":{"area21.dev/run-id":"zzz","area21.dev/ephemeral":"false"}},"status":{"phase":"Active"}},
							{"metadata":{"name":"a21-aaa","labels":{"area21.dev/run-id":"aaa","area21.dev/ephemeral":"true"}},"status":{"phase":"Active"}}
						]
					}`),
					"kubectl --kubeconfig /tmp/area21-kc.yaml get deployments --all-namespaces -o json": []byte(deploymentList(
						dnsJSON("a21-aaa", 0), dnsJSON("a21-zzz", 1), deploymentJSON("a21-old", "strfry", "strfry", "x:1"), deploymentJSON("a21-zzz", "khatru", "khatru", "x:1"), deploymentJSON("a21-aaa", "strfry", "strfry", "x:1"), stoppedJSON(deploymentJSON("a21-aaa", "backup", "khatru", "x:1")), deploymentJSON("a21-aaa", "cln-alice", "", "x:1"), stoppedJSON(deploymentJSON("a21-aaa", "cln-bob", "", "x:1")), deploymentJSON("a21-aaa", "bitcoind", "", "x:1"),
					)),
				},
			},
			expectedOutput: []NamespaceInfo{
				{Name: "a21-aaa", RunID: "aaa", Phase: "Active", Ephemeral: true, Parts: []string{"bitcoind", "cln:stopped", "backup(khatru):stopped", "strfry"}, NameServer: "down"},
				{Name: "a21-old", RunID: "old", Phase: "Active", Ephemeral: true, Parts: []string{"strfry"}, NameServer: "missing"},
				{Name: "a21-zzz", RunID: "zzz", Phase: "Active", Ephemeral: false, Parts: []string{"khatru"}},
			},
		},
		{
			name: "kubectl list fails - should return wrapped error",
			runner: &runnerStub{
				errs: map[string]error{
					"kubectl --kubeconfig /tmp/area21-kc.yaml get namespaces -l app.kubernetes.io/managed-by=area21 -o json": errors.New("cluster down"),
				},
			},
			expectedError: errors.New("list namespaces: cluster down"),
		},
	}

	for _, tc := range tt {
		t.Run(tc.name, func(t *testing.T) {
			mgr := NewManager(tc.runner, Options{Kubeconfig: kc})
			output, err := mgr.List(context.Background())
			if tc.expectedError != nil {
				require.EqualError(t, err, tc.expectedError.Error())
			} else {
				require.NoError(t, err)
			}
			assert.Equal(t, tc.expectedOutput, output)
		})
	}
}

type runnerStub struct {
	Runner

	RunCalledWith []string
	LastStdin     []byte
	outputs       map[string][]byte
	errs          map[string]error
}

func (r *runnerStub) Run(ctx context.Context, name string, args ...string) ([]byte, error) {
	return r.RunInput(ctx, nil, name, args...)
}

func (r *runnerStub) RunInput(ctx context.Context, stdin []byte, name string, args ...string) ([]byte, error) {
	if out, ok := networkReply(name, args); ok {
		return out, nil
	}
	key := name + " " + strings.Join(args, " ")
	r.RunCalledWith = append(r.RunCalledWith, key)
	if len(stdin) > 0 {
		r.LastStdin = stdin
	}
	if err, ok := r.errs[key]; ok {
		return nil, err
	}
	return r.outputs[key], nil
}
