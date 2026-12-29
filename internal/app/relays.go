package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"fiatjaf.com/nostr"
	"github.com/gorilla/websocket"
	"github.com/gugabfigueiredo/area21/internal/nostrwire"
)

const (
	subscription = "a21-app"
	dialLimit    = 10 * time.Second
	writeLimit   = 10 * time.Second
	silenceLimit = 45 * time.Second
	dialAgain    = 2 * time.Second
	mostBytes    = 1 << 20
)

// link keeps a connection open to one relay and connects again when it ends.
type link struct {
	url       string
	filters   []any
	log       *slog.Logger
	receive   func(relay string, ev nostr.Event)
	connected func(*link)
	silence   time.Duration

	mu   sync.Mutex
	conn *websocket.Conn
}

func (l *link) run(ctx context.Context) {
	last := ""
	for ctx.Err() == nil {
		connected, err := l.visit(ctx)
		if ctx.Err() != nil {
			return
		}
		if connected || err.Error() != last {
			last = err.Error()
			l.log.Info("not connected", "relay", l.url, "err", last)
		}
		pause(ctx, dialAgain)
	}
}

func (l *link) visit(ctx context.Context) (connected bool, err error) {
	dialer := websocket.Dialer{HandshakeTimeout: dialLimit}
	conn, _, err := dialer.DialContext(ctx, l.url, nil)
	if err != nil {
		return false, err
	}
	defer conn.Close()
	defer context.AfterFunc(ctx, func() { _ = conn.Close() })()
	conn.SetReadLimit(mostBytes)
	alive := func() { _ = conn.SetReadDeadline(time.Now().Add(l.silence)) }
	alive()
	conn.SetPongHandler(func(string) error { alive(); return nil })
	if err := write(conn, append([]any{"REQ", subscription}, l.filters...)); err != nil {
		return false, err
	}
	l.hold(conn)
	defer l.hold(nil)
	l.log.Info("connected", "relay", l.url)
	l.connected(l)

	ended := make(chan struct{})
	defer close(ended)
	go keepAlive(conn, l.silence/3, ended)
	for {
		_, raw, err := conn.ReadMessage()
		if err != nil {
			return true, err
		}
		alive()
		if err := l.read(raw); err != nil {
			return true, err
		}
	}
}

// WHY: a relay that vanished without a goodbye sends nothing, which looks like one that has nothing to say https://www.rfc-editor.org/rfc/rfc6455#section-5.5.2
func keepAlive(conn *websocket.Conn, every time.Duration, ended <-chan struct{}) {
	tick := time.NewTicker(every)
	defer tick.Stop()
	for {
		select {
		case <-ended:
			return
		case <-tick.C:
			_ = conn.WriteControl(websocket.PingMessage, nil, time.Now().Add(writeLimit))
		}
	}
}

func (l *link) hold(conn *websocket.Conn) {
	l.mu.Lock()
	l.conn = conn
	l.mu.Unlock()
}

func (l *link) open() bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.conn != nil
}

func (l *link) publish(ev nostr.Event) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.conn == nil {
		return errors.New("not connected")
	}
	return write(l.conn, []any{"EVENT", ev})
}

func write(conn *websocket.Conn, message []any) error {
	_ = conn.SetWriteDeadline(time.Now().Add(writeLimit))
	return conn.WriteJSON(message)
}

func (l *link) read(raw []byte) error {
	var fields []json.RawMessage
	var kind string
	if json.Unmarshal(raw, &fields) != nil || len(fields) < 2 || json.Unmarshal(fields[0], &kind) != nil {
		l.log.Info("received", "relay", l.url, "did", "ignored", "because", "not a message of a relay")
		return nil
	}
	log := l.log.With("relay", l.url, "type", kind)
	switch {
	case kind == "EVENT" && len(fields) >= 3:
		ev, err := nostrwire.DecodeEvent(fields[2])
		if err != nil {
			log.Info("received", "did", "ignored", "because", err.Error())
			return nil
		}
		l.receive(l.url, ev)
	case kind == "OK" && len(fields) >= 3:
		log.Info("received", "request", text(fields[1]), "accepted", string(fields[2]) == "true", "says", text(fields[len(fields)-1]))
	case kind == "NOTICE":
		log.Info("received", "says", text(fields[1]))
	case kind == "CLOSED":
		return fmt.Errorf("relay closed the subscription: %s", text(fields[len(fields)-1]))
	}
	return nil
}

func text(raw json.RawMessage) string {
	var out string
	_ = json.Unmarshal(raw, &out)
	return out
}

func pause(ctx context.Context, d time.Duration) {
	if d <= 0 {
		return
	}
	select {
	case <-ctx.Done():
	case <-time.After(d):
	}
}
