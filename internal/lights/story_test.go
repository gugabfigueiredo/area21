package lights

import (
	"fmt"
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
