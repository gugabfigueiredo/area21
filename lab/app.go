package lab

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"

	"github.com/gugabfigueiredo/area21/internal/app"
	"github.com/gugabfigueiredo/area21/versions"
	"time"
)

const (
	// AppPart is the part that plays an app which pays over Nostr Wallet Connect.
	AppPart = "app"

	appGrant       = "app"
	appSecretName  = "app-secrets"
	appSettingsKey = "app.json"
	appImageRepo   = "area21/app"
)

func (m *Manager) prepareApp(ctx context.Context, kc, ns string, opts UpOptions, steps app.Steps) (UpOptions, error) {
	present, err := m.labMembers(ctx, kc, ns)
	if err != nil {
		return UpOptions{}, err
	}
	wallet, _ := present.filling(RoleWallet)
	connection, err := m.walletConnection(ctx, kc, ns, wallet.name)
	if err != nil {
		return UpOptions{}, err
	}
	cluster, err := localClusterName(kc, m.opts.Context)
	if err != nil {
		return UpOptions{}, err
	}
	image, err := m.ownImage(ctx, cluster, AppPart, appImageRepo, app.WriteSource)
	if err != nil {
		return UpOptions{}, fmt.Errorf("prepare %s: %w", AppPart, err)
	}
	opts.Manifest.Components = maps.Clone(opts.Manifest.Components)
	if opts.Manifest.Components == nil {
		opts.Manifest.Components = map[string]versions.Component{}
	}
	opts.Manifest.Components[AppPart] = image
	opts.app = &app.Settings{Connection: connection, Steps: steps}
	return opts, nil
}

func (m *Manager) walletConnection(ctx context.Context, kc, ns, wallet string) (string, error) {
	name := wallet + connectionsSuffix
	out, err := m.runner.Run(ctx, "kubectl", m.kubectlArgs(kc, "-n", ns, "get", "secret", name, "--ignore-not-found=true", "-o", "jsonpath={.data."+appGrant+"}")...)
	if err != nil {
		return "", fmt.Errorf("read the connections of %s: %w", wallet, err)
	}
	connection, err := base64.StdEncoding.DecodeString(string(out))
	if err != nil {
		return "", fmt.Errorf("read the connections of %s: %w", wallet, err)
	}
	if len(connection) == 0 {
		return "", fmt.Errorf("%w: %s in %s has no connection for an app, because an older a21 added it; remove it and add it again", ErrInvalidParts, wallet, ns)
	}
	return string(connection), nil
}

func (m *Manager) deployApp(ctx context.Context, d *deployment) (string, error) {
	settings := *d.opts.app
	batch, err := randomSecret()
	if err != nil {
		return AppPart, fmt.Errorf("%w: name the invoices: %w", ErrLabFault, err)
	}
	for i, sat := range settings.Steps.Prices() {
		invoice, err := m.shopInvoice(ctx, d.kc, d.ns, fmt.Sprintf("a21-app-%s-%d", batch[:8], i+1), sat)
		if err != nil {
			return "cln", err
		}
		settings.Invoices = append(settings.Invoices, invoice)
	}
	raw, err := json.Marshal(settings)
	if err != nil {
		return AppPart, fmt.Errorf("encode the settings of %s: %w", AppPart, err)
	}
	if err := m.createSecret(ctx, d.kc, d.ns, appSecretName, map[string][]byte{appSettingsKey: raw}); err != nil {
		return AppPart, err
	}
	image := d.opts.Manifest.Components[AppPart]
	args := m.partArgs(d.kc, d.ns, AppPart, d.charts, AppPart,
		"--set-string", "image.repository="+image.Repository,
		"--set-string", "image.tag="+image.Tag,
		"--set-string", "secretName="+appSecretName,
	)
	if err := m.installRelease(ctx, d.kc, d.ns, AppPart, args); err != nil {
		return AppPart, fmt.Errorf("helm install %s: %w", AppPart, err)
	}
	return AppPart, nil
}

// Purchase is one purchase that the app sent a request to pay for. Belief is the last thing it held true about the payment,
// and Over is when it was done with it, or zero.
type Purchase struct {
	Number  int
	Invoice string
	Belief  app.Belief
	Because string
	Over    time.Time
}

// Progress is how far the app got by its own log. Sent has the id of every request it handed to a relay,
// and Refused what a relay said that did not take one.
type Progress struct {
	Purchases []Purchase
	Sent      []string
	Refused   map[string]string
}

func (p Progress) over() int {
	return len(slices.DeleteFunc(slices.Clone(p.Purchases), func(one Purchase) bool { return one.Over.IsZero() }))
}

// Progress leaves out a purchase that the app gave up without asking for the payment, because it shows nothing.
func (m *Manager) Progress(ctx context.Context, namespace string) (Progress, error) {
	kc, ns, err := m.labTarget(namespace)
	if err != nil {
		return Progress{}, err
	}
	raw, err := m.runner.Run(ctx, "kubectl", m.kubectlArgs(kc, "-n", ns, "logs", "deploy/"+AppPart, "--tail=-1")...)
	if err != nil {
		return Progress{}, fmt.Errorf("read the log of %s: %w", AppPart, err)
	}
	return readProgress(raw), nil
}

type appLine struct {
	Time     time.Time  `json:"time"`
	Msg      string     `json:"msg"`
	Method   string     `json:"method"`
	Purchase int        `json:"purchase"`
	Request  string     `json:"request"`
	Accepted *bool      `json:"accepted"`
	Says     string     `json:"says"`
	Invoice  string     `json:"invoice"`
	Belief   app.Belief `json:"belief"`
	Because  string     `json:"because"`
}

func readProgress(raw []byte) Progress {
	out, asked := Progress{Refused: map[string]string{}}, map[int]*Purchase{}
	for one := range bytes.Lines(raw) {
		var line appLine
		if json.Unmarshal(one, &line) != nil {
			continue
		}
		p := asked[line.Purchase]
		switch {
		case line.Msg == "sent":
			if !slices.Contains(out.Sent, line.Request) {
				out.Sent = append(out.Sent, line.Request)
			}
			if line.Method == "pay_invoice" && p == nil {
				asked[line.Purchase] = &Purchase{Number: line.Purchase, Invoice: line.Invoice}
			}
		case line.Msg == "received" && line.Accepted != nil && !*line.Accepted:
			out.Refused[line.Request] = line.Says
		case p == nil:
		case line.Msg == "believes":
			p.Belief, p.Because = line.Belief, line.Because
		case line.Msg == "purchase over":
			p.Over = line.Time
		}
	}
	for _, number := range slices.Sorted(maps.Keys(asked)) {
		out.Purchases = append(out.Purchases, *asked[number])
	}
	return out
}

func (m *Manager) shopInvoice(ctx context.Context, kc, ns, label string, sat int) (app.Invoice, error) {
	out, err := m.clnCLI(ctx, kc, ns, clnAliceNode, "invoice", strconv.Itoa(sat*1000), label, "area21 shop")
	if err != nil {
		return app.Invoice{}, fmt.Errorf("cln-alice invoice: %w", err)
	}
	var invoice app.Invoice
	if err := json.Unmarshal(out, &invoice); err != nil {
		return app.Invoice{}, fmt.Errorf("cln-alice parse invoice: %w", err)
	}
	if invoice.Bolt11 == "" || invoice.Hash == "" {
		return app.Invoice{}, errors.New("cln-alice returned an incomplete invoice")
	}
	return invoice, nil
}
