// Package lights judges what was seen in a lab and lights a warning at the first sign that a payment goes wrong.
// It only gets facts from outside the app, in any order, and judges all of them again on every look.
package lights

import (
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

// Client is an app that holds a connection which the lab handed out. Relays are the names of the relays in it.
type Client struct {
	Name   string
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

// Payment is a payment as the node that sends it knows it.
type Payment struct {
	Bolt11  string
	Hash    string
	Msat    int64
	State   PaymentState
	Started time.Time
	Ended   time.Time
}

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
	counts   map[Level]int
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
		invoices: map[string]known[Invoice]{}, payments: map[string]known[Payment]{}, counts: map[Level]int{},
	}
}

// Relay tells which relay a hostile one stands in front of.
func (b *Board) Relay(hostile, behind string) { b.behind[hostile] = behind }

// Connect tells whose key a client has.
func (b *Board) Connect(key string, client Client) { b.clients[key] = client }

// Requests counts the requests that were seen.
func (b *Board) Requests() int {
	total := 0
	for _, e := range b.order {
		if e.isRequest() {
			total++
		}
	}
	return total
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

// Pass takes in a line of the log of a hostile relay.
func (b *Board) Pass(p Passage) {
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
func (b *Board) Blind(source, reason string, at time.Time) {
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
		b.light(Light{Level: Blind, At: at, What: "a21 cannot see " + source, Evidence: []string{reason}, Next: "what goes wrong there stays dark until a21 can see it again"})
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
