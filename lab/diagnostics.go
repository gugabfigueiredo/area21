package lab

import (
	"context"
	"fmt"
	"strings"
)

// Diagnostics collects pod status, Kubernetes events, and recent pod logs from an area21 namespace.
func (m *Manager) Diagnostics(ctx context.Context, namespace string) (string, error) {
	ns, err := validateManagedNamespace(namespace)
	if err != nil {
		return "", err
	}
	kc, err := ValidateKubeconfig(m.opts.Kubeconfig)
	if err != nil {
		return "", err
	}
	if err := m.requireManagedNamespace(ctx, kc, ns); err != nil {
		return "", err
	}
	return m.collectDiagnostics(ctx, kc, ns), nil
}

func (m *Manager) collectDiagnostics(ctx context.Context, kc, ns string) string {
	var b strings.Builder
	writeSection := func(title string, args ...string) {
		out, err := m.runner.Run(ctx, "kubectl", m.kubectlArgs(kc, args...)...)
		fmt.Fprintf(&b, "=== %s (%s) ===\n", title, ns)
		if err != nil {
			fmt.Fprintf(&b, "error: %v\n", err)
			return
		}
		text := strings.TrimSpace(string(out))
		if text == "" {
			text = "(empty)"
		}
		b.WriteString(text)
		b.WriteByte('\n')
	}

	writeSection("pods", "-n", ns, "get", "pods", "-o", "wide")
	writeSection("events", "-n", ns, "get", "events", "--sort-by=.lastTimestamp")
	writeSection("logs", "-n", ns, "logs", "-l", ManagedByLabel+"="+ManagedByValue, "--all-containers=true", "--tail=40", "--prefix=true", "--ignore-errors=true")
	return b.String()
}
