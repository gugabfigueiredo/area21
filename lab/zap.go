package lab

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"

	"github.com/gugabfigueiredo/area21/versions"
	"github.com/nbd-wtf/go-nostr"
)

const (
	// ZapUser is the only LNURL-pay user the zap service serves.
	ZapUser = "alice"
	// RelayClusterURL is the address of nostr-relay for services inside the namespace.
	RelayClusterURL = "ws://nostr-relay:7777"

	zapNode                = "zap"
	zapSecretName          = "zap-secrets"
	lndInvoiceMacaroonPath = "/root/.lnd/data/chain/bitcoin/regtest/invoice.macaroon"
)

func (m *Manager) createZapSecret(ctx context.Context, kc, ns string, creds *Credentials) error {
	macaroon, err := m.lndFile(ctx, kc, ns, lndInvoiceMacaroonPath)
	if err != nil {
		return err
	}
	key := nostr.GeneratePrivateKey()
	pub, err := nostr.GetPublicKey(key)
	if err != nil {
		return fmt.Errorf("%w: derive zap nostr key: %w", ErrLabFault, err)
	}
	secret, err := json.Marshal(map[string]any{
		"apiVersion": "v1",
		"kind":       "Secret",
		"metadata":   map[string]any{"name": zapSecretName, "namespace": ns, "labels": map[string]string{ManagedByLabel: ManagedByValue}},
		"stringData": map[string]string{
			"lnd.cert":         creds.LNDTLSCert,
			"lnd.macaroon.hex": hex.EncodeToString(macaroon),
			"nostr.key":        key,
		},
	})
	if err != nil {
		return fmt.Errorf("%w: encode zap secret: %w", ErrLabFault, err)
	}
	if _, err := m.runner.RunInput(ctx, secret, "kubectl", m.kubectlArgs(kc, "create", "-f", "-")...); err != nil {
		return fmt.Errorf("%w: create zap secret: %w", ErrLabFault, err)
	}
	creds.ZapNostrPubKey = pub
	return nil
}

func (m *Manager) installZap(ctx context.Context, kc, ns, chartRoot string, manifest versions.Manifest) error {
	comp, ok := manifest.Components[zapNode]
	if !ok {
		return errors.New("install zap: component missing from manifest")
	}
	args := m.helmArgs(kc, ns, zapNode, filepath.Join(chartRoot, "charts", "zap"),
		"--set-string", "image.repository="+comp.Repository,
		"--set-string", "image.tag="+comp.Tag,
		"--set-string", "image.digest="+comp.Digest,
		"--set-string", "user="+ZapUser,
		"--set-string", "secretName="+zapSecretName,
	)
	if err := m.installRelease(ctx, kc, ns, zapNode, args); err != nil {
		return fmt.Errorf("helm install zap (its image comes from `a21 zap build`): %w", err)
	}
	return nil
}
