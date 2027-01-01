package lab

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/gugabfigueiredo/area21/versions"
)

const (
	lndNode         = "lnd"
	lndTLSCertPath  = "/root/.lnd/tls.cert"
	lndMacaroonPath = "/root/.lnd/data/chain/bitcoin/regtest/admin.macaroon"
)

func (m *Manager) installLND(ctx context.Context, kc, ns, name string, role Role, charts labCharts, manifest versions.Manifest, peers []string) error {
	comp, ok := manifest.Components["lnd"]
	if !ok {
		return errors.New("install lnd: component missing from manifest")
	}
	node, err := ownBitcoind(manifest, peers)
	if err != nil {
		return fmt.Errorf("install lnd: %w", err)
	}
	args := m.partArgs(kc, ns, name, charts, "lnd",
		"--set-string", "nodeName="+name,
		"--set-string", "role="+string(role),
		"--set-string", "alias="+name,
		"--set-string", "image.repository="+comp.Repository,
		"--set-string", "image.tag="+comp.Tag,
		"--set-string", "image.digest="+comp.Digest,
	)
	if err := m.installRelease(ctx, kc, ns, name, append(args, node...)); err != nil {
		return fmt.Errorf("helm install lnd: %w", err)
	}
	return nil
}

func (m *Manager) readLNDAccess(ctx context.Context, kc, ns, node string, creds *Credentials) error {
	cert, err := m.lndFile(ctx, kc, ns, node, lndTLSCertPath)
	if err != nil {
		return err
	}
	macaroon, err := m.lndFile(ctx, kc, ns, node, lndMacaroonPath)
	if err != nil {
		return err
	}
	creds.LNDTLSCert = string(cert)
	creds.LNDMacaroonHex = hex.EncodeToString(macaroon)
	return nil
}

func (m *Manager) lndPubKey(ctx context.Context, kc, ns, node string) (string, error) {
	var info struct {
		PubKey string `json:"identity_pubkey"`
	}
	if err := m.lndJSON(ctx, kc, ns, node, &info, "getinfo"); err != nil {
		return "", err
	}
	if info.PubKey == "" {
		return "", errors.New("lnd getinfo returned no identity_pubkey")
	}
	return info.PubKey, nil
}

func (m *Manager) waitLNDFunded(ctx context.Context, kc, ns, node string, height int) error {
	return pollUntil(ctx, chainTimeout, time.Second, func(pollCtx context.Context) (bool, error) {
		var info struct {
			SyncedToChain bool `json:"synced_to_chain"`
			BlockHeight   int  `json:"block_height"`
		}
		if err := m.lndJSON(pollCtx, kc, ns, node, &info, "getinfo"); err != nil || !info.SyncedToChain || info.BlockHeight < height {
			return false, nil
		}
		var balance struct {
			Confirmed int64 `json:"confirmed_balance,string"`
		}
		if err := m.lndJSON(pollCtx, kc, ns, node, &balance, "walletbalance"); err != nil {
			return false, nil
		}
		return balance.Confirmed > 0, nil
	})
}

func (m *Manager) waitLNDChannelActive(ctx context.Context, kc, ns, node, peer string) error {
	return pollUntil(ctx, chainTimeout, time.Second, func(pollCtx context.Context) (bool, error) {
		var resp struct {
			Channels []struct {
				Active bool   `json:"active"`
				Remote string `json:"remote_pubkey"`
			} `json:"channels"`
		}
		if err := m.lndJSON(pollCtx, kc, ns, node, &resp, "listchannels"); err != nil {
			return false, nil
		}
		for _, ch := range resp.Channels {
			if ch.Active && ch.Remote == peer {
				return true, nil
			}
		}
		return false, nil
	})
}

func (m *Manager) lndJSON(ctx context.Context, kc, ns, node string, dst any, args ...string) error {
	out, err := m.lndCLI(ctx, kc, ns, node, args...)
	if err != nil {
		return fmt.Errorf("lnd %s: %w", args[0], err)
	}
	if err := json.Unmarshal(out, dst); err != nil {
		return fmt.Errorf("decode lnd %s: %w", args[0], err)
	}
	return nil
}

func (m *Manager) lndCLI(ctx context.Context, kc, ns, node string, args ...string) ([]byte, error) {
	return m.lndExec(ctx, kc, ns, node, append([]string{"lncli", "--network=regtest"}, args...)...)
}

func (m *Manager) lndFile(ctx context.Context, kc, ns, node, path string) ([]byte, error) {
	out, err := m.lndExec(ctx, kc, ns, node, "cat", path)
	if err != nil {
		return nil, fmt.Errorf("read lnd %s: %w", path, err)
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("read lnd %s: file is empty", path)
	}
	return out, nil
}

func (m *Manager) lndExec(ctx context.Context, kc, ns, node string, args ...string) ([]byte, error) {
	base := []string{"-n", ns, "exec", "-c", "lnd", "deploy/" + node, "--"}
	return m.runner.Run(ctx, "kubectl", m.kubectlArgs(kc, append(base, args...)...)...)
}
