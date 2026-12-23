package main

import (
	"encoding/json"
	"errors"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/nbd-wtf/go-nostr"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	senderKey  = "0000000000000000000000000000000000000000000000000000000000000001"
	serviceKey = "0000000000000000000000000000000000000000000000000000000000000002"
	testRelay  = "ws://nostr-relay:7777"
)

var (
	recipient = strings.Repeat("ab", 32)
	noteID    = strings.Repeat("cd", 32)
)

func TestParseZapRequest(t *testing.T) {
	signer := pubKey(t, serviceKey)
	base := nostr.Tags{{"relays", testRelay}, {"p", recipient}, {"amount", "21000"}}
	tt := []struct {
		name          string
		raw           string
		kind          int
		tags          nostr.Tags
		breakIt       func(*nostr.Event)
		expectedError error
	}{
		{name: "minimal request - should be accepted", tags: base},
		{name: "request for a note and an addressable event - should be accepted", tags: append(slices.Clone(base), nostr.Tag{"e", noteID}, nostr.Tag{"a", "30023:" + recipient + ":slug"}, nostr.Tag{"k", "30023"})},
		{name: "request without an amount - should be accepted", tags: nostr.Tags{{"relays", testRelay}, {"p", recipient}}},
		{name: "P tag names the receipt key - should be accepted", tags: append(slices.Clone(base), nostr.Tag{"P", signer})},
		{name: "text that is not JSON - should be refused", raw: "zap", expectedError: errors.New("zap request is not a nostr event")},
		{name: "another event kind - should be refused", kind: nostr.KindTextNote, tags: base, expectedError: errors.New("zap request has kind 1, want 9734")},
		{name: "content changed after signing - should be refused", tags: base, breakIt: func(ev *nostr.Event) { ev.Content = "forged" }, expectedError: errors.New("zap request signature is not valid")},
		{name: "id of another event - should be refused", tags: base, breakIt: func(ev *nostr.Event) { ev.ID = noteID }, expectedError: errors.New("zap request signature is not valid")},
		{name: "no tags - should be refused", expectedError: errors.New("zap request has 0 p tags, want 1")},
		{name: "two recipients - should be refused", tags: append(slices.Clone(base), nostr.Tag{"p", noteID}), expectedError: errors.New("zap request has 2 p tags, want 1")},
		{name: "recipient is not a key - should be refused", tags: nostr.Tags{{"relays", testRelay}, {"p", "alice"}}, expectedError: errors.New("zap request p tag is not a public key")},
		{name: "two notes - should be refused", tags: append(slices.Clone(base), nostr.Tag{"e", noteID}, nostr.Tag{"e", recipient}), expectedError: errors.New("zap request must have at most one valid e tag")},
		{name: "e tag without a value - should be refused", tags: append(slices.Clone(base), nostr.Tag{"e"}), expectedError: errors.New("zap request must have at most one valid e tag")},
		{name: "no relays - should be refused", tags: nostr.Tags{{"p", recipient}}, expectedError: errors.New("zap request names no ws:// or wss:// relay for the receipt")},
		{name: "relay is an http address - should be refused", tags: nostr.Tags{{"relays", "http://nostr-relay"}, {"p", recipient}}, expectedError: errors.New("zap request names no ws:// or wss:// relay for the receipt")},
		{name: "signed for another amount - should be refused", tags: nostr.Tags{{"relays", testRelay}, {"p", recipient}, {"amount", "1000"}}, expectedError: errors.New(`zap request amount "1000" differs from the amount parameter 21000`)},
		{name: "a tag is not a coordinate - should be refused", tags: append(slices.Clone(base), nostr.Tag{"a", "slug"}), expectedError: errors.New("zap request a tag is not an event coordinate")},
		{name: "P tag names another key - should be refused", tags: append(slices.Clone(base), nostr.Tag{"P", recipient}), expectedError: errors.New("zap request P tag must be the key that signs the receipt")},
		{name: "two P tags - should be refused", tags: append(slices.Clone(base), nostr.Tag{"P", signer}, nostr.Tag{"P", signer}), expectedError: errors.New("zap request P tag must be the key that signs the receipt")},
	}
	for _, tc := range tt {
		t.Run(tc.name, func(t *testing.T) {
			var expected nostr.Event
			raw := tc.raw
			if raw == "" {
				kind := tc.kind
				if kind == 0 {
					kind = nostr.KindZapRequest
				}
				ev := signed(t, kind, tc.tags)
				if tc.breakIt != nil {
					tc.breakIt(&ev)
				}
				raw = ev.String()
				if tc.expectedError == nil {
					require.NoError(t, json.Unmarshal([]byte(raw), &expected))
				}
			}
			output, err := parseZapRequest(raw, 21000, signer)
			if tc.expectedError != nil {
				require.EqualError(t, err, tc.expectedError.Error())
			} else {
				require.NoError(t, err)
			}
			assert.Equal(t, expected, output)
		})
	}
}

func TestRelaysOf(t *testing.T) {
	many := nostr.Tag{"relays", testRelay, testRelay, "http://not-a-relay"}
	var expected []string
	for i := range 20 {
		relay := "ws://relay-" + strconv.Itoa(i)
		many = append(many, relay)
		expected = append(expected, relay)
	}
	assert.Equal(t, append([]string{testRelay}, expected[:maxReceiptRelays-1]...), relaysOf(nostr.Event{Tags: nostr.Tags{many}}))
}

func TestNewZapReceipt(t *testing.T) {
	request := signed(t, nostr.KindZapRequest, nostr.Tags{
		{"relays", testRelay}, {"p", recipient}, {"e", noteID}, {"a", "30023:" + recipient + ":slug"}, {"k", "30023"},
	})
	receipt, err := newZapReceipt(request, "raw request", invoice{Request: "lnbcrt1", Hash: "aa"}, invoiceState{SettledAt: 1700000000, Preimage: "bb"}, serviceKey)
	require.NoError(t, err)
	valid, err := receipt.CheckSignature()
	require.NoError(t, err)
	assert.True(t, valid)
	assert.True(t, receipt.CheckID())
	receipt.ID, receipt.Sig = "", ""
	assert.Equal(t, nostr.Event{
		PubKey:    pubKey(t, serviceKey),
		CreatedAt: 1700000000,
		Kind:      nostr.KindZap,
		Tags: nostr.Tags{
			{"p", recipient}, {"P", pubKey(t, senderKey)}, {"e", noteID}, {"a", "30023:" + recipient + ":slug"}, {"k", "30023"},
			{"bolt11", "lnbcrt1"}, {"description", "raw request"}, {"preimage", "bb"},
		},
	}, receipt)
}

func signed(t *testing.T, kind int, tags nostr.Tags) nostr.Event {
	t.Helper()
	ev := nostr.Event{Kind: kind, CreatedAt: 1700000000, Content: "great <note>", Tags: tags}
	require.NoError(t, ev.Sign(senderKey))
	return ev
}

func pubKey(t *testing.T, key string) string {
	t.Helper()
	pub, err := nostr.GetPublicKey(key)
	require.NoError(t, err)
	return pub
}
