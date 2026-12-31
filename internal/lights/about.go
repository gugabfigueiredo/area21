package lights

import "slices"

// subject is who or what a fact is about. Everything empty is about everybody.
type subject struct {
	client string
	part   string
	node   string
}

type shown struct {
	level  Level
	about  subject
	marked bool
}

// act is a step of a hostile relay that did more than pass a message on, and whose message it met, when that shows.
type act struct {
	relay  string
	step   int
	client string
}

func aboutClient(key string) subject { return subject{client: key} }

// Focus makes the board about one app, by the name of its part: what is only about others no longer counts, and its lights are aside.
func (b *Board) Focus(app string) { b.app = app }

// Unused tells for each part in the lab whether the app that the board is about does without it, so that its trouble is not the app's.
// A part that the app used once stays one of its own, also when the way to it is gone.
func (b *Board) Unused(parts map[string]bool) {
	for part, unused := range parts {
		b.used[part] = b.used[part] || !unused
		b.unused[part] = !b.used[part]
	}
}

// Beside tells which relays a part uses that is not the app's, such as another wallet: what happens there may be about that part.
func (b *Board) Beside(part string, relays []string) { b.others[part] = Client{Relays: relays} }

// Connect tells whose key a client has. A key that was the app's once stays its own.
func (b *Board) Connect(key string, client Client) {
	b.clients[key] = client
	switch client.App {
	case "":
	case b.app:
		b.own[key] = true
	default:
		b.others[key] = client
	}
}

// Knows tells whether a21 has ever had the key of the app that the board is about. Until then an unknown key may be the app's.
func (b *Board) Knows() bool { return len(b.own) > 0 }

// isAside is true only when it is sure, because a light that is wrongly taken for that of another app hides a failure.
// Whose message it is says more than where it got lost.
func (b *Board) isAside(about subject) bool {
	switch {
	case b.app == "":
		return false
	case about.client != "":
		_, others := b.others[about.client]
		return !b.own[about.client] && (others || b.Knows())
	}
	return b.unused[about.part] || b.unused[about.node]
}

// Unmarked counts the lights that came on as if they were about the app, and turned out to be about others.
func (b *Board) Unmarked() int {
	total := 0
	for _, l := range b.shown {
		if !l.marked && b.isAside(l.about) {
			total++
		}
	}
	return total
}

// Acted tells which steps of each hostile relay did more than pass a message on. Missed has those that did so only to messages of
// others, or to one that does not tell whose it is on a relay that others use too, so the app may not have met them.
// On a relay that the app never used, the trouble is meant for others.
func (b *Board) Acted() (acted, missed map[string][]int) {
	acted = map[string][]int{}
	for _, a := range b.acts {
		if !b.mayMiss(a) && !slices.Contains(acted[a.relay], a.step) {
			acted[a.relay] = append(acted[a.relay], a.step)
		}
	}
	for _, a := range b.acts {
		if slices.Contains(acted[a.relay], a.step) || slices.Contains(missed[a.relay], a.step) {
			continue
		}
		if missed == nil {
			missed = map[string][]int{}
		}
		missed[a.relay] = append(missed[a.relay], a.step)
	}
	return acted, missed
}

func (b *Board) mayMiss(a act) bool {
	switch {
	case b.app == "", b.unused[a.relay]:
		return false
	case a.client != "":
		return b.isAside(aboutClient(a.client))
	}
	for name, other := range b.others {
		if !b.used[name] && slices.ContainsFunc(other.Relays, func(relay string) bool { return b.leadsTo(relay, a.relay) }) {
			return true
		}
	}
	return false
}

// leadsTo follows the hostile relays that stand in front of each other.
func (b *Board) leadsTo(relay, target string) bool {
	for range len(b.behind) + 1 {
		if relay == target {
			return true
		}
		relay = b.behind[relay]
	}
	return false
}

// clientOf is the key of the app that a passage is about, or empty when that does not show.
func (b *Board) clientOf(p Passage) string {
	if p.Kind == KindAnswer {
		return p.To
	}
	if _, known := b.clients[p.Author]; known || p.Kind == KindRequest {
		return p.Author
	}
	return ""
}

// client is the key of the app that a message is from or for.
func (e *event) client() string {
	if e.kind == KindAnswer {
		return e.to
	}
	return e.author
}
