package verify

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"fiatjaf.com/nostr"
	"github.com/gorilla/websocket"
	"github.com/gugabfigueiredo/area21/lab"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	zapServiceKey = "0000000000000000000000000000000000000000000000000000000000000002"
	zapPaidAt     = 1700000000
	plainMetadata = `[["text/plain","Pay alice"]]`
)

func TestCheckZap(t *testing.T) {
	pub := nostr.MustSecretKeyFromHex(zapServiceKey).Public().Hex()
	otherKey := nostr.Generate()
	otherPub := otherKey.Public().Hex()

	tt := []struct {
		name          string
		world         *zapWorld
		expectedError string
	}{
		{name: "everything follows the specs - should pass"},
		{name: "service is down - should fail", world: &zapWorld{httpStatus: 503}, expectedError: "lnurl-pay parameters: status 503: down"},
		{name: "user is unknown - should fail", world: &zapWorld{params: func(p *lnurlPayParams) { p.Status, p.Reason = "ERROR", "unknown user" }}, expectedError: "lnurl-pay parameters refused: unknown user"},
		{name: "not a pay request - should fail", world: &zapWorld{params: func(p *lnurlPayParams) { p.Tag = "withdrawRequest" }}, expectedError: `lnurl-pay tag is "withdrawRequest", want payRequest`},
		{name: "zaps are not announced - should fail", world: &zapWorld{params: func(p *lnurlPayParams) { p.AllowsNostr = false }}, expectedError: `zap service does not announce its receipt key: allowsNostr=false nostrPubkey="` + pub + `"`},
		{name: "another receipt key is announced - should fail", world: &zapWorld{params: func(p *lnurlPayParams) { p.NostrPubKey = otherPub }}, expectedError: `zap service does not announce its receipt key: allowsNostr=true nostrPubkey="` + otherPub + `"`},
		{name: "amount is over the limit - should fail", world: &zapWorld{params: func(p *lnurlPayParams) { p.MaxSendable = 20999 }}, expectedError: "lnurl-pay limits 1000-20999 msat exclude 21000"},
		{name: "metadata has no text - should fail", world: &zapWorld{params: func(p *lnurlPayParams) { p.Metadata = `[["text/identifier","alice@x"]]` }}, expectedError: "lnurl-pay metadata has 0 text/plain entries, want 1"},
		{name: "plain invoice does not commit to the metadata - should fail", world: &zapWorld{plainCommit: "something else"}, expectedError: `lnurl-pay without a zap: invoice description hash "` + sha256Hex("something else") + `" does not commit to what was requested`},
		{name: "service accepts a request with content changed after signing - should fail", world: &zapWorld{accepts: "content changed after signing"}, expectedError: "zap service gave an invoice for a zap request with content changed after signing"},
		{name: "service accepts a request with a signature for other content - should fail", world: &zapWorld{accepts: "a signature for other content"}, expectedError: "zap service gave an invoice for a zap request with a signature for other content"},
		{name: "service accepts a request with no tags - should fail", world: &zapWorld{accepts: "no tags"}, expectedError: "zap service gave an invoice for a zap request with no tags"},
		{name: "service accepts a request with another amount - should fail", world: &zapWorld{accepts: "another amount"}, expectedError: "zap service gave an invoice for a zap request with another amount"},
		{name: "service accepts a request with two recipients - should fail", world: &zapWorld{accepts: "two recipients"}, expectedError: "zap service gave an invoice for a zap request with two recipients"},
		{name: "service accepts a request with two notes - should fail", world: &zapWorld{accepts: "two notes"}, expectedError: "zap service gave an invoice for a zap request with two notes"},
		{name: "service accepts a request with a malformed address - should fail", world: &zapWorld{accepts: "a malformed address"}, expectedError: "zap service gave an invoice for a zap request with a malformed address"},
		{name: "service accepts a request with a foreign P tag - should fail", world: &zapWorld{accepts: "a foreign P tag"}, expectedError: "zap service gave an invoice for a zap request with a foreign P tag"},
		{name: "invoice asks for more - should fail", world: &zapWorld{zapAmount: 22000}, expectedError: "zap invoice: invoice asks for 22000 msat, want 21000"},
		{name: "zap invoice commits to the metadata - should fail", world: &zapWorld{zapCommit: plainMetadata}, expectedError: `zap invoice: invoice description hash "` + sha256Hex(plainMetadata) + `" does not commit to what was requested`},
		{name: "receipt comes before the payment - should fail", world: &zapWorld{early: true}, expectedError: "a zap receipt was published before the invoice was paid"},
		{name: "payment is pending - should fail", world: &zapWorld{payStatus: "pending"}, expectedError: `zap payment did not settle: status="pending"`},
		{name: "payer gets a preimage for another payment - should fail", world: &zapWorld{payPreimage: strings.Repeat("cd", 32)}, expectedError: "payment preimage does not match payment hash"},
		{name: "lnd never got the money - should fail", world: &zapWorld{invoiceState: "OPEN"}, expectedError: `lnd did not receive the payment: state="OPEN" amt_paid_msat=21000`},
		{name: "two different receipts - should fail", world: &zapWorld{twice: true}, expectedError: "relay holds 2 receipts for one zap"},
		{name: "receipt is signed by another key - should fail", world: &zapWorld{signKey: otherKey}, expectedError: `signed by "` + otherPub + `", not by the announced key "` + pub + `"`},
		{name: "receipt changed after signing - should fail", world: &zapWorld{tamper: func(ev *nostr.Event) { ev.Content = "forged" }}, expectedError: "signature is not valid"},
		{name: "receipt kind only looks right in 16 bits - should fail", world: &zapWorld{wire: swapText(`"kind":9735`, `"kind":75271`)}, expectedError: "decode zap receipt: kind must be a number from 0 to 65535"},
		{name: "receipt has its key in capitals - should fail", world: &zapWorld{wire: swapText(`"pubkey":"`+pub, `"pubkey":"`+strings.ToUpper(pub))}, expectedError: "decode zap receipt: pubkey must be 64 lowercase hex digits"},
		{name: "receipt id has a letter outside hex - should fail", world: &zapWorld{wire: swapText(`"id":"`, `"id":"p`)}, expectedError: "decode zap receipt: id must be 64 lowercase hex digits"},
		{name: "receipt has another date - should fail", world: &zapWorld{receipt: func(ev *nostr.Event) { ev.CreatedAt++ }}, expectedError: "created_at is 1700000001, but the invoice was paid at 1700000000"},
		{name: "receipt has content - should fail", world: &zapWorld{receipt: func(ev *nostr.Event) { ev.Content = "hi" }}, expectedError: `content is not empty: "hi"`},
		{name: "receipt names another note - should fail", world: &zapWorld{receipt: setTag("e", "other")}, expectedError: `e tag is ["other"], want`},
		{name: "receipt names another article - should fail", world: &zapWorld{receipt: setTag("a", "other")}, expectedError: `a tag is ["other"], want`},
		{name: "a second receipt follows the first - should fail", world: &zapWorld{late: true}, expectedError: "relay holds 2 receipts for one zap"},
		{name: "relay drops a few connections - should keep trying", world: &zapWorld{relayFailures: 3}},
		{name: "receipt names another sender - should fail", world: &zapWorld{receipt: setTag("P", "other")}, expectedError: `P tag is ["other"], want`},
		{name: "receipt carries another invoice - should fail", world: &zapWorld{receipt: setTag("bolt11", "other")}, expectedError: `bolt11 tag is ["other"], want "lnbcrt-zap"`},
		{name: "receipt carries another request - should fail", world: &zapWorld{receipt: setTag("description", "other")}, expectedError: `description tag is ["other"], want`},
		{name: "receipt carries another preimage - should fail", world: &zapWorld{receipt: setTag("preimage", "other")}, expectedError: `preimage tag is ["other"], want`},
		{name: "receipt names two recipients - should fail", world: &zapWorld{receipt: func(ev *nostr.Event) { ev.Tags = append(ev.Tags, nostr.Tag{"p", "other"}) }}, expectedError: `p tag is [`},
	}
	for _, tc := range tt {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			world := tc.world
			if world == nil {
				world = &zapWorld{}
			}
			client, env := world.start(t)
			_, samples, err := checkZap(context.Background(), client, env)
			if tc.expectedError != "" {
				require.ErrorContains(t, err, tc.expectedError)
				assert.Empty(t, samples)
				return
			}
			require.NoError(t, err)
			assert.Len(t, samples, 2)
		})
	}
}

func TestWaitZapReceipt_NeverArrives(t *testing.T) {
	w := &zapWorld{}
	_, env := w.start(t)
	request, err := newZapRequest("ws://khatru.example.com:7777", nil)
	require.NoError(t, err)
	assert.Contains(t, request.Tags, nostr.Tag{"relays", "ws://khatru.example.com:7777"})
	_, err = waitZapReceipt(context.Background(), env.Endpoints.NostrRelayWS, request, 300*time.Millisecond)
	require.EqualError(t, err, "no zap receipt reached the relay within 300ms of the payment")
}

func TestFailComponent_Zaps(t *testing.T) {
	zap := "lnurl<->nostr nip57-zap-receipt khatru"
	relay := []string{"nostr-relay nip11-info khatru", "nostr-relay nip01-roundtrip khatru", zap}
	tt := []struct {
		name           string
		component      string
		expectedOutput []string
	}{
		{name: "zap service fails - should fail only the zap contract", component: "zap", expectedOutput: []string{zap}},
		{name: "relay fails - should fail the relay and zap contracts", component: "khatru", expectedOutput: relay},
		{name: "lnd fails - should fail the lnd and zap contracts", component: "lnd", expectedOutput: []string{"lnd rpc-and-sync ", "cln<->lnd cross-impl-payment ", zap}},
	}
	for _, tc := range tt {
		t.Run(tc.name, func(t *testing.T) {
			var output []string
			for _, r := range FailComponent(lab.Env{Parts: mustParts("bitcoind", "cln", "lnd", "khatru", "zap"), Relay: lab.RelayKhatru}, Options{}, tc.component, errors.New("boom")) {
				output = append(output, r.Seam+" "+r.Check+" "+r.Variant)
			}
			assert.Equal(t, tc.expectedOutput, output)
		})
	}
}

func TestCatalog_CoversEveryCheck(t *testing.T) {
	known := make(map[string]bool)
	for _, c := range Catalog() {
		known[c.Seam+" "+c.Check+" "+c.Variant] = c.Implemented
	}
	for _, relay := range []lab.RelayVariant{lab.RelayStrfry, lab.RelayNostrRS, lab.RelayKhatru} {
		envs := []lab.Env{{Parts: mustParts("bitcoind", "cln", "lnd", string(relay), "zap"), Relay: relay}}
		for _, wallet := range lab.WalletVariants() {
			envs = append(envs, lab.Env{Parts: mustParts("bitcoind", "cln", "lnd", string(relay), string(wallet)), Relay: relay, Wallet: wallet})
		}
		var checks []contractCheck
		for _, env := range envs {
			checks = append(checks, contractChecks(env, Options{CheckIngress: true})...)
		}
		for _, c := range checks {
			assert.True(t, known[c.seam+" "+c.name+" "+c.variant], "%s %s %s is not an implemented catalog contract", c.seam, c.name, c.variant)
		}
	}
}

func setTag(name, value string) func(*nostr.Event) {
	return func(ev *nostr.Event) {
		for i, tag := range ev.Tags {
			if tag[0] == name {
				ev.Tags[i] = nostr.Tag{name, value}
			}
		}
	}
}

func sha256Hex(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

type zapWorld struct {
	httpStatus    int
	params        func(*lnurlPayParams)
	plainCommit   string
	zapCommit     string
	zapAmount     int64
	accepts       string
	late          bool
	relayFailures int
	early         bool
	twice         bool
	payStatus     string
	payPreimage   string
	invoiceState  string
	signKey       nostr.SecretKey
	receipt       func(*nostr.Event)
	tamper        func(*nostr.Event)
	wire          func(string) string

	mu       sync.Mutex
	request  string
	receipts []nostr.Event
}

func (w *zapWorld) start(t *testing.T) (*http.Client, lab.Env) {
	t.Helper()
	preimage := strings.Repeat("ab", 32)
	raw, err := hex.DecodeString(preimage)
	require.NoError(t, err)
	hash := sha256Hex(string(raw))

	lnd := newLNDServer(t, func(rw http.ResponseWriter, _ *http.Request) {
		state := "SETTLED"
		if w.invoiceState != "" {
			state = w.invoiceState
		}
		_ = json.NewEncoder(rw).Encode(map[string]any{"state": state, "amt_paid_msat": "21000", "settle_date": strconv.Itoa(zapPaidAt)})
	})
	mux := http.NewServeMux()
	mux.HandleFunc("/.well-known/lnurlp/alice", w.serveParams)
	mux.HandleFunc("/callback", func(rw http.ResponseWriter, r *http.Request) { w.serveCallback(rw, r, preimage) })
	mux.HandleFunc("/v1/decode", func(rw http.ResponseWriter, r *http.Request) { w.serveDecode(rw, r, hash) })
	mux.HandleFunc("/v1/pay", func(rw http.ResponseWriter, _ *http.Request) {
		if !w.early {
			w.publish(preimage)
		}
		status, proof := "complete", preimage
		if w.payPreimage != "" {
			proof = w.payPreimage
		}
		if w.payStatus != "" {
			status = w.payStatus
		}
		_ = json.NewEncoder(rw).Encode(map[string]any{"status": status, "payment_preimage": proof})
	})
	mux.HandleFunc("/relay", w.serveRelay)
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)

	pub := nostr.MustSecretKeyFromHex(zapServiceKey).Public().Hex()
	env := lndEnv(lnd, "0201")
	env.Relay = lab.RelayStrfry
	env.Credentials.ZapNostrPubKey = pub
	env.Endpoints.ZapHTTP = srv.URL
	env.Endpoints.CLNAliceREST = srv.URL
	env.Endpoints.NostrRelayWS = "ws" + strings.TrimPrefix(srv.URL, "http") + "/relay"
	return srv.Client(), env
}

func (w *zapWorld) serveParams(rw http.ResponseWriter, r *http.Request) {
	if w.httpStatus != 0 {
		rw.WriteHeader(w.httpStatus)
		_, _ = rw.Write([]byte("down"))
		return
	}
	pub := nostr.MustSecretKeyFromHex(zapServiceKey).Public().Hex()
	p := lnurlPayParams{
		Callback: "http://" + r.Host + "/callback?user=alice", MinSendable: 1000, MaxSendable: 100000,
		Metadata: plainMetadata, Tag: "payRequest", AllowsNostr: true, NostrPubKey: pub,
	}
	if w.params != nil {
		w.params(&p)
	}
	_ = json.NewEncoder(rw).Encode(p)
}

func (w *zapWorld) serveCallback(rw http.ResponseWriter, r *http.Request, preimage string) {
	query, err := url.ParseQuery(strings.NewReplacer(";", "%3B", "+", "%2B").Replace(r.URL.RawQuery))
	refuse := func(reason string) {
		_ = json.NewEncoder(rw).Encode(map[string]string{"status": "ERROR", "reason": reason})
	}
	if err != nil || query.Get("user") != "alice" {
		refuse("callback lost its own query")
		return
	}
	raw := query.Get("nostr")
	if raw == "" {
		_, _ = rw.Write([]byte(`{"pr":"lnbcrt-plain"}`))
		return
	}
	var ev nostr.Event
	_ = json.Unmarshal([]byte(raw), &ev)
	if broken := brokenRule(ev, query.Get("amount")); broken != "" && broken != w.accepts {
		refuse(broken)
		return
	}
	w.mu.Lock()
	w.request = raw
	w.mu.Unlock()
	if w.early {
		w.publish(preimage)
	}
	_, _ = rw.Write([]byte(`{"pr":"lnbcrt-zap"}`))
}

func brokenRule(ev nostr.Event, amount string) string {
	values := func(name string) []string {
		var out []string
		for tag := range ev.Tags.FindAll(name) {
			out = append(out, tag[1])
		}
		return out
	}
	signed := ev.VerifySignature()
	switch {
	case !ev.CheckID():
		return "content changed after signing"
	case !signed:
		return "a signature for other content"
	case len(ev.Tags) == 0:
		return "no tags"
	case values("amount")[0] != amount:
		return "another amount"
	case len(values("p")) != 1:
		return "two recipients"
	case len(values("e")) > 1:
		return "two notes"
	case strings.Count(values("a")[0], ":") != 2:
		return "a malformed address"
	case len(values("P")) > 0:
		return "a foreign P tag"
	}
	return ""
}

func (w *zapWorld) serveDecode(rw http.ResponseWriter, r *http.Request, hash string) {
	var body struct {
		Bolt11 string `json:"string"`
	}
	_ = json.NewDecoder(r.Body).Decode(&body)
	w.mu.Lock()
	defer w.mu.Unlock()
	commit, amount := w.request, zapAmountMsat
	if w.zapCommit != "" {
		commit = w.zapCommit
	}
	if w.zapAmount != 0 {
		amount = w.zapAmount
	}
	if body.Bolt11 == "lnbcrt-plain" {
		commit, amount = plainMetadata, zapAmountMsat
		if w.plainCommit != "" {
			commit = w.plainCommit
		}
	}
	_ = json.NewEncoder(rw).Encode(decodedInvoice{Hash: hash, DescriptionHash: sha256Hex(commit), AmountMsat: amount})
}

func (w *zapWorld) publish(preimage string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	var request nostr.Event
	_ = json.Unmarshal([]byte(w.request), &request)
	key := nostr.MustSecretKeyFromHex(zapServiceKey)
	if w.signKey != (nostr.SecretKey{}) {
		key = w.signKey
	}
	receipt := nostr.Event{Kind: nostr.KindZap, CreatedAt: zapPaidAt, Tags: nostr.Tags{
		{"p", request.Tags.Find("p")[1]}, {"e", request.Tags.Find("e")[1]}, {"a", request.Tags.Find("a")[1]}, {"P", request.PubKey.Hex()},
		{"bolt11", "lnbcrt-zap"}, {"description", w.request}, {"preimage", preimage},
	}}
	if w.receipt != nil {
		w.receipt(&receipt)
	}
	_ = receipt.Sign(key)
	if w.tamper != nil {
		w.tamper(&receipt)
	}
	w.receipts = append(w.receipts, receipt)
	if w.twice {
		receipt.Content = "again"
		_ = receipt.Sign(key)
		w.receipts = append(w.receipts, receipt)
	}
}

func (w *zapWorld) addLateReceipt() {
	if !w.late || len(w.receipts) != 1 {
		return
	}
	second := w.receipts[0]
	second.Content = "again"
	_ = second.Sign(nostr.MustSecretKeyFromHex(zapServiceKey))
	w.receipts = append(w.receipts, second)
}

func (w *zapWorld) serveRelay(rw http.ResponseWriter, r *http.Request) {
	conn, err := (&websocket.Upgrader{}).Upgrade(rw, r, nil)
	if err != nil {
		return
	}
	defer conn.Close()
	var frame []json.RawMessage
	var sub string
	if conn.ReadJSON(&frame) != nil || json.Unmarshal(frame[1], &sub) != nil {
		return
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.relayFailures > 0 {
		w.relayFailures--
		return
	}
	defer w.addLateReceipt()
	for _, ev := range w.receipts {
		raw := ev.String()
		if w.wire != nil {
			raw = w.wire(raw)
		}
		_ = conn.WriteMessage(websocket.TextMessage, []byte(`["EVENT","`+sub+`",`+raw+`]`))
	}
	_ = conn.WriteJSON([]any{"EOSE", sub})
}

func swapText(from, to string) func(string) string {
	return func(raw string) string { return strings.Replace(raw, from, to, 1) }
}
