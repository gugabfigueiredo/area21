package lab

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"strings"
	"time"

	"fiatjaf.com/nostr"
	"github.com/gorilla/websocket"
	"github.com/gugabfigueiredo/area21/internal/lights"
	"github.com/gugabfigueiredo/area21/internal/nostrwire"
	"github.com/gugabfigueiredo/area21/internal/nwc"
)

const (
	watchSubscription = "a21-watch"
	relaySilence      = 15 * time.Second
	sourceAgain       = time.Second
	logOpens          = time.Second
	mostEventBytes    = 1 << 20
	mostSealed        = 1000
)

// again keeps one source open until ctx ends and says when it cannot be read.
func (w *watcher) again(ctx context.Context, source, relay string, visit func(ctx context.Context) error) {
	for ctx.Err() == nil {
		err := visit(ctx)
		if err == nil {
			err = errors.New("the connection ended")
		}
		w.blind(ctx, source, relay, err)
		select {
		case <-ctx.Done():
		case <-time.After(sourceAgain):
		}
	}
}

func (w *watcher) listen(ctx context.Context, relay string) {
	source := "the messages on " + relay
	w.again(ctx, source, relay, func(ctx context.Context) error {
		base, done, err := w.m.reach(ctx, w.kc, w.ns, relay, relayPort)
		if err != nil {
			return err
		}
		defer done()
		dialer := websocket.Dialer{HandshakeTimeout: askLimit}
		conn, _, err := dialer.DialContext(ctx, "ws"+strings.TrimPrefix(base, "http"), nil)
		if err != nil {
			return err
		}
		defer conn.Close()
		defer context.AfterFunc(ctx, func() { _ = conn.Close() })()
		e := &ear{conn: conn, relay: relay, key: nostr.Generate(), silence: relaySilence, hear: w.hear, open: func() {
			w.blind(ctx, source, relay, nil)
			w.settled(relay)
		}}
		return e.listen()
	})
}

// ear is one subscription to a relay as a stranger. It logs in with a key of its own when the relay asks for that.
type ear struct {
	conn    *websocket.Conn
	relay   string
	silence time.Duration
	key     nostr.SecretKey
	hear    func(relay string, live bool, events []nostr.Event)
	open    func()

	live     bool
	stored   []nostr.Event
	login    nostr.ID
	loggedIn bool
}

func (e *ear) listen() error {
	e.conn.SetReadLimit(mostEventBytes)
	begun := time.Now()
	alive := func() {
		limit := time.Now().Add(e.silence)
		if !e.live {
			limit = begun.Add(e.silence)
		}
		_ = e.conn.SetReadDeadline(limit)
	}
	alive()
	e.conn.SetPongHandler(func(string) error { alive(); return nil })
	ended := make(chan struct{})
	defer close(ended)
	go func() {
		tick := time.NewTicker(e.silence / 3)
		defer tick.Stop()
		for {
			select {
			case <-ended:
				return
			case <-tick.C:
				_ = e.conn.WriteControl(websocket.PingMessage, nil, time.Now().Add(askLimit))
			}
		}
	}()
	if err := e.subscribe(); err != nil {
		return err
	}
	for {
		_, raw, err := e.conn.ReadMessage()
		switch {
		case !e.live && time.Since(begun) >= e.silence:
			return errors.New("the relay does not say when it has shown everything it had")
		case err != nil:
			return err
		}
		alive()
		if err := e.read(raw); err != nil {
			return err
		}
	}
}

func (e *ear) subscribe() error {
	return e.conn.WriteJSON([]any{"REQ", watchSubscription, map[string]any{"kinds": []int{lights.KindRequest, lights.KindAnswer}}})
}

func (e *ear) read(raw []byte) error {
	var fields []json.RawMessage
	var kind string
	if json.Unmarshal(raw, &fields) != nil || len(fields) < 2 || json.Unmarshal(fields[0], &kind) != nil {
		return nil
	}
	switch kind {
	case "EVENT":
		if len(fields) < 3 {
			return nil
		}
		ev, err := nostrwire.DecodeEvent(fields[2])
		switch {
		case err != nil:
		case e.live:
			e.hear(e.relay, true, []nostr.Event{ev})
		default:
			e.stored = append(e.stored, ev)
		}
	case "EOSE":
		if e.live {
			return nil
		}
		e.hear(e.relay, false, e.stored)
		e.live, e.stored = true, nil
		e.open()
	case "AUTH":
		return e.logIn(words(fields[1]))
	case "OK":
		if e.login == nostr.ZeroID || len(fields) < 3 || words(fields[1]) != e.login.Hex() {
			return nil
		}
		if string(fields[2]) != "true" {
			return fmt.Errorf("the relay refuses the login of a stranger: %s", words(fields[len(fields)-1]))
		}
		e.loggedIn = true
		return e.subscribe()
	case "CLOSED":
		why := words(fields[len(fields)-1])
		if strings.HasPrefix(why, "auth-required:") && !e.loggedIn {
			return nil
		}
		return fmt.Errorf("the relay does not show them to a stranger: %s", why)
	}
	return nil
}

// WHY: a login names the relay by the address its clients use, not by the port-forward https://github.com/nostr-protocol/nips/blob/master/42.md
func (e *ear) logIn(challenge string) error {
	login := nostr.Event{CreatedAt: nostr.Now(), Kind: nostr.KindClientAuthentication, Tags: nostr.Tags{{"relay", RelayURL(e.relay)}, {"challenge", challenge}}}
	if err := nostrwire.Sign(&login, e.key); err != nil {
		return err
	}
	e.login = login.ID
	return e.conn.WriteJSON([]any{"AUTH", login})
}

func words(raw json.RawMessage) string {
	var out string
	_ = json.Unmarshal(raw, &out)
	return out
}

// hear takes stored events in at the time they were made, because a relay hands them out newest first.
//
// WHY: an event tells its time in whole seconds, so one from the second in which the watch began counts as new https://github.com/nostr-protocol/nips/blob/master/01.md
func (w *watcher) hear(relay string, live bool, events []nostr.Event) {
	w.mu.Lock()
	defer w.mu.Unlock()
	now := w.m.opts.Now()
	for _, ev := range events {
		at := now
		if made := ev.CreatedAt.Time(); !live && made.Before(now) {
			at = made
		}
		switch {
		case !live && int64(ev.CreatedAt) < w.start.Unix():
		case !nostrwire.Verify(ev):
			w.board.Forged(relay, ev.ID.Hex(), int(ev.Kind), now)
		default:
			w.take(relay, at, ev)
		}
	}
}

func (w *watcher) take(relay string, at time.Time, ev nostr.Event) {
	m := lights.Message{At: at, Relay: relay, ID: ev.ID.Hex(), Kind: int(ev.Kind), Author: ev.PubKey.Hex()}
	if tag := ev.Tags.Find("p"); tag != nil {
		m.To = tag[1]
	}
	if tag := ev.Tags.Find("e"); tag != nil {
		m.Answers = tag[1]
	}
	if client := clientOf(m); !w.read(&m, ev.Content) && len(w.sealed[client]) < mostSealed {
		w.sealed[client] = append(w.sealed[client], sealedMessage{Message: m, content: ev.Content})
	}
	w.board.See(m)
}

func clientOf(m lights.Message) string {
	if m.Kind == lights.KindAnswer {
		return m.To
	}
	return m.Author
}

// read opens the content and returns true when the lab handed out the connection it belongs to.
func (w *watcher) read(m *lights.Message, content string) bool {
	connection, ok := w.keys[clientOf(*m)]
	if !ok {
		return false
	}
	plain, err := connection.Read(content)
	if err != nil {
		return true
	}
	if m.Kind == lights.KindRequest {
		m.Request = decodeRequest(plain)
	} else {
		m.Reply = decodeReply(plain)
	}
	return true
}

func decodeRequest(plain string) *lights.Request {
	var request struct {
		Method string `json:"method"`
		Params struct {
			Invoice string `json:"invoice"`
			Hash    string `json:"payment_hash"`
		} `json:"params"`
	}
	if json.Unmarshal([]byte(plain), &request) != nil {
		return nil
	}
	return &lights.Request{Method: request.Method, Bolt11: request.Params.Invoice, Hash: request.Params.Hash}
}

// decodeReply takes the refusal of a payment for "not paid", as an app does, because NIP-47 has no error for "maybe".
func decodeReply(plain string) *lights.Reply {
	var reply nwc.Reply
	if json.Unmarshal([]byte(plain), &reply) != nil {
		return nil
	}
	if reply.Error != nil {
		claim := lights.Unclear
		if reply.ResultType == "pay_invoice" || reply.Error.Code == "NOT_FOUND" {
			claim = lights.NotPaid
		}
		return &lights.Reply{Claim: claim, Text: strings.TrimSpace(reply.Error.Code + " " + reply.Error.Message)}
	}
	if reply.ResultType == "pay_invoice" {
		return &lights.Reply{Claim: lights.Paid, Text: "paid"}
	}
	var result struct {
		State     string `json:"state"`
		SettledAt int64  `json:"settled_at"`
	}
	_ = json.Unmarshal(reply.Result, &result)
	switch {
	case result.State == "settled", result.State == "" && result.SettledAt > 0:
		return &lights.Reply{Claim: lights.Paid, Text: "settled"}
	case result.State == "failed", result.State == "expired":
		return &lights.Reply{Claim: lights.NotPaid, Text: result.State}
	}
	return &lights.Reply{Claim: lights.Unclear, Text: result.State}
}

func (w *watcher) readLog(ctx context.Context, relay string) {
	source := "the log of " + relay
	since, seen := w.start, map[string]bool{}
	w.again(ctx, source, relay, func(ctx context.Context) error {
		w.mu.Lock()
		up := w.up[relay]
		w.mu.Unlock()
		if !up {
			return errors.New(relay + " is not running")
		}
		return w.m.followLog(ctx, w.kc, w.ns, relay, since, func() {
			w.blind(ctx, source, relay, nil)
			w.settled(relay)
		}, func(raw string) {
			if seen[raw] {
				return
			}
			seen[raw] = true
			passage, ok := decodePassage(relay, raw)
			if !ok || passage.At.Before(w.start) {
				return
			}
			since = passage.At
			w.tell(func(b *lights.Board) { b.Pass(passage) })
		})
	})
}

func decodePassage(relay, raw string) (lights.Passage, bool) {
	var line struct {
		Time    time.Time `json:"time"`
		Msg     string    `json:"msg"`
		From    string    `json:"from"`
		Type    string    `json:"type"`
		ID      string    `json:"id"`
		Kind    int       `json:"kind"`
		Author  string    `json:"author"`
		To      []string  `json:"to"`
		Answers string    `json:"answers"`
		Did     string    `json:"did"`
		Err     string    `json:"err"`
		Step    int       `json:"step"`
	}
	if json.Unmarshal([]byte(raw), &line) != nil || line.Time.IsZero() {
		return lights.Passage{}, false
	}
	p := lights.Passage{
		At: line.Time, Relay: relay, FromClient: line.From == "client", Type: line.Type, ID: line.ID, Kind: line.Kind,
		Author: line.Author, Answers: line.Answers, Did: line.Did, Step: line.Step,
	}
	if len(line.To) > 0 {
		p.To = line.To[0]
	}
	switch line.Msg {
	case "message":
	case "not delivered":
		p.Undone = line.Err
	case lights.NoRelayBehind, lights.Unconfirmed:
		p.Undone = line.Msg
	default:
		return lights.Passage{}, false
	}
	return p, true
}

// followPodLog calls open once kubectl reads the log, which it does not announce: with the first line, or when it has not failed for a while.
func (m *Manager) followPodLog(ctx context.Context, kc, ns, part string, since time.Time, open func(), line func(string)) error {
	cmd := exec.CommandContext(ctx, "kubectl", m.kubectlArgs(kc, "-n", ns, "logs", "-f", "deploy/"+part, "--since-time="+since.UTC().Format(time.RFC3339))...)
	cmd.Env = ScrubbedEnv()
	complaints := newCappedWriter(maxStderrCapture)
	cmd.Stderr = complaints
	out, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	if err := cmd.Start(); err != nil {
		return err
	}
	lines := make(chan string)
	go func() {
		defer close(lines)
		in := bufio.NewReader(out)
		for {
			text, err := in.ReadString('\n')
			if err != nil {
				return
			}
			lines <- strings.TrimSuffix(text, "\n")
		}
	}()
	opened, quiet := false, time.After(logOpens)
	for reading := true; reading; {
		var text string
		select {
		case text, reading = <-lines:
		case <-quiet:
		}
		if reading && !opened {
			opened = true
			open()
		}
		if text != "" {
			line(text)
		}
	}
	if err := cmd.Wait(); err != nil {
		if said := firstLine(complaints.String()); said != "" {
			return errors.New(said)
		}
		return err
	}
	return nil
}
