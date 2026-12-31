package lights

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestBoard_FocusOverTime(t *testing.T) {
	const moved = "mmmmmmmm1"
	mine := Client{Name: "the app", App: "app", Relays: []string{behind}}
	other := Client{Name: "the neighbour", App: "app-2", Relays: []string{behind}}
	buys := func(b *Board, author, n string, second float64) Invoice {
		request, answer := asks(second, "rrrrrrr"+n, "lnbc"+n), says(second+0.2, "sssssss"+n, "rrrrrrr"+n, Paid, "paid")
		request.Author, answer.To = author, author
		b.See(request)
		b.See(answer)
		return Invoice{Bolt11: "lnbc" + n, Hash: "hhhhhhh" + n, Msat: 21000, Paid: true}
	}
	type counted struct{ Watch, Harm, Blind, Requests, Unmarked int }
	for _, tc := range []struct {
		name           string
		story          func(b *Board)
		expectedOutput counted
		expectedAside  []bool
	}{
		{
			name: "neighbour bought before the key of the app was known, and the app pays too often - should be harm once, for the app",
			story: func(b *Board) {
				b.Connect(neighbour, other)
				early := []Invoice{buys(b, neighbour, "1", 1), buys(b, neighbour, "2", 2), buys(b, neighbour, "3", 3)}
				b.Node(shopKnows(4, early...))
				b.Look(at(5))
				b.Connect(app, mine)
				b.Node(shopKnows(8, append(early, buys(b, app, "4", 6), buys(b, app, "5", 7))...))
			},
			expectedOutput: counted{Harm: 1, Requests: 2}, expectedAside: []bool{false},
		},
		{
			name: "key of the app is never known - should not take what a stranger buys for its purchases",
			story: func(b *Board) {
				b.Node(shopKnows(4, buys(b, stranger, "1", 1), buys(b, stranger, "2", 2)))
			},
			expectedOutput: counted{Requests: 2},
		},
		{
			name: "neighbour is in trouble before the key of the app is known - should be aside from the start",
			story: func(b *Board) {
				b.Connect(neighbour, other)
				b.Pass(passes(1, front, true, Message{ID: "rrrrrrrr9", Kind: KindRequest, Author: neighbour}, Dropped))
			},
			expectedAside: []bool{true, true},
		},
		{
			name: "key was listed for a neighbour first and is the app's now - should count",
			story: func(b *Board) {
				b.Connect(app, other)
				b.Connect(app, mine)
				b.Pass(passes(1, front, true, Message{ID: "rrrrrrrr9", Kind: KindRequest, Author: app}, Dropped))
			},
			expectedOutput: counted{Watch: 2, Requests: 1}, expectedAside: []bool{false, false},
		},
		{
			name: "key was the app's first and is listed for a neighbour now - should count",
			story: func(b *Board) {
				b.Connect(app, mine)
				b.Connect(app, other)
				b.Pass(passes(1, front, true, Message{ID: "rrrrrrrr9", Kind: KindRequest, Author: app}, Dropped))
			},
			expectedOutput: counted{Watch: 2, Requests: 1}, expectedAside: []bool{false, false},
		},
		{
			name: "stranger and an unused part are in trouble before the app is there - should take the lights back, and count them",
			story: func(b *Board) {
				b.Pass(passes(1, front, true, Message{ID: "rrrrrrrr9", Kind: KindRequest, Author: stranger}, Dropped))
				b.Blind("the messages on hub-2", "hub-2", "gone", at(1))
				b.Look(at(2))
				b.Connect(app, mine)
				b.Unused(map[string]bool{"hub-2": true})
			},
			expectedOutput: counted{Unmarked: 2}, expectedAside: []bool{true},
		},
		{
			name: "app moves to another wallet - should keep what it did at the first",
			story: func(b *Board) {
				b.Connect(app, mine)
				b.Node(shopKnows(4, buys(b, app, "1", 1), buys(b, app, "2", 2)))
				b.Look(at(5))
				b.Connect(app, Client{Name: "the first connection"})
				b.Connect(moved, mine)
			},
			expectedOutput: counted{Harm: 1, Requests: 2},
		},
		{
			name: "app is removed - should still tell a stranger from it",
			story: func(b *Board) {
				b.Connect(app, mine)
				b.Connect(app, Client{Name: "its connection"})
				b.Pass(passes(1, front, true, Message{ID: "rrrrrrrr9", Kind: KindRequest, Author: stranger}, Dropped))
			},
			expectedAside: []bool{true, true},
		},
		{
			name: "wallet and relay of the app are gone - should count what was lost before and after, and what cannot be seen",
			story: func(b *Board) {
				b.Connect(app, mine)
				b.Unused(map[string]bool{front: false, payer: false})
				b.Blind("the payments at lnd", payer, "gone", at(1))
				b.Unused(map[string]bool{front: true, payer: true})
				b.Pass(passes(1, front, true, Message{ID: "rrrrrrrr9", Kind: KindRequest, Author: app}, Dropped))
			},
			expectedOutput: counted{Watch: 2, Blind: 1, Requests: 1}, expectedAside: []bool{false, false, false},
		},
		{
			name: "request of the app is lost on a relay that is not its own - should count, because whose it is says more",
			story: func(b *Board) {
				b.Connect(app, mine)
				b.Unused(map[string]bool{front: true})
				b.Pass(passes(1, front, true, Message{ID: "rrrrrrrr9", Kind: KindRequest, Author: app}, Dropped))
			},
			expectedOutput: counted{Watch: 2, Requests: 1}, expectedAside: []bool{false, false},
		},
		{
			name: "neighbour pays several at once, and the app's node pays what nobody asked for - should count the payment",
			story: func(b *Board) {
				b.Connect(app, mine)
				b.Connect(neighbour, other)
				b.See(Message{At: at(1), Relay: behind, ID: "rrrrrrrr9", Kind: KindRequest, Author: neighbour, To: wallet, Request: &Request{Method: "multi_pay_invoice"}})
				b.See(Message{At: at(2), Relay: behind, ID: "ssssssss9", Kind: KindAnswer, Author: wallet, To: neighbour, Answers: "rrrrrrrr9"})
				b.Node(payerKnows(8, Payment{Hash: "hhhhhhhh9", State: Succeeded, Started: at(2)}))
			},
			expectedOutput: counted{Blind: 1}, expectedAside: []bool{true, false},
		},
		{
			name: "app pays several at once - should say only that this is not judged",
			story: func(b *Board) {
				b.Connect(app, mine)
				b.See(Message{At: at(1), Relay: behind, ID: "rrrrrrrr9", Kind: KindRequest, Author: app, To: wallet, Request: &Request{Method: "multi_pay_invoice"}})
				b.See(Message{At: at(2), Relay: behind, ID: "ssssssss9", Kind: KindAnswer, Author: wallet, To: app, Answers: "rrrrrrrr9"})
				b.Node(payerKnows(8, Payment{Hash: "hhhhhhhh9", State: Succeeded, Started: at(2)}))
			},
			expectedOutput: counted{Blind: 1, Requests: 1}, expectedAside: []bool{false},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b := NewBoard(noon, 1)
			b.Relay(front, behind)
			b.Focus("app")
			tc.story(b)
			var aside []bool
			for _, l := range b.Look(at(9)) {
				aside = append(aside, l.Aside)
			}
			assert.Equal(t, tc.expectedOutput, counted{Watch: b.Count(Watch), Harm: b.Count(Harm), Blind: b.Count(Blind), Requests: b.Requests(), Unmarked: b.Unmarked()})
			assert.Equal(t, tc.expectedAside, aside)
		})
	}
}

func TestBoard_ActedOnWhom(t *testing.T) {
	step := func(m Message, did string) Passage {
		p := passes(1, front, m.Kind != KindAnswer, m, did)
		p.Step = 1
		return p
	}
	answerTo := func(key string) Message {
		return Message{ID: "ssssssss1", Kind: KindAnswer, Author: wallet, To: key, Answers: "rrrrrrrr1"}
	}
	nobodys := Message{}
	acted, missed := map[string][]int{front: {1}}, map[string][]int{front: {1}}
	none := map[string][]int{}
	for _, tc := range []struct {
		name           string
		everybody      bool
		others         []string
		unused         bool
		beside         []string
		passages       []Passage
		expectedOutput []map[string][]int
	}{
		{name: "answer to the app - should have acted", passages: []Passage{step(answerTo(app), Dropped)}, expectedOutput: []map[string][]int{acted, nil}},
		{name: "answer to a neighbour - should miss the app", others: []string{front}, passages: []Passage{step(answerTo(neighbour), Dropped)}, expectedOutput: []map[string][]int{none, missed}},
		{name: "answers to both - should have acted", others: []string{front}, passages: []Passage{step(answerTo(neighbour), Dropped), step(answerTo(app), Dropped)}, expectedOutput: []map[string][]int{acted, nil}},
		{name: "request of a stranger - should miss the app", passages: []Passage{step(Message{ID: "rrrrrrrr1", Kind: KindRequest, Author: stranger}, Dropped)}, expectedOutput: []map[string][]int{none, missed}},
		{name: "login of a neighbour - should miss the app", others: []string{front}, passages: []Passage{step(Message{ID: "aaaaaaaa1", Kind: 22242, Author: neighbour}, Dropped)}, expectedOutput: []map[string][]int{none, missed}},
		{name: "nobody's message on a relay of its own - should have acted", others: []string{behind}, passages: []Passage{step(nobodys, HungUp)}, expectedOutput: []map[string][]int{acted, nil}},
		{name: "nobody's message on a relay that a neighbour uses too - should not be sure", others: []string{front}, passages: []Passage{step(nobodys, HungUp)}, expectedOutput: []map[string][]int{none, missed}},
		{name: "nobody's message on a relay behind that of a neighbour - should not be sure", others: []string{"outer"}, passages: []Passage{step(nobodys, HungUp)}, expectedOutput: []map[string][]int{none, missed}},
		{name: "about everybody - should have acted for anyone", everybody: true, others: []string{front}, passages: []Passage{step(nobodys, HungUp)}, expectedOutput: []map[string][]int{acted, nil}},
		{name: "login of the app on a relay that a neighbour uses too - should have acted", others: []string{front}, passages: []Passage{step(Message{ID: "aaaaaaaa1", Kind: 22242, Author: app}, Dropped)}, expectedOutput: []map[string][]int{acted, nil}},
		{name: "answer to a neighbour on a relay that the app does not use - should have acted, because it is meant for others", unused: true, others: []string{front}, passages: []Passage{step(answerTo(neighbour), Dropped), step(nobodys, HungUp)}, expectedOutput: []map[string][]int{acted, nil}},
		{name: "event of another wallet that no app uses - should not be sure", beside: []string{front}, passages: []Passage{step(Message{ID: "iiiiiiii1", Kind: 13194, Author: "vvvvvvvv1"}, Dropped)}, expectedOutput: []map[string][]int{none, missed}},
		{name: "message was passed on - should not have acted", passages: []Passage{step(answerTo(app), Passed)}, expectedOutput: []map[string][]int{none, nil}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b := NewBoard(noon, 1)
			b.Relay(front, behind)
			b.Relay("outer", front)
			if !tc.everybody {
				b.Focus("app")
			}
			b.Connect(app, Client{App: "app", Relays: []string{front}})
			b.Connect(neighbour, Client{App: "app-2", Relays: tc.others})
			b.Unused(map[string]bool{front: tc.unused, "hub-2": true, "alby-hub": false})
			b.Beside("hub-2", tc.beside)
			b.Beside("alby-hub", []string{front})
			for _, p := range tc.passages {
				b.Pass(p)
			}
			acted, missed := b.Acted()
			assert.Equal(t, tc.expectedOutput, []map[string][]int{acted, missed})
		})
	}
}
