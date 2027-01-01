package lab

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"time"

	"github.com/gugabfigueiredo/area21/internal/app"
	"github.com/gugabfigueiredo/area21/internal/waitingshop"
	"github.com/gugabfigueiredo/area21/versions"
)

const (
	// WaitingShop is the part that sells for the shop's node, accepts a payment and takes the money later.
	WaitingShop = "waiting-shop"

	waitingShopImageRepo = "area21/waiting-shop"
	waitingShopProgram   = "/a21-waiting-shop"
	longestHold          = time.Hour
)

// ErrInvalidHold reports a time for which WaitingShop cannot hold a payment.
var ErrInvalidHold = errors.New("invalid hold")

func checkHold(part Part, hold time.Duration) error {
	switch {
	case part.Role != RoleShop && hold != 0:
		return fmt.Errorf("%w: only %s holds payments, not %s", ErrInvalidHold, WaitingShop, part.Name)
	case part.Role == RoleShop && (hold < time.Second || hold > longestHold):
		return fmt.Errorf("%w: %s needs to know how long it holds a payment, from 1s to %s, such as 20s", ErrInvalidHold, WaitingShop, longestHold)
	}
	return nil
}

// checkSeller refuses a waiting shop without an LND behind it, and an app while the waiting shop that sells to it is stopped.
func checkSeller(ns string, present members, part Part) error {
	switch part.Role {
	case RoleShop:
		// WHY: Core Lightning has no hold invoices of its own, only through plugins https://docs.corelightning.org/reference/invoice
		if node, ok := present.filling(RoleShopNode); ok && node.component != lndNode {
			return fmt.Errorf("%w: %s works with lnd only, and the shop's node in %s is %s; use %s=%s", ErrInvalidParts, part.Name, ns, node.component, RoleShopNode, lndNode)
		}
	case RoleApp:
		return checkRunning(ns, present, "add "+part.Name, []Role{RoleShop})
	}
	return nil
}

func withImage(opts UpOptions, name string, image versions.Component) UpOptions {
	opts.Manifest.Components = maps.Clone(opts.Manifest.Components)
	if opts.Manifest.Components == nil {
		opts.Manifest.Components = map[string]versions.Component{}
	}
	opts.Manifest.Components[name] = image
	return opts
}

func (m *Manager) prepareWaitingShop(ctx context.Context, kc string, opts UpOptions, hold time.Duration) (UpOptions, error) {
	cluster, err := localClusterName(kc, m.opts.Context)
	if err != nil {
		return UpOptions{}, err
	}
	image, err := m.ownImage(ctx, cluster, WaitingShop, waitingShopImageRepo, waitingshop.WriteSource)
	if err != nil {
		return UpOptions{}, fmt.Errorf("prepare %s: %w", WaitingShop, err)
	}
	opts = withImage(opts, WaitingShop, image)
	opts.hold = hold
	return opts, nil
}

func (m *Manager) deployWaitingShop(ctx context.Context, d *deployment) (string, error) {
	node, ok := d.present.filling(RoleShopNode)
	if !ok {
		return WaitingShop, fmt.Errorf("%w: no node for %s", ErrInvalidParts, WaitingShop)
	}
	cert, err := m.lndFile(ctx, d.kc, d.ns, node.name, lndTLSCertPath)
	if err != nil {
		return lndNode, err
	}
	macaroon, err := m.lndFile(ctx, d.kc, d.ns, node.name, lndInvoiceMacaroonPath)
	if err != nil {
		return lndNode, err
	}
	key, err := randomSecret()
	if err != nil {
		return WaitingShop, fmt.Errorf("%w: make the key of %s: %w", ErrLabFault, WaitingShop, err)
	}
	secret := WaitingShop + secretsSuffix
	if err := m.createSecret(ctx, d.kc, d.ns, secret, map[string][]byte{
		waitingshop.CertFile: cert, waitingshop.MacaroonFile: []byte(hex.EncodeToString(macaroon)), waitingshop.KeyFile: []byte(key),
	}); err != nil {
		return WaitingShop, err
	}
	image := d.opts.Manifest.Components[WaitingShop]
	args := m.partArgs(d.kc, d.ns, WaitingShop, d.charts, WaitingShop,
		"--set-string", "name="+WaitingShop,
		"--set-string", "node="+node.name,
		"--set-string", "hold="+d.opts.hold.String(),
		"--set-string", "image.repository="+image.Repository,
		"--set-string", "image.tag="+image.Tag,
		"--set-string", "secretName="+secret,
	)
	if err := m.installRelease(ctx, d.kc, d.ns, WaitingShop, args); err != nil {
		return WaitingShop, fmt.Errorf("helm install %s: %w", WaitingShop, err)
	}
	return WaitingShop, nil
}

type billing func(ctx context.Context, label string, sat int) (app.Invoice, error)

// seller is whoever makes the invoices for apps: the waiting shop when the lab has one, and otherwise the shop's node.
func (m *Manager) seller(kc, ns string, present members) (billing, string, bool) {
	if slices.ContainsFunc(present, func(one member) bool { return one.role == RoleShop }) {
		return func(ctx context.Context, label string, sat int) (app.Invoice, error) {
			return m.waitingInvoice(ctx, kc, ns, label, sat)
		}, WaitingShop, true
	}
	shop, software, ok := m.shop(kc, ns, present)
	if !ok {
		return nil, "", false
	}
	return shop.invoice, software, true
}

func (m *Manager) waitingInvoice(ctx context.Context, kc, ns, label string, sat int) (app.Invoice, error) {
	out, err := m.runner.Run(ctx, "kubectl", m.kubectlArgs(kc, "-n", ns, "exec", "deploy/"+WaitingShop, "--", waitingShopProgram, "invoice", label, strconv.Itoa(sat))...)
	if err != nil {
		return app.Invoice{}, fmt.Errorf("%s invoice: %w", WaitingShop, err)
	}
	var invoice app.Invoice
	if err := json.Unmarshal(out, &invoice); err != nil {
		return app.Invoice{}, fmt.Errorf("decode %s invoice: %w", WaitingShop, err)
	}
	return nodeAt{name: WaitingShop}.complete(invoice)
}
