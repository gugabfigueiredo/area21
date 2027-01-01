package lab

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/gugabfigueiredo/area21/internal/bridge"
	"github.com/gugabfigueiredo/area21/internal/hostile"
	"github.com/gugabfigueiredo/area21/versions"
)

const (
	relayVariantLabel = "area21.dev/relay-variant"
	nameLabel         = "app.kubernetes.io/name"
	componentLabel    = "app.kubernetes.io/component"
	usesLabel         = "area21.dev/uses"
	roleLabel         = "area21.dev/role"
	walletRelaysEnv   = "RELAY"
	clnAliceNode      = "cln-alice"
	clnBobNode        = "cln-bob"
	relayPort         = 7777
	requireAuthEnv    = "A21_RELAY_REQUIRE_AUTH"
	removeTimeout     = 2 * time.Minute
	ownerCheckEvery   = 5 * time.Second
)

var (
	// ErrPartNotFound reports a part that is not in the lab.
	ErrPartNotFound = errors.New("no such part in the lab")
	// ErrForeign reports something in the lab that uses the name of an area21 part.
	ErrForeign = errors.New("in the way and not made by area21")
	// ErrPartHeld reports a part that another a21 command connects to this machine.
	ErrPartHeld = errors.New("part is held by the a21 command that connects it")
)

// AddOptions configures one part to add to a running lab. Part is a name or reference as NewParts takes it.
// Name gives a node, relay, wallet or app an address of its own. Relays names the relays a wallet uses; the only relay when empty.
// Node is the Lightning node behind a wallet or zap service, and Wallet the wallet of an app; the only one when empty.
// InFrontOf is the relay that HostileRelay hides, the only one when empty. Steps is a steps file in YAML for HostileRelay or AppPart.
// Hold is how long WaitingShop waits before it takes the money of a payment.
type AddOptions struct {
	Part          string
	Name          string
	Relays        []string
	Node          string
	Wallet        string
	InFrontOf     string
	Steps         []byte
	Hold          time.Duration
	RequireAuth   bool
	KeepOnFailure bool
	Manifest      versions.Manifest
	ChartsFS      fs.FS
}

// RemoveOptions configures the removal of one part. Force removes a part that runs on this machine.
type RemoveOptions struct {
	Force bool
}

// Removal reports what was removed and which running parts were using it.
type Removal struct {
	Part        string
	Role        Role
	UsedBy      []string
	Replaceable bool
}

type member struct {
	name        string
	component   string
	role        Role
	image       string
	owner       string
	local       bool
	requireAuth bool
	relays      []string
	uses        string
	stopped     bool
	keepsData   bool
	scratchData bool
}

type members []member

func (ms members) names() []string {
	var out []string
	for _, m := range ms {
		out = append(out, m.name)
	}
	return out
}

func (ms members) labels() []string {
	var out []string
	for _, m := range ms {
		label := m.name
		if m.component != m.name {
			label += "(" + m.component + ")"
		}
		if m.stopped {
			label += ":stopped"
		}
		out = append(out, label)
	}
	return out
}

func (ms members) named(name string) (member, bool) {
	i := slices.IndexFunc(ms, func(m member) bool { return m.name == name })
	if i < 0 {
		return member{}, false
	}
	return ms[i], true
}

func (ms members) relays() members { return ms.all(RoleRelay) }

func (ms members) all(role Role) members {
	return slices.DeleteFunc(slices.Clone(ms), func(m member) bool { return m.role != role })
}

func (ms members) filling(role Role) (member, bool) {
	i := slices.IndexFunc(ms, func(m member) bool { return m.role == role })
	if i < 0 {
		return member{}, false
	}
	return ms[i], true
}

// usersOf names the parts that use one member. A payer names the relays of a zap, so the zap service uses none by itself.
func (ms members) usersOf(used member) []string {
	if used.role == RoleRelay {
		return ms.usingRelay(used.name)
	}
	var out []string
	for _, m := range ms {
		role, one := usedRole(m.part())
		if slices.Contains(m.part().Needs, used.role) && (!one || role != used.role || m.uses == used.name) {
			out = append(out, m.name)
		}
	}
	return out
}

// part is what a21 knows about parts like this one.
func (m member) part() Part {
	for _, spec := range knownSpecs() {
		if spec.component() == m.component && (m.role == "" || spec.Role == m.role) {
			spec.Name, spec.Component = m.name, m.component
			return spec
		}
	}
	return Part{Name: m.name, Component: m.component, Role: m.role}
}

// usedRole tells of which role a part uses exactly one part, by its name.
func usedRole(p Part) (Role, bool) {
	switch p.Role {
	case RoleZap, RoleWallet:
		return RoleWalletNode, true
	case RoleApp:
		return RoleWallet, true
	}
	return "", false
}

func (ms members) usingRelay(name string) []string {
	var out []string
	for _, m := range ms {
		if slices.Contains(m.relays, RelayURL(name)) || slices.Contains(m.relays, shortRelayURL(name)) {
			out = append(out, m.name)
		}
	}
	return out
}

// notUsedBy tells for each part whether its trouble cannot be that of an app: other apps, and wallets, nodes and relays that it
// does not use. It is empty when the app is not there, because then nothing is known.
func (ms members) notUsedBy(app string) map[string]bool {
	user, ok := ms.named(app)
	if !ok || user.role != RoleApp {
		return nil
	}
	used := []string{user.name}
	for i := 0; i < len(used); i++ {
		m, _ := ms.named(used[i])
		for _, other := range ms {
			if (other.name == m.uses || slices.Contains(ms.usingRelay(other.name), m.name)) && !slices.Contains(used, other.name) {
				used = append(used, other.name)
			}
		}
	}
	out := map[string]bool{}
	for _, m := range ms {
		out[m.name] = slices.Contains(named, m.role) && !slices.Contains(used, m.name)
	}
	return out
}

func shortRelayURL(name string) string { return fmt.Sprintf("ws://%s:%d", name, relayPort) }

func relayURLs(names []string) []string {
	var out []string
	for _, name := range names {
		out = append(out, RelayURL(name))
	}
	return out
}

func replaceable(role Role) bool { return role == RoleRelay }

// Add deploys one part into a running lab. The Env it returns describes that part alone.
func (m *Manager) Add(ctx context.Context, namespace string, opts AddOptions) (Env, error) {
	part, err := findPart(opts.Part)
	if err != nil {
		return Env{}, err
	}
	if part, err = part.called(opts.Name); err != nil {
		return Env{}, err
	}
	steps, err := readSteps(part, opts)
	if err != nil {
		return Env{}, err
	}
	kc, ns, err := m.labTarget(namespace)
	if err != nil {
		return Env{}, err
	}
	unlock, err := m.lockLab(ctx, ns)
	if err != nil {
		return Env{}, err
	}
	defer unlock()

	namespaceItem, err := m.managedNamespace(ctx, kc, ns)
	if err != nil {
		return Env{}, err
	}
	present, err := m.labMembers(ctx, kc, ns)
	if err != nil {
		return Env{}, err
	}
	persistent := namespaceItem.Metadata.Labels[EphemeralLabel] != "true"
	if err := checkAddition(ns, present, part, persistent); err != nil {
		return Env{}, err
	}
	relays, err := chooseRelays(ns, present, part, opts)
	if err != nil {
		return Env{}, err
	}
	used, err := chooseUsed(ns, present, part, opts)
	if err != nil {
		return Env{}, err
	}
	if part.component() == HostileRelay {
		if part.Outside, err = hostilePart(part.Name, relays[0], steps.hostile); err != nil {
			return Env{}, err
		}
	}
	if err := checkLogin(ns, present, part, relays, opts.RequireAuth); err != nil {
		return Env{}, err
	}
	server, err := m.checkNetwork(ctx, kc, ns, present)
	if err != nil {
		return Env{}, err
	}
	up := UpOptions{Parts: Parts{part}, RequireAuth: opts.RequireAuth, Manifest: opts.Manifest, ChartsFS: opts.ChartsFS}
	switch part.Role {
	case RoleRelay:
		up.Relay = RelayVariant(part.component())
	case RoleWallet:
		up.Wallet = WalletVariant(part.component())
	}
	if up, err = m.prepareOutsideParts(ctx, kc, up); err != nil {
		return Env{}, err
	}
	if part.Role == RoleApp {
		if up, err = m.prepareApp(ctx, kc, ns, part.Name, used, up, steps.app); err != nil {
			return Env{}, err
		}
	}
	if part.Role == RoleShop {
		if up, err = m.prepareWaitingShop(ctx, kc, up, opts.Hold); err != nil {
			return Env{}, err
		}
	}
	if up.Parts.local() != nil {
		up.link = &localLink{relay: part.Name, owner: up.Parts.local().owner}
	}
	d := &deployment{kc: kc, ns: ns, runID: strings.TrimPrefix(ns, NamespacePrefix), opts: up, relays: relays, uses: used.name, present: present, charts: labCharts{dns: server}}
	d.network = m.runningInstance(ctx, kc, ns, labDNS)
	if component, err := m.readRunning(ctx, d, present, part); err != nil {
		return Env{}, fmt.Errorf("add %s: %w", part.Name, d.blame(m.deployFailure(ctx, d, component, err)))
	}
	if err := m.clearLeftovers(ctx, kc, ns, part.Role, part.Name); err != nil {
		return Env{}, fmt.Errorf("add %s: %w", part.Name, err)
	}
	if err := m.deployParts(ctx, d); err != nil {
		up.link.close()
		return Env{}, m.handlePartialAddFailure(ctx, d, part, opts.KeepOnFailure, err)
	}

	env := Env{
		RunID: d.runID, Namespace: ns, Parts: up.Parts, Relay: up.Relay, Wallet: up.Wallet,
		Kubeconfig: kc, Context: m.opts.Context, Manifest: d.opts.Manifest, Credentials: d.creds,
		CreatedAt: m.opts.Now(), Persistent: persistent, link: up.link,
	}
	if part.Role == RoleRelay {
		env.Endpoints.NostrRelayIngress = relayIngress(part.Name, d.runID)
	}
	return env, nil
}

// Remove deletes one part of a running lab with its data. The other parts keep running.
func (m *Manager) Remove(ctx context.Context, namespace, name string, opts RemoveOptions) (Removal, error) {
	var out Removal
	err := m.withPart(ctx, namespace, name, func(kc, ns string, present members, part member) error {
		if part.local && !opts.Force {
			return fmt.Errorf("%w: press Ctrl-C there to remove %s, or pass --force when that command is gone", ErrPartHeld, part.name)
		}
		if err := m.uninstall(ctx, kc, ns, part.role, part.name); err != nil {
			if ctx.Err() != nil {
				return fmt.Errorf("remove %s: interrupted, so it may be gone or still ending: %w", part.name, ctx.Err())
			}
			return fmt.Errorf("remove %s: %w", part.name, err)
		}
		out = Removal{Part: part.name, Role: part.role, UsedBy: present.usersOf(part), Replaceable: replaceable(part.role)}
		return nil
	})
	return out, err
}

func (m *Manager) withPart(ctx context.Context, namespace, name string, change func(kc, ns string, present members, part member) error) error {
	kc, ns, err := m.labTarget(namespace)
	if err != nil {
		return err
	}
	unlock, err := m.lockLab(ctx, ns)
	if err != nil {
		return err
	}
	defer unlock()

	if err := m.requireManagedNamespace(ctx, kc, ns); err != nil {
		return err
	}
	present, err := m.labMembers(ctx, kc, ns)
	if err != nil {
		return err
	}
	name = strings.TrimSpace(name)
	part, ok := present.named(name)
	if !ok {
		return fmt.Errorf("%w: %q (%s has: %s)", ErrPartNotFound, name, ns, describeMembers(present))
	}
	return change(kc, ns, present, part)
}

func (m *Manager) labTarget(namespace string) (kc, ns string, err error) {
	if ns, err = validateManagedNamespace(namespace); err != nil {
		return "", "", err
	}
	if ns == ObservabilityNamespace {
		return "", "", fmt.Errorf("%w: %s is the observability stack, not a lab", ErrUnmanagedTarget, ns)
	}
	kc, err = ValidateKubeconfig(m.opts.Kubeconfig)
	return kc, ns, err
}

func (m *Manager) lockLab(ctx context.Context, ns string) (func(), error) {
	return takeLock(ctx, ns, func() {
		m.opts.Notice("waiting for another a21 command that is changing " + ns)
	})
}

func (p Part) called(name string) (Part, error) {
	if name = strings.TrimSpace(name); name == "" || name == p.Name {
		return p, nil
	}
	switch {
	case !slices.Contains(named, p.Role):
		return Part{}, fmt.Errorf("%w: only a wallet's node, a relay, a wallet or an app can have a name of its own, %s keeps its name", ErrInvalidParts, p.Name)
	case !addressPattern.MatchString(name):
		return Part{}, fmt.Errorf("%w: name %q must start with a letter and have only lowercase letters, digits and dashes, at most 40 in all", ErrInvalidParts, name)
	case isReservedPartName(name) && (p.Role != RoleRelay || !slices.Contains(relayVariants, RelayVariant(name))), p.Role == RoleApp && isWalletGrant(name):
		return Part{}, fmt.Errorf("%w: name %q is taken by area21", ErrInvalidParts, name)
	}
	p.Name, p.Component = name, p.component()
	return p, nil
}

// isWalletGrant tells that every wallet has a connection of this name which is not for an app.
func isWalletGrant(name string) bool {
	return name != AppPart && slices.ContainsFunc(walletGrants, func(g walletGrant) bool { return g.name == name })
}

func checkAddition(ns string, present members, part Part, persistent bool) error {
	if _, taken := present.named(part.Name); taken {
		if slices.Contains(named, part.Role) {
			return fmt.Errorf("%w: %s is already in %s; choose another name with --name, or remove it first if an interrupted command left it half set up", ErrInvalidParts, part.Name, ns)
		}
		return fmt.Errorf("%w: %s is already in %s; if an interrupted command left it half set up, remove it first", ErrInvalidParts, part.Name, ns)
	}
	if other, taken := present.filling(part.Role); taken && !slices.Contains(named, part.Role) {
		return fmt.Errorf("%w: %s already fills the %s role in %s; remove it first", ErrInvalidParts, other.name, part.Role, ns)
	}
	if missing := missingRoles(present, part); len(missing) > 0 {
		return fmt.Errorf("%w: %s needs %s, which %s does not have; add it first", ErrInvalidParts, part.Name, strings.Join(missing, " and "), ns)
	}
	if err := checkRunning(ns, present, "add "+part.Name, slices.Concat(sharedNeeds(part), channelPeers(part.Role))); err != nil {
		return err
	}
	if err := checkSeller(ns, present, part); err != nil {
		return err
	}
	if replaceable(part.Role) {
		return checkLocalLab(part, persistent)
	}
	if users := present.usersOf(member{name: part.Name, role: part.Role}); len(users) > 0 {
		return fmt.Errorf("%w: %s in %s still depend on the %s that was removed and cannot use a new one; remove them first", ErrInvalidParts, strings.Join(users, " and "), ns, part.Name)
	}
	return nil
}

func checkLocalLab(part Part, persistent bool) error {
	if persistent && part.Outside != nil && part.Outside.Local != "" {
		return fmt.Errorf("%w: %s runs on this machine, so it cannot join a persistent lab", ErrInvalidPart, part.Name)
	}
	return nil
}

func chooseRelays(ns string, present members, part Part, opts AddOptions) ([]string, error) {
	asked := opts.Relays
	if part.component() == HostileRelay && len(asked) == 0 {
		return chooseHidden(ns, present, part, opts.InFrontOf)
	}
	if part.Role != RoleWallet {
		if len(asked) > 0 {
			return nil, fmt.Errorf("%w: --relay is for wallets, %s is not told which relays to use", ErrInvalidRelayOption, part.Name)
		}
		return nil, nil
	}
	relays := present.relays()
	if len(asked) == 0 && len(relays) > 1 {
		return nil, fmt.Errorf("%w: %s has several relays; say which ones %s uses with --relay (one or more of %s)", ErrInvalidRelayOption, ns, part.Name, strings.Join(relays.names(), ","))
	}
	if len(asked) == 0 {
		return relays.names(), nil
	}
	var chosen []string
	for _, name := range asked {
		name = strings.TrimSpace(name)
		if _, ok := relays.named(name); !ok {
			return nil, fmt.Errorf("%w: %s has no relay called %q (it has: %s)", ErrInvalidRelayOption, ns, name, strings.Join(relays.names(), ", "))
		}
		if slices.Contains(chosen, name) {
			return nil, fmt.Errorf("%w: relay %s is listed twice", ErrInvalidRelayOption, name)
		}
		chosen = append(chosen, name)
	}
	return chosen, nil
}

// chooseUsed finds the node behind a wallet or zap service, or the wallet of an app.
func chooseUsed(ns string, present members, part Part, opts AddOptions) (member, error) {
	role, one := usedRole(part)
	for _, asked := range []struct {
		flag, name, users string
		role              Role
	}{
		{"--node", opts.Node, "wallets and the zap service", RoleWalletNode},
		{"--wallet", opts.Wallet, "apps", RoleWallet},
	} {
		if asked.name != "" && role != asked.role {
			return member{}, fmt.Errorf("%w: %s is for %s, not for %s", ErrInvalidParts, asked.flag, asked.users, part.Name)
		}
	}
	if !one {
		return member{}, nil
	}
	flag, name := "--node", strings.TrimSpace(opts.Node)
	if role == RoleWallet {
		flag, name = "--wallet", strings.TrimSpace(opts.Wallet)
	}
	candidates := present.all(role)
	used, found := candidates.named(name)
	switch {
	case name != "" && !found:
		return member{}, fmt.Errorf("%w: %s has no %s called %q (it has: %s)", ErrInvalidParts, ns, role, name, strings.Join(candidates.names(), ", "))
	case name == "" && len(candidates) > 1:
		return member{}, fmt.Errorf("%w: %s has several parts that %s can use; name one with %s (one of %s)", ErrInvalidParts, ns, part.Name, flag, strings.Join(candidates.names(), ", "))
	case name == "":
		used = candidates[0]
	}
	if part.Role == RoleZap && used.component != lndNode {
		return member{}, fmt.Errorf("%w: %s works with lnd only, and %s is %s; name an lnd with --node", ErrInvalidParts, part.Name, used.name, used.component)
	}
	if used.stopped {
		return member{}, fmt.Errorf("%w: cannot add %s while %s in %s is stopped; start it first", ErrPartStopped, part.Name, used.name, ns)
	}
	return used, nil
}

func checkLogin(ns string, present members, part Part, relays []string, requireAuth bool) error {
	if requireAuth && part.component() != string(RelayKhatru) {
		return fmt.Errorf("%w: --require-auth is only supported with khatru, got %s", ErrInvalidRelayOption, part.component())
	}
	if users := present.usingRelay(part.Name); requireAuth && len(users) > 0 {
		return fmt.Errorf("%w: --require-auth does not work with %s: it cannot log in to a relay", ErrInvalidRelayOption, strings.Join(users, " and "))
	}
	for _, name := range relays {
		if relay, ok := present.named(name); ok && relay.requireAuth {
			return fmt.Errorf("%w: %s cannot log in to %s, which was added with --require-auth", ErrInvalidRelayOption, part.Name, name)
		}
	}
	_, hasZap := present.filling(RoleZap)
	open := slices.ContainsFunc(present.relays(), func(m member) bool { return !m.requireAuth })
	if !open && (part.Role == RoleZap || hasZap && requireAuth) {
		return fmt.Errorf("%w: %s cannot log in to a relay, and %s would have no relay without --require-auth", ErrInvalidRelayOption, zapNode, ns)
	}
	return nil
}

func (m *Manager) readRunning(ctx context.Context, d *deployment, present members, adding Part) (component string, err error) {
	if chain, ok := present.filling(RoleChain); ok {
		d.bitcoind = m.runningInstance(ctx, d.kc, d.ns, "bitcoind")
		d.opts.Manifest.Components = maps.Clone(d.opts.Manifest.Components)
		if d.opts.Manifest.Components == nil {
			d.opts.Manifest.Components = map[string]versions.Component{}
		}
		d.opts.Manifest.Components["bitcoind"] = parseImage(chain.image)
	}
	if slices.Contains(adding.Needs, RoleChain) {
		if err := m.reviveBitcoind(ctx, d.kc, d.ns); err != nil {
			return "bitcoind", err
		}
	}
	if shop, software, ok := m.shop(d.kc, d.ns, present); ok && adding.Role == RoleWalletNode {
		pub, err := shop.pubKey(ctx)
		if err != nil {
			return software, fmt.Errorf("read the running %s: %w", software, err)
		}
		d.shopPub = pub
	}
	if slices.Contains(adding.Needs, RoleWalletNode) && d.usedSoftware() == lndNode {
		cert, err := m.lndFile(ctx, d.kc, d.ns, d.uses, lndTLSCertPath)
		if err != nil {
			return lndNode, fmt.Errorf("read the running %s: %w", d.uses, err)
		}
		d.creds.LNDTLSCert = string(cert)
	}
	return "", nil
}

func (m *Manager) reviveBitcoind(ctx context.Context, kc, ns string) error {
	height, err := m.blockCount(ctx, kc, ns)
	if err != nil {
		return err
	}
	if height < initialBlocks {
		return fmt.Errorf("the running bitcoind lost its chain (%d blocks, a lab starts with %d); remove it and the parts that use it, then add them again", height, initialBlocks)
	}
	return m.ensureDescriptorWallet(ctx, kc, ns)
}

func (d *deployment) blame(err error) error {
	var deployErr *DeployError
	if errors.As(err, &deployErr) {
		deployErr.Manifest = d.opts.Manifest
	}
	return err
}

func (m *Manager) handlePartialAddFailure(ctx context.Context, d *deployment, part Part, keep bool, cause error) error {
	cause = d.blame(cause)
	base := context.WithoutCancel(ctx)
	diagCtx, diagCancel := context.WithTimeout(base, 30*time.Second)
	defer diagCancel()
	diag := m.collectDiagnostics(diagCtx, d.kc, d.ns)
	if d.charts.dns == "" {
		return fmt.Errorf("add %s: %w (%s was not started; the next add starts the network of %s again)\n\n%s", part.Name, cause, part.Name, d.ns, diag)
	}
	if keep {
		return fmt.Errorf("add %s: %w\n\n%s", part.Name, cause, diag)
	}
	cleanCtx, cleanCancel := context.WithTimeout(base, removeTimeout)
	defer cleanCancel()
	if err := m.uninstall(cleanCtx, d.kc, d.ns, part.Role, part.Name); err != nil {
		return fmt.Errorf("add %s: %w (cleanup failed: %v)\n\n%s", part.Name, cause, err, diag)
	}
	return fmt.Errorf("add %s: %w (%s was removed again, the other parts of %s were left alone)\n\n%s", part.Name, cause, part.Name, d.ns, diag)
}

// AwaitLoss blocks until the lab no longer has the relay that env connects to this machine, or until ctx ends.
func (m *Manager) AwaitLoss(ctx context.Context, env *Env) bool {
	if env.link == nil || env.link.tunnel == nil {
		<-ctx.Done()
		return false
	}
	for {
		select {
		case <-ctx.Done():
			return false
		case <-env.link.tunnel.gone:
			return true
		case <-time.After(m.ownerPoll):
		}
		if held, err := m.holds(ctx, env); err == nil && !held {
			return true
		}
	}
}

// Release ends the connection to a program on this machine and takes down what it was started with:
// the lab when Up made it, the relay when Add did. It changes nothing and returns false when that relay is gone or another took its name.
func (m *Manager) Release(ctx context.Context, env *Env) (bool, error) {
	_ = env.Close()
	if env.link == nil {
		return false, nil
	}
	unlock, err := m.lockLab(ctx, env.Namespace)
	if err != nil {
		return false, err
	}
	defer unlock()
	held, err := m.holds(ctx, env)
	if err != nil || !held {
		return false, err
	}
	if env.link.wholeLab {
		return true, m.deleteNamespace(ctx, env.Kubeconfig, env.Namespace, false)
	}
	return true, m.uninstall(ctx, env.Kubeconfig, env.Namespace, RoleRelay, env.link.relay)
}

func (m *Manager) holds(ctx context.Context, env *Env) (bool, error) {
	present, err := m.labMembers(ctx, env.Kubeconfig, env.Namespace)
	if err != nil {
		return false, err
	}
	relay, ok := present.named(env.link.relay)
	return ok && relay.owner == env.link.owner, nil
}

func partReleases(role Role, name string) (releases, secrets []string) {
	switch role {
	case RoleChain:
		return []string{"bitcoind"}, nil
	case RoleShopNode:
		if name != clnNode {
			return []string{name}, nil
		}
		return []string{clnAliceNode, clnBobNode}, nil
	case RoleWalletNode:
		return []string{name}, nil
	case RoleRelay:
		return []string{name}, nil
	case RoleZap:
		return []string{zapNode}, []string{zapSecretName}
	case RoleWallet:
		return []string{name}, []string{name + secretsSuffix, name + connectionsSuffix}
	case RoleShop, RoleApp:
		return []string{name}, []string{name + secretsSuffix}
	}
	return nil, nil
}

// WHY: a role looks free when its Deployment was deleted with kubectl, but helm still has the release and refuses or half repairs a new one.
func (m *Manager) clearLeftovers(ctx context.Context, kc, ns string, role Role, name string) error {
	releases, _ := partReleases(role, name)
	if err := m.refuseForeign(ctx, kc, ns, "deployments", releases); err != nil {
		return err
	}
	out, err := m.runner.Run(ctx, "helm", m.helmTarget(kc, ns, "list", "--all", "--filter", "^("+strings.Join(releases, "|")+")$", "--short")...)
	if err != nil {
		return fmt.Errorf("look for helm releases: %w", err)
	}
	for _, release := range strings.Fields(string(out)) {
		manifest, err := m.runner.Run(ctx, "helm", m.helmTarget(kc, ns, "get", "manifest", release)...)
		if err != nil {
			return fmt.Errorf("read helm release %s: %w", release, err)
		}
		if !strings.Contains(string(manifest), ManagedByLabel+": "+ManagedByValue) {
			return fmt.Errorf("%w: helm release %s in %s; remove it or use another lab", ErrForeign, release, ns)
		}
	}
	if err := m.uninstall(ctx, kc, ns, role, name); err != nil {
		return err
	}
	if err := m.refuseForeign(ctx, kc, ns, "services", releases); err != nil {
		return err
	}
	var claims []string
	for _, release := range releases {
		claims = append(claims, release+"-data")
		if role == RoleShopNode || role == RoleWalletNode {
			claims = append(claims, release+"-bitcoin")
		}
	}
	return m.refuseForeign(ctx, kc, ns, "persistentvolumeclaims", claims)
}

func (m *Manager) refuseForeign(ctx context.Context, kc, ns, kind string, names []string) error {
	args := append([]string{"-n", ns, "get", kind, "--ignore-not-found=true", "-o", "name"}, names...)
	out, err := m.runner.Run(ctx, "kubectl", m.kubectlArgs(kc, args...)...)
	if err != nil {
		return fmt.Errorf("look for %s: %w", kind, err)
	}
	if found := strings.Fields(string(out)); len(found) > 0 {
		return fmt.Errorf("%w: %s in %s; remove it or use another lab", ErrForeign, strings.Join(found, " and "), ns)
	}
	return nil
}

func (m *Manager) helmTarget(kc, ns string, args ...string) []string {
	args = append(args, "--kubeconfig", kc, "--namespace", ns)
	if m.opts.Context != "" {
		args = append(args, "--kube-context", m.opts.Context)
	}
	return args
}

func (m *Manager) uninstall(ctx context.Context, kc, ns string, role Role, name string) error {
	releases, secrets := partReleases(role, name)
	args := append([]string{"uninstall"}, releases...)
	args = append(args, "--ignore-not-found", "--wait", "--timeout", removeTimeout.String())
	if _, err := m.runner.Run(ctx, "helm", m.helmTarget(kc, ns, args...)...); err != nil {
		return fmt.Errorf("helm uninstall %s: %w", strings.Join(releases, " "), err)
	}
	for _, secret := range secrets {
		if _, err := m.runner.Run(ctx, "kubectl", m.kubectlArgs(kc, "-n", ns, "delete", "secret", "-l", ManagedByLabel+"="+ManagedByValue, "--field-selector", "metadata.name="+secret, "--ignore-not-found=true")...); err != nil {
			return fmt.Errorf("delete secret %s: %w", secret, err)
		}
	}
	return m.waitPodsGone(ctx, kc, ns, releases)
}

func (m *Manager) waitPodsGone(ctx context.Context, kc, ns string, releases []string) error {
	selector := nameLabel + " in (" + strings.Join(releases, ",") + ")"
	if _, err := m.runner.Run(ctx, "kubectl", m.kubectlArgs(kc, "-n", ns, "wait", "--for=delete", "pod", "-l", selector, "--timeout="+removeTimeout.String())...); err != nil {
		return fmt.Errorf("wait for the pods of %s to end: %w", strings.Join(releases, " "), err)
	}
	return nil
}

func (m *Manager) labMembers(ctx context.Context, kc, ns string) (members, error) {
	out, err := m.runner.Run(ctx, "kubectl", m.kubectlArgs(kc, "-n", ns, "get", "deployments", "-o", "json")...)
	if err != nil {
		return nil, fmt.Errorf("list the parts of %s: %w", ns, err)
	}
	byLab, err := decodeMembers(out)
	if err != nil {
		return nil, fmt.Errorf("decode the parts of %s: %w", ns, err)
	}
	return byLab[ns], nil
}

func (m *Manager) deploymentsOf(ctx context.Context, kc, ns string) ([]k8sDeployment, error) {
	out, err := m.runner.Run(ctx, "kubectl", m.kubectlArgs(kc, "-n", ns, "get", "deployments", "-o", "json")...)
	if err != nil {
		return nil, fmt.Errorf("list the parts of %s: %w", ns, err)
	}
	var list struct {
		Items []k8sDeployment `json:"items"`
	}
	if err := json.Unmarshal(out, &list); err != nil {
		return nil, fmt.Errorf("decode the parts of %s: %w", ns, err)
	}
	return list.Items, nil
}

func (m *Manager) partsByLab(ctx context.Context, kc string, labs int) (map[string]members, map[string]string, error) {
	if labs == 0 {
		return nil, nil, nil
	}
	out, err := m.runner.Run(ctx, "kubectl", m.kubectlArgs(kc, "get", "deployments", "--all-namespaces", "-o", "json")...)
	if err != nil {
		return nil, nil, fmt.Errorf("list parts: %w", err)
	}
	var list struct {
		Items []k8sDeployment `json:"items"`
	}
	if err := json.Unmarshal(out, &list); err != nil {
		return nil, nil, fmt.Errorf("decode parts: %w", err)
	}
	byLab, nameless := membersByLab(list.Items), map[string]string{}
	for ns := range byLab {
		nameless[ns] = NameServerMissing
	}
	for _, d := range list.Items {
		if d.Metadata.Name != labDNS {
			continue
		}
		delete(nameless, d.Metadata.Namespace)
		if d.Status.Ready == 0 {
			nameless[d.Metadata.Namespace] = NameServerDown
		}
	}
	return byLab, nameless, nil
}

func decodeMembers(raw []byte) (map[string]members, error) {
	var list struct {
		Items []k8sDeployment `json:"items"`
	}
	if err := json.Unmarshal(raw, &list); err != nil {
		return nil, err
	}
	return membersByLab(list.Items), nil
}

func membersByLab(deployments []k8sDeployment) map[string]members {
	byLab := map[string]members{}
	for _, item := range deployments {
		found, ok := item.member()
		ns := item.Metadata.Namespace
		if !ok {
			continue
		}
		if i := slices.IndexFunc(byLab[ns], func(m member) bool { return m.name == found.name }); i >= 0 {
			byLab[ns][i].stopped = byLab[ns][i].stopped || found.stopped
			continue
		}
		byLab[ns] = append(byLab[ns], found)
	}
	for _, ms := range byLab {
		ms.linkUnlabelled()
		ms.shareWalletRelays()
		slices.SortFunc(ms, func(a, b member) int {
			return cmp.Or(slices.Index(deployOrder, a.role)-slices.Index(deployOrder, b.role), strings.Compare(a.name, b.name))
		})
	}
	return byLab
}

// shareWalletRelays notes that an app uses the relays of the wallet whose connection it holds.
func (ms members) shareWalletRelays() {
	for i := range ms {
		if wallet, ok := ms.named(ms[i].uses); ok && ms[i].role == RoleApp {
			ms[i].relays = wallet.relays
		}
	}
}

// linkUnlabelled fills in what a part uses when an older a21 added it, which put no more than one of each in a lab, under its own name.
func (ms members) linkUnlabelled() {
	for i, m := range ms {
		role, one := usedRole(m.part())
		if !one || m.uses != "" {
			continue
		}
		for _, spec := range partSpecs() {
			if _, there := ms.named(spec.Name); spec.Role == role && (there || ms[i].uses == "") {
				ms[i].uses = spec.Name
			}
		}
	}
}

type k8sDeployment struct {
	Metadata struct {
		Name      string `json:"name"`
		Namespace string `json:"namespace"`
	} `json:"metadata"`
	Spec struct {
		Replicas *int `json:"replicas"`
		Template struct {
			Metadata struct {
				Labels map[string]string `json:"labels"`
			} `json:"metadata"`
			Spec struct {
				Containers []struct {
					Image string `json:"image"`
					Env   []struct {
						Name  string `json:"name"`
						Value string `json:"value"`
					} `json:"env"`
				} `json:"containers"`
				Volumes []struct {
					Name  string    `json:"name"`
					Claim *struct{} `json:"persistentVolumeClaim"`
				} `json:"volumes"`
			} `json:"spec"`
		} `json:"template"`
	} `json:"spec"`
	Status struct {
		Ready int `json:"readyReplicas"`
	} `json:"status"`
}

func (d k8sDeployment) member() (member, bool) {
	var out member
	// WHY: helm sets managed-by=Helm on the Deployment itself and leaves the pod template alone https://helm.sh/docs/chart_best_practices/labels/
	labels := d.Spec.Template.Metadata.Labels
	if labels[ManagedByLabel] != ManagedByValue {
		return member{}, false
	}
	if variant := labels[relayVariantLabel]; variant != "" {
		out.role, out.name, out.component = RoleRelay, d.Metadata.Name, variant
	}
	for _, spec := range knownSpecs() {
		if spec.Role == RoleRelay {
			continue
		}
		place := Role(labels[roleLabel])
		if releases, _ := partReleases(spec.Role, spec.Name); slices.Contains(releases, d.Metadata.Name) && (spec.Component == "" || spec.standsIn(place)) {
			out.role, out.name, out.component = spec.Role, spec.Name, spec.component()
		}
		if slices.Contains(named, spec.Role) && labels[componentLabel] == spec.component() && spec.standsIn(place) {
			out.role, out.name, out.component = spec.Role, d.Metadata.Name, spec.component()
		}
	}
	out.uses = labels[usesLabel]
	if out.role == "" {
		return member{}, false
	}
	out.stopped = d.isStopped()
	for _, volume := range d.Spec.Template.Spec.Volumes {
		if volume.Name == "data" {
			out.keepsData, out.scratchData = volume.Claim != nil, volume.Claim == nil
		}
	}
	for _, c := range d.Spec.Template.Spec.Containers {
		out.image = c.Image
		out.local = strings.HasPrefix(c.Image, bridgeImageRepo+":")
		for _, env := range c.Env {
			if env.Name == bridge.OwnerEnv {
				out.owner = env.Value
			}
			if out.role == RoleWallet && env.Name == walletRelaysEnv {
				out.relays = strings.Split(env.Value, ",")
			}
			if out.component == HostileRelay && env.Name == hostile.UpstreamEnv {
				out.relays = []string{env.Value}
			}
			out.requireAuth = out.requireAuth || (env.Name == requireAuthEnv && env.Value == "true")
		}
	}
	return out, true
}

func describeMembers(ms members) string {
	if len(ms) == 0 {
		return "no parts"
	}
	return strings.Join(ms.names(), ", ")
}
