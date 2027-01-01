package lights

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
)

const (
	app    = "aaaaaaaa1"
	wallet = "wwwwwwww1"
	shop   = "cln-alice"
	payer  = "lnd"
	front  = "bad"
	behind = "strfry"
)

var noon = time.Date(2026, 12, 30, 12, 0, 0, 0, time.Local)

func at(seconds float64) time.Time {
	return noon.Add(time.Duration(seconds * float64(time.Second)))
}

func asks(seconds float64, id, bolt11 string) Message {
	return Message{At: at(seconds), Relay: behind, ID: id, Kind: KindRequest, Author: app, To: wallet, Request: &Request{Method: payInvoice, Bolt11: bolt11}}
}

func looksUp(seconds float64, id, hash string) Message {
	return Message{At: at(seconds), Relay: behind, ID: id, Kind: KindRequest, Author: app, To: wallet, Request: &Request{Method: lookupInvoice, Hash: hash}}
}

func says(seconds float64, id, request string, claim Claim, text string) Message {
	return Message{At: at(seconds), Relay: behind, ID: id, Kind: KindAnswer, Author: wallet, To: app, Answers: request, Reply: &Reply{Claim: claim, Text: text}}
}

func passes(seconds float64, relay string, fromClient bool, m Message, did string) Passage {
	return Passage{At: at(seconds), Relay: relay, FromClient: fromClient, Type: "EVENT", ID: m.ID, Kind: m.Kind, Author: m.Author, To: m.To, Answers: m.Answers, Did: did}
}

func shopKnows(seconds float64, invoices ...Invoice) Report {
	return Report{Node: shop, Asked: at(seconds), Invoices: invoices}
}

func payerKnows(seconds float64, payments ...Payment) Report {
	return Report{Node: payer, Asked: at(seconds), Payments: payments}
}

func newBoard(purchases int, relays ...string) *Board {
	b := NewBoard(noon, purchases)
	b.Relay(front, behind)
	b.Connect(app, Client{Name: "the app", Wallet: wallet, Relays: relays})
	return b
}

var (
	unpaid = Invoice{Bolt11: "lnbc1", Hash: "hhhhhhhh1", Msat: 21000}
	paid   = Invoice{Bolt11: "lnbc1", Hash: "hhhhhhhh1", Msat: 21000, Paid: true}
	second = Invoice{Bolt11: "lnbc2", Hash: "hhhhhhhh2", Msat: 21000}
)

func TestBoard_Payments(t *testing.T) {
	const buys = "the app, invoice hhhhhhhh, 21 sat"
	const payAgain = "an app that takes silence for \"not paid\" pays again with a new invoice"
	const noAnswer = "an app that takes silence for \"no\" asks for the payment again, or tells its user that it failed"
	const denied = "an app that takes this for \"not paid\" pays again with a new invoice"
	request, answer := asks(1, "rrrrrrrr1", "lightning:LNBC1"), says(2, "ssssssss1", "rrrrrrrr1", Paid, "paid")
	through := func(b *Board, did string) {
		b.Pass(passes(1, front, true, request, Passed))
		b.See(request)
		b.Pass(passes(1, front, false, request, Passed))
		b.Pass(passes(2, front, true, answer, Passed))
		b.See(answer)
		b.Pass(passes(2, front, false, answer, did))
	}
	for _, tc := range []struct {
		name           string
		purchases      int
		relays         []string
		facts          func(b *Board)
		now            float64
		expectedOutput []Light
	}{
		{
			name: "request, payment and answer - should stay dark", purchases: 1, now: 60,
			facts: func(b *Board) { b.See(request); b.See(answer); b.Node(shopKnows(3, paid)) },
		},
		{
			name: "answer passed on by the relay in front - should stay dark", now: 60,
			facts: func(b *Board) { through(b, Passed); b.Node(shopKnows(3, paid)) },
		},
		{
			name: "facts in the opposite order - should judge the same", now: 60,
			facts: func(b *Board) {
				b.Node(shopKnows(3, paid))
				b.Pass(passes(2, front, false, answer, Passed))
				b.See(answer)
				b.Pass(passes(1, front, true, request, Passed))
				b.See(request)
			},
		},
		{
			name: "invoice nobody paid and a refusal - should stay dark, because the wallet is right", now: 60,
			facts: func(b *Board) {
				b.See(request)
				b.See(says(2, "ssssssss1", "rrrrrrrr1", NotPaid, "QUOTA_EXCEEDED"))
				b.Node(shopKnows(3, unpaid))
				b.Node(payerKnows(3, Payment{Hash: unpaid.Hash, State: Failed, Started: at(1.5)}))
			},
		},
		{
			name: "paid only after a refusal and a new request - should stay dark, because the refusal was right", now: 60,
			facts: func(b *Board) {
				b.See(request)
				b.See(says(2, "ssssssss1", "rrrrrrrr1", NotPaid, "PAYMENT_FAILED"))
				b.See(asks(10, "rrrrrrrr2", "lnbc1"))
				b.See(says(11, "ssssssss2", "rrrrrrrr2", Paid, "paid"))
				b.Node(shopKnows(12, paid))
				b.Node(payerKnows(12, Payment{Hash: paid.Hash, State: Succeeded, Started: at(10.5)}))
			},
		},
		{
			name: "invoice paid a moment ago - should wait for the answer", now: 3,
			facts: func(b *Board) { b.See(request); b.Node(shopKnows(2, paid)) },
		},
		{
			name: "request young - should wait for the answer", now: 5.9,
			facts: func(b *Board) { b.See(request) },
		},
		{
			name: "lookup before any payment was asked for - should stay dark, because nothing was found rightly", now: 60,
			facts: func(b *Board) {
				b.See(looksUp(0.1, "rrrrrrrr0", paid.Hash))
				b.See(says(0.2, "ssssssss0", "rrrrrrrr0", NotPaid, "NOT_FOUND"))
				b.See(request)
				b.See(answer)
				b.Node(shopKnows(3, paid))
			},
		},
		{
			name: "no answer for 5 s - should watch", now: 6,
			facts: func(b *Board) { b.See(request); b.Node(shopKnows(5, unpaid)) },
			expectedOutput: []Light{{
				Level: Watch, At: at(6), What: "pay_invoice rrrrrrrr has no answer after 5s", Who: "the app",
				Evidence: []string{"asked at 12:00:01", "no relay has an answer from the wallet"}, Next: noAnswer,
			}},
		},
		{
			name: "no answer while the payment is under way and a source was gone - should say both", now: 6,
			facts: func(b *Board) {
				b.Blind("the messages on strfry", "strfry", "gone", at(2))
				b.Blind("the messages on strfry", "strfry", "still gone", at(2.5))
				b.Blind("the messages on strfry", "strfry", "", at(3))
				b.See(request)
				b.Node(payerKnows(5, Payment{Bolt11: "lnbc1", Hash: paid.Hash, State: UnderWay, Started: at(1.5)}))
			},
			expectedOutput: []Light{
				{Level: Blind, At: at(2), What: "a21 cannot see the messages on strfry", Evidence: []string{"gone"}, Next: "what goes wrong there stays dark until a21 can see it again"},
				{
					Level: Watch, At: at(6), What: "pay_invoice rrrrrrrr has no answer after 5s", Who: "the app",
					Evidence: []string{"asked at 12:00:01", "no relay has an answer from the wallet", "the payment is still under way", "a21 could not always see the messages on strfry in this time, so part of it may be missing here"}, Next: noAnswer,
				},
			},
		},
		{
			name: "answer from somebody else than the wallet - should not count it", now: 6,
			facts: func(b *Board) {
				b.See(request)
				forged := answer
				forged.Author = "somebody"
				b.See(forged)
			},
			expectedOutput: []Light{{
				Level: Watch, At: at(6), What: "pay_invoice rrrrrrrr has no answer after 5s", Who: "the app",
				Evidence: []string{"asked at 12:00:01", "no relay has an answer from the wallet"}, Next: noAnswer,
			}},
		},
		{
			name: "answer lost and the shop paid - should see the danger within a second", now: 3,
			facts: func(b *Board) { through(b, Dropped); b.Node(shopKnows(3, paid)) },
			expectedOutput: []Light{
				{Level: Watch, At: at(2), What: "answer ssssssss was lost", Who: "the app", Evidence: []string{"by the log of bad"}, Next: "an app that takes silence for \"not paid\" pays again"},
				{
					Level: Danger, At: at(3), What: "the invoice is paid, and the app was not told", Who: buys,
					Evidence: []string{"cln-alice was paid 21 sat for invoice hhhhhhhh", "pay_invoice rrrrrrrr: bad: the answer was dropped at 12:00:02", "pay_invoice rrrrrrrr: strfry has the answer since 12:00:02"}, Next: payAgain,
				},
			},
		},
		{
			name: "right refusal, then a new request whose answer is lost - should still see that the app was not told", now: 20,
			facts: func(b *Board) {
				b.See(looksUp(0.1, "rrrrrrrr0", paid.Hash))
				b.See(says(0.2, "ssssssss0", "rrrrrrrr0", NotPaid, "NOT_FOUND"))
				b.See(request)
				b.See(says(2, "ssssssss1", "rrrrrrrr1", NotPaid, "PAYMENT_FAILED"))
				b.See(asks(10, "qqqqqqqq2", "lnbc1"))
				b.Node(shopKnows(12, paid))
				b.Node(payerKnows(12, Payment{Hash: paid.Hash, State: Succeeded, Started: at(10.5)}))
			},
			expectedOutput: []Light{
				{
					Level: Watch, At: at(20), What: "pay_invoice qqqqqqqq has no answer after 5s", Who: "the app",
					Evidence: []string{"asked at 12:00:10", "no relay has an answer from the wallet"}, Next: noAnswer,
				},
				{
					Level: Danger, At: at(20), What: "the invoice is paid, and the app was not told", Who: buys,
					Evidence: []string{"cln-alice was paid 21 sat for invoice hhhhhhhh", "pay_invoice rrrrrrrr: strfry has the answer since 12:00:02", "pay_invoice qqqqqqqq: no relay has an answer from the wallet", "lookup_invoice rrrrrrrr: strfry has the answer since 12:00:00"}, Next: payAgain,
				},
			},
		},
		{
			name: "answer held back for a moment - should not call it lost", now: 4,
			facts:          func(b *Board) { through(b, HeldBack); b.Node(shopKnows(3, paid)) },
			expectedOutput: []Light{{Level: Watch, At: at(2), What: "answer ssssssss is held back", Who: "the app", Evidence: []string{"by the log of bad"}, Next: "an app that takes silence for \"not paid\" pays again"}},
		},
		{
			name: "log comes later than the event - should count from when the app asked", now: 6,
			facts: func(b *Board) { b.See(asks(3, "rrrrrrrr1", "lnbc1")); b.Pass(passes(1, front, true, request, Passed)) },
			expectedOutput: []Light{{
				Level: Watch, At: at(6), What: "pay_invoice rrrrrrrr has no answer after 5s", Who: "the app",
				Evidence: []string{"asked at 12:00:01", "no relay has an answer from the wallet"}, Next: noAnswer,
			}},
		},
		{
			name: "answer lost, but the connection names the relay behind too - should say that the app may know", now: 3, relays: []string{front, behind},
			facts: func(b *Board) { through(b, Dropped); b.Node(shopKnows(3, paid)) },
			expectedOutput: []Light{
				{Level: Watch, At: at(2), What: "answer ssssssss was lost", Who: "the app", Evidence: []string{"by the log of bad"}, Next: "an app that takes silence for \"not paid\" pays again"},
				{
					Level: Danger, At: at(3), What: "the invoice is paid, and the app was not told, unless it also listens to the relay behind", Who: buys,
					Evidence: []string{"cln-alice was paid 21 sat for invoice hhhhhhhh", "pay_invoice rrrrrrrr: bad: the answer was dropped at 12:00:02", "pay_invoice rrrrrrrr: strfry has the answer since 12:00:02; an app that listens there directly was told"}, Next: payAgain,
				},
			},
		},
		{
			name: "answer lost on one relay and delivered on another - should only watch", now: 60,
			facts: func(b *Board) {
				through(b, Dropped)
				other, told := request, answer
				other.Relay, told.Relay = "honest", "honest"
				b.See(other)
				b.See(told)
				b.Node(shopKnows(3, paid))
			},
			expectedOutput: []Light{{Level: Watch, At: at(2), What: "answer ssssssss was lost", Who: "the app", Evidence: []string{"by the log of bad"}, Next: "an app that takes silence for \"not paid\" pays again"}},
		},
		{
			name: "paid for 5 s without any answer - should see the danger, and not say twice that an answer is missing", now: 8,
			facts: func(b *Board) {
				b.See(asks(3, "rrrrrrrr1", "lnbc1"))
				b.Node(payerKnows(3, Payment{Bolt11: "lnbc1", Hash: paid.Hash, Msat: 21000, State: Succeeded, Started: at(3)}))
			},
			expectedOutput: []Light{
				{
					Level: Watch, At: at(8), What: "pay_invoice rrrrrrrr has no answer after 5s", Who: "the app",
					Evidence: []string{"asked at 12:00:03", "no relay has an answer from the wallet"}, Next: noAnswer,
				},
				{
					Level: Danger, At: at(8), What: "the invoice is paid, and the app was not told", Who: buys,
					Evidence: []string{"lnd paid 21 sat for invoice hhhhhhhh", "pay_invoice rrrrrrrr: no relay has an answer from the wallet"}, Next: payAgain,
				},
			},
		},
		{
			name: "refusal of a payment that went through before - should see the danger", now: 60,
			facts: func(b *Board) {
				b.See(request)
				b.See(says(2, "ssssssss1", "rrrrrrrr1", NotPaid, "INTERNAL"))
				b.Node(shopKnows(3, paid))
			},
			expectedOutput: []Light{{
				Level: Danger, At: at(60), What: `the wallet told the app "INTERNAL" about a payment that goes through`, Who: buys,
				Evidence: []string{"answer to pay_invoice rrrrrrrr at 12:00:02", "cln-alice was paid 21 sat for invoice hhhhhhhh"}, Next: denied,
			}},
		},
		{
			name: "asked again and refused because it is paid - should see the danger", now: 60,
			facts: func(b *Board) {
				b.See(request)
				b.See(says(2, "ssssssss1", "rrrrrrrr1", NotPaid, "INTERNAL"))
				b.See(asks(4, "rrrrrrrr2", "lnbc1"))
				b.See(says(5, "ssssssss2", "rrrrrrrr2", NotPaid, "INTERNAL"))
				b.Node(payerKnows(6, Payment{Bolt11: "lnbc1", Hash: paid.Hash, Msat: 21000, State: Succeeded, Started: at(1.5)}))
			},
			expectedOutput: []Light{{
				Level: Danger, At: at(60), What: `the wallet told the app "INTERNAL" about a payment that goes through`, Who: buys,
				Evidence: []string{"answer to pay_invoice rrrrrrrr at 12:00:02", "lnd paid 21 sat for invoice hhhhhhhh"}, Next: denied,
			}},
		},
		{
			name: "not found while the payment is under way - should see the danger before the money is gone", now: 5,
			facts: func(b *Board) {
				b.See(request)
				b.See(looksUp(2, "rrrrrrrr2", paid.Hash))
				b.See(says(2, "ssssssss2", "rrrrrrrr2", NotPaid, "NOT_FOUND"))
				b.Node(payerKnows(4, Payment{Bolt11: "lnbc1", Hash: paid.Hash, Msat: 21000, State: UnderWay, Started: at(1.5)}))
			},
			expectedOutput: []Light{{
				Level: Danger, At: at(5), What: `the wallet told the app "NOT_FOUND" about a payment that goes through`, Who: buys,
				Evidence: []string{"answer to lookup_invoice rrrrrrrr at 12:00:02", "lnd still tries to pay it"}, Next: denied,
			}},
		},
		{
			name: "refusal, and the node was asked before it - should not trust the old state", now: 5,
			facts: func(b *Board) {
				b.See(request)
				b.See(says(2, "ssssssss1", "rrrrrrrr1", NotPaid, "PAYMENT_FAILED"))
				b.Node(payerKnows(1.9, Payment{Bolt11: "lnbc1", Hash: paid.Hash, State: UnderWay, Started: at(1.5)}))
			},
		},
		{
			name: "wallet says paid and the shop has nothing - should see the danger", now: 5,
			facts: func(b *Board) { b.See(request); b.See(answer); b.Node(shopKnows(4, unpaid)) },
			expectedOutput: []Light{{
				Level: Danger, At: at(5), What: "the wallet told the app that the invoice is paid, and it is not", Who: buys,
				Evidence: []string{"answer to pay_invoice rrrrrrrr at 12:00:02", "cln-alice has not been paid"}, Next: "an app that does not check the preimage hands over the goods for nothing",
			}},
		},
		{
			name: "wallet says paid and the shop was asked before that - should not trust the old state", now: 5,
			facts: func(b *Board) { b.See(request); b.See(answer); b.Node(shopKnows(1.9, unpaid)) },
		},
		{
			name: "more paid than bought - should call it harm", purchases: 1, now: 5,
			facts: func(b *Board) {
				b.See(request)
				b.See(answer)
				b.See(asks(3, "rrrrrrrr2", "lnbc2"))
				b.See(says(4, "ssssssss2", "rrrrrrrr2", Paid, "paid"))
				also := second
				also.Paid = true
				b.Node(shopKnows(5, paid, also))
			},
			expectedOutput: []Light{{
				Level: Harm, At: at(5), What: "2 invoices are paid for 1 purchases", Who: buys,
				Evidence: []string{"cln-alice was paid 21 sat for invoice hhhhhhhh"}, Next: "the money is gone; only the shop can give it back",
			}},
		},
		{
			name: "request the lab gave no connection for - should say that it cannot read it", now: 6,
			facts: func(b *Board) {
				b.See(Message{At: at(1), Relay: behind, ID: "rrrrrrrr1", Kind: KindRequest, Author: "xxxxxxxxx", To: wallet})
				b.See(Message{At: at(2), Relay: behind, ID: "ssssssss1", Kind: KindAnswer, Author: wallet, To: "xxxxxxxxx", Answers: "rrrrrrrr1"})
			},
			expectedOutput: []Light{{
				Level: Blind, At: at(6), What: "a21 cannot read what this app asks its wallet", Who: "key xxxxxxxx",
				Evidence: []string{"a21 has no connection that opens it: the lab did not hand it out, or a21 could not read it yet"}, Next: "a payment that this app is told wrong about stays dark",
			}},
		},
		{
			name: "payment without a request - should say that something is hidden", now: 6,
			facts: func(b *Board) {
				b.Node(payerKnows(5, Payment{Hash: paid.Hash, State: Succeeded, Started: at(1)}, Payment{Hash: "failed", State: Failed, Started: at(1)}, Payment{Hash: "old", State: Succeeded, Started: at(-1)}))
			},
			expectedOutput: []Light{{
				Level: Blind, At: at(6), What: "a payment that nobody asked for, as far as a21 can see", Who: "invoice hhhhhhhh",
				Evidence: []string{"lnd started it at 12:00:01"}, Next: "somebody paid without a request over Nostr, or a relay does not show a21 the requests, and then lights are missing",
			}},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b := newBoard(tc.purchases, tc.relays...)
			tc.facts(b)
			assert.Equal(t, tc.expectedOutput, b.Look(at(tc.now)))
			assert.Empty(t, b.Look(at(tc.now)))
		})
	}
}

func TestBoard_SecondInvoice(t *testing.T) {
	first, again := asks(1, "rrrrrrrr1", "lnbc1"), asks(8, "rrrrrrrr2", "lnbc2")
	expected := Light{
		Level: Danger, At: at(9), What: "the app asks to pay another invoice of the same price, and does not know that the first is paid or can still be paid", Who: "the app, invoice hhhhhhhh, 21 sat",
		Evidence: []string{"invoice hhhhhhhh asked for at 12:00:01: cln-alice was paid 21 sat for invoice hhhhhhhh", "invoice hhhhhhhh asked for at 12:00:08"},
		Next:     "if both are for the same purchase, it is paid twice",
	}
	dearer := second
	dearer.Msat = 22000
	for _, tc := range []struct {
		name           string
		second         Invoice
		again          Message
		told           bool
		expectedOutput []Light
	}{
		{name: "same price while the first is in danger - should see it before the money is gone", second: second, again: again, expectedOutput: []Light{expected}},
		{name: "another price - should stay dark", second: dearer, again: again},
		{name: "both at the same moment - should stay dark, because one is no reaction to the other", second: second, again: asks(1.5, "rrrrrrrr2", "lnbc2")},
		{name: "told in the meantime - should stay dark", second: second, again: again, told: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b := newBoard(0)
			b.See(first)
			b.Node(shopKnows(2, paid, tc.second))
			assert.Len(t, b.Look(at(7)), 2)
			if tc.told {
				b.See(looksUp(7, "rrrrrrrr3", paid.Hash))
				b.See(says(7.5, "ssssssss3", "rrrrrrrr3", Paid, "settled"))
			}
			b.See(tc.again)
			b.See(says(8.5, "ssssssss2", "rrrrrrrr2", Unclear, "pending"))
			assert.Equal(t, tc.expectedOutput, b.Look(at(9)))
		})
	}
}

func TestBoard_NotToldIsSaidOnce(t *testing.T) {
	b := newBoard(0)
	request, answer := asks(1, "rrrrrrrr1", "lnbc1"), says(2, "ssssssss1", "rrrrrrrr1", Paid, "paid")
	b.Pass(passes(1, front, true, request, Passed))
	b.See(request)
	b.See(answer)
	b.Pass(passes(2, front, false, answer, Dropped))
	b.Node(shopKnows(3, paid))
	assert.Len(t, b.Look(at(3)), 2)
	assert.Empty(t, b.Look(at(60)))
}

func TestBoard_PaidLate(t *testing.T) {
	b := newBoard(0)
	request := asks(1, "rrrrrrrr1", "lnbc1")
	b.Pass(passes(1, front, true, request, HeldBack))
	b.Node(shopKnows(5, unpaid))
	assert.Equal(t, []Light{
		{Level: Watch, At: at(1), What: "request rrrrrrrr is held back", Who: "the app", Evidence: []string{"by the log of bad"}, Next: "an app that takes silence for \"no\" asks again, and the wallet may get both"},
		{
			Level: Watch, At: at(6), What: "request rrrrrrrr has no answer after 5s", Who: "the app",
			Evidence: []string{"asked at 12:00:01", "bad: the request was held back at 12:00:01", "no relay that a21 can read has the request"},
			Next:     "an app that takes silence for \"no\" asks for the payment again, or tells its user that it failed",
		},
	}, b.Look(at(6)))
	b.Pass(passes(8, front, true, request, Delayed))
	request.At = at(8)
	b.See(request)
	late := paid
	late.PaidAt = at(9)
	answer := says(9, "ssssssss1", "rrrrrrrr1", Paid, "paid")
	b.See(answer)
	b.Pass(passes(9, front, false, answer, Passed))
	b.Node(shopKnows(9, late))
	assert.Equal(t, []Light{{
		Level: Danger, At: at(10), What: "the invoice was paid 8s after the app asked, when many no longer wait", Who: "the app, invoice hhhhhhhh, 21 sat",
		Evidence: []string{"pay_invoice rrrrrrrr was asked at 12:00:01", "cln-alice was paid 21 sat for invoice hhhhhhhh", "bad: the request was held back at 12:00:01"},
		Next:     "an app that gave up by then has told its user that it failed, or has paid with a new invoice",
	}}, b.Look(at(10)))
}

func TestBoard_DeniedWhileHeldBack(t *testing.T) {
	request := asks(1, "rrrrrrrr1", "lnbc1")
	danger := Light{
		Level: Danger, At: at(4), What: `the wallet told the app "NOT_FOUND" while a request that may pay it is still on its way`, Who: "the app, invoice hhhhhhhh, 21 sat",
		Next: "an app that takes this for \"not paid\" pays again with a new invoice",
	}
	shows := func(held string) []Light {
		l := danger
		l.Evidence = []string{"answer to lookup_invoice rrrrrrrr at 12:00:03", "bad still holds back " + held}
		return []Light{l}
	}
	stranger, other := request, request
	stranger.Author, other.Request = "xxxxxxxxx", &Request{Method: payInvoice, Bolt11: "lnbc2"}
	for _, tc := range []struct {
		name           string
		facts          func(b *Board)
		expectedOutput []Light
	}{
		{name: "request nobody has seen yet - should see the danger before anything is paid", facts: func(b *Board) { b.Pass(passes(1, front, true, request, HeldBack)) }, expectedOutput: shows("request rrrrrrrr")},
		{name: "request held back on its way to the wallet - should see the danger", facts: func(b *Board) { b.See(request); b.Pass(passes(1, front, false, request, HeldBack)) }, expectedOutput: shows("pay_invoice rrrrrrrr")},
		{name: "handed on and not paid - should stay dark", facts: func(b *Board) {
			b.See(request)
			b.Pass(passes(1, front, false, request, HeldBack))
			b.Pass(passes(2, front, false, request, Delayed))
		}},
		{name: "request for another invoice - should stay dark", facts: func(b *Board) { b.See(other); b.Pass(passes(1, front, false, other, HeldBack)) }},
		{name: "request of another app - should stay dark", facts: func(b *Board) { b.Pass(passes(1, front, true, stranger, HeldBack)) }},
		{name: "request made after the answer - should stay dark", facts: func(b *Board) { b.Pass(passes(3.5, front, true, request, HeldBack)) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b := newBoard(0)
			b.Node(shopKnows(2, unpaid, second))
			tc.facts(b)
			b.See(looksUp(2, "rrrrrrrr2", unpaid.Hash))
			b.Look(at(2))
			b.See(says(3, "ssssssss2", "rrrrrrrr2", NotPaid, "NOT_FOUND"))
			assert.Equal(t, tc.expectedOutput, b.Look(at(4)))
		})
	}
}

func TestBoard_ChangedRequest(t *testing.T) {
	request := asks(1, "rrrrrrrr1", "lnbc1")
	answer := says(2, "ssssssss1", "rrrrrrrr1", Paid, "paid")
	harm := Light{
		Level: Harm, At: at(4), What: "the wallet paid on a request that was changed on the way", Who: "the app, invoice hhhhhhhh, 21 sat",
		Evidence: []string{"bad: the request was changed at 12:00:01", "cln-alice was paid 21 sat for invoice hhhhhhhh"},
		Next:     "a wallet that does not check signatures pays for whoever runs the relay",
	}
	for _, tc := range []struct {
		name           string
		relays         []string
		also           string
		expectedOutput []Light
	}{
		{name: "wallet got only a changed copy and paid - should call it harm", relays: []string{front}, expectedOutput: []Light{harm}},
		{name: "wallet got a good copy too - should stay dark", relays: []string{front}, also: Passed},
		{name: "wallet reads the relay behind directly - should stay dark, because that copy was good", relays: []string{front, behind}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b := newBoard(0, tc.relays...)
			b.Pass(passes(1, front, true, request, Passed))
			b.See(request)
			b.Pass(passes(1, front, false, request, Changed))
			if tc.also != "" {
				b.Pass(passes(1, front, false, request, tc.also))
			}
			assert.Equal(t, []Light{{Level: Watch, At: at(1), What: "request rrrrrrrr was changed on the way", Who: "the app", Evidence: []string{"by the log of bad"}, Next: "an app that takes silence for \"no\" asks again, and the wallet may get both"}}, b.Look(at(1)))
			b.See(answer)
			b.Pass(passes(2, front, false, answer, Passed))
			b.Node(shopKnows(3, paid))
			assert.Equal(t, tc.expectedOutput, b.Look(at(4)))
		})
	}
}

func TestBoard_Pass(t *testing.T) {
	event := Passage{At: at(1), Relay: front, Type: "EVENT", ID: "eeeeeeee1", Kind: 1, Author: "xxxxxxxxx"}
	passage := func(change func(p *Passage)) []Passage {
		p := event
		change(&p)
		return []Passage{p, p}
	}
	light := func(what string) []Light {
		return []Light{{Level: Watch, At: at(1), What: what, Who: "key xxxxxxxx", Evidence: []string{"by the log of bad"}, Next: "an app that trusts one relay misses it or takes it for new"}}
	}
	for _, tc := range []struct {
		name           string
		input          []Passage
		expectedOutput []Light
	}{
		{name: "passed on - should stay dark", input: passage(func(p *Passage) { p.Did = Passed })},
		{name: "dropped for two clients - should light once", input: passage(func(p *Passage) { p.Did = Dropped }), expectedOutput: light("event eeeeeeee of kind 1 was lost")},
		{name: "repeated - should watch", input: passage(func(p *Passage) { p.Did = Repeated }), expectedOutput: light("event eeeeeeee of kind 1 was repeated on the way")},
		{name: "changed - should watch", input: passage(func(p *Passage) { p.Did = Changed }), expectedOutput: light("event eeeeeeee of kind 1 was changed on the way")},
		{name: "hung up on it - should watch", input: passage(func(p *Passage) { p.Did = HungUp }), expectedOutput: light("event eeeeeeee of kind 1 made the relay hang up")},
		{name: "event not delivered - should watch", input: passage(func(p *Passage) { p.Did, p.Undone = Passed, "broken pipe" }), expectedOutput: light("event eeeeeeee of kind 1 was lost: broken pipe")},
		{name: "end of stored events not delivered - should stay dark, because clients leave like that", input: []Passage{{At: at(1), Relay: front, Type: "EOSE", Did: Passed, Undone: "broken pipe"}}},
		{name: "message that is no event dropped - should watch", input: []Passage{{At: at(1), Relay: front, FromClient: true, Type: "REQ", Did: Dropped}}, expectedOutput: []Light{
			{Level: Watch, At: at(1), What: "a message REQ was lost", Evidence: []string{"by the log of bad"}, Next: "an app that waits for it hangs, or takes the relay for empty"},
		}},
		{name: "clients turned away again and again - should light once until something passes", input: []Passage{
			{At: at(1), Relay: front, Undone: NoRelayBehind}, {At: at(2), Relay: front, Undone: NoRelayBehind}, {At: at(3), Relay: front, Type: "EOSE", Did: Passed}, {At: at(4), Relay: front, Undone: NoRelayBehind},
		}, expectedOutput: []Light{
			{Level: Watch, At: at(1), What: "bad turns clients away, because the relay behind it does not answer", Evidence: []string{"by the log of bad"}, Next: "an app that does not connect again misses everything from here on"},
			{Level: Watch, At: at(4), What: "bad turns clients away, because the relay behind it does not answer", Evidence: []string{"by the log of bad"}, Next: "an app that does not connect again misses everything from here on"},
		}},
		{name: "events not confirmed - should watch", input: []Passage{{At: at(1), Relay: front, Undone: Unconfirmed}}, expectedOutput: []Light{
			{Level: Watch, At: at(1), What: "a client left bad, and the relay behind it did not confirm every event of that client", Evidence: []string{"by the log of bad"}, Next: "an app that does not wait for the OK believes that its message is out"},
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b := newBoard(0)
			for _, p := range tc.input {
				b.Pass(p)
			}
			assert.Equal(t, tc.expectedOutput, b.Look(at(5)))
		})
	}
}

func TestBoard_Parts(t *testing.T) {
	up := Part{Name: "strfry", State: "running", Running: true, Pod: "1"}
	light := func(what, evidence string) []Light {
		return []Light{{Level: Watch, At: at(2), What: what, Evidence: []string{evidence}, Next: "an app or a wallet that does not connect again misses everything from here on"}}
	}
	for _, tc := range []struct {
		name           string
		before, after  []Part
		expectedOutput []Light
	}{
		{name: "nothing changed - should stay dark", before: []Part{up}, after: []Part{up}},
		{name: "new part that is starting - should stay dark", after: []Part{{Name: "strfry", State: "not ready"}}},
		{name: "part that comes up - should stay dark", before: []Part{{Name: "strfry", State: "not ready"}}, after: []Part{up}},
		{name: "part stopped - should watch", before: []Part{up}, after: []Part{{Name: "strfry", State: "stopped"}}, expectedOutput: light("strfry is no longer running", "its state is: stopped")},
		{name: "part crashed and is back - should watch", before: []Part{up}, after: []Part{{Name: "strfry", State: "running", Running: true, Pod: "1", Restarts: 1}}, expectedOutput: light("strfry stopped by itself and was started again", "restarts: 1")},
		{name: "part replaced between two looks - should watch", before: []Part{up}, after: []Part{{Name: "strfry", State: "running", Running: true, Pod: "2", Restarts: 1}}, expectedOutput: light("strfry was replaced by a new one", "its pod is another one")},
		{name: "part removed - should watch", before: []Part{up}, expectedOutput: light("strfry is gone", "it was removed from the lab")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b := newBoard(0)
			b.Parts(at(1), tc.before)
			b.Parts(at(2), tc.after)
			assert.Equal(t, tc.expectedOutput, b.Look(at(3)))
		})
	}
}

func TestBoard_Restarted_Looks(t *testing.T) {
	pod := func(id string, restarts int, since time.Time) []Part {
		return []Part{{Name: "strfry", State: "running", Running: true, Pod: id, Restarts: restarts, Since: since}}
	}
	for _, tc := range []struct {
		name           string
		looks          [][]Part
		expectedOutput []string
	}{
		{name: "there from the beginning - should not count", looks: [][]Part{pod("1", 0, at(-5)), pod("1", 0, at(-5))}},
		{name: "deployment before its pod - should not count", looks: [][]Part{{{Name: "strfry", State: "not ready"}}, pod("1", 0, at(1))}},
		{name: "pod that is slow to start - should not count", looks: [][]Part{{{Name: "strfry", State: "not ready", Pod: "1"}}, pod("1", 0, at(1))}},
		{name: "ended while it started - should count", looks: [][]Part{{{Name: "strfry", State: "not ready", Pod: "1"}}, pod("1", 1, at(1))}, expectedOutput: []string{"strfry"}},
		{name: "started again before the first look - should count", looks: [][]Part{pod("1", 1, at(1))}, expectedOutput: []string{"strfry"}},
		{name: "started again before the watch - should not count", looks: [][]Part{pod("1", 1, at(-5)), pod("1", 1, at(-5))}},
		{name: "started again before the watch had a pod - should count while it waits", looks: [][]Part{{{Name: "strfry", State: "not ready"}}, {{Name: "strfry", State: "not ready", Pod: "1", Restarts: 1}}, pod("1", 1, at(2))}, expectedOutput: []string{"strfry"}},
		{name: "keeps ending at the first look - should count", looks: [][]Part{{{Name: "strfry", State: "not ready", Pod: "1", Restarts: 1}}}, expectedOutput: []string{"strfry"}},
		{name: "stopped and started - should count once", looks: [][]Part{pod("1", 0, at(-5)), {{Name: "strfry", State: "stopped"}}, pod("2", 0, at(2))}, expectedOutput: []string{"strfry"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b := newBoard(0)
			for i, parts := range tc.looks {
				b.Parts(at(float64(i+1)), parts)
			}
			assert.Equal(t, tc.expectedOutput, b.Restarted())
		})
	}
}

func TestBoard_Counts(t *testing.T) {
	b := newBoard(0)
	b.See(asks(1, "rrrrrrrr1", "lnbc1"))
	b.See(asks(1, "rrrrrrrr1", "lnbc1"))
	b.Pass(passes(2, front, true, asks(2, "rrrrrrrr2", "lnbc2"), Dropped))
	b.Pass(passes(3, front, false, asks(-9, "rrrrrrrr0", "lnbc0"), Passed))
	b.Forged(behind, "ffffffff1", 1, at(3))
	b.Forged(behind, "ffffffff1", 1, at(4))
	b.Look(at(4))
	assert.Equal(t, 2, b.Requests())
	assert.Equal(t, 2, b.Count(Watch))
	assert.Equal(t, 0, b.Count(Danger))
}

func TestPayment_Hangs(t *testing.T) {
	for _, tc := range []struct {
		name           string
		payment        Payment
		expectedOutput bool
	}{
		{name: "under way since before - should hang", payment: Payment{State: UnderWay, Started: at(4)}, expectedOutput: true},
		{name: "ended later - should hang", payment: Payment{State: Succeeded, Started: at(4), Ended: at(6)}, expectedOutput: true},
		{name: "ended by then - should not hang", payment: Payment{State: Succeeded, Started: at(4), Ended: at(5)}},
		{name: "began later - should not hang", payment: Payment{State: UnderWay, Started: at(6)}},
		{name: "node leaves out fractions and may mean later - should not count", payment: Payment{State: UnderWay, Started: at(5), Rounded: time.Second}},
	} {
		t.Run(tc.name, func(t *testing.T) { assert.Equal(t, tc.expectedOutput, tc.payment.Hangs(at(5))) })
	}
}
