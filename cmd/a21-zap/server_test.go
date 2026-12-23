package main

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"fiatjaf.com/nostr"
	"github.com/gorilla/websocket"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const testMetadata = `[["text/plain","Pay alice on area21"],["text/identifier","alice@zap.test"]]`

func TestZapServer_PayParams(t *testing.T) {
	expected := `{"callback":"http://zap.test/lnurlp/alice/callback","minSendable":1000,"maxSendable":100000000,"metadata":` + quote(t, testMetadata) +
		`,"tag":"payRequest","allowsNostr":true,"nostrPubkey":"` + pubKey(t, serviceKey) + `"}`
	tt := []struct {
		name           string
		user           string
		expectedOutput string
	}{
		{name: "known user - should announce the callback and the receipt key", user: "alice", expectedOutput: expected},
		{name: "known user with a tag - should announce the same", user: "alice+tips", expectedOutput: expected},
		{name: "unknown user - should return an lnurl error", user: "bob", expectedOutput: `{"status":"ERROR","reason":"unknown user"}`},
	}
	for _, tc := range tt {
		t.Run(tc.name, func(t *testing.T) {
			s := newTestServer(t, &invoicerStub{})
			assert.JSONEq(t, tc.expectedOutput, get(s, "/.well-known/lnurlp/"+tc.user))
		})
	}
}

func TestZapServer_Callback(t *testing.T) {
	request := signed(t, nostr.KindZapRequest, nostr.Tags{{"relays", testRelay}, {"p", recipient}, {"amount", "21000"}}).String()
	commented := nostr.Event{Kind: nostr.KindZapRequest, CreatedAt: 1700000000, Content: "+1 great post ;)", Tags: nostr.Tags{{"relays", testRelay}, {"p", recipient}}}
	require.NoError(t, commented.Sign(nostr.MustSecretKeyFromHex(senderKey)))
	punctuated := commented.String()
	const priced = `{"pr":"lnbcrt1","routes":[]}`
	const outOfRange = `{"status":"ERROR","reason":"amount must be between 1000 and 100000000 millisatoshis"}`
	tt := []struct {
		name                 string
		user                 string
		query                url.Values
		rawQuery             string
		invoiceError         error
		expectedOutput       string
		expectedDescriptions []string
	}{
		{name: "plain payment - should commit to the metadata", query: url.Values{"amount": {"21000"}}, expectedOutput: priced, expectedDescriptions: []string{testMetadata}},
		{name: "zap - should commit to the request exactly as sent", query: url.Values{"amount": {"21000"}, "nostr": {request}}, expectedOutput: priced, expectedDescriptions: []string{request}},
		{name: "smallest amount - should be accepted", query: url.Values{"amount": {"1000"}}, expectedOutput: priced, expectedDescriptions: []string{testMetadata}},
		{name: "largest amount - should be accepted", query: url.Values{"amount": {"100000000"}}, expectedOutput: priced, expectedDescriptions: []string{testMetadata}},
		{name: "amount below the minimum - should be refused", query: url.Values{"amount": {"999"}}, expectedOutput: outOfRange},
		{name: "amount above the maximum - should be refused", query: url.Values{"amount": {"100000001"}}, expectedOutput: outOfRange},
		{name: "no amount - should be refused", expectedOutput: outOfRange},
		{name: "unknown user - should be refused", user: "bob", query: url.Values{"amount": {"21000"}}, expectedOutput: `{"status":"ERROR","reason":"unknown user"}`},
		{name: "empty zap request - should be refused, not treated as a plain payment", query: url.Values{"amount": {"21000"}, "nostr": {""}}, expectedOutput: `{"status":"ERROR","reason":"zap request is not a nostr event: event is not a JSON object"}`},
		{name: "comment with a raw semicolon - should still be a zap", rawQuery: "amount=21000&nostr=" + strings.ReplaceAll(url.QueryEscape(punctuated), "%3B", ";"), expectedOutput: priced, expectedDescriptions: []string{punctuated}},
		{name: "comment with a raw plus sign - should still be a zap", rawQuery: "amount=21000&nostr=" + strings.NewReplacer("+", "%20", "%2B", "+").Replace(url.QueryEscape(punctuated)), expectedOutput: priced, expectedDescriptions: []string{punctuated}},
		{name: "broken escape in the zap request - should be refused, not treated as a plain payment", rawQuery: "amount=21000&nostr=%zz", expectedOutput: `{"status":"ERROR","reason":"query is not valid"}`},
		{name: "oversized zap request - should be refused", query: url.Values{"amount": {"21000"}, "nostr": {strings.Repeat("x", maxZapRequestLength+1)}}, expectedOutput: `{"status":"ERROR","reason":"zap request is longer than 16384 bytes"}`},
		{name: "lnd is down - should be refused without its details", query: url.Values{"amount": {"21000"}}, invoiceError: errors.New("lnd: secret address"), expectedOutput: `{"status":"ERROR","reason":"could not create an invoice"}`, expectedDescriptions: []string{testMetadata}},
	}
	for _, tc := range tt {
		t.Run(tc.name, func(t *testing.T) {
			lnd := &invoicerStub{addError: tc.invoiceError, states: []invoiceState{{State: "CANCELED"}}}
			s := newTestServer(t, lnd)
			user := tc.user
			if user == "" {
				user = "alice"
			}
			query := tc.rawQuery
			if query == "" {
				query = tc.query.Encode()
			}
			output := get(s, "/lnurlp/"+user+"/callback?"+query)
			s.watchers.Wait()
			assert.JSONEq(t, tc.expectedOutput, output)
			assert.Equal(t, tc.expectedDescriptions, lnd.descriptions)
		})
	}
}

func TestZapServer_Receipt(t *testing.T) {
	tt := []struct {
		name             string
		states           []invoiceState
		answers          []string
		expectedReceipts int
		expectedAttempts int64
	}{
		{name: "paid after a while - should publish one receipt", states: []invoiceState{{State: "OPEN"}, {State: "ACCEPTED"}, {State: "SETTLED", SettledAt: 1700000000, Preimage: "bb"}}, answers: []string{"accept"}, expectedReceipts: 1, expectedAttempts: 1},
		{name: "relay hangs up without an answer - should try again", states: []invoiceState{{State: "SETTLED", SettledAt: 1700000000, Preimage: "bb"}}, answers: []string{"hang up", "accept"}, expectedReceipts: 1, expectedAttempts: 2},
		{name: "relay refuses once - should try again", states: []invoiceState{{State: "SETTLED", SettledAt: 1700000000, Preimage: "bb"}}, answers: []string{"refuse", "accept"}, expectedReceipts: 1, expectedAttempts: 2},
		{name: "relay answers for another event first - should wait for its own answer", states: []invoiceState{{State: "SETTLED", SettledAt: 1700000000, Preimage: "bb"}}, answers: []string{"other then refuse", "accept"}, expectedReceipts: 1, expectedAttempts: 2},
		{name: "invoice expired unpaid - should publish nothing", states: []invoiceState{{State: "OPEN"}, {State: "CANCELED"}}},
	}
	for _, tc := range tt {
		t.Run(tc.name, func(t *testing.T) {
			relay := &relayStub{answers: tc.answers}
			srv := httptest.NewServer(relay)
			defer srv.Close()
			request := signed(t, nostr.KindZapRequest, nostr.Tags{{"relays", "ws" + strings.TrimPrefix(srv.URL, "http")}, {"p", recipient}}).String()

			s := newTestServer(t, &invoicerStub{states: tc.states})
			get(s, "/lnurlp/alice/callback?"+url.Values{"amount": {"21000"}, "nostr": {request}}.Encode())
			s.watchers.Wait()

			require.Len(t, relay.accepted, tc.expectedReceipts)
			assert.Equal(t, tc.expectedAttempts, relay.attempts.Load())
			for _, receipt := range relay.accepted {
				assert.Equal(t, request, tagValue(receipt, "description"))
				assert.Equal(t, nostr.Timestamp(1700000000), receipt.CreatedAt)
			}
		})
	}
}

func TestZapServer_ReceiptDuringShutdown(t *testing.T) {
	relay := &relayStub{answers: []string{"accept"}}
	srv := httptest.NewServer(relay)
	defer srv.Close()
	ctx, stop := context.WithCancel(t.Context())
	stop()
	s := newTestServer(t, &invoicerStub{states: []invoiceState{{State: "SETTLED", SettledAt: 1700000000}}})
	s.ctx = ctx
	request := signed(t, nostr.KindZapRequest, nostr.Tags{{"relays", "ws" + strings.TrimPrefix(srv.URL, "http")}, {"p", recipient}})
	s.sendReceiptWhenPaid(request, request.String(), invoice{Request: "lnbcrt1", Hash: "aa"})
	assert.Len(t, relay.accepted, 1)
}

func TestPublishOnce_EndlessFrame(t *testing.T) {
	relay := &relayStub{answers: []string{"flood"}}
	srv := httptest.NewServer(relay)
	defer srv.Close()
	err := publishOnce(t.Context(), "ws"+strings.TrimPrefix(srv.URL, "http"), signed(t, nostr.KindZap, nil))
	require.EqualError(t, err, "relay did not confirm the receipt: websocket: read limit exceeded")
}

func TestZapServer_WaitSettled(t *testing.T) {
	tt := []struct {
		name          string
		lnd           *invoicerStub
		shutdownAfter time.Duration
		expectedAfter time.Duration
		expectedError error
	}{
		{name: "lnd fails for a moment - should keep waiting", lnd: &invoicerStub{lookupFailures: 3, states: []invoiceState{{State: "SETTLED"}}}, expectedAfter: 3 * settlePollInterval},
		{name: "never paid - should give up after the invoice expires", lnd: &invoicerStub{states: []invoiceState{{State: "OPEN"}}}, expectedAfter: invoiceExpiry + time.Minute, expectedError: errors.New("context deadline exceeded")},
		{name: "service stops - should stop waiting", lnd: &invoicerStub{states: []invoiceState{{State: "OPEN"}}}, shutdownAfter: 1200 * time.Millisecond, expectedAfter: 1200 * time.Millisecond, expectedError: errors.New("context canceled")},
	}
	for _, tc := range tt {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				if tc.shutdownAfter > 0 {
					time.AfterFunc(tc.shutdownAfter, cancel)
				}
				s := newTestServer(t, tc.lnd)
				s.ctx = ctx
				start := time.Now()
				_, err := s.waitSettled("aa")
				assert.Equal(t, tc.expectedAfter, time.Since(start))
				if tc.expectedError != nil {
					require.EqualError(t, err, tc.expectedError.Error())
				} else {
					require.NoError(t, err)
				}
			})
		})
	}
}

func TestLNDClient(t *testing.T) {
	hash := base64.StdEncoding.EncodeToString([]byte(strings.Repeat("h", 32)))
	tt := []struct {
		name            string
		status          int
		reply           string
		expectedInvoice invoice
		expectedError   error
	}{
		{name: "invoice created - should return the request and the hex hash", reply: `{"r_hash":"` + hash + `","payment_request":"lnbcrt1"}`, expectedInvoice: invoice{Request: "lnbcrt1", Hash: strings.Repeat("68", 32)}},
		{name: "no payment request - should fail", reply: `{"r_hash":"` + hash + `"}`, expectedError: errors.New("lnd returned an incomplete invoice")},
		{name: "no hash - should fail", reply: `{"payment_request":"lnbcrt1"}`, expectedError: errors.New("lnd returned an incomplete invoice")},
		{name: "macaroon refused - should fail with the reason", status: http.StatusForbidden, reply: "permission denied", expectedError: errors.New("lnd /v1/invoices status 403: permission denied")},
		{name: "reply is not JSON - should fail", reply: "<html>", expectedError: errors.New("decode lnd /v1/invoices: invalid character '<' looking for beginning of value")},
	}
	for _, tc := range tt {
		t.Run(tc.name, func(t *testing.T) {
			var macaroon, body string
			srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				raw, _ := io.ReadAll(r.Body)
				macaroon, body = r.Header.Get("Grpc-Metadata-Macaroon"), string(raw)
				if tc.status != 0 {
					w.WriteHeader(tc.status)
				}
				_, _ = w.Write([]byte(tc.reply))
			}))
			defer srv.Close()
			c, err := newLNDClient(srv.URL, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw}), "0201")
			require.NoError(t, err)

			output, err := c.addInvoice(t.Context(), 21000, "zap")
			if tc.expectedError != nil {
				require.EqualError(t, err, tc.expectedError.Error())
			} else {
				require.NoError(t, err)
			}
			assert.Equal(t, tc.expectedInvoice, output)
			assert.Equal(t, "0201", macaroon)
			assert.JSONEq(t, `{"value_msat":21000,"description_hash":"tMWuKulh/ojRKCG9+UWxVILvAhcD4fkAzL4aJ/It8H8=","expiry":600}`, body)
		})
	}
	_, err := newLNDClient("https://lnd:8080", []byte("not a certificate"), "0201")
	require.EqualError(t, err, "lnd certificate is not valid PEM")
}

func TestLoadConfig(t *testing.T) {
	good := map[string]string{"lnd.cert": "PEM\n", "lnd.macaroon.hex": "0201\n", "nostr.key": serviceKey}
	tt := []struct {
		name           string
		unset          string
		secret         string
		value          string
		expectedOutput config
		expectedError  error
	}{
		{name: "everything set - should load", expectedOutput: config{Listen: ":8080", User: "alice", LNDURL: "https://lnd:8080", LNDCert: []byte("PEM"), LNDMacaroon: "0201", NostrKey: nostr.MustSecretKeyFromHex(serviceKey)}},
		{name: "no user - should name the variable", unset: "A21_ZAP_USER", expectedError: errors.New("A21_ZAP_USER is required")},
		{name: "empty macaroon - should name the secret", secret: "lnd.macaroon.hex", value: " \n", expectedError: errors.New("secret lnd.macaroon.hex is empty")},
		{name: "nostr key is too short - should refuse to start", secret: "nostr.key", value: serviceKey[1:], expectedError: errors.New("secret nostr.key is not a 32-byte hex key")},
		{name: "malformed nostr key - should refuse to start", secret: "nostr.key", value: "nsec1", expectedError: errors.New("secret nostr.key is not a 32-byte hex key")},
	}
	for _, tc := range tt {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			for name, value := range good {
				if name == tc.secret {
					value = tc.value
				}
				require.NoError(t, os.WriteFile(filepath.Join(dir, name), []byte(value), 0o600))
			}
			env := map[string]string{"A21_ZAP_LISTEN": ":8080", "A21_ZAP_USER": "alice", "A21_ZAP_LND_URL": "https://lnd:8080", "A21_ZAP_SECRETS": dir}
			delete(env, tc.unset)
			output, err := loadConfig(func(name string) string { return env[name] })
			if tc.expectedError != nil {
				require.EqualError(t, err, tc.expectedError.Error())
			} else {
				require.NoError(t, err)
			}
			assert.Equal(t, tc.expectedOutput, output)
		})
	}
}

func newTestServer(t *testing.T, lnd invoicer) *zapServer {
	t.Helper()
	s := newZapServer(t.Context(), config{User: "alice", NostrKey: nostr.MustSecretKeyFromHex(serviceKey)}, lnd, slog.New(slog.DiscardHandler))
	return s
}

func get(s *zapServer, target string) string {
	rec := httptest.NewRecorder()
	s.handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "http://zap.test"+target, nil))
	return rec.Body.String()
}

func quote(t *testing.T, s string) string {
	t.Helper()
	raw, err := json.Marshal(s)
	require.NoError(t, err)
	return string(raw)
}

type invoicerStub struct {
	invoicer
	addError       error
	lookupFailures int
	states         []invoiceState

	mu           sync.Mutex
	descriptions []string
}

func (s *invoicerStub) addInvoice(_ context.Context, _ int64, description string) (invoice, error) {
	s.descriptions = append(s.descriptions, description)
	if s.addError != nil {
		return invoice{}, s.addError
	}
	return invoice{Request: "lnbcrt1", Hash: "aa"}, nil
}

func (s *invoicerStub) lookupInvoice(context.Context, string) (invoiceState, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.lookupFailures > 0 {
		s.lookupFailures--
		return invoiceState{}, errors.New("lnd is restarting")
	}
	state := s.states[0]
	if len(s.states) > 1 {
		s.states = s.states[1:]
	}
	return state, nil
}

type relayStub struct {
	answers  []string
	attempts atomic.Int64
	accepted []nostr.Event
}

func (s *relayStub) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	conn, err := (&websocket.Upgrader{}).Upgrade(w, r, nil)
	if err != nil {
		return
	}
	defer conn.Close()
	var frame []json.RawMessage
	var ev nostr.Event
	if conn.ReadJSON(&frame) != nil || json.Unmarshal(frame[1], &ev) != nil {
		return
	}
	switch s.answers[s.attempts.Add(1)-1] {
	case "accept":
		s.accepted = append(s.accepted, ev)
		_ = conn.WriteJSON([]any{"OK", ev.ID, true, ""})
	case "flood":
		_ = conn.WriteJSON([]any{"NOTICE", strings.Repeat("x", 1<<20)})
	case "refuse":
		_ = conn.WriteJSON([]any{"OK", ev.ID, false, "blocked"})
	case "other then refuse":
		_ = conn.WriteJSON([]any{"OK", noteID, true, ""})
		_ = conn.WriteJSON([]any{"OK", ev.ID, false, "blocked"})
	}
}
