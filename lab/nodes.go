package lab

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"time"

	"github.com/gugabfigueiredo/area21/internal/app"
	"github.com/gugabfigueiredo/area21/internal/lights"
)

const (
	clnNode         = "cln"
	lndShopNode     = "lnd-shop"
	clnWalletNode   = "cln-wallet"
	clnGRPCPort     = 9736
	clnCertificates = "/root/.lightning/regtest/"
	channelSats     = "1000000"
	pushedSats      = "500000"
)

// lightningNode is what the lab asks of a Lightning node, whatever software it runs.
type lightningNode interface {
	label() string
	pubKey(ctx context.Context) (string, error)
	newAddress(ctx context.Context) (string, error)
	waitFunded(ctx context.Context, height int) error
	connect(ctx context.Context, peer, host string) error
	openChannel(ctx context.Context, peer string) (txid string, err error)
	waitChannel(ctx context.Context, peer string) error
	invoice(ctx context.Context, label string, sat int) (app.Invoice, error)
	invoices(ctx context.Context) (lights.Report, error)
	payments(ctx context.Context) (lights.Report, error)
}

type nodeAt struct {
	m            *Manager
	kc, ns, name string
}

func (n nodeAt) label() string { return n.name }

type clnAt struct{ nodeAt }

type lndAt struct{ nodeAt }

func (m *Manager) lightning(kc, ns, component, name string) lightningNode {
	at := nodeAt{m: m, kc: kc, ns: ns, name: name}
	if component == clnNode {
		return clnAt{at}
	}
	return lndAt{at}
}

// shop is the node that is paid. Core Lightning comes as a pair in that place, and cln-alice is the one that sells.
func (m *Manager) shop(kc, ns string, present members) (lightningNode, string, bool) {
	shop, ok := present.filling(RoleShopNode)
	if !ok {
		return nil, "", false
	}
	releases, _ := partReleases(shop.role, shop.name)
	return m.lightning(kc, ns, shop.component, releases[0]), shop.component, true
}

// channelSeam names the two kinds of node that a channel joins, in one order.
func channelSeam(a, b string) string { return min(a, b) + "<->" + max(a, b) }

func (m *Manager) fundNode(ctx context.Context, kc, ns string, node lightningNode) error {
	address, err := node.newAddress(ctx)
	if err != nil {
		return err
	}
	if _, err := m.bitcoinCLI(ctx, kc, ns, "sendtoaddress", address, "10"); err != nil {
		return fmt.Errorf("fund %s: %w", node.label(), err)
	}
	height, err := m.mineBlocks(ctx, kc, ns, 6)
	if err != nil {
		return fmt.Errorf("confirm the funds of %s: %w", node.label(), err)
	}
	return waitFundedAt(ctx, node, height)
}

func waitFundedAt(ctx context.Context, node lightningNode, height int) error {
	if err := node.waitFunded(ctx, height); err != nil {
		return fmt.Errorf("wait for the funds of %s at height %d: %w", node.label(), height, err)
	}
	return nil
}

// joinShop opens a channel from a node behind wallets to the shop, half of it on either side.
func (m *Manager) joinShop(ctx context.Context, kc, ns string, node, shop lightningNode, nodePub, shopPub string) error {
	route := node.label() + "->" + shop.label()
	height, err := m.blockCount(ctx, kc, ns)
	if err != nil {
		return err
	}
	// WHY: lnd turns a new channel away while it is behind the chain https://github.com/lightningnetwork/lnd/blob/v0.22.0-beta/funding/manager.go
	for _, one := range []lightningNode{node, shop} {
		if err := waitFundedAt(ctx, one, height); err != nil {
			return err
		}
	}
	if err := node.connect(ctx, shopPub, shop.label()); err != nil {
		return fmt.Errorf("connect %s to %s: %w", node.label(), shop.label(), err)
	}
	txid, err := node.openChannel(ctx, shopPub)
	if err != nil {
		return fmt.Errorf("open channel %s: %w", route, err)
	}
	if err := m.waitTransaction(ctx, kc, ns, txid); err != nil {
		return fmt.Errorf("open channel %s: %w", route, err)
	}
	if _, err := m.mineBlocks(ctx, kc, ns, 6); err != nil {
		return fmt.Errorf("confirm channel %s: %w", route, err)
	}
	if err := node.waitChannel(ctx, shopPub); err != nil {
		return fmt.Errorf("wait for active channel %s: %w", route, err)
	}
	if err := shop.waitChannel(ctx, nodePub); err != nil {
		return fmt.Errorf("wait for the channel of %s to %s: %w", shop.label(), node.label(), err)
	}
	return nil
}

func (m *Manager) joinRunning(ctx context.Context, kc, ns string, node, shop lightningNode, shopPub string) error {
	pub, err := node.pubKey(ctx)
	if err != nil {
		return err
	}
	return m.joinShop(ctx, kc, ns, node, shop, pub, shopPub)
}

func (n clnAt) pubKey(ctx context.Context) (string, error) {
	return n.m.clnPubKey(ctx, n.kc, n.ns, n.name)
}

func (n clnAt) newAddress(ctx context.Context) (string, error) {
	return n.m.clnNewAddr(ctx, n.kc, n.ns, n.name)
}

func (n clnAt) waitFunded(ctx context.Context, _ int) error {
	return n.m.waitCLNFunds(ctx, n.kc, n.ns, n.name)
}

func (n clnAt) connect(ctx context.Context, peer, host string) error {
	_, err := n.m.clnCLI(ctx, n.kc, n.ns, n.name, "connect", peer, host, "9735")
	return err
}

func (n clnAt) openChannel(ctx context.Context, peer string) (string, error) {
	var channel struct {
		TxID string `json:"txid"`
	}
	// WHY: push_msat splits channel capacity 50/50 so payments work in both directions immediately.
	err := n.json(ctx, &channel, "-k", "fundchannel", "id="+peer, "amount="+channelSats, "push_msat="+pushedSats+"000")
	return channel.TxID, err
}

func (n clnAt) waitChannel(ctx context.Context, peer string) error {
	return n.m.waitChannelNormal(ctx, n.kc, n.ns, n.name, peer)
}

func (n clnAt) invoice(ctx context.Context, label string, sat int) (app.Invoice, error) {
	var invoice app.Invoice
	if err := n.json(ctx, &invoice, "invoice", strconv.Itoa(sat*1000), label, "area21 shop"); err != nil {
		return app.Invoice{}, err
	}
	return n.complete(invoice)
}

func (n nodeAt) complete(invoice app.Invoice) (app.Invoice, error) {
	if invoice.Bolt11 == "" || invoice.Hash == "" {
		return app.Invoice{}, fmt.Errorf("%s returned an incomplete invoice", n.name)
	}
	return invoice, nil
}

func (n clnAt) invoices(ctx context.Context) (lights.Report, error) {
	return n.m.clnInvoices(ctx, n.kc, n.ns, n.name)
}

type clnPayment struct {
	Bolt11  string `json:"bolt11"`
	Hash    string `json:"payment_hash"`
	Msat    int64  `json:"amount_msat"`
	Status  string `json:"status"`
	Started int64  `json:"created_at"`
	Ended   int64  `json:"completed_at"`
}

// payments counts all tries for an invoice as one payment: it went through when one did, and failed only when all have.
func (n clnAt) payments(ctx context.Context) (lights.Report, error) {
	var list struct {
		Pays []clnPayment `json:"pays"`
	}
	if err := n.json(ctx, &list, "listpays"); err != nil {
		return lights.Report{}, err
	}
	var report lights.Report
	at := map[string]int{}
	for _, p := range list.Pays {
		next := p.payment()
		i, known := at[p.Hash]
		if !known {
			at[p.Hash] = len(report.Payments)
			report.Payments = append(report.Payments, next)
			continue
		}
		report.Payments[i] = joined(report.Payments[i], next)
	}
	return report, nil
}

// joined makes one payment of two tries. It began with the first try that did not fail, because the money may be on its way since then.
func joined(a, b lights.Payment) lights.Payment {
	weight := map[lights.PaymentState]int{lights.Failed: 0, lights.UnderWay: 1, lights.Succeeded: 2}
	out, other := a, b
	if weight[b.State] > weight[a.State] || a.State == lights.Failed && b.State == lights.Failed && b.Started.After(a.Started) {
		out, other = b, a
	}
	if other.State != lights.Failed && other.Started.Before(out.Started) {
		out.Started = other.Started
	}
	out.Tries = a.Tries + b.Tries
	return out
}

func (p clnPayment) payment() lights.Payment {
	out := lights.Payment{Bolt11: p.Bolt11, Hash: p.Hash, Msat: p.Msat, State: lights.UnderWay, Started: time.Unix(p.Started, 0), Rounded: time.Second, Tries: 1}
	switch p.Status {
	case "complete":
		out.State = lights.Succeeded
		if p.Ended > 0 {
			out.Ended = time.Unix(p.Ended, 0)
		}
	case "failed":
		out.State = lights.Failed
	}
	return out
}

func (n clnAt) json(ctx context.Context, dst any, args ...string) error {
	command := args[0]
	if command == "-k" {
		command = args[1]
	}
	out, err := n.m.clnCLI(ctx, n.kc, n.ns, n.name, args...)
	if err != nil {
		return fmt.Errorf("%s %s: %w", n.name, command, err)
	}
	if err := json.Unmarshal(out, dst); err != nil {
		return fmt.Errorf("decode %s %s: %w", n.name, command, err)
	}
	return nil
}

func (n lndAt) pubKey(ctx context.Context) (string, error) {
	return n.m.lndPubKey(ctx, n.kc, n.ns, n.name)
}

func (n lndAt) newAddress(ctx context.Context) (string, error) {
	var out struct {
		Address string `json:"address"`
	}
	if err := n.m.lndJSON(ctx, n.kc, n.ns, n.name, &out, "newaddress", "p2wkh"); err != nil {
		return "", err
	}
	if out.Address == "" {
		return "", errors.New("lnd newaddress returned no address")
	}
	return out.Address, nil
}

func (n lndAt) waitFunded(ctx context.Context, height int) error {
	return n.m.waitLNDFunded(ctx, n.kc, n.ns, n.name, height)
}

func (n lndAt) connect(ctx context.Context, peer, host string) error {
	_, err := n.m.lndCLI(ctx, n.kc, n.ns, n.name, "connect", peer+"@"+host+":9735")
	return err
}

func (n lndAt) openChannel(ctx context.Context, peer string) (string, error) {
	var channel struct {
		TxID string `json:"funding_txid"`
	}
	// WHY: push_amt splits channel capacity 50/50 so payments work in both directions immediately.
	err := n.m.lndJSON(ctx, n.kc, n.ns, n.name, &channel, "openchannel", "--node_key="+peer, "--local_amt="+channelSats, "--push_amt="+pushedSats)
	return channel.TxID, err
}

func (n lndAt) waitChannel(ctx context.Context, peer string) error {
	return n.m.waitLNDChannelActive(ctx, n.kc, n.ns, n.name, peer)
}

func (n lndAt) invoice(ctx context.Context, label string, sat int) (app.Invoice, error) {
	var out struct {
		Request string `json:"payment_request"`
		Hash    string `json:"r_hash"`
	}
	if err := n.m.lndJSON(ctx, n.kc, n.ns, n.name, &out, "addinvoice", "--memo="+label, "--amt="+strconv.Itoa(sat)); err != nil {
		return app.Invoice{}, err
	}
	return n.complete(app.Invoice{Bolt11: out.Request, Hash: out.Hash})
}

func (n lndAt) invoices(ctx context.Context) (lights.Report, error) {
	return n.m.lndInvoices(ctx, n.kc, n.ns, n.name)
}

func (n lndAt) payments(ctx context.Context) (lights.Report, error) {
	return n.m.lndPayments(ctx, n.kc, n.ns, n.name)
}
