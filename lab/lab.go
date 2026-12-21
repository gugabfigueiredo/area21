package lab

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/gugabfigueiredo/area21/versions"
)

const (
	NamespacePrefix = "a21-"
	ManagedByLabel  = "app.kubernetes.io/managed-by"
	ManagedByValue  = "area21"
	RunIDLabel      = "area21.dev/run-id"
	EphemeralLabel  = "area21.dev/ephemeral"
)

var (
	ErrInvalidRunID        = errors.New("invalid run id")
	ErrUnmanagedTarget     = errors.New("namespace is not managed by area21")
	ErrPersistentNamespace = errors.New("namespace is marked persistent; pass --force to delete")
	runIDPattern           = regexp.MustCompile(`^[a-z0-9]([-a-z0-9]{0,38}[a-z0-9])?$`)
)

// Runner executes kubectl and helm commands against the target cluster.
type Runner interface {
	Run(ctx context.Context, name string, args ...string) ([]byte, error)
	RunInput(ctx context.Context, stdin []byte, name string, args ...string) ([]byte, error)
}

// Options configures the Manager's cluster target and deterministic hooks.
type Options struct {
	Kubeconfig string
	Context    string
	Now        func() time.Time
	NewID      func() (string, error)
}

// UpOptions configures a single ephemeral or persistent lab run.
type UpOptions struct {
	RunID      string
	Persistent bool
	Manifest   versions.Manifest
}

// DownOptions configures teardown guards for a namespace deletion.
type DownOptions struct {
	Force bool
}

// Env represents a running area21 namespace and its resolved version manifest.
type Env struct {
	RunID      string
	Namespace  string
	Kubeconfig string
	Context    string
	Manifest   versions.Manifest
	CreatedAt  time.Time
	Persistent bool
}

// NamespaceInfo summarizes an active area21-managed Kubernetes namespace.
type NamespaceInfo struct {
	Name      string
	RunID     string
	Phase     string
	Ephemeral bool
}

// Manager creates, inspects, and deletes area21 Kubernetes namespaces.
type Manager struct {
	runner Runner
	opts   Options
}

// NewManager constructs a Manager with default exec runner, UTC clock, and random ID generator.
func NewManager(runner Runner, opts Options) *Manager {
	if runner == nil {
		runner = ExecRunner{}
	}
	if opts.Now == nil {
		opts.Now = func() time.Time { return time.Now().UTC() }
	}
	if opts.NewID == nil {
		opts.NewID = randomRunID
	}
	return &Manager{runner: runner, opts: opts}
}

// Up atomically creates and labels an isolated area21 Kubernetes namespace.
func (m *Manager) Up(ctx context.Context, opts UpOptions) (Env, error) {
	kc, err := ValidateKubeconfig(m.opts.Kubeconfig)
	if err != nil {
		return Env{}, err
	}
	runID := strings.TrimSpace(opts.RunID)
	if runID == "" {
		id, err := m.opts.NewID()
		if err != nil {
			return Env{}, fmt.Errorf("generate run id: %w", err)
		}
		runID = id
	}
	if !runIDPattern.MatchString(runID) {
		return Env{}, fmt.Errorf("%w: %q must match DNS label rules", ErrInvalidRunID, runID)
	}

	ns := NamespacePrefix + runID
	manifest, err := namespaceManifest(ns, runID, !opts.Persistent)
	if err != nil {
		return Env{}, fmt.Errorf("encode namespace %s: %w", ns, err)
	}
	if _, err := m.runner.RunInput(ctx, manifest, "kubectl", m.kubectlArgs(kc, "create", "-f", "-")...); err != nil {
		return Env{}, fmt.Errorf("create namespace %s: %w", ns, err)
	}

	return Env{
		RunID:      runID,
		Namespace:  ns,
		Kubeconfig: kc,
		Context:    m.opts.Context,
		Manifest:   opts.Manifest,
		CreatedAt:  m.opts.Now(),
		Persistent: opts.Persistent,
	}, nil
}

// Down verifies area21 ownership and persistence guards before deleting a namespace.
func (m *Manager) Down(ctx context.Context, namespace string, opts DownOptions) error {
	kc, err := ValidateKubeconfig(m.opts.Kubeconfig)
	if err != nil {
		return err
	}
	ns := strings.TrimSpace(namespace)
	if !strings.HasPrefix(ns, NamespacePrefix) || !runIDPattern.MatchString(strings.TrimPrefix(ns, NamespacePrefix)) {
		return fmt.Errorf("%w: %q must match %s<run-id>", ErrUnmanagedTarget, ns, NamespacePrefix)
	}

	exists, err := m.verifyDeletable(ctx, kc, ns, opts.Force)
	if err != nil {
		return err
	}
	if !exists {
		return nil
	}

	args := m.kubectlArgs(kc, "delete", "namespace", ns, "--ignore-not-found=true", "--wait=true")
	if _, err := m.runner.Run(ctx, "kubectl", args...); err != nil {
		return fmt.Errorf("delete namespace %s: %w", ns, err)
	}
	return nil
}

// List returns all active Kubernetes namespaces managed by area21.
func (m *Manager) List(ctx context.Context) ([]NamespaceInfo, error) {
	kc, err := ValidateKubeconfig(m.opts.Kubeconfig)
	if err != nil {
		return nil, err
	}
	args := m.kubectlArgs(kc, "get", "namespaces", "-l", ManagedByLabel+"="+ManagedByValue, "-o", "json")
	out, err := m.runner.Run(ctx, "kubectl", args...)
	if err != nil {
		return nil, fmt.Errorf("list namespaces: %w", err)
	}

	var list k8sNamespaceList
	if err := json.Unmarshal(out, &list); err != nil {
		return nil, fmt.Errorf("decode namespace list: %w", err)
	}

	infos := make([]NamespaceInfo, 0, len(list.Items))
	for _, item := range list.Items {
		ephemeral, _ := strconv.ParseBool(item.Metadata.Labels[EphemeralLabel])
		infos = append(infos, NamespaceInfo{
			Name:      item.Metadata.Name,
			RunID:     item.Metadata.Labels[RunIDLabel],
			Phase:     item.Status.Phase,
			Ephemeral: ephemeral,
		})
	}
	slices.SortFunc(infos, func(a, b NamespaceInfo) int {
		return strings.Compare(a.Name, b.Name)
	})
	return infos, nil
}

func (m *Manager) verifyDeletable(ctx context.Context, kc, ns string, force bool) (bool, error) {
	out, err := m.runner.Run(ctx, "kubectl", m.kubectlArgs(kc, "get", "namespace", ns, "-o", "json", "--ignore-not-found=true")...)
	if err != nil {
		return false, fmt.Errorf("inspect namespace %s: %w", ns, err)
	}
	if len(strings.TrimSpace(string(out))) == 0 {
		return false, nil
	}

	var item k8sNamespace
	if err := json.Unmarshal(out, &item); err != nil {
		return false, fmt.Errorf("decode namespace %s: %w", ns, err)
	}
	if item.Metadata.Labels[ManagedByLabel] != ManagedByValue {
		return false, fmt.Errorf("%w: %s lacks label %s=%s", ErrUnmanagedTarget, ns, ManagedByLabel, ManagedByValue)
	}
	if item.Metadata.Labels[EphemeralLabel] == "false" && !force {
		return false, fmt.Errorf("%w: %s", ErrPersistentNamespace, ns)
	}
	return true, nil
}

func (m *Manager) kubectlArgs(kubeconfig string, base ...string) []string {
	args := make([]string, 0, len(base)+4)
	args = append(args, "--kubeconfig", kubeconfig)
	if m.opts.Context != "" {
		args = append(args, "--context", m.opts.Context)
	}
	return append(args, base...)
}

func namespaceManifest(name, runID string, ephemeral bool) ([]byte, error) {
	// WHY: JSON avoids YAML unquoted-scalar coercion on all-digit or scientific-notation hex run IDs.
	doc := struct {
		APIVersion string `json:"apiVersion"`
		Kind       string `json:"kind"`
		Metadata   struct {
			Name   string            `json:"name"`
			Labels map[string]string `json:"labels"`
		} `json:"metadata"`
	}{
		APIVersion: "v1",
		Kind:       "Namespace",
	}
	doc.Metadata.Name = name
	doc.Metadata.Labels = map[string]string{
		ManagedByLabel: ManagedByValue,
		RunIDLabel:     runID,
		EphemeralLabel: strconv.FormatBool(ephemeral),
	}
	return json.Marshal(doc)
}

func randomRunID() (string, error) {
	var b [4]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(b[:]), nil
}

type k8sNamespaceList struct {
	Items []k8sNamespace `json:"items"`
}

type k8sNamespace struct {
	Metadata struct {
		Name   string            `json:"name"`
		Labels map[string]string `json:"labels"`
	} `json:"metadata"`
	Status struct {
		Phase string `json:"phase"`
	} `json:"status"`
}
