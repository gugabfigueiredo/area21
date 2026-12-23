package verify

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"fiatjaf.com/nostr"
	"github.com/gorilla/websocket"
	"github.com/gugabfigueiredo/area21/internal/nostrwire"
	"github.com/gugabfigueiredo/area21/lab"
)

const (
	zapAmountMsat      = int64(21000)
	zapReceiptDeadline = 20 * time.Second
	zapQuietWait       = 1500 * time.Millisecond
)

type lnurlPayParams struct {
	Callback    string `json:"callback"`
	MinSendable int64  `json:"minSendable"`
	MaxSendable int64  `json:"maxSendable"`
	Metadata    string `json:"metadata"`
	Tag         string `json:"tag"`
	AllowsNostr bool   `json:"allowsNostr"`
	NostrPubKey string `json:"nostrPubkey"`
	Status      string `json:"status"`
	Reason      string `json:"reason"`
}

type decodedInvoice struct {
	Hash            string `json:"payment_hash"`
	DescriptionHash string `json:"description_hash"`
	AmountMsat      int64  `json:"amount_msat"`
}

type paidZap struct {
	request  nostr.Event
	raw      string
	bolt11   string
	preimage string
	paidAt   int64
	signer   string
}

func zapCheck(client *http.Client, env lab.Env, minHeight *int) contractCheck {
	return contractCheck{seam: "lnurl<->nostr", name: "nip57-zap-receipt", variant: string(env.Relay), run: needsTip(minHeight, func(ctx context.Context) (string, []MetricSample, error) {
		return checkZap(ctx, client, env)
	})}
}

func checkZap(ctx context.Context, client *http.Client, env lab.Env) (string, []MetricSample, error) {
	params, err := fetchPayParams(ctx, client, env)
	if err != nil {
		return "", nil, err
	}
	if err := checkPlainInvoice(ctx, client, env, params); err != nil {
		return "", nil, fmt.Errorf("lnurl-pay without a zap: %w", err)
	}
	if err := checkZapRefusals(ctx, client, lab.RelayURL(string(env.Relay)), params); err != nil {
		return "", nil, err
	}
	request, err := newZapRequest(lab.RelayURL(string(env.Relay)), nil)
	if err != nil {
		return "", nil, err
	}
	zap, settle, err := payZap(ctx, client, env, params, request)
	if err != nil {
		return "", nil, err
	}
	start := time.Now()
	receipt, err := waitZapReceipt(ctx, env.Endpoints.NostrRelayWS, request, zapReceiptDeadline)
	if err != nil {
		return "", nil, err
	}
	delivery := time.Since(start)
	if err := checkZapReceipt(receipt, zap); err != nil {
		return "", nil, fmt.Errorf("zap receipt %.12s: %w", receipt.ID.Hex(), err)
	}
	if err := requireSingleReceipt(ctx, env.Endpoints.NostrRelayWS, request); err != nil {
		return "", nil, err
	}
	relay := string(env.Relay)
	samples := []MetricSample{
		{Component: "zap", Variant: relay, Name: "area21_zap_settle_seconds", Help: "Time for cln-alice to pay a zap invoice.", Value: settle.Seconds()},
		{Component: "zap", Variant: relay, Name: "area21_zap_receipt_seconds", Help: "Time from a paid zap invoice to its receipt on the relay.", Value: delivery.Seconds()},
	}
	return fmt.Sprintf("receipt=%.12s amount_msat=%d signature+preimage verified, forged and malformed requests refused", receipt.ID.Hex(), zapAmountMsat), samples, nil
}

func fetchPayParams(ctx context.Context, client *http.Client, env lab.Env) (lnurlPayParams, error) {
	var p lnurlPayParams
	if err := getJSON(ctx, client, env.Endpoints.ZapHTTP+"/.well-known/lnurlp/"+lab.ZapUser, &p); err != nil {
		return lnurlPayParams{}, fmt.Errorf("lnurl-pay parameters: %w", err)
	}
	switch {
	case p.Status == "ERROR":
		return lnurlPayParams{}, fmt.Errorf("lnurl-pay parameters refused: %s", p.Reason)
	case p.Tag != "payRequest":
		return lnurlPayParams{}, fmt.Errorf("lnurl-pay tag is %q, want payRequest", p.Tag)
	case !p.AllowsNostr || p.NostrPubKey != env.Credentials.ZapNostrPubKey:
		return lnurlPayParams{}, fmt.Errorf("zap service does not announce its receipt key: allowsNostr=%t nostrPubkey=%q", p.AllowsNostr, p.NostrPubKey)
	case p.MinSendable < 1 || p.MinSendable > zapAmountMsat || p.MaxSendable < zapAmountMsat:
		return lnurlPayParams{}, fmt.Errorf("lnurl-pay limits %d-%d msat exclude %d", p.MinSendable, p.MaxSendable, zapAmountMsat)
	}
	var metadata [][]any
	if err := json.Unmarshal([]byte(p.Metadata), &metadata); err != nil {
		return lnurlPayParams{}, fmt.Errorf("decode lnurl-pay metadata: %w", err)
	}
	texts := 0
	for _, entry := range metadata {
		if len(entry) == 2 && entry[0] == "text/plain" {
			texts++
		}
	}
	if texts != 1 {
		return lnurlPayParams{}, fmt.Errorf("lnurl-pay metadata has %d text/plain entries, want 1", texts)
	}
	return p, nil
}

func checkPlainInvoice(ctx context.Context, client *http.Client, env lab.Env, params lnurlPayParams) error {
	bolt11, err := requestInvoice(ctx, client, params, zapAmountMsat, "")
	if err != nil {
		return err
	}
	_, err = decodeInvoice(ctx, client, env, bolt11, params.Metadata)
	return err
}

type badZapRequest struct {
	name    string
	request nostr.Event
	amount  int64
}

func badZapRequests(relayURL string) ([]badZapRequest, error) {
	valid, err := newZapRequest(relayURL, nil)
	if err != nil {
		return nil, err
	}
	staleID := valid
	staleID.Content = "changed after signing"
	foreignSignature := staleID
	foreignSignature.ID = nostrwire.EventID(foreignSignature)
	bad := []badZapRequest{
		{name: "content changed after signing", request: staleID, amount: zapAmountMsat},
		{name: "a signature for other content", request: foreignSignature, amount: zapAmountMsat},
		{name: "another amount", request: valid, amount: zapAmountMsat + 1000},
	}
	add := func(tag ...string) func(nostr.Tags) nostr.Tags {
		return func(tags nostr.Tags) nostr.Tags { return append(tags, tag) }
	}
	for _, tc := range []struct {
		name   string
		change func(nostr.Tags) nostr.Tags
	}{
		{name: "no tags", change: func(nostr.Tags) nostr.Tags { return nostr.Tags{} }},
		{name: "two recipients", change: add("p", valid.PubKey.Hex())},
		{name: "two notes", change: add("e", valid.ID.Hex())},
		{name: "a foreign P tag", change: add("P", valid.PubKey.Hex())},
		{name: "a malformed address", change: func(tags nostr.Tags) nostr.Tags {
			return append(slices.DeleteFunc(tags, func(tag nostr.Tag) bool { return tag[0] == "a" }), nostr.Tag{"a", "area21"})
		}},
	} {
		request, err := newZapRequest(relayURL, tc.change)
		if err != nil {
			return nil, err
		}
		bad = append(bad, badZapRequest{name: tc.name, request: request, amount: zapAmountMsat})
	}
	return bad, nil
}

func checkZapRefusals(ctx context.Context, client *http.Client, relayURL string, params lnurlPayParams) error {
	bad, err := badZapRequests(relayURL)
	if err != nil {
		return err
	}
	for _, tc := range bad {
		raw, err := json.Marshal(tc.request)
		if err != nil {
			return err
		}
		_, err = requestInvoice(ctx, client, params, tc.amount, string(raw))
		if err == nil {
			return fmt.Errorf("zap service gave an invoice for a zap request with %s", tc.name)
		}
		if !errors.Is(err, errLNURLRefused) {
			return fmt.Errorf("zap request with %s: %w", tc.name, err)
		}
	}
	return nil
}

func payZap(ctx context.Context, client *http.Client, env lab.Env, params lnurlPayParams, request nostr.Event) (paidZap, time.Duration, error) {
	raw, err := json.Marshal(request)
	if err != nil {
		return paidZap{}, 0, err
	}
	bolt11, err := requestInvoice(ctx, client, params, zapAmountMsat, string(raw))
	if err != nil {
		return paidZap{}, 0, fmt.Errorf("zap invoice: %w", err)
	}
	inv, err := decodeInvoice(ctx, client, env, bolt11, string(raw))
	if err != nil {
		return paidZap{}, 0, fmt.Errorf("zap invoice: %w", err)
	}
	if err := requireNoEarlyReceipt(ctx, env.Endpoints.NostrRelayWS, request); err != nil {
		return paidZap{}, 0, err
	}

	var pay struct {
		Status   string `json:"status"`
		Preimage string `json:"payment_preimage"`
	}
	start := time.Now()
	payReq := map[string]any{"bolt11": bolt11, "description": string(raw), "retry_for": payRetrySeconds}
	if err := clnREST(ctx, client, env.Endpoints.CLNAliceREST, env.Credentials.CLNAliceRune, "pay", payReq, &pay); err != nil {
		return paidZap{}, 0, fmt.Errorf("cln-alice pay: %w", err)
	}
	took := time.Since(start)
	if pay.Status != "complete" {
		return paidZap{}, 0, fmt.Errorf("zap payment did not settle: status=%q", pay.Status)
	}
	if err := verifyPreimage(pay.Preimage, inv.Hash); err != nil {
		return paidZap{}, 0, err
	}
	paidAt, err := invoicePaidAt(ctx, env, inv.Hash)
	if err != nil {
		return paidZap{}, 0, err
	}
	return paidZap{request: request, raw: string(raw), bolt11: bolt11, preimage: pay.Preimage, paidAt: paidAt, signer: params.NostrPubKey}, took, nil
}

func invoicePaidAt(ctx context.Context, env lab.Env, hash string) (int64, error) {
	lnd, err := lndClient(env)
	if err != nil {
		return 0, err
	}
	if err := waitLNDInvoiceSettled(ctx, lnd, env, hash); err != nil {
		return 0, err
	}
	var inv struct {
		SettleDate int64 `json:"settle_date,string"`
	}
	if err := lndREST(ctx, lnd, env, http.MethodGet, "/v1/invoice/"+hash, nil, &inv); err != nil {
		return 0, err
	}
	return inv.SettleDate, nil
}

func requireNoEarlyReceipt(ctx context.Context, wsURL string, request nostr.Event) error {
	receipts, err := receiptsAfterPause(ctx, wsURL, request)
	if err != nil {
		return err
	}
	if len(receipts) > 0 {
		return errors.New("a zap receipt was published before the invoice was paid")
	}
	return nil
}

func requireSingleReceipt(ctx context.Context, wsURL string, request nostr.Event) error {
	receipts, err := receiptsAfterPause(ctx, wsURL, request)
	if err != nil {
		return err
	}
	if len(receipts) != 1 {
		return fmt.Errorf("relay holds %d receipts for one zap", len(receipts))
	}
	return nil
}

func receiptsAfterPause(ctx context.Context, wsURL string, request nostr.Event) ([]nostr.Event, error) {
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-time.After(zapQuietWait):
	}
	return pollZapReceipts(ctx, wsURL, request, zapQuietWait, 0)
}

func waitZapReceipt(ctx context.Context, wsURL string, request nostr.Event, within time.Duration) (nostr.Event, error) {
	receipts, err := pollZapReceipts(ctx, wsURL, request, within, 1)
	if err != nil {
		return nostr.Event{}, err
	}
	switch len(receipts) {
	case 0:
		return nostr.Event{}, fmt.Errorf("no zap receipt reached the relay within %s of the payment", within)
	case 1:
		return receipts[0], nil
	default:
		return nostr.Event{}, fmt.Errorf("relay holds %d receipts for one zap", len(receipts))
	}
}

func pollZapReceipts(ctx context.Context, wsURL string, request nostr.Event, within time.Duration, atLeast int) ([]nostr.Event, error) {
	deadline := time.Now().Add(within)
	for {
		receipts, err := findZapReceipts(ctx, wsURL, request)
		if err == nil && len(receipts) >= atLeast {
			return receipts, nil
		}
		if time.Now().After(deadline) {
			return nil, err
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(200 * time.Millisecond):
		}
	}
}

// WHY: receipt rules are NIP-57 Appendix E and F https://github.com/nostr-protocol/nips/blob/master/57.md
func checkZapReceipt(receipt nostr.Event, zap paidZap) error {
	if !nostrwire.Verify(receipt) {
		return errors.New("signature is not valid")
	}
	if receipt.PubKey.Hex() != zap.signer {
		return fmt.Errorf("signed by %q, not by the announced key %q", receipt.PubKey.Hex(), zap.signer)
	}
	if int64(receipt.CreatedAt) != zap.paidAt {
		return fmt.Errorf("created_at is %d, but the invoice was paid at %d", receipt.CreatedAt, zap.paidAt)
	}
	if receipt.Content != "" {
		return fmt.Errorf("content is not empty: %q", receipt.Content)
	}
	for _, want := range []nostr.Tag{
		{"p", zap.request.Tags.Find("p")[1]},
		{"e", zap.request.Tags.Find("e")[1]},
		{"a", zap.request.Tags.Find("a")[1]},
		{"P", zap.request.PubKey.Hex()},
		{"bolt11", zap.bolt11},
		{"description", zap.raw},
		{"preimage", zap.preimage},
	} {
		var values []string
		for tag := range receipt.Tags.FindAll(want[0]) {
			values = append(values, tag[1])
		}
		if len(values) != 1 || values[0] != want[1] {
			return fmt.Errorf("%s tag is %q, want %q", want[0], values, want[1])
		}
	}
	return nil
}

func newZapRequest(relayURL string, change func(nostr.Tags) nostr.Tags) (nostr.Event, error) {
	recipient := nostr.Generate().Public().Hex()
	note := sha256.Sum256([]byte(recipient))
	request := nostr.Event{
		Kind:      nostr.KindZapRequest,
		CreatedAt: nostr.Now(),
		Content:   "+1 area21 zap <3 & \"quotes\" ;)",
		Tags: nostr.Tags{
			{"relays", relayURL},
			{"amount", strconv.FormatInt(zapAmountMsat, 10)},
			{"p", recipient},
			{"e", hex.EncodeToString(note[:])},
			{"a", "30023:" + recipient + ":area21"},
		},
	}
	if change != nil {
		request.Tags = change(request.Tags)
	}
	if err := nostrwire.Sign(&request, nostr.Generate()); err != nil {
		return nostr.Event{}, fmt.Errorf("sign zap request: %w", err)
	}
	return request, nil
}

var errLNURLRefused = errors.New("lnurl callback refused")

func requestInvoice(ctx context.Context, client *http.Client, params lnurlPayParams, amount int64, zapRequest string) (string, error) {
	callback, err := url.Parse(params.Callback)
	if err != nil {
		return "", fmt.Errorf("lnurl callback: %w", err)
	}
	query := callback.Query()
	query.Set("amount", strconv.FormatInt(amount, 10))
	if zapRequest != "" {
		query.Set("nostr", zapRequest)
	}
	// WHY: NIP-57 clients encode with encodeURI, which leaves ";" and "+" as they are https://github.com/nostr-protocol/nips/blob/master/57.md
	callback.RawQuery = strings.NewReplacer("+", "%20", "%3B", ";", "%2B", "+").Replace(query.Encode())
	var resp struct {
		Status string `json:"status"`
		Reason string `json:"reason"`
		PR     string `json:"pr"`
	}
	if err := getJSON(ctx, client, callback.String(), &resp); err != nil {
		return "", fmt.Errorf("lnurl callback: %w", err)
	}
	if resp.Status == "ERROR" && resp.PR == "" {
		return "", fmt.Errorf("%w: %s", errLNURLRefused, resp.Reason)
	}
	if resp.PR == "" {
		return "", errors.New("lnurl callback returned no invoice")
	}
	return resp.PR, nil
}

func decodeInvoice(ctx context.Context, client *http.Client, env lab.Env, bolt11, description string) (decodedInvoice, error) {
	var inv decodedInvoice
	if err := clnREST(ctx, client, env.Endpoints.CLNAliceREST, env.Credentials.CLNAliceRune, "decode", map[string]any{"string": bolt11}, &inv); err != nil {
		return decodedInvoice{}, fmt.Errorf("cln-alice decode: %w", err)
	}
	if inv.AmountMsat != zapAmountMsat {
		return decodedInvoice{}, fmt.Errorf("invoice asks for %d msat, want %d", inv.AmountMsat, zapAmountMsat)
	}
	if sum := sha256.Sum256([]byte(description)); inv.DescriptionHash != hex.EncodeToString(sum[:]) {
		return decodedInvoice{}, fmt.Errorf("invoice description hash %q does not commit to what was requested", inv.DescriptionHash)
	}
	return inv, nil
}

func getJSON(ctx context.Context, client *http.Client, target string, dst any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return err
	}
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return err
	}
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("status %d: %.200s", resp.StatusCode, body)
	}
	if err := json.Unmarshal(body, dst); err != nil {
		return fmt.Errorf("decode response: %w", err)
	}
	return nil
}

func findZapReceipts(ctx context.Context, wsURL string, request nostr.Event) ([]nostr.Event, error) {
	const sub = "zap-receipts"
	dialer := websocket.Dialer{HandshakeTimeout: 10 * time.Second}
	conn, _, err := dialer.DialContext(ctx, wsURL, nil)
	if err != nil {
		return nil, fmt.Errorf("connect %s: %w", wsURL, err)
	}
	defer conn.Close()
	_ = conn.SetReadDeadline(time.Now().Add(10 * time.Second))
	_ = conn.SetWriteDeadline(time.Now().Add(10 * time.Second))
	filter := nostr.Filter{Kinds: []nostr.Kind{nostr.KindZap}, Tags: nostr.TagMap{"p": {request.Tags.Find("p")[1]}}}
	if err := conn.WriteJSON([]any{"REQ", sub, filter}); err != nil {
		return nil, fmt.Errorf("query zap receipts: %w", err)
	}
	var receipts []nostr.Event
	for {
		var frame []json.RawMessage
		if err := conn.ReadJSON(&frame); err != nil {
			return nil, fmt.Errorf("query zap receipts: %w", err)
		}
		if len(frame) < 2 {
			return nil, fmt.Errorf("query zap receipts: short frame len=%d", len(frame))
		}
		var verb string
		_ = json.Unmarshal(frame[0], &verb)
		switch {
		case verb == "EVENT" && len(frame) == 3:
			ev, err := nostrwire.DecodeEvent(frame[2])
			if err != nil {
				return nil, fmt.Errorf("decode zap receipt: %w", err)
			}
			receipts = append(receipts, ev)
		case verb == "EOSE":
			return receipts, nil
		case verb == "CLOSED":
			return nil, errors.New("query zap receipts: relay closed the subscription")
		}
	}
}
