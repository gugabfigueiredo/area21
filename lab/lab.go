package lab

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/gugabfigueiredo/area21/internal/app"
	"github.com/gugabfigueiredo/area21/versions"
)

const (
	NamespacePrefix = "a21-"
	ManagedByLabel  = "app.kubernetes.io/managed-by"
	ManagedByValue  = "area21"
	RunIDLabel      = "area21.dev/run-id"
	EphemeralLabel  = "area21.dev/ephemeral"
	markAnnotation  = "area21.dev/created-by-run"
)

var (
	ErrInvalidRunID        = errors.New("invalid run id")
	ErrUnmanagedTarget     = errors.New("namespace is not managed by area21")
	ErrPersistentNamespace = errors.New("namespace is marked persistent; pass --force to delete")
	ErrNamespaceNotFound   = errors.New("namespace not found")
	ErrObservabilityTarget = errors.New("the observability stack is removed with `a21 obs down --force`")
	ErrInvalidRelayOption  = errors.New("invalid relay option")
	ErrLabFault            = errors.New("the lab itself failed")
	runIDPattern           = regexp.MustCompile(`^[a-z0-9]([-a-z0-9]{0,38}[a-z0-9])?$`)
	// WHY: a part is reached by its name, and a Service name starts with a letter https://kubernetes.io/docs/concepts/overview/working-with-objects/names/#rfc-1035-label-names
	addressPattern = regexp.MustCompile(`^[a-z]([-a-z0-9]{0,38}[a-z0-9])?$`)
)

// Runner executes kubectl and helm commands against the target cluster.
type Runner interface {
	Run(ctx context.Context, name string, args ...string) ([]byte, error)
	RunInput(ctx context.Context, stdin []byte, name string, args ...string) ([]byte, error)
}

// Options configures the Manager's cluster target and deterministic hooks.
type Options struct {
	Kubeconfig string
	Context    string
	Now        func() time.Time
	NewID      func() (string, error)
	Notice     func(message string)
}

// UpOptions configures a single ephemeral or persistent lab run.
type UpOptions struct {
	RunID         string
	Profile       Profile
	Parts         Parts
	Relay         RelayVariant
	Wallet        WalletVariant
	RequireAuth   bool
	Persistent    bool
	KeepOnFailure bool
	PortForward   bool
	Manifest      versions.Manifest
	ChartsFS      fs.FS

	link *localLink
	app  *app.Settings
	hold time.Duration
}

// DownOptions configures teardown guards for a namespace deletion.
type DownOptions struct {
	Force bool
}

// Endpoints holds host-reachable and ingress URLs for deployed services.
type Endpoints struct {
	BitcoindRPC       string
	BitcoindZMQBlock  string
	BitcoindZMQTx     string
	CLNAliceREST      string
	CLNBobREST        string
	LNDGRPC           string
	LNDREST           string
	NostrRelayWS      string
	NostrRelayHTTP    string
	NostrRelayIngress string
	ZapHTTP           string
}

// Credentials holds generated credentials and node identifiers for deployed services.
type Credentials struct {
	BitcoindRPCUser string
	BitcoindRPCPass string
	CLNAliceRune    string
	CLNBobRune      string
	CLNAlicePubKey  string
	CLNBobPubKey    string
	LNDPubKey       string
	LNDTLSCert      string
	LNDMacaroonHex  string
	ZapNostrPubKey  string
	WalletPayerURI  string
	WalletReaderURI string
	WalletAppURI    string
}

// Env represents a running area21 namespace, endpoints, credentials, and resolved manifest.
type Env struct {
	RunID       string
	Namespace   string
	Profile     Profile
	Parts       Parts
	Relay       RelayVariant
	Wallet      WalletVariant
	Kubeconfig  string
	Context     string
	Manifest    versions.Manifest
	Endpoints   Endpoints
	Credentials Credentials
	CreatedAt   time.Time
	Persistent  bool

	forwarder *PortForwarder
	link      *localLink
	network   podInstance
}

// Close ends the local port-forwards and the connection to a program on this machine.
func (e *Env) Close() error {
	if e == nil {
		return nil
	}
	e.link.close()
	if e.forwarder == nil {
		return nil
	}
	return e.forwarder.Close()
}

// NamespaceInfo summarizes an active area21-managed Kubernetes namespace.
type NamespaceInfo struct {
	Name      string
	RunID     string
	Phase     string
	Ephemeral bool
	Parts     []string
	// NameServer is NameServerDown or NameServerMissing, and empty when nothing is wrong or the lab is empty.
	NameServer string
}

// What can be wrong with the name server of a lab. Labs of an older a21 have none, and no network rule either.
const (
	NameServerDown    = "down"
	NameServerMissing = "missing"
)

// Manager creates, inspects, deploys into, and deletes area21 Kubernetes namespaces.
type Manager struct {
	runner    Runner
	opts      Options
	reach     func(ctx context.Context, kc, ns, svc string, port int) (baseURL string, done func(), err error)
	forwarder func(kc, ns string) forwarder
	followLog func(ctx context.Context, kc, ns, part string, since time.Time, open func(), line func(string)) error
	ownerPoll time.Duration
}

// NewManager constructs a Manager with default exec runner, UTC clock, and random ID generator.
func NewManager(runner Runner, opts Options) *Manager {
	if runner == nil {
		runner = ExecRunner{}
	}
	if opts.Now == nil {
		opts.Now = func() time.Time { return time.Now().UTC() }
	}
	if opts.Notice == nil {
		opts.Notice = func(string) {}
	}
	if opts.NewID == nil {
		opts.NewID = randomRunID
	}
	m := &Manager{runner: runner, opts: opts, ownerPoll: ownerCheckEvery}
	m.reach = m.forwardHTTP
	m.followLog = m.followPodLog
	m.forwarder = func(kc, ns string) forwarder { return NewPortForwarder(kc, m.opts.Context, ns) }
	return m
}

// Up atomically creates a labelled namespace, deploys the requested parts, and optionally starts port-forwards.
func (m *Manager) Up(ctx context.Context, opts UpOptions) (Env, error) {
	kc, err := ValidateKubeconfig(m.opts.Kubeconfig)
	if err != nil {
		return Env{}, err
	}
	if opts, err = resolveParts(opts); err != nil {
		return Env{}, err
	}
	runID := strings.TrimSpace(opts.RunID)
	if runID == "" {
		id, err := m.opts.NewID()
		if err != nil {
			return Env{}, fmt.Errorf("generate run id: %w", err)
		}
		runID = id
	}
	if !runIDPattern.MatchString(runID) {
		return Env{}, fmt.Errorf("%w: %q must match DNS label rules", ErrInvalidRunID, runID)
	}
	if NamespacePrefix+runID == ObservabilityNamespace {
		return Env{}, fmt.Errorf("%w: %q is reserved for the observability stack", ErrInvalidRunID, runID)
	}

	if local := opts.Parts.local(); local != nil && opts.Persistent {
		return Env{}, fmt.Errorf("%w: %s runs on this machine, so its lab cannot be persistent", ErrInvalidPart, local.Name)
	}
	if opts, err = m.prepareOutsideParts(ctx, kc, opts); err != nil {
		return Env{}, err
	}

	ns := NamespacePrefix + runID
	unlock, err := m.lockLab(ctx, ns)
	if err != nil {
		return Env{}, err
	}
	defer unlock()
	mark, err := randomRunID()
	if err != nil {
		return Env{}, fmt.Errorf("mark namespace %s: %w", ns, err)
	}
	manifest, err := namespaceManifest(ns, runID, !opts.Persistent, mark)
	if err != nil {
		return Env{}, fmt.Errorf("encode namespace %s: %w", ns, err)
	}
	if _, err := m.runner.RunInput(ctx, manifest, "kubectl", m.kubectlArgs(kc, "create", "-f", "-")...); err != nil {
		err = fmt.Errorf("create namespace %s: %w", ns, err)
		if ctx.Err() != nil {
			err = errors.Join(err, m.undoCreate(ctx, kc, ns, mark))
		}
		return Env{}, err
	}

	if opts.Parts.local() != nil {
		opts.link = &localLink{relay: opts.Parts.Filling(RoleRelay), owner: opts.Parts.local().owner, wholeLab: true}
	}
	d := &deployment{kc: kc, ns: ns, runID: runID, opts: opts, relays: []string{opts.Parts.Filling(RoleRelay)}}
	if err := m.deployParts(ctx, d); err != nil {
		opts.link.close()
		var deployErr *DeployError
		if errors.As(err, &deployErr) {
			deployErr.Manifest = opts.Manifest
		}
		return Env{}, m.handlePartialUpFailure(ctx, kc, ns, opts.KeepOnFailure, err)
	}

	env := Env{
		RunID:       runID,
		Namespace:   ns,
		Profile:     opts.Profile,
		Parts:       opts.Parts,
		Relay:       opts.Relay,
		Wallet:      opts.Wallet,
		Kubeconfig:  kc,
		Context:     m.opts.Context,
		Manifest:    opts.Manifest,
		Credentials: d.creds,
		CreatedAt:   m.opts.Now(),
		Persistent:  opts.Persistent,
		link:        opts.link,
		network:     d.network,
	}
	if opts.Parts.Has(RoleRelay) {
		env.Endpoints.NostrRelayIngress = relayIngress(opts.Parts.Filling(RoleRelay), runID)
	}

	if opts.PortForward && len(opts.Parts) > 0 {
		if err := m.startPortForwards(ctx, kc, ns, &env); err != nil {
			_ = env.Close()
			return Env{}, m.handlePartialUpFailure(ctx, kc, ns, opts.KeepOnFailure, err)
		}
	}
	return env, nil
}

func relayIngress(name, runID string) string {
	return fmt.Sprintf("ws://%s.%s.localhost:21080", name, runID)
}

func resolveParts(opts UpOptions) (UpOptions, error) {
	var err error
	if len(opts.Parts) > 0 {
		if opts.Profile != "" || opts.Relay != "" || opts.Wallet != "" {
			return UpOptions{}, fmt.Errorf("%w: a list of parts replaces the profile, relay and wallet", ErrInvalidParts)
		}
		opts.Relay = RelayVariant(opts.Parts.Filling(RoleRelay))
		opts.Wallet = WalletVariant(opts.Parts.Filling(RoleWallet))
		if opts.RequireAuth && !canRequireAuth(opts) {
			return UpOptions{}, fmt.Errorf("%w: --require-auth needs khatru among the parts, got %s", ErrInvalidRelayOption, opts.Parts)
		}
		return opts, checkRequireAuth(opts, "parts "+opts.Parts.String())
	}

	if opts.Profile, err = ParseProfile(string(opts.Profile)); err != nil {
		return UpOptions{}, err
	}
	if opts.Relay, err = ParseRelayVariant(string(opts.Relay)); err != nil {
		return UpOptions{}, err
	}
	if !opts.Profile.Has(RoleWallet) {
		opts.Wallet = ""
	} else if opts.Wallet, err = ParseWalletVariant(string(opts.Wallet)); err != nil {
		return UpOptions{}, err
	}
	if opts.Parts, err = opts.Profile.Parts(opts.Relay, opts.Wallet); err != nil {
		return UpOptions{}, err
	}
	if relay := opts.Parts.Filling(RoleRelay); relay != "" {
		opts.Relay = RelayVariant(relay)
	}
	return opts, checkRequireAuth(opts, "profile "+string(opts.Profile))
}

func canRequireAuth(opts UpOptions) bool {
	return opts.Relay == RelayKhatru || len(opts.Parts.Outside()) > 0
}

func checkRequireAuth(opts UpOptions, chosen string) error {
	if !opts.RequireAuth {
		return nil
	}
	if !canRequireAuth(opts) {
		return fmt.Errorf("%w: --require-auth is only supported with --relay khatru, got %q", ErrInvalidRelayOption, opts.Relay)
	}
	if opts.Parts.Has(RoleZap) || opts.Parts.Has(RoleWallet) {
		return fmt.Errorf("%w: --require-auth does not work with %s: its services cannot log in to a relay", ErrInvalidRelayOption, chosen)
	}
	return nil
}

// Down verifies area21 ownership and persistence guards before deleting a namespace.
func (m *Manager) Down(ctx context.Context, namespace string, opts DownOptions) error {
	kc, err := ValidateKubeconfig(m.opts.Kubeconfig)
	if err != nil {
		return err
	}
	ns, err := validateManagedNamespace(namespace)
	if err != nil {
		return err
	}
	if ns == ObservabilityNamespace {
		return ErrObservabilityTarget
	}
	unlock, err := m.lockLab(ctx, ns)
	if err != nil {
		return err
	}
	defer unlock()
	return m.deleteNamespace(ctx, kc, ns, opts.Force)
}

func (m *Manager) deleteNamespace(ctx context.Context, kc, ns string, force bool) error {
	exists, err := m.verifyDeletable(ctx, kc, ns, force)
	if err != nil {
		return err
	}
	if !exists {
		return nil
	}

	args := m.kubectlArgs(kc, "delete", "namespace", ns, "--ignore-not-found=true", "--wait=true")
	if _, err := m.runner.Run(ctx, "kubectl", args...); err != nil {
		return fmt.Errorf("delete namespace %s: %w", ns, err)
	}
	return nil
}

// List returns all active Kubernetes namespaces managed by area21.
func (m *Manager) List(ctx context.Context) ([]NamespaceInfo, error) {
	kc, err := ValidateKubeconfig(m.opts.Kubeconfig)
	if err != nil {
		return nil, err
	}
	args := m.kubectlArgs(kc, "get", "namespaces", "-l", ManagedByLabel+"="+ManagedByValue, "-o", "json")
	out, err := m.runner.Run(ctx, "kubectl", args...)
	if err != nil {
		return nil, fmt.Errorf("list namespaces: %w", err)
	}

	var list k8sNamespaceList
	if err := json.Unmarshal(out, &list); err != nil {
		return nil, fmt.Errorf("decode namespace list: %w", err)
	}

	deployed, nameless, err := m.partsByLab(ctx, kc, len(list.Items))
	if err != nil {
		return nil, err
	}
	infos := make([]NamespaceInfo, 0, len(list.Items))
	for _, item := range list.Items {
		ephemeral, _ := strconv.ParseBool(item.Metadata.Labels[EphemeralLabel])
		infos = append(infos, NamespaceInfo{
			Name:       item.Metadata.Name,
			RunID:      item.Metadata.Labels[RunIDLabel],
			Phase:      item.Status.Phase,
			Ephemeral:  ephemeral,
			Parts:      deployed[item.Metadata.Name].labels(),
			NameServer: nameless[item.Metadata.Name],
		})
	}
	slices.SortFunc(infos, func(a, b NamespaceInfo) int {
		return strings.Compare(a.Name, b.Name)
	})
	return infos, nil
}

func (m *Manager) startPortForwards(ctx context.Context, kc, ns string, env *Env) error {
	pf := NewPortForwarder(kc, m.opts.Context, ns)
	env.forwarder = pf

	if env.Parts.Has(RoleChain) {
		rpcPort, err := pf.Forward(ctx, "deployment/bitcoind", 18443)
		if err != nil {
			return err
		}
		zmqBlockPort, err := pf.Forward(ctx, "deployment/bitcoind", 28332)
		if err != nil {
			return err
		}
		zmqTxPort, err := pf.Forward(ctx, "deployment/bitcoind", 28333)
		if err != nil {
			return err
		}
		env.Endpoints.BitcoindRPC = fmt.Sprintf("http://127.0.0.1:%d", rpcPort)
		env.Endpoints.BitcoindZMQBlock = fmt.Sprintf("tcp://127.0.0.1:%d", zmqBlockPort)
		env.Endpoints.BitcoindZMQTx = fmt.Sprintf("tcp://127.0.0.1:%d", zmqTxPort)
	}
	if env.Parts.Software(RoleShopNode) == clnNode {
		alicePort, err := pf.Forward(ctx, "deployment/cln-alice", 7171)
		if err != nil {
			return err
		}
		bobPort, err := pf.Forward(ctx, "deployment/cln-bob", 7171)
		if err != nil {
			return err
		}
		env.Endpoints.CLNAliceREST = fmt.Sprintf("http://127.0.0.1:%d", alicePort)
		env.Endpoints.CLNBobREST = fmt.Sprintf("http://127.0.0.1:%d", bobPort)
	}
	if env.Parts.Software(RoleWalletNode) == lndNode {
		grpcPort, err := pf.Forward(ctx, "lnd", 10009)
		if err != nil {
			return err
		}
		restPort, err := pf.Forward(ctx, "lnd", 8080)
		if err != nil {
			return err
		}
		env.Endpoints.LNDGRPC = fmt.Sprintf("127.0.0.1:%d", grpcPort)
		env.Endpoints.LNDREST = fmt.Sprintf("https://127.0.0.1:%d", restPort)
	}
	if env.Parts.Has(RoleRelay) {
		port, err := pf.Forward(ctx, env.Parts.Filling(RoleRelay), relayPort)
		if err != nil {
			return err
		}
		if env.link != nil && env.link.tunnel != nil {
			env.link.tunnel.checks = pf.ended(port)
		}
		env.Endpoints.NostrRelayWS = fmt.Sprintf("ws://127.0.0.1:%d", port)
		env.Endpoints.NostrRelayHTTP = fmt.Sprintf("http://127.0.0.1:%d", port)
	}
	if env.Parts.Has(RoleZap) {
		zapPort, err := pf.Forward(ctx, zapNode, 8080)
		if err != nil {
			return err
		}
		env.Endpoints.ZapHTTP = fmt.Sprintf("http://127.0.0.1:%d", zapPort)
	}
	return nil
}

// undoCreate deletes a namespace that was made although the command was interrupted, and only when it carries the mark of this run.
func (m *Manager) undoCreate(ctx context.Context, kc, ns, mark string) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Minute)
	defer cancel()
	out, err := m.runner.Run(ctx, "kubectl", m.kubectlArgs(kc, "get", "namespace", ns, "--ignore-not-found=true", "-o", "jsonpath={.metadata.annotations."+strings.ReplaceAll(markAnnotation, ".", `\.`)+"}")...)
	if err != nil {
		return fmt.Errorf("%s may be left behind: %w", ns, err)
	}
	if string(out) != mark {
		return nil
	}
	if _, err := m.runner.Run(ctx, "kubectl", m.kubectlArgs(kc, "delete", "namespace", ns, "--ignore-not-found=true", "--wait=false")...); err != nil {
		return fmt.Errorf("%s is left behind: %w", ns, err)
	}
	return nil
}

func (m *Manager) handlePartialUpFailure(ctx context.Context, kc, ns string, keep bool, cause error) error {
	baseCtx := context.WithoutCancel(ctx)
	diagCtx, diagCancel := context.WithTimeout(baseCtx, 30*time.Second)
	diag := m.collectDiagnostics(diagCtx, kc, ns)
	diagCancel()

	var cleanErr error
	if !keep {
		delCtx, delCancel := context.WithTimeout(baseCtx, 60*time.Second)
		_, cleanErr = m.runner.Run(delCtx, "kubectl", m.kubectlArgs(kc, "delete", "namespace", ns, "--ignore-not-found=true", "--wait=false")...)
		delCancel()
	}
	if cleanErr != nil {
		return fmt.Errorf("%w (cleanup %s failed: %v)\n\n%s", cause, ns, cleanErr, diag)
	}
	return fmt.Errorf("%w\n\n%s", cause, diag)
}

func validateManagedNamespace(namespace string) (string, error) {
	ns := strings.TrimSpace(namespace)
	if !strings.HasPrefix(ns, NamespacePrefix) || !runIDPattern.MatchString(strings.TrimPrefix(ns, NamespacePrefix)) {
		return "", fmt.Errorf("%w: %q must match %s<run-id>", ErrUnmanagedTarget, ns, NamespacePrefix)
	}
	return ns, nil
}

func (m *Manager) requireManagedNamespace(ctx context.Context, kc, ns string) error {
	_, err := m.managedNamespace(ctx, kc, ns)
	return err
}

func (m *Manager) managedNamespace(ctx context.Context, kc, ns string) (k8sNamespace, error) {
	var item k8sNamespace
	out, err := m.runner.Run(ctx, "kubectl", m.kubectlArgs(kc, "get", "namespace", ns, "-o", "json", "--ignore-not-found=true")...)
	if err != nil {
		return item, fmt.Errorf("inspect namespace %s: %w", ns, err)
	}
	if len(strings.TrimSpace(string(out))) == 0 {
		return item, fmt.Errorf("%w: %s", ErrNamespaceNotFound, ns)
	}
	if err := json.Unmarshal(out, &item); err != nil {
		return item, fmt.Errorf("decode namespace %s: %w", ns, err)
	}
	if item.Metadata.Labels[ManagedByLabel] != ManagedByValue {
		return item, fmt.Errorf("%w: %s lacks label %s=%s", ErrUnmanagedTarget, ns, ManagedByLabel, ManagedByValue)
	}
	return item, nil
}

func (m *Manager) verifyDeletable(ctx context.Context, kc, ns string, force bool) (bool, error) {
	out, err := m.runner.Run(ctx, "kubectl", m.kubectlArgs(kc, "get", "namespace", ns, "-o", "json", "--ignore-not-found=true")...)
	if err != nil {
		return false, fmt.Errorf("inspect namespace %s: %w", ns, err)
	}
	if len(strings.TrimSpace(string(out))) == 0 {
		return false, nil
	}

	var item k8sNamespace
	if err := json.Unmarshal(out, &item); err != nil {
		return false, fmt.Errorf("decode namespace %s: %w", ns, err)
	}
	if item.Metadata.Labels[ManagedByLabel] != ManagedByValue {
		return false, fmt.Errorf("%w: %s lacks label %s=%s", ErrUnmanagedTarget, ns, ManagedByLabel, ManagedByValue)
	}
	if item.Metadata.Labels[EphemeralLabel] != "true" && !force {
		return false, fmt.Errorf("%w: %s", ErrPersistentNamespace, ns)
	}
	return true, nil
}

func (m *Manager) kubectlArgs(kubeconfig string, base ...string) []string {
	args := make([]string, 0, len(base)+4)
	args = append(args, "--kubeconfig", kubeconfig)
	if m.opts.Context != "" {
		args = append(args, "--context", m.opts.Context)
	}
	return append(args, base...)
}

func namespaceManifest(name, runID string, ephemeral bool, mark string) ([]byte, error) {
	// WHY: JSON avoids YAML unquoted-scalar coercion on all-digit or scientific-notation hex run IDs.
	doc := struct {
		APIVersion string `json:"apiVersion"`
		Kind       string `json:"kind"`
		Metadata   struct {
			Name        string            `json:"name"`
			Labels      map[string]string `json:"labels"`
			Annotations map[string]string `json:"annotations,omitempty"`
		} `json:"metadata"`
	}{
		APIVersion: "v1",
		Kind:       "Namespace",
	}
	doc.Metadata.Name = name
	doc.Metadata.Labels = map[string]string{
		ManagedByLabel: ManagedByValue,
		RunIDLabel:     runID,
		EphemeralLabel: strconv.FormatBool(ephemeral),
	}
	if mark != "" {
		doc.Metadata.Annotations = map[string]string{markAnnotation: mark}
	}
	return json.Marshal(doc)
}

func randomRunID() (string, error) {
	var b [4]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(b[:]), nil
}

type k8sNamespaceList struct {
	Items []k8sNamespace `json:"items"`
}

type k8sNamespace struct {
	Metadata struct {
		Name   string            `json:"name"`
		Labels map[string]string `json:"labels"`
	} `json:"metadata"`
	Status struct {
		Phase string `json:"phase"`
	} `json:"status"`
}
