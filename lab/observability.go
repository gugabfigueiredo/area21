package lab

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"path/filepath"
	"strings"

	"github.com/gugabfigueiredo/area21/versions"
)

const (
	ObservabilityNamespace = "a21-observability"
	ObservabilityRelease   = "observability"
)

// ObservabilityOptions configures deployment of the cluster-wide observability stack.
type ObservabilityOptions struct {
	Manifest versions.Manifest
	ChartsFS fs.FS
}

// ObservabilityInfo describes the cluster-wide Prometheus, Pushgateway, and Grafana stack.
type ObservabilityInfo struct {
	Namespace      string
	Installed      bool
	GrafanaURL     string
	PrometheusURL  string
	PushgatewayURL string
}

// ObservabilityUp installs or upgrades Prometheus, Pushgateway, and Grafana in a21-observability.
func (m *Manager) ObservabilityUp(ctx context.Context, opts ObservabilityOptions) (ObservabilityInfo, error) {
	kc, err := ValidateKubeconfig(m.opts.Kubeconfig)
	if err != nil {
		return ObservabilityInfo{}, err
	}
	if opts.ChartsFS == nil {
		return ObservabilityInfo{}, fmt.Errorf("install observability: charts filesystem is required")
	}

	promComp, ok := opts.Manifest.Components["prometheus"]
	if !ok {
		return ObservabilityInfo{}, fmt.Errorf("install observability: prometheus component missing from manifest")
	}
	pushComp, ok := opts.Manifest.Components["pushgateway"]
	if !ok {
		return ObservabilityInfo{}, fmt.Errorf("install observability: pushgateway component missing from manifest")
	}
	grafComp, ok := opts.Manifest.Components["grafana"]
	if !ok {
		return ObservabilityInfo{}, fmt.Errorf("install observability: grafana component missing from manifest")
	}

	if err := m.ensureObservabilityNamespace(ctx, kc); err != nil {
		return ObservabilityInfo{}, err
	}

	chartRoot, cleanupCharts, err := extractCharts(opts.ChartsFS)
	if err != nil {
		return ObservabilityInfo{}, err
	}
	defer cleanupCharts()

	args := m.helmArgs(kc, ObservabilityNamespace, ObservabilityRelease, filepath.Join(chartRoot, "charts", "observability"),
		"--set-string", "prometheus.image.repository="+promComp.Repository,
		"--set-string", "prometheus.image.tag="+promComp.Tag,
		"--set-string", "prometheus.image.digest="+promComp.Digest,
		"--set-string", "pushgateway.image.repository="+pushComp.Repository,
		"--set-string", "pushgateway.image.tag="+pushComp.Tag,
		"--set-string", "pushgateway.image.digest="+pushComp.Digest,
		"--set-string", "grafana.image.repository="+grafComp.Repository,
		"--set-string", "grafana.image.tag="+grafComp.Tag,
		"--set-string", "grafana.image.digest="+grafComp.Digest,
	)
	if _, err := m.runner.Run(ctx, "helm", args...); err != nil {
		return ObservabilityInfo{}, fmt.Errorf("helm install observability: %w", err)
	}
	return defaultObservabilityInfo(true), nil
}

// ObservabilityDown uninstalls the observability Helm release (including RBAC) and deletes its namespace.
func (m *Manager) ObservabilityDown(ctx context.Context, opts DownOptions) error {
	kc, err := ValidateKubeconfig(m.opts.Kubeconfig)
	if err != nil {
		return err
	}

	if _, err := m.verifyDeletable(ctx, kc, ObservabilityNamespace, opts.Force); err != nil {
		return err
	}

	// WHY: Helm owns cluster-scoped Prometheus RBAC; uninstalling the release first prevents orphan ClusterRoles.
	helmArgs := []string{
		"uninstall", ObservabilityRelease,
		"--kubeconfig", kc,
		"--namespace", ObservabilityNamespace,
		"--ignore-not-found",
	}
	if m.opts.Context != "" {
		helmArgs = append(helmArgs, "--kube-context", m.opts.Context)
	}
	if _, err := m.runner.Run(ctx, "helm", helmArgs...); err != nil {
		return fmt.Errorf("helm uninstall observability: %w", err)
	}
	return m.deleteNamespace(ctx, kc, ObservabilityNamespace, opts.Force)
}

// ObservabilityStatus checks whether the area21-managed observability namespace is installed.
func (m *Manager) ObservabilityStatus(ctx context.Context) (ObservabilityInfo, error) {
	kc, err := ValidateKubeconfig(m.opts.Kubeconfig)
	if err != nil {
		return ObservabilityInfo{}, err
	}
	err = m.requireManagedNamespace(ctx, kc, ObservabilityNamespace)
	if errors.Is(err, ErrNamespaceNotFound) {
		return defaultObservabilityInfo(false), nil
	}
	if err != nil {
		return ObservabilityInfo{}, err
	}
	return defaultObservabilityInfo(true), nil
}

// ObservabilityImages reads which images the observability deployments currently run.
func (m *Manager) ObservabilityImages(ctx context.Context) (versions.Manifest, error) {
	kc, err := ValidateKubeconfig(m.opts.Kubeconfig)
	if err != nil {
		return versions.Manifest{}, err
	}
	out, err := m.runner.Run(ctx, "kubectl", m.kubectlArgs(kc, "get", "deployments", "-n", ObservabilityNamespace, "-o", "json")...)
	if err != nil {
		return versions.Manifest{}, fmt.Errorf("read observability images: %w", err)
	}
	var list struct {
		Items []struct {
			Metadata struct {
				Name string `json:"name"`
			} `json:"metadata"`
			Spec struct {
				Template struct {
					Spec struct {
						Containers []struct {
							Name  string `json:"name"`
							Image string `json:"image"`
						} `json:"containers"`
					} `json:"spec"`
				} `json:"template"`
			} `json:"spec"`
		} `json:"items"`
	}
	if err := json.Unmarshal(out, &list); err != nil {
		return versions.Manifest{}, fmt.Errorf("decode observability images: %w", err)
	}
	deployed := make(map[string]versions.Component)
	for _, d := range list.Items {
		for _, c := range d.Spec.Template.Spec.Containers {
			if c.Name == d.Metadata.Name {
				deployed[c.Name] = parseImage(c.Image)
			}
		}
	}
	for _, name := range ObservabilityComponents() {
		if _, ok := deployed[name]; !ok {
			return versions.Manifest{}, fmt.Errorf("read observability images: %s is not deployed in %s", name, ObservabilityNamespace)
		}
	}
	return versions.Manifest{Components: deployed}, nil
}

// ObservabilityComponents lists the manifest components of the observability stack.
func ObservabilityComponents() []string {
	return []string{"prometheus", "pushgateway", "grafana"}
}

func parseImage(image string) versions.Component {
	name, digest, _ := strings.Cut(image, "@")
	repo, tag := name, ""
	if i := strings.LastIndex(name, ":"); i > strings.LastIndex(name, "/") {
		repo, tag = name[:i], name[i+1:]
	}
	return versions.Component{Repository: repo, Tag: tag, Digest: digest}
}

func (m *Manager) ensureObservabilityNamespace(ctx context.Context, kc string) error {
	out, err := m.runner.Run(ctx, "kubectl", m.kubectlArgs(kc, "get", "namespace", ObservabilityNamespace, "-o", "json", "--ignore-not-found=true")...)
	if err != nil {
		return fmt.Errorf("inspect namespace %s: %w", ObservabilityNamespace, err)
	}
	if len(strings.TrimSpace(string(out))) > 0 {
		var item k8sNamespace
		if err := json.Unmarshal(out, &item); err != nil {
			return fmt.Errorf("decode namespace %s: %w", ObservabilityNamespace, err)
		}
		if item.Metadata.Labels[ManagedByLabel] != ManagedByValue {
			return fmt.Errorf("%w: %s lacks label %s=%s", ErrUnmanagedTarget, ObservabilityNamespace, ManagedByLabel, ManagedByValue)
		}
		return nil
	}

	manifest, err := namespaceManifest(ObservabilityNamespace, "observability", false)
	if err != nil {
		return fmt.Errorf("encode namespace %s: %w", ObservabilityNamespace, err)
	}
	if _, err := m.runner.RunInput(ctx, manifest, "kubectl", m.kubectlArgs(kc, "create", "-f", "-")...); err != nil {
		return fmt.Errorf("create namespace %s: %w", ObservabilityNamespace, err)
	}
	return nil
}

func defaultObservabilityInfo(installed bool) ObservabilityInfo {
	return ObservabilityInfo{
		Namespace:      ObservabilityNamespace,
		Installed:      installed,
		GrafanaURL:     "http://grafana.localhost:21080",
		PrometheusURL:  "http://prometheus.localhost:21080",
		PushgatewayURL: "http://pushgateway.localhost:21080",
	}
}
