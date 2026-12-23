package main

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"fiatjaf.com/nostr"
	"github.com/gorilla/websocket"
	"github.com/gugabfigueiredo/area21/internal/nostrwire"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestRelayServer_NIP11AndNIP01(t *testing.T) {
	srv := httptest.NewServer(newRelayServer(relayConfig{}, slog.New(slog.DiscardHandler)).handler())
	defer srv.Close()

	req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, srv.URL, nil)
	require.NoError(t, err)
	req.Header.Set("Accept", "application/nostr+json")
	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	defer resp.Body.Close()

	var doc struct {
		Name          string `json:"name"`
		SupportedNIPs []int  `json:"supported_nips"`
	}
	require.NoError(t, json.NewDecoder(resp.Body).Decode(&doc))
	assert.Equal(t, "area21-relay", doc.Name)
	assert.Equal(t, []int{1, 11, 42}, doc.SupportedNIPs)

	wsURL := "ws" + strings.TrimPrefix(srv.URL, "http")
	conn, _, err := websocket.DefaultDialer.Dial(wsURL, nil)
	require.NoError(t, err)
	defer conn.Close()

	sk := nostr.Generate()
	pk := sk.Public()

	older := nostr.Event{PubKey: pk, CreatedAt: nostr.Timestamp(time.Now().Unix() - 10), Kind: nostr.KindTextNote, Content: "older"}
	require.NoError(t, older.Sign(sk))
	newer := nostr.Event{PubKey: pk, CreatedAt: nostr.Now(), Kind: nostr.KindTextNote, Content: "newer"}
	require.NoError(t, newer.Sign(sk))

	for _, ev := range []nostr.Event{older, newer, newer} {
		require.NoError(t, conn.WriteJSON([]any{"EVENT", ev}))
		var okFrame []any
		require.NoError(t, conn.ReadJSON(&okFrame))
		assert.Equal(t, "OK", okFrame[0])
		assert.Equal(t, true, okFrame[2])
	}

	got := queryEvents(t, conn, "limit1", nostr.Filter{Authors: []nostr.PubKey{pk}, Limit: 1})
	require.Len(t, got, 1)
	assert.Equal(t, newer.ID, got[0].ID)

	all := queryEvents(t, conn, "all", nostr.Filter{Authors: []nostr.PubKey{pk}})
	require.Len(t, all, 2)
}

func TestRelayServer_NIP42AuthRequired(t *testing.T) {
	srv := httptest.NewServer(newRelayServer(relayConfig{RequireAuth: true}, slog.New(slog.DiscardHandler)).handler())
	defer srv.Close()

	wsURL := "ws" + strings.TrimPrefix(srv.URL, "http")
	conn, _, err := websocket.DefaultDialer.Dial(wsURL, nil)
	require.NoError(t, err)
	defer conn.Close()

	var challengeFrame []string
	require.NoError(t, conn.ReadJSON(&challengeFrame))
	require.Len(t, challengeFrame, 2)
	assert.Equal(t, "AUTH", challengeFrame[0])

	sk := nostr.Generate()
	pk := sk.Public()
	note := nostr.Event{PubKey: pk, CreatedAt: nostr.Now(), Kind: nostr.KindTextNote, Content: "secret"}
	require.NoError(t, note.Sign(sk))

	require.NoError(t, conn.WriteJSON([]any{"EVENT", note}))
	var rejectFrame []any
	require.NoError(t, conn.ReadJSON(&rejectFrame))
	assert.Equal(t, false, rejectFrame[2])
	assert.True(t, strings.HasPrefix(rejectFrame[3].(string), "auth-required:"))

	require.NoError(t, conn.WriteJSON([]any{"REQ", "s1", nostr.Filter{IDs: []nostr.ID{note.ID}}}))
	var closedFrame []string
	require.NoError(t, conn.ReadJSON(&closedFrame))
	assert.Equal(t, "CLOSED", closedFrame[0])
	assert.True(t, strings.HasPrefix(closedFrame[2], "auth-required:"))

	authEv := nostr.Event{
		PubKey:    pk,
		CreatedAt: nostr.Now(),
		Kind:      nostr.KindClientAuthentication,
		Tags:      nostr.Tags{{"relay", wsURL}, {"challenge", challengeFrame[1]}},
	}
	require.NoError(t, authEv.Sign(sk))

	require.NoError(t, conn.WriteJSON([]any{"EVENT", authEv}))
	var kind22242Reject []any
	require.NoError(t, conn.ReadJSON(&kind22242Reject))
	assert.Equal(t, false, kind22242Reject[2])

	require.NoError(t, conn.WriteJSON([]any{"AUTH", authEv}))
	var authOK []any
	require.NoError(t, conn.ReadJSON(&authOK))
	assert.Equal(t, true, authOK[2])

	require.NoError(t, conn.WriteJSON([]any{"EVENT", note}))
	var eventOK []any
	require.NoError(t, conn.ReadJSON(&eventOK))
	assert.Equal(t, true, eventOK[2])

	healthResp, err := http.Get(srv.URL + "/healthz")
	require.NoError(t, err)
	defer healthResp.Body.Close()
	body, _ := io.ReadAll(healthResp.Body)
	assert.Equal(t, "ok\n", string(body))

	metricsResp, err := http.Get(srv.URL + "/metrics")
	require.NoError(t, err)
	defer metricsResp.Body.Close()
	metricsBody, _ := io.ReadAll(metricsResp.Body)
	metricsText := string(metricsBody)
	assert.Contains(t, metricsText, "area21_relay_connections_active 1\n")
	assert.Contains(t, metricsText, "area21_relay_stored_events 1\n")
	assert.Contains(t, metricsText, "area21_relay_events_total{outcome=\"accepted\"} 1\n")
	assert.Contains(t, metricsText, "area21_relay_events_total{outcome=\"rejected\"} 2\n")
	assert.Contains(t, metricsText, "area21_relay_auth_total{outcome=\"challenge\"} 1\n")
	assert.Contains(t, metricsText, "area21_relay_auth_total{outcome=\"success\"} 1\n")
}

func queryEvents(t *testing.T, conn *websocket.Conn, subID string, f nostr.Filter) []nostr.Event {
	t.Helper()
	require.NoError(t, conn.WriteJSON([]any{"REQ", subID, f}))
	var out []nostr.Event
	for {
		var frame []json.RawMessage
		require.NoError(t, conn.ReadJSON(&frame))
		var verb string
		require.NoError(t, json.Unmarshal(frame[0], &verb))
		switch verb {
		case "EVENT":
			var ev nostr.Event
			require.NoError(t, json.Unmarshal(frame[2], &ev))
			out = append(out, ev)
		case "EOSE":
			return out
		}
	}
}

func TestRelayServer_RefusesForgedEvents(t *testing.T) {
	tt := []struct {
		name  string
		forge func(*nostr.Event)
	}{
		{name: "id of another event - should be refused", forge: func(ev *nostr.Event) { ev.ID = nostr.ID{1} }},
		{name: "signature for other content - should be refused", forge: func(ev *nostr.Event) { ev.Content = "forged"; ev.SetID() }},
	}
	for _, tc := range tt {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(newRelayServer(relayConfig{}, slog.New(slog.DiscardHandler)).handler())
			defer srv.Close()
			conn, _, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(srv.URL, "http"), nil)
			require.NoError(t, err)
			defer conn.Close()
			ev := nostr.Event{CreatedAt: nostr.Now(), Kind: nostr.KindTextNote}
			require.NoError(t, ev.Sign(nostr.Generate()))
			tc.forge(&ev)
			require.NoError(t, conn.WriteJSON([]any{"EVENT", ev}))
			var frame []any
			require.NoError(t, conn.ReadJSON(&frame))
			assert.Equal(t, []any{"OK", ev.ID.Hex(), false, "invalid: bad event id or signature"}, frame)
		})
	}
}

func TestRelayServer_RefusesMalformedEvents(t *testing.T) {
	ev := nostr.Event{CreatedAt: nostr.Now(), Kind: nostr.KindTextNote}
	require.NoError(t, ev.Sign(nostr.MustSecretKeyFromHex(strings.Repeat("a9", 32))))
	id, pubKey := ev.ID.Hex(), ev.PubKey.Hex()

	tt := []struct {
		name          string
		from, to      string
		expectedID    string
		expectedError string
	}{
		{name: "kind that only looks right in 16 bits - should be refused", from: `"kind":1,`, to: `"kind":65537,`, expectedID: id, expectedError: "invalid: kind must be a number from 0 to 65535"},
		{name: "public key in capitals - should be refused", from: pubKey, to: strings.ToUpper(pubKey), expectedID: id, expectedError: "invalid: pubkey must be 64 lowercase hex digits"},
		{name: "short id - should be refused and named as sent", from: id, to: id[:62], expectedID: id[:62], expectedError: "invalid: id must be 64 lowercase hex digits"},
	}
	for _, tc := range tt {
		for _, verb := range []string{"EVENT", "AUTH"} {
			t.Run(verb+" "+tc.name, func(t *testing.T) {
				conn := dialRelay(t, relayConfig{})
				raw := strings.Replace(ev.String(), tc.from, tc.to, 1)
				require.NoError(t, conn.WriteMessage(websocket.TextMessage, []byte(`["`+verb+`",`+raw+`]`)))
				var frame []any
				require.NoError(t, conn.ReadJSON(&frame))
				assert.Equal(t, []any{"OK", tc.expectedID, false, tc.expectedError}, frame)
			})
		}
	}
}

func TestRelayServer_Auth(t *testing.T) {
	validTags := func(c string) nostr.Tags { return nostr.Tags{{"relay", "ws://r"}, {"challenge", c}} }
	tt := []struct {
		name           string
		tags           func(challenge string) nostr.Tags
		change         func(*nostr.Event)
		expectedOutput string
	}{
		{name: "right challenge and relay - should be accepted", tags: validTags},
		{name: "changed after signing - should be refused", tags: validTags, change: func(ev *nostr.Event) { ev.Content = "forged"; ev.ID = nostrwire.EventID(*ev) }, expectedOutput: "invalid: bad auth signature or kind"},
		{name: "signed as a plain note - should be refused", tags: validTags, change: func(ev *nostr.Event) { ev.Kind = nostr.KindTextNote; _ = nostrwire.Sign(ev, nostr.Generate()) }, expectedOutput: "invalid: bad auth signature or kind"},
		{name: "empty challenge before the right one - should be refused", tags: func(c string) nostr.Tags {
			return nostr.Tags{{"relay", "ws://r"}, {"challenge"}, {"challenge", c}}
		}, expectedOutput: "restricted: challenge mismatch"},
		{name: "empty relay before a real one - should be refused", tags: func(c string) nostr.Tags {
			return nostr.Tags{{"relay"}, {"relay", "ws://r"}, {"challenge", c}}
		}, expectedOutput: "invalid: missing relay tag"},
		{name: "no challenge - should be refused", tags: func(string) nostr.Tags { return nostr.Tags{{"relay", "ws://r"}} }, expectedOutput: "restricted: challenge mismatch"},
	}
	for _, tc := range tt {
		t.Run(tc.name, func(t *testing.T) {
			conn := dialRelay(t, relayConfig{RequireAuth: true})
			var challenge []string
			require.NoError(t, conn.ReadJSON(&challenge))
			ev := nostr.Event{CreatedAt: nostr.Now(), Kind: nostr.KindClientAuthentication, Tags: tc.tags(challenge[1])}
			require.NoError(t, ev.Sign(nostr.Generate()))
			if tc.change != nil {
				tc.change(&ev)
			}
			require.NoError(t, conn.WriteJSON([]any{"AUTH", ev}))
			var frame []any
			require.NoError(t, conn.ReadJSON(&frame))
			assert.Equal(t, []any{"OK", ev.ID.Hex(), tc.expectedOutput == "", tc.expectedOutput}, frame)
		})
	}
}

func TestRelayServer_Filters(t *testing.T) {
	ev := nostr.Event{CreatedAt: 1700000000, Kind: nostr.KindTextNote, Tags: nostr.Tags{{"t", "x"}}}
	require.NoError(t, ev.Sign(nostr.MustSecretKeyFromHex(strings.Repeat("a9", 32))))
	id, pubKey := ev.ID.Hex(), ev.PubKey.Hex()

	tt := []struct {
		name           string
		filter         string
		expectedOutput []string
	}{
		{name: "empty filter - should return the event", filter: `{}`, expectedOutput: []string{"EVENT", "EOSE"}},
		{name: "every field matches - should return the event", filter: `{"ids":["` + id + `"],"authors":["` + pubKey + `"],"kinds":[1],"since":1700000000,"until":1700000000,"limit":1,"#t":["x"],"search":"y"}`, expectedOutput: []string{"EVENT", "EOSE"}},
		{name: "null fields - should be ignored", filter: `{"ids":null,"until":null,"#t":null}`, expectedOutput: []string{"EVENT", "EOSE"}},
		{name: "until the start of 1970 - should return nothing", filter: `{"until":0}`, expectedOutput: []string{"EOSE"}},
		{name: "until a second too early - should return nothing", filter: `{"until":1699999999}`, expectedOutput: []string{"EOSE"}},
		{name: "since a second too late - should return nothing", filter: `{"since":1700000001}`, expectedOutput: []string{"EOSE"}},
		{name: "empty list of ids - should return nothing", filter: `{"ids":[]}`, expectedOutput: []string{"EOSE"}},
		{name: "another author - should return nothing", filter: `{"authors":["` + id + `"]}`, expectedOutput: []string{"EOSE"}},
		{name: "another tag value - should return nothing", filter: `{"#t":["y"]}`, expectedOutput: []string{"EOSE"}},
		{name: "kind that only looks right in 16 bits - should be refused", filter: `{"kinds":[65537]}`, expectedOutput: []string{"CLOSED"}},
		{name: "author in capitals - should be refused", filter: `{"authors":["` + strings.ToUpper(pubKey) + `"]}`, expectedOutput: []string{"CLOSED"}},
		{name: "short id - should be refused", filter: `{"ids":["` + id[:10] + `"]}`, expectedOutput: []string{"CLOSED"}},
		{name: "null id in the list - should be refused", filter: `{"ids":[null]}`, expectedOutput: []string{"CLOSED"}},
		{name: "date is text - should be refused", filter: `{"since":"x"}`, expectedOutput: []string{"CLOSED"}},
		{name: "limit is text - should be refused", filter: `{"limit":"x"}`, expectedOutput: []string{"CLOSED"}},
		{name: "tag value is not a list - should be refused", filter: `{"#t":"x"}`, expectedOutput: []string{"CLOSED"}},
		{name: "not an object - should be refused", filter: `[]`, expectedOutput: []string{"CLOSED"}},
	}
	for _, tc := range tt {
		t.Run(tc.name, func(t *testing.T) {
			conn := dialRelay(t, relayConfig{})
			require.NoError(t, conn.WriteJSON([]any{"EVENT", ev}))
			var ok []any
			require.NoError(t, conn.ReadJSON(&ok))
			require.Equal(t, []any{"OK", id, true, ""}, ok)
			require.NoError(t, conn.WriteMessage(websocket.TextMessage, []byte(`["REQ","s",`+tc.filter+`]`)))
			var output []string
			for len(output) == 0 || output[len(output)-1] == "EVENT" {
				var frame []any
				require.NoError(t, conn.ReadJSON(&frame))
				output = append(output, frame[0].(string))
			}
			assert.Equal(t, tc.expectedOutput, output)
		})
	}
}

func TestRelayServer_LiveFilterUntil(t *testing.T) {
	conn := dialRelay(t, relayConfig{})
	require.NoError(t, conn.WriteMessage(websocket.TextMessage, []byte(`["REQ","s",{"until":0}]`)))
	var frame []any
	require.NoError(t, conn.ReadJSON(&frame))
	require.Equal(t, []any{"EOSE", "s"}, frame)
	for range 2 {
		ev := nostr.Event{CreatedAt: nostr.Now(), Kind: nostr.KindTextNote}
		require.NoError(t, ev.Sign(nostr.Generate()))
		require.NoError(t, conn.WriteJSON([]any{"EVENT", ev}))
		require.NoError(t, conn.ReadJSON(&frame))
		assert.Equal(t, []any{"OK", ev.ID.Hex(), true, ""}, frame)
	}
}

func TestRelayServer_AcceptsControlCharacters(t *testing.T) {
	raw, err := os.ReadFile("../../internal/nostrwire/testdata/control-characters.json")
	require.NoError(t, err)
	conn := dialRelay(t, relayConfig{})
	require.NoError(t, conn.WriteMessage(websocket.TextMessage, []byte(`["EVENT",`+string(raw)+`]`)))
	var frame []any
	require.NoError(t, conn.ReadJSON(&frame))
	assert.Equal(t, []any{"OK", nostrwire.SentID(raw), true, ""}, frame)

	stored := queryEvents(t, conn, "s", nostr.Filter{})
	require.Len(t, stored, 1)
	assert.True(t, nostrwire.Verify(stored[0]))
}

func dialRelay(t *testing.T, cfg relayConfig) *websocket.Conn {
	t.Helper()
	srv := httptest.NewServer(newRelayServer(cfg, slog.New(slog.DiscardHandler)).handler())
	t.Cleanup(srv.Close)
	conn, _, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(srv.URL, "http"), nil)
	require.NoError(t, err)
	t.Cleanup(func() { _ = conn.Close() })
	require.NoError(t, conn.SetReadDeadline(time.Now().Add(10*time.Second)))
	return conn
}
