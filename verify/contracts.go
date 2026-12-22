package verify

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"time"

	"github.com/gorilla/websocket"
	"github.com/gugabfigueiredo/area21/lab"
	"github.com/nbd-wtf/go-nostr"
)

const maxNIP11BodyBytes = 64 << 10

// Options tunes which optional seams RunAll executes.
type Options struct {
	RequireAuth  bool
	CheckIngress bool
	HTTPClient   *http.Client
}

// Result records the outcome of one cross-seam integration contract check.
type Result struct {
	Seam     string
	Check    string
	Passed   bool
	Duration time.Duration
	Detail   string
	Err      error
}

// AllPassed reports whether every Result in results passed.
func AllPassed(results []Result) bool {
	for _, r := range results {
		if !r.Passed {
			return false
		}
	}
	return len(results) > 0
}

// RunAll executes all cross-seam contracts applicable to env.Profile.
func RunAll(ctx context.Context, env lab.Env, opts Options) []Result {
	client := opts.HTTPClient
	if client == nil {
		client = &http.Client{Timeout: 15 * time.Second}
	}

	var results []Result
	minHeight := 101
	if env.Profile.HasBitcoind() {
		results = append(results, runCheck("bitcoind", "rpc-and-mine", func() (string, error) {
			h, detail, err := checkBitcoindRPC(ctx, client, env)
			if err == nil {
				minHeight = h
			}
			return detail, err
		}))
		if env.Endpoints.BitcoindZMQBlock != "" || env.Endpoints.BitcoindZMQTx != "" {
			results = append(results, runCheck("bitcoind", "zmq-endpoints", func() (string, error) {
				return checkBitcoindZMQ(ctx, env)
			}))
		}
	}
	if env.Profile.HasCLN() {
		results = append(results, runCheck("bitcoind<->cln", "sync-and-channel", func() (string, error) {
			return checkCLNSyncAndChannel(ctx, client, env, minHeight)
		}))
		results = append(results, runCheck("cln<->cln", "bolt11-payment", func() (string, error) {
			return checkCLNPayment(ctx, client, env)
		}))
	}
	if env.Profile.HasRelay() {
		results = append(results, runCheck("nostr-relay", "nip11-info", func() (string, error) {
			return checkRelayNIP11(ctx, client, env.Endpoints.NostrRelayHTTP, "")
		}))
		if opts.RequireAuth {
			results = append(results, runCheck("nostr-relay", "nip42-auth", func() (string, error) {
				return checkRelayNIP42(ctx, env.Endpoints.NostrRelayWS)
			}))
		} else {
			results = append(results, runCheck("nostr-relay", "nip01-roundtrip", func() (string, error) {
				return checkRelayNIP01(ctx, env.Endpoints.NostrRelayWS)
			}))
		}
		if opts.CheckIngress && env.Endpoints.NostrRelayIngress != "" {
			results = append(results, runCheck("ingress", "traefik-relay-route", func() (string, error) {
				host := fmt.Sprintf("relay-%s.localhost", env.RunID)
				return checkIngressRoute(ctx, client, "http://127.0.0.1:21080/", host)
			}))
		}
	}
	return results
}

func runCheck(seam, name string, fn func() (string, error)) Result {
	start := time.Now()
	detail, err := fn()
	return Result{
		Seam:     seam,
		Check:    name,
		Passed:   err == nil,
		Duration: time.Since(start),
		Detail:   detail,
		Err:      err,
	}
}

func checkBitcoindRPC(ctx context.Context, client *http.Client, env lab.Env) (int, string, error) {
	// WHY: warnings is a string in Bitcoin Core <=28 and a JSON array in v29/v30+; RawMessage accepts both.
	var info struct {
		Chain    string          `json:"chain"`
		Blocks   int             `json:"blocks"`
		Warnings json.RawMessage `json:"warnings"`
	}
	if err := bitcoinRPC(ctx, client, env, "getblockchaininfo", nil, &info); err != nil {
		return 0, "", err
	}
	if info.Chain != "regtest" {
		return 0, "", fmt.Errorf("expected regtest chain, got %q", info.Chain)
	}
	if info.Blocks < 101 {
		return 0, "", fmt.Errorf("expected height >= 101, got %d", info.Blocks)
	}

	var addr string
	if err := bitcoinRPC(ctx, client, env, "getnewaddress", nil, &addr); err != nil {
		return 0, "", err
	}
	var hashes []string
	if err := bitcoinRPC(ctx, client, env, "generatetoaddress", []any{1, addr}, &hashes); err != nil {
		return 0, "", err
	}
	var after struct {
		Blocks int `json:"blocks"`
	}
	if err := bitcoinRPC(ctx, client, env, "getblockchaininfo", nil, &after); err != nil {
		return 0, "", err
	}
	if after.Blocks < info.Blocks+1 {
		return 0, "", fmt.Errorf("height did not advance: before=%d after=%d", info.Blocks, after.Blocks)
	}
	return after.Blocks, fmt.Sprintf("chain=%s height=%d->%d", info.Chain, info.Blocks, after.Blocks), nil
}

func checkBitcoindZMQ(ctx context.Context, env lab.Env) (string, error) {
	dialer := net.Dialer{Timeout: 5 * time.Second}
	checkAddr := func(label, raw string) error {
		addr := strings.TrimPrefix(raw, "tcp://")
		conn, err := dialer.DialContext(ctx, "tcp", addr)
		if err != nil {
			return fmt.Errorf("zmq %s (%s): %w", label, addr, err)
		}
		_ = conn.Close()
		return nil
	}
	if err := checkAddr("rawblock", env.Endpoints.BitcoindZMQBlock); err != nil {
		return "", err
	}
	if err := checkAddr("rawtx", env.Endpoints.BitcoindZMQTx); err != nil {
		return "", err
	}
	return fmt.Sprintf("rawblock=%s rawtx=%s", env.Endpoints.BitcoindZMQBlock, env.Endpoints.BitcoindZMQTx), nil
}

func checkCLNSyncAndChannel(ctx context.Context, client *http.Client, env lab.Env, minHeight int) (string, error) {
	aliceHeight, err := waitCLNHeight(ctx, client, env.Endpoints.CLNAliceREST, env.Credentials.CLNAliceRune, "cln-alice", minHeight)
	if err != nil {
		return "", err
	}
	bobHeight, err := waitCLNHeight(ctx, client, env.Endpoints.CLNBobREST, env.Credentials.CLNBobRune, "cln-bob", minHeight)
	if err != nil {
		return "", err
	}

	var chResp struct {
		Channels []struct {
			State  string `json:"state"`
			PeerID string `json:"peer_id"`
		} `json:"channels"`
	}
	if err := clnREST(ctx, client, env.Endpoints.CLNAliceREST, env.Credentials.CLNAliceRune, "listpeerchannels", nil, &chResp); err != nil {
		return "", fmt.Errorf("cln-alice listpeerchannels: %w", err)
	}
	for _, ch := range chResp.Channels {
		if ch.State != "CHANNELD_NORMAL" {
			continue
		}
		if env.Credentials.CLNBobPubKey != "" && ch.PeerID != env.Credentials.CLNBobPubKey {
			continue
		}
		return fmt.Sprintf("alice=%d bob=%d channel=%s", aliceHeight, bobHeight, ch.State), nil
	}
	return "", fmt.Errorf("no CHANNELD_NORMAL channel to cln-bob found on cln-alice (count=%d)", len(chResp.Channels))
}

func waitCLNHeight(ctx context.Context, client *http.Client, baseURL, runeToken, node string, minHeight int) (int, error) {
	deadline := time.Now().Add(15 * time.Second)
	var lastHeight int
	for {
		var info struct {
			Blockheight int    `json:"blockheight"`
			Network     string `json:"network"`
		}
		if err := clnREST(ctx, client, baseURL, runeToken, "getinfo", nil, &info); err != nil {
			return 0, fmt.Errorf("%s getinfo: %w", node, err)
		}
		if info.Network != "regtest" {
			return 0, fmt.Errorf("%s unexpected network=%q", node, info.Network)
		}
		lastHeight = info.Blockheight
		if info.Blockheight >= minHeight {
			return info.Blockheight, nil
		}
		if time.Now().After(deadline) {
			return 0, fmt.Errorf("%s blockheight=%d did not catch up to bitcoind height=%d", node, lastHeight, minHeight)
		}
		select {
		case <-ctx.Done():
			return 0, ctx.Err()
		case <-time.After(500 * time.Millisecond):
		}
	}
}

func checkCLNPayment(ctx context.Context, client *http.Client, env lab.Env) (string, error) {
	label := fmt.Sprintf("a21-verify-%d", time.Now().UnixNano())
	var inv struct {
		Bolt11      string `json:"bolt11"`
		PaymentHash string `json:"payment_hash"`
	}
	invReq := map[string]any{
		"amount_msat": 10000,
		"label":       label,
		"description": "area21 contract verification payment",
	}
	if err := clnREST(ctx, client, env.Endpoints.CLNBobREST, env.Credentials.CLNBobRune, "invoice", invReq, &inv); err != nil {
		return "", fmt.Errorf("cln-bob invoice: %w", err)
	}
	if inv.Bolt11 == "" {
		return "", fmt.Errorf("cln-bob returned empty bolt11")
	}

	var pay struct {
		Status          string `json:"status"`
		PaymentPreimage string `json:"payment_preimage"`
	}
	if err := clnREST(ctx, client, env.Endpoints.CLNAliceREST, env.Credentials.CLNAliceRune, "pay", map[string]any{"bolt11": inv.Bolt11}, &pay); err != nil {
		return "", fmt.Errorf("cln-alice pay: %w", err)
	}
	if pay.Status != "complete" || pay.PaymentPreimage == "" {
		return "", fmt.Errorf("payment did not settle: status=%q", pay.Status)
	}
	return fmt.Sprintf("settled 10000msat hash=%.12s", inv.PaymentHash), nil
}

func checkIngressRoute(ctx context.Context, client *http.Client, url, hostHeader string) (string, error) {
	// WHY: fast-starting pods can pass readiness before Traefik syncs the new Ingress/EndpointSlice.
	deadline := time.Now().Add(10 * time.Second)
	var lastErr error
	for {
		detail, err := checkRelayNIP11(ctx, client, url, hostHeader)
		if err == nil {
			return detail, nil
		}
		lastErr = err
		if time.Now().After(deadline) {
			return "", lastErr
		}
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case <-time.After(250 * time.Millisecond):
		}
	}
}

func checkRelayNIP11(ctx context.Context, client *http.Client, url, hostHeader string) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("Accept", "application/nostr+json")
	if hostHeader != "" {
		req.Host = hostHeader
	}
	resp, err := client.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(io.LimitReader(resp.Body, maxNIP11BodyBytes))
	if err != nil {
		return "", err
	}
	if resp.StatusCode/100 != 2 {
		return "", fmt.Errorf("status %d: %s", resp.StatusCode, bytes.TrimSpace(body))
	}
	var doc struct {
		Name          string `json:"name"`
		SupportedNIPs []int  `json:"supported_nips"`
	}
	if err := json.Unmarshal(body, &doc); err != nil {
		return "", fmt.Errorf("decode nip11 json: %w", err)
	}
	return fmt.Sprintf("name=%q nips=%v", doc.Name, doc.SupportedNIPs), nil
}

func checkRelayNIP01(ctx context.Context, wsURL string) (string, error) {
	dialer := websocket.Dialer{HandshakeTimeout: 10 * time.Second}
	conn, _, err := dialer.DialContext(ctx, wsURL, nil)
	if err != nil {
		return "", fmt.Errorf("connect %s: %w", wsURL, err)
	}
	defer conn.Close()
	_ = conn.SetReadDeadline(time.Now().Add(10 * time.Second))
	_ = conn.SetWriteDeadline(time.Now().Add(10 * time.Second))

	sk := nostr.GeneratePrivateKey()
	pk, err := nostr.GetPublicKey(sk)
	if err != nil {
		return "", err
	}
	ev := nostr.Event{
		PubKey:    pk,
		CreatedAt: nostr.Now(),
		Kind:      nostr.KindTextNote,
		Content:   "area21 nip01 contract check",
	}
	if err := ev.Sign(sk); err != nil {
		return "", err
	}
	if err := conn.WriteJSON([]any{"EVENT", ev}); err != nil {
		return "", fmt.Errorf("publish event: %w", err)
	}
	ok, msg, err := readOK(conn)
	if err != nil || !ok {
		return "", fmt.Errorf("publish event rejected: ok=%t msg=%q err=%v", ok, msg, err)
	}

	if err := conn.WriteJSON([]any{"REQ", "nip01-sub", nostr.Filter{IDs: []string{ev.ID}}}); err != nil {
		return "", fmt.Errorf("query event: %w", err)
	}
	got, err := readSubscribedEvent(conn, "nip01-sub")
	if err != nil {
		return "", fmt.Errorf("query event: %w", err)
	}
	if got.ID != ev.ID || got.Content != ev.Content {
		return "", fmt.Errorf("unexpected query result id=%q content=%q", got.ID, got.Content)
	}
	return fmt.Sprintf("published+queried id=%.12s", ev.ID), nil
}

func checkRelayNIP42(ctx context.Context, wsURL string) (string, error) {
	dialer := websocket.Dialer{HandshakeTimeout: 10 * time.Second}
	conn, _, err := dialer.DialContext(ctx, wsURL, nil)
	if err != nil {
		return "", fmt.Errorf("dial %s: %w", wsURL, err)
	}
	defer conn.Close()
	_ = conn.SetReadDeadline(time.Now().Add(10 * time.Second))

	var authFrame []json.RawMessage
	if err := conn.ReadJSON(&authFrame); err != nil || len(authFrame) < 2 {
		return "", fmt.Errorf("expected initial AUTH challenge: %w", err)
	}
	var verb, challenge string
	_ = json.Unmarshal(authFrame[0], &verb)
	_ = json.Unmarshal(authFrame[1], &challenge)
	if verb != "AUTH" || challenge == "" {
		return "", fmt.Errorf("expected AUTH challenge, got verb=%q", verb)
	}

	sk := nostr.GeneratePrivateKey()
	pk, err := nostr.GetPublicKey(sk)
	if err != nil {
		return "", err
	}
	note := nostr.Event{PubKey: pk, CreatedAt: nostr.Now(), Kind: nostr.KindTextNote, Content: "nip42 contract"}
	if err := note.Sign(sk); err != nil {
		return "", err
	}

	if err := conn.WriteJSON([]any{"EVENT", note}); err != nil {
		return "", err
	}
	ok, msg, err := readOK(conn)
	if err != nil || ok || !strings.HasPrefix(msg, "auth-required:") {
		return "", fmt.Errorf("expected auth-required EVENT rejection, got ok=%t msg=%q err=%v", ok, msg, err)
	}

	if err := conn.WriteJSON([]any{"REQ", "unauth-sub", nostr.Filter{IDs: []string{note.ID}}}); err != nil {
		return "", err
	}
	closedMsg, err := readClosed(conn, "unauth-sub")
	if err != nil || !strings.HasPrefix(closedMsg, "auth-required:") {
		return "", fmt.Errorf("expected auth-required REQ CLOSED, got msg=%q err=%v", closedMsg, err)
	}

	authEv := nostr.Event{
		PubKey:    pk,
		CreatedAt: nostr.Now(),
		Kind:      nostr.KindClientAuthentication,
		Tags:      nostr.Tags{{"relay", wsURL}, {"challenge", challenge}},
	}
	if err := authEv.Sign(sk); err != nil {
		return "", err
	}
	if err := conn.WriteJSON([]any{"AUTH", authEv}); err != nil {
		return "", err
	}
	ok, msg, err = readOK(conn)
	if err != nil || !ok {
		return "", fmt.Errorf("AUTH rejected: ok=%t msg=%q err=%v", ok, msg, err)
	}

	if err := conn.WriteJSON([]any{"EVENT", note}); err != nil {
		return "", err
	}
	ok, msg, err = readOK(conn)
	if err != nil || !ok {
		return "", fmt.Errorf("authenticated EVENT rejected: ok=%t msg=%q err=%v", ok, msg, err)
	}

	if err := conn.WriteJSON([]any{"REQ", "authed-sub", nostr.Filter{IDs: []string{note.ID}}}); err != nil {
		return "", err
	}
	got, err := readSubscribedEvent(conn, "authed-sub")
	if err != nil || got.ID != note.ID {
		return "", fmt.Errorf("authenticated REQ query failed: got=%q err=%v", got.ID, err)
	}
	return fmt.Sprintf("rejected-unauth-event+req + authed-roundtrip id=%.12s", note.ID), nil
}

func readOK(conn *websocket.Conn) (bool, string, error) {
	var frame []json.RawMessage
	if err := conn.ReadJSON(&frame); err != nil {
		return false, "", err
	}
	if len(frame) < 4 {
		return false, "", fmt.Errorf("short OK frame len=%d", len(frame))
	}
	var verb, msg string
	var accepted bool
	_ = json.Unmarshal(frame[0], &verb)
	_ = json.Unmarshal(frame[2], &accepted)
	_ = json.Unmarshal(frame[3], &msg)
	if verb != "OK" {
		return false, "", fmt.Errorf("expected OK frame, got %q", verb)
	}
	return accepted, msg, nil
}

func readClosed(conn *websocket.Conn, wantSub string) (string, error) {
	var frame []json.RawMessage
	if err := conn.ReadJSON(&frame); err != nil {
		return "", err
	}
	if len(frame) < 3 {
		return "", fmt.Errorf("short CLOSED frame len=%d", len(frame))
	}
	var verb, sub, msg string
	_ = json.Unmarshal(frame[0], &verb)
	_ = json.Unmarshal(frame[1], &sub)
	_ = json.Unmarshal(frame[2], &msg)
	if verb != "CLOSED" || sub != wantSub {
		return "", fmt.Errorf("expected CLOSED %q, got %q %q", wantSub, verb, sub)
	}
	return msg, nil
}

func readSubscribedEvent(conn *websocket.Conn, wantSub string) (nostr.Event, error) {
	var found nostr.Event
	for {
		var frame []json.RawMessage
		if err := conn.ReadJSON(&frame); err != nil {
			return nostr.Event{}, err
		}
		if len(frame) < 2 {
			return nostr.Event{}, fmt.Errorf("short subscription frame len=%d", len(frame))
		}
		var verb, sub string
		_ = json.Unmarshal(frame[0], &verb)
		_ = json.Unmarshal(frame[1], &sub)
		if sub != wantSub {
			continue
		}
		switch verb {
		case "EVENT":
			if len(frame) >= 3 {
				if err := json.Unmarshal(frame[2], &found); err != nil {
					return nostr.Event{}, err
				}
			}
		case "EOSE":
			if found.ID == "" {
				return nostr.Event{}, fmt.Errorf("received EOSE without matching event")
			}
			return found, nil
		case "CLOSED":
			return nostr.Event{}, fmt.Errorf("subscription closed unexpectedly")
		}
	}
}

func bitcoinRPC(ctx context.Context, client *http.Client, env lab.Env, method string, params []any, dst any) error {
	if params == nil {
		params = []any{}
	}
	payload, err := json.Marshal(map[string]any{
		"jsonrpc": "1.0",
		"id":      "area21",
		"method":  method,
		"params":  params,
	})
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, env.Endpoints.BitcoindRPC, bytes.NewReader(payload))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.SetBasicAuth(env.Credentials.BitcoindRPCUser, env.Credentials.BitcoindRPCPass)

	resp, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("bitcoind rpc %s: %w", method, err)
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return err
	}
	if resp.StatusCode/100 != 2 {
		return fmt.Errorf("bitcoind rpc %s status %d: %s", method, resp.StatusCode, bytes.TrimSpace(body))
	}
	var rpcResp struct {
		Result json.RawMessage `json:"result"`
		Error  *struct {
			Code    int    `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := json.Unmarshal(body, &rpcResp); err != nil {
		return fmt.Errorf("decode bitcoind rpc %s: %w", method, err)
	}
	if rpcResp.Error != nil {
		return fmt.Errorf("bitcoind rpc %s (%d): %s", method, rpcResp.Error.Code, rpcResp.Error.Message)
	}
	if dst != nil {
		if err := json.Unmarshal(rpcResp.Result, dst); err != nil {
			return fmt.Errorf("decode bitcoind rpc %s result: %w", method, err)
		}
	}
	return nil
}

func clnREST(ctx context.Context, client *http.Client, baseURL, runeToken, method string, params map[string]any, dst any) error {
	if params == nil {
		params = map[string]any{}
	}
	payload, err := json.Marshal(params)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(baseURL, "/")+"/v1/"+method, bytes.NewReader(payload))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Rune", runeToken)

	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return err
	}
	if resp.StatusCode/100 != 2 {
		return fmt.Errorf("status %d: %s", resp.StatusCode, bytes.TrimSpace(body))
	}
	if dst != nil {
		if err := json.Unmarshal(body, dst); err != nil {
			return fmt.Errorf("decode clnrest %s: %w", method, err)
		}
	}
	return nil
}
