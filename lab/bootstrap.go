package lab

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"
)

const (
	DefaultBitcoindUser = "area21"
	DefaultBitcoindPass = "area21pass"

	initialBlocks = 101
)

// WHY: bitcoind answers RPC_INVALID_ADDRESS_OR_KEY when a node handed it a bad address https://github.com/bitcoin/bitcoin/blob/master/src/rpc/protocol.h
const rpcInvalidAddress = "error code: -5"

var errBitcoindCommand = errors.New("bitcoind command failed")

type bitcoindCommandError struct{ err error }

func (e *bitcoindCommandError) Error() string   { return e.err.Error() }
func (e *bitcoindCommandError) Unwrap() []error { return []error{errBitcoindCommand, e.err} }

// Mine generates count regtest blocks in an area21-managed namespace and returns the new block height.
func (m *Manager) Mine(ctx context.Context, namespace string, count int) (int, error) {
	if count <= 0 {
		return 0, fmt.Errorf("mine count must be positive, got %d", count)
	}
	ns, err := validateManagedNamespace(namespace)
	if err != nil {
		return 0, err
	}
	kc, err := ValidateKubeconfig(m.opts.Kubeconfig)
	if err != nil {
		return 0, err
	}
	if err := m.requireManagedNamespace(ctx, kc, ns); err != nil {
		return 0, err
	}
	if err := m.requireBitcoind(ctx, kc, ns, "mine"); err != nil {
		return 0, err
	}
	return m.mineBlocks(ctx, kc, ns, count)
}

// Fund sends btcAmount from bitcoind's default wallet to address in an area21-managed namespace.
func (m *Manager) Fund(ctx context.Context, namespace, address string, btcAmount float64) (string, error) {
	ns, err := validateManagedNamespace(namespace)
	if err != nil {
		return "", err
	}
	addr := strings.TrimSpace(address)
	if addr == "" {
		return "", fmt.Errorf("fund address is required")
	}
	if math.IsNaN(btcAmount) || math.IsInf(btcAmount, 0) || btcAmount <= 0 {
		return "", fmt.Errorf("fund amount must be a finite positive number, got %g", btcAmount)
	}
	kc, err := ValidateKubeconfig(m.opts.Kubeconfig)
	if err != nil {
		return "", err
	}
	if err := m.requireManagedNamespace(ctx, kc, ns); err != nil {
		return "", err
	}
	if err := m.requireBitcoind(ctx, kc, ns, "fund"); err != nil {
		return "", err
	}
	out, err := m.bitcoinCLI(ctx, kc, ns, "sendtoaddress", addr, strconv.FormatFloat(btcAmount, 'f', 8, 64))
	if err != nil {
		return "", fmt.Errorf("sendtoaddress %s: %w", addr, err)
	}
	return strings.TrimSpace(string(out)), nil
}

func (m *Manager) bootstrapBitcoind(ctx context.Context, kc, ns string) error {
	// WHY: explicit descriptors=true works identically across Bitcoin Core v28 and v30+ (where BDB was removed).
	if err := m.ensureDescriptorWallet(ctx, kc, ns); err != nil {
		return err
	}
	height, err := m.blockCount(ctx, kc, ns)
	if err != nil {
		return err
	}
	if height < initialBlocks {
		if _, err := m.mineBlocks(ctx, kc, ns, initialBlocks-height); err != nil {
			return fmt.Errorf("mine initial %d blocks: %w", initialBlocks, err)
		}
	}
	return nil
}

func (m *Manager) ensureDescriptorWallet(ctx context.Context, kc, ns string) error {
	out, err := m.bitcoinCLI(ctx, kc, ns, "listwallets")
	if err == nil && strings.Contains(string(out), `"default"`) {
		return nil
	}
	if _, err := m.bitcoinCLI(ctx, kc, ns, "createwallet", "default", "false", "false", "", "false", "true", "true"); err != nil {
		if _, loadErr := m.bitcoinCLI(ctx, kc, ns, "loadwallet", "default"); loadErr != nil {
			return fmt.Errorf("create descriptor wallet: %w", err)
		}
	}
	return nil
}

func (m *Manager) blockCount(ctx context.Context, kc, ns string) (int, error) {
	out, err := m.bitcoinCLI(ctx, kc, ns, "getblockcount")
	if err != nil {
		return 0, fmt.Errorf("getblockcount: %w", err)
	}
	h, err := strconv.Atoi(strings.TrimSpace(string(out)))
	if err != nil {
		return 0, fmt.Errorf("parse block count %q: %w", strings.TrimSpace(string(out)), err)
	}
	return h, nil
}

func (m *Manager) mineBlocks(ctx context.Context, kc, ns string, count int) (int, error) {
	addrOut, err := m.bitcoinCLI(ctx, kc, ns, "getnewaddress")
	if err != nil {
		return 0, fmt.Errorf("getnewaddress: %w", err)
	}
	addr := strings.TrimSpace(string(addrOut))
	if _, err := m.bitcoinCLI(ctx, kc, ns, "generatetoaddress", strconv.Itoa(count), addr); err != nil {
		return 0, fmt.Errorf("generatetoaddress %d: %w", count, err)
	}
	return m.blockCount(ctx, kc, ns)
}

func (m *Manager) bootstrapCLN(ctx context.Context, kc, ns string) (Credentials, error) {
	aliceAddr, err := m.clnNewAddr(ctx, kc, ns, "cln-alice")
	if err != nil {
		return Credentials{}, err
	}
	bobAddr, err := m.clnNewAddr(ctx, kc, ns, "cln-bob")
	if err != nil {
		return Credentials{}, err
	}
	if _, err := m.bitcoinCLI(ctx, kc, ns, "sendtoaddress", aliceAddr, "10"); err != nil {
		return Credentials{}, fmt.Errorf("fund cln-alice: %w", err)
	}
	if _, err := m.bitcoinCLI(ctx, kc, ns, "sendtoaddress", bobAddr, "10"); err != nil {
		return Credentials{}, fmt.Errorf("fund cln-bob: %w", err)
	}
	if _, err := m.mineBlocks(ctx, kc, ns, 6); err != nil {
		return Credentials{}, fmt.Errorf("confirm cln funding: %w", err)
	}

	if err := m.waitCLNFunds(ctx, kc, ns, "cln-alice"); err != nil {
		return Credentials{}, err
	}
	if err := m.waitCLNFunds(ctx, kc, ns, "cln-bob"); err != nil {
		return Credentials{}, err
	}
	alicePub, err := m.clnPubKey(ctx, kc, ns, "cln-alice")
	if err != nil {
		return Credentials{}, err
	}
	bobPub, err := m.clnPubKey(ctx, kc, ns, "cln-bob")
	if err != nil {
		return Credentials{}, err
	}

	if _, err := m.clnCLI(ctx, kc, ns, "cln-alice", "connect", bobPub, "cln-bob", "9735"); err != nil {
		return Credentials{}, fmt.Errorf("connect cln-alice to cln-bob: %w", err)
	}
	// WHY: push_msat splits channel capacity 50/50 so both alice->bob and bob->alice payments work immediately.
	if _, err := m.clnCLI(ctx, kc, ns, "cln-alice", "-k", "fundchannel", "id="+bobPub, "amount=1000000", "push_msat=500000000"); err != nil {
		return Credentials{}, fmt.Errorf("fundchannel alice->bob: %w", err)
	}
	if _, err := m.mineBlocks(ctx, kc, ns, 6); err != nil {
		return Credentials{}, fmt.Errorf("confirm channel: %w", err)
	}
	if err := m.waitChannelNormal(ctx, kc, ns, "cln-alice", bobPub); err != nil {
		return Credentials{}, err
	}

	aliceRune, err := m.clnRune(ctx, kc, ns, "cln-alice")
	if err != nil {
		return Credentials{}, err
	}
	bobRune, err := m.clnRune(ctx, kc, ns, "cln-bob")
	if err != nil {
		return Credentials{}, err
	}
	return Credentials{
		CLNAliceRune:   aliceRune,
		CLNBobRune:     bobRune,
		CLNAlicePubKey: alicePub,
		CLNBobPubKey:   bobPub,
	}, nil
}

func (m *Manager) clnNewAddr(ctx context.Context, kc, ns, node string) (string, error) {
	out, err := m.clnCLI(ctx, kc, ns, node, "newaddr", "bech32")
	if err != nil {
		return "", fmt.Errorf("%s newaddr: %w", node, err)
	}
	var resp struct {
		Bech32 string `json:"bech32"`
	}
	if err := json.Unmarshal(out, &resp); err != nil {
		return "", fmt.Errorf("%s parse newaddr: %w", node, err)
	}
	if resp.Bech32 == "" {
		return "", fmt.Errorf("%s newaddr returned no bech32 address", node)
	}
	return resp.Bech32, nil
}

func (m *Manager) clnPubKey(ctx context.Context, kc, ns, node string) (string, error) {
	out, err := m.clnCLI(ctx, kc, ns, node, "getinfo")
	if err != nil {
		return "", fmt.Errorf("%s getinfo: %w", node, err)
	}
	var resp struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(out, &resp); err != nil {
		return "", fmt.Errorf("%s parse getinfo: %w", node, err)
	}
	if resp.ID == "" {
		return "", fmt.Errorf("%s getinfo returned no id", node)
	}
	return resp.ID, nil
}

func (m *Manager) clnRune(ctx context.Context, kc, ns, node string) (string, error) {
	out, err := m.clnCLI(ctx, kc, ns, node, "createrune")
	if err != nil {
		// WHY: CLN <=v23 used commando-rune before createrune replaced it.
		out, err = m.clnCLI(ctx, kc, ns, node, "commando-rune")
		if err != nil {
			return "", fmt.Errorf("%s createrune: %w", node, err)
		}
	}
	var resp struct {
		Rune string `json:"rune"`
	}
	if err := json.Unmarshal(out, &resp); err != nil {
		return "", fmt.Errorf("%s parse createrune: %w", node, err)
	}
	if resp.Rune == "" {
		return "", fmt.Errorf("%s createrune returned no rune", node)
	}
	return resp.Rune, nil
}

func (m *Manager) waitCLNFunds(ctx context.Context, kc, ns, node string) error {
	return pollUntil(ctx, 45*time.Second, time.Second, func(pollCtx context.Context) (bool, error) {
		out, err := m.clnCLI(pollCtx, kc, ns, node, "listfunds")
		if err != nil {
			return false, nil
		}
		var resp struct {
			Outputs []struct {
				Status string `json:"status"`
			} `json:"outputs"`
		}
		if err := json.Unmarshal(out, &resp); err != nil {
			return false, nil
		}
		for _, o := range resp.Outputs {
			if o.Status == "confirmed" {
				return true, nil
			}
		}
		return false, nil
	})
}

func (m *Manager) waitChannelNormal(ctx context.Context, kc, ns, node, peer string) error {
	return pollUntil(ctx, 60*time.Second, time.Second, func(pollCtx context.Context) (bool, error) {
		out, err := m.clnCLI(pollCtx, kc, ns, node, "listpeerchannels")
		if err != nil {
			return false, nil
		}
		var resp struct {
			Channels []struct {
				State  string `json:"state"`
				PeerID string `json:"peer_id"`
			} `json:"channels"`
		}
		if err := json.Unmarshal(out, &resp); err != nil {
			return false, nil
		}
		for _, ch := range resp.Channels {
			if ch.State == "CHANNELD_NORMAL" && ch.PeerID == peer {
				return true, nil
			}
		}
		return false, nil
	})
}

func (m *Manager) bitcoinCLI(ctx context.Context, kc, ns string, args ...string) ([]byte, error) {
	base := []string{
		"-n", ns, "exec", "-c", "bitcoind", "deploy/bitcoind", "--",
		"bitcoin-cli", "-regtest",
		"-rpcuser=" + DefaultBitcoindUser,
		"-rpcpassword=" + DefaultBitcoindPass,
	}
	out, err := m.runner.Run(ctx, "kubectl", m.kubectlArgs(kc, append(base, args...)...)...)
	if err != nil && !strings.Contains(err.Error(), rpcInvalidAddress) {
		return out, &bitcoindCommandError{err: err}
	}
	return out, err
}

func (m *Manager) clnCLI(ctx context.Context, kc, ns, node string, args ...string) ([]byte, error) {
	base := []string{
		"-n", ns, "exec", "-c", "lightningd", "deploy/" + node, "--",
		"lightning-cli", "--network=regtest",
	}
	return m.runner.Run(ctx, "kubectl", m.kubectlArgs(kc, append(base, args...)...)...)
}

func pollUntil(ctx context.Context, timeout, interval time.Duration, check func(context.Context) (bool, error)) error {
	pollCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	ticker := time.NewTicker(interval)
	defer ticker.Stop()

	for {
		ok, err := check(pollCtx)
		if err != nil {
			return err
		}
		if ok {
			return nil
		}
		select {
		case <-pollCtx.Done():
			return fmt.Errorf("timed out after %s: %w", timeout, pollCtx.Err())
		case <-ticker.C:
		}
	}
}
