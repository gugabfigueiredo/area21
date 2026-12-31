package lab

import (
	"context"
	"encoding/base64"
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

// secretValue is empty when the secret or its key is not there.
func (m *Manager) secretValue(ctx context.Context, kc, ns, name, key string) (string, error) {
	out, err := m.runner.Run(ctx, "kubectl", m.kubectlArgs(kc, "-n", ns, "get", "secret", name, "--ignore-not-found=true", "-o", "jsonpath={.data."+key+"}")...)
	if err != nil {
		return "", err
	}
	value, err := base64.StdEncoding.DecodeString(string(out))
	return string(value), err
}

func (m *Manager) addToSecret(ctx context.Context, kc, ns, name, key, value string) error {
	patch, err := json.Marshal(map[string]any{"data": map[string][]byte{key: []byte(value)}})
	if err != nil {
		return err
	}
	_, err = m.runner.RunInput(ctx, patch, "kubectl", m.kubectlArgs(kc, "-n", ns, "patch", "secret", name, "--type=merge", "--patch-file=/dev/stdin")...)
	return err
}
