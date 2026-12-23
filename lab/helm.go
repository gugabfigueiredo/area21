package lab

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"sync"
	"time"

	"github.com/gugabfigueiredo/area21/versions"
)

const probeTimeout = 20 * time.Second

// DeployError names the component, or the seam between two components, whose installation or bootstrap failed,
// and the images the lab was using.
type DeployError struct {
	Component string
	Manifest  versions.Manifest
	Err       error
}

func (e *DeployError) Error() string { return e.Err.Error() }

// Unwrap returns the underlying failure.
func (e *DeployError) Unwrap() error { return e.Err }

func (m *Manager) deployParts(ctx context.Context, kc, ns, runID string, opts UpOptions) (Credentials, error) {
	if len(opts.Parts) == 0 {
		return Credentials{}, nil
	}
	if opts.ChartsFS == nil {
		return Credentials{}, fmt.Errorf("deploy %s: charts filesystem is required", opts.Parts)
	}

	chartRoot, cleanupCharts, err := extractCharts(opts.ChartsFS)
	if err != nil {
		return Credentials{}, err
	}
	defer cleanupCharts()

	creds := Credentials{
		BitcoindRPCUser: DefaultBitcoindUser,
		BitcoindRPCPass: DefaultBitcoindPass,
	}

	var bitcoind podInstance
	if opts.Parts.Has(RoleChain) {
		if err := m.installBitcoind(ctx, kc, ns, chartRoot, opts.Manifest); err != nil {
			return Credentials{}, m.deployFailure(ctx, kc, ns, bitcoind, "bitcoind", err)
		}
		if err := m.bootstrapBitcoind(ctx, kc, ns); err != nil {
			return Credentials{}, m.deployFailure(ctx, kc, ns, bitcoind, "bitcoind", err)
		}
		bitcoind = m.runningInstance(ctx, kc, ns, "bitcoind")
	}

	if opts.Parts.Has(RoleCLN) {
		if err := m.installCLNPair(ctx, kc, ns, chartRoot, opts.Manifest); err != nil {
			return Credentials{}, m.deployFailure(ctx, kc, ns, bitcoind, "cln", err)
		}
		clnCreds, err := m.bootstrapCLN(ctx, kc, ns)
		if err != nil {
			return Credentials{}, m.deployFailure(ctx, kc, ns, bitcoind, "cln", err)
		}
		creds.CLNAliceRune = clnCreds.CLNAliceRune
		creds.CLNBobRune = clnCreds.CLNBobRune
		creds.CLNAlicePubKey = clnCreds.CLNAlicePubKey
		creds.CLNBobPubKey = clnCreds.CLNBobPubKey
	}

	if opts.Parts.Has(RoleLND) {
		if err := m.installLND(ctx, kc, ns, chartRoot, opts.Manifest); err != nil {
			return Credentials{}, m.deployFailure(ctx, kc, ns, bitcoind, "lnd", err)
		}
		if err := m.bootstrapLND(ctx, kc, ns, creds.CLNAlicePubKey, &creds); err != nil {
			return Credentials{}, m.deployFailure(ctx, kc, ns, bitcoind, "lnd", err)
		}
	}

	if opts.Parts.Has(RoleRelay) {
		if err := m.installRelay(ctx, kc, ns, runID, chartRoot, opts); err != nil {
			return Credentials{}, m.deployFailure(ctx, kc, ns, bitcoind, string(opts.Relay), err)
		}
	}

	if opts.Parts.Has(RoleZap) {
		if err := m.createZapSecret(ctx, kc, ns, &creds); err != nil {
			return Credentials{}, m.deployFailure(ctx, kc, ns, bitcoind, lndNode, err)
		}
		if err := m.installZap(ctx, kc, ns, chartRoot, opts.Manifest); err != nil {
			return Credentials{}, m.deployFailure(ctx, kc, ns, bitcoind, zapNode, err)
		}
	}

	if opts.Parts.Has(RoleWallet) {
		t := walletTarget{kc: kc, ns: ns, chartRoot: chartRoot, manifest: opts.Manifest}
		if err := m.deployWallet(ctx, opts.Wallet, t, &creds); err != nil {
			return Credentials{}, m.deployFailure(ctx, kc, ns, bitcoind, string(opts.Wallet), err)
		}
	}
	return creds, nil
}

// WHY: a dead cluster or bitcoind surfaces as whatever step came next, so both are probed before a component is blamed.
func (m *Manager) deployFailure(ctx context.Context, kc, ns string, bitcoind podInstance, component string, err error) error {
	if ctx.Err() != nil {
		return &DeployError{Component: component, Err: err}
	}
	if !answers(ctx, func(ctx context.Context) error {
		_, err := m.runner.Run(ctx, "kubectl", m.kubectlArgs(kc, "get", "namespace", ns, "-o", "name")...)
		return err
	}) {
		return fmt.Errorf("%w: the cluster does not answer: %v", ErrLabFault, err)
	}
	if errors.Is(err, ErrLabFault) {
		return err
	}
	isWallet := slices.Contains(WalletVariants(), WalletVariant(component))
	if component == "cln" || component == lndNode || isWallet {
		if m.bitcoindFailed(ctx, kc, ns, bitcoind, err) {
			return &DeployError{Component: "bitcoind", Err: err}
		}
	}
	if isWallet && !m.lndAnswers(ctx, kc, ns) {
		return &DeployError{Component: lndNode, Err: fmt.Errorf("lnd stopped answering: %w", err)}
	}
	var channelErr *DeployError
	if !errors.As(err, &channelErr) {
		return &DeployError{Component: component, Err: err}
	}
	if !answers(ctx, func(ctx context.Context) error {
		_, err := m.clnPubKey(ctx, kc, ns, "cln-alice")
		return err
	}) {
		return &DeployError{Component: "cln", Err: fmt.Errorf("cln-alice stopped answering: %w", err)}
	}
	if !m.lndAnswers(ctx, kc, ns) {
		return &DeployError{Component: lndNode, Err: fmt.Errorf("lnd stopped answering: %w", err)}
	}
	return channelErr
}

func (m *Manager) bitcoindFailed(ctx context.Context, kc, ns string, before podInstance, err error) bool {
	if errors.Is(err, errBitcoindCommand) {
		return true
	}
	var now podInstance
	readable := answers(ctx, func(ctx context.Context) error {
		now = m.runningInstance(ctx, kc, ns, "bitcoind")
		return ctx.Err()
	})
	if readable && before.pod != "" && now.pod != "" && now != before {
		return true
	}
	return !answers(ctx, func(ctx context.Context) error {
		_, err := m.blockCount(ctx, kc, ns)
		return err
	})
}

func (m *Manager) lndAnswers(ctx context.Context, kc, ns string) bool {
	return answers(ctx, func(ctx context.Context) error {
		_, err := m.lndCLI(ctx, kc, ns, "getinfo")
		return err
	})
}

func answers(ctx context.Context, probe func(context.Context) error) bool {
	ctx, cancel := context.WithTimeout(ctx, probeTimeout)
	defer cancel()
	return probe(ctx) == nil
}

func (m *Manager) installCLNPair(ctx context.Context, kc, ns, chartRoot string, manifest versions.Manifest) error {
	var (
		wg       sync.WaitGroup
		aliceErr error
		bobErr   error
	)
	wg.Add(2)
	go func() {
		defer wg.Done()
		aliceErr = m.installCLN(ctx, kc, ns, chartRoot, "cln-alice", "alice", manifest)
	}()
	go func() {
		defer wg.Done()
		bobErr = m.installCLN(ctx, kc, ns, chartRoot, "cln-bob", "bob", manifest)
	}()
	wg.Wait()
	return errors.Join(aliceErr, bobErr)
}

func (m *Manager) installBitcoind(ctx context.Context, kc, ns, chartRoot string, manifest versions.Manifest) error {
	comp, ok := manifest.Components["bitcoind"]
	if !ok {
		return fmt.Errorf("install bitcoind: component missing from manifest")
	}
	args := m.helmArgs(kc, ns, "bitcoind", filepath.Join(chartRoot, "charts", "bitcoind"),
		"--set-string", "image.repository="+comp.Repository,
		"--set-string", "image.tag="+comp.Tag,
		"--set-string", "image.digest="+comp.Digest,
	)
	if err := m.installRelease(ctx, kc, ns, "bitcoind", args); err != nil {
		return fmt.Errorf("helm install bitcoind: %w", err)
	}
	return nil
}

func (m *Manager) installCLN(ctx context.Context, kc, ns, chartRoot, nodeName, alias string, manifest versions.Manifest) error {
	clnComp, ok := manifest.Components["cln"]
	if !ok {
		return fmt.Errorf("install %s: cln component missing from manifest", nodeName)
	}
	btcComp, ok := manifest.Components["bitcoind"]
	if !ok {
		return fmt.Errorf("install %s: bitcoind component missing from manifest", nodeName)
	}
	args := m.helmArgs(kc, ns, nodeName, filepath.Join(chartRoot, "charts", "cln"),
		"--set-string", "nodeName="+nodeName,
		"--set-string", "alias="+alias,
		"--set-string", "image.repository="+clnComp.Repository,
		"--set-string", "image.tag="+clnComp.Tag,
		"--set-string", "image.digest="+clnComp.Digest,
		"--set-string", "bitcoind.image="+btcComp.Image(),
	)
	if err := m.installRelease(ctx, kc, ns, nodeName, args); err != nil {
		return fmt.Errorf("helm install %s: %w", nodeName, err)
	}
	return nil
}

func (m *Manager) installRelay(ctx context.Context, kc, ns, runID, chartRoot string, opts UpOptions) error {
	compKey := string(opts.Relay)
	comp, ok := opts.Manifest.Components[compKey]
	if !ok {
		return fmt.Errorf("install nostr-relay: component %q missing from manifest", compKey)
	}
	local := opts.Parts.local()
	if local != nil {
		comp = local.bridge
	}
	args := m.helmArgs(kc, ns, "nostr-relay", filepath.Join(chartRoot, "charts", "nostr-relay"),
		"--set-string", "variant="+string(opts.Relay),
		"--set-string", "runID="+runID,
		"--set-string", "image.repository="+comp.Repository,
		"--set-string", "image.tag="+comp.Tag,
		"--set-string", "image.digest="+comp.Digest,
		"--set", "khatru.requireAuth="+strconv.FormatBool(opts.RequireAuth),
	)
	for _, part := range opts.Parts.Outside() {
		values, err := part.chartValues()
		if err != nil {
			return fmt.Errorf("encode chart values of %s: %w", part.Name, err)
		}
		args = append(args, "--set-string", "image.pullPolicy=Never", "--set-json", "outside="+string(values))
	}
	err := m.installRelease(ctx, kc, ns, "nostr-relay", args)
	if local != nil {
		if err == nil {
			opts.link.tunnel, err = openTunnel(ctx, local.Local, func() forwarder { return m.forwarder(kc, ns) })
		}
		if err != nil && !errors.Is(err, ErrLabFault) && ctx.Err() == nil {
			err = fmt.Errorf("%w: bridge to %s: %w", ErrLabFault, local.Local, err)
		}
	}
	if err == nil {
		return nil
	}
	for _, part := range opts.Parts.Outside() {
		if !errors.Is(err, ErrLabFault) && m.runsUnready(ctx, kc, ns, "nostr-relay") {
			err = fmt.Errorf("%s runs, but never answered on %s: %w", part.Name, part.readiness(), err)
		}
		return fmt.Errorf("start %s: %w", part.Name, err)
	}
	return fmt.Errorf("helm install nostr-relay: %w", err)
}

func (m *Manager) helmArgs(kc, ns, release, chartPath string, extra ...string) []string {
	args := []string{
		"upgrade", "--install", release, chartPath,
		"--kubeconfig", kc,
		"--namespace", ns,
		"--wait",
		"--timeout", "3m",
	}
	if m.opts.Context != "" {
		args = append(args, "--kube-context", m.opts.Context)
	}
	return append(args, extra...)
}

func extractCharts(chartsFS fs.FS) (string, func(), error) {
	dir, err := os.MkdirTemp("", "area21-charts-*")
	if err != nil {
		return "", nil, fmt.Errorf("create temp charts dir: %w", err)
	}
	err = fs.WalkDir(chartsFS, ".", func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		target := filepath.Join(dir, filepath.FromSlash(path))
		if d.IsDir() {
			return os.MkdirAll(target, 0o755)
		}
		data, readErr := fs.ReadFile(chartsFS, path)
		if readErr != nil {
			return readErr
		}
		return os.WriteFile(target, data, 0o600)
	})
	if err != nil {
		_ = os.RemoveAll(dir)
		return "", nil, fmt.Errorf("extract charts: %w", err)
	}
	return dir, func() { _ = os.RemoveAll(dir) }, nil
}
