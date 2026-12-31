package lights

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

const (
	neighbour = "nnnnnnnn1"
	stranger  = "xxxxxxxx1"
)

type tally struct {
	Watch, Danger, Harm, Blind, Open int
	Waiting                          map[string]bool
	Aside                            []bool
}

func TestBoard_Focus(t *testing.T) {
	by := func(author string, m Message) Message {
		if m.Kind == KindAnswer {
			m.To = author
			return m
		}
		m.Author = author
		return m
	}
	sealed := func(author, id string) Message {
		return Message{At: at(1), Relay: behind, ID: id, Kind: KindRequest, Author: author, To: wallet}
	}
	both := func(b *Board, second string) {
		b.See(asks(1, "rrrrrrrr1", "lnbc1"))
		b.See(says(2, "ssssssss1", "rrrrrrrr1", Paid, "paid"))
		b.See(by(second, asks(1, "rrrrrrrr2", "lnbc2")))
		b.See(by(second, says(2, "ssssssss2", "rrrrrrrr2", Paid, "paid")))
		b.Node(shopKnows(3, paid, Invoice{Bolt11: "lnbc2", Hash: "hhhhhhhh2", Msat: 21000, Paid: true}))
	}
	none := map[string]bool{}
	first, two := map[string]bool{"hhhhhhhh1": true}, map[string]bool{"hhhhhhhh1": true, "hhhhhhhh2": true}
	for _, tc := range []struct {
		name           string
		focus          string
		unknown        bool
		unused         []string
		facts          func(b *Board)
		now            float64
		expectedOutput tally
	}{
		{
			name: "app and neighbour each pay once, one expected of the app - should stay dark", focus: "app", now: 20,
			facts: func(b *Board) { both(b, neighbour) }, expectedOutput: tally{Waiting: first},
		},
		{
			name: "app pays twice, one expected of it - should be harm", focus: "app", now: 20,
			facts: func(b *Board) { both(b, app) }, expectedOutput: tally{Harm: 1, Waiting: two, Aside: []bool{false}},
		},
		{
			name: "app and neighbour each pay once, about nobody, one expected in all - should be harm", now: 20,
			facts: func(b *Board) { both(b, neighbour) }, expectedOutput: tally{Harm: 1, Waiting: two, Aside: []bool{false}},
		},
		{
			name: "neighbour gets no answer - should be aside, neither open nor waiting", focus: "app", now: 7,
			facts:          func(b *Board) { b.See(by(neighbour, asks(1, "rrrrrrrr2", "lnbc2"))); b.Node(shopKnows(3, second)) },
			expectedOutput: tally{Waiting: none, Aside: []bool{true}},
		},
		{
			name: "app gets no answer - should count", focus: "app", now: 7,
			facts:          func(b *Board) { b.See(asks(1, "rrrrrrrr1", "lnbc1")); b.Node(shopKnows(3, unpaid)) },
			expectedOutput: tally{Watch: 1, Open: 1, Waiting: first, Aside: []bool{false}},
		},
		{
			name: "stranger sends what a21 cannot read - should be aside", focus: "app", now: 7,
			facts: func(b *Board) { b.See(sealed(stranger, "rrrrrrrr3")) }, expectedOutput: tally{Waiting: none, Aside: []bool{true, true}},
		},
		{
			name: "unread request while the key of the app is not known - should count, because it may be the app's", focus: "app", unknown: true, now: 7,
			facts:          func(b *Board) { b.See(sealed(stranger, "rrrrrrrr3")) },
			expectedOutput: tally{Watch: 1, Blind: 1, Waiting: map[string]bool{"": true}, Aside: []bool{false, false}},
		},
		{
			name: "wallet's node pays what nobody asked for beside a stranger's junk - should count, because a relay may hide a request of the app", focus: "app", now: 9,
			facts: func(b *Board) {
				b.See(sealed(stranger, "rrrrrrrr3"))
				b.Node(payerKnows(3, Payment{Hash: "hhhhhhhh9", State: Succeeded, Started: at(2)}))
			},
			expectedOutput: tally{Blind: 1, Waiting: none, Aside: []bool{true, true, false}},
		},
		{
			name: "node that the app does not use pays by itself - should be aside", focus: "app", unused: []string{payer}, now: 9,
			facts:          func(b *Board) { b.Node(payerKnows(3, Payment{Hash: "hhhhhhhh9", State: Succeeded, Started: at(2)})) },
			expectedOutput: tally{Waiting: none, Aside: []bool{true}},
		},
		{
			name: "part that the app does not use is gone and cannot be read - should be aside", focus: "app", unused: []string{"app-2"}, now: 9,
			facts: func(b *Board) {
				b.Parts(at(1), []Part{{Name: "app-2", Running: true, Pod: "p"}})
				b.Parts(at(2), nil)
				b.Blind("the log of app-2", "app-2", "gone", at(2))
			},
			expectedOutput: tally{Waiting: none, Aside: []bool{true, true}},
		},
		{
			name: "relay is gone and cannot be read - should count", focus: "app", unused: []string{"app-2"}, now: 9,
			facts: func(b *Board) {
				b.Parts(at(1), []Part{{Name: behind, Running: true, Pod: "p"}})
				b.Parts(at(2), nil)
				b.Blind("the messages on strfry", behind, "gone", at(2))
			},
			expectedOutput: tally{Watch: 1, Blind: 1, Waiting: none, Aside: []bool{false, false}},
		},
		{
			name: "hostile relay loses the neighbour's answer and holds back its request - should be aside and not open", focus: "app", now: 3,
			facts: func(b *Board) {
				b.Pass(passes(1, front, false, by(neighbour, says(1, "ssssssss2", "rrrrrrrr2", Paid, "paid")), Dropped))
				b.Pass(passes(1, front, true, by(neighbour, asks(1, "rrrrrrrr4", "lnbc2")), HeldBack))
			},
			expectedOutput: tally{Waiting: none, Aside: []bool{true, true}},
		},
		{
			name: "hostile relay holds back the answer to the app - should be open", focus: "app", now: 3,
			facts: func(b *Board) {
				b.Pass(passes(1, front, false, says(1, "ssssssss1", "rrrrrrrr1", Paid, "paid"), HeldBack))
			},
			expectedOutput: tally{Watch: 1, Open: 1, Waiting: none, Aside: []bool{false}},
		},
		{
			name: "payment of the neighbour is still under way after an answer - should not be open", focus: "app", now: 3,
			facts: func(b *Board) {
				b.See(by(neighbour, asks(1, "rrrrrrrr2", "lnbc2")))
				b.See(by(neighbour, says(1.5, "ssssssss2", "rrrrrrrr2", Unclear, "INTERNAL")))
				b.Node(payerKnows(3, Payment{Bolt11: "lnbc2", Hash: "hhhhhhhh2", State: UnderWay, Started: at(1)}))
			},
			expectedOutput: tally{Waiting: none},
		},
		{
			name: "hostile relay loses the app's answer - should count", focus: "app", now: 3,
			facts: func(b *Board) {
				b.Pass(passes(1, front, false, says(1, "ssssssss1", "rrrrrrrr1", Paid, "paid"), Dropped))
			},
			expectedOutput: tally{Watch: 1, Waiting: none, Aside: []bool{false}},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b := NewBoard(noon, 1)
			b.Relay(front, behind)
			b.Focus(tc.focus)
			for _, part := range tc.unused {
				b.Unused(map[string]bool{part: true})
			}
			b.Unused(map[string]bool{behind: false})
			if !tc.unknown {
				b.Connect(app, Client{Name: "the app", App: "app", Wallet: wallet, Relays: []string{behind}})
			}
			b.Connect(neighbour, Client{Name: "the neighbour", App: "app-2", Wallet: wallet, Relays: []string{behind}})
			tc.facts(b)
			output := tally{}
			for _, l := range b.Look(at(tc.now)) {
				output.Aside = append(output.Aside, l.Aside)
			}
			output.Watch, output.Danger, output.Harm, output.Blind = b.Count(Watch), b.Count(Danger), b.Count(Harm), b.Count(Blind)
			output.Open, output.Waiting = b.Open(), b.Waiting()
			assert.Equal(t, tc.expectedOutput, output)
		})
	}
}

func TestBoard_UnusedChanges(t *testing.T) {
	b := NewBoard(noon, 0)
	b.Focus("app")
	b.Parts(at(1), []Part{{Name: "hub-2", Running: true, Pod: "p"}, {Name: "hub-3", Running: true, Pod: "p"}})
	b.Unused(map[string]bool{"hub-2": true, "hub-3": true})
	b.Unused(map[string]bool{"hub-3": false})
	b.Parts(at(2), nil)
	aside := map[string]bool{}
	for _, l := range b.Look(at(3)) {
		aside[l.What] = l.Aside
	}
	assert.Equal(t, map[string]bool{"hub-2 is gone": true, "hub-3 is gone": false}, aside)
}

func TestBoard_FocusLearnsLate(t *testing.T) {
	b := NewBoard(noon, 0)
	b.Focus("app")
	b.See(Message{At: at(1), Relay: behind, ID: "rrrrrrrr3", Kind: KindRequest, Author: stranger, To: wallet})
	b.Look(at(7))
	before := []int{b.Count(Blind), b.Count(Watch)}
	b.Connect(app, Client{Name: "the app", App: "app"})
	assert.Equal(t, [][]int{{1, 1}, {0, 0}}, [][]int{before, {b.Count(Blind), b.Count(Watch)}})
}
