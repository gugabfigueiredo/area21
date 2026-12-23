package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"fiatjaf.com/nostr"
	"github.com/gorilla/websocket"
	"github.com/gugabfigueiredo/area21/internal/nostrwire"
)

const (
	maxWSReadBytes = 512 << 10
	wsWriteTimeout = 5 * time.Second
	authClockSkew  = 10 * time.Minute
)

type relayConfig struct {
	Listen      string
	RequireAuth bool
}

type relayServer struct {
	cfg      relayConfig
	log      *slog.Logger
	now      func() time.Time
	upgrader websocket.Upgrader

	mu     sync.RWMutex
	events []nostr.Event
	seen   map[nostr.ID]struct{}
	conns  map[*clientConn]struct{}

	activeConns     atomic.Int64
	eventsAccepted  atomic.Int64
	eventsDuplicate atomic.Int64
	eventsRejected  atomic.Int64
	authChallenges  atomic.Int64
	authSuccess     atomic.Int64
	authFailed      atomic.Int64
}

type clientConn struct {
	ws        *websocket.Conn
	writeMu   sync.Mutex
	challenge string
	authed    bool
	subs      map[string][]eventFilter
}

type delivery struct {
	peer  *clientConn
	subID string
}

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "a21-relay:", err)
		os.Exit(1)
	}
}

func run() error {
	cfg, err := loadConfig()
	if err != nil {
		return fmt.Errorf("config: %w", err)
	}
	log := slog.New(slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{Level: slog.LevelInfo}))
	r := newRelayServer(cfg, log)

	srv := &http.Server{
		Addr:              cfg.Listen,
		Handler:           r.handler(),
		ReadHeaderTimeout: 10 * time.Second,
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	go func() {
		<-ctx.Done()
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = srv.Shutdown(shutdownCtx)
	}()

	log.InfoContext(ctx, "relay listening", "addr", cfg.Listen, "requireAuth", cfg.RequireAuth)
	if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		return fmt.Errorf("serve: %w", err)
	}
	return nil
}

func loadConfig() (relayConfig, error) {
	listen := strings.TrimSpace(os.Getenv("A21_RELAY_LISTEN"))
	if listen == "" {
		listen = ":7777"
	}
	reqAuth := false
	if raw := strings.TrimSpace(os.Getenv("A21_RELAY_REQUIRE_AUTH")); raw != "" {
		v, err := strconv.ParseBool(raw)
		if err != nil {
			return relayConfig{}, fmt.Errorf("A21_RELAY_REQUIRE_AUTH must be boolean, got %q", raw)
		}
		reqAuth = v
	}
	return relayConfig{Listen: listen, RequireAuth: reqAuth}, nil
}

func newRelayServer(cfg relayConfig, log *slog.Logger) *relayServer {
	return &relayServer{
		cfg: cfg,
		log: log,
		now: time.Now,
		upgrader: websocket.Upgrader{
			CheckOrigin: func(*http.Request) bool { return true },
		},
		seen:  make(map[nostr.ID]struct{}),
		conns: make(map[*clientConn]struct{}),
	}
}

func (s *relayServer) handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("ok\n"))
	})
	mux.HandleFunc("/metrics", s.handleMetrics)
	mux.HandleFunc("/", s.handleRoot)
	return mux
}

func (s *relayServer) handleMetrics(w http.ResponseWriter, _ *http.Request) {
	s.mu.RLock()
	stored := len(s.events)
	s.mu.RUnlock()

	w.Header().Set("Content-Type", "text/plain; version=0.0.4; charset=utf-8")
	fmt.Fprintf(w,
		"# HELP area21_relay_connections_active Active WebSocket client connections.\n"+
			"# TYPE area21_relay_connections_active gauge\n"+
			"area21_relay_connections_active %d\n"+
			"# HELP area21_relay_stored_events Number of distinct events stored in memory.\n"+
			"# TYPE area21_relay_stored_events gauge\n"+
			"area21_relay_stored_events %d\n"+
			"# HELP area21_relay_events_total Total NIP-01 EVENT frames processed by outcome.\n"+
			"# TYPE area21_relay_events_total counter\n"+
			"area21_relay_events_total{outcome=\"accepted\"} %d\n"+
			"area21_relay_events_total{outcome=\"duplicate\"} %d\n"+
			"area21_relay_events_total{outcome=\"rejected\"} %d\n"+
			"# HELP area21_relay_auth_total Total NIP-42 AUTH operations by outcome.\n"+
			"# TYPE area21_relay_auth_total counter\n"+
			"area21_relay_auth_total{outcome=\"challenge\"} %d\n"+
			"area21_relay_auth_total{outcome=\"success\"} %d\n"+
			"area21_relay_auth_total{outcome=\"failed\"} %d\n",
		s.activeConns.Load(),
		stored,
		s.eventsAccepted.Load(),
		s.eventsDuplicate.Load(),
		s.eventsRejected.Load(),
		s.authChallenges.Load(),
		s.authSuccess.Load(),
		s.authFailed.Load(),
	)
}

func (s *relayServer) handleRoot(w http.ResponseWriter, r *http.Request) {
	if websocket.IsWebSocketUpgrade(r) {
		s.handleWS(w, r)
		return
	}
	if strings.Contains(r.Header.Get("Accept"), "application/nostr+json") {
		w.Header().Set("Content-Type", "application/nostr+json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"name":           "area21-relay",
			"description":    "area21 programmable Nostr testlab relay",
			"supported_nips": []int{1, 11, 42},
			"software":       "github.com/gugabfigueiredo/area21/cmd/a21-relay",
			"version":        "0.2.0",
		})
		return
	}
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte("area21 programmable nostr relay\n"))
}

func (s *relayServer) handleWS(w http.ResponseWriter, r *http.Request) {
	ws, err := s.upgrader.Upgrade(w, r, nil)
	if err != nil {
		return
	}
	ws.SetReadLimit(maxWSReadBytes)
	c := &clientConn{
		ws:        ws,
		challenge: randomChallenge(),
		subs:      make(map[string][]eventFilter),
	}
	s.mu.Lock()
	s.conns[c] = struct{}{}
	s.mu.Unlock()
	s.activeConns.Add(1)
	defer func() {
		s.activeConns.Add(-1)
		s.mu.Lock()
		delete(s.conns, c)
		s.mu.Unlock()
		_ = ws.Close()
	}()

	if s.cfg.RequireAuth {
		s.authChallenges.Add(1)
		_ = c.send([]any{"AUTH", c.challenge})
	}

	for {
		_, msg, err := ws.ReadMessage()
		if err != nil {
			return
		}
		s.handleMessage(c, msg)
	}
}

func (s *relayServer) handleMessage(c *clientConn, raw []byte) {
	var frame []json.RawMessage
	if err := json.Unmarshal(raw, &frame); err != nil || len(frame) < 2 {
		_ = c.send([]any{"NOTICE", "invalid message frame"})
		return
	}
	var verb string
	if err := json.Unmarshal(frame[0], &verb); err != nil {
		return
	}
	switch verb {
	case "EVENT":
		s.handleEvent(c, frame[1])
	case "REQ":
		s.handleReq(c, frame[1:])
	case "CLOSE":
		s.handleClose(c, frame[1])
	case "AUTH":
		s.handleAuth(c, frame[1])
	default:
		_ = c.send([]any{"NOTICE", "unsupported verb " + verb})
	}
}

func (s *relayServer) handleAuth(c *clientConn, raw json.RawMessage) {
	ev, err := nostrwire.DecodeEvent(raw)
	if err != nil {
		s.authFailed.Add(1)
		_ = c.send([]any{"OK", nostrwire.SentID(raw), false, "invalid: " + err.Error()})
		return
	}
	if !nostrwire.Verify(ev) || ev.Kind != nostr.KindClientAuthentication {
		s.authFailed.Add(1)
		_ = c.send([]any{"OK", ev.ID, false, "invalid: bad auth signature or kind"})
		return
	}
	if firstTag(ev, "challenge") != c.challenge {
		s.authFailed.Add(1)
		_ = c.send([]any{"OK", ev.ID, false, "restricted: challenge mismatch"})
		return
	}
	if strings.TrimSpace(firstTag(ev, "relay")) == "" {
		s.authFailed.Add(1)
		_ = c.send([]any{"OK", ev.ID, false, "invalid: missing relay tag"})
		return
	}
	diff := s.now().Sub(ev.CreatedAt.Time())
	if diff < -authClockSkew || diff > authClockSkew {
		s.authFailed.Add(1)
		_ = c.send([]any{"OK", ev.ID, false, "invalid: auth timestamp outside allowed window"})
		return
	}
	c.authed = true
	s.authSuccess.Add(1)
	_ = c.send([]any{"OK", ev.ID, true, ""})
}

func (s *relayServer) handleEvent(c *clientConn, raw json.RawMessage) {
	ev, err := nostrwire.DecodeEvent(raw)
	if err != nil {
		s.eventsRejected.Add(1)
		_ = c.send([]any{"OK", nostrwire.SentID(raw), false, "invalid: " + err.Error()})
		return
	}
	if ev.Kind == nostr.KindClientAuthentication {
		s.eventsRejected.Add(1)
		_ = c.send([]any{"OK", ev.ID, false, "invalid: kind 22242 cannot be published as EVENT"})
		return
	}
	if s.cfg.RequireAuth && !c.authed {
		s.eventsRejected.Add(1)
		_ = c.send([]any{"OK", ev.ID, false, "auth-required: NIP-42 authentication required"})
		return
	}
	if !nostrwire.Verify(ev) {
		s.eventsRejected.Add(1)
		_ = c.send([]any{"OK", ev.ID, false, "invalid: bad event id or signature"})
		return
	}

	var targets []delivery
	s.mu.Lock()
	_, duplicate := s.seen[ev.ID]
	if !duplicate {
		s.seen[ev.ID] = struct{}{}
		s.events = append(s.events, ev)
		for peer := range s.conns {
			for subID, filters := range peer.subs {
				if slices.ContainsFunc(filters, func(f eventFilter) bool { return f.matches(ev) }) {
					targets = append(targets, delivery{peer: peer, subID: subID})
				}
			}
		}
	}
	s.mu.Unlock()

	if duplicate {
		s.eventsDuplicate.Add(1)
		_ = c.send([]any{"OK", ev.ID, true, "duplicate: already have this event"})
		return
	}
	s.eventsAccepted.Add(1)
	_ = c.send([]any{"OK", ev.ID, true, ""})
	for _, t := range targets {
		_ = t.peer.send([]any{"EVENT", t.subID, ev})
	}
}

func (s *relayServer) handleReq(c *clientConn, rest []json.RawMessage) {
	var subID string
	if err := json.Unmarshal(rest[0], &subID); err != nil || subID == "" {
		return
	}
	if s.cfg.RequireAuth && !c.authed {
		_ = c.send([]any{"CLOSED", subID, "auth-required: NIP-42 authentication required"})
		return
	}
	filters := make([]eventFilter, 0, len(rest)-1)
	for _, rawF := range rest[1:] {
		f, err := decodeFilter(rawF)
		if err != nil {
			_ = c.send([]any{"CLOSED", subID, "invalid: " + err.Error()})
			return
		}
		filters = append(filters, f)
	}

	s.mu.Lock()
	c.subs[subID] = filters
	snapshot := make([]nostr.Event, len(s.events))
	copy(snapshot, s.events)
	s.mu.Unlock()

	slices.SortFunc(snapshot, func(a, b nostr.Event) int {
		if a.CreatedAt != b.CreatedAt {
			if a.CreatedAt > b.CreatedAt {
				return -1
			}
			return 1
		}
		return bytes.Compare(a.ID[:], b.ID[:])
	})

	sent := make(map[nostr.ID]struct{})
	for _, f := range filters {
		count := 0
		for i := range snapshot {
			if !f.matches(snapshot[i]) {
				continue
			}
			if _, ok := sent[snapshot[i].ID]; ok {
				continue
			}
			sent[snapshot[i].ID] = struct{}{}
			_ = c.send([]any{"EVENT", subID, snapshot[i]})
			count++
			if f.Limit > 0 && count >= f.Limit {
				break
			}
		}
	}
	_ = c.send([]any{"EOSE", subID})
}

func (s *relayServer) handleClose(c *clientConn, raw json.RawMessage) {
	var subID string
	if err := json.Unmarshal(raw, &subID); err != nil {
		return
	}
	s.mu.Lock()
	delete(c.subs, subID)
	s.mu.Unlock()
}

func firstTag(ev nostr.Event, name string) string {
	for _, tag := range ev.Tags {
		if len(tag) > 0 && tag[0] == name {
			return strings.Join(tag[1:min(len(tag), 2)], "")
		}
	}
	return ""
}

func (c *clientConn) send(v any) error {
	c.writeMu.Lock()
	defer c.writeMu.Unlock()
	_ = c.ws.SetWriteDeadline(time.Now().Add(wsWriteTimeout))
	return c.ws.WriteJSON(v)
}

func randomChallenge() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}
