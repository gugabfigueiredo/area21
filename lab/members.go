package lab

import (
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
	"github.com/gugabfigueiredo/area21/versions"
)

const (
	relayVariantLabel = "area21.dev/relay-variant"
	nameLabel         = "app.kubernetes.io/name"
	relayNode         = "nostr-relay"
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
type AddOptions struct {
	Part          string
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
	role        Role
	image       string
	owner       string
	local       bool
	requireAuth bool
}

type members []member

func (ms members) names() []string {
	var out []string
	for _, m := range ms {
		out = append(out, m.name)
	}
	return out
}

func (ms members) filling(role Role) (member, bool) {
	i := slices.IndexFunc(ms, func(m member) bool { return m.role == role })
	if i < 0 {
		return member{}, false
	}
	return ms[i], true
}

func (ms members) needing(role Role) []string {
	var out []string
	for _, spec := range partSpecs() {
		if m, ok := ms.filling(spec.Role); ok && m.name == spec.Name && slices.Contains(spec.Needs, role) {
			out = append(out, m.name)
		}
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
	if err := checkAddition(ns, present, part, opts.RequireAuth, persistent); err != nil {
		return Env{}, err
	}
	up := UpOptions{Parts: Parts{part}, RequireAuth: opts.RequireAuth, Manifest: opts.Manifest, ChartsFS: opts.ChartsFS}
	switch part.Role {
	case RoleRelay:
		up.Relay = RelayVariant(part.Name)
	case RoleWallet:
		up.Wallet = WalletVariant(part.Name)
	}
	if up, err = m.prepareOutsideParts(ctx, kc, up); err != nil {
		return Env{}, err
	}
	if up.Parts.local() != nil {
		up.link = &localLink{owner: up.Parts.local().owner}
	}
	d := &deployment{kc: kc, ns: ns, runID: strings.TrimPrefix(ns, NamespacePrefix), opts: up}
	if component, err := m.readRunning(ctx, d, present, part); err != nil {
		return Env{}, fmt.Errorf("add %s: %w", part.Name, d.blame(m.deployFailure(ctx, kc, ns, d.bitcoind, component, err)))
	}
	if err := m.clearLeftovers(ctx, kc, ns, part.Role); err != nil {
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
		env.Endpoints.NostrRelayIngress = relayIngress(d.runID)
	}
	return env, nil
}

// Remove deletes one part of a running lab with its data. The other parts keep running.
func (m *Manager) Remove(ctx context.Context, namespace, name string, opts RemoveOptions) (Removal, error) {
	kc, ns, err := m.labTarget(namespace)
	if err != nil {
		return Removal{}, err
	}
	unlock, err := m.lockLab(ctx, ns)
	if err != nil {
		return Removal{}, err
	}
	defer unlock()

	if err := m.requireManagedNamespace(ctx, kc, ns); err != nil {
		return Removal{}, err
	}
	present, err := m.labMembers(ctx, kc, ns)
	if err != nil {
		return Removal{}, err
	}
	name = strings.TrimSpace(name)
	i := slices.IndexFunc(present, func(p member) bool { return p.name == name })
	if i < 0 {
		return Removal{}, fmt.Errorf("%w: %q (%s has: %s)", ErrPartNotFound, name, ns, describeMembers(present))
	}
	if present[i].local && !opts.Force {
		return Removal{}, fmt.Errorf("%w: press Ctrl-C there to remove %s, or pass --force when that command is gone", ErrPartHeld, name)
	}
	if err := m.uninstall(ctx, kc, ns, present[i].role); err != nil {
		if ctx.Err() != nil {
			return Removal{}, fmt.Errorf("remove %s: interrupted, so it may be gone or still ending: %w", name, ctx.Err())
		}
		return Removal{}, fmt.Errorf("remove %s: %w", name, err)
	}
	return Removal{Part: name, Role: present[i].role, UsedBy: present.needing(present[i].role), Replaceable: replaceable(present[i].role)}, nil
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

func checkAddition(ns string, present members, part Part, requireAuth, persistent bool) error {
	if other, taken := present.filling(part.Role); taken {
		if other.name == part.Name {
			return fmt.Errorf("%w: %s is already in %s; if an interrupted command left it half set up, remove it first", ErrInvalidParts, part.Name, ns)
		}
		return fmt.Errorf("%w: %s already fills the %s role in %s; remove it first", ErrInvalidParts, other.name, part.Role, ns)
	}
	var missing []string
	for _, need := range part.Needs {
		if _, ok := present.filling(need); !ok {
			missing = append(missing, describeRole(need))
		}
	}
	if len(missing) > 0 {
		return fmt.Errorf("%w: %s needs %s, which %s does not have; add it first", ErrInvalidParts, part.Name, strings.Join(missing, " and "), ns)
	}
	if users := present.needing(part.Role); len(users) > 0 && !replaceable(part.Role) {
		return fmt.Errorf("%w: %s in %s still depend on the %s that was removed and cannot use a new one; remove them first", ErrInvalidParts, strings.Join(users, " and "), ns, part.Name)
	}
	if persistent && part.Outside != nil && part.Outside.Local != "" {
		return fmt.Errorf("%w: %s runs on this machine, so it cannot join a persistent lab", ErrInvalidPart, part.Name)
	}
	return checkLogin(present, part, requireAuth)
}

func checkLogin(present members, part Part, requireAuth bool) error {
	users := present.needing(RoleRelay)
	if requireAuth && part.Name != string(RelayKhatru) {
		return fmt.Errorf("%w: --require-auth is only supported with khatru, got %s", ErrInvalidRelayOption, part.Name)
	}
	if requireAuth && len(users) > 0 {
		return fmt.Errorf("%w: --require-auth does not work with %s: they cannot log in to a relay", ErrInvalidRelayOption, strings.Join(users, " and "))
	}
	if relay, ok := present.filling(RoleRelay); ok && relay.requireAuth && slices.Contains(part.Needs, RoleRelay) {
		return fmt.Errorf("%w: %s cannot log in to %s, which was added with --require-auth", ErrInvalidRelayOption, part.Name, relay.name)
	}
	return nil
}

func (m *Manager) readRunning(ctx context.Context, d *deployment, present members, adding Part) (component string, err error) {
	d.running = map[Role]bool{}
	for _, p := range present {
		d.running[p.role] = true
	}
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
	if adding.Role == RoleLND && d.running[RoleCLN] {
		pub, err := m.clnPubKey(ctx, d.kc, d.ns, "cln-alice")
		if err != nil {
			return "cln", fmt.Errorf("read the running cln: %w", err)
		}
		d.creds.CLNAlicePubKey = pub
	}
	if slices.Contains(adding.Needs, RoleLND) {
		cert, err := m.lndFile(ctx, d.kc, d.ns, lndTLSCertPath)
		if err != nil {
			return lndNode, fmt.Errorf("read the running lnd: %w", err)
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
		return fmt.Errorf("the running bitcoind lost its chain (%d blocks, a lab starts with %d), as when its pod is replaced; remove it and the parts that use it, then add them again", height, initialBlocks)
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
	if keep {
		return fmt.Errorf("add %s: %w\n\n%s", part.Name, cause, diag)
	}
	cleanCtx, cleanCancel := context.WithTimeout(base, removeTimeout)
	defer cleanCancel()
	if err := m.uninstall(cleanCtx, d.kc, d.ns, part.Role); err != nil {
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
// the lab when Up made it, the relay when Add did. It changes nothing and returns false when the lab has another relay by now.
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
	return true, m.uninstall(ctx, env.Kubeconfig, env.Namespace, RoleRelay)
}

func (m *Manager) holds(ctx context.Context, env *Env) (bool, error) {
	present, err := m.labMembers(ctx, env.Kubeconfig, env.Namespace)
	if err != nil {
		return false, err
	}
	relay, ok := present.filling(RoleRelay)
	return ok && relay.owner == env.link.owner, nil
}

func roleReleases(role Role) (releases, secrets []string) {
	switch role {
	case RoleChain:
		return []string{"bitcoind"}, nil
	case RoleCLN:
		return []string{"cln-alice", "cln-bob"}, nil
	case RoleLND:
		return []string{lndNode}, nil
	case RoleRelay:
		return []string{relayNode}, nil
	case RoleZap:
		return []string{zapNode}, []string{zapSecretName}
	case RoleWallet:
		return []string{albyHubNode}, []string{albyHubSecretName}
	}
	return nil, nil
}

// WHY: a role looks free when its Deployment was deleted with kubectl, but helm still has the release and refuses or half repairs a new one.
func (m *Manager) clearLeftovers(ctx context.Context, kc, ns string, role Role) error {
	releases, _ := roleReleases(role)
	args := append([]string{"-n", ns, "get", "deployments", "--ignore-not-found=true", "-o", "name"}, releases...)
	out, err := m.runner.Run(ctx, "kubectl", m.kubectlArgs(kc, args...)...)
	if err != nil {
		return fmt.Errorf("look for deployments: %w", err)
	}
	if found := strings.Fields(string(out)); len(found) > 0 {
		return fmt.Errorf("%w: %s in %s; remove it or use another lab", ErrForeign, strings.Join(found, " and "), ns)
	}
	out, err = m.runner.Run(ctx, "helm", m.helmTarget(kc, ns, "list", "--all", "--filter", "^("+strings.Join(releases, "|")+")$", "--short")...)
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
	return m.uninstall(ctx, kc, ns, role)
}

func (m *Manager) helmTarget(kc, ns string, args ...string) []string {
	args = append(args, "--kubeconfig", kc, "--namespace", ns)
	if m.opts.Context != "" {
		args = append(args, "--kube-context", m.opts.Context)
	}
	return args
}

func (m *Manager) uninstall(ctx context.Context, kc, ns string, role Role) error {
	releases, secrets := roleReleases(role)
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

func (m *Manager) partsByLab(ctx context.Context, kc string, labs int) (map[string]members, error) {
	if labs == 0 {
		return nil, nil
	}
	out, err := m.runner.Run(ctx, "kubectl", m.kubectlArgs(kc, "get", "deployments", "--all-namespaces", "-o", "json")...)
	if err != nil {
		return nil, fmt.Errorf("list parts: %w", err)
	}
	byLab, err := decodeMembers(out)
	if err != nil {
		return nil, fmt.Errorf("decode parts: %w", err)
	}
	return byLab, nil
}

func decodeMembers(raw []byte) (map[string]members, error) {
	var list struct {
		Items []k8sDeployment `json:"items"`
	}
	if err := json.Unmarshal(raw, &list); err != nil {
		return nil, err
	}
	byLab := map[string]members{}
	for _, item := range list.Items {
		found, ok := item.member()
		ns := item.Metadata.Namespace
		if _, seen := byLab[ns].filling(found.role); !ok || seen {
			continue
		}
		byLab[ns] = append(byLab[ns], found)
	}
	for _, ms := range byLab {
		slices.SortFunc(ms, func(a, b member) int {
			return slices.Index(deployOrder, a.role) - slices.Index(deployOrder, b.role)
		})
	}
	return byLab, nil
}

type k8sDeployment struct {
	Metadata struct {
		Name      string `json:"name"`
		Namespace string `json:"namespace"`
	} `json:"metadata"`
	Spec struct {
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
			} `json:"spec"`
		} `json:"template"`
	} `json:"spec"`
}

func (d k8sDeployment) member() (member, bool) {
	var out member
	// WHY: helm sets managed-by=Helm on the Deployment itself and leaves the pod template alone https://helm.sh/docs/chart_best_practices/labels/
	labels := d.Spec.Template.Metadata.Labels
	if labels[ManagedByLabel] != ManagedByValue {
		return member{}, false
	}
	for _, role := range deployOrder {
		if releases, _ := roleReleases(role); slices.Contains(releases, d.Metadata.Name) {
			out.role, out.name = role, d.Metadata.Name
		}
	}
	switch out.role {
	case "":
		return member{}, false
	case RoleCLN:
		out.name = "cln"
	case RoleRelay:
		out.name = labels[relayVariantLabel]
	}
	for _, c := range d.Spec.Template.Spec.Containers {
		out.image = c.Image
		out.local = strings.HasPrefix(c.Image, bridgeImageRepo+":")
		for _, env := range c.Env {
			if env.Name == bridge.OwnerEnv {
				out.owner = env.Value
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
