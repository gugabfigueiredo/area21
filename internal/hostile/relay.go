// Package hostile is a Nostr relay whose operator works against its users: it stands in front of an honest relay and loses, delays, repeats or changes what passes through.
// It holds no key, so it cannot read encrypted content or sign for anybody.
package hostile

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httputil"
	"net/url"
	"sync"
	"sync/atomic"
	"time"

	"github.com/gorilla/websocket"
)

const (
	// Port is where the relay answers.
	Port = 7777
	// ListenEnv changes the address it listens on.
	ListenEnv = "A21_HOSTILE_LISTEN"
	// UpstreamEnv names the ws:// address of the relay behind this one.
	UpstreamEnv = "A21_HOSTILE_UPSTREAM"
	// StepsEnv holds the steps as JSON.
	StepsEnv = "A21_HOSTILE_STEPS"

	dialLimit  = 10 * time.Second
	closeLimit = time.Second
	// WHY: strfry drops what it has not handled yet when the connection ends, and its OK says that it has https://github.com/nostr-protocol/nips/blob/master/01.md
	handoverLimit = 5 * time.Second
)

var errHungUp = errors.New("hung up on the client")

// Relay is an http.Handler that serves clients like the relay behind it, except for its steps.
type Relay struct {
	upstream url.URL
	steps    Steps
	pages    http.Handler
	log      *slog.Logger
	visits   atomic.Int64

	mu   sync.Mutex
	seen []int
}

// New returns a relay in front of upstream that writes one JSON line to log for each message and connection.
func New(upstream string, steps Steps, log io.Writer) (*Relay, error) {
	if err := steps.Validate(); err != nil {
		return nil, err
	}
	u, err := url.Parse(upstream)
	if err != nil || u.Scheme != "ws" || u.Host == "" {
		return nil, fmt.Errorf("%q is not a ws:// address", upstream)
	}
	page := *u
	page.Scheme = "http"
	return &Relay{
		upstream: *u, steps: steps, seen: make([]int, len(steps)), log: slog.New(slog.NewJSONHandler(log, nil)),
		pages: &httputil.ReverseProxy{Rewrite: func(r *httputil.ProxyRequest) { r.SetURL(&page) }},
	}, nil
}

func (r *Relay) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	if !websocket.IsWebSocketUpgrade(req) {
		r.pages.ServeHTTP(w, req)
		return
	}
	log := r.log.With("visit", r.visits.Add(1))
	ctx, cancel := context.WithTimeout(req.Context(), dialLimit)
	defer cancel()
	behind := r.upstream
	behind.Path, behind.RawPath, behind.RawQuery = req.URL.Path, req.URL.RawPath, req.URL.RawQuery
	upstream, _, err := websocket.DefaultDialer.DialContext(ctx, behind.String(), nil)
	if err != nil {
		log.Error("no relay behind this one", "client", req.RemoteAddr, "err", err.Error())
		http.Error(w, "relay not available", http.StatusBadGateway)
		return
	}
	defer upstream.Close()
	upgrader := websocket.Upgrader{CheckOrigin: func(*http.Request) bool { return true }}
	client, err := upgrader.Upgrade(w, req, nil)
	if err != nil {
		log.Error("client did not connect", "client", req.RemoteAddr, "err", err.Error())
		return
	}
	defer client.Close()
	log.Info("connected", "client", req.RemoteAddr)
	v := &visit{
		relay: r, client: &side{conn: client}, upstream: &side{conn: upstream}, log: log,
		toClient: newQueue(), toUpstream: newQueue(), handover: newHandover(), clientGone: make(chan struct{}), upstreamGone: make(chan struct{}),
	}
	v.serve()
	log.Info("disconnected")
}

func (r *Relay) next(from Sender, m message) (Step, int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for i, step := range r.steps {
		if !step.fits(from, m) {
			continue
		}
		turn := r.seen[i]
		r.seen[i]++
		if turn >= step.Skip && (step.Times == 0 || turn < step.Skip+step.Times) {
			return step, i + 1
		}
	}
	return Step{}, 0
}

type side struct {
	conn *websocket.Conn
	mu   sync.Mutex
}

// WHY: a slow reader has to slow the sender down, as TCP does without this relay, so a write has no time limit https://www.rfc-editor.org/rfc/rfc9293#section-3.8
func (s *side) send(frame int, raw []byte) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.conn.WriteMessage(frame, raw)
}

func (s *side) hangUpLike(err error) {
	var closed *websocket.CloseError
	if errors.As(err, &closed) && closed.Code != websocket.CloseAbnormalClosure {
		_ = s.conn.WriteControl(websocket.CloseMessage, websocket.FormatCloseMessage(closed.Code, closed.Text), time.Now().Add(closeLimit))
	}
	_ = s.conn.Close()
}

type visit struct {
	relay        *Relay
	client       *side
	upstream     *side
	log          *slog.Logger
	toClient     *queue
	toUpstream   *queue
	handover     *handover
	leaving      sync.Once
	clientGone   chan struct{}
	upstreamGone chan struct{}
}

func (v *visit) serve() {
	passAlong(v.client, v.upstream)
	passAlong(v.upstream, v.client)
	lastMessage := make(chan struct{})
	var answers, owed sync.WaitGroup
	owed.Go(func() { v.toUpstream.run(v.upstreamGone, lastMessage) })
	answers.Go(func() { v.toClient.run(v.clientGone, nil) })
	answers.Go(func() {
		err := v.pump(FromRelay, v.upstream, v.client)
		close(v.upstreamGone)
		v.leave(err)
		_ = v.upstream.conn.Close()
	})
	err := v.pump(FromClient, v.client, v.upstream)
	v.leave(nil)
	close(lastMessage)
	owed.Wait()
	if !v.handover.wait(v.upstreamGone, handoverLimit) {
		v.log.Info("left without an answer to every event")
	}
	v.upstream.hangUpLike(err)
	answers.Wait()
}

func (v *visit) leave(why error) {
	v.leaving.Do(func() {
		close(v.clientGone)
		v.client.hangUpLike(why)
	})
}

func (v *visit) clientLeft() bool {
	select {
	case <-v.clientGone:
		return true
	default:
		return false
	}
}

func passAlong(from, to *side) {
	from.conn.SetPingHandler(func(data string) error {
		_ = to.conn.WriteControl(websocket.PingMessage, []byte(data), time.Time{})
		return nil
	})
	from.conn.SetPongHandler(func(data string) error {
		_ = to.conn.WriteControl(websocket.PongMessage, []byte(data), time.Time{})
		return nil
	})
}

func (v *visit) pump(from Sender, source, target *side) error {
	for {
		frame, raw, err := source.conn.ReadMessage()
		if err != nil {
			return err
		}
		m := read(raw)
		if from == FromRelay && m.Type == "OK" {
			v.handover.ok(m.ID)
		}
		if v.clientLeft() {
			if from == FromClient {
				return errHungUp
			}
			continue
		}
		step, number := v.relay.next(from, m)
		log := v.log.With("from", from, "type", m.Type, "size", len(raw))
		if m.ID != "" {
			log = log.With("id", m.ID)
		}
		if m.Kind != nil {
			log = log.With("kind", *m.Kind, "author", m.Author, "to", m.To)
		}
		if m.Answers != "" {
			log = log.With("answers", m.Answers)
		}
		if number > 0 {
			log = log.With("step", number)
		}
		d := delivery{from: from, target: target, frame: frame, raw: raw, log: log}
		if from == FromClient && m.Type == eventMessage && m.ID != "" {
			d.before = func() { v.handover.sent(m.ID) }
		}
		v.act(step, m, d)
	}
}

type delivery struct {
	from   Sender
	target *side
	frame  int
	raw    []byte
	log    *slog.Logger
	before func()
}

// WHY: after a failed write a connection takes no more messages, so the one to the relay ends; the client's may still hold events to read, and its reader ends it https://pkg.go.dev/github.com/gorilla/websocket#hdr-Concurrency
func (d delivery) send(did string) {
	if d.before != nil {
		d.before()
	}
	if err := d.target.send(d.frame, d.raw); err != nil {
		d.log.Info("not delivered", "did", did, "err", err.Error())
		if d.from == FromClient {
			_ = d.target.conn.Close()
		}
		return
	}
	d.log.Info("message", "did", did)
}

func (v *visit) act(step Step, m message, d delivery) {
	switch step.Do {
	case Drop:
		v.drop(step, m, d)
	case Delay:
		d.log.Info("message", "did", "held back", "wait", time.Duration(step.Wait).String())
		v.later(step.Wait, d, "delayed")
	case Repeat:
		d.send("passed")
		if step.Wait == 0 {
			d.send("repeated")
			return
		}
		v.later(step.Wait, d, "repeated")
	case Change:
		changed, err := changeContent(d.raw)
		if err != nil {
			d.log.Info("could not change", "err", err.Error())
			d.send("passed")
			return
		}
		d.raw = changed
		d.send("changed")
	case HangUp:
		d.log.Info("message", "did", "hung up")
		v.leave(nil)
	default:
		d.send("passed")
	}
}

func (v *visit) drop(step Step, m message, d delivery) {
	d.log.Info("message", "did", "dropped", "said", step.Say)
	if step.Say == "" {
		return
	}
	reason := ""
	if step.Say == Refused {
		reason = "blocked: not accepted here"
	}
	answer, err := json.Marshal([]any{"OK", m.ID, step.Say == Accepted, reason})
	if err != nil {
		d.log.Error("answer", "err", err.Error())
		return
	}
	if err := v.client.send(websocket.TextMessage, answer); err != nil {
		d.log.Info("answer not delivered", "err", err.Error())
	}
}

func (v *visit) later(wait Wait, d delivery, did string) {
	target := v.toUpstream
	if d.from == FromRelay {
		target = v.toClient
	}
	target.add(postponed{
		due:  time.Now().Add(time.Duration(wait)),
		send: func() { d.send(did) },
		lose: func() { d.log.Info("not delivered", "did", did, "err", "the connection ended first") },
	})
}
