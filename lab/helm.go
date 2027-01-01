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
	"strings"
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

type deployment struct {
	kc       string
	ns       string
	runID    string
	charts   labCharts
	opts     UpOptions
	adding   Part
	uses     string
	shopPub  string
	present  members
	relays   []string
	bitcoind podInstance
	network  podInstance
	creds    Credentials
}

func (m *Manager) deployParts(ctx context.Context, d *deployment) error {
	if len(d.opts.Parts) == 0 {
		return nil
	}
	if d.opts.ChartsFS == nil {
		return fmt.Errorf("deploy %s: charts filesystem is required", d.opts.Parts)
	}
	chartRoot, cleanupCharts, err := extractCharts(d.opts.ChartsFS)
	if err != nil {
		return err
	}
	defer cleanupCharts()

	d.charts.root = chartRoot
	if d.charts.dns == "" {
		if d.charts.dns, err = m.installNetwork(ctx, d.kc, d.ns, chartRoot, d.opts.Manifest); err != nil {
			return err
		}
	}
	d.network = m.runningInstance(ctx, d.kc, d.ns, labDNS)
	d.present = slices.Clone(d.present)
	for _, part := range d.opts.Parts {
		if component, err := m.deployPart(ctx, d, part); err != nil {
			return m.deployFailure(ctx, d, component, err)
		}
		d.present = append(d.present, member{name: part.Name, component: part.component(), role: part.Role})
	}
	return nil
}

func (m *Manager) deployPart(ctx context.Context, d *deployment, part Part) (string, error) {
	d.adding = part
	if used, ok := usedRole(part); ok && d.uses == "" {
		only, _ := d.present.filling(used)
		d.uses = only.name
	}
	switch part.Role {
	case RoleChain:
		if err := m.installBitcoind(ctx, d.kc, d.ns, d.charts, d.opts.Manifest); err != nil {
			return part.Name, err
		}
		if err := m.bootstrapBitcoind(ctx, d.kc, d.ns); err != nil {
			return part.Name, err
		}
		if err := m.readBitcoindLogin(ctx, d.kc, d.ns, &d.creds); err != nil {
			return part.Name, err
		}
		d.bitcoind = m.runningInstance(ctx, d.kc, d.ns, "bitcoind")
		return "", nil
	case RoleShopNode:
		return part.component(), m.deployShop(ctx, d, part)
	case RoleWalletNode:
		return part.component(), m.deployWalletNode(ctx, d, part)
	case RoleRelay:
		return part.Name, m.installRelay(ctx, d.kc, d.ns, d.runID, d.charts, part.Name, d.opts)
	case RoleZap:
		if err := m.createZapSecret(ctx, d.kc, d.ns, d.uses, &d.creds); err != nil {
			return lndNode, err
		}
		return part.Name, m.installZap(ctx, d.kc, d.ns, d.uses, d.charts, d.opts.Manifest)
	case RoleWallet:
		t := walletTarget{kc: d.kc, ns: d.ns, name: part.Name, node: d.uses, software: d.usedSoftware(), charts: d.charts, manifest: d.opts.Manifest, relays: relayURLs(d.relays)}
		return string(d.opts.Wallet), m.deployWallet(ctx, d.opts.Wallet, t, &d.creds)
	case RoleShop:
		return m.deployWaitingShop(ctx, d)
	case RoleApp:
		return m.deployApp(ctx, d)
	}
	return part.Name, fmt.Errorf("nothing deploys the %s role", part.Role)
}

func (m *Manager) deployShop(ctx context.Context, d *deployment, part Part) error {
	if part.component() == clnNode {
		if err := m.installCLNPair(ctx, d.kc, d.ns, d.charts, d.opts.Manifest, d.bitcoinNodes()); err != nil {
			return err
		}
		nodes, err := m.bootstrapCLN(ctx, d.kc, d.ns)
		if err != nil {
			return err
		}
		d.creds.CLNAliceRune = nodes.CLNAliceRune
		d.creds.CLNBobRune = nodes.CLNBobRune
		d.creds.CLNAlicePubKey = nodes.CLNAlicePubKey
		d.creds.CLNBobPubKey = nodes.CLNBobPubKey
		d.shopPub = nodes.CLNAlicePubKey
	} else {
		pub, err := m.startNode(ctx, d, part)
		if err != nil {
			return err
		}
		d.shopPub = pub
	}
	shop, software, _ := m.shop(d.kc, d.ns, members{{name: part.Name, component: part.component(), role: part.Role}})
	for _, node := range d.present.all(RoleWalletNode) {
		if err := m.joinRunning(ctx, d.kc, d.ns, m.lightning(d.kc, d.ns, node.component, node.name), shop, d.shopPub); err != nil {
			return &DeployError{Component: channelSeam(software, node.component), Err: err}
		}
	}
	return nil
}

func (m *Manager) deployWalletNode(ctx context.Context, d *deployment, part Part) error {
	pub, err := m.startNode(ctx, d, part)
	if err != nil {
		return err
	}
	if shop, software, ok := m.shop(d.kc, d.ns, d.present); ok {
		if err := m.joinShop(ctx, d.kc, d.ns, m.lightning(d.kc, d.ns, part.component(), part.Name), shop, pub, d.shopPub); err != nil {
			return &DeployError{Component: channelSeam(software, part.component()), Err: err}
		}
	}
	if part.component() != lndNode {
		return nil
	}
	if err := m.readLNDAccess(ctx, d.kc, d.ns, part.Name, &d.creds); err != nil {
		return err
	}
	d.creds.LNDPubKey = pub
	return nil
}

// startNode installs a single node, gives it coins and returns its key.
func (m *Manager) startNode(ctx context.Context, d *deployment, part Part) (string, error) {
	var err error
	if part.component() == clnNode {
		err = m.installCLN(ctx, d.kc, d.ns, d.charts, part.Name, part.Name, part.Role, d.opts.Manifest, d.bitcoinNodes())
	} else {
		err = m.installLND(ctx, d.kc, d.ns, part.Name, part.Role, d.charts, d.opts.Manifest, d.bitcoinNodes())
	}
	if err != nil {
		return "", err
	}
	node := m.lightning(d.kc, d.ns, part.component(), part.Name)
	if err := m.fundNode(ctx, d.kc, d.ns, node); err != nil {
		return "", err
	}
	return node.pubKey(ctx)
}

// WHY: a dead cluster or bitcoind surfaces as whatever step came next, so both are probed before a component is blamed.
func (m *Manager) deployFailure(ctx context.Context, d *deployment, component string, err error) error {
	kc, ns, bitcoind := d.kc, d.ns, d.bitcoind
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
	if m.networkLost(ctx, kc, ns, d.network) {
		return fmt.Errorf("%w: its name server %s stopped or restarted while %s started: %w", ErrLabFault, labDNS, component, err)
	}
	isWallet := slices.Contains(WalletVariants(), WalletVariant(component))
	if component == clnNode || component == lndNode || isWallet {
		if m.bitcoindFailed(ctx, kc, ns, bitcoind, err) {
			return &DeployError{Component: "bitcoind", Err: err}
		}
	}
	if isWallet && !m.nodeAnswers(ctx, m.lightning(kc, ns, d.usedSoftware(), d.uses)) {
		return &DeployError{Component: d.usedSoftware(), Err: fmt.Errorf("%s stopped answering: %w", d.uses, err)}
	}
	var channelErr *DeployError
	if !errors.As(err, &channelErr) {
		return &DeployError{Component: component, Err: err}
	}
	nodes := d.withAdding()
	if shop, software, ok := m.shop(kc, ns, nodes); ok && !m.nodeAnswers(ctx, shop) {
		return &DeployError{Component: software, Err: fmt.Errorf("%s stopped answering: %w", shop.label(), err)}
	}
	for _, node := range nodes.all(RoleWalletNode) {
		if !m.nodeAnswers(ctx, m.lightning(kc, ns, node.component, node.name)) {
			return &DeployError{Component: node.component, Err: fmt.Errorf("%s stopped answering: %w", node.name, err)}
		}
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

func (m *Manager) nodeAnswers(ctx context.Context, node lightningNode) bool {
	return answers(ctx, func(ctx context.Context) error {
		_, err := node.pubKey(ctx)
		return err
	})
}

func answers(ctx context.Context, probe func(context.Context) error) bool {
	ctx, cancel := context.WithTimeout(ctx, probeTimeout)
	defer cancel()
	return probe(ctx) == nil
}

func (m *Manager) installCLNPair(ctx context.Context, kc, ns string, charts labCharts, manifest versions.Manifest, peers []string) error {
	var (
		wg       sync.WaitGroup
		aliceErr error
		bobErr   error
	)
	wg.Add(2)
	go func() {
		defer wg.Done()
		aliceErr = m.installCLN(ctx, kc, ns, charts, clnAliceNode, "alice", RoleShopNode, manifest, slices.Concat(peers, []string{clnBobNode}))
	}()
	go func() {
		defer wg.Done()
		bobErr = m.installCLN(ctx, kc, ns, charts, clnBobNode, "bob", RoleShopNode, manifest, slices.Concat(peers, []string{clnAliceNode}))
	}()
	wg.Wait()
	return errors.Join(aliceErr, bobErr)
}

func (m *Manager) installBitcoind(ctx context.Context, kc, ns string, charts labCharts, manifest versions.Manifest) error {
	comp, ok := manifest.Components["bitcoind"]
	if !ok {
		return fmt.Errorf("install bitcoind: component missing from manifest")
	}
	args := m.partArgs(kc, ns, "bitcoind", charts, "bitcoind",
		"--set-string", "image.repository="+comp.Repository,
		"--set-string", "image.tag="+comp.Tag,
		"--set-string", "image.digest="+comp.Digest,
	)
	if err := m.installRelease(ctx, kc, ns, "bitcoind", args); err != nil {
		return fmt.Errorf("helm install bitcoind: %w", err)
	}
	return nil
}

func (m *Manager) installCLN(ctx context.Context, kc, ns string, charts labCharts, nodeName, alias string, role Role, manifest versions.Manifest, peers []string) error {
	clnComp, ok := manifest.Components["cln"]
	if !ok {
		return fmt.Errorf("install %s: cln component missing from manifest", nodeName)
	}
	node, err := ownBitcoind(manifest, peers)
	if err != nil {
		return fmt.Errorf("install %s: %w", nodeName, err)
	}
	args := m.partArgs(kc, ns, nodeName, charts, "cln",
		"--set-string", "nodeName="+nodeName,
		"--set-string", "alias="+alias,
		"--set-string", "role="+string(role),
		"--set-string", "image.repository="+clnComp.Repository,
		"--set-string", "image.tag="+clnComp.Tag,
		"--set-string", "image.digest="+clnComp.Digest,
	)
	if err := m.installRelease(ctx, kc, ns, nodeName, append(args, node...)); err != nil {
		return fmt.Errorf("helm install %s: %w", nodeName, err)
	}
	return nil
}

func ownBitcoind(manifest versions.Manifest, peers []string) ([]string, error) {
	comp, ok := manifest.Components["bitcoind"]
	if !ok {
		return nil, errors.New("bitcoind component missing from manifest")
	}
	return []string{"--set-string", "bitcoind.image=" + comp.Image(), "--set-string", "bitcoind.peers={" + strings.Join(peers, ",") + "}"}, nil
}

func (d *deployment) bitcoinNodes() []string {
	nodes := []string{"bitcoind"}
	for _, role := range []Role{RoleShopNode, RoleWalletNode} {
		for _, node := range d.present.all(role) {
			releases, _ := partReleases(role, node.name)
			nodes = append(nodes, releases...)
		}
	}
	return nodes
}

// withAdding lists the parts there and the one that is being added.
func (d *deployment) withAdding() members {
	return append(slices.Clone(d.present), member{name: d.adding.Name, component: d.adding.component(), role: d.adding.Role})
}

// usedSoftware is what the part that the new one uses runs.
func (d *deployment) usedSoftware() string {
	used, _ := d.present.named(d.uses)
	return used.component
}

func (m *Manager) installRelay(ctx context.Context, kc, ns, runID string, charts labCharts, name string, opts UpOptions) error {
	compKey := string(opts.Relay)
	comp, ok := opts.Manifest.Components[compKey]
	if !ok {
		return fmt.Errorf("install %s: component %q missing from manifest", name, compKey)
	}
	local := opts.Parts.local()
	if local != nil {
		comp = local.bridge
	}
	args := m.partArgs(kc, ns, name, charts, "nostr-relay",
		"--set-string", "name="+name,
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
	err := m.installRelease(ctx, kc, ns, name, args)
	if local != nil {
		if err == nil {
			opts.link.tunnel, err = openTunnel(ctx, name, local.Local, opts.link.owner, func() forwarder { return m.forwarder(kc, ns) })
		}
		if err != nil && !errors.Is(err, ErrLabFault) && ctx.Err() == nil {
			err = fmt.Errorf("%w: bridge to %s: %w", ErrLabFault, local.Local, err)
		}
	}
	if err == nil {
		return nil
	}
	for _, part := range opts.Parts.Outside() {
		if !errors.Is(err, ErrLabFault) && m.runsUnready(ctx, kc, ns, name) {
			err = fmt.Errorf("%s runs, but never answered on %s: %w", name, part.readiness(), err)
		}
		return fmt.Errorf("start %s: %w", name, err)
	}
	return fmt.Errorf("helm install %s: %w", name, err)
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
