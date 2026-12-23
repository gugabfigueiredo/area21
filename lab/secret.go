package lab

import (
	"context"
	"encoding/json"
	"fmt"
)

func (m *Manager) createSecret(ctx context.Context, kc, ns, name string, data map[string][]byte) error {
	secret, err := json.Marshal(map[string]any{
		"apiVersion": "v1",
		"kind":       "Secret",
		"metadata":   map[string]any{"name": name, "namespace": ns, "labels": map[string]string{ManagedByLabel: ManagedByValue}},
		"data":       data,
	})
	if err != nil {
		return fmt.Errorf("%w: encode secret %s: %w", ErrLabFault, name, err)
	}
	if _, err := m.runner.RunInput(ctx, secret, "kubectl", m.kubectlArgs(kc, "create", "-f", "-")...); err != nil {
		return fmt.Errorf("%w: create secret %s: %w", ErrLabFault, name, err)
	}
	return nil
}
