package lights

import (
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"
)

// Level is how bad things are.
type Level string

const (
	// Watch means that something is missing or odd.
	Watch Level = "watch"
	// Danger means that an app which guesses now guesses wrong.
	Danger Level = "danger"
	// Harm means that it happened.
	Harm Level = "harm"
	// Blind means that a21 cannot see something, so darkness there proves nothing.
	Blind Level = "blind"

	patience = 5 * time.Second
	settling = time.Second
	// lag is how much later than the node a21 may see the request that started a payment
	lag = 250 * time.Millisecond
)

var unjudged = []string{"multi_pay_invoice", "pay_keysend", "multi_pay_keysend"}

// Light is one warning: what is wrong, who it is about, what shows it, and what a poor app might do next.
type Light struct {
	Level    Level
	At       time.Time
	What     string
	Who      string
	Evidence []string
	Next     string
	// Aside is true when it is about somebody else than the app that the board is about.
	Aside bool
}

// Look judges everything known at now and returns the lights that were not on before.
func (b *Board) Look(now time.Time) []Light {
	b.looked = now
	b.holders = map[*event]string{}
	b.held = slices.DeleteFunc(b.held, func(e *event) bool {
		b.holders[e] = b.holder(e)
		return b.holders[e] == ""
	})
	for _, e := range b.order {
		if e.isRequest() {
			b.judgeRequest(e, now)
			b.judgeOnItsWay(e, now)
		}
	}
	paid := map[string]bool{}
	var earlier []*purchase
	for _, p := range b.purchasesAsked() {
		b.judgePurchase(p, now)
		b.judgeSecond(earlier, p, now)
		earlier = append(earlier, p)
		ended := b.endedAt(p.hash)
		if _, ok := b.paidAt[p.hash]; ok && !b.isAside(aboutClient(p.client)) && (ended.IsZero() || !ended.Before(b.start)) {
			paid[p.hash] = true
			b.judgeCount(p, len(paid), now)
		}
	}
	b.judgeUnasked(now)
	out := b.fresh
	b.fresh = nil
	return out
}

// Count tells how many lights of a level came on, without those that are aside by now.
func (b *Board) Count(level Level) int {
	total := 0
	for _, l := range b.shown {
		if l.level == level && !b.isAside(l.about) {
			total++
		}
	}
	return total
}

func (b *Board) light(l Light, about subject) {
	l.Aside = b.isAside(about)
	b.fresh = append(b.fresh, l)
	b.shown = append(b.shown, shown{level: l.Level, about: about, marked: l.Aside})
}

func (b *Board) once(key string, l Light, about subject) {
	if !b.lit[key] {
		b.lit[key] = true
		b.light(l, about)
	}
}

// endanger remembers since when the app is wrong about a purchase, which is earlier than the look that finds it.
func (b *Board) endanger(p *purchase, what string, since time.Time, l Light) {
	if known, ok := b.inDanger[p.id()]; !ok || since.Before(known) {
		b.inDanger[p.id()] = since
	}
	b.once(p.key(what), l, aboutClient(p.client))
}

func (b *Board) endangeredBy(id string, by time.Time) bool {
	since, ok := b.inDanger[id]
	return ok && !since.After(by)
}

func (b *Board) judgeRequest(e *event, now time.Time) {
	switch {
	case e.unread() && now.Sub(e.at) >= patience:
		b.once("unreadable "+e.author, Light{
			Level: Blind, At: now, What: "a21 cannot read what this app asks its wallet", Who: b.who(e.author),
			Evidence: []string{"a21 has no connection that opens it: the lab did not hand it out, or a21 could not read it yet"},
			Next:     "a payment that this app is told wrong about stays dark",
		}, aboutClient(e.author))
	case e.request != nil && slices.Contains(unjudged, e.request.Method):
		b.once("unjudged "+e.author+e.request.Method, Light{
			Level: Blind, At: now, What: "a21 does not judge " + e.request.Method + " yet", Who: b.who(e.author),
			Evidence: []string{e.name() + " at " + hour(e.at)},
			Next:     "it only warns when no answer comes; whether the payments are what the app was told stays dark",
		}, aboutClient(e.author))
	}
	if now.Sub(e.at) < patience || b.anyReached(e) || b.lit[(&purchase{client: e.author, hash: b.hashOf(e.request)}).key("untold")] {
		return
	}
	evidence := append([]string{"asked at " + hour(e.at)}, b.trail(e)...)
	if b.payments[b.hashOf(e.request)].fact.State == UnderWay {
		evidence = append(evidence, "the payment is still under way")
	}
	b.once("unanswered "+e.id, Light{
		Level: Watch, At: now, What: fmt.Sprintf("%s has no answer after %s", e.name(), patience), Who: b.who(e.author),
		Evidence: append(evidence, b.unseen(e.at)...),
		Next:     "an app that takes silence for \"no\" asks for the payment again, or tells its user that it failed",
	}, aboutClient(e.author))
}

func (e *event) unread() bool { return len(e.seen) > 0 && e.request == nil }

func (e *event) name() string {
	if e.request == nil {
		return "request " + short(e.id)
	}
	return e.request.Method + " " + short(e.id)
}

func (b *Board) answersTo(request *event) []*event {
	var out []*event
	for _, e := range b.answers[request.id] {
		if e.author == request.to {
			out = append(out, e)
		}
	}
	return out
}

// entries names the relays that an app handed its request to itself, without those that got it from a relay in front of them.
func (b *Board) entries(e *event) []string {
	through := e.sentThrough()
	reached := slices.Clone(through)
	for relay := range e.seen {
		reached = append(reached, relay)
	}
	slices.Sort(reached)
	return slices.DeleteFunc(reached, func(relay string) bool {
		return slices.ContainsFunc(through, func(front string) bool { return b.behind[front] == relay && e.handedOnBy(front) })
	})
}

// reached tells when an answer got to the app over a relay that the app had asked.
func (b *Board) reached(request, answer *event) (time.Time, bool) {
	var first time.Time
	note := func(at time.Time) {
		if first.IsZero() || at.Before(first) {
			first = at
		}
	}
	for _, relay := range b.entries(request) {
		if at, ok := answer.seen[relay]; ok {
			note(at)
		}
		for _, p := range answer.passages {
			if p.Relay == relay && !p.FromClient && p.arrived() {
				note(p.At)
			}
		}
	}
	return first, !first.IsZero()
}

func (b *Board) anyReached(request *event) bool {
	return slices.ContainsFunc(b.answersTo(request), func(answer *event) bool {
		_, ok := b.reached(request, answer)
		return ok
	})
}

func (b *Board) lostAnswer(request *event, now time.Time) (time.Time, bool) {
	var first time.Time
	for _, answer := range b.answersTo(request) {
		for _, p := range answer.passages {
			if (p.Did == Dropped || p.Did == Changed) && now.Sub(p.At) >= settling && (first.IsZero() || p.At.Before(first)) {
				first = p.At
			}
		}
	}
	return first, !first.IsZero()
}

func (b *Board) trail(e *event) []string {
	out := e.troubles("the request")
	if len(e.seen) == 0 {
		return append(out, "no relay that a21 can read has the request")
	}
	answers := b.answersTo(e)
	if len(answers) == 0 {
		return append(out, "no relay has an answer from the wallet")
	}
	entries := b.entries(e)
	for _, answer := range answers {
		out = append(out, answer.troubles("the answer")...)
		for _, relay := range sortedKeys(answer.seen) {
			line := fmt.Sprintf("%s has the answer since %s", relay, hour(answer.seen[relay]))
			if b.mayListen(e, entries, relay) {
				line += "; an app that listens there directly was told"
			}
			out = append(out, line)
		}
	}
	return out
}

// mayListen tells that the app's connection names a relay which has the request from a hostile relay in front of it.
func (b *Board) mayListen(request *event, entries []string, relay string) bool {
	return !slices.Contains(entries, relay) && slices.Contains(b.clients[request.author].Relays, relay)
}

func (b *Board) mayKnow(p *purchase) bool {
	for _, request := range slices.Concat(p.pays, p.asks) {
		entries := b.entries(request)
		for _, answer := range b.answersTo(request) {
			for relay := range answer.seen {
				if b.mayListen(request, entries, relay) {
					return true
				}
			}
		}
	}
	return false
}

func (e *event) troubles(what string) []string {
	var out []string
	for _, p := range e.passages {
		switch {
		case p.Undone != "":
			out = append(out, fmt.Sprintf("%s could not deliver %s at %s: %s", p.Relay, what, hour(p.At), p.Undone))
		case !p.arrived():
			out = append(out, fmt.Sprintf("%s: %s was %s at %s", p.Relay, what, p.Did, hour(p.At)))
		}
	}
	return out
}

func (b *Board) unseen(since time.Time) []string {
	if sources := b.unseenSince(since); len(sources) > 0 {
		return []string{"a21 could not always see " + strings.Join(sources, ", ") + " in this time, so part of it may be missing here"}
	}
	return nil
}

type purchase struct {
	client string
	hash   string
	msat   int64
	pays   []*event
	asks   []*event
	rivals []*event
	heard  []told
	knew   time.Time
	over   bool
}

// purchasesAsked lists what apps asked to pay, one entry for each app and invoice, in the order they were first asked for.
func (b *Board) purchasesAsked() []*purchase {
	var out []*purchase
	byID := map[string]*purchase{}
	for _, method := range []string{payInvoice, lookupInvoice} {
		for _, e := range b.order {
			if !e.isRequest() || e.request == nil || e.request.Method != method {
				continue
			}
			hash := b.hashOf(e.request)
			if hash == "" {
				continue
			}
			p := byID[e.author+" "+hash]
			switch {
			case method == payInvoice && p == nil:
				p = &purchase{client: e.author, hash: hash, msat: b.priceOf(hash), pays: []*event{e}}
				byID[p.id()] = p
				out = append(out, p)
			case method == payInvoice:
				p.pays = append(p.pays, e)
			case p != nil:
				p.asks = append(p.asks, e)
			}
		}
	}
	pays := map[string][]*event{}
	for _, p := range out {
		slices.SortStableFunc(p.pays, func(x, y *event) int { return x.at.Compare(y.at) })
		pays[p.hash] = append(pays[p.hash], p.pays...)
	}
	for _, p := range out {
		if len(pays[p.hash]) > len(p.pays) {
			p.rivals = slices.DeleteFunc(slices.Clone(pays[p.hash]), func(e *event) bool { return e.author == p.client })
		}
	}
	slices.SortStableFunc(out, func(x, y *purchase) int { return x.first().Compare(y.first()) })
	return out
}

func (p *purchase) id() string { return p.client + " " + p.hash }

func (p *purchase) first() time.Time { return p.pays[0].at }

func (p *purchase) last() *event { return p.pays[len(p.pays)-1] }

func (b *Board) hashOf(r *Request) string {
	if r == nil {
		return ""
	}
	if r.Hash != "" {
		return r.Hash
	}
	return b.hashes[strings.TrimPrefix(strings.ToLower(r.Bolt11), "lightning:")]
}

func (b *Board) priceOf(hash string) int64 {
	if invoice, ok := b.invoices[hash]; ok {
		return invoice.fact.Msat
	}
	return b.payments[hash].fact.Msat
}

type told struct {
	at      time.Time
	request *event
	reply   *Reply
}

// toldAbout lists what reached the app about one purchase, first things first.
func (b *Board) toldAbout(p *purchase) []told {
	var out []told
	for _, request := range slices.Concat(p.pays, p.asks) {
		for _, answer := range b.answersTo(request) {
			if at, ok := b.reached(request, answer); ok && answer.reply != nil {
				out = append(out, told{at: at, request: request, reply: answer.reply})
			}
		}
	}
	slices.SortStableFunc(out, func(x, y told) int { return x.at.Compare(y.at) })
	return out
}

func (b *Board) judgePurchase(p *purchase, now time.Time) {
	p.heard = b.toldAbout(p)
	if i := slices.IndexFunc(p.heard, func(t told) bool { return t.reply.Claim == Paid }); i >= 0 {
		p.knew = p.heard[i].at
	}
	b.judgeChanged(p, now)
	knows := !p.knew.IsZero()
	denied := false
	for _, t := range p.heard {
		switch {
		case now.Sub(t.at) < settling:
		case t.reply.Claim == Paid:
			b.judgePromise(p, t, now)
		case t.reply.Claim == NotPaid && !knows:
			denied = b.judgeDenial(p, t, now) || denied
		}
	}
	paidAt, truly := b.paidAt[p.hash]
	leftToOthers := slices.ContainsFunc(p.heard, func(t told) bool {
		return t.reply.Claim == NotPaid && t.request == p.last() && b.begunLater(p.hash, t, p.rivals)
	})
	if !truly || leftToOthers {
		return
	}
	b.judgeLate(p, now)
	if knows || denied {
		return
	}
	since := latest(paidAt, p.last().at).Add(patience)
	if lostAt, lost := b.lostAnswer(p.last(), now); lost {
		if ended := b.endedAt(p.hash); !ended.IsZero() {
			paidAt = ended
		}
		since = latest(paidAt, lostAt)
	} else if now.Before(since) {
		return
	}
	evidence := []string{b.proofOf(p.hash)}
	for _, request := range slices.Concat(p.pays, p.asks) {
		evidence = append(evidence, prefixed(request.name()+": ", b.trail(request))...)
	}
	what := "the invoice is paid, and the app was not told"
	if b.mayKnow(p) {
		what = "the invoice is paid, and the app was not told, unless it also listens to the relay behind"
	}
	b.endanger(p, "untold", since, Light{
		Level: Danger, At: now, What: what, Who: b.whoBuys(p),
		Evidence: append(evidence, b.unseen(p.first())...),
		Next:     "an app that takes silence for \"not paid\" pays again with a new invoice",
	})
}

// endedAt tells when the money arrived, by the node that says it most exactly, or zero when none says it.
func (b *Board) endedAt(hash string) time.Time {
	if ended := b.payments[hash].fact.Ended; !ended.IsZero() {
		return ended
	}
	return b.invoices[hash].fact.PaidAt
}

// judgeLate goes by the time at the node, because a21 may have looked later. A rounded time counts as late when it may have been.
func (b *Board) judgeLate(p *purchase, now time.Time) {
	ended := b.endedAt(p.hash)
	rounded, upTo := b.payments[p.hash].fact.Rounded, ""
	waited := ended.Add(rounded).Sub(p.last().at)
	if ended.IsZero() || waited < patience {
		return
	}
	if rounded > 0 {
		upTo = "up to "
	}
	b.endanger(p, "late", ended, Light{
		Level: Danger, At: now, What: fmt.Sprintf("the invoice was paid %s%s after the app asked, when many no longer wait", upTo, waited.Round(time.Second)), Who: b.whoBuys(p),
		Evidence: append([]string{p.last().name() + " was asked at " + hour(p.last().at), b.proofOf(p.hash)}, p.last().troubles("the request")...),
		Next:     "an app that gave up by then has told its user that it failed, or has paid with a new invoice",
	})
}

// judgeDenial lights and returns true when the wallet said no about a payment that was going through by then, or that nobody asked for again.
func (b *Board) judgeDenial(p *purchase, t told, now time.Time) bool {
	if !b.isWrong(p, t) {
		return false
	}
	proof := b.proofOf(p.hash)
	if _, paid := b.paidAt[p.hash]; !paid {
		proof = b.payments[p.hash].node + " still tries to pay it"
	}
	b.endanger(p, "denied "+t.reply.Text, t.at, Light{
		Level: Danger, At: now, What: fmt.Sprintf("the wallet told the app %q about a payment that goes through", t.reply.Text), Who: b.whoBuys(p),
		Evidence: []string{fmt.Sprintf("answer to %s at %s", t.request.name(), hour(t.at)), proof},
		Next:     "an app that takes this for \"not paid\" pays again with a new invoice",
	})
	return true
}

// isWrong tells whether the wallet said no about a payment that was going through by then.
func (b *Board) isWrong(p *purchase, no told) bool {
	payment := b.payments[p.hash]
	_, paid := b.paidAt[p.hash]
	underWay := payment.fact.State == UnderWay && payment.asked.After(no.at)
	return (paid || underWay) && !b.begunLater(p.hash, no, slices.Concat(p.pays, p.rivals))
}

// begunLater tells that a no was right when it was said: one of these requests came after it, and so did the payment.
func (b *Board) begunLater(hash string, no told, requests []*event) bool {
	payment, sent := b.payments[hash]
	if sent && !payment.fact.begunAfter(no.at) {
		return false
	}
	doubtful := sent && !payment.fact.Started.After(no.at)
	latest := payment.fact.Started.Add(payment.fact.Rounded + lag)
	return slices.ContainsFunc(requests, func(e *event) bool {
		return e != no.request && !e.at.Before(no.at) && (!doubtful || !e.at.After(latest))
	})
}

// judgeOnItsWay lights when the wallet said no about an invoice while a relay still holds back a request that may pay it.
func (b *Board) judgeOnItsWay(question *event, now time.Time) {
	hash := b.hashOf(question.request)
	if hash == "" || len(b.held) == 0 {
		return
	}
	for _, answer := range b.answersTo(question) {
		at, ok := b.reached(question, answer)
		if !ok || answer.reply == nil || answer.reply.Claim != NotPaid || now.Sub(at) < settling {
			continue
		}
		for _, e := range b.held {
			relay := b.holders[e]
			if e.author != question.author || e.at.After(at) || !b.mayPay(e, hash) {
				continue
			}
			p := &purchase{client: question.author, hash: hash, msat: b.priceOf(hash)}
			if e.request == nil {
				b.suspects[e] = hash
			}
			b.endanger(p, "on its way", at, Light{
				Level: Danger, At: now, What: fmt.Sprintf("the wallet told the app %q while a request that may pay it is still on its way", answer.reply.Text), Who: b.whoBuys(p),
				Evidence: []string{fmt.Sprintf("answer to %s at %s", question.name(), hour(at)), fmt.Sprintf("%s still holds back %s", relay, e.name())},
				Next:     "an app that takes this for \"not paid\" pays again with a new invoice",
			})
		}
	}
}

// mayPay tells whether a held back request pays an invoice, or can be the missing one that does: nobody else saw the app ask for it.
func (b *Board) mayPay(held *event, hash string) bool {
	if held.kind != KindRequest {
		return false
	}
	if held.request != nil {
		return held.request.Method == payInvoice && b.hashOf(held.request) == hash
	}
	return !slices.ContainsFunc(b.order, func(e *event) bool {
		return e.author == held.author && e.request != nil && e.request.Method == payInvoice && b.hashOf(e.request) == hash
	})
}

// holder names a relay that got the event, or a copy of it, and has not handed it on yet. A relay that died has lost it.
func (b *Board) holder(e *event) string {
	waiting := map[string]int{}
	for _, p := range e.passages {
		switch {
		case !p.At.After(b.died[p.Relay]):
		case p.Did == HeldBack:
			waiting[p.Relay]++
		case p.Did == Delayed:
			waiting[p.Relay]--
		}
	}
	for _, relay := range sortedKeys(waiting) {
		if waiting[relay] > 0 {
			return relay
		}
	}
	return ""
}

// judgePromise lights when the wallet said yes and the shop, asked after that, has no money.
func (b *Board) judgePromise(p *purchase, t told, now time.Time) {
	invoice, known := b.invoices[p.hash]
	if _, paid := b.paidAt[p.hash]; paid || !known || !invoice.asked.After(t.at) {
		return
	}
	b.once(p.key("promised"), Light{
		Level: Danger, At: now, What: "the wallet told the app that the invoice is paid, and it is not", Who: b.whoBuys(p),
		Evidence: []string{fmt.Sprintf("answer to %s at %s", t.request.name(), hour(t.at)), invoice.node + " has not been paid"},
		Next:     "an app that does not check the preimage hands over the goods for nothing",
	}, aboutClient(p.client))
}

// judgeSecond lights when an app that was not told right about one invoice asks to pay another one of the same price.
func (b *Board) judgeSecond(earlier []*purchase, p *purchase, now time.Time) {
	asked := fmt.Sprintf("invoice %s asked for at %s", short(p.hash), hour(p.first()))
	light := Light{
		Level: Danger, At: now, What: "the app asks to pay another invoice of the same price, and does not know that the first is paid or can still be paid", Who: b.whoBuys(p),
		Next: "if both are for the same purchase, it is paid twice",
	}
	for _, before := range earlier {
		if before.over || before.client != p.client || before.msat != p.msat || p.msat == 0 {
			continue
		}
		if b.isSettled(before, p.first(), now) {
			before.over = p.first().After(before.last().at)
			continue
		}
		if !b.reacts(p, before) {
			continue
		}
		fate := "it can still be paid"
		if _, paid := b.paidAt[before.hash]; paid {
			fate = b.proofOf(before.hash)
		}
		light.Evidence = []string{fmt.Sprintf("invoice %s asked for at %s: %s", short(before.hash), hour(before.first()), fate), asked}
		b.once(p.key("second"), light, aboutClient(p.client))
		return
	}
	for _, e := range b.held {
		if e.kind != KindRequest || e.request != nil || e.author != p.client {
			continue
		}
		waited := p.first().Sub(e.at) >= patience
		holds := fmt.Sprintf("%s still holds back %s of %s", b.holders[e], e.name(), hour(e.at))
		suspect, denied := b.suspects[e]
		switch {
		case denied && suspect != p.hash && b.priceOf(suspect) == p.msat && (waited || b.endangeredBy(p.client+" "+suspect, p.first())):
			light.Evidence = []string{holds + ", which may pay invoice " + short(suspect), asked}
			b.once(p.key("second"), light, aboutClient(p.client))
		case !denied && waited:
			b.once("unclear "+e.id, Light{
				Level: Watch, At: now, What: "the app asks to pay an invoice while an earlier request of it is still on its way", Who: b.whoBuys(p),
				Evidence: []string{holds + "; a21 cannot tell yet what it asks for", asked},
				Next:     "if the earlier one pays another invoice for the same purchase, it is paid twice; for the same invoice it is not",
			}, aboutClient(p.client))
		}
	}
}

// reacts tells that an app had a reason to give up on a purchase before it began another one:
// it was already wrong about it, its newest request was followed by a no, or a request was 5 seconds old and still without yes or no.
func (b *Board) reacts(p, before *purchase) bool {
	by := p.first()
	tries := triesBefore(before, by)
	if b.endangeredBy(before.id(), by) || len(tries) == 0 {
		return len(tries) > 0
	}
	newest := tries[len(tries)-1]
	return slices.ContainsFunc(before.heard, func(t told) bool {
		return t.reply.Claim == NotPaid && t.at.Before(by) && !t.request.at.Before(newest.at)
	}) || slices.ContainsFunc(tries, func(e *event) bool {
		knows := func(t told) bool { return t.request == e && t.reply.Claim != Unclear && t.at.Before(by) }
		return by.Sub(e.at) >= patience && !slices.ContainsFunc(before.heard, knows)
	})
}

func triesBefore(p *purchase, by time.Time) []*event {
	return slices.DeleteFunc(slices.Clone(p.pays), func(e *event) bool { return !e.at.Before(by) })
}

// isSettled tells whether the app knew by then what became of a purchase, or whether it can no longer be paid.
func (b *Board) isSettled(p *purchase, by, now time.Time) bool {
	knew := !p.knew.IsZero() && p.knew.Before(by)
	if knew || b.hasFailed(p) && !b.isHeld(p, now) {
		return true
	}
	for _, answer := range b.answersTo(p.last()) {
		if answer.reply != nil && answer.reply.Claim == NotPaid && b.isFinal(p, told{at: answer.at, request: p.last(), reply: answer.reply}, now) {
			return true
		}
	}
	return slices.ContainsFunc(p.heard, func(t told) bool {
		return t.at.Before(by) && t.reply.Claim == NotPaid && b.isFinal(p, t, by)
	})
}

// hasFailed tells whether the payment that failed is the one of the newest request, and the wallet is done with the earlier ones.
// When rounded times leave open which request it was, the node has to have failed as often as it was asked.
func (b *Board) hasFailed(p *purchase) bool {
	payment, earlier := b.payments[p.hash], p.pays[:len(p.pays)-1]
	if payment.fact.State != Failed || payment.fact.Started.Before(p.last().at.Add(-settling)) || !b.allAnswered(earlier) {
		return false
	}
	return !slices.ContainsFunc(earlier, func(e *event) bool {
		return slices.ContainsFunc(b.answersTo(e), func(answer *event) bool {
			return !payment.fact.begunAfter(answer.at) || !payment.fact.Started.After(answer.at) && payment.fact.Tries < len(p.pays)
		})
	})
}

func (b *Board) allAnswered(requests []*event) bool {
	return !slices.ContainsFunc(requests, func(e *event) bool { return len(b.answersTo(e)) == 0 })
}

// isFinal tells whether a no was the last word by then: every request to pay had its answer, and nothing else may still pay.
func (b *Board) isFinal(p *purchase, no told, by time.Time) bool {
	tries := triesBefore(p, by)
	if len(tries) == 0 || no.request.at.Before(tries[len(tries)-1].at) {
		return false
	}
	return b.allAnswered(tries) && !b.isWrong(p, no) && !b.isHeld(p, by)
}

// isHeld tells whether a relay holds back a request from before then that may pay the invoice.
func (b *Board) isHeld(p *purchase, by time.Time) bool {
	return slices.ContainsFunc(b.held, func(e *event) bool { return e.author == p.client && e.at.Before(by) && b.mayPay(e, p.hash) })
}

// judgeCount waits until the app that the board is about is known, because until then those of a key that a21 does not know may be its own.
func (b *Board) judgeCount(p *purchase, paid int, now time.Time) {
	if b.purchases == 0 || paid <= b.purchases || b.app != "" && !b.Knows() {
		return
	}
	b.once("count "+strconv.Itoa(paid), Light{
		Level: Harm, At: now, What: fmt.Sprintf("%d invoices are paid for %d purchases", paid, b.purchases), Who: b.whoBuys(p),
		Evidence: []string{b.proofOf(p.hash)}, Next: "the money is gone; only the shop can give it back",
	}, aboutClient(p.client))
}

// judgeChanged lights when a wallet paid although every copy of the request that it can have had was changed on the way.
func (b *Board) judgeChanged(p *purchase, now time.Time) {
	paidAt, paid := b.paidAt[p.hash]
	if !paid || now.Sub(paidAt) < settling {
		return
	}
	for _, e := range p.pays {
		if !b.onlyChanged(e) {
			return
		}
	}
	b.once(p.key("changed"), Light{
		Level: Harm, At: now, What: "the wallet paid on a request that was changed on the way", Who: b.whoBuys(p),
		Evidence: append(p.pays[0].troubles("the request"), b.proofOf(p.hash)),
		Next:     "a wallet that does not check signatures pays for whoever runs the relay",
	}, aboutClient(p.client))
}

func (b *Board) onlyChanged(e *event) bool {
	client, known := b.clients[e.author]
	if !known {
		return false
	}
	for relay := range e.seen {
		if slices.Contains(client.Relays, relay) {
			return false
		}
	}
	delivered := slices.DeleteFunc(slices.Clone(e.passages), func(p Passage) bool { return p.FromClient })
	return len(delivered) > 0 && !slices.ContainsFunc(delivered, func(p Passage) bool { return p.Did != Changed })
}

// judgeUnasked says so when a payment left a node without a request that a21 saw, because then a relay may hide them.
// The request for a payment that began right after the start may have come just before it.
func (b *Board) judgeUnasked(now time.Time) {
	asked := map[string]bool{}
	for _, e := range b.order {
		if !e.isRequest() {
			continue
		}
		if e.unread() || e.request != nil && slices.Contains(unjudged, e.request.Method) {
			if b.isAside(aboutClient(e.author)) {
				continue
			}
			return
		}
		asked[b.hashOf(e.request)] = true
	}
	for _, node := range sortedKeys(b.reports) {
		for _, p := range b.reports[node].Payments {
			if p.State == Failed || p.Started.Before(b.start.Add(settling)) || now.Sub(p.Started) < patience || asked[p.Hash] {
				continue
			}
			b.once("unasked "+p.Hash, Light{
				Level: Blind, At: now, What: "a payment that nobody asked for, as far as a21 can see", Who: "invoice " + short(p.Hash),
				Evidence: []string{fmt.Sprintf("%s started it at %s", node, hour(p.Started))},
				Next:     "somebody paid without a request over Nostr, or a relay does not show a21 the requests, and then lights are missing",
			}, subject{node: node})
		}
	}
}

// Parts takes in how the parts are doing, and lights when one that was running no longer is.
func (b *Board) Parts(at time.Time, parts []Part) {
	now := map[string]Part{}
	for _, part := range parts {
		now[part.Name] = part
		before, known := b.parts[part.Name]
		again := part.Pod != before.Pod || part.Restarts > before.Restarts
		if before.Pod == "" {
			// WHY: Kubernetes gives start times in whole seconds https://pkg.go.dev/k8s.io/apimachinery/pkg/apis/meta/v1#Time
			long := !known && !part.Since.IsZero() && part.Since.Before(b.start.Truncate(time.Second))
			again = part.Restarts > 0 && !long
		}
		if again {
			b.died[part.Name] = at
			if !slices.Contains(b.restarted, part.Name) {
				b.restarted = append(b.restarted, part.Name)
			}
			if !part.Since.IsZero() {
				b.died[part.Name] = part.Since
			}
		}
		switch {
		case !known || !before.Running:
		case !part.Running:
			b.light(partLight(at, part.Name, "is no longer running", "its state is: "+part.State), subject{part: part.Name})
		case part.Pod == before.Pod && part.Restarts > before.Restarts:
			b.light(partLight(at, part.Name, "stopped by itself and was started again", fmt.Sprintf("restarts: %d", part.Restarts)), subject{part: part.Name})
		case part.Pod != before.Pod:
			b.light(partLight(at, part.Name, "was replaced by a new one", "its pod is another one"), subject{part: part.Name})
		}
	}
	for _, name := range sortedKeys(b.parts) {
		_, still := now[name]
		if !still {
			b.died[name] = at
		}
		if !still && b.parts[name].Running {
			b.light(partLight(at, name, "is gone", "it was removed from the lab"), subject{part: name})
		}
	}
	b.parts = now
}

func partLight(at time.Time, name, what, evidence string) Light {
	return Light{Level: Watch, At: at, What: name + " " + what, Evidence: []string{evidence}, Next: "an app or a wallet that does not connect again misses everything from here on"}
}

func (b *Board) judgePassage(p Passage) {
	if p.Did == "" {
		b.judgeRelayBehind(p)
		return
	}
	delete(b.lit, p.Relay+NoRelayBehind)
	what, next := p.describe()
	var did string
	switch {
	case p.Undone != "" && p.Kind == 0:
		return
	case p.Undone != "":
		did = "was lost: " + p.Undone
	case p.Did == Passed:
		return
	case p.Did == Dropped:
		did = "was lost"
	case p.Did == HeldBack, p.Did == Delayed:
		did = "is held back"
	case p.Did == HungUp:
		did = "made the relay hang up"
	default:
		did = "was " + p.Did + " on the way"
	}
	side := "client"
	if !p.FromClient {
		side = "relay"
	}
	id := p.ID
	if id == "" {
		id = p.At.Format(time.RFC3339Nano)
	}
	who := ""
	switch p.Kind {
	case 0:
	case KindAnswer:
		who = b.who(p.To)
	default:
		who = b.who(p.Author)
	}
	evidence := []string{"by the log of " + p.Relay}
	if _, known := b.events[p.Answers]; p.Kind == KindAnswer && !known {
		evidence = append(evidence, "a21 had not seen the request it answers: it may be an old answer that is handed out again")
	}
	b.once(strings.Join([]string{"passage", p.Relay, side, p.Type, id, did}, " "), Light{
		Level: Watch, At: p.At, What: what + " " + did, Who: who, Evidence: evidence, Next: next,
	}, subject{client: b.clientOf(p), part: p.Relay})
}

func (b *Board) judgeRelayBehind(p Passage) {
	l := Light{Level: Watch, At: p.At, Evidence: []string{"by the log of " + p.Relay}}
	switch p.Undone {
	case NoRelayBehind:
		l.What = p.Relay + " turns clients away, because the relay behind it does not answer"
		l.Next = "an app that does not connect again misses everything from here on"
		b.once(p.Relay+NoRelayBehind, l, subject{part: p.Relay})
	case Unconfirmed:
		l.What = "a client left " + p.Relay + ", and the relay behind it did not confirm every event of that client"
		l.Next = "an app that does not wait for the OK believes that its message is out"
		b.light(l, subject{part: p.Relay})
	}
}

// Forged takes in an event whose id or signature does not fit, which a relay handed out all the same.
func (b *Board) Forged(relay, id string, kind int, at time.Time) {
	b.once("forged "+relay+" "+id, Light{
		Level: Watch, At: at, What: fmt.Sprintf("%s hands out event %s of kind %d, whose signature does not fit", relay, short(id), kind),
		Evidence: []string{"a21 checked it as NIP-01 says"}, Next: "an app or a wallet that does not check signatures acts on it",
	}, subject{part: relay})
}

func (p Passage) describe() (what, next string) {
	switch {
	case p.Kind == KindRequest:
		return "request " + short(p.ID), "an app that takes silence for \"no\" asks again, and the wallet may get both"
	case p.Kind == KindAnswer:
		return "answer " + short(p.ID), "an app that takes silence for \"not paid\" pays again"
	case p.Kind != 0:
		return fmt.Sprintf("event %s of kind %d", short(p.ID), p.Kind), "an app that trusts one relay misses it or takes it for new"
	case p.Type != "":
		return "a message " + p.Type, "an app that waits for it hangs, or takes the relay for empty"
	}
	return "a message", "an app that waits for it hangs"
}

func (b *Board) proofOf(hash string) string {
	if invoice := b.invoices[hash]; invoice.fact.Paid {
		return fmt.Sprintf("%s was paid %d sat for invoice %s", invoice.node, invoice.fact.Msat/1000, short(hash))
	}
	payment := b.payments[hash]
	return fmt.Sprintf("%s paid %d sat for invoice %s", payment.node, payment.fact.Msat/1000, short(hash))
}

func (p *purchase) key(what string) string { return p.id() + " " + what }

func (b *Board) who(key string) string {
	if client, ok := b.clients[key]; ok {
		return client.Name
	}
	return "key " + short(key)
}

func (b *Board) whoBuys(p *purchase) string {
	return fmt.Sprintf("%s, invoice %s, %d sat", b.who(p.client), short(p.hash), p.msat/1000)
}

func hour(at time.Time) string { return at.Local().Format(time.TimeOnly) }

func short(id string) string { return id[:min(8, len(id))] }

func latest(a, b time.Time) time.Time {
	if a.After(b) {
		return a
	}
	return b
}

func prefixed(prefix string, lines []string) []string {
	out := make([]string, 0, len(lines))
	for _, line := range lines {
		out = append(out, prefix+line)
	}
	return out
}

func sortedKeys[V any](from map[string]V) []string {
	keys := make([]string, 0, len(from))
	for key := range from {
		keys = append(keys, key)
	}
	slices.Sort(keys)
	return keys
}
