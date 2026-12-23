package verify

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"fiatjaf.com/nostr"
	"github.com/gorilla/websocket"
	"github.com/gugabfigueiredo/area21/lab"
	"github.com/gugabfigueiredo/area21/versions"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestRunAll_RelayContracts(t *testing.T) {
	const down = "status 503: down"
	tt := []struct {
		name           string
		requireAuth    bool
		relay          fakeRelay
		expectedOutput map[string]string
	}{
		{
			name:           "open relay that checks signatures - should pass",
			expectedOutput: map[string]string{"nip11-info": "", "nip01-roundtrip": ""},
		},
		{
			name:           "nip11 document behind an error status - should fail nip11-info",
			relay:          fakeRelay{infoStatus: http.StatusServiceUnavailable},
			expectedOutput: map[string]string{"nip11-info": down, "nip01-roundtrip": ""},
		},
		{
			name:           "published event cannot be queried - should fail nip01-roundtrip",
			relay:          fakeRelay{forgetful: true},
			expectedOutput: map[string]string{"nip11-info": "", "nip01-roundtrip": "query event: received EOSE without matching event"},
		},
		{
			name:           "forged signature is accepted - should fail nip01-roundtrip",
			relay:          fakeRelay{acceptsForged: true},
			expectedOutput: map[string]string{"nip11-info": "", "nip01-roundtrip": `relay accepted forged event signature: msg=""`},
		},
		{
			name:           "relay returns a kind that only looks right in 16 bits - should fail nip01-roundtrip",
			relay:          fakeRelay{wire: swapText(`"kind":1,`, `"kind":65537,`)},
			expectedOutput: map[string]string{"nip11-info": "", "nip01-roundtrip": "query event: kind must be a number from 0 to 65535"},
		},
		{
			name:           "auth relay returns a malformed id - should fail nip42-auth",
			requireAuth:    true,
			relay:          fakeRelay{auth: true, wire: swapText(`"id":"`, `"id":"p`)},
			expectedOutput: map[string]string{"nip11-info": "", "nip42-auth": `authenticated REQ query failed: got="` + strings.Repeat("0", 64) + `" err=id must be 64 lowercase hex digits`},
		},
		{
			name:           "auth relay that enforces nip42 - should pass nip42-auth",
			requireAuth:    true,
			relay:          fakeRelay{auth: true},
			expectedOutput: map[string]string{"nip11-info": "", "nip42-auth": ""},
		},
		{
			name:           "auth relay that lets anyone write - should fail nip42-auth",
			requireAuth:    true,
			relay:          fakeRelay{auth: true, unguarded: true},
			expectedOutput: map[string]string{"nip11-info": "", "nip42-auth": `expected auth-required EVENT rejection, got ok=true msg="" err=<nil>`},
		},
	}

	for _, tc := range tt {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(tc.relay)
			defer srv.Close()
			env := lab.Env{Parts: mustParts("khatru"), Relay: lab.RelayKhatru, Endpoints: lab.Endpoints{
				NostrRelayHTTP: srv.URL, NostrRelayWS: "ws" + strings.TrimPrefix(srv.URL, "http"),
			}}

			output := make(map[string]string)
			for _, r := range RunAll(context.Background(), env, Options{RequireAuth: tc.requireAuth}) {
				output[r.Check] = ""
				if r.Err != nil {
					output[r.Check] = r.Err.Error()
				}
				assert.Equal(t, r.Err == nil, r.Passed)
			}
			assert.Equal(t, tc.expectedOutput, output)
		})
	}
}

func TestRunAll_BitcoindDown(t *testing.T) {
	cln := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"blockheight":125,"network":"regtest","channels":[{"state":"CHANNELD_NORMAL","peer_id":"bob"}]}`))
	}))
	defer cln.Close()
	env := lab.Env{Parts: mustParts("bitcoind", "cln", "strfry"), Endpoints: lab.Endpoints{
		BitcoindRPC: "http://127.0.0.1:1", BitcoindZMQBlock: "tcp://127.0.0.1:1", BitcoindZMQTx: "tcp://127.0.0.1:1",
		CLNAliceREST: cln.URL, CLNBobREST: cln.URL, NostrRelayHTTP: "http://127.0.0.1:1", NostrRelayWS: "ws://127.0.0.1:1",
	}}

	output := make(map[string]string)
	for _, r := range RunAll(context.Background(), env, Options{}) {
		if strings.Contains(r.Seam, "cln") {
			output[r.Check] = r.Err.Error()
		}
	}
	const notProven = "not proven: bitcoind gave no chain tip in this run"
	assert.Equal(t, map[string]string{"sync-and-channel": notProven, "bolt11-payment": notProven}, output)
}

func TestRunAll_RecordsImages(t *testing.T) {
	env := lab.Env{
		Parts: mustParts("strfry"), Relay: lab.RelayStrfry,
		Manifest: versions.Manifest{Components: map[string]versions.Component{"strfry": {Repository: "dockurr/strfry", Tag: "1.0.4"}}},
	}
	var output []string
	for _, r := range RunAll(context.Background(), env, Options{}) {
		output = append(output, r.Images)
	}
	assert.Equal(t, []string{"strfry=dockurr/strfry:1.0.4", "strfry=dockurr/strfry:1.0.4"}, output)
}

func TestFailComponent(t *testing.T) {
	tt := []struct {
		name           string
		component      string
		expectedOutput []string
	}{
		{
			name:           "bitcoind fails - should fail everything built on it and leave the relay alone",
			component:      "bitcoind",
			expectedOutput: []string{"rpc-and-mine", "zmq-endpoints", "sync-and-channel", "bolt11-payment"},
		},
		{name: "cln fails - should leave bitcoind and the relay alone", component: "cln", expectedOutput: []string{"sync-and-channel", "bolt11-payment"}},
		{name: "relay fails - should fail only the relay contracts", component: "strfry", expectedOutput: []string{"nip11-info", "nip01-roundtrip", "traefik-relay-route"}},
	}

	cause := errors.New("boom")
	for _, tc := range tt {
		t.Run(tc.name, func(t *testing.T) {
			env := lab.Env{Parts: mustParts("bitcoind", "cln", "strfry"), Relay: lab.RelayStrfry}
			var output []string
			for _, r := range FailComponent(env, Options{CheckIngress: true}, tc.component, cause) {
				output = append(output, r.Check)
				assert.False(t, r.Passed)
				require.EqualError(t, r.Err, "boom")
			}
			assert.Equal(t, tc.expectedOutput, output)
		})
	}
}

type fakeRelay struct {
	infoStatus    int
	forgetful     bool
	acceptsForged bool
	auth          bool
	unguarded     bool
	wire          func(string) string
}

func (f fakeRelay) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if !websocket.IsWebSocketUpgrade(r) {
		if f.infoStatus != 0 {
			w.WriteHeader(f.infoStatus)
			_, _ = w.Write([]byte("down"))
			return
		}
		_, _ = w.Write([]byte(`{"name":"fake","supported_nips":[1,11,42]}`))
		return
	}
	conn, err := (&websocket.Upgrader{}).Upgrade(w, r, nil)
	if err != nil {
		return
	}
	defer conn.Close()
	if f.auth {
		_ = conn.WriteJSON([]any{"AUTH", "challenge"})
	}
	guarded := f.auth && !f.unguarded
	stored := make(map[nostr.ID]nostr.Event)
	for {
		var frame []json.RawMessage
		if err := conn.ReadJSON(&frame); err != nil {
			return
		}
		var verb, sub string
		_ = json.Unmarshal(frame[0], &verb)
		switch verb {
		case "AUTH":
			guarded = false
			_ = conn.WriteJSON([]any{"OK", "auth", true, ""})
		case "EVENT":
			var ev nostr.Event
			_ = json.Unmarshal(frame[1], &ev)
			valid := ev.VerifySignature()
			switch {
			case guarded:
				_ = conn.WriteJSON([]any{"OK", ev.ID, false, "auth-required: log in"})
			case !valid && !f.acceptsForged:
				_ = conn.WriteJSON([]any{"OK", ev.ID, false, "invalid: bad signature"})
			default:
				stored[ev.ID] = ev
				_ = conn.WriteJSON([]any{"OK", ev.ID, true, ""})
			}
		case "REQ":
			_ = json.Unmarshal(frame[1], &sub)
			if guarded {
				_ = conn.WriteJSON([]any{"CLOSED", sub, "auth-required: log in"})
				continue
			}
			var filter nostr.Filter
			_ = json.Unmarshal(frame[2], &filter)
			if ev, ok := stored[filter.IDs[0]]; ok && !f.forgetful {
				raw := ev.String()
				if f.wire != nil {
					raw = f.wire(raw)
				}
				_ = conn.WriteMessage(websocket.TextMessage, []byte(`["EVENT","`+sub+`",`+raw+`]`))
			}
			_ = conn.WriteJSON([]any{"EOSE", sub})
		}
	}
}
