package lab

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/gugabfigueiredo/area21/internal/lights"
	"github.com/gugabfigueiredo/area21/internal/nwc"
)

const (
	watchEvery = time.Second
	lookEvery  = 250 * time.Millisecond
	askLimit   = 10 * time.Second
	readyLimit = 15 * time.Second
	// WHY: lncli gives the newest payments first when it is given a limit https://lightning.engineering/api-docs/api/lnd/lightning/list-payments/
	mostPayments = "500"
)

// ErrWatchEnded reports that the lab went away while it was watched.
var ErrWatchEnded = errors.New("the watch ends here")

// Light is one warning about a lab.
type Light = lights.Light

// WatchOptions configures a watch. Purchases is how many payments are expected, 0 when unknown. App is the name of the app that
// it is about: what is only about others is still reported, but aside, and does not count. Empty makes it about all of them.
// Ready is called once every source answers, or after a while when some do not; without it, a notice says so.
type WatchOptions struct {
	Purchases int
	App       string
	Report    func(Light)
	Ready     func()
}

// WatchSummary is what a watch saw. Open requests and payments had no known end when it ended, Acted has the steps of each
// hostile relay that did something, Missed those that the app may not have met because others were there, Seen the ids of requests, Waiting the hashes of invoices that a wallet may still be
// asked to pay, Paid of those known as paid at Until, Payments what the nodes sent, and Restarted the parts that were started again.
type WatchSummary struct {
	Requests                    int
	Watch, Danger, Harm, Blinds int
	Open                        int
	Acted, Missed               map[string][]int
	Seen, Waiting, Paid         map[string]bool
	Payments                    []lights.Payment
	Restarted                   []string
	Until                       time.Time
	// Known tells whether a21 has ever had the connection of the app that the watch is about, so that it can tell others from it.
	Known bool
	// Unmarked counts the lights that were reported as if they were about the app, and turned out to be about others.
	Unmarked int
}

// sealedMessage waits for the connection that opens it, because an app may ask before a21 has read that.
type sealedMessage struct {
	lights.Message
	content string
}

type watcher struct {
	m       *Manager
	kc, ns  string
	start   time.Time
	opts    WatchOptions
	sources sync.WaitGroup

	mu       sync.Mutex
	board    *lights.Board
	keys     map[string]nwc.Connection
	sealed   map[string][]sealedMessage
	up       map[string]bool
	running  map[string]context.CancelFunc
	starting map[string]bool
	polled   bool
	ready    chan struct{}
	once     sync.Once
}

// Watch only reads: it reports the first signs that payments in a lab go wrong until ctx ends or the lab does.
func (m *Manager) Watch(ctx context.Context, namespace string, opts WatchOptions) (WatchSummary, error) {
	kc, ns, err := m.labTarget(namespace)
	if err != nil {
		return WatchSummary{}, err
	}
	if err := m.requireManagedNamespace(ctx, kc, ns); err != nil {
		return WatchSummary{}, err
	}
	now := m.opts.Now()
	w := &watcher{
		m: m, kc: kc, ns: ns, start: now, opts: opts, board: lights.NewBoard(now, opts.Purchases), keys: map[string]nwc.Connection{},
		sealed: map[string][]sealedMessage{}, running: map[string]context.CancelFunc{}, starting: map[string]bool{}, ready: make(chan struct{}),
	}
	w.board.Focus(opts.App)
	return w.run(ctx)
}

func (w *watcher) run(ctx context.Context) (WatchSummary, error) {
	ctx, cancel := context.WithCancel(ctx)
	var ended error
	w.sources.Go(func() {
		defer cancel()
		ended = w.poll(ctx)
	})
	w.sources.Go(func() { w.announce(ctx) })
	tick := time.NewTicker(lookEvery)
	defer tick.Stop()
	for ctx.Err() == nil {
		select {
		case <-ctx.Done():
		case <-tick.C:
			w.look()
		}
	}
	w.sources.Wait()
	w.look()
	w.mu.Lock()
	defer w.mu.Unlock()
	acted, missed := w.board.Acted()
	return WatchSummary{
		Open: w.board.Open(), Acted: acted, Missed: missed, Seen: w.board.Seen(), Waiting: w.board.Waiting(), Restarted: w.board.Restarted(), Paid: w.board.Paid(), Payments: w.board.Payments(), Until: w.board.SeenUntil(),
		Requests: w.board.Requests(), Watch: w.board.Count(lights.Watch), Danger: w.board.Count(lights.Danger),
		Harm: w.board.Count(lights.Harm), Blinds: w.board.Count(lights.Blind), Known: w.board.Knows(), Unmarked: w.board.Unmarked(),
	}, ended
}

func (w *watcher) look() {
	w.mu.Lock()
	found := w.board.Look(w.m.opts.Now())
	w.mu.Unlock()
	for _, light := range found {
		w.opts.Report(light)
	}
}

func (w *watcher) tell(change func(b *lights.Board)) {
	w.mu.Lock()
	defer w.mu.Unlock()
	change(w.board)
}

func (w *watcher) blind(ctx context.Context, source, part string, err error) {
	if ctx.Err() != nil {
		return
	}
	reason := ""
	if err != nil {
		reason = firstLine(err.Error())
	}
	w.tell(func(b *lights.Board) { b.Blind(source, part, reason, w.m.opts.Now()) })
}

func (w *watcher) announce(ctx context.Context) {
	said := "watching " + w.ns
	select {
	case <-ctx.Done():
		return
	case <-w.ready:
	case <-time.After(readyLimit):
		said += ", but not every source answers yet"
		if w.opts.Ready != nil {
			w.m.opts.Notice(said)
		}
	}
	if w.opts.Ready != nil {
		w.opts.Ready()
		return
	}
	w.m.opts.Notice(said + "; press Ctrl-C to stop")
}

// settled notes that a source of the first poll can be read.
func (w *watcher) settled(source string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	delete(w.starting, source)
	if w.polled && len(w.starting) == 0 {
		w.once.Do(func() { close(w.ready) })
	}
}

func (w *watcher) poll(ctx context.Context) error {
	for ctx.Err() == nil {
		began := time.Now()
		if err := w.readLab(ctx); err != nil {
			return err
		}
		select {
		case <-ctx.Done():
		case <-time.After(watchEvery - time.Since(began)):
		}
	}
	return nil
}

// readLab returns an error only when there is no lab to watch any more.
func (w *watcher) readLab(ctx context.Context) error {
	limited, cancel := context.WithTimeout(ctx, askLimit)
	defer cancel()
	item, err := w.m.managedNamespace(limited, w.kc, w.ns)
	switch {
	case errors.Is(err, ErrNamespaceNotFound), errors.Is(err, ErrUnmanagedTarget):
		return fmt.Errorf("%w: %w", ErrWatchEnded, err)
	case err == nil && item.Status.Phase == "Terminating":
		return fmt.Errorf("%w: %s is being deleted", ErrWatchEnded, w.ns)
	}
	var deployments []k8sDeployment
	var pods []surfacePod
	if err == nil {
		deployments, err = w.m.deploymentsOf(limited, w.kc, w.ns)
	}
	if err == nil {
		pods, err = w.m.surfacePods(limited, w.kc, w.ns)
	}
	w.blind(ctx, "the state of the parts", "", err)
	if err != nil {
		return nil
	}
	parts, present := partsNow(deployments, pods), membersByLab(deployments)[w.ns]
	w.tell(func(b *lights.Board) {
		unused := present.notUsedBy(w.opts.App)
		b.Unused(unused)
		for _, wallet := range present.all(RoleWallet) {
			if unused[wallet.name] {
				b.Beside(wallet.name, relayNames(wallet.relays))
			}
		}
		b.Parts(w.m.opts.Now(), parts)
	})
	up := map[string]bool{}
	for _, part := range parts {
		up[part.Name] = part.Running
	}
	w.followRelays(ctx, present, up)

	var asking sync.WaitGroup
	for _, wallet := range present.all(RoleWallet) {
		asking.Go(func() { w.readConnections(ctx, limited, wallet.name, present) })
	}
	for name, ask := range w.nodes(present) {
		if running, there := up[name]; there {
			asking.Go(func() { w.askNode(ctx, limited, name, running, ask) })
		}
	}
	asking.Wait()
	w.mu.Lock()
	w.polled = true
	w.mu.Unlock()
	w.settled("")
	return nil
}

func partsNow(deployments []k8sDeployment, pods []surfacePod) []lights.Part {
	out := make([]lights.Part, 0, len(deployments))
	for _, d := range deployments {
		pod, found := podOf(d, pods)
		state := d.state(pod, found)
		out = append(out, lights.Part{Name: d.Metadata.Name, State: state, Running: state == stateRunning, Pod: pod.Metadata.UID, Restarts: pod.restarts(), Since: pod.since()})
	}
	return out
}

func (w *watcher) followRelays(ctx context.Context, present members, up map[string]bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.up = up
	for _, relay := range present.relays() {
		if relay.component == HostileRelay {
			for _, behind := range present.relays() {
				if slices.Contains(present.usingRelay(behind.name), relay.name) {
					w.board.Relay(relay.name, behind.name)
				}
			}
		}
		if w.running[relay.name] != nil || !up[relay.name] {
			continue
		}
		own, cancel := context.WithCancel(ctx)
		w.running[relay.name] = cancel
		if !w.polled {
			w.starting[relay.name] = true
		}
		follow := w.listen
		if relay.component == HostileRelay {
			follow = w.readLog
		}
		w.sources.Go(func() { follow(own, relay.name) })
	}
	for name, stop := range w.running {
		if _, there := present.named(name); !there {
			stop()
			delete(w.running, name)
		}
	}
}

func (w *watcher) readConnections(ctx, limited context.Context, wallet string, present members) {
	source := "the connections of " + wallet
	out, err := w.m.runner.Run(limited, "kubectl", w.m.kubectlArgs(w.kc, "-n", w.ns, "get", "secret", wallet+connectionsSuffix, "--ignore-not-found=true", "-o", "json")...)
	if err != nil {
		w.blind(ctx, source, wallet, err)
		return
	}
	var secret struct {
		Data map[string]string `json:"data"`
	}
	if len(out) > 0 {
		if err := json.Unmarshal(out, &secret); err != nil {
			w.blind(ctx, source, wallet, errors.New("they are not readable"))
			return
		}
	}
	var invalid error
	for grant, encoded := range secret.Data {
		raw, err := base64.StdEncoding.DecodeString(encoded)
		if err != nil {
			continue
		}
		connection, err := nwc.Parse(string(raw))
		if err != nil {
			invalid = fmt.Errorf("the connection %s is not valid", grant)
			continue
		}
		app := ""
		if m, ok := present.named(grant); ok && m.role == RoleApp && m.uses == wallet {
			app = m.name
		}
		w.tell(func(b *lights.Board) {
			key := connection.Client.Hex()
			w.keys[key] = connection
			for _, m := range w.sealed[key] {
				w.read(&m.Message, m.content)
				b.See(m.Message)
			}
			delete(w.sealed, key)
			b.Connect(key, lights.Client{
				Name: fmt.Sprintf("the app with the connection %q of %s", grant, wallet), App: app, Wallet: connection.Wallet.Hex(), Relays: relayNames(connection.Relays),
			})
		})
	}
	w.blind(ctx, source, wallet, invalid)
}

func relayNames(addresses []string) []string {
	out := make([]string, 0, len(addresses))
	for _, address := range addresses {
		if u, err := url.Parse(address); err == nil {
			out = append(out, strings.TrimSuffix(u.Hostname(), "."+Domain))
		}
	}
	return out
}

type askNode func(ctx context.Context) (lights.Report, error)

func (w *watcher) nodes(present members) map[string]askNode {
	out := map[string]askNode{}
	if shop, ok := present.filling(RoleShopNode); ok {
		releases, _ := partReleases(shop.role, shop.name)
		for _, release := range releases {
			out[release] = w.m.lightning(w.kc, w.ns, shop.component, release).invoices
		}
	}
	for _, node := range present.all(RoleWalletNode) {
		out[node.name] = w.m.lightning(w.kc, w.ns, node.component, node.name).payments
	}
	return out
}

func (w *watcher) askNode(ctx, limited context.Context, name string, running bool, ask askNode) {
	source := "the payments at " + name
	if !running {
		w.blind(ctx, source, name, errors.New(name+" is not running"))
		return
	}
	asked := w.m.opts.Now()
	report, err := ask(limited)
	w.blind(ctx, source, name, err)
	if err != nil {
		return
	}
	report.Node, report.Asked = name, asked
	w.tell(func(b *lights.Board) { b.Node(report) })
}

func (m *Manager) clnInvoices(ctx context.Context, kc, ns, node string) (lights.Report, error) {
	out, err := m.clnCLI(ctx, kc, ns, node, "listinvoices")
	if err != nil {
		return lights.Report{}, fmt.Errorf("%s listinvoices: %w", node, err)
	}
	var list struct {
		Invoices []struct {
			Bolt11 string `json:"bolt11"`
			Hash   string `json:"payment_hash"`
			Msat   int64  `json:"amount_msat"`
			Status string `json:"status"`
			PaidAt int64  `json:"paid_at"`
		} `json:"invoices"`
	}
	if err := json.Unmarshal(out, &list); err != nil {
		return lights.Report{}, fmt.Errorf("decode %s listinvoices: %w", node, err)
	}
	var report lights.Report
	for _, i := range list.Invoices {
		invoice := lights.Invoice{Bolt11: i.Bolt11, Hash: i.Hash, Msat: i.Msat, Paid: i.Status == "paid"}
		if i.PaidAt > 0 {
			invoice.PaidAt = time.Unix(i.PaidAt, 0)
		}
		report.Invoices = append(report.Invoices, invoice)
	}
	return report, nil
}

func (m *Manager) lndInvoices(ctx context.Context, kc, ns, node string) (lights.Report, error) {
	var list struct {
		Invoices []struct {
			Bolt11 string `json:"payment_request"`
			Hash   string `json:"r_hash"`
			Msat   int64  `json:"value_msat,string"`
			State  string `json:"state"`
			PaidAt int64  `json:"settle_date,string"`
		} `json:"invoices"`
	}
	if err := m.lndJSON(ctx, kc, ns, node, &list, "listinvoices", "--max_invoices", mostPayments); err != nil {
		return lights.Report{}, err
	}
	var report lights.Report
	for _, i := range list.Invoices {
		invoice := lights.Invoice{Bolt11: i.Bolt11, Hash: i.Hash, Msat: i.Msat, Paid: i.State == "SETTLED"}
		if invoice.Paid {
			invoice.PaidAt = time.Unix(i.PaidAt, 0)
		}
		report.Invoices = append(report.Invoices, invoice)
	}
	return report, nil
}

func (m *Manager) lndPayments(ctx context.Context, kc, ns, node string) (lights.Report, error) {
	var list struct {
		Payments []struct {
			Bolt11  string `json:"payment_request"`
			Hash    string `json:"payment_hash"`
			Msat    string `json:"value_msat"`
			Status  string `json:"status"`
			Started string `json:"creation_time_ns"`
			Tries   []struct {
				Status string `json:"status"`
				Ended  string `json:"resolve_time_ns"`
			} `json:"htlcs"`
		} `json:"payments"`
	}
	if err := m.lndJSON(ctx, kc, ns, node, &list, "listpayments", "--include_incomplete", "--max_payments", mostPayments); err != nil {
		return lights.Report{}, err
	}
	states := map[string]lights.PaymentState{"SUCCEEDED": lights.Succeeded, "FAILED": lights.Failed}
	var report lights.Report
	for _, p := range list.Payments {
		started, err := strconv.ParseInt(p.Started, 10, 64)
		if err != nil {
			return lights.Report{}, fmt.Errorf("decode lnd listpayments: start time %q", p.Started)
		}
		msat, err := strconv.ParseInt(p.Msat, 10, 64)
		if err != nil {
			return lights.Report{}, fmt.Errorf("decode lnd listpayments: value %q", p.Msat)
		}
		state, ended := states[p.Status]
		if !ended {
			state = lights.UnderWay
		}
		payment := lights.Payment{Bolt11: p.Bolt11, Hash: p.Hash, Msat: msat, State: state, Started: time.Unix(0, started)}
		for _, try := range p.Tries {
			nanos, err := strconv.ParseInt(try.Ended, 10, 64)
			if ended := time.Unix(0, nanos); err == nil && try.Status == "SUCCEEDED" && ended.After(payment.Ended) {
				payment.Ended = ended
			}
		}
		report.Payments = append(report.Payments, payment)
	}
	return report, nil
}

func firstLine(text string) string {
	line, _, _ := strings.Cut(strings.TrimSpace(text), "\n")
	return line
}
