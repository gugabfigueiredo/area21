package main

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/nbd-wtf/go-nostr"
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

	sk := nostr.GeneratePrivateKey()
	pk, err := nostr.GetPublicKey(sk)
	require.NoError(t, err)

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

	got := queryEvents(t, conn, "limit1", nostr.Filter{Authors: []string{pk}, Limit: 1})
	require.Len(t, got, 1)
	assert.Equal(t, newer.ID, got[0].ID)

	all := queryEvents(t, conn, "all", nostr.Filter{Authors: []string{pk}})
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

	sk := nostr.GeneratePrivateKey()
	pk, err := nostr.GetPublicKey(sk)
	require.NoError(t, err)
	note := nostr.Event{PubKey: pk, CreatedAt: nostr.Now(), Kind: nostr.KindTextNote, Content: "secret"}
	require.NoError(t, note.Sign(sk))

	require.NoError(t, conn.WriteJSON([]any{"EVENT", note}))
	var rejectFrame []any
	require.NoError(t, conn.ReadJSON(&rejectFrame))
	assert.Equal(t, false, rejectFrame[2])
	assert.True(t, strings.HasPrefix(rejectFrame[3].(string), "auth-required:"))

	require.NoError(t, conn.WriteJSON([]any{"REQ", "s1", nostr.Filter{IDs: []string{note.ID}}}))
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
