// Package lights judges what was seen in a lab and lights a warning at the first sign that a payment goes wrong.
// It only gets facts from outside the app, in any order, and judges all of them again on every look.
package lights

import (
	"maps"
	"slices"
	"strings"
	"time"
)

const (
	// KindRequest is the kind of an event that asks a wallet for something.
	KindRequest = 23194
	// KindAnswer is the kind of an event with which a wallet answers.
	KindAnswer = 23195

	payInvoice    = "pay_invoice"
	lookupInvoice = "lookup_invoice"
)

// Message is one event as an honest relay hands it to anybody. Request and Reply are nil when a21 cannot read it.
type Message struct {
	At      time.Time
	Relay   string
	ID      string
	Kind    int
	Author  string
	To      string
	Answers string
	Request *Request
	Reply   *Reply
}

// Request is what an app asked a wallet.
type Request struct {
	Method string
	Bolt11 string
	Hash   string
}

// Claim is what an answer says about a payment.
type Claim string

const (
	Paid    Claim = "paid"
	NotPaid Claim = "not paid"
	Unclear Claim = "unclear"
)

// Reply is what a wallet answered. Text is its code or state in its own words.
type Reply struct {
	Claim Claim
	Text  string
}

// Passage is one line in the log of a hostile relay. Kind is 0 when the message is not an event.
type Passage struct {
	At         time.Time
	Relay      string
	FromClient bool
	Type       string
	ID         string
	Kind       int
	Author     string
	To         string
	Answers    string
	Did        string
	Undone     string
	Step       int
}

// What a hostile relay can do with a message.
const (
	Passed   = "passed"
	Dropped  = "dropped"
	HeldBack = "held back"
	Delayed  = "delayed"
	Repeated = "repeated"
	Changed  = "changed"
	HungUp   = "hung up"
)

// What a hostile relay cannot do for a client, as Undone of a Passage that is about no message.
const (
	NoRelayBehind = "no relay behind this one"
	Unconfirmed   = "left without an answer to every event"
)

func (p Passage) arrived() bool {
	return p.Undone == "" && (p.Did == Passed || p.Did == Delayed || p.Did == Repeated)
}

// Client is an app that holds a connection which the lab handed out. Relays are the names of the relays in it,
// and App is the name of the part that has it, when one has.
type Client struct {
	Name   string
	App    string
	Wallet string
	Relays []string
}

// Invoice is a bill as the node that made it knows it.
type Invoice struct {
	Bolt11 string
	Hash   string
	Msat   int64
	Paid   bool
	PaidAt time.Time
}

// PaymentState is how far a payment is at the node that sends it.
type PaymentState string

const (
	Succeeded PaymentState = "succeeded"
	UnderWay  PaymentState = "under way"
	Failed    PaymentState = "failed"
)

// Payment is a payment as the node that sends it knows it. Rounded is how much later than Started and Ended things may have happened,
// for a node that leaves out fractions of a second. Tries counts how often the node began it, or is 0 when it does not say.
type Payment struct {
	Bolt11  string
	Hash    string
	Msat    int64
	State   PaymentState
	Started time.Time
	Rounded time.Duration
	Tries   int
	Ended   time.Time
}

// begunAfter tells whether the payment can have begun after t.
func (p Payment) begunAfter(t time.Time) bool { return p.Started.Add(p.Rounded).After(t) }

// Report is everything one node knew. Asked is when a21 asked, so what happened later is not in it.
type Report struct {
	Node     string
	Asked    time.Time
	Invoices []Invoice
	Payments []Payment
}

// Part is how one part of the lab is doing.
type Part struct {
	Name     string
	State    string
	Running  bool
	Pod      string
	Restarts int
	Since    time.Time
}

// Board holds every fact and which lights are on. It is not safe for use by several goroutines.
type Board struct {
	start     time.Time
	purchases int

	behind   map[string]string
	clients  map[string]Client
	events   map[string]*event
	order    []*event
	reports  map[string]Report
	paidAt   map[string]time.Time
	parts    map[string]Part
	blind    map[string]string
	gaps     []gap
	fresh    []Light
	lit      map[string]bool
	inDanger map[string]time.Time
	answers  map[string][]*event
	held     []*event
	holders  map[*event]string
	suspects map[*event]string
	died     map[string]time.Time
	hashes   map[string]string
	invoices map[string]known[Invoice]
	payments map[string]known[Payment]
	acts     []act
	looked   time.Time

	restarted []string

	app    string
	own    map[string]bool
	others map[string]Client
	used   map[string]bool
	unused map[string]bool
	shown  []shown
}

type known[T any] struct {
	fact  T
	node  string
	asked time.Time
}

type gap struct {
	source   string
	from, to time.Time
}

type event struct {
	id       string
	kind     int
	author   string
	to       string
	answers  string
	at       time.Time
	request  *Request
	reply    *Reply
	seen     map[string]time.Time
	passages []Passage
}

// NewBoard starts empty at start. With purchases above 0, more paid invoices than that is a light.
func NewBoard(start time.Time, purchases int) *Board {
	return &Board{
		start: start, purchases: purchases, behind: map[string]string{}, clients: map[string]Client{}, events: map[string]*event{},
		reports: map[string]Report{}, paidAt: map[string]time.Time{}, parts: map[string]Part{}, blind: map[string]string{},
		lit: map[string]bool{}, inDanger: map[string]time.Time{}, answers: map[string][]*event{}, died: map[string]time.Time{}, suspects: map[*event]string{}, hashes: map[string]string{},
		invoices: map[string]known[Invoice]{}, payments: map[string]known[Payment]{}, own: map[string]bool{}, others: map[string]Client{}, used: map[string]bool{}, unused: map[string]bool{},
	}
}

// Relay tells which relay a hostile one stands in front of.
func (b *Board) Relay(hostile, behind string) { b.behind[hostile] = behind }

// Requests counts the requests that were seen, without those that are surely of others than the app the board is about.
func (b *Board) Requests() int {
	total := 0
	for _, e := range b.order {
		if e.isRequest() && !b.isAside(aboutClient(e.author)) {
			total++
		}
	}
	return total
}

// Open counts the requests and payments whose end was not known yet at the last Look, so that a light about them may still come on.
func (b *Board) Open() int {
	open := map[string]bool{}
	for _, e := range b.held {
		if b.holder(e) != "" && !b.isAside(aboutClient(e.client())) {
			open[e.id] = true
		}
	}
	seen := b.SeenUntil()
	for _, e := range b.order {
		if e.isRequest() && !b.isAside(aboutClient(e.author)) && seen.Sub(b.lastMoved(e)) < patience && !b.answeredBy(e, seen.Add(-settling)) {
			open[e.id] = true
		}
	}
	for _, p := range b.purchasesAsked() {
		if b.mayTurn(p) && !b.isAside(aboutClient(p.client)) {
			open[p.id()] = true
		}
	}
	return len(open)
}

// lastMoved tells when a relay last did something with a request or an answer to it.
func (b *Board) lastMoved(request *event) time.Time {
	last := request.at
	for _, e := range append(b.answersTo(request), request) {
		for _, at := range e.seen {
			last = latest(last, at)
		}
		for _, p := range e.passages {
			last = latest(last, p.At)
		}
	}
	return last
}

// SeenUntil tells up to when a21 knows what every node knew.
func (b *Board) SeenUntil() time.Time {
	until := b.looked
	for _, r := range b.reports {
		if r.Asked.Before(until) {
			until = r.Asked
		}
	}
	return until
}

func (b *Board) answeredBy(request *event, by time.Time) bool {
	return slices.ContainsFunc(b.answersTo(request), func(answer *event) bool {
		at, ok := b.reached(request, answer)
		return ok && !at.After(by)
	})
}

// mayTurn tells that a payment is under way, or was made so recently that the app may still be told in time.
func (b *Board) mayTurn(p *purchase) bool {
	paidAt, paid := b.paidAt[p.hash]
	if !paid {
		return b.payments[p.hash].fact.State == UnderWay
	}
	if _, wrong := b.inDanger[p.id()]; wrong {
		return false
	}
	knows := slices.ContainsFunc(b.toldAbout(p), func(t told) bool { return t.reply.Claim == Paid })
	return !knows && b.looked.Sub(latest(paidAt, p.last().at)) < patience
}

func (b *Board) event(id string, at time.Time) *event {
	e, ok := b.events[id]
	if !ok {
		e = &event{id: id, at: at, seen: map[string]time.Time{}}
		b.events[id] = e
		b.order = append(b.order, e)
	}
	if at.Before(e.at) {
		e.at = at
	}
	return e
}

func (b *Board) learn(e *event, kind int, author, to, answers string) {
	if e.kind == 0 {
		e.kind, e.author, e.to = kind, author, to
	}
	if e.answers == "" && answers != "" {
		e.answers = answers
		if e.kind == KindAnswer {
			b.answers[answers] = append(b.answers[answers], e)
		}
	}
}

// See takes in an event of an honest relay.
func (b *Board) See(m Message) {
	if known, ok := b.events[m.ID]; ok && !known.seen[m.Relay].IsZero() {
		m.At = known.at
	}
	e := b.event(m.ID, m.At)
	b.learn(e, m.Kind, m.Author, m.To, m.Answers)
	if m.Request != nil {
		e.request = m.Request
	}
	if m.Reply != nil {
		e.reply = m.Reply
	}
	if _, ok := e.seen[m.Relay]; !ok {
		e.seen[m.Relay] = m.At
	}
}

// Seen has the id of every request that a relay had or a hostile one was given.
func (b *Board) Seen() map[string]bool {
	out := map[string]bool{}
	for _, e := range b.order {
		if e.isRequest() {
			out[e.id] = true
		}
	}
	return out
}

// Waiting has the hash of every invoice that a wallet may still be asked to pay: a relay has the request or may get it, and no wallet
// said no to it. The empty hash stands for requests that a21 cannot read.
func (b *Board) Waiting() map[string]bool {
	out := map[string]bool{}
	for _, e := range b.order {
		if e.kind != KindRequest || b.isAside(aboutClient(e.author)) || !b.mayReachWallet(e) || (e.request != nil && e.request.Method != payInvoice) {
			continue
		}
		if !slices.ContainsFunc(b.answersTo(e), func(answer *event) bool { return answer.reply != nil && answer.reply.Claim == NotPaid }) {
			out[b.hashOf(e.request)] = true
		}
	}
	return out
}

func (b *Board) mayReachWallet(e *event) bool {
	return len(e.seen) > 0 || b.holder(e) != "" || slices.ContainsFunc(e.passages, func(p Passage) bool {
		return !p.FromClient || (p.arrived() && !slices.Contains(e.sentThrough(), b.behind[p.Relay]))
	})
}

// Restarted has the name of every part whose program was started again, or whose pod was replaced.
func (b *Board) Restarted() []string { return b.restarted }

// Paid has the hash of every invoice that a node says is paid.
func (b *Board) Paid() map[string]bool {
	out := map[string]bool{}
	for hash := range b.paidAt {
		out[hash] = true
	}
	return out
}

// Payments has what the nodes say about every payment that they sent.
func (b *Board) Payments() []Payment {
	var out []Payment
	for _, node := range slices.Sorted(maps.Keys(b.reports)) {
		out = append(out, b.reports[node].Payments...)
	}
	return out
}

// Hangs tells whether the payment was surely under way at t.
func (p Payment) Hangs(t time.Time) bool {
	return !p.begunAfter(t) && (p.State == UnderWay || p.Ended.After(t))
}

// Pass takes in a line of the log of a hostile relay.
func (b *Board) Pass(p Passage) {
	if a := (act{relay: p.Relay, step: p.Step, client: b.clientOf(p)}); p.Step > 0 && p.Did != Passed && p.Undone == "" && !slices.Contains(b.acts, a) {
		b.acts = append(b.acts, a)
	}
	if (p.Kind == KindRequest || p.Kind == KindAnswer) && p.ID != "" {
		e := b.event(p.ID, p.At)
		b.learn(e, p.Kind, p.Author, p.To, p.Answers)
		e.passages = append(e.passages, p)
		if p.Did == HeldBack && !slices.Contains(b.held, e) {
			b.held = append(b.held, e)
		}
	}
	b.judgePassage(p)
}

// Node takes in what a node knows now.
func (b *Board) Node(r Report) {
	b.reports[r.Node] = r
	for _, invoice := range r.Invoices {
		b.hashes[strings.ToLower(invoice.Bolt11)] = invoice.Hash
		b.invoices[invoice.Hash] = known[Invoice]{fact: invoice, node: r.Node, asked: r.Asked}
		if invoice.Paid {
			b.notePaid(invoice.Hash, r.Asked)
		}
	}
	for _, payment := range r.Payments {
		b.hashes[strings.ToLower(payment.Bolt11)] = payment.Hash
		b.payments[payment.Hash] = known[Payment]{fact: payment, node: r.Node, asked: r.Asked}
		if payment.State == Succeeded {
			b.notePaid(payment.Hash, r.Asked)
		}
	}
}

func (b *Board) notePaid(hash string, at time.Time) {
	if _, ok := b.paidAt[hash]; !ok {
		b.paidAt[hash] = at
	}
}

// Blind tells that a source cannot be read and why, or with an empty reason that it can be read again.
// The part is the one it is read from, or empty.
func (b *Board) Blind(source, part, reason string, at time.Time) {
	about := subject{part: part}
	before := b.blind[source]
	switch {
	case reason == "" && before != "":
		for i := range b.gaps {
			if b.gaps[i].source == source && b.gaps[i].to.IsZero() {
				b.gaps[i].to = at
			}
		}
	case reason != "" && before == "":
		b.gaps = append(b.gaps, gap{source: source, from: at})
	}
	b.blind[source] = reason
	if reason != "" && before == "" {
		b.light(Light{Level: Blind, At: at, What: "a21 cannot see " + source, Evidence: []string{reason}, Next: "what goes wrong there stays dark until a21 can see it again"}, about)
	}
}

func (b *Board) unseenSince(since time.Time) []string {
	var out []string
	for _, g := range b.gaps {
		if (g.to.IsZero() || g.to.After(since)) && !slices.Contains(out, g.source) {
			out = append(out, g.source)
		}
	}
	return out
}

func (e *event) isRequest() bool {
	return e.kind == KindRequest && (len(e.seen) > 0 || e.sentThrough() != nil)
}

func (e *event) sentThrough() []string {
	var out []string
	for _, p := range e.passages {
		if p.FromClient && !slices.Contains(out, p.Relay) {
			out = append(out, p.Relay)
		}
	}
	return out
}

func (e *event) handedOnBy(relay string) bool {
	return slices.ContainsFunc(e.passages, func(p Passage) bool { return p.FromClient && p.Relay == relay && p.arrived() })
}
