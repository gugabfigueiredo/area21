package lights

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
)

// TestBoard_RoundedTimes feeds the same story with exact times and with those of a node that leaves out fractions of a second.
func TestBoard_RoundedTimes(t *testing.T) {
	const (
		wrongNo   = `the wallet told the app "INTERNAL" about a payment that goes through`
		lost      = "pay_invoice rrrrrrrr has no answer after 5s"
		buysAgain = "the app asks to pay another invoice of the same price, and does not know that the first is paid or can still be paid"
	)
	const late5 = "the invoice was paid 5s after the app asked, when many no longer wait"
	const untold = "the invoice is paid, and the app was not told"
	late := func(upTo string) string {
		return "the invoice was paid " + upTo + "6s after the app asked, when many no longer wait"
	}
	type clock struct {
		cut     func(float64) time.Time
		rounded time.Duration
	}
	exact := clock{cut: at}
	rounded := clock{cut: func(seconds float64) time.Time { return at(float64(int(seconds))) }, rounded: time.Second}
	payment := func(c clock, state PaymentState, started float64, tries int) Payment {
		return Payment{Bolt11: "lnbc1", Hash: paid.Hash, Msat: 21000, State: state, Started: c.cut(started), Rounded: c.rounded, Tries: tries}
	}
	askedAgain := func(retry, started float64) func(*Board, clock) {
		return func(b *Board, c clock) {
			b.See(asks(1.1, "rrrrrrrr1", "lnbc1"))
			b.See(says(1.5, "ssssssss1", "rrrrrrrr1", NotPaid, "INTERNAL"))
			b.See(asks(retry, "rrrrrrrr2", "lnbc1"))
			b.Node(payerKnows(retry+1, payment(c, UnderWay, started, 1)))
		}
	}
	endedAt := func(ended, seen float64) func(*Board, clock) {
		return func(b *Board, c clock) {
			b.See(asks(1.1, "rrrrrrrr1", "lnbc1"))
			b.See(says(ended+0.1, "ssssssss1", "rrrrrrrr1", Paid, "ok"))
			done := payment(c, Succeeded, 1.2, 1)
			done.Ended = c.cut(ended)
			b.Node(payerKnows(seen, done))
		}
	}
	failed := func(tries int) func(*Board, clock) {
		return func(b *Board, c clock) {
			b.See(asks(1.1, "rrrrrrrr1", "lnbc1"))
			b.See(says(1.2, "ssssssss1", "rrrrrrrr1", NotPaid, "INTERNAL"))
			b.See(asks(1.5, "rrrrrrrr2", "lnbc1"))
			b.Node(payerKnows(3, payment(c, Failed, 1.6, tries)))
			b.Node(shopKnows(3, unpaid, second))
			b.See(asks(8, "rrrrrrrr3", "lnbc2"))
		}
	}
	boughtAgain := func(b *Board, c clock) {
		first, answer := asks(3, "rrrrrrrr1", "lnbc1"), says(3.3, "ssssssss1", "rrrrrrrr1", Paid, "ok")
		b.Connect(app, Client{Name: "the app", Wallet: wallet, Relays: []string{front}})
		b.Pass(passes(3, front, true, first, Passed))
		b.See(first)
		b.See(answer)
		b.Pass(passes(3.3, front, false, answer, Dropped))
		b.Pass(passes(3.6, front, true, asks(3.6, "rrrrrrrr2", "lnbc2"), Passed))
		b.See(asks(3.6, "rrrrrrrr2", "lnbc2"))
		done := payment(c, Succeeded, 3.1, 1)
		done.Ended = c.cut(3.2)
		b.Node(payerKnows(4.1, done))
		b.Node(shopKnows(4.1, second))
	}
	for _, tc := range []struct {
		name            string
		now             float64
		facts           func(*Board, clock)
		expectedExact   []string
		expectedRounded []string
	}{
		{name: "payment began after the no, within its second - should trust the wallet by either clock", now: 3.1, facts: askedAgain(1.6, 1.7)},
		{name: "payment began before the no, asked again in that second - should trust the wallet only when the order is not known", now: 3.1, facts: askedAgain(1.6, 1.2), expectedExact: []string{wrongNo}},
		{name: "asked again a second later - should see that the payment is not of that request", now: 4, facts: askedAgain(2.5, 1.2), expectedExact: []string{wrongNo}, expectedRounded: []string{wrongNo}},
		{name: "asked again much later - should see that the payment is not of that request", now: 21.5, facts: askedAgain(20, 1.2), expectedExact: []string{wrongNo}, expectedRounded: []string{wrongNo}},
		{name: "retry seen in the next second, its payment began in the second of the no - should allow for the way to a21", now: 3.5, facts: askedAgain(2.1, 1.95)},
		{name: "paid after 5.6 s - should be late by either clock", now: 9, facts: endedAt(6.7, 7.5), expectedExact: []string{late("")}, expectedRounded: []string{late("up to ")}},
		{name: "paid after 4.3 s, which cannot have been 5 s - should not be late", now: 9, facts: endedAt(5.4, 7.5)},
		{name: "paid after 4.9 s, which may have been 5 s - should warn and say that it is not certain", now: 9, facts: endedAt(6, 7.5), expectedRounded: []string{late("up to ")}},
		{name: "paid after 5.1 s while the node was read - should be late by either clock", now: 9, facts: endedAt(6.25, 6.05), expectedExact: []string{late5}, expectedRounded: []string{late("up to ")}},
		{name: "answer lost, then another invoice - should see that the app buys again", now: 5, facts: boughtAgain, expectedExact: []string{"answer ssssssss was lost", untold, buysAgain}, expectedRounded: []string{"answer ssssssss was lost", untold, buysAgain}},
		{name: "both tries failed, then another invoice - should not hold the first against the app", now: 9, facts: failed(2), expectedExact: []string{lost}, expectedRounded: []string{lost}},
		{name: "one try failed of two that were asked - should not take the second for failed when the order is not known", now: 9, facts: failed(1), expectedExact: []string{lost}, expectedRounded: []string{lost, buysAgain}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, run := range []struct {
				clock    clock
				expected []string
				says     string
			}{{exact, tc.expectedExact, "exact times"}, {rounded, tc.expectedRounded, "whole seconds"}} {
				b := newBoard(0, behind)
				tc.facts(b, run.clock)
				var output []string
				for _, light := range b.Look(at(tc.now)) {
					output = append(output, light.What)
				}
				assert.ElementsMatch(t, run.expected, output, run.says)
			}
		})
	}
}

func TestBoard_RoundedTimes_BeforeTheWatch(t *testing.T) {
	b := NewBoard(at(10.5), 1)
	b.Connect(app, Client{Name: "the app", Wallet: wallet, Relays: []string{behind}})
	b.See(asks(10.1, "rrrrrrrr1", "lnbc1"))
	b.See(says(10.3, "ssssssss1", "rrrrrrrr1", Paid, "ok"))
	b.See(asks(12, "rrrrrrrr2", "lnbc2"))
	b.See(says(12.3, "ssssssss2", "rrrrrrrr2", Paid, "ok"))
	b.Node(payerKnows(13,
		Payment{Bolt11: "lnbc1", Hash: paid.Hash, Msat: 21000, State: Succeeded, Started: at(10), Ended: at(10), Rounded: time.Second, Tries: 1},
		Payment{Bolt11: "lnbc2", Hash: second.Hash, Msat: 21000, State: Succeeded, Started: at(12), Ended: at(12), Rounded: time.Second, Tries: 1}))
	assert.Empty(t, b.Look(at(14)), "one invoice was paid before the watch and one during it - should count only the second")
}
