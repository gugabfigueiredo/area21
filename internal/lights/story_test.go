package lights

import (
	"cmp"
	"fmt"
	"math/rand"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
)

func printed(lights []Light) []string {
	var out []string
	for _, l := range lights {
		out = append(out, fmt.Sprintf("%s %s: %s [%s]", l.Level, l.Who, l.What, strings.Join(l.Evidence, "; ")))
	}
	return out
}

func went(seconds, ended float64) Payment {
	p := Payment{Bolt11: "lnbc1", Hash: paid.Hash, Msat: 21000, State: Succeeded, Started: at(seconds)}
	if ended > 0 {
		p.Ended = at(ended)
	}
	return p
}

func TestBoard_Stories(t *testing.T) {
	const buys = "the app, invoice hhhhhhhh, 21 sat"
	const other = "bbbbbbbb1"
	secondPaid := second
	secondPaid.Paid = true
	from := func(client string, m Message) Message {
		if m.Kind == KindRequest {
			m.Author = client
		} else {
			m.To = client
		}
		return m
	}
	unread := func(m Message) Message {
		m.Request, m.Reply = nil, nil
		return m
	}
	held := asks(1, "rrrrrrrr1", "lnbc1")
	for _, tc := range []struct {
		name           string
		purchases      int
		before         func(b *Board)
		facts          func(b *Board)
		now            float64
		expectedOutput []string
	}{
		{
			name: "second invoice while the first request is held back - should warn before any money moved", now: 12,
			before: func(b *Board) {
				b.Node(shopKnows(1, unpaid, second))
				b.See(held)
				b.Pass(passes(1, front, false, held, HeldBack))
				b.See(looksUp(8, "rrrrrrrr2", unpaid.Hash))
				b.See(says(8.2, "ssssssss2", "rrrrrrrr2", NotPaid, "NOT_FOUND"))
			},
			facts:          func(b *Board) { b.See(asks(11, "rrrrrrrr3", "lnbc2")) },
			expectedOutput: []string{"danger the app, invoice hhhhhhhh, 21 sat: the app asks to pay another invoice of the same price, and does not know that the first is paid or can still be paid [invoice hhhhhhhh asked for at 12:00:01: it can still be paid; invoice hhhhhhhh asked for at 12:00:11]"},
		},
		{
			name: "second invoice after plain silence - should warn, because the first can still be paid", now: 9,
			before:         func(b *Board) { b.Node(shopKnows(1, unpaid, second)); b.See(held) },
			facts:          func(b *Board) { b.See(asks(8, "rrrrrrrr3", "lnbc2")) },
			expectedOutput: []string{"danger the app, invoice hhhhhhhh, 21 sat: the app asks to pay another invoice of the same price, and does not know that the first is paid or can still be paid [invoice hhhhhhhh asked for at 12:00:01: it can still be paid; invoice hhhhhhhh asked for at 12:00:08]"},
		},
		{
			name: "second invoice after a payment that failed for good - should stay dark", now: 9,
			before: func(b *Board) { b.Node(shopKnows(1, unpaid, second)); b.See(held) },
			facts: func(b *Board) {
				failed := went(1, 0)
				failed.State = Failed
				b.Node(payerKnows(7, failed))
				b.See(asks(8, "rrrrrrrr3", "lnbc2"))
			},
		},
		{
			name: "second invoice after a right refusal - should stay dark", now: 14,
			facts: func(b *Board) {
				b.Node(shopKnows(1, unpaid, second))
				b.See(held)
				b.See(says(7, "ssssssss1", "rrrrrrrr1", NotPaid, "PAYMENT_FAILED"))
				b.See(asks(9, "rrrrrrrr3", "lnbc2"))
				b.See(says(9.5, "ssssssss3", "rrrrrrrr3", Paid, "paid"))
				b.Node(shopKnows(10, unpaid, secondPaid))
			},
		},
		{
			name: "another app buys at the same price - should stay dark, because it reacts to nothing", now: 9,
			before: func(b *Board) { b.Node(shopKnows(1, unpaid, second)); b.See(held) },
			facts:  func(b *Board) { b.See(from(other, asks(8, "rrrrrrrr3", "lnbc2"))) },
		},
		{
			name: "app asks for something new while an unreadable request is held back - should only say that it cannot tell", now: 9,
			before: func(b *Board) {
				b.Node(shopKnows(1, second))
				b.Pass(passes(1, front, true, held, HeldBack))
			},
			facts:          func(b *Board) { b.See(asks(8, "rrrrrrrr3", "lnbc2")) },
			expectedOutput: []string{"watch the app, invoice hhhhhhhh, 21 sat: the app asks to pay an invoice while an earlier request of it is still on its way [bad still holds back request rrrrrrrr of 12:00:01; a21 cannot tell yet what it asks for; invoice hhhhhhhh asked for at 12:00:08]"},
		},
		{
			name: "one invoice asked for over two connections and paid once - should count one and leave the refused one alone", purchases: 1, now: 20,
			facts: func(b *Board) {
				b.See(held)
				b.See(says(1.5, "ssssssss1", "rrrrrrrr1", NotPaid, "QUOTA_EXCEEDED"))
				b.See(from(other, asks(10, "rrrrrrrr2", "lnbc1")))
				b.See(from(other, says(11, "ssssssss2", "rrrrrrrr2", Paid, "paid")))
				b.Node(shopKnows(12, paid))
				b.Node(payerKnows(12, went(10.2, 10.8)))
			},
		},
		{
			name: "two apps ask for one invoice and the second is refused because it is paid - should count one", purchases: 1, now: 20,
			facts: func(b *Board) {
				b.See(held)
				b.See(says(1.5, "ssssssss1", "rrrrrrrr1", Paid, "paid"))
				b.See(from(other, asks(10, "rrrrrrrr2", "lnbc1")))
				b.See(from(other, says(11, "ssssssss2", "rrrrrrrr2", NotPaid, "INTERNAL")))
				b.Node(shopKnows(12, paid))
				b.Node(payerKnows(12, went(1.2, 1.4)))
			},
			expectedOutput: []string{`danger another app, invoice hhhhhhhh, 21 sat: the wallet told the app "INTERNAL" about a payment that goes through [answer to pay_invoice rrrrrrrr at 12:00:11; cln-alice was paid 21 sat for invoice hhhhhhhh]`},
		},
		{
			name: "looked up just before the payment began, then told that it is paid - should stay dark", now: 3,
			facts: func(b *Board) {
				b.See(held)
				b.See(looksUp(1.05, "rrrrrrrr2", paid.Hash))
				b.See(says(1.1, "ssssssss2", "rrrrrrrr2", NotPaid, "NOT_FOUND"))
				b.See(says(1.6, "ssssssss1", "rrrrrrrr1", Paid, "paid"))
				b.Node(shopKnows(2, paid))
				b.Node(payerKnows(2, went(1.2, 1.5)))
			},
		},
		{
			name: "a21 saw the payment long after it was made - should not call it late", now: 13,
			before: func(b *Board) {
				answer := says(1.5, "ssssssss1", "rrrrrrrr1", Paid, "paid")
				b.Pass(passes(1, front, true, held, Passed))
				b.See(held)
				b.See(answer)
				b.Pass(passes(1.5, front, false, answer, Dropped))
			},
			facts:          func(b *Board) { b.Node(payerKnows(12, went(1.1, 1.4))) },
			expectedOutput: []string{"danger " + buys + ": the invoice is paid, and the app was not told [lnd paid 21 sat for invoice hhhhhhhh; pay_invoice rrrrrrrr: bad: the answer was dropped at 12:00:01; pay_invoice rrrrrrrr: strfry has the answer since 12:00:01]"},
		},
		{
			name: "relay died with the request it held back - should not say that it still holds it", now: 310,
			before: func(b *Board) {
				b.Node(shopKnows(1, unpaid))
				b.See(held)
				b.Pass(passes(1, front, false, held, HeldBack))
				b.Parts(at(1), []Part{{Name: front, Running: true, Pod: "1"}})
				b.Parts(at(3), []Part{{Name: front, State: "stopped"}})
				b.Parts(at(9), []Part{{Name: front, Running: true, Pod: "2"}})
			},
			facts: func(b *Board) {
				b.See(looksUp(300, "rrrrrrrr2", unpaid.Hash))
				b.See(says(301, "ssssssss2", "rrrrrrrr2", NotPaid, "NOT_FOUND"))
			},
		},
		{
			name: "relay was removed with the request it held back - should not say that it still holds it", now: 310,
			before: func(b *Board) {
				b.Node(shopKnows(1, unpaid))
				b.See(held)
				b.Pass(passes(1, front, false, held, HeldBack))
				b.Parts(at(1), []Part{{Name: front, Running: true, Pod: "1"}})
				b.Parts(at(3), nil)
			},
			facts: func(b *Board) {
				b.See(looksUp(300, "rrrrrrrr2", unpaid.Hash))
				b.See(says(301, "ssssssss2", "rrrrrrrr2", NotPaid, "NOT_FOUND"))
			},
		},
		{
			name: "many payments in one request - should say that it does not judge them, not that nobody asked", now: 20,
			facts: func(b *Board) {
				many := asks(1, "rrrrrrrr1", "")
				many.Request = &Request{Method: "multi_pay_invoice"}
				b.See(many)
				b.See(says(2, "ssssssss1", "rrrrrrrr1", Unclear, ""))
				b.Node(payerKnows(3, went(1.2, 1.4)))
			},
			expectedOutput: []string{"blind the app: a21 does not judge multi_pay_invoice yet [multi_pay_invoice rrrrrrrr at 12:00:01]"},
		},
		{
			name: "connection read only after the request - should judge it as if it had been known", now: 9,
			before: func(b *Board) { b.See(unread(held)); b.Node(shopKnows(2, unpaid)) },
			facts: func(b *Board) {
				b.See(held)
				b.See(says(8, "ssssssss1", "rrrrrrrr1", Paid, "paid"))
				b.Node(payerKnows(8, went(7, 7.9)))
			},
			expectedOutput: []string{"danger " + buys + ": the invoice was paid 7s after the app asked, when many no longer wait [pay_invoice rrrrrrrr was asked at 12:00:01; lnd paid 21 sat for invoice hhhhhhhh]"},
		},
		{
			name: "same event from a relay that a21 connects to again - should keep the time it was first there", now: 40,
			before: func(b *Board) {
				b.See(held)
				b.See(says(2, "ssssssss1", "rrrrrrrr1", NotPaid, "PAYMENT_FAILED"))
				b.See(asks(20, "rrrrrrrr2", "lnbc1"))
				b.See(says(21, "ssssssss2", "rrrrrrrr2", Paid, "paid"))
			},
			facts: func(b *Board) {
				b.See(says(30, "ssssssss2", "rrrrrrrr2", Paid, "paid"))
				b.See(asks(30, "rrrrrrrr2", "lnbc1"))
				b.See(says(30, "ssssssss1", "rrrrrrrr1", NotPaid, "PAYMENT_FAILED"))
				b.See(asks(30, "rrrrrrrr1", "lnbc1"))
				b.Node(shopKnows(31, paid))
				b.Node(payerKnows(31, went(20.5, 20.9)))
			},
		},
		{
			name: "request lost on the hostile relay, and sent to the relay behind by the app itself - should see that the app was told", now: 9,
			facts: func(b *Board) {
				b.Pass(passes(1, front, true, held, Dropped))
				b.See(held)
				b.See(says(1.5, "ssssssss1", "rrrrrrrr1", Paid, "paid"))
				b.Node(shopKnows(2, paid))
			},
			expectedOutput: []string{"watch the app: request rrrrrrrr was lost [by the log of bad]"},
		},
		{
			name: "request that a21 cannot read yet - should wait for the connection", now: 3,
			facts: func(b *Board) { b.See(unread(held)) },
		},
		{
			name: "wallet said no a moment ago and the payment went through - should wait for a better answer", now: 2,
			facts: func(b *Board) {
				b.See(held)
				b.See(looksUp(1.05, "rrrrrrrr2", paid.Hash))
				b.See(says(1.1, "ssssssss2", "rrrrrrrr2", NotPaid, "NOT_FOUND"))
				b.Node(shopKnows(1.8, paid))
			},
		},
		{
			name: "wallet said no a moment ago while a request was held back - should wait for the log", now: 9,
			before: func(b *Board) {
				b.Node(shopKnows(1, unpaid))
				b.See(held)
				b.Pass(passes(1, front, false, held, HeldBack))
			},
			facts: func(b *Board) {
				b.See(looksUp(8, "rrrrrrrr2", unpaid.Hash))
				b.See(says(8.5, "ssssssss2", "rrrrrrrr2", NotPaid, "NOT_FOUND"))
			},
		},
		{
			name: "told about the first only after it asked for the second - should still warn", now: 9,
			before: func(b *Board) { b.Node(shopKnows(1, unpaid, second)); b.See(held) },
			facts: func(b *Board) {
				b.See(asks(8, "rrrrrrrr3", "lnbc2"))
				b.See(says(8.5, "ssssssss1", "rrrrrrrr1", Paid, "paid"))
				b.Node(shopKnows(8.8, paid, second))
			},
			expectedOutput: []string{"danger " + buys + ": the app asks to pay another invoice of the same price, and does not know that the first is paid or can still be paid [invoice hhhhhhhh asked for at 12:00:01: cln-alice was paid 21 sat for invoice hhhhhhhh; invoice hhhhhhhh asked for at 12:00:08]"},
		},
		{
			name: "invoice of another price while a readable request is held back - should stay dark", now: 9,
			before: func(b *Board) {
				dearer := second
				dearer.Msat = 22000
				b.Node(shopKnows(1, unpaid, dearer))
				b.See(held)
				b.Pass(passes(1, front, false, held, HeldBack))
			},
			facts: func(b *Board) { b.See(asks(8, "rrrrrrrr3", "lnbc2")) },
		},
		{
			name: "two requests at the same moment, one held back - should not take one for a reaction to the other", now: 7,
			facts: func(b *Board) {
				b.Node(shopKnows(1, second))
				b.Pass(passes(1, front, true, held, HeldBack))
				b.See(asks(1.5, "rrrrrrrr3", "lnbc2"))
				b.See(says(2, "ssssssss3", "rrrrrrrr3", Paid, "paid"))
				b.Node(shopKnows(3, secondPaid))
			},
			expectedOutput: []string{
				"watch the app: request rrrrrrrr is held back [by the log of bad]",
				"watch the app: request rrrrrrrr has no answer after 5s [asked at 12:00:01; bad: the request was held back at 12:00:01; no relay that a21 can read has the request]",
			},
		},
		{
			name: "relay replaced between two looks - should know that what it held back is gone", now: 310,
			before: func(b *Board) {
				b.Node(shopKnows(1, unpaid))
				b.See(held)
				b.Pass(passes(1, front, false, held, HeldBack))
				b.Parts(at(1), []Part{{Name: front, Running: true, Pod: "1"}})
				b.Parts(at(3), []Part{{Name: front, Running: true, Pod: "2"}})
			},
			facts: func(b *Board) {
				b.See(looksUp(300, "rrrrrrrr2", unpaid.Hash))
				b.See(says(301, "ssssssss2", "rrrrrrrr2", NotPaid, "NOT_FOUND"))
			},
		},
		{
			name: "node asked again and again - should count from the first time it said paid", now: 8,
			before:         func(b *Board) { b.See(held); b.Node(shopKnows(2, paid)) },
			facts:          func(b *Board) { b.Node(shopKnows(7, paid)) },
			expectedOutput: []string{"danger " + buys + ": the invoice is paid, and the app was not told [cln-alice was paid 21 sat for invoice hhhhhhhh; pay_invoice rrrrrrrr: no relay has an answer from the wallet]"},
		},
		{
			name: "relay hands out an event again with its time in whole seconds - should keep the time a21 saw it", now: 5,
			facts: func(b *Board) {
				b.See(held)
				b.See(says(2.3, "ssssssss1", "rrrrrrrr1", NotPaid, "PAYMENT_FAILED"))
				b.See(asks(2.9, "rrrrrrrr2", "lnbc1"))
				b.See(asks(2, "rrrrrrrr2", "lnbc1"))
				underWay := went(3, 0)
				underWay.State = UnderWay
				b.Node(payerKnows(4, underWay))
			},
		},
		{
			name: "same invoice asked for again while the first request is held back - should not call it a second purchase", now: 12,
			before: func(b *Board) { b.Node(shopKnows(1, unpaid)); b.Pass(passes(1, front, true, held, HeldBack)) },
			facts: func(b *Board) {
				b.See(asks(9, "rrrrrrrr2", "lnbc1"))
				b.See(says(9.5, "ssssssss2", "rrrrrrrr2", Paid, "paid"))
				b.Node(shopKnows(10, paid))
			},
			expectedOutput: []string{"watch " + buys + ": the app asks to pay an invoice while an earlier request of it is still on its way [bad still holds back request rrrrrrrr of 12:00:01; a21 cannot tell yet what it asks for; invoice hhhhhhhh asked for at 12:00:09]"},
		},
		{
			name: "lookup said no while an unreadable request is held back, then another invoice - should warn before the first is paid", now: 16,
			before: func(b *Board) {
				b.Node(shopKnows(1, unpaid, second))
				b.Pass(passes(1, front, true, held, HeldBack))
				b.See(looksUp(7, "rrrrrrrr2", unpaid.Hash))
				b.See(says(7.2, "ssssssss2", "rrrrrrrr2", NotPaid, "NOT_FOUND"))
			},
			facts: func(b *Board) {
				b.See(asks(15, "rrrrrrrr3", "lnbc2"))
				b.See(asks(15, "rrrrrrrr4", "lnbc1"))
			},
			expectedOutput: []string{"danger " + buys + ": the app asks to pay another invoice of the same price, and does not know that the first is paid or can still be paid [bad still holds back request rrrrrrrr of 12:00:01, which may pay invoice hhhhhhhh; invoice hhhhhhhh asked for at 12:00:15]"},
		},
		{
			name: "invoice paid before the watch began - should not count it", purchases: 1, now: 20,
			facts: func(b *Board) {
				old, now := paid, secondPaid
				old.PaidAt, now.PaidAt = at(-100), at(10)
				b.Node(shopKnows(0.5, old, second))
				b.See(held)
				b.See(says(1.2, "ssssssss1", "rrrrrrrr1", Paid, "paid"))
				b.See(asks(9, "rrrrrrrr2", "lnbc2"))
				b.See(says(10, "ssssssss2", "rrrrrrrr2", Paid, "paid"))
				b.Node(shopKnows(11, old, now))
			},
		},
		{
			name: "payment failed in the end and the app was told - should stay dark when it buys again", now: 32,
			before: func(b *Board) {
				b.Node(shopKnows(1, unpaid, second))
				b.See(held)
				b.Pass(passes(1, front, false, held, HeldBack))
				b.See(looksUp(3, "rrrrrrrr2", unpaid.Hash))
				b.See(says(3.2, "ssssssss2", "rrrrrrrr2", NotPaid, "NOT_FOUND"))
				b.Look(at(5))
				b.Pass(passes(8, front, false, held, Delayed))
				failed := went(8.1, 0)
				failed.State = Failed
				b.See(says(10, "ssssssss1", "rrrrrrrr1", NotPaid, "PAYMENT_FAILED"))
				b.Node(payerKnows(12, failed))
			},
			facts: func(b *Board) { b.See(asks(30.5, "rrrrrrrr3", "lnbc2")) },
		},
		{
			name: "relay crashed and got the request again before a21 noticed - should know that it holds it", now: 9,
			before: func(b *Board) {
				b.Node(shopKnows(1, unpaid))
				b.Parts(at(0), []Part{{Name: front, Running: true, Pod: "1"}})
				b.See(held)
				b.Pass(passes(1, front, false, held, HeldBack))
				b.Pass(passes(3, front, false, held, HeldBack))
				b.Parts(at(4), []Part{{Name: front, Running: true, Pod: "1", Restarts: 1, Since: at(2)}})
			},
			facts: func(b *Board) {
				b.See(looksUp(6, "rrrrrrrr2", unpaid.Hash))
				b.See(says(7.2, "ssssssss2", "rrrrrrrr2", NotPaid, "NOT_FOUND"))
			},
			expectedOutput: []string{"danger " + buys + ": the wallet told the app \"NOT_FOUND\" while a request that may pay it is still on its way [answer to lookup_invoice rrrrrrrr at 12:00:07; bad still holds back pay_invoice rrrrrrrr]"},
		},
		{
			name: "relay not ready for a moment - should know that it still holds the request", now: 9,
			before: func(b *Board) {
				b.Node(shopKnows(1, unpaid))
				b.See(held)
				b.Pass(passes(1, front, false, held, HeldBack))
				b.Parts(at(1), []Part{{Name: front, Running: true, Pod: "1"}})
				b.Parts(at(3), []Part{{Name: front, State: "not ready", Pod: "1"}})
			},
			facts: func(b *Board) {
				b.See(looksUp(6, "rrrrrrrr2", unpaid.Hash))
				b.See(says(7.2, "ssssssss2", "rrrrrrrr2", NotPaid, "NOT_FOUND"))
			},
			expectedOutput: []string{"danger " + buys + ": the wallet told the app \"NOT_FOUND\" while a request that may pay it is still on its way [answer to lookup_invoice rrrrrrrr at 12:00:07; bad still holds back pay_invoice rrrrrrrr]"},
		},
		{
			name: "two purchases side by side, the first one slow - should not take the second for a reaction", now: 6.2,
			facts: func(b *Board) {
				b.Node(shopKnows(1, unpaid, second))
				b.See(held)
				b.See(asks(2.5, "rrrrrrrr2", "lnbc2"))
				b.See(says(3, "ssssssss2", "rrrrrrrr2", Paid, "paid"))
				b.Node(shopKnows(4, unpaid, secondPaid))
			},
			expectedOutput: []string{"watch the app: pay_invoice rrrrrrrr has no answer after 5s [asked at 12:00:01; no relay has an answer from the wallet]"},
		},
		{
			name: "wrong refusal in the same second as the request - should not take the request for a later one", now: 4,
			facts: func(b *Board) {
				b.See(held)
				b.See(says(1, "ssssssss1", "rrrrrrrr1", NotPaid, "INTERNAL"))
				b.Node(shopKnows(2, paid))
				b.Node(payerKnows(2, went(1.2, 1.5)))
			},
			expectedOutput: []string{"danger " + buys + ": the wallet told the app \"INTERNAL\" about a payment that goes through [answer to pay_invoice rrrrrrrr at 12:00:01; cln-alice was paid 21 sat for invoice hhhhhhhh]"},
		},
		{
			name: "app not told, and another app asks for the invoice too - should still say so for the first", now: 20,
			facts: func(b *Board) {
				b.See(looksUp(0.5, "rrrrrrrr0", paid.Hash))
				b.See(says(0.6, "ssssssss0", "rrrrrrrr0", NotPaid, "NOT_FOUND"))
				b.See(held)
				b.See(from(other, asks(3, "rrrrrrrr2", "lnbc1")))
				b.See(from(other, says(4, "ssssssss2", "rrrrrrrr2", Paid, "paid")))
				b.Node(shopKnows(5, paid))
				b.Node(payerKnows(5, went(3.1, 3.5)))
			},
			expectedOutput: []string{
				"watch the app: pay_invoice rrrrrrrr has no answer after 5s [asked at 12:00:01; no relay has an answer from the wallet]",
				"danger " + buys + ": the invoice is paid, and the app was not told [cln-alice was paid 21 sat for invoice hhhhhhhh; pay_invoice rrrrrrrr: no relay has an answer from the wallet; lookup_invoice rrrrrrrr: strfry has the answer since 12:00:00]",
			},
		},
		{
			name: "relay loses an answer that a21 saw no request for - should say that it may be an old one", now: 9,
			facts: func(b *Board) {
				b.Pass(passes(8, front, false, says(8, "ssssssss1", "rrrrrrrr1", Paid, "paid"), Dropped))
			},
			expectedOutput: []string{"watch the app: answer ssssssss was lost [by the log of bad; a21 had not seen the request it answers: it may be an old answer that is handed out again]"},
		},
		{
			name: "facts come in the wrong order - should put the requests in order of time", now: 14,
			facts: func(b *Board) {
				b.Node(shopKnows(1, unpaid, second))
				b.See(asks(9, "rrrrrrrr3", "lnbc2"))
				b.See(says(9.5, "ssssssss3", "rrrrrrrr3", Unclear, "pending"))
				b.See(asks(7, "rrrrrrrr2", "lnbc1"))
				b.See(says(7.5, "ssssssss2", "rrrrrrrr2", Unclear, "pending"))
				b.See(held)
				b.See(says(2, "ssssssss1", "rrrrrrrr1", Unclear, "pending"))
				late := paid
				late.PaidAt = at(13)
				b.Node(shopKnows(13.5, late, second))
			},
			expectedOutput: []string{
				"danger " + buys + ": the invoice was paid 6s after the app asked, when many no longer wait [pay_invoice rrrrrrrr was asked at 12:00:07; cln-alice was paid 21 sat for invoice hhhhhhhh]",
				"danger " + buys + ": the app asks to pay another invoice of the same price, and does not know that the first is paid or can still be paid [invoice hhhhhhhh asked for at 12:00:01: cln-alice was paid 21 sat for invoice hhhhhhhh; invoice hhhhhhhh asked for at 12:00:09]",
			},
		},
		{
			name: "retry of the same invoice rightly refused while an unreadable request is held back - should not suspect that one of it", now: 12,
			before: func(b *Board) { b.Node(shopKnows(1, unpaid)); b.Pass(passes(1, front, true, held, HeldBack)) },
			facts: func(b *Board) {
				b.See(asks(9, "rrrrrrrr2", "lnbc1"))
				b.See(says(9.5, "ssssssss2", "rrrrrrrr2", NotPaid, "PAYMENT_FAILED"))
			},
			expectedOutput: []string{"watch " + buys + ": the app asks to pay an invoice while an earlier request of it is still on its way [bad still holds back request rrrrrrrr of 12:00:01; a21 cannot tell yet what it asks for; invoice hhhhhhhh asked for at 12:00:09]"},
		},
		{
			name: "quick app told no while its request is held back - should warn at its second invoice", now: 5.5,
			before: func(b *Board) {
				b.Node(shopKnows(1, unpaid, second))
				b.See(held)
				b.Pass(passes(1, front, false, held, HeldBack))
				b.See(looksUp(1.5, "rrrrrrrr2", unpaid.Hash))
				b.See(says(2, "ssssssss2", "rrrrrrrr2", NotPaid, "NOT_FOUND"))
			},
			facts:          func(b *Board) { b.See(asks(4, "rrrrrrrr3", "lnbc2")) },
			expectedOutput: []string{"danger " + buys + ": the app asks to pay another invoice of the same price, and does not know that the first is paid or can still be paid [invoice hhhhhhhh asked for at 12:00:01: it can still be paid; invoice hhhhhhhh asked for at 12:00:04]"},
		},
		{
			name: "told no only after it had asked for the second - should not take that for a reaction", now: 5.5,
			before: func(b *Board) {
				b.Node(shopKnows(1, unpaid, second))
				b.See(held)
				b.Pass(passes(1, front, false, held, HeldBack))
				b.See(asks(2, "rrrrrrrr3", "lnbc2"))
			},
			facts: func(b *Board) {
				b.See(looksUp(3, "rrrrrrrr2", unpaid.Hash))
				b.See(says(4, "ssssssss2", "rrrrrrrr2", NotPaid, "NOT_FOUND"))
			},
			expectedOutput: []string{"danger " + buys + ": the wallet told the app \"NOT_FOUND\" while a request that may pay it is still on its way [answer to lookup_invoice rrrrrrrr at 12:00:04; bad still holds back pay_invoice rrrrrrrr]"},
		},
		{
			name: "unreadable request of another app is held back - should stay dark for this one", now: 9,
			before: func(b *Board) {
				b.Node(shopKnows(1, second))
				b.Pass(passes(1, front, true, from(other, held), HeldBack))
			},
			facts: func(b *Board) { b.See(asks(8, "rrrrrrrr3", "lnbc2")) },
		},
		{
			name: "lookup said no while an unreadable request is held back, then an invoice of another price - should stay dark", now: 16,
			before: func(b *Board) {
				dearer := second
				dearer.Msat = 22000
				b.Node(shopKnows(1, unpaid, dearer))
				b.Pass(passes(1, front, true, held, HeldBack))
				b.See(looksUp(7, "rrrrrrrr2", unpaid.Hash))
				b.See(says(7.2, "ssssssss2", "rrrrrrrr2", NotPaid, "NOT_FOUND"))
			},
			facts: func(b *Board) { b.See(asks(15, "rrrrrrrr3", "lnbc2")) },
		},
		{
			name: "first payment failed, was asked for again, and a21 has no newer news - should warn at another invoice", now: 13,
			before: func(b *Board) {
				failed := went(1.2, 0)
				failed.State = Failed
				b.Node(shopKnows(1, unpaid, second))
				b.See(held)
				b.Node(payerKnows(3, failed))
				b.See(asks(4, "rrrrrrrr2", "lnbc1"))
			},
			facts:          func(b *Board) { b.See(asks(12, "rrrrrrrr3", "lnbc2")) },
			expectedOutput: []string{"danger " + buys + ": the app asks to pay another invoice of the same price, and does not know that the first is paid or can still be paid [invoice hhhhhhhh asked for at 12:00:01: it can still be paid; invoice hhhhhhhh asked for at 12:00:12]"},
		},
		{
			name: "first payment failed, and a second request for it is held back - should warn at another invoice", now: 13,
			before: func(b *Board) {
				failed := went(1.2, 0)
				failed.State = Failed
				again := asks(4, "rrrrrrrr2", "lnbc1")
				b.Node(shopKnows(1, unpaid, second))
				b.See(held)
				b.See(again)
				b.Pass(passes(4, front, false, again, HeldBack))
				b.Node(payerKnows(6, failed))
			},
			facts:          func(b *Board) { b.See(asks(12, "rrrrrrrr3", "lnbc2")) },
			expectedOutput: []string{"danger " + buys + ": the app asks to pay another invoice of the same price, and does not know that the first is paid or can still be paid [invoice hhhhhhhh asked for at 12:00:01: it can still be paid; invoice hhhhhhhh asked for at 12:00:12]"},
		},
		{
			name: "relay crashed with the request it held back - should not say that it still holds it", now: 9,
			before: func(b *Board) {
				b.Node(shopKnows(1, unpaid))
				b.Parts(at(0), []Part{{Name: front, Running: true, Pod: "1"}})
				b.See(held)
				b.Pass(passes(1, front, false, held, HeldBack))
				b.Parts(at(4), []Part{{Name: front, Running: true, Pod: "1", Restarts: 1, Since: at(2)}})
			},
			facts: func(b *Board) {
				b.See(looksUp(6, "rrrrrrrr2", unpaid.Hash))
				b.See(says(7.2, "ssssssss2", "rrrrrrrr2", NotPaid, "NOT_FOUND"))
			},
		},
		{
			name: "refused, asked for again without an answer, then another invoice - should warn, because the refusal was about the first try", now: 17,
			before: func(b *Board) {
				b.Node(shopKnows(1, unpaid, second))
				b.See(held)
				b.See(says(1.5, "ssssssss1", "rrrrrrrr1", NotPaid, "PAYMENT_FAILED"))
				b.See(asks(3, "rrrrrrrr2", "lnbc1"))
			},
			facts:          func(b *Board) { b.See(asks(15, "rrrrrrrr3", "lnbc2")) },
			expectedOutput: []string{"danger " + buys + ": the app asks to pay another invoice of the same price, and does not know that the first is paid or can still be paid [invoice hhhhhhhh asked for at 12:00:01: it can still be paid; invoice hhhhhhhh asked for at 12:00:15]"},
		},
		{
			name: "looked up before it was asked for again without an answer, then another invoice - should warn", now: 17,
			before: func(b *Board) {
				b.Node(shopKnows(1, unpaid, second))
				b.See(held)
				b.See(looksUp(2, "rrrrrrrr0", unpaid.Hash))
				b.See(says(2.2, "ssssssss0", "rrrrrrrr0", NotPaid, "NOT_FOUND"))
				b.See(asks(3, "rrrrrrrr2", "lnbc1"))
			},
			facts:          func(b *Board) { b.See(asks(15, "rrrrrrrr3", "lnbc2")) },
			expectedOutput: []string{"danger " + buys + ": the app asks to pay another invoice of the same price, and does not know that the first is paid or can still be paid [invoice hhhhhhhh asked for at 12:00:01: it can still be paid; invoice hhhhhhhh asked for at 12:00:15]"},
		},
		{
			name: "looked up after the only request and told no, then another invoice - should warn, because the request itself has no answer", now: 17,
			before: func(b *Board) {
				b.Node(shopKnows(1, unpaid, second))
				b.See(held)
				b.See(looksUp(8, "rrrrrrrr2", unpaid.Hash))
				b.See(says(8.2, "ssssssss2", "rrrrrrrr2", NotPaid, "NOT_FOUND"))
			},
			facts:          func(b *Board) { b.See(asks(15, "rrrrrrrr3", "lnbc2")) },
			expectedOutput: []string{"danger " + buys + ": the app asks to pay another invoice of the same price, and does not know that the first is paid or can still be paid [invoice hhhhhhhh asked for at 12:00:01: it can still be paid; invoice hhhhhhhh asked for at 12:00:15]"},
		},
		{
			name: "refused for good after the wallet had been in danger, then another invoice - should stay dark", now: 17,
			before: func(b *Board) {
				b.Node(shopKnows(1, unpaid, second))
				b.See(held)
				b.Pass(passes(1, front, false, held, HeldBack))
				b.See(looksUp(3, "rrrrrrrr2", unpaid.Hash))
				b.See(says(3.2, "ssssssss2", "rrrrrrrr2", NotPaid, "NOT_FOUND"))
				b.Look(at(5))
				b.Pass(passes(8, front, false, held, Delayed))
				b.See(says(8.2, "ssssssss1", "rrrrrrrr1", NotPaid, "QUOTA_EXCEEDED"))
			},
			facts: func(b *Board) { b.See(asks(15, "rrrrrrrr3", "lnbc2")) },
		},
		{
			name: "refused for good and the refusal was lost, then another invoice - should not say that the first can still be paid", now: 17,
			before: func(b *Board) {
				b.Node(shopKnows(1, unpaid, second))
				b.See(held)
				refusal := says(8.2, "ssssssss1", "rrrrrrrr1", NotPaid, "QUOTA_EXCEEDED")
				b.Pass(passes(1, front, true, held, Passed))
				b.See(refusal)
				b.Pass(passes(8.2, front, false, refusal, Dropped))
			},
			facts: func(b *Board) { b.See(asks(15, "rrrrrrrr3", "lnbc2")) },
		},
		{
			name: "second try refused while the first is still held back, then another invoice - should warn", now: 17,
			before: func(b *Board) {
				b.Node(shopKnows(1, unpaid, second))
				b.See(held)
				b.Pass(passes(1, front, false, held, HeldBack))
				b.See(looksUp(3, "rrrrrrrr2", unpaid.Hash))
				b.See(says(3.2, "ssssssss2", "rrrrrrrr2", NotPaid, "NOT_FOUND"))
				b.Look(at(5))
				b.See(asks(9, "rrrrrrrr4", "lnbc1"))
				b.See(says(9.2, "ssssssss4", "rrrrrrrr4", NotPaid, "QUOTA_EXCEEDED"))
			},
			facts:          func(b *Board) { b.See(asks(15, "rrrrrrrr3", "lnbc2")) },
			expectedOutput: []string{"danger " + buys + ": the app asks to pay another invoice of the same price, and does not know that the first is paid or can still be paid [invoice hhhhhhhh asked for at 12:00:01: it can still be paid; invoice hhhhhhhh asked for at 12:00:15]"},
		},
		{
			name: "second try refused while the wallet has not answered the first, then another invoice - should warn", now: 17,
			before: func(b *Board) {
				b.Node(shopKnows(1, unpaid, second))
				b.See(held)
				b.Pass(passes(1, front, false, held, HeldBack))
				b.See(looksUp(3, "rrrrrrrr2", unpaid.Hash))
				b.See(says(3.2, "ssssssss2", "rrrrrrrr2", NotPaid, "NOT_FOUND"))
				b.Look(at(5))
				b.Pass(passes(8, front, false, held, Delayed))
				b.See(asks(9, "rrrrrrrr4", "lnbc1"))
				b.See(says(9.2, "ssssssss4", "rrrrrrrr4", NotPaid, "QUOTA_EXCEEDED"))
			},
			facts:          func(b *Board) { b.See(asks(15, "rrrrrrrr3", "lnbc2")) },
			expectedOutput: []string{"danger " + buys + ": the app asks to pay another invoice of the same price, and does not know that the first is paid or can still be paid [invoice hhhhhhhh asked for at 12:00:01: it can still be paid; invoice hhhhhhhh asked for at 12:00:15]"},
		},
		{
			name: "refused although it is paid, then another invoice - should warn", now: 17,
			before: func(b *Board) {
				b.Node(shopKnows(1, unpaid, second))
				b.See(held)
				b.See(says(2, "ssssssss1", "rrrrrrrr1", NotPaid, "INTERNAL"))
				b.Node(shopKnows(3, paid, second))
				b.Node(payerKnows(3, went(1.2, 1.5)))
			},
			facts:          func(b *Board) { b.See(asks(15, "rrrrrrrr3", "lnbc2")) },
			expectedOutput: []string{"danger " + buys + ": the app asks to pay another invoice of the same price, and does not know that the first is paid or can still be paid [invoice hhhhhhhh asked for at 12:00:01: cln-alice was paid 21 sat for invoice hhhhhhhh; invoice hhhhhhhh asked for at 12:00:15]"},
		},
		{
			name: "refused for good, then another invoice, then the first is tried again and held back - should stay dark about the other invoice", now: 17,
			before: func(b *Board) {
				b.Node(shopKnows(1, unpaid, second))
				b.See(held)
				b.Pass(passes(1, front, false, held, HeldBack))
				b.See(looksUp(3, "rrrrrrrr2", unpaid.Hash))
				b.See(says(3.2, "ssssssss2", "rrrrrrrr2", NotPaid, "NOT_FOUND"))
				b.Look(at(5))
				b.Pass(passes(8, front, false, held, Delayed))
				b.See(says(8.2, "ssssssss1", "rrrrrrrr1", NotPaid, "QUOTA_EXCEEDED"))
			},
			facts: func(b *Board) {
				again := asks(16, "rrrrrrrr4", "lnbc1")
				b.See(asks(15, "rrrrrrrr3", "lnbc2"))
				b.See(again)
				b.Pass(passes(16, front, false, again, HeldBack))
			},
			expectedOutput: []string{"watch the app: request rrrrrrrr is held back [by the log of bad]"},
		},
		{
			name: "impatient app buys again after the answer was lost - should warn although it waited less than 5 s", now: 6,
			before: func(b *Board) {
				b.Node(shopKnows(1, unpaid, second))
				b.See(held)
				answer := says(1.5, "ssssssss1", "rrrrrrrr1", Paid, "paid")
				b.Pass(passes(1, front, true, held, Passed))
				b.See(answer)
				b.Pass(passes(1.5, front, false, answer, Dropped))
				b.Node(shopKnows(2, paid, second))
			},
			facts:          func(b *Board) { b.See(asks(3.5, "rrrrrrrr3", "lnbc2")) },
			expectedOutput: []string{"danger " + buys + ": the app asks to pay another invoice of the same price, and does not know that the first is paid or can still be paid [invoice hhhhhhhh asked for at 12:00:01: cln-alice was paid 21 sat for invoice hhhhhhhh; invoice hhhhhhhh asked for at 12:00:03]"},
		},
		{
			name: "two purchases side by side before the first answer is lost - should not take the second for a reaction", now: 5.9,
			before: func(b *Board) {
				b.Node(shopKnows(1, unpaid, second))
				b.See(held)
				b.See(asks(1.2, "rrrrrrrr3", "lnbc2"))
				b.Pass(passes(1, front, true, held, Passed))
				b.Node(shopKnows(1.1, paid, second))
			},
			facts: func(b *Board) {
				answer := says(1.5, "ssssssss1", "rrrrrrrr1", Paid, "paid")
				b.See(answer)
				b.Pass(passes(1.5, front, false, answer, Dropped))
				b.See(says(1.8, "ssssssss3", "rrrrrrrr3", Paid, "paid"))
			},
			expectedOutput: []string{
				"watch the app: answer ssssssss was lost [by the log of bad]",
				"danger " + buys + ": the invoice is paid, and the app was not told [cln-alice was paid 21 sat for invoice hhhhhhhh; pay_invoice rrrrrrrr: bad: the answer was dropped at 12:00:01; pay_invoice rrrrrrrr: strfry has the answer since 12:00:01]",
			},
		},
		{
			name: "impatient app told no while an unreadable request is held back - should warn at its second invoice", now: 5.9,
			before: func(b *Board) {
				b.Node(shopKnows(1, unpaid, second))
				b.Pass(passes(1, front, true, held, HeldBack))
				b.See(looksUp(2, "rrrrrrrr2", unpaid.Hash))
				b.See(says(2.2, "ssssssss2", "rrrrrrrr2", NotPaid, "NOT_FOUND"))
			},
			facts: func(b *Board) {
				b.See(asks(3.4, "rrrrrrrr3", "lnbc2"))
				b.See(looksUp(4.3, "rrrrrrrr4", unpaid.Hash))
				b.See(says(4.5, "ssssssss4", "rrrrrrrr4", NotPaid, "NOT_FOUND"))
			},
			expectedOutput: []string{"danger " + buys + ": the app asks to pay another invoice of the same price, and does not know that the first is paid or can still be paid [bad still holds back request rrrrrrrr of 12:00:01, which may pay invoice hhhhhhhh; invoice hhhhhhhh asked for at 12:00:03]"},
		},
		{
			name: "told no about an unreadable request only after it had asked for the second - should not take that for a reaction", now: 5.9,
			before: func(b *Board) {
				b.Node(shopKnows(1, unpaid, second))
				b.Pass(passes(1, front, true, held, HeldBack))
				b.See(looksUp(3, "rrrrrrrr2", unpaid.Hash))
				b.See(says(3.2, "ssssssss2", "rrrrrrrr2", NotPaid, "NOT_FOUND"))
				b.Look(at(4.9))
			},
			facts: func(b *Board) {
				b.See(asks(2, "rrrrrrrr3", "lnbc2"))
				b.See(says(2.5, "ssssssss3", "rrrrrrrr3", Paid, "paid"))
			},
		},
		{
			name: "an answer was lost before the invoice was paid, and the other one was asked for in between - should not take that for a reaction", now: 5.9,
			before: func(b *Board) {
				b.Node(shopKnows(1, unpaid, second))
				b.See(held)
				pending := says(1.5, "ssssssss1", "rrrrrrrr1", Unclear, "pending")
				b.Pass(passes(1, front, true, held, Passed))
				b.See(pending)
				b.Pass(passes(1.5, front, false, pending, Dropped))
				b.See(asks(2, "rrrrrrrr3", "lnbc2"))
				b.See(says(2.5, "ssssssss3", "rrrrrrrr3", Paid, "paid"))
			},
			facts:          func(b *Board) { b.Node(shopKnows(3, paid, secondPaid)) },
			expectedOutput: []string{"danger " + buys + ": the invoice is paid, and the app was not told [cln-alice was paid 21 sat for invoice hhhhhhhh; pay_invoice rrrrrrrr: bad: the answer was dropped at 12:00:01; pay_invoice rrrrrrrr: strfry has the answer since 12:00:01]"},
		},
		{
			name: "answer lost a moment ago - should wait for a copy over another relay", now: 4,
			before: func(b *Board) {
				b.Node(shopKnows(1, unpaid, second))
				b.See(held)
				b.Pass(passes(1, front, true, held, Passed))
				b.Node(shopKnows(2, paid))
			},
			facts: func(b *Board) {
				answer := says(3.5, "ssssssss1", "rrrrrrrr1", Paid, "paid")
				b.See(answer)
				b.Pass(passes(3.5, front, false, answer, Dropped))
			},
			expectedOutput: []string{"watch the app: answer ssssssss was lost [by the log of bad]"},
		},
		{
			name: "impatient app buys again before a21 heard of the payment - should go by the time at the node", now: 5.9,
			before: func(b *Board) {
				b.Node(shopKnows(1, unpaid, second))
				b.See(held)
				answer := says(1.5, "ssssssss1", "rrrrrrrr1", Paid, "paid")
				b.Pass(passes(1, front, true, held, Passed))
				b.See(answer)
				b.Pass(passes(1.5, front, false, answer, Dropped))
			},
			facts: func(b *Board) {
				b.See(asks(3.5, "rrrrrrrr3", "lnbc2"))
				b.Node(payerKnows(5, went(1.1, 1.4)))
			},
			expectedOutput: []string{
				"danger " + buys + ": the invoice is paid, and the app was not told [lnd paid 21 sat for invoice hhhhhhhh; pay_invoice rrrrrrrr: bad: the answer was dropped at 12:00:01; pay_invoice rrrrrrrr: strfry has the answer since 12:00:01]",
				"danger " + buys + ": the app asks to pay another invoice of the same price, and does not know that the first is paid or can still be paid [invoice hhhhhhhh asked for at 12:00:01: lnd paid 21 sat for invoice hhhhhhhh; invoice hhhhhhhh asked for at 12:00:03]",
			},
		},
		{
			name: "bought again after a long wait, and only then told no about an unreadable request - should still warn", now: 12,
			before: func(b *Board) {
				b.Node(shopKnows(1, unpaid, second))
				b.Pass(passes(1, front, true, held, HeldBack))
				b.See(asks(8, "rrrrrrrr3", "lnbc2"))
			},
			facts: func(b *Board) {
				b.See(looksUp(9, "rrrrrrrr2", unpaid.Hash))
				b.See(says(9.2, "ssssssss2", "rrrrrrrr2", NotPaid, "NOT_FOUND"))
			},
			expectedOutput: []string{
				"danger " + buys + ": the wallet told the app \"NOT_FOUND\" while a request that may pay it is still on its way [answer to lookup_invoice rrrrrrrr at 12:00:09; bad still holds back request rrrrrrrr]",
				"danger " + buys + ": the app asks to pay another invoice of the same price, and does not know that the first is paid or can still be paid [bad still holds back request rrrrrrrr of 12:00:01, which may pay invoice hhhhhhhh; invoice hhhhhhhh asked for at 12:00:08]",
			},
		},
		{
			name: "refused while a relay still holds back a copy of the same request, then another invoice - should warn", now: 17,
			before: func(b *Board) {
				b.Node(shopKnows(1, unpaid, second))
				b.See(held)
				b.Pass(passes(1, front, true, held, HeldBack))
				b.See(says(2, "ssssssss1", "rrrrrrrr1", NotPaid, "QUOTA_EXCEEDED"))
			},
			facts:          func(b *Board) { b.See(asks(15, "rrrrrrrr3", "lnbc2")) },
			expectedOutput: []string{"danger " + buys + ": the app asks to pay another invoice of the same price, and does not know that the first is paid or can still be paid [invoice hhhhhhhh asked for at 12:00:01: it can still be paid; invoice hhhhhhhh asked for at 12:00:15]"},
		},
		{
			name: "refused for good while the request of another app for that invoice is held back - should stay dark for this one", now: 17,
			before: func(b *Board) {
				b.Node(shopKnows(1, unpaid, second))
				b.See(held)
				theirs := from(other, asks(2, "rrrrrrrr5", "lnbc1"))
				b.See(theirs)
				b.Pass(passes(2, front, false, theirs, HeldBack))
				b.Look(at(7))
				b.See(says(8.2, "ssssssss1", "rrrrrrrr1", NotPaid, "QUOTA_EXCEEDED"))
			},
			facts: func(b *Board) { b.See(asks(15, "rrrrrrrr3", "lnbc2")) },
		},
		{
			name: "told only that it is pending, then another invoice - should warn", now: 17,
			before: func(b *Board) {
				b.Node(shopKnows(1, unpaid, second))
				b.See(held)
				b.See(says(2, "ssssssss1", "rrrrrrrr1", Unclear, "pending"))
				b.See(asks(3, "rrrrrrrr2", "lnbc1"))
				b.Look(at(9))
				b.See(says(9.5, "ssssssss2", "rrrrrrrr2", Unclear, "pending"))
			},
			facts:          func(b *Board) { b.See(asks(15, "rrrrrrrr3", "lnbc2")) },
			expectedOutput: []string{"danger " + buys + ": the app asks to pay another invoice of the same price, and does not know that the first is paid or can still be paid [invoice hhhhhhhh asked for at 12:00:01: it can still be paid; invoice hhhhhhhh asked for at 12:00:15]"},
		},
		{
			name: "a21 learns only later when the money arrived - should see that the app was already wrong when it bought again", now: 5.9,
			before: func(b *Board) {
				b.Node(shopKnows(1, unpaid, second))
				b.See(held)
				answer := says(1.5, "ssssssss1", "rrrrrrrr1", Paid, "paid")
				b.Pass(passes(1, front, true, held, Passed))
				b.See(answer)
				b.Pass(passes(1.5, front, false, answer, Dropped))
				b.See(asks(3.5, "rrrrrrrr3", "lnbc2"))
				b.Node(shopKnows(3.8, paid, second))
			},
			facts:          func(b *Board) { b.Node(payerKnows(5, went(1.1, 1.4))) },
			expectedOutput: []string{"danger " + buys + ": the app asks to pay another invoice of the same price, and does not know that the first is paid or can still be paid [invoice hhhhhhhh asked for at 12:00:01: cln-alice was paid 21 sat for invoice hhhhhhhh; invoice hhhhhhhh asked for at 12:00:03]"},
		},
		{
			name: "payment failed and was refused, asked for again without an answer, and the node still shows the old failure - should warn at another invoice", now: 17,
			before: func(b *Board) {
				b.Node(shopKnows(1, unpaid, second))
				b.See(held)
				failed := went(1.1, 0)
				failed.State = Failed
				b.See(says(1.5, "ssssssss1", "rrrrrrrr1", NotPaid, "PAYMENT_FAILED"))
				b.See(asks(3, "rrrrrrrr2", "lnbc1"))
				b.Node(payerKnows(14, failed))
			},
			facts:          func(b *Board) { b.See(asks(15, "rrrrrrrr3", "lnbc2")) },
			expectedOutput: []string{"danger " + buys + ": the app asks to pay another invoice of the same price, and does not know that the first is paid or can still be paid [invoice hhhhhhhh asked for at 12:00:01: it can still be paid; invoice hhhhhhhh asked for at 12:00:15]"},
		},
		{
			name: "payment failed and was refused twice, and the node shows only the second failure - should stay dark at another invoice", now: 17,
			before: func(b *Board) {
				b.Node(shopKnows(1, unpaid, second))
				b.See(held)
				failed := went(1.1, 0)
				failed.State = Failed
				b.See(says(1.5, "ssssssss1", "rrrrrrrr1", NotPaid, "PAYMENT_FAILED"))
				b.See(asks(3, "rrrrrrrr2", "lnbc1"))
				b.Look(at(9))
				failed.Started = at(9.1)
				b.See(says(9.5, "ssssssss2", "rrrrrrrr2", NotPaid, "PAYMENT_FAILED"))
				b.Node(payerKnows(14, failed))
			},
			facts: func(b *Board) { b.See(asks(15, "rrrrrrrr3", "lnbc2")) },
		},
		{
			name: "payment of the newest request failed and its refusal never came - should stay dark at another invoice", now: 17,
			before: func(b *Board) {
				b.Node(shopKnows(1, unpaid, second))
				b.See(held)
				failed := went(1.1, 0)
				failed.State = Failed
				b.Node(payerKnows(14, failed))
			},
			facts: func(b *Board) { b.See(asks(15, "rrrrrrrr3", "lnbc2")) },
		},
		{
			name: "first request without an answer, the second one refused, then another invoice - should warn, because the first can still be paid", now: 17,
			before: func(b *Board) {
				b.Node(shopKnows(1, unpaid, second))
				b.See(held)
				b.See(asks(8.5, "rrrrrrrr2", "lnbc1"))
				b.See(says(8.8, "ssssssss2", "rrrrrrrr2", NotPaid, "QUOTA_EXCEEDED"))
			},
			facts:          func(b *Board) { b.See(asks(15, "rrrrrrrr3", "lnbc2")) },
			expectedOutput: []string{"danger " + buys + ": the app asks to pay another invoice of the same price, and does not know that the first is paid or can still be paid [invoice hhhhhhhh asked for at 12:00:01: it can still be paid; invoice hhhhhhhh asked for at 12:00:15]"},
		},
		{
			name: "refused, asked for again and paid, and another invoice moments later - should stay dark", now: 12.2,
			before: func(b *Board) {
				b.Node(shopKnows(1, unpaid, second))
				b.See(held)
				b.See(says(1.5, "ssssssss1", "rrrrrrrr1", NotPaid, "PAYMENT_FAILED"))
				b.See(asks(10, "rrrrrrrr2", "lnbc1"))
				b.See(says(11, "ssssssss2", "rrrrrrrr2", Paid, "paid"))
				b.Node(payerKnows(11.5, went(10.2, 10.8)))
			},
			facts: func(b *Board) { b.See(asks(12, "rrrrrrrr3", "lnbc2")) },
		},
		{
			name: "refused for good only after another invoice was asked for, and the refusal was lost - should not say that the first can still be paid", now: 9,
			before: func(b *Board) {
				b.Node(shopKnows(1, unpaid, second))
				b.See(held)
			},
			facts: func(b *Board) {
				refusal := says(8.2, "ssssssss1", "rrrrrrrr1", NotPaid, "QUOTA_EXCEEDED")
				b.See(asks(8, "rrrrrrrr3", "lnbc2"))
				b.Pass(passes(1, front, true, held, Passed))
				b.See(refusal)
				b.Pass(passes(8.2, front, false, refusal, Dropped))
			},
			expectedOutput: []string{"watch the app: answer ssssssss was lost [by the log of bad]"},
		},
		{
			name: "answer lost twice, and another invoice asked for at the moment of the first loss - should count from the first", now: 5.9,
			before: func(b *Board) {
				b.Node(shopKnows(1, unpaid, second))
				b.See(held)
				answer := says(1.5, "ssssssss1", "rrrrrrrr1", Paid, "paid")
				b.Pass(passes(1, front, true, held, Passed))
				b.See(answer)
				b.Node(shopKnows(1.4, paid, second))
				b.Pass(passes(3.5, front, false, answer, Dropped))
				b.Pass(passes(4.5, front, false, answer, Dropped))
			},
			facts: func(b *Board) { b.See(asks(3.5, "rrrrrrrr3", "lnbc2")) },
			expectedOutput: []string{
				"danger " + buys + ": the invoice is paid, and the app was not told [cln-alice was paid 21 sat for invoice hhhhhhhh; pay_invoice rrrrrrrr: bad: the answer was dropped at 12:00:03; pay_invoice rrrrrrrr: bad: the answer was dropped at 12:00:04; pay_invoice rrrrrrrr: strfry has the answer since 12:00:01]",
				"danger " + buys + ": the app asks to pay another invoice of the same price, and does not know that the first is paid or can still be paid [invoice hhhhhhhh asked for at 12:00:01: cln-alice was paid 21 sat for invoice hhhhhhhh; invoice hhhhhhhh asked for at 12:00:03]",
			},
		},
		{
			name: "first request without an answer, the second one failed and was refused, then another invoice - should warn, because the first can still be paid", now: 17,
			before: func(b *Board) {
				b.Node(shopKnows(1, unpaid, second))
				b.See(held)
				failed := went(2.2, 0)
				failed.State = Failed
				b.See(asks(2.1, "rrrrrrrr2", "lnbc1"))
				b.See(says(2.6, "ssssssss2", "rrrrrrrr2", NotPaid, "PAYMENT_FAILED"))
				b.Node(payerKnows(14, failed))
			},
			facts:          func(b *Board) { b.See(asks(15, "rrrrrrrr3", "lnbc2")) },
			expectedOutput: []string{"danger " + buys + ": the app asks to pay another invoice of the same price, and does not know that the first is paid or can still be paid [invoice hhhhhhhh asked for at 12:00:01: it can still be paid; invoice hhhhhhhh asked for at 12:00:15]"},
		},
		{
			name: "first request without an answer, the second one refused, and another invoice moments later - should warn at once", now: 4.6,
			before: func(b *Board) {
				b.Node(shopKnows(1, unpaid, second))
				b.See(held)
				b.See(asks(2, "rrrrrrrr2", "lnbc1"))
			},
			facts: func(b *Board) {
				b.See(says(3, "ssssssss2", "rrrrrrrr2", NotPaid, "QUOTA_EXCEEDED"))
				b.See(asks(4.5, "rrrrrrrr3", "lnbc2"))
			},
			expectedOutput: []string{"danger " + buys + ": the app asks to pay another invoice of the same price, and does not know that the first is paid or can still be paid [invoice hhhhhhhh asked for at 12:00:01: it can still be paid; invoice hhhhhhhh asked for at 12:00:04]"},
		},
		{
			name: "payment failed while a relay still holds back a copy of its request, then another invoice - should warn", now: 17,
			before: func(b *Board) {
				b.Node(shopKnows(1, unpaid, second))
				b.See(held)
				failed := went(1.2, 0)
				failed.State = Failed
				b.Pass(passes(1, front, true, held, HeldBack))
				b.Node(payerKnows(14, failed))
			},
			facts:          func(b *Board) { b.See(asks(15, "rrrrrrrr3", "lnbc2")) },
			expectedOutput: []string{"danger " + buys + ": the app asks to pay another invoice of the same price, and does not know that the first is paid or can still be paid [invoice hhhhhhhh asked for at 12:00:01: it can still be paid; invoice hhhhhhhh asked for at 12:00:15]"},
		},
		{
			name: "payment still under way, then another invoice - should warn", now: 17,
			before: func(b *Board) {
				b.Node(shopKnows(1, unpaid, second))
				b.See(held)
				underWay := went(1.2, 0)
				underWay.State = UnderWay
				b.Node(payerKnows(14, underWay))
			},
			facts:          func(b *Board) { b.See(asks(15, "rrrrrrrr3", "lnbc2")) },
			expectedOutput: []string{"danger " + buys + ": the app asks to pay another invoice of the same price, and does not know that the first is paid or can still be paid [invoice hhhhhhhh asked for at 12:00:01: it can still be paid; invoice hhhhhhhh asked for at 12:00:15]"},
		},
		{
			name: "refused only after another invoice was asked for, and then tried again - should warn, because the first can be paid again", now: 9,
			before: func(b *Board) {
				b.Node(shopKnows(1, unpaid, second))
				b.See(held)
			},
			facts: func(b *Board) {
				b.See(asks(8, "rrrrrrrr3", "lnbc2"))
				b.See(says(8.2, "ssssssss1", "rrrrrrrr1", NotPaid, "QUOTA_EXCEEDED"))
				b.See(asks(8.4, "rrrrrrrr2", "lnbc1"))
			},
			expectedOutput: []string{"danger " + buys + ": the app asks to pay another invoice of the same price, and does not know that the first is paid or can still be paid [invoice hhhhhhhh asked for at 12:00:01: it can still be paid; invoice hhhhhhhh asked for at 12:00:08]"},
		},
		{
			name: "refused, another invoice, the first tried again without an answer, then a third invoice - should warn only at the third", now: 13,
			before: func(b *Board) {
				third := Invoice{Bolt11: "lnbc3", Hash: "kkkkkkkk3", Msat: 21000}
				b.Node(shopKnows(1, unpaid, second, third))
				b.See(held)
				b.See(says(1.5, "ssssssss1", "rrrrrrrr1", NotPaid, "QUOTA_EXCEEDED"))
				b.See(asks(3, "rrrrrrrr3", "lnbc2"))
				b.See(says(3.5, "ssssssss3", "rrrrrrrr3", NotPaid, "QUOTA_EXCEEDED"))
				b.See(asks(4, "rrrrrrrr2", "lnbc1"))
			},
			facts:          func(b *Board) { b.See(asks(12, "rrrrrrrr4", "lnbc3")) },
			expectedOutput: []string{"danger the app, invoice kkkkkkkk, 21 sat: the app asks to pay another invoice of the same price, and does not know that the first is paid or can still be paid [invoice hhhhhhhh asked for at 12:00:01: it can still be paid; invoice kkkkkkkk asked for at 12:00:12]"},
		},
		{
			name: "looked up before it was asked for, and another purchase side by side - should not take that no for a reason", now: 4,
			before: func(b *Board) {
				b.Node(shopKnows(0.5, unpaid, second))
				b.See(looksUp(0.6, "rrrrrrrr0", unpaid.Hash))
				b.See(says(0.7, "ssssssss0", "rrrrrrrr0", NotPaid, "NOT_FOUND"))
				b.See(held)
				b.See(asks(1.8, "rrrrrrrr3", "lnbc2"))
			},
			facts: func(b *Board) {
				b.See(says(2.4, "ssssssss8", "rrrrrrrr1", Paid, "paid"))
				b.See(says(2.8, "ssssssss9", "rrrrrrrr3", Paid, "paid"))
				b.Node(shopKnows(2.8, paid, secondPaid))
			},
		},
		{
			name: "refused, asked for again, and another purchase side by side - should not take the old no for a reason", now: 4,
			before: func(b *Board) {
				b.Node(shopKnows(1, unpaid, second))
				b.See(held)
				b.See(says(1.2, "ssssssss1", "rrrrrrrr1", NotPaid, "PAYMENT_FAILED"))
				b.See(asks(1.5, "rrrrrrrr2", "lnbc1"))
				b.See(asks(1.8, "rrrrrrrr3", "lnbc2"))
			},
			facts: func(b *Board) {
				b.See(says(2.4, "ssssssss8", "rrrrrrrr2", Paid, "paid"))
				b.See(says(2.8, "ssssssss9", "rrrrrrrr3", Paid, "paid"))
				b.Node(shopKnows(2.8, paid, secondPaid))
			},
		},
		{
			name: "refused, asked for again after a minute, and another purchase side by side - should not count from the first request", now: 63.5,
			before: func(b *Board) {
				b.Node(shopKnows(1, unpaid, second))
				b.See(held)
				b.See(says(1.2, "ssssssss1", "rrrrrrrr1", NotPaid, "PAYMENT_FAILED"))
				b.See(asks(61, "rrrrrrrr2", "lnbc1"))
				b.See(asks(61.2, "rrrrrrrr3", "lnbc2"))
			},
			facts: func(b *Board) {
				b.See(says(61.6, "ssssssss8", "rrrrrrrr2", Paid, "paid"))
				b.See(says(61.8, "ssssssss9", "rrrrrrrr3", Paid, "paid"))
				b.Node(shopKnows(61.8, paid, secondPaid))
			},
		},
		{
			name: "told that it is pending, and another purchase side by side - should not take that for a reason", now: 4,
			before: func(b *Board) {
				b.Node(shopKnows(1, unpaid, second))
				b.See(held)
				b.See(looksUp(1.4, "rrrrrrrr2", unpaid.Hash))
				b.See(says(1.5, "ssssssss2", "rrrrrrrr2", Unclear, "pending"))
				b.See(asks(1.8, "rrrrrrrr3", "lnbc2"))
			},
			facts: func(b *Board) {
				b.See(says(2.4, "ssssssss8", "rrrrrrrr1", Paid, "paid"))
				b.See(says(2.8, "ssssssss9", "rrrrrrrr3", Paid, "paid"))
				b.Node(shopKnows(2.8, paid, secondPaid))
			},
		},
		{
			name: "told only that it is pending for more than 5 s, then another invoice - should warn", now: 9,
			before: func(b *Board) {
				b.Node(shopKnows(1, unpaid, second))
				b.See(held)
				b.See(says(1.5, "ssssssss1", "rrrrrrrr1", Unclear, "pending"))
			},
			facts:          func(b *Board) { b.See(asks(8, "rrrrrrrr3", "lnbc2")) },
			expectedOutput: []string{"danger " + buys + ": the app asks to pay another invoice of the same price, and does not know that the first is paid or can still be paid [invoice hhhhhhhh asked for at 12:00:01: it can still be paid; invoice hhhhhhhh asked for at 12:00:08]"},
		},
		{
			name: "payment failed a moment before the request by the clock of a21, then another invoice - should stay dark", now: 17,
			before: func(b *Board) {
				b.Node(shopKnows(1, unpaid, second))
				b.See(held)
				failed := went(0.9, 0)
				failed.State = Failed
				b.Node(payerKnows(14, failed))
			},
			facts: func(b *Board) { b.See(asks(15, "rrrrrrrr3", "lnbc2")) },
		},
		{
			name: "payment failed long before the watch and is asked for again without an answer, then another invoice - should warn", now: 17,
			before: func(b *Board) {
				b.Node(shopKnows(1, unpaid, second))
				b.See(held)
				failed := went(-60, 0)
				failed.State = Failed
				b.Node(payerKnows(14, failed))
			},
			facts:          func(b *Board) { b.See(asks(15, "rrrrrrrr3", "lnbc2")) },
			expectedOutput: []string{"danger " + buys + ": the app asks to pay another invoice of the same price, and does not know that the first is paid or can still be paid [invoice hhhhhhhh asked for at 12:00:01: it can still be paid; invoice hhhhhhhh asked for at 12:00:15]"},
		},
		{
			name: "refused and asked for again at once without an answer, then another invoice - should not take the old failure for the new try", now: 17,
			before: func(b *Board) {
				b.Node(shopKnows(1, unpaid, second))
				b.See(held)
				failed := went(1.1, 0)
				failed.State = Failed
				b.See(says(1.3, "ssssssss1", "rrrrrrrr1", NotPaid, "PAYMENT_FAILED"))
				b.See(asks(1.5, "rrrrrrrr2", "lnbc1"))
				b.Node(payerKnows(14, failed))
			},
			facts:          func(b *Board) { b.See(asks(15, "rrrrrrrr3", "lnbc2")) },
			expectedOutput: []string{"danger " + buys + ": the app asks to pay another invoice of the same price, and does not know that the first is paid or can still be paid [invoice hhhhhhhh asked for at 12:00:01: it can still be paid; invoice hhhhhhhh asked for at 12:00:15]"},
		},
		{
			name: "refusal lost, another invoice, and the first tried again, refused and held back in one look - should warn, because the copy can still pay", now: 8.25,
			before: func(b *Board) {
				b.Node(shopKnows(1, unpaid, second))
				b.See(held)
				refusal := says(1.5, "ssssssss1", "rrrrrrrr1", NotPaid, "QUOTA_EXCEEDED")
				b.Pass(passes(1, front, true, held, Passed))
				b.See(refusal)
				b.Pass(passes(1.5, front, false, refusal, Dropped))
			},
			facts: func(b *Board) {
				again := asks(8.05, "rrrrrrrr2", "lnbc1")
				b.See(asks(8, "rrrrrrrr3", "lnbc2"))
				b.See(again)
				b.Pass(passes(8.05, front, false, again, HeldBack))
				b.See(says(8.1, "ssssssss2", "rrrrrrrr2", NotPaid, "QUOTA_EXCEEDED"))
			},
			expectedOutput: []string{
				"watch the app: request rrrrrrrr is held back [by the log of bad]",
				"danger " + buys + ": the app asks to pay another invoice of the same price, and does not know that the first is paid or can still be paid [invoice hhhhhhhh asked for at 12:00:01: it can still be paid; invoice hhhhhhhh asked for at 12:00:08]",
			},
		},
		{
			name: "refused, asked for again and told that it is pending, then another invoice - should warn, because the no was about the first try", now: 17,
			before: func(b *Board) {
				b.Node(shopKnows(1, unpaid, second))
				b.See(held)
				b.See(says(1.5, "ssssssss1", "rrrrrrrr1", NotPaid, "PAYMENT_FAILED"))
				b.See(asks(3, "rrrrrrrr2", "lnbc1"))
				b.See(says(3.5, "ssssssss2", "rrrrrrrr2", Unclear, "pending"))
			},
			facts:          func(b *Board) { b.See(asks(15, "rrrrrrrr3", "lnbc2")) },
			expectedOutput: []string{"danger " + buys + ": the app asks to pay another invoice of the same price, and does not know that the first is paid or can still be paid [invoice hhhhhhhh asked for at 12:00:01: it can still be paid; invoice hhhhhhhh asked for at 12:00:15]"},
		},
		{
			name: "refused only after 6 s, asked for again, and another purchase side by side - should not count the wait that is over", now: 8.5,
			before: func(b *Board) {
				b.Node(shopKnows(1, unpaid, second))
				b.See(held)
				b.Look(at(6.5))
				b.See(says(7, "ssssssss1", "rrrrrrrr1", NotPaid, "PAYMENT_FAILED"))
			},
			facts: func(b *Board) {
				b.See(asks(8, "rrrrrrrr2", "lnbc1"))
				b.See(asks(8.3, "rrrrrrrr3", "lnbc2"))
			},
		},
		{
			name: "payment that a21 has just heard of - should wait for the request", now: 7,
			facts: func(b *Board) { b.Node(payerKnows(3, went(3, 3.5))) },
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b := newBoard(tc.purchases)
			b.Connect(other, Client{Name: "another app", Wallet: wallet})
			if tc.before != nil {
				tc.before(b)
				b.Look(at(tc.now - 2))
			}
			tc.facts(b)
			assert.Equal(t, tc.expectedOutput, printed(b.Look(at(tc.now))))
		})
	}
}

func TestBoard_ManyHeldBack(t *testing.T) {
	b := newBoard(0)
	var invoices []Invoice
	for i := range 1200 {
		begin, id, hash := float64(i*10), fmt.Sprint("r", i), fmt.Sprint("h", i)
		request := asks(begin, id, "lnbc"+id)
		b.See(request)
		b.Pass(passes(begin, front, false, request, HeldBack))
		b.Pass(passes(begin+0.1, front, false, request, Delayed))
		b.See(looksUp(begin+1, "l"+id, hash))
		b.See(says(begin+1.1, "ls"+id, "l"+id, NotPaid, "NOT_FOUND"))
		b.See(says(begin+2, "s"+id, id, Paid, "paid"))
		invoices = append(invoices, Invoice{Bolt11: "lnbc" + id, Hash: hash, Msat: 21000, Paid: true})
	}
	b.Node(shopKnows(12000, invoices...))
	b.Look(at(12001))
	begun := time.Now()
	assert.Empty(t, b.Look(at(12002)))
	assert.Less(t, time.Since(begun), time.Second)
}

func TestBoard_ManyPayments(t *testing.T) {
	b := newBoard(0)
	var invoices []Invoice
	for i := range 3000 {
		id, bolt11 := fmt.Sprint("r", i), fmt.Sprintf("lnbc%0300d", i)
		b.See(asks(float64(i), id, bolt11))
		b.See(says(float64(i)+0.5, "s"+id, id, Paid, "paid"))
		invoices = append(invoices, Invoice{Bolt11: bolt11, Hash: fmt.Sprint("h", i), Msat: 21000, Paid: true})
	}
	b.Node(shopKnows(3000, invoices...))
	begun := time.Now()
	assert.Empty(t, b.Look(at(3001)))
	assert.Less(t, time.Since(begun), 2*time.Second)
}

func TestBoard_ManyInDanger(t *testing.T) {
	b := newBoard(0)
	var invoices []Invoice
	for i := range 3000 {
		begin, id := float64(i*10), fmt.Sprint("r", i)
		b.See(asks(begin, id, "lnbc"+id))
		b.See(says(begin+7, "s"+id, id, Paid, "paid"))
		invoices = append(invoices, Invoice{Bolt11: "lnbc" + id, Hash: fmt.Sprint("h", i), Msat: 21000, Paid: true, PaidAt: at(begin + 6)})
	}
	b.Node(shopKnows(30000, invoices...))
	b.Look(at(30001))
	begun := time.Now()
	assert.Empty(t, b.Look(at(30002)))
	assert.Less(t, time.Since(begun), time.Second)
}

func TestBoard_ManyRefused(t *testing.T) {
	b := newBoard(0)
	var invoices []Invoice
	for i := range 3000 {
		begin, id := float64(i*10), fmt.Sprint("r", i)
		b.See(asks(begin, id, "lnbc"+id))
		b.See(says(begin+1, "s"+id, id, NotPaid, "QUOTA_EXCEEDED"))
		invoices = append(invoices, Invoice{Bolt11: "lnbc" + id, Hash: fmt.Sprint("h", i), Msat: 21000})
	}
	b.Node(shopKnows(30000, invoices...))
	begun := time.Now()
	assert.Empty(t, b.Look(at(30001)))
	assert.Less(t, time.Since(begun), time.Second)
}

func TestBoard_HealthyShop(t *testing.T) {
	for _, tc := range []struct {
		name            string
		refused, polled bool
		slow            float64
	}{
		{name: "many customers at one price - should stay dark"},
		{name: "some refused once and tried again - should stay dark", refused: true},
		{name: "slow payments that are looked up - should stay dark", polled: true},
		{name: "answers that take up to 4.9 s - should stay dark", slow: 3.1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for seed := range 12 {
				b := newBoard(0)
				b.Connect(app, Client{Name: "the app", Wallet: wallet, Relays: []string{behind}})
				assert.Empty(t, printed(runShop(b, rand.New(rand.NewSource(int64(seed))), tc.refused, tc.polled, tc.slow)), "seed %d", seed)
			}
		})
	}
}

func runShop(b *Board, r *rand.Rand, refused, polled bool, slow float64) []Light {
	type fact struct {
		at   float64
		tell func()
	}
	var facts []fact
	add := func(at float64, tell func()) { facts = append(facts, fact{at, tell}) }
	var invoices []Invoice
	begin := 1.0
	for i := range 20 {
		begin += r.ExpFloat64() * 4
		bolt11, hash := fmt.Sprint("lnbc9", i), fmt.Sprint("hash", i)
		tries, asked := 1, begin
		if refused && r.Intn(5) == 0 {
			tries = 2
		}
		for try := range tries {
			id, now, takes := fmt.Sprint("r", i, "-", try), asked, 0.3+r.Float64()*(1.5+slow)
			add(now, func() { b.See(asks(now, id, bolt11)) })
			if polled && takes > 1 {
				add(now+1, func() { b.See(looksUp(now+1, "l"+id, hash)) })
				add(now+1.05, func() { b.See(says(now+1.05, "a"+id, "l"+id, Unclear, "pending")) })
			}
			claim := NotPaid
			if try == tries-1 {
				claim = Paid
				invoices = append(invoices, Invoice{Bolt11: bolt11, Hash: hash, Msat: 21000, Paid: true, PaidAt: at(now + takes - 0.1)})
			}
			add(now+takes, func() { b.See(says(now+takes, "s"+id, id, claim, "x")) })
			asked = now + takes + 1
		}
	}
	slices.SortStableFunc(facts, func(x, y fact) int { return at(x.at).Compare(at(y.at)) })
	var lights []Light
	for now := 0.5; now < begin+10; now += 0.25 {
		for len(facts) > 0 && facts[0].at <= now {
			facts[0].tell()
			facts = facts[1:]
		}
		known := slices.Clone(invoices)
		for i := range known {
			known[i].Paid = !known[i].PaidAt.After(at(now))
			if !known[i].Paid {
				known[i].PaidAt = time.Time{}
			}
		}
		b.Node(shopKnows(now, known...))
		lights = append(lights, b.Look(at(now))...)
	}
	return lights
}

func TestBoard_Seen(t *testing.T) {
	b := newBoard(0)
	b.See(asks(1, "rrrrrrrr1", "lnbc1"))
	b.See(says(2, "aaaaaaaa1", "rrrrrrrr1", Paid, ""))
	b.Pass(passes(3, front, true, asks(3, "rrrrrrrr2", "lnbc1"), Dropped))
	assert.Equal(t, map[string]bool{"rrrrrrrr1": true, "rrrrrrrr2": true}, b.Seen())
	b.Node(shopKnows(4, paid, Invoice{Bolt11: "lnbc9", Hash: "h9"}))
	assert.Equal(t, map[string]bool{paid.Hash: true}, b.Paid())
}

func TestBoard_Waiting(t *testing.T) {
	request, other := asks(1, "rrrrrrrr1", "lnbc1"), says(2, "aaaaaaaa1", "rrrrrrrr1", NotPaid, "NO")
	stranger := other
	stranger.Author = "somebody"
	for _, tc := range []struct {
		name           string
		tell           func(b *Board)
		expectedOutput map[string]bool
	}{
		{name: "at an honest relay - should wait", tell: func(b *Board) { b.See(request) }, expectedOutput: map[string]bool{unpaid.Hash: true}},
		{name: "refused by the wallet - should not wait", tell: func(b *Board) { b.See(request); b.See(other) }, expectedOutput: map[string]bool{}},
		{name: "refused by somebody else - should wait", tell: func(b *Board) { b.See(request); b.See(stranger) }, expectedOutput: map[string]bool{unpaid.Hash: true}},
		{name: "answered without a yes or a no - should wait", tell: func(b *Board) { b.See(request); b.See(says(2, "aaaaaaaa1", "rrrrrrrr1", Unclear, "")) }, expectedOutput: map[string]bool{unpaid.Hash: true}},
		{name: "lost by the first relay - should not wait", tell: func(b *Board) { b.Pass(passes(1, front, true, request, Dropped)) }, expectedOutput: map[string]bool{}},
		{name: "handed on by the first relay - should wait, also before the next one shows it", tell: func(b *Board) { b.Pass(passes(1, front, true, request, Passed)) }, expectedOutput: map[string]bool{"": true}},
		{name: "held back - should wait", tell: func(b *Board) { b.Pass(passes(1, front, true, request, HeldBack)) }, expectedOutput: map[string]bool{"": true}},
		{name: "lost on its way to the wallet - should wait at the relay behind", tell: func(b *Board) { b.See(request); b.Pass(passes(1, front, false, request, Dropped)) }, expectedOutput: map[string]bool{unpaid.Hash: true}},
		{name: "on its way from a relay that a21 did not see it at - should wait there", tell: func(b *Board) { b.Pass(passes(1, front, false, request, Dropped)) }, expectedOutput: map[string]bool{"": true}},
		{name: "handed on by the first relay and lost by a second - should not wait", tell: func(b *Board) {
			b.Relay(front, "second")
			b.Pass(passes(1, front, true, request, Passed))
			b.Pass(passes(1, "second", true, request, Dropped))
		}, expectedOutput: map[string]bool{}},
		{name: "handed on by the first relay and by a second - should wait", tell: func(b *Board) {
			b.Relay(front, "second")
			b.Pass(passes(1, front, true, request, Passed))
			b.Pass(passes(1, "second", true, request, Passed))
		}, expectedOutput: map[string]bool{"": true}},
		{name: "first request refused and a second one at a relay - should wait", tell: func(b *Board) {
			b.See(request)
			b.See(other)
			b.See(asks(3, "rrrrrrrr2", "lnbc1"))
		}, expectedOutput: map[string]bool{unpaid.Hash: true}},
		{name: "lookup - should not wait, because it pays nothing", tell: func(b *Board) {
			lookup := request
			lookup.Request = &Request{Method: "lookup_invoice", Hash: unpaid.Hash}
			b.See(lookup)
		}, expectedOutput: map[string]bool{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b := newBoard(0)
			b.Node(shopKnows(0, unpaid))
			tc.tell(b)
			assert.Equal(t, tc.expectedOutput, b.Waiting())
		})
	}
}

func TestBoard_Restarted(t *testing.T) {
	b := newBoard(0)
	b.Parts(at(1), []Part{{Name: "a", Running: true, Pod: "1"}, {Name: "b", Running: true, Pod: "1"}, {Name: "c", Running: true, Pod: "1"}})
	assert.Empty(t, b.Restarted())
	b.Parts(at(2), []Part{{Name: "a", Running: true, Pod: "1", Restarts: 1}, {Name: "b", Running: true, Pod: "2"}, {Name: "c", Running: false, Pod: "1"}})
	b.Parts(at(3), []Part{{Name: "a", Running: true, Pod: "1", Restarts: 2}, {Name: "b", Running: true, Pod: "2"}, {Name: "c", Running: true, Pod: "1"}})
	assert.Equal(t, []string{"a", "b"}, b.Restarted())
}

func TestBoard_Acted(t *testing.T) {
	b := newBoard(0)
	did := func(step int, did, undone string) Passage {
		p := passes(6, front, true, asks(5, "rrrrrrrr5", "lnbc1"), did)
		p.Step, p.Undone = step, undone
		return p
	}
	for _, p := range []Passage{did(2, Dropped, ""), did(2, Dropped, ""), did(3, Passed, ""), did(4, Delayed, "the connection ended first"), did(0, Passed, "")} {
		b.Pass(p)
	}
	acted, missed := b.Acted()
	assert.Equal(t, []map[string][]int{{front: {2}}, nil}, []map[string][]int{acted, missed})
}

func TestBoard_Open(t *testing.T) {
	request := asks(1, "rrrrrrrr1", "lnbc1")
	reply := says(2, "aaaaaaaa1", "rrrrrrrr1", Paid, "")
	no := says(2, "aaaaaaaa1", "rrrrrrrr1", NotPaid, "NOT_FOUND")
	hangUp := func(b *Board) {
		b.Pass(passes(1, front, true, request, Passed))
		b.See(request)
		b.See(reply)
		b.Pass(passes(2, front, false, reply, HungUp))
	}
	delayed := func(b *Board) {
		b.Pass(passes(1, front, true, request, HeldBack))
		b.Pass(passes(21, front, true, request, Delayed))
		handed := request
		handed.At = at(21)
		b.See(handed)
	}
	for _, tc := range []struct {
		name           string
		facts          func(b *Board)
		now            float64
		nodeAt         float64
		expectedOutput int
	}{
		{name: "young and without an answer - should be open", facts: func(b *Board) { b.See(request) }, now: 5.9, expectedOutput: 1},
		{name: "old, without an answer or a payment - should be closed", facts: func(b *Board) { b.See(request) }, now: 6},
		{name: "answered a moment ago - should be open", facts: func(b *Board) { b.See(request); b.See(reply) }, now: 2.9, expectedOutput: 1},
		{name: "answered a while ago and the node not asked since - should be open", facts: func(b *Board) { b.See(request); b.See(reply) }, now: 5, nodeAt: 2.9, expectedOutput: 1},
		{name: "answered a while ago and the node asked since - should be closed", facts: func(b *Board) { b.See(request); b.See(reply) }, now: 5, nodeAt: 3},
		{name: "handed on a while ago and the node not asked since - should be open", facts: delayed, now: 27, nodeAt: 25.9, expectedOutput: 1},
		{name: "denied while the payment is under way - should be open, although a light came on", facts: func(b *Board) {
			b.See(request)
			b.See(no)
			b.Node(payerKnows(19, Payment{Bolt11: "lnbc1", Hash: paid.Hash, State: UnderWay, Started: at(1.5)}))
		}, now: 20, expectedOutput: 1},
		{name: "old and still held back - should be open", facts: func(b *Board) { b.Pass(passes(1, front, true, request, HeldBack)) }, now: 60, expectedOutput: 1},
		{name: "young and held back - should count once", facts: func(b *Board) { b.Pass(passes(1, front, true, request, HeldBack)) }, now: 3, expectedOutput: 1},
		{name: "handed on late, a moment ago - should be open, because the wallet has just got it", facts: delayed, now: 22, expectedOutput: 1},
		{name: "handed on late, a moment ago, by the log alone - should be open", facts: func(b *Board) {
			b.Pass(passes(1, front, true, request, HeldBack))
			b.Pass(passes(21, front, true, request, Delayed))
		}, now: 22, expectedOutput: 1},
		{name: "handed on late, a while ago - should be closed", facts: delayed, now: 26},
		{name: "old request answered a moment ago - should be open", facts: func(b *Board) {
			b.See(request)
			late := no
			late.At = at(20)
			b.See(late)
		}, now: 20.9, expectedOutput: 1},
		{name: "payment under way for long - should be open", facts: func(b *Board) {
			b.See(request)
			b.Node(payerKnows(59, Payment{Bolt11: "lnbc1", Hash: paid.Hash, State: UnderWay, Started: at(1.5)}))
		}, now: 60, expectedOutput: 1},
		{name: "paid and the answer cut off - should be open until the light comes on", facts: func(b *Board) { hangUp(b); b.Node(shopKnows(3, paid)) }, now: 7.9, expectedOutput: 1},
		{name: "paid and the light came on - should be closed", facts: func(b *Board) { hangUp(b); b.Node(shopKnows(3, paid)) }, now: 8},
		{name: "paid and told - should be closed", facts: func(b *Board) { b.See(request); b.See(reply); b.Node(shopKnows(3, paid)) }, now: 5},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b := newBoard(0)
			b.Node(shopKnows(0, unpaid))
			tc.facts(b)
			b.Node(shopKnows(cmp.Or(tc.nodeAt, tc.now)))
			b.Look(at(tc.now))
			assert.Equal(t, tc.expectedOutput, b.Open())
		})
	}
}
