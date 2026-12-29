package app

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"slices"
	"sync"
	"time"

	"fiatjaf.com/nostr"
	"github.com/gugabfigueiredo/area21/internal/nwc"
)

const (
	// SettingsEnv names the file with the Settings.
	SettingsEnv = "A21_APP_SETTINGS"
	// BookEnv names the file in which the app remembers what it did.
	BookEnv = "A21_APP_BOOK"

	payInvoice    = "pay_invoice"
	lookupInvoice = "lookup_invoice"
)

var errStopped = errors.New("stopped before an answer came")

// Settings is what a user gives the app: the connection of the wallet, what to buy, and the invoices of the shop.
type Settings struct {
	Connection string    `json:"connection"`
	Steps      Steps     `json:"steps"`
	Invoices   []Invoice `json:"invoices"`
}

// Invoice is one bill of the shop.
type Invoice struct {
	Bolt11 string `json:"bolt11"`
	Hash   string `json:"payment_hash"`
}

// App buys what its steps say and logs what it sent, received and believes.
type App struct {
	purchases []purchase
	invoices  []Invoice
	book      *book
	log       *slog.Logger
	links     []*link

	mu       sync.Mutex
	wallet   nwc.Connection
	infoAt   nostr.Timestamp
	requests map[string]*request
	waiting  string
	answers  chan nwc.Reply
	changed  chan struct{}

	sending    sync.Mutex
	pending    *nostr.Event
	pendingLog *slog.Logger
	reached    map[*link]bool
}

type request struct {
	method     string
	encryption string
	answered   bool
}

type outcome struct {
	belief  Belief
	because string
	final   bool
}

// New prepares an app. What it did before is read from the book at bookPath.
func New(settings Settings, bookPath string, log io.Writer) (*App, error) {
	if err := settings.Steps.Validate(); err != nil {
		return nil, err
	}
	purchases := settings.Steps.purchases()
	if needed := len(settings.Steps.Prices()); len(settings.Invoices) != needed || needed == 0 {
		return nil, fmt.Errorf("the steps need %d invoices, got %d", needed, len(settings.Invoices))
	}
	wallet, err := nwc.Parse(settings.Connection)
	if err != nil {
		return nil, fmt.Errorf("wallet connection: %w", err)
	}
	if len(wallet.Relays) == 0 {
		return nil, errors.New("wallet connection: it names no relay")
	}
	b, err := openBook(bookPath, purchases)
	if err != nil {
		return nil, err
	}
	a := &App{
		purchases: purchases, invoices: settings.Invoices, book: b, wallet: wallet, log: slog.New(slog.NewJSONHandler(log, nil)),
		requests: map[string]*request{}, answers: make(chan nwc.Reply, 1), changed: make(chan struct{}),
	}
	for _, e := range b.Purchases {
		for _, p := range e.Invoices {
			for _, r := range p.Requests {
				a.requests[r.ID] = &request{method: r.Method, encryption: r.Encryption, answered: r.Answered}
			}
		}
	}
	filters := []any{
		map[string]any{"kinds": []int{int(nostr.KindNWCWalletInfo)}, "authors": []string{wallet.Wallet.Hex()}},
		map[string]any{"kinds": []int{int(nostr.KindNWCWalletResponse)}, "authors": []string{wallet.Wallet.Hex()}, "#p": []string{wallet.Client.Hex()}},
	}
	for _, url := range wallet.Relays {
		a.links = append(a.links, &link{url: url, filters: filters, log: a.log, receive: a.receive, connected: a.catchUp, silence: silenceLimit})
	}
	return a, nil
}

// Run follows the steps and then stays connected until ctx ends, so that late answers are seen.
func (a *App) Run(ctx context.Context) error {
	ctx, cancel := context.WithCancel(ctx)
	var links sync.WaitGroup
	for _, l := range a.links {
		links.Go(func() { l.run(ctx) })
	}
	defer links.Wait()
	defer cancel()
	for _, p := range a.purchases {
		if err := a.buy(ctx, p); err != nil {
			return err
		}
		if ctx.Err() != nil {
			return nil
		}
	}
	a.log.Info("all steps done")
	<-ctx.Done()
	return nil
}

func (a *App) buy(ctx context.Context, p purchase) error {
	e := &a.book.Purchases[p.number-1]
	if e.Done {
		return nil
	}
	log := a.log.With("purchase", p.number, "step", p.step, "sat", p.Pay)
	if e.Rounds == 0 {
		pause(ctx, time.Duration(p.Wait))
	} else {
		log.Info("started again in the middle of this purchase", "rounds", e.Rounds)
	}
	current := 0
	for e.Rounds <= p.reactions() {
		if ctx.Err() != nil {
			return nil
		}
		method := payInvoice
		if e.Rounds > 0 && p.NoAnswer == Ask {
			method = lookupInvoice
		}
		if p.NoAnswer == NewInvoice {
			current = e.Rounds
		}
		e.Rounds++
		final, err := a.try(ctx, log, &e.Invoices[current], a.invoices[p.invoices[current]], method, time.Duration(p.Within))
		switch {
		case errors.Is(err, errStopped):
			return nil
		case err != nil:
			return err
		}
		if final {
			break
		}
	}
	a.settle(log, e, p)
	e.Done = true
	if err := a.book.save(); err != nil {
		return err
	}
	log.Info("purchase over", "belief", e.belief())
	return nil
}

// try asks once and takes the whole of within for it, unless the answer settles the payment.
func (a *App) try(ctx context.Context, log *slog.Logger, p *paper, invoice Invoice, method string, within time.Duration) (final bool, err error) {
	round, cancel := context.WithTimeout(ctx, within)
	defer cancel()
	out, err := a.ask(round, log, p, invoice, method, within)
	if err != nil {
		return false, err
	}
	a.believe(log, p, invoice, out)
	if out.final {
		return true, nil
	}
	if err := a.book.save(); err != nil {
		return false, err
	}
	<-round.Done()
	return false, nil
}

func (a *App) settle(log *slog.Logger, e *entry, p purchase) {
	for i := range e.Invoices {
		if invoice := &e.Invoices[i]; invoice.Belief == "" && invoice.paymentSent() {
			a.believe(log, invoice, a.invoices[p.invoices[i]], outcome{belief: Unknown, because: "it stopped before an answer came"})
		}
	}
}

func (a *App) believe(log *slog.Logger, p *paper, invoice Invoice, out outcome) {
	p.Belief = out.belief
	log.Info("believes", "invoice", invoice.Hash, "belief", out.belief, "because", out.because)
}

// ask returns errStopped when the app was stopped before an answer came.
func (a *App) ask(round context.Context, log *slog.Logger, p *paper, invoice Invoice, method string, within time.Duration) (outcome, error) {
	wallet, why := a.waitReady(round)
	if why != "" {
		return unanswered(round, p, why)
	}
	params := map[string]any{"invoice": invoice.Bolt11}
	if method == lookupInvoice {
		params = map[string]any{"payment_hash": invoice.Hash}
	}
	ev, err := wallet.Request(method, params)
	if err != nil {
		return outcome{}, err
	}
	id := ev.ID.Hex()
	if method == payInvoice {
		p.Belief = ""
	}
	p.Requests = append(p.Requests, asked{ID: id, Method: method, Encryption: wallet.Encryption})
	if err := a.book.save(); err != nil {
		return outcome{}, err
	}
	a.expect(id, &request{method: method, encryption: wallet.Encryption})
	defer a.stopWaiting()
	a.publish(log.With("method", method, "request", id, "invoice", invoice.Hash), ev)
	defer a.stopSending()

	var reply nwc.Reply
	answered := true
	select {
	case reply = <-a.answers:
	case <-round.Done():
		reply, answered = a.stopWaiting()
	}
	if !answered {
		return unanswered(round, p, "no answer within "+within.String())
	}
	p.Requests[len(p.Requests)-1].Answered = true
	return judge(method, reply, invoice), nil
}

func unanswered(round context.Context, p *paper, why string) (outcome, error) {
	if !errors.Is(round.Err(), context.DeadlineExceeded) {
		return outcome{}, errStopped
	}
	if !p.paymentSent() {
		return outcome{belief: NotPaid, because: "no request to pay it was sent: " + why}, nil
	}
	return outcome{belief: Unknown, because: why}, nil
}

// WHY: NIP-47 has no error that means "maybe paid", so the app takes any error of pay_invoice for "not paid", as its text invites to https://github.com/nostr-protocol/nips/blob/master/47.md
func judge(method string, reply nwc.Reply, invoice Invoice) outcome {
	if reply.Error != nil {
		because := fmt.Sprintf("wallet refused %s: %s: %s", method, reply.Error.Code, reply.Error.Message)
		if method == payInvoice || reply.Error.Code == "NOT_FOUND" {
			return outcome{belief: NotPaid, because: because, final: method == payInvoice}
		}
		return outcome{belief: Unknown, because: because}
	}
	var result struct {
		Preimage  string `json:"preimage"`
		State     string `json:"state"`
		SettledAt int64  `json:"settled_at"`
	}
	if err := json.Unmarshal(reply.Result, &result); err != nil {
		return outcome{belief: Unknown, because: "the result makes no sense: " + err.Error(), final: method == payInvoice}
	}
	proven := proves(result.Preimage, invoice.Hash)
	switch {
	case method == payInvoice && proven:
		return outcome{belief: Paid, because: "wallet answered with the preimage", final: true}
	case method == payInvoice:
		return outcome{belief: Unknown, because: "wallet says paid, but its preimage does not fit the invoice", final: true}
	case result.State == "failed":
		return outcome{belief: NotPaid, because: "wallet looked it up: failed", final: true}
	case (result.State == "settled" || result.State == "" && result.SettledAt > 0) && proven:
		return outcome{belief: Paid, because: "wallet looked it up: settled, with the preimage", final: true}
	}
	return outcome{belief: Unknown, because: fmt.Sprintf("wallet looked it up: state %q, preimage fits: %t", result.State, proven)}
}

func proves(preimage, hash string) bool {
	raw, err := hex.DecodeString(preimage)
	if err != nil || len(raw) != sha256.Size {
		return false
	}
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:]) == hash
}

func (a *App) publish(log *slog.Logger, ev nostr.Event) {
	a.sending.Lock()
	defer a.sending.Unlock()
	a.pending, a.pendingLog, a.reached = &ev, log, map[*link]bool{}
	reached := []string{}
	for _, l := range a.links {
		if err := l.publish(ev); err != nil {
			log.Info("not sent", "relay", l.url, "err", err.Error())
			continue
		}
		a.reached[l] = true
		reached = append(reached, l.url)
	}
	if len(reached) > 0 {
		log.Info("sent", "relays", reached)
	}
}

func (a *App) stopSending() {
	a.sending.Lock()
	defer a.sending.Unlock()
	a.pending = nil
}

// catchUp hands a relay that has just connected the request that waits for its answer, unless it got it before.
func (a *App) catchUp(l *link) {
	a.announce()
	a.sending.Lock()
	defer a.sending.Unlock()
	if a.pending == nil || a.reached[l] {
		return
	}
	if err := l.publish(*a.pending); err != nil {
		a.pendingLog.Info("not sent", "relay", l.url, "err", err.Error())
		return
	}
	a.reached[l] = true
	a.pendingLog.Info("sent", "relays", []string{l.url})
}

// waitReady waits for a relay and for the info event of the wallet. It says what was missing when ctx ends first.
func (a *App) waitReady(ctx context.Context) (nwc.Connection, string) {
	for {
		a.mu.Lock()
		wallet, changed := a.wallet, a.changed
		a.mu.Unlock()
		connected := slices.ContainsFunc(a.links, (*link).open)
		if connected && wallet.Encryption != "" {
			return wallet, ""
		}
		select {
		case <-changed:
		case <-ctx.Done():
			if !connected {
				return nwc.Connection{}, "no relay was reachable"
			}
			return nwc.Connection{}, "the relay has no info event of the wallet"
		}
	}
}

func (a *App) announce() {
	a.mu.Lock()
	defer a.mu.Unlock()
	close(a.changed)
	a.changed = make(chan struct{})
}

func (a *App) expect(id string, r *request) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.waiting, a.requests[id] = id, r
}

// stopWaiting returns the answer that came while the app was giving up on it, if any.
func (a *App) stopWaiting() (nwc.Reply, bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.waiting = ""
	select {
	case reply := <-a.answers:
		return reply, true
	default:
		return nwc.Reply{}, false
	}
}

func (a *App) receive(relay string, ev nostr.Event) {
	log := a.log.With("relay", relay, "kind", int(ev.Kind), "event", ev.ID.Hex())
	if ev.Kind == nostr.KindNWCWalletInfo {
		a.learn(log, ev)
		return
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	id := ""
	if tag := ev.Tags.Find("e"); tag != nil {
		id = tag[1]
	}
	r, mine := a.requests[id]
	if !mine {
		log.Info("received", "request", id, "did", "ignored", "because", "it answers no request of this app")
		return
	}
	log = log.With("request", id, "method", r.method)
	wallet := a.wallet
	wallet.Encryption = r.encryption
	sent, err := nostr.IDFromHex(id)
	if err != nil {
		log.Info("received", "did", "ignored", "because", err.Error())
		return
	}
	reply, err := wallet.Open(ev, sent, r.method)
	if err != nil {
		log.Info("received", "did", "ignored", "because", err.Error())
		return
	}
	if reply.Error != nil {
		log = log.With("error", reply.Error.Code)
	}
	switch {
	case r.answered:
		log.Info("received", "did", "ignored", "because", "answered before")
	case id != a.waiting:
		r.answered = true
		log.Info("received", "did", "ignored", "because", "too late")
	default:
		r.answered = true
		log.Info("received", "did", "taken")
		a.answers <- reply
	}
}

func (a *App) learn(log *slog.Logger, ev nostr.Event) {
	a.mu.Lock()
	wallet := a.wallet.Wallet
	a.mu.Unlock()
	if err := nwc.CheckInfo(ev, wallet); err != nil {
		log.Info("received", "did", "ignored", "because", err.Error())
		return
	}
	mode, err := nwc.ChooseEncryption(ev)
	if err != nil {
		log.Info("received", "did", "ignored", "because", err.Error())
		return
	}
	if !a.takeInfo(mode, ev.CreatedAt) {
		log.Info("received", "did", "ignored", "because", "not newer than the info event it has")
		return
	}
	log.Info("received", "did", "taken", "encryption", mode)
	a.announce()
}

func (a *App) takeInfo(mode string, at nostr.Timestamp) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	if at <= a.infoAt {
		return false
	}
	a.wallet.Encryption, a.infoAt = mode, at
	return true
}
