package area21

import (
	"bytes"
	"context"
	_ "embed"
	"fmt"
	"strings"
	"testing"
	"text/template"
	"time"

	"github.com/gugabfigueiredo/area21/lab"
	"github.com/gugabfigueiredo/area21/versions"
)

//go:embed versions.yaml
var defaultVersionsYAML []byte

//go:embed clusters/k3d.yaml.tmpl
var defaultK3dConfigTmpl string

// Options configures an area21 environment started from Go code or tests.
type Options struct {
	Kubeconfig    string
	Context       string
	RunID         string
	Overrides     map[string]string
	Persistent    bool
	KeepOnFailure bool
}

type startDeps struct {
	runner lab.Runner
	now    func() time.Time
	newID  func() (string, error)
}

// DefaultManifest parses the embedded pinned versions.yaml manifest.
func DefaultManifest() (versions.Manifest, error) {
	return versions.Parse(defaultVersionsYAML)
}

// RenderK3dConfig renders the embedded k3d config template using the k3sImage from versions.yaml.
func RenderK3dConfig(clusterName string) ([]byte, error) {
	name := strings.TrimSpace(clusterName)
	if name == "" {
		name = "area21"
	}
	if err := lab.ValidateClusterName(name); err != nil {
		return nil, fmt.Errorf("area21: %w", err)
	}
	m, err := DefaultManifest()
	if err != nil {
		return nil, fmt.Errorf("area21: load default manifest: %w", err)
	}
	if strings.TrimSpace(m.Cluster.K3sImage) == "" {
		return nil, fmt.Errorf("area21: versions.yaml missing cluster.k3sImage")
	}

	tmpl, err := template.New("k3d").Parse(defaultK3dConfigTmpl)
	if err != nil {
		return nil, fmt.Errorf("area21: parse k3d template: %w", err)
	}
	var buf bytes.Buffer
	err = tmpl.Execute(&buf, struct {
		Name  string
		Image string
	}{
		Name:  name,
		Image: m.Cluster.K3sImage,
	})
	if err != nil {
		return nil, fmt.Errorf("area21: render k3d template: %w", err)
	}
	return buf.Bytes(), nil
}

// Start provisions an ephemeral area21 namespace for a Go test and registers cleanup.
func Start(t testing.TB, opts Options) lab.Env {
	t.Helper()

	env, cleanup, err := StartWithContext(t.Context(), opts)
	if err != nil {
		t.Fatalf("area21 start: %v", err)
	}
	if !opts.Persistent {
		t.Cleanup(func() {
			if opts.KeepOnFailure && t.Failed() {
				t.Logf("area21: keeping namespace %s for post-mortem inspection", env.Namespace)
				return
			}
			cleanCtx, cancel := context.WithTimeout(context.WithoutCancel(t.Context()), 2*time.Minute)
			defer cancel()
			if err := cleanup(cleanCtx); err != nil {
				t.Errorf("area21 cleanup %s: %v", env.Namespace, err)
			}
		})
	}
	return env
}

// StartWithContext provisions an area21 namespace and returns a teardown function.
func StartWithContext(ctx context.Context, opts Options) (lab.Env, func(context.Context) error, error) {
	return startWithDeps(ctx, opts, startDeps{})
}

func startWithDeps(ctx context.Context, opts Options, d startDeps) (lab.Env, func(context.Context) error, error) {
	manifest, err := DefaultManifest()
	if err != nil {
		return lab.Env{}, nil, fmt.Errorf("area21: load default manifest: %w", err)
	}
	if len(opts.Overrides) > 0 {
		manifest, err = manifest.WithOverrides(opts.Overrides)
		if err != nil {
			return lab.Env{}, nil, fmt.Errorf("area21: apply overrides: %w", err)
		}
	}

	kc := opts.Kubeconfig
	if kc == "" {
		kc, err = lab.DefaultKubeconfig()
		if err != nil {
			return lab.Env{}, nil, fmt.Errorf("area21: resolve kubeconfig: %w", err)
		}
	}

	mgr := lab.NewManager(d.runner, lab.Options{
		Kubeconfig: kc,
		Context:    opts.Context,
		Now:        d.now,
		NewID:      d.newID,
	})
	env, err := mgr.Up(ctx, lab.UpOptions{
		RunID:      opts.RunID,
		Persistent: opts.Persistent,
		Manifest:   manifest,
	})
	if err != nil {
		return lab.Env{}, nil, fmt.Errorf("area21: %w", err)
	}

	teardown := func(tdCtx context.Context) error {
		return mgr.Down(tdCtx, env.Namespace, lab.DownOptions{Force: opts.Persistent})
	}
	return env, teardown, nil
}
