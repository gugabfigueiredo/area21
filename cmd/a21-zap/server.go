package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"fiatjaf.com/nostr"
	"github.com/gorilla/websocket"
)

const (
	minSendableMsat     = int64(1000)
	maxSendableMsat     = int64(100_000_000)
	settlePollInterval  = 500 * time.Millisecond
	publishAttempts     = 5
	publishRetryDelay   = time.Second
	publishTimeout      = 10 * time.Second
	maxZapRequestLength = 16 << 10
	maxRelayFrame       = 64 << 10
)

type invoicer interface {
	addInvoice(ctx context.Context, amountMsat int64, description string) (invoice, error)
	lookupInvoice(ctx context.Context, hash string) (invoiceState, error)
}

type zapServer struct {
	ctx      context.Context
	cfg      config
	pubKey   string
	lnd      invoicer
	log      *slog.Logger
	watchers sync.WaitGroup
}

type payParams struct {
	Callback    string `json:"callback"`
	MinSendable int64  `json:"minSendable"`
	MaxSendable int64  `json:"maxSendable"`
	Metadata    string `json:"metadata"`
	Tag         string `json:"tag"`
	AllowsNostr bool   `json:"allowsNostr"`
	NostrPubKey string `json:"nostrPubkey"`
}

func newZapServer(ctx context.Context, cfg config, lnd invoicer, log *slog.Logger) *zapServer {
	return &zapServer{ctx: ctx, cfg: cfg, pubKey: cfg.NostrKey.Public().Hex(), lnd: lnd, log: log}
}

func (s *zapServer) handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("ok\n")) })
	mux.HandleFunc("GET /.well-known/lnurlp/{user}", s.handlePayParams)
	mux.HandleFunc("GET /lnurlp/{user}/callback", s.handleCallback)
	return mux
}

func (s *zapServer) handlePayParams(w http.ResponseWriter, r *http.Request) {
	if !s.knows(r.PathValue("user")) {
		writeError(w, errors.New("unknown user"))
		return
	}
	writeJSON(w, payParams{
		Callback:    "http://" + r.Host + "/lnurlp/" + s.cfg.User + "/callback",
		MinSendable: minSendableMsat,
		MaxSendable: maxSendableMsat,
		Metadata:    s.metadata(r.Host),
		Tag:         "payRequest",
		AllowsNostr: true,
		NostrPubKey: s.pubKey,
	})
}

func (s *zapServer) handleCallback(w http.ResponseWriter, r *http.Request) {
	if !s.knows(r.PathValue("user")) {
		writeError(w, errors.New("unknown user"))
		return
	}
	query, err := parseQuery(r.URL.RawQuery)
	if err != nil {
		writeError(w, err)
		return
	}
	amount, err := strconv.ParseInt(query.Get("amount"), 10, 64)
	if err != nil || amount < minSendableMsat || amount > maxSendableMsat {
		writeError(w, fmt.Errorf("amount must be between %d and %d millisatoshis", minSendableMsat, maxSendableMsat))
		return
	}
	if !query.Has("nostr") {
		s.answerInvoice(w, r, amount, s.metadata(r.Host), nil)
		return
	}
	raw := query.Get("nostr")
	if len(raw) > maxZapRequestLength {
		writeError(w, fmt.Errorf("zap request is longer than %d bytes", maxZapRequestLength))
		return
	}
	request, err := parseZapRequest(raw, amount, s.pubKey)
	if err != nil && strings.Contains(r.URL.RawQuery, "+") {
		if literal, queryErr := parseQuery(strings.ReplaceAll(r.URL.RawQuery, "+", "%2B")); queryErr == nil {
			if retried, retryErr := parseZapRequest(literal.Get("nostr"), amount, s.pubKey); retryErr == nil {
				raw, request, err = literal.Get("nostr"), retried, nil
			}
		}
	}
	if err != nil {
		writeError(w, err)
		return
	}
	s.answerInvoice(w, r, amount, raw, &request)
}

func parseQuery(raw string) (url.Values, error) {
	// WHY: NIP-57 encodes the request with encodeURI, which leaves ";" and "+" as they are, and Go drops a parameter that holds a ";" https://pkg.go.dev/net/url#ParseQuery
	values, err := url.ParseQuery(strings.ReplaceAll(raw, ";", "%3B"))
	if err != nil {
		return nil, errors.New("query is not valid")
	}
	return values, nil
}

func (s *zapServer) answerInvoice(w http.ResponseWriter, r *http.Request, amount int64, description string, request *nostr.Event) {
	inv, err := s.lnd.addInvoice(r.Context(), amount, description)
	if err != nil {
		s.log.ErrorContext(r.Context(), "create invoice", "error", err)
		writeError(w, errors.New("could not create an invoice"))
		return
	}
	if request != nil {
		s.watchers.Go(func() { s.sendReceiptWhenPaid(*request, description, inv) })
	}
	writeJSON(w, map[string]any{"pr": inv.Request, "routes": []string{}})
}

func (s *zapServer) sendReceiptWhenPaid(request nostr.Event, raw string, inv invoice) {
	log := s.log.With("paymentHash", inv.Hash, "zapRequest", request.ID.Hex())
	settled, err := s.waitSettled(inv.Hash)
	if err != nil {
		log.Warn("stopped waiting for a zap payment, no receipt will be sent", "error", err)
		return
	}
	receipt, err := newZapReceipt(request, raw, inv, settled, s.cfg.NostrKey)
	if err != nil {
		log.Error("build zap receipt", "error", err)
		return
	}
	var publishing sync.WaitGroup
	for _, relay := range relaysOf(request) {
		publishing.Go(func() {
			if err := s.publish(relay, receipt); err != nil {
				log.Error("publish zap receipt", "relay", relay, "error", err)
				return
			}
			log.Info("published zap receipt", "relay", relay, "receipt", receipt.ID.Hex())
		})
	}
	publishing.Wait()
}

func (s *zapServer) waitSettled(hash string) (invoiceState, error) {
	ctx, cancel := context.WithTimeout(s.ctx, invoiceExpiry+time.Minute)
	defer cancel()
	ticker := time.NewTicker(settlePollInterval)
	defer ticker.Stop()
	var lastErr error
	for {
		state, err := s.lnd.lookupInvoice(ctx, hash)
		switch {
		case err != nil:
			lastErr = err
		case state.State == "SETTLED":
			return state, nil
		case state.State == "CANCELED":
			return invoiceState{}, errors.New("invoice expired or was canceled")
		}
		select {
		case <-ctx.Done():
			return invoiceState{}, errors.Join(ctx.Err(), lastErr)
		case <-ticker.C:
		}
	}
}

func (s *zapServer) publish(relayURL string, receipt nostr.Event) error {
	var err error
	for attempt := range publishAttempts {
		if attempt > 0 {
			select {
			case <-s.ctx.Done():
				return errors.Join(err, s.ctx.Err())
			case <-time.After(publishRetryDelay):
			}
		}
		if err = publishOnce(context.WithoutCancel(s.ctx), relayURL, receipt); err == nil {
			return nil
		}
	}
	return err
}

// WHY: the library can report a failure for an event the relay accepted when the relay hangs up after its OK https://pkg.go.dev/fiatjaf.com/nostr#Relay.Publish
func publishOnce(ctx context.Context, relayURL string, receipt nostr.Event) error {
	ctx, cancel := context.WithTimeout(ctx, publishTimeout)
	defer cancel()
	conn, _, err := websocket.DefaultDialer.DialContext(ctx, relayURL, nil)
	if err != nil {
		return err
	}
	defer conn.Close()
	conn.SetReadLimit(maxRelayFrame)
	stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
	defer stop()
	if err := conn.WriteJSON([]any{"EVENT", receipt}); err != nil {
		return err
	}
	for {
		var frame []json.RawMessage
		if err := conn.ReadJSON(&frame); err != nil {
			return fmt.Errorf("relay did not confirm the receipt: %w", err)
		}
		if accepted, reason, ok := relayAnswer(frame, receipt.ID.Hex()); ok && accepted {
			return nil
		} else if ok {
			return fmt.Errorf("relay refused the receipt: %s", reason)
		}
	}
}

func relayAnswer(frame []json.RawMessage, id string) (accepted bool, reason string, ok bool) {
	var verb, eventID string
	if len(frame) < 3 || json.Unmarshal(frame[0], &verb) != nil || verb != "OK" {
		return false, "", false
	}
	if json.Unmarshal(frame[1], &eventID) != nil || eventID != id || json.Unmarshal(frame[2], &accepted) != nil {
		return false, "", false
	}
	if len(frame) > 3 {
		_ = json.Unmarshal(frame[3], &reason)
	}
	return accepted, reason, true
}

func (s *zapServer) knows(user string) bool {
	// WHY: LUD-16 lets a wallet append +tag to the username https://github.com/lnurl/luds/blob/luds/16.md
	name, _, _ := strings.Cut(user, "+")
	return name == s.cfg.User
}

func (s *zapServer) metadata(host string) string {
	raw, _ := json.Marshal([][]string{
		{"text/plain", "Pay " + s.cfg.User + " on area21"},
		{"text/identifier", s.cfg.User + "@" + host},
	})
	return string(raw)
}

func writeError(w http.ResponseWriter, err error) {
	writeJSON(w, map[string]string{"status": "ERROR", "reason": err.Error()})
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}
