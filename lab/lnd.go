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
	lndChannelSeam  = "cln<->lnd"
	lndTLSCertPath  = "/root/.lnd/tls.cert"
	lndMacaroonPath = "/root/.lnd/data/chain/bitcoin/regtest/admin.macaroon"
)

func (m *Manager) installLND(ctx context.Context, kc, ns, name string, charts labCharts, manifest versions.Manifest, peers []string) error {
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

func (m *Manager) bootstrapLND(ctx context.Context, kc, ns, node string, creds *Credentials) error {
	if err := m.fundLND(ctx, kc, ns, node); err != nil {
		return err
	}
	pub, err := m.lndPubKey(ctx, kc, ns, node)
	if err != nil {
		return err
	}
	if creds.CLNAlicePubKey != "" {
		if err := m.openLNDChannel(ctx, kc, ns, node, creds.CLNAlicePubKey, pub); err != nil {
			return &DeployError{Component: lndChannelSeam, Err: err}
		}
	}
	cert, err := m.lndFile(ctx, kc, ns, node, lndTLSCertPath)
	if err != nil {
		return err
	}
	macaroon, err := m.lndFile(ctx, kc, ns, node, lndMacaroonPath)
	if err != nil {
		return err
	}
	creds.LNDPubKey = pub
	creds.LNDTLSCert = string(cert)
	creds.LNDMacaroonHex = hex.EncodeToString(macaroon)
	return nil
}

func (m *Manager) joinRunningLND(ctx context.Context, kc, ns, node, alicePub string) error {
	height, err := m.blockCount(ctx, kc, ns)
	if err != nil {
		return err
	}
	if err := m.waitLNDFunded(ctx, kc, ns, node, height); err != nil {
		return fmt.Errorf("wait for lnd funds at height %d: %w", height, err)
	}
	pub, err := m.lndPubKey(ctx, kc, ns, node)
	if err != nil {
		return err
	}
	return m.openLNDChannel(ctx, kc, ns, node, alicePub, pub)
}

func (m *Manager) fundLND(ctx context.Context, kc, ns, node string) error {
	var addr struct {
		Address string `json:"address"`
	}
	if err := m.lndJSON(ctx, kc, ns, node, &addr, "newaddress", "p2wkh"); err != nil {
		return err
	}
	if addr.Address == "" {
		return errors.New("lnd newaddress returned no address")
	}
	if _, err := m.bitcoinCLI(ctx, kc, ns, "sendtoaddress", addr.Address, "10"); err != nil {
		return fmt.Errorf("fund lnd: %w", err)
	}
	height, err := m.mineBlocks(ctx, kc, ns, 6)
	if err != nil {
		return fmt.Errorf("confirm lnd funding: %w", err)
	}
	if err := m.waitLNDFunded(ctx, kc, ns, node, height); err != nil {
		return fmt.Errorf("wait for lnd funds at height %d: %w", height, err)
	}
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

func (m *Manager) openLNDChannel(ctx context.Context, kc, ns, node, alicePub, lndPub string) error {
	if _, err := m.lndCLI(ctx, kc, ns, node, "connect", alicePub+"@cln-alice:9735"); err != nil {
		return fmt.Errorf("connect lnd to cln-alice: %w", err)
	}
	// WHY: push_amt splits channel capacity 50/50 so payments work in both directions immediately.
	var channel struct {
		TxID string `json:"funding_txid"`
	}
	if err := m.lndJSON(ctx, kc, ns, node, &channel, "openchannel", "--node_key="+alicePub, "--local_amt=1000000", "--push_amt=500000"); err != nil {
		return fmt.Errorf("open channel lnd->cln-alice: %w", err)
	}
	if err := m.waitTransaction(ctx, kc, ns, channel.TxID); err != nil {
		return fmt.Errorf("open channel lnd->cln-alice: %w", err)
	}
	if _, err := m.mineBlocks(ctx, kc, ns, 6); err != nil {
		return fmt.Errorf("confirm lnd channel: %w", err)
	}
	if err := m.waitLNDChannelActive(ctx, kc, ns, node, alicePub); err != nil {
		return fmt.Errorf("wait for active channel lnd->cln-alice: %w", err)
	}
	if err := m.waitChannelNormal(ctx, kc, ns, "cln-alice", lndPub); err != nil {
		return fmt.Errorf("wait for cln-alice channel to lnd: %w", err)
	}
	return nil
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
