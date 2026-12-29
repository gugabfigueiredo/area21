package verify

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"fiatjaf.com/nostr"
	"github.com/gorilla/websocket"
	"github.com/gugabfigueiredo/area21/internal/nwc"
	"github.com/gugabfigueiredo/area21/lab"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

var (
	nwcWalletKey = nostr.MustSecretKeyFromHex("0000000000000000000000000000000000000000000000000000000000000003")
	nwcPayerKey  = nostr.MustSecretKeyFromHex("0000000000000000000000000000000000000000000000000000000000000004")
	nwcReaderKey = nostr.MustSecretKeyFromHex("0000000000000000000000000000000000000000000000000000000000000005")
)

var testNWCWaits = nwcWaits{info: 400 * time.Millisecond, reply: 2 * time.Second, silence: 300 * time.Millisecond, settle: 400 * time.Millisecond}

func TestCheckNWC(t *testing.T) {
	otherKey := nostr.Generate()
	otherPub := otherKey.Public().Hex()
	dashboard, err := os.ReadFile("../charts/observability/files/area21-lightning.json")
	require.NoError(t, err)

	tt := []struct {
		name           string
		world          *nwcWorld
		expectedOutput string
		expectedError  string
	}{
		{name: "wallet speaks both encryptions - should pay over nip44", world: &nwcWorld{}, expectedOutput: "paid 21 sat over nip44_v2, received 5 sat, preimage verified, unauthorized payments refused"},
		{name: "wallet speaks only nip04 - should pay over nip04", world: &nwcWorld{encryption: "nip04"}, expectedOutput: "paid 21 sat over nip04, received 5 sat, preimage verified, unauthorized payments refused"},
		{name: "wallet announces no encryption - should pay over nip04", world: &nwcWorld{encryption: "none"}, expectedOutput: "paid 21 sat over nip04, received 5 sat, preimage verified, unauthorized payments refused"},
		{name: "wallet answers an unknown key with an error - should pass", world: &nwcWorld{answersStranger: true}, expectedOutput: "paid 21 sat over nip44_v2, received 5 sat, preimage verified, unauthorized payments refused"},
		{name: "wallet leaves out the optional state - should pass", world: &nwcWorld{lookup: map[string]any{"settled_at": 1, "amount": 5000}}, expectedOutput: "paid 21 sat over nip44_v2, received 5 sat, preimage verified, unauthorized payments refused"},
		{name: "wallet announces an unknown encryption - should fail", world: &nwcWorld{encryption: "rot13"}, expectedError: `payer connection: wallet announces no known encryption: "rot13"`},
		{name: "wallet announces no method - should fail", world: &nwcWorld{capabilities: "notifications"}, expectedError: `payer connection: wallet info announces no usable method: "notifications"`},
		{name: "relay hands over an announcement by another key - should fail", world: &nwcWorld{infoKey: otherKey}, expectedError: `payer connection: wallet info is signed by "` + otherPub + `", not by the wallet`},
		{name: "relay changes the announcement - should fail", world: &nwcWorld{infoTamper: func(ev *nostr.Event) { ev.Content += " get_balance" }}, expectedError: "payer connection: wallet info signature is not valid"},
		{name: "relay changes the announcement and its id - should fail", world: &nwcWorld{infoTamper: func(ev *nostr.Event) { ev.Content += " get_balance"; ev.ID = ev.GetID() }}, expectedError: "payer connection: wallet info signature is not valid"},
		{name: "announcement kind only looks right in 16 bits - should fail", world: &nwcWorld{wire: swapText(`"kind":13194`, `"kind":78730`)}, expectedError: "decode relay message: kind must be a number from 0 to 65535"},
		{name: "answer has a letter outside hex in its signature - should fail", world: &nwcWorld{wire: func(raw string) string {
			if !strings.Contains(raw, `"kind":23195`) {
				return raw
			}
			return strings.Replace(raw, `"sig":"`, `"sig":"p`, 1)
		}}, expectedError: "decode relay message: sig must be 128 lowercase hex digits"},
		{name: "relay changes only the announcement id - should fail", world: &nwcWorld{infoTamper: func(ev *nostr.Event) { ev.ID = nostr.ID{1} }}, expectedError: "payer connection: wallet info signature is not valid"},
		{name: "answer has another kind - should fail", world: &nwcWorld{answer: func(ev *nostr.Event) { ev.Kind = 1 }}, expectedError: "answer has kind 1, want 23195"},
		{name: "relay hands over another kind of event - should fail", world: &nwcWorld{infoKind: 1}, expectedError: "payer connection: wallet info has kind 1, want 13194"},
		{name: "answer is for another request - should fail", world: &nwcWorld{answer: setTag("e", "other")}, expectedError: `answer e tag is ["e" "other"], want the request id`},
		{name: "wallet never announces itself - should fail", world: &nwcWorld{noInfo: true}, expectedError: "payer connection: wallet info: not on the relay"},
		{name: "relay refuses the request - should fail", world: &nwcWorld{relayRefuses: true}, expectedError: "payer: get_info: relay refused the request: blocked"},
		{name: "relay never confirms the request - should not count silence as a refusal", world: &nwcWorld{relayDrops: true}, expectedError: "payment from an unknown key: wait for the answer: "},
		{name: "relay closes the subscription - should fail", world: &nwcWorld{relayCloses: true}, expectedError: "wallet info: subscribe: relay closed the subscription: auth-required"},
		{name: "wallet uses another relay - should fail", world: &nwcWorld{relay: "wss://relay.example"}, expectedError: `payer connection: wallet uses relay "wss://relay.example", want "ws://khatru.example.com:7777"`},
		{name: "wallet is on mainnet - should fail", world: &nwcWorld{network: "mainnet"}, expectedError: `payer: wallet is on network "mainnet", want regtest`},
		{name: "wallet offers payments to the reader - should fail", world: &nwcWorld{readerMethods: []string{"get_info", "pay_invoice"}}, expectedError: `reader: wallet offers ["get_info" "pay_invoice"], want pay_invoice offered: false`},
		{name: "wallet offers no payments to the payer - should fail", world: &nwcWorld{payerMethods: []string{"get_info"}}, expectedError: `payer: wallet offers ["get_info"], want pay_invoice offered: true`},
		{name: "wallet refuses to pay - should fail", world: &nwcWorld{refuseAll: true}, expectedError: "pay_invoice refused: PAYMENT_FAILED: no route"},
		{name: "wallet gives a wrong preimage - should fail", world: &nwcWorld{preimage: strings.Repeat("cd", 32)}, expectedError: "payment preimage does not match payment hash"},
		{name: "wallet says paid but did not pay - should fail", world: &nwcWorld{keepsMoney: true}, expectedError: `cln-alice did not receive the payment: status="unpaid" received_msat=0`},
		{name: "wallet pays too little - should fail", world: &nwcWorld{underpays: true}, expectedError: `cln-alice did not receive the payment: status="paid" received_msat=20999`},
		{name: "wallet asks for another amount - should fail", world: &nwcWorld{invoiceMsat: 6000}, expectedError: "wallet invoice asks for 6000 msat"},
		{name: "wallet names another payment hash - should fail", world: &nwcWorld{invoiceHash: "beef"}, expectedError: `want 5000 with "beef"`},
		{name: "wallet invoice stays pending - should fail", world: &nwcWorld{payStatus: "pending"}, expectedError: `wallet invoice did not settle: status="pending"`},
		{name: "payer gets a wrong proof - should fail", world: &nwcWorld{payPreimage: strings.Repeat("cd", 32)}, expectedError: "payment preimage does not match payment hash"},
		{name: "wallet does not notice it was paid - should fail", world: &nwcWorld{lookup: map[string]any{"state": "pending", "amount": 5000}}, expectedError: `wallet does not report its paid invoice as settled: state="pending" settled_at=0 amount=5000`},
		{name: "wallet reports settled without a date - should fail", world: &nwcWorld{lookup: map[string]any{"state": "settled", "amount": 5000}}, expectedError: `state="settled" settled_at=0 amount=5000`},
		{name: "wallet reports pending with a date - should fail", world: &nwcWorld{lookup: map[string]any{"state": "pending", "settled_at": 1, "amount": 5000}}, expectedError: `state="pending" settled_at=1 amount=5000`},
		{name: "wallet reports another amount received - should fail", world: &nwcWorld{lookup: map[string]any{"state": "settled", "settled_at": 1, "amount": 1}}, expectedError: `state="settled" settled_at=1 amount=1`},
		{name: "wallet checks each payment but not the total - should fail", world: &nwcWorld{perPaymentBudget: true}, expectedError: "wallet accepted a payment over the budget"},
		{name: "wallet lets the reader pay - should fail", world: &nwcWorld{readerPays: true}, expectedError: "wallet accepted a payment from a connection that may not pay"},
		{name: "wallet lets an unknown key pay - should fail", world: &nwcWorld{strangerPays: true}, expectedError: "wallet accepted a payment from an unknown key"},
		{name: "wallet pays an unknown key in silence - should fail", world: &nwcWorld{strangerPays: true, silentStranger: true}, expectedError: `invoice of a payment from an unknown key is "paid", want unpaid`},
		{name: "wallet refuses but pays anyway - should fail", world: &nwcWorld{paysRefused: true}, expectedError: `invoice of a payment over the budget is "paid", want unpaid`},
		{name: "wallet refuses with another code - should fail", world: &nwcWorld{budgetCode: "INTERNAL"}, expectedError: `payment over the budget was refused with "INTERNAL" (no), want QUOTA_EXCEEDED`},
		{name: "wallet dies on an unknown key - should fail", world: &nwcWorld{diesOnStranger: true}, expectedError: "wallet stopped answering after the refusals: get_info: wallet did not answer within 2s"},
		{name: "answer is signed by another key - should fail", world: &nwcWorld{signKey: otherKey}, expectedError: `answer is signed by "` + otherPub + `", not by the wallet`},
		{name: "answer changed after signing - should fail", world: &nwcWorld{tamper: func(ev *nostr.Event) { ev.CreatedAt++ }}, expectedError: "answer signature is not valid"},
		{name: "answer is for another client - should fail", world: &nwcWorld{answer: setTag("p", otherPub)}, expectedError: `answer p tag is ["p" "` + otherPub + `"], want the client key`},
		{name: "answer cannot be decrypted - should fail", world: &nwcWorld{answer: func(ev *nostr.Event) { ev.Content = "plain" }}, expectedError: "payer: get_info: decrypt answer: "},
		{name: "nip04 answer has a short start value - should fail, not crash", world: &nwcWorld{encryption: "nip04", answer: func(ev *nostr.Event) { ev.Content = "AAAA?iv=AAAA" }}, expectedError: "payer: get_info: decrypt answer: nip04 text is not made of whole blocks"},
		{name: "nip04 answer is cut short - should fail, not crash", world: &nwcWorld{encryption: "nip04", answer: func(ev *nostr.Event) { ev.Content = "AAAA?iv=AAAAAAAAAAAAAAAAAAAAAA==" }}, expectedError: "payer: get_info: decrypt answer: nip04 text is not made of whole blocks"},
		{name: "wallet stays silent about the budget - should not count it as a refusal", world: &nwcWorld{silentOn: "QUOTA_EXCEEDED"}, expectedError: "payment over the budget: wallet did not answer within 2s"},
		{name: "wallet stays silent to the reader - should not count it as a refusal", world: &nwcWorld{silentOn: "RESTRICTED"}, expectedError: "payment from a connection that may not pay: wallet did not answer within 2s"},
		{name: "relay still holds an older announcement - should use the newest", world: &nwcWorld{staleInfo: true}, expectedOutput: "paid 21 sat over nip44_v2, received 5 sat, preimage verified, unauthorized payments refused"},
		{name: "answer names another method - should fail", world: &nwcWorld{resultType: "get_balance"}, expectedError: `answer is for "get_balance", want "get_info"`},
	}
	for _, tc := range tt {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			client, env := tc.world.start(t)
			output, samples, err := checkNWC(context.Background(), client, env, testNWCWaits)
			assert.Equal(t, tc.expectedOutput, output)
			if tc.expectedError != "" {
				require.ErrorContains(t, err, tc.expectedError)
				assert.Empty(t, samples)
				return
			}
			require.NoError(t, err)
			require.Len(t, samples, 1)
			assert.Positive(t, samples[0].Value)
			assert.Contains(t, string(dashboard), samples[0].Name)
			samples[0].Value = 0
			assert.Equal(t, []MetricSample{{Component: "wallet", Variant: "fake/khatru", Name: "area21_nwc_pay_seconds", Help: "Time from a Nostr Wallet Connect payment request to its answer."}}, samples)
		})
	}
}

func TestParseNWC(t *testing.T) {
	wallet, secret := nwcWalletKey.Public().Hex(), nwcPayerKey.Hex()
	tt := []struct {
		name           string
		input          string
		expectedOutput nwcConnection
		expectedError  string
	}{
		{name: "complete connection - should parse it", input: "nostr+walletconnect://" + wallet + "?relay=ws%3A%2F%2Fr&secret=" + secret, expectedOutput: nwcConnection{Connection: nwc.Connection{Wallet: nwcWalletKey.Public(), Secret: nwcPayerKey, Client: nwcPayerKey.Public(), Relays: []string{"ws://r"}}, relayURL: "ws://r"}},
		{name: "empty connection - should fail", expectedError: `scheme is "", want nostr+walletconnect`},
		{name: "broken URI - should fail without printing the secret", input: "nostr+walletconnect://%zz?secret=" + secret, expectedError: "not a valid URI"},
		{name: "wallet key is too short - should fail", input: "nostr+walletconnect://beef?secret=" + secret, expectedError: `wallet key "beef" is not valid`},
		{name: "secret is missing - should fail", input: "nostr+walletconnect://" + wallet, expectedError: "secret is not a 32-byte hex key"},
		{name: "secret is too short - should not pad it", input: "nostr+walletconnect://" + wallet + "?secret=" + secret[1:], expectedError: "secret is not a 32-byte hex key"},
	}
	for _, tc := range tt {
		t.Run(tc.name, func(t *testing.T) {
			output, err := parseNWC(tc.input)
			if tc.expectedError != "" {
				require.EqualError(t, err, tc.expectedError)
			} else {
				require.NoError(t, err)
			}
			assert.Equal(t, tc.expectedOutput, output)
		})
	}
}

func TestFailComponent_NWC(t *testing.T) {
	contract := "nwc nip47-pay-invoice alby-hub/khatru"
	tt := []struct {
		name           string
		component      string
		expectedOutput []string
	}{
		{name: "wallet fails - should fail only the wallet contract", component: "alby-hub", expectedOutput: []string{contract}},
		{name: "relay fails - should fail the relay and wallet contracts", component: "khatru", expectedOutput: []string{"nostr-relay nip11-info khatru", "nostr-relay nip01-roundtrip khatru", contract}},
		{name: "lnd fails - should fail the lnd and wallet contracts", component: "lnd", expectedOutput: []string{"lnd rpc-and-sync ", "cln<->lnd cross-impl-payment ", contract}},
	}
	for _, tc := range tt {
		t.Run(tc.name, func(t *testing.T) {
			var output []string
			for _, r := range FailComponent(lab.Env{Parts: mustParts("bitcoind", "cln", "lnd", "khatru", "alby-hub"), Relay: lab.RelayKhatru, Wallet: lab.WalletAlbyHub}, Options{}, tc.component, errors.New("boom")) {
				output = append(output, r.Seam+" "+r.Check+" "+r.Variant)
			}
			assert.Equal(t, tc.expectedOutput, output)
		})
	}
}

func TestNWCCheck_NoChainTip(t *testing.T) {
	minHeight := 0
	output, samples, err := nwcCheck(http.DefaultClient, lab.Env{}, &minHeight).run(context.Background())
	require.ErrorIs(t, err, errNoTip)
	assert.Empty(t, output)
	assert.Empty(t, samples)
}

func TestNWC_ScorecardLabels(t *testing.T) {
	result := Result{Seam: "nwc", Variant: "alby-hub/khatru"}
	group, ok := componentGroupOf(result)
	assert.True(t, ok)
	assert.Equal(t, componentGroupKey{Component: "wallet", Variant: "alby-hub/khatru"}, group)
	assert.Equal(t, []string{"bitcoind", "cln", "lnd", "alby-hub", "khatru"}, contractComponents(result.Seam, result.Variant))
}

type nwcWorld struct {
	encryption       string
	capabilities     string
	noInfo           bool
	infoKey          nostr.SecretKey
	infoKind         nostr.Kind
	infoTamper       func(*nostr.Event)
	relayRefuses     bool
	relayDrops       bool
	relayCloses      bool
	relay            string
	network          string
	payerMethods     []string
	readerMethods    []string
	refuseAll        bool
	preimage         string
	keepsMoney       bool
	underpays        bool
	invoiceMsat      int64
	invoiceHash      string
	payStatus        string
	payPreimage      string
	lookup           map[string]any
	perPaymentBudget bool
	readerPays       bool
	strangerPays     bool
	silentStranger   bool
	answersStranger  bool
	diesOnStranger   bool
	paysRefused      bool
	budgetCode       string
	signKey          nostr.SecretKey
	resultType       string
	answer           func(*nostr.Event)
	tamper           func(*nostr.Event)
	wire             func(string) string
	silentOn         string
	staleInfo        bool

	mu       sync.Mutex
	dead     bool
	spentSat int64
	invoices []*fakeInvoice
}

type fakeInvoice struct {
	bolt11   string
	preimage string
	hash     string
	msat     int64
	received int64
}

func (w *nwcWorld) start(t *testing.T) (*http.Client, lab.Env) {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("/v1/", w.serveCLN)
	mux.HandleFunc("/relay", w.serveRelay)
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)

	wallet := nwcWalletKey.Public().Hex()
	relay := lab.RelayURL("khatru")
	if w.relay != "" {
		relay = w.relay
	}
	uri := func(secret nostr.SecretKey) string {
		return "nostr+walletconnect://" + wallet + "?" + url.Values{"relay": {relay}, "secret": {secret.Hex()}}.Encode()
	}
	return srv.Client(), lab.Env{
		Relay: lab.RelayKhatru, Wallet: "fake",
		Endpoints:   lab.Endpoints{CLNAliceREST: srv.URL, NostrRelayWS: "ws" + strings.TrimPrefix(srv.URL, "http") + "/relay"},
		Credentials: lab.Credentials{WalletPayerURI: uri(nwcPayerKey), WalletReaderURI: uri(nwcReaderKey)},
	}
}

func (w *nwcWorld) addInvoice(msat int64) *fakeInvoice {
	raw := []byte(fmt.Sprintf("%032d", len(w.invoices)))
	inv := &fakeInvoice{bolt11: fmt.Sprintf("lnbcrt-%d", len(w.invoices)), preimage: hex.EncodeToString(raw), hash: sha256Hex(string(raw)), msat: msat}
	w.invoices = append(w.invoices, inv)
	return inv
}

func (w *nwcWorld) find(key string) *fakeInvoice {
	for _, inv := range w.invoices {
		if inv.bolt11 == key || inv.hash == key {
			return inv
		}
	}
	return &fakeInvoice{}
}

func (w *nwcWorld) serveCLN(rw http.ResponseWriter, r *http.Request) {
	w.mu.Lock()
	defer w.mu.Unlock()
	var body struct {
		Msat   int64  `json:"amount_msat"`
		Text   string `json:"string"`
		Bolt11 string `json:"bolt11"`
		Hash   string `json:"payment_hash"`
	}
	_ = json.NewDecoder(r.Body).Decode(&body)
	var out any
	switch strings.TrimPrefix(r.URL.Path, "/v1/") {
	case "invoice":
		inv := w.addInvoice(body.Msat)
		out = map[string]any{"bolt11": inv.bolt11, "payment_hash": inv.hash}
	case "decode":
		inv := w.find(body.Text)
		out = map[string]any{"payment_hash": inv.hash, "amount_msat": inv.msat}
	case "pay":
		inv := w.find(body.Bolt11)
		status, proof := "complete", inv.preimage
		if w.payStatus != "" {
			status = w.payStatus
		}
		if w.payPreimage != "" {
			proof = w.payPreimage
		}
		out = map[string]any{"status": status, "payment_preimage": proof}
	case "listinvoices":
		inv := w.find(body.Hash)
		status := "unpaid"
		if inv.received > 0 {
			status = "paid"
		}
		out = map[string]any{"invoices": []any{map[string]any{"status": status, "amount_received_msat": inv.received}}}
	}
	_ = json.NewEncoder(rw).Encode(out)
}

func (w *nwcWorld) serveRelay(rw http.ResponseWriter, r *http.Request) {
	conn, err := (&websocket.Upgrader{}).Upgrade(rw, r, nil)
	if err != nil {
		return
	}
	defer conn.Close()
	var sub string
	for {
		var frame []json.RawMessage
		if conn.ReadJSON(&frame) != nil {
			return
		}
		switch string(frame[0]) {
		case `"REQ"`:
			if w.relayCloses {
				_ = conn.WriteJSON([]any{"CLOSED", "", "auth-required"})
				continue
			}
			_ = json.Unmarshal(frame[1], &sub)
			var filter nostr.Filter
			_ = json.Unmarshal(frame[2], &filter)
			if filter.Kinds[0] == nostr.KindNWCWalletInfo && !w.noInfo {
				_ = conn.WriteMessage(websocket.TextMessage, w.eventFrame(sub, w.info()))
				if w.staleInfo {
					stale := nostr.Event{Kind: nostr.KindNWCWalletInfo, CreatedAt: 1, Content: "stale"}
					_ = stale.Sign(nwcWalletKey)
					_ = conn.WriteMessage(websocket.TextMessage, w.eventFrame(sub, stale))
				}
			}
			_ = conn.WriteJSON([]any{"EOSE", sub})
		case `"EVENT"`:
			var request nostr.Event
			_ = json.Unmarshal(frame[1], &request)
			if w.relayRefuses {
				_ = conn.WriteJSON([]any{"OK", request.ID, false, "blocked"})
				continue
			}
			if !w.relayDrops {
				_ = conn.WriteJSON([]any{"OK", request.ID, true, ""})
			}
			if answer := w.handle(request); answer != nil {
				_ = conn.WriteMessage(websocket.TextMessage, w.eventFrame(sub, *answer))
			}
		}
	}
}

func (w *nwcWorld) info() nostr.Event {
	info := nostr.Event{Kind: nostr.KindNWCWalletInfo, CreatedAt: nostr.Now(), Content: "get_info pay_invoice"}
	if w.capabilities != "" {
		info.Content = w.capabilities
	}
	switch w.encryption {
	case "":
		info.Tags = nostr.Tags{{"encryption", "nip04 nip44_v2"}}
	case "none":
	default:
		info.Tags = nostr.Tags{{"encryption", w.encryption}}
	}
	if w.infoKind != 0 {
		info.Kind = w.infoKind
	}
	key := nwcWalletKey
	if w.infoKey != (nostr.SecretKey{}) {
		key = w.infoKey
	}
	_ = info.Sign(key)
	if w.infoTamper != nil {
		w.infoTamper(&info)
	}
	return info
}

func (w *nwcWorld) handle(request nostr.Event) *nostr.Event {
	w.mu.Lock()
	defer w.mu.Unlock()
	mode := request.Tags.Find("encryption")[1]
	if (w.encryption == "nip04" || w.encryption == "none") && mode != "nip04" || w.encryption == "" && mode != "nip44_v2" {
		return nil
	}
	box := nwc.Connection{Wallet: request.PubKey, Secret: nwcWalletKey, Encryption: mode}
	plain, err := box.Decrypt(request.Content)
	if err != nil || w.dead {
		return nil
	}
	var call struct {
		Method string `json:"method"`
		Params struct {
			Invoice string `json:"invoice"`
			Amount  int64  `json:"amount"`
			Hash    string `json:"payment_hash"`
		} `json:"params"`
	}
	_ = json.Unmarshal([]byte(plain), &call)

	payer, reader := nwcPayerKey.Public(), nwcReaderKey.Public()
	stranger := request.PubKey != payer && request.PubKey != reader
	if stranger && w.diesOnStranger {
		w.dead = true
	}
	var result any
	var refusal *nwc.Error
	switch call.Method {
	case "get_info":
		network, methods := "regtest", []string{"get_info", "pay_invoice"}
		if request.PubKey == reader {
			methods = []string{"get_info"}
			if w.readerMethods != nil {
				methods = w.readerMethods
			}
		} else if w.payerMethods != nil {
			methods = w.payerMethods
		}
		if w.network != "" {
			network = w.network
		}
		result = map[string]any{"network": network, "methods": methods}
	case "pay_invoice":
		result, refusal = w.pay(w.find(call.Params.Invoice), request.PubKey == reader, stranger)
	case "make_invoice":
		inv := w.addInvoice(call.Params.Amount)
		if w.invoiceMsat != 0 {
			inv.msat = w.invoiceMsat
		}
		hash := inv.hash
		if w.invoiceHash != "" {
			hash = w.invoiceHash
		}
		result = map[string]any{"invoice": inv.bolt11, "payment_hash": hash}
	case "lookup_invoice":
		result = map[string]any{"state": "settled", "settled_at": 1, "amount": w.find(call.Params.Hash).msat}
		if w.lookup != nil {
			result = w.lookup
		}
	}
	if stranger && (w.silentStranger || !w.answersStranger && !w.strangerPays) {
		return nil
	}
	if refusal != nil && refusal.Code == w.silentOn {
		return nil
	}
	reply := map[string]any{"result_type": call.Method, "error": refusal, "result": result}
	if w.resultType != "" {
		reply["result_type"] = w.resultType
	}
	raw, _ := json.Marshal(reply)
	content, _ := box.Encrypt(string(raw))
	answer := &nostr.Event{Kind: nostr.KindNWCWalletResponse, CreatedAt: nostr.Now(), Content: content, Tags: nostr.Tags{{"p", request.PubKey.Hex()}, {"e", request.ID.Hex()}}}
	if w.answer != nil {
		w.answer(answer)
	}
	key := nwcWalletKey
	if w.signKey != (nostr.SecretKey{}) {
		key = w.signKey
	}
	_ = answer.Sign(key)
	if w.tamper != nil {
		w.tamper(answer)
	}
	return answer
}

func (w *nwcWorld) pay(inv *fakeInvoice, reader, stranger bool) (any, *nwc.Error) {
	spent := w.spentSat
	if w.perPaymentBudget {
		spent = 0
	}
	var refusal *nwc.Error
	switch {
	case w.refuseAll:
		return nil, &nwc.Error{Code: "PAYMENT_FAILED", Message: "no route"}
	case stranger && !w.strangerPays:
		return nil, &nwc.Error{Code: "UNAUTHORIZED", Message: "no"}
	case reader && !w.readerPays:
		return nil, &nwc.Error{Code: "RESTRICTED", Message: "no"}
	case !reader && !stranger && spent+inv.msat/1000 > lab.WalletBudgetSat:
		refusal = &nwc.Error{Code: "QUOTA_EXCEEDED", Message: "no"}
		if w.budgetCode != "" {
			refusal.Code = w.budgetCode
		}
		if !w.paysRefused {
			return nil, refusal
		}
	}
	w.spentSat += inv.msat / 1000
	if !w.keepsMoney {
		inv.received = inv.msat
	}
	if w.underpays {
		inv.received--
	}
	preimage := inv.preimage
	if w.preimage != "" {
		preimage = w.preimage
	}
	return map[string]any{"preimage": preimage}, refusal
}

func (w *nwcWorld) eventFrame(sub string, ev nostr.Event) []byte {
	raw := ev.String()
	if w.wire != nil {
		raw = w.wire(raw)
	}
	return []byte(`["EVENT","` + sub + `",` + raw + `]`)
}
