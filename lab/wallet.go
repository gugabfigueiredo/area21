package lab

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net/url"
	"slices"
	"strings"

	"github.com/gugabfigueiredo/area21/versions"
)

// WalletVariant selects which wallet service answers Nostr Wallet Connect requests.
type WalletVariant string

const (
	WalletAlbyHub WalletVariant = "alby-hub"

	// WalletBudgetSat is the total the payer connection may spend.
	WalletBudgetSat = 100
	// AppBudgetSat is the total the connection of the simulated app may spend.
	AppBudgetSat = 10_000

	connectionsSuffix = "-connections"
	secretsSuffix     = "-secrets"
)

// ErrUnknownWalletVariant reports a wallet name area21 has no deployer for.
var ErrUnknownWalletVariant = errors.New("unknown wallet variant")

var walletDeployers = map[WalletVariant]walletDeployer{
	WalletAlbyHub: {deploy: deployAlbyHub, grant: grantAlbyHub},
}

// walletDeployer starts a wallet with its first connections, and makes one more at a wallet that runs.
type walletDeployer struct {
	deploy func(ctx context.Context, m *Manager, t walletTarget) ([]string, error)
	grant  func(ctx context.Context, m *Manager, kc, ns, name string, grant walletGrant) (string, error)
}

type walletTarget struct {
	kc       string
	ns       string
	name     string
	node     string
	software string
	charts   labCharts
	manifest versions.Manifest
	lndCert  string
	relays   []string
	grants   []walletGrant
}

type walletGrant struct {
	name      string
	methods   []string
	budgetSat int
}

var walletGrants = []walletGrant{
	{name: "payer", methods: []string{"get_info", "pay_invoice", "make_invoice", "lookup_invoice"}, budgetSat: WalletBudgetSat},
	{name: "reader", methods: []string{"get_info"}},
	appConnection(AppPart),
}

func appConnection(app string) walletGrant {
	return walletGrant{name: app, methods: []string{"get_info", "pay_invoice", "make_invoice", "lookup_invoice"}, budgetSat: AppBudgetSat}
}

// WalletVariants lists the supported wallet services in name order.
func WalletVariants() []WalletVariant {
	return slices.Sorted(maps.Keys(walletDeployers))
}

// ParseWalletVariant validates a wallet service name, defaulting empty to WalletAlbyHub.
func ParseWalletVariant(raw string) (WalletVariant, error) {
	name := WalletVariant(strings.ToLower(strings.TrimSpace(raw)))
	if name == "" {
		return WalletAlbyHub, nil
	}
	if _, ok := walletDeployers[name]; !ok {
		var valid []string
		for _, v := range WalletVariants() {
			valid = append(valid, string(v))
		}
		return "", fmt.Errorf("%w: %q (valid: %s)", ErrUnknownWalletVariant, raw, strings.Join(valid, ", "))
	}
	return name, nil
}

func (m *Manager) deployWallet(ctx context.Context, variant WalletVariant, t walletTarget, creds *Credentials) error {
	wallet, ok := walletDeployers[variant]
	if !ok {
		return fmt.Errorf("%w: %q", ErrUnknownWalletVariant, variant)
	}
	t.lndCert, t.grants = creds.LNDTLSCert, walletGrants
	uris, err := wallet.deploy(ctx, m, t)
	if err != nil {
		return err
	}
	if len(uris) != len(t.grants) {
		return fmt.Errorf("%s gave %d wallet connections, want %d", variant, len(uris), len(t.grants))
	}
	connections := map[string][]byte{}
	for i, grant := range t.grants {
		connections[grant.name] = []byte(uris[i])
	}
	if err := m.createSecret(ctx, t.kc, t.ns, t.name+connectionsSuffix, connections); err != nil {
		return err
	}
	creds.WalletPayerURI, creds.WalletReaderURI, creds.WalletAppURI = uris[0], uris[1], uris[2]
	return nil
}

// HostWalletURI rewrites a wallet connection so that it reaches the relay from this machine.
func (e Env) HostWalletURI(connection string) (string, error) {
	u, err := url.Parse(connection)
	if err != nil {
		return "", errors.New("wallet connection is not a valid URI")
	}
	if e.Endpoints.NostrRelayWS == "" {
		return "", errors.New("the relay has no port-forward on this machine")
	}
	query := u.Query()
	query.Set("relay", e.Endpoints.NostrRelayWS)
	u.RawQuery = query.Encode()
	return u.String(), nil
}
