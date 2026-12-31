package lab

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"

	"fiatjaf.com/nostr"
	"github.com/gugabfigueiredo/area21/versions"
)

const (
	// ZapUser is the only LNURL-pay user the zap service serves.
	ZapUser = "alice"

	zapNode                = "zap"
	zapSecretName          = "zap-secrets"
	lndInvoiceMacaroonPath = "/root/.lnd/data/chain/bitcoin/regtest/invoice.macaroon"
)

// RelayURL is the address of the relay called name for the other parts of its lab.
func RelayURL(name string) string { return fmt.Sprintf("ws://%s.%s:%d", name, Domain, relayPort) }

func (m *Manager) createZapSecret(ctx context.Context, kc, ns, node string, creds *Credentials) error {
	macaroon, err := m.lndFile(ctx, kc, ns, node, lndInvoiceMacaroonPath)
	if err != nil {
		return err
	}
	key := nostr.Generate()
	if err := m.createSecret(ctx, kc, ns, zapSecretName, map[string][]byte{
		"lnd.cert":         []byte(creds.LNDTLSCert),
		"lnd.macaroon.hex": []byte(hex.EncodeToString(macaroon)),
		"nostr.key":        []byte(key.Hex()),
	}); err != nil {
		return err
	}
	creds.ZapNostrPubKey = key.Public().Hex()
	return nil
}

func (m *Manager) installZap(ctx context.Context, kc, ns, node string, charts labCharts, manifest versions.Manifest) error {
	comp, ok := manifest.Components[zapNode]
	if !ok {
		return errors.New("install zap: component missing from manifest")
	}
	args := m.partArgs(kc, ns, zapNode, charts, "zap",
		"--set-string", "image.repository="+comp.Repository,
		"--set-string", "image.tag="+comp.Tag,
		"--set-string", "image.digest="+comp.Digest,
		"--set-string", "user="+ZapUser,
		"--set-string", "node="+node,
		"--set-string", "secretName="+zapSecretName,
	)
	if err := m.installRelease(ctx, kc, ns, zapNode, args); err != nil {
		return fmt.Errorf("helm install zap (its image comes from `a21 zap build`): %w", err)
	}
	return nil
}
