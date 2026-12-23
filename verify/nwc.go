package verify

import (
	"cmp"
	"context"
	"crypto/aes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"fiatjaf.com/nostr"
	"fiatjaf.com/nostr/nip04"
	"fiatjaf.com/nostr/nip44"
	"github.com/gorilla/websocket"
	"github.com/gugabfigueiredo/area21/internal/nostrwire"
	"github.com/gugabfigueiredo/area21/lab"
)

const (
	nwcScheme       = "nostr+walletconnect"
	nwcPaySat       = 21
	nwcOverSpendSat = lab.WalletBudgetSat - nwcPaySat + 11
	nwcReceiveSat   = 5
	nwcSubscription = "area21-nwc"
	nwcRelayWait    = 10 * time.Second
)

var defaultNWCWaits = nwcWaits{info: 20 * time.Second, reply: 30 * time.Second, silence: 5 * time.Second, settle: 10 * time.Second}

var errNWCSilence = errors.New("wallet did not answer")

type nwcWaits struct {
	info    time.Duration
	reply   time.Duration
	silence time.Duration
	settle  time.Duration
}

type nwcConnection struct {
	waits     nwcWaits
	wallet    nostr.PubKey
	secret    nostr.SecretKey
	client    nostr.PubKey
	relayURL  string
	encrypted string
}

type nwcReply struct {
	ResultType string          `json:"result_type"`
	Error      *nwcError       `json:"error"`
	Result     json.RawMessage `json:"result"`
}

type nwcError struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

type nwcInvoice struct {
	Label  string
	Bolt11 string `json:"bolt11"`
	Hash   string `json:"payment_hash"`
}

func nwcVariant(env lab.Env) string {
	return string(env.Wallet) + "/" + string(env.Relay)
}

func nwcCheck(client *http.Client, env lab.Env, minHeight *int) contractCheck {
	return contractCheck{seam: "nwc", name: "nip47-pay-invoice", variant: nwcVariant(env), run: needsTip(minHeight, func(ctx context.Context) (string, []MetricSample, error) {
		return checkNWC(ctx, client, env, defaultNWCWaits)
	})}
}

func checkNWC(ctx context.Context, client *http.Client, env lab.Env, waits nwcWaits) (string, []MetricSample, error) {
	payer, err := openNWC(ctx, env, env.Credentials.WalletPayerURI, waits)
	if err != nil {
		return "", nil, fmt.Errorf("payer connection: %w", err)
	}
	reader, err := openNWC(ctx, env, env.Credentials.WalletReaderURI, waits)
	if err != nil {
		return "", nil, fmt.Errorf("reader connection: %w", err)
	}
	if err := checkNWCMethods(ctx, payer, reader); err != nil {
		return "", nil, err
	}
	settle, err := payOverNWC(ctx, client, env, payer)
	if err != nil {
		return "", nil, err
	}
	if err := receiveOverNWC(ctx, client, env, payer); err != nil {
		return "", nil, err
	}
	if err := checkNWCRefusals(ctx, client, env, payer, reader); err != nil {
		return "", nil, err
	}
	samples := []MetricSample{
		{Component: "wallet", Variant: nwcVariant(env), Name: "area21_nwc_pay_seconds", Help: "Time from a Nostr Wallet Connect payment request to its answer.", Value: settle.Seconds()},
	}
	return fmt.Sprintf("paid %d sat over %s, received %d sat, preimage verified, unauthorized payments refused", nwcPaySat, payer.encrypted, nwcReceiveSat), samples, nil
}

func openNWC(ctx context.Context, env lab.Env, connection string, waits nwcWaits) (nwcConnection, error) {
	c, err := parseNWC(connection)
	if err != nil {
		return nwcConnection{}, err
	}
	if want := lab.RelayURL(string(env.Relay)); c.relayURL != want {
		return nwcConnection{}, fmt.Errorf("wallet uses relay %q, want %q", c.relayURL, want)
	}
	c.relayURL, c.waits = env.Endpoints.NostrRelayWS, waits
	c.encrypted, err = waitNWCInfo(ctx, c)
	if err != nil {
		return nwcConnection{}, err
	}
	return c, nil
}

// WHY: the URI format is in NIP-47 https://github.com/nostr-protocol/nips/blob/master/47.md
func parseNWC(connection string) (nwcConnection, error) {
	u, err := url.Parse(connection)
	if err != nil {
		return nwcConnection{}, errors.New("not a valid URI")
	}
	if u.Scheme != nwcScheme {
		return nwcConnection{}, fmt.Errorf("scheme is %q, want %s", u.Scheme, nwcScheme)
	}
	wallet, err := nostr.PubKeyFromHex(u.Host)
	if err != nil || wallet.Hex() != u.Host {
		return nwcConnection{}, fmt.Errorf("wallet key %q is not valid", u.Host)
	}
	// WHY: the library pads a short secret with zeros, and NIP-47 asks for 32 bytes https://github.com/nostr-protocol/nips/blob/master/47.md
	secret, err := nostr.SecretKeyFromHex(u.Query().Get("secret"))
	if err != nil || secret.Hex() != u.Query().Get("secret") {
		return nwcConnection{}, errors.New("secret is not a 32-byte hex key")
	}
	return nwcConnection{wallet: wallet, secret: secret, client: secret.Public(), relayURL: u.Query().Get("relay")}, nil
}

func waitNWCInfo(ctx context.Context, c nwcConnection) (string, error) {
	filter := nostr.Filter{Kinds: []nostr.Kind{nostr.KindNWCWalletInfo}, Authors: []nostr.PubKey{c.wallet}}
	deadline := time.Now().Add(c.waits.info)
	for {
		info, err := queryLatest(ctx, c.relayURL, filter)
		if err == nil {
			if err := checkNWCInfo(info, c.wallet); err != nil {
				return "", err
			}
			return nwcEncryption(info)
		}
		if time.Now().After(deadline) {
			return "", fmt.Errorf("wallet info: %w", err)
		}
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case <-time.After(300 * time.Millisecond):
		}
	}
}

func checkNWCInfo(info nostr.Event, wallet nostr.PubKey) error {
	if info.Kind != nostr.KindNWCWalletInfo {
		return fmt.Errorf("wallet info has kind %d, want %d", info.Kind, nostr.KindNWCWalletInfo)
	}
	if info.PubKey != wallet {
		return fmt.Errorf("wallet info is signed by %q, not by the wallet", info.PubKey.Hex())
	}
	if !signedAsIs(info) {
		return errors.New("wallet info signature is not valid")
	}
	return nil
}

func signedAsIs(ev nostr.Event) bool {
	return nostrwire.Verify(ev)
}

func queryLatest(ctx context.Context, relayURL string, filter nostr.Filter) (nostr.Event, error) {
	conn, hangUp, err := dialRelay(ctx, relayURL)
	if err != nil {
		return nostr.Event{}, err
	}
	defer hangUp()
	events, err := subscribeNWC(conn, filter)
	if err != nil {
		return nostr.Event{}, err
	}
	if len(events) == 0 {
		return nostr.Event{}, errors.New("not on the relay")
	}
	return slices.MaxFunc(events, func(a, b nostr.Event) int { return cmp.Compare(a.CreatedAt, b.CreatedAt) }), nil
}

func dialRelay(ctx context.Context, relayURL string) (*websocket.Conn, func(), error) {
	dialer := websocket.Dialer{HandshakeTimeout: nwcRelayWait}
	conn, _, err := dialer.DialContext(ctx, relayURL, nil)
	if err != nil {
		return nil, nil, fmt.Errorf("connect %s: %w", relayURL, err)
	}
	stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
	_ = conn.SetReadDeadline(time.Now().Add(nwcRelayWait))
	_ = conn.SetWriteDeadline(time.Now().Add(nwcRelayWait))
	return conn, func() { stop(); _ = conn.Close() }, nil
}

func subscribeNWC(conn *websocket.Conn, filter nostr.Filter) ([]nostr.Event, error) {
	if err := conn.WriteJSON([]any{"REQ", nwcSubscription, filter}); err != nil {
		return nil, fmt.Errorf("subscribe: %w", err)
	}
	var stored []nostr.Event
	for {
		frame, err := readRelayFrame(conn)
		if err != nil {
			return nil, fmt.Errorf("subscribe: %w", err)
		}
		if frame.event != nil {
			stored = append(stored, *frame.event)
		}
		if frame.verb == "EOSE" {
			return stored, nil
		}
	}
}

type relayFrame struct {
	verb     string
	event    *nostr.Event
	okID     string
	accepted bool
	reason   string
}

func readRelayFrame(conn *websocket.Conn) (relayFrame, error) {
	var raw []json.RawMessage
	if err := conn.ReadJSON(&raw); err != nil {
		return relayFrame{}, err
	}
	fields := func(dst ...any) error {
		if len(raw) < len(dst) {
			return fmt.Errorf("short relay message: %d fields", len(raw))
		}
		for i, d := range dst {
			if err := json.Unmarshal(raw[i], d); err != nil {
				return fmt.Errorf("decode relay message: %w", err)
			}
		}
		return nil
	}
	var f relayFrame
	if err := fields(&f.verb); err != nil {
		return relayFrame{}, err
	}
	var sub string
	switch f.verb {
	case "EVENT":
		var sent json.RawMessage
		if err := fields(&f.verb, &sub, &sent); err != nil {
			return relayFrame{}, err
		}
		ev, err := nostrwire.DecodeEvent(sent)
		if err != nil {
			return relayFrame{}, fmt.Errorf("decode relay message: %w", err)
		}
		f.event = &ev
		return f, nil
	case "OK":
		return f, fields(&f.verb, &f.okID, &f.accepted, &f.reason)
	case "CLOSED":
		if err := fields(&f.verb, &sub, &f.reason); err != nil {
			return relayFrame{}, err
		}
		return relayFrame{}, fmt.Errorf("relay closed the subscription: %s", f.reason)
	}
	return f, nil
}

func nwcEncryption(info nostr.Event) (string, error) {
	if !slices.Contains(strings.Fields(info.Content), "pay_invoice") && !slices.Contains(strings.Fields(info.Content), "get_info") {
		return "", fmt.Errorf("wallet info announces no usable method: %q", info.Content)
	}
	// WHY: a wallet that announces no encryption speaks NIP-04 https://github.com/nostr-protocol/nips/blob/master/47.md
	tag := info.Tags.Find("encryption")
	if tag == nil {
		return "nip04", nil
	}
	modes := strings.Fields(tag[1])
	for _, mode := range []string{"nip44_v2", "nip04"} {
		if slices.Contains(modes, mode) {
			return mode, nil
		}
	}
	return "", fmt.Errorf("wallet announces no known encryption: %q", tag[1])
}

func checkNWCMethods(ctx context.Context, payer, reader nwcConnection) error {
	for _, tc := range []struct {
		name string
		conn nwcConnection
		pays bool
	}{{"payer", payer, true}, {"reader", reader, false}} {
		var info struct {
			Network string   `json:"network"`
			Methods []string `json:"methods"`
		}
		if err := tc.conn.call(ctx, "get_info", map[string]any{}, &info); err != nil {
			return fmt.Errorf("%s: %w", tc.name, err)
		}
		if info.Network != "regtest" {
			return fmt.Errorf("%s: wallet is on network %q, want regtest", tc.name, info.Network)
		}
		if slices.Contains(info.Methods, "pay_invoice") != tc.pays {
			return fmt.Errorf("%s: wallet offers %q, want pay_invoice offered: %t", tc.name, info.Methods, tc.pays)
		}
	}
	return nil
}

func payOverNWC(ctx context.Context, client *http.Client, env lab.Env, payer nwcConnection) (time.Duration, error) {
	inv, err := newNWCInvoice(ctx, client, env, nwcPaySat)
	if err != nil {
		return 0, err
	}
	var paid struct {
		Preimage string `json:"preimage"`
	}
	start := time.Now()
	if err := payer.call(ctx, "pay_invoice", map[string]any{"invoice": inv.Bolt11}, &paid); err != nil {
		return 0, err
	}
	took := time.Since(start)
	if err := verifyPreimage(paid.Preimage, inv.Hash); err != nil {
		return 0, err
	}
	status, received, err := invoiceStatus(ctx, client, env, inv)
	if err != nil {
		return 0, err
	}
	if status != "paid" || received != nwcPaySat*1000 {
		return 0, fmt.Errorf("cln-alice did not receive the payment: status=%q received_msat=%d", status, received)
	}
	return took, nil
}

func receiveOverNWC(ctx context.Context, client *http.Client, env lab.Env, payer nwcConnection) error {
	var made struct {
		Invoice string `json:"invoice"`
		Hash    string `json:"payment_hash"`
	}
	if err := payer.call(ctx, "make_invoice", map[string]any{"amount": nwcReceiveSat * 1000, "description": "area21"}, &made); err != nil {
		return err
	}
	var inv decodedInvoice
	if err := clnREST(ctx, client, env.Endpoints.CLNAliceREST, env.Credentials.CLNAliceRune, "decode", map[string]any{"string": made.Invoice}, &inv); err != nil {
		return fmt.Errorf("cln-alice decode: %w", err)
	}
	if inv.AmountMsat != nwcReceiveSat*1000 || inv.Hash != made.Hash {
		return fmt.Errorf("wallet invoice asks for %d msat with hash %.12q, want %d with %.12q", inv.AmountMsat, inv.Hash, nwcReceiveSat*1000, made.Hash)
	}
	var pay struct {
		Status   string `json:"status"`
		Preimage string `json:"payment_preimage"`
	}
	payReq := map[string]any{"bolt11": made.Invoice, "retry_for": payRetrySeconds}
	if err := clnREST(ctx, client, env.Endpoints.CLNAliceREST, env.Credentials.CLNAliceRune, "pay", payReq, &pay); err != nil {
		return fmt.Errorf("cln-alice pay: %w", err)
	}
	if pay.Status != "complete" {
		return fmt.Errorf("wallet invoice did not settle: status=%q", pay.Status)
	}
	if err := verifyPreimage(pay.Preimage, made.Hash); err != nil {
		return err
	}
	return waitNWCSettled(ctx, payer, made.Hash)
}

func waitNWCSettled(ctx context.Context, payer nwcConnection, hash string) error {
	deadline := time.Now().Add(payer.waits.settle)
	for {
		var found struct {
			State     string `json:"state"`
			SettledAt int64  `json:"settled_at"`
			Amount    int64  `json:"amount"`
		}
		if err := payer.call(ctx, "lookup_invoice", map[string]any{"payment_hash": hash}, &found); err != nil {
			return err
		}
		// WHY: state is optional, settled_at is not once the invoice is paid https://github.com/nostr-protocol/nips/blob/master/47.md
		if (found.State == "settled" || found.State == "") && found.SettledAt > 0 && found.Amount == nwcReceiveSat*1000 {
			return nil
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("wallet does not report its paid invoice as settled: state=%q settled_at=%d amount=%d", found.State, found.SettledAt, found.Amount)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(300 * time.Millisecond):
		}
	}
}

func checkNWCRefusals(ctx context.Context, client *http.Client, env lab.Env, payer, reader nwcConnection) error {
	stranger := payer
	stranger.secret = nostr.Generate()
	stranger.client = stranger.secret.Public()
	cases := []struct {
		name      string
		conn      nwcConnection
		sat       int
		codes     []string
		mayIgnore bool
		wait      time.Duration
	}{
		{name: "over the budget", conn: payer, sat: nwcOverSpendSat, codes: []string{"QUOTA_EXCEEDED"}, wait: payer.waits.reply},
		{name: "from a connection that may not pay", conn: reader, sat: 1, codes: []string{"RESTRICTED"}, wait: payer.waits.reply},
		{name: "from an unknown key", conn: stranger, sat: 1, codes: []string{"UNAUTHORIZED", "RESTRICTED"}, mayIgnore: true, wait: payer.waits.silence},
	}
	invoices := make([]nwcInvoice, len(cases))
	for i, tc := range cases {
		var err error
		if invoices[i], err = newNWCInvoice(ctx, client, env, tc.sat); err != nil {
			return err
		}
		reply, err := tc.conn.request(ctx, "pay_invoice", map[string]any{"invoice": invoices[i].Bolt11}, tc.wait)
		if tc.mayIgnore && errors.Is(err, errNWCSilence) {
			continue
		}
		if err != nil {
			return fmt.Errorf("payment %s: %w", tc.name, err)
		}
		if reply.Error == nil {
			return fmt.Errorf("wallet accepted a payment %s", tc.name)
		}
		if !slices.Contains(tc.codes, reply.Error.Code) {
			return fmt.Errorf("payment %s was refused with %q (%s), want %s", tc.name, reply.Error.Code, reply.Error.Message, strings.Join(tc.codes, " or "))
		}
	}
	if err := payer.call(ctx, "get_info", map[string]any{}, nil); err != nil {
		return fmt.Errorf("wallet stopped answering after the refusals: %w", err)
	}
	for i, tc := range cases {
		status, _, err := invoiceStatus(ctx, client, env, invoices[i])
		if err != nil {
			return err
		}
		if status != "unpaid" {
			return fmt.Errorf("invoice of a payment %s is %q, want unpaid", tc.name, status)
		}
	}
	return nil
}

func newNWCInvoice(ctx context.Context, client *http.Client, env lab.Env, sat int) (nwcInvoice, error) {
	inv := nwcInvoice{Label: fmt.Sprintf("a21-nwc-%d", time.Now().UnixNano())}
	req := map[string]any{"amount_msat": sat * 1000, "label": inv.Label, "description": "area21 wallet connect"}
	if err := clnREST(ctx, client, env.Endpoints.CLNAliceREST, env.Credentials.CLNAliceRune, "invoice", req, &inv); err != nil {
		return nwcInvoice{}, fmt.Errorf("cln-alice invoice: %w", err)
	}
	if inv.Bolt11 == "" || inv.Hash == "" {
		return nwcInvoice{}, errors.New("cln-alice returned an incomplete invoice")
	}
	return inv, nil
}

func invoiceStatus(ctx context.Context, client *http.Client, env lab.Env, inv nwcInvoice) (string, int64, error) {
	var list struct {
		Invoices []struct {
			Status   string `json:"status"`
			Received int64  `json:"amount_received_msat"`
		} `json:"invoices"`
	}
	if err := clnREST(ctx, client, env.Endpoints.CLNAliceREST, env.Credentials.CLNAliceRune, "listinvoices", map[string]any{"payment_hash": inv.Hash}, &list); err != nil {
		return "", 0, fmt.Errorf("cln-alice listinvoices: %w", err)
	}
	if len(list.Invoices) != 1 {
		return "", 0, fmt.Errorf("cln-alice knows %d invoices for one payment hash", len(list.Invoices))
	}
	return list.Invoices[0].Status, list.Invoices[0].Received, nil
}

func (c nwcConnection) call(ctx context.Context, method string, params, dst any) error {
	reply, err := c.request(ctx, method, params, c.waits.reply)
	if err != nil {
		return fmt.Errorf("%s: %w", method, err)
	}
	if reply.Error != nil {
		return fmt.Errorf("%s refused: %s: %s", method, reply.Error.Code, reply.Error.Message)
	}
	if dst == nil {
		return nil
	}
	if err := json.Unmarshal(reply.Result, dst); err != nil {
		return fmt.Errorf("decode %s result: %w", method, err)
	}
	return nil
}

func (c nwcConnection) request(ctx context.Context, method string, params any, within time.Duration) (nwcReply, error) {
	payload, err := json.Marshal(map[string]any{"method": method, "params": params})
	if err != nil {
		return nwcReply{}, err
	}
	content, err := c.encrypt(string(payload))
	if err != nil {
		return nwcReply{}, fmt.Errorf("encrypt request: %w", err)
	}
	request := nostr.Event{
		Kind:      nostr.KindNWCWalletRequest,
		CreatedAt: nostr.Now(),
		Tags:      nostr.Tags{{"p", c.wallet.Hex()}, {"encryption", c.encrypted}},
		Content:   content,
	}
	if err := nostrwire.Sign(&request, c.secret); err != nil {
		return nwcReply{}, fmt.Errorf("sign request: %w", err)
	}
	answer, err := c.exchange(ctx, request, within)
	if err != nil {
		return nwcReply{}, err
	}
	return c.open(answer, request.ID, method)
}

func (c nwcConnection) exchange(ctx context.Context, request nostr.Event, within time.Duration) (nostr.Event, error) {
	conn, hangUp, err := dialRelay(ctx, c.relayURL)
	if err != nil {
		return nostr.Event{}, err
	}
	defer hangUp()
	// WHY: answers are ephemeral, so the relay must know the subscription before the request goes out https://github.com/nostr-protocol/nips/blob/master/01.md
	if _, err := subscribeNWC(conn, nostr.Filter{Kinds: []nostr.Kind{nostr.KindNWCWalletResponse}, Authors: []nostr.PubKey{c.wallet}, Tags: nostr.TagMap{"e": {request.ID.Hex()}}}); err != nil {
		return nostr.Event{}, err
	}
	if err := conn.WriteJSON([]any{"EVENT", request}); err != nil {
		return nostr.Event{}, fmt.Errorf("publish request: %w", err)
	}
	_ = conn.SetReadDeadline(time.Now().Add(within))
	accepted := false
	for {
		frame, err := readRelayFrame(conn)
		var netErr net.Error
		switch {
		case ctx.Err() != nil:
			return nostr.Event{}, ctx.Err()
		case errors.As(err, &netErr) && netErr.Timeout() && accepted:
			return nostr.Event{}, fmt.Errorf("%w within %s", errNWCSilence, within)
		case err != nil:
			return nostr.Event{}, fmt.Errorf("wait for the answer: %w", err)
		case frame.event != nil:
			return *frame.event, nil
		case frame.verb == "OK" && frame.okID == request.ID.Hex() && !frame.accepted:
			return nostr.Event{}, fmt.Errorf("relay refused the request: %s", frame.reason)
		case frame.verb == "OK" && frame.okID == request.ID.Hex():
			accepted = true
		}
	}
}

func (c nwcConnection) open(answer nostr.Event, requestID nostr.ID, method string) (nwcReply, error) {
	if answer.Kind != nostr.KindNWCWalletResponse {
		return nwcReply{}, fmt.Errorf("answer has kind %d, want %d", answer.Kind, nostr.KindNWCWalletResponse)
	}
	if answer.PubKey != c.wallet {
		return nwcReply{}, fmt.Errorf("answer is signed by %q, not by the wallet", answer.PubKey.Hex())
	}
	if !signedAsIs(answer) {
		return nwcReply{}, errors.New("answer signature is not valid")
	}
	if tag := answer.Tags.Find("p"); tag == nil || tag[1] != c.client.Hex() {
		return nwcReply{}, fmt.Errorf("answer p tag is %q, want the client key", tag)
	}
	if tag := answer.Tags.Find("e"); tag == nil || tag[1] != requestID.Hex() {
		return nwcReply{}, fmt.Errorf("answer e tag is %q, want the request id", tag)
	}
	plain, err := c.decrypt(answer.Content)
	if err != nil {
		return nwcReply{}, fmt.Errorf("decrypt answer: %w", err)
	}
	var reply nwcReply
	if err := json.Unmarshal([]byte(plain), &reply); err != nil {
		return nwcReply{}, fmt.Errorf("decode answer: %w", err)
	}
	if reply.ResultType != method {
		return nwcReply{}, fmt.Errorf("answer is for %q, want %q", reply.ResultType, method)
	}
	return reply, nil
}

func (c nwcConnection) encrypt(plain string) (string, error) {
	if c.encrypted == "nip04" {
		key, err := nip04.ComputeSharedSecret(c.wallet, c.secret)
		if err != nil {
			return "", err
		}
		return nip04.Encrypt(plain, key)
	}
	key, err := nip44.GenerateConversationKey(c.wallet, c.secret)
	if err != nil {
		return "", err
	}
	return nip44.Encrypt(plain, key)
}

func nip04WholeBlocks(content string) bool {
	text, start, _ := strings.Cut(content, "?iv=")
	rawText, textErr := base64.StdEncoding.DecodeString(text)
	rawStart, startErr := base64.StdEncoding.DecodeString(start)
	return textErr == nil && startErr == nil && len(rawStart) == aes.BlockSize && len(rawText) > 0 && len(rawText)%aes.BlockSize == 0
}

func (c nwcConnection) decrypt(content string) (string, error) {
	if c.encrypted == "nip04" {
		key, err := nip04.ComputeSharedSecret(c.wallet, c.secret)
		if err != nil {
			return "", err
		}
		// WHY: the library panics on text that is not made of whole AES blocks https://pkg.go.dev/crypto/cipher#NewCBCDecrypter
		if !nip04WholeBlocks(content) {
			return "", errors.New("nip04 text is not made of whole blocks")
		}
		return nip04.Decrypt(content, key)
	}
	key, err := nip44.GenerateConversationKey(c.wallet, c.secret)
	if err != nil {
		return "", err
	}
	return nip44.Decrypt(content, key)
}
