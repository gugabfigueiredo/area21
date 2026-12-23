package main

import (
	"encoding/json"
	"errors"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"

	"fiatjaf.com/nostr"
	"github.com/gugabfigueiredo/area21/internal/nostrwire"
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
		kind          nostr.Kind
		tags          nostr.Tags
		breakIt       func(*nostr.Event)
		edit          *strings.Replacer
		expectedError error
	}{
		{name: "minimal request - should be accepted", tags: base},
		{name: "request for a note and an addressable event - should be accepted", tags: append(slices.Clone(base), nostr.Tag{"e", noteID}, nostr.Tag{"a", "30023:" + recipient + ":slug"}, nostr.Tag{"k", "30023"})},
		{name: "request without an amount - should be accepted", tags: nostr.Tags{{"relays", testRelay}, {"p", recipient}}},
		{name: "P tag names the receipt key - should be accepted", tags: append(slices.Clone(base), nostr.Tag{"P", signer})},
		{name: "text that is not JSON - should be refused", raw: "zap", expectedError: errors.New("zap request is not a nostr event: event is not a JSON object")},
		{name: "another event kind - should be refused", kind: nostr.KindTextNote, tags: base, expectedError: errors.New("zap request has kind 1, want 9734")},
		{name: "content changed after signing - should be refused", tags: base, breakIt: func(ev *nostr.Event) { ev.Content = "forged" }, expectedError: errors.New("zap request signature is not valid")},
		{name: "kind that only looks like a zap request in 16 bits - should be refused", tags: base, edit: strings.NewReplacer(`"kind":9734`, `"kind":75270`), expectedError: errors.New("zap request is not a nostr event: kind must be a number from 0 to 65535")},
		{name: "wrong kind hidden behind a second field in capitals - should be refused", tags: base, edit: strings.NewReplacer(`"kind":9734`, `"kind":75270,"Kind":9734`), expectedError: errors.New("zap request is not a nostr event: event must have exactly the 7 fields of NIP-01")},
		{name: "public key in capitals - should be refused", tags: base, edit: strings.NewReplacer(pubKey(t, senderKey), strings.ToUpper(pubKey(t, senderKey))), expectedError: errors.New("zap request is not a nostr event: pubkey must be 64 lowercase hex digits")},
		{name: "id has extra letters - should be refused", tags: base, edit: strings.NewReplacer(`"id":"`, `"id":"zz`), expectedError: errors.New("zap request is not a nostr event: id must be 64 lowercase hex digits")},
		{name: "signature has extra digits - should be refused", tags: base, edit: strings.NewReplacer(`"sig":"`, `"sig":"00`), expectedError: errors.New("zap request is not a nostr event: sig must be 128 lowercase hex digits")},
		{name: "signature for other content - should be refused", tags: base, breakIt: func(ev *nostr.Event) { ev.Content = "forged"; ev.SetID() }, expectedError: errors.New("zap request signature is not valid")},
		{name: "id of another event - should be refused", tags: base, breakIt: func(ev *nostr.Event) { ev.ID = nostr.MustIDFromHex(noteID) }, expectedError: errors.New("zap request signature is not valid")},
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
				if tc.edit != nil {
					raw = tc.edit.Replace(raw)
				}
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
	receipt, err := newZapReceipt(request, "raw request", invoice{Request: "lnbcrt1", Hash: "aa"}, invoiceState{SettledAt: 1700000000, Preimage: "bb"}, nostr.MustSecretKeyFromHex(serviceKey))
	require.NoError(t, err)
	assert.True(t, receipt.VerifySignature())
	assert.True(t, receipt.CheckID())
	receipt.ID, receipt.Sig = nostr.ZeroID, [64]byte{}
	assert.Equal(t, nostr.Event{
		PubKey:    nostr.MustSecretKeyFromHex(serviceKey).Public(),
		CreatedAt: 1700000000,
		Kind:      nostr.KindZap,
		Tags: nostr.Tags{
			{"p", recipient}, {"P", pubKey(t, senderKey)}, {"e", noteID}, {"a", "30023:" + recipient + ":slug"}, {"k", "30023"},
			{"bolt11", "lnbcrt1"}, {"description", "raw request"}, {"preimage", "bb"},
		},
	}, receipt)
}

func signed(t *testing.T, kind nostr.Kind, tags nostr.Tags) nostr.Event {
	t.Helper()
	ev := nostr.Event{Kind: kind, CreatedAt: 1700000000, Content: "great <note>", Tags: tags}
	require.NoError(t, ev.Sign(nostr.MustSecretKeyFromHex(senderKey)))
	return ev
}

func pubKey(t *testing.T, key string) string {
	t.Helper()
	return nostr.MustSecretKeyFromHex(key).Public().Hex()
}

func TestZap_ControlCharacters(t *testing.T) {
	raw, err := os.ReadFile("../../internal/nostrwire/testdata/control-characters.json")
	require.NoError(t, err)
	key := nostr.MustSecretKeyFromHex(serviceKey)
	request, err := parseZapRequest(string(raw), 21000, key.Public().Hex())
	require.NoError(t, err)

	receipt, err := newZapReceipt(request, string(raw), invoice{Request: "lnbcrt1"}, invoiceState{SettledAt: 1700000000, Preimage: "bb"}, key)
	require.NoError(t, err)
	assert.Equal(t, "1\f\b\x1f", tagValue(receipt, "k"))
	assert.True(t, nostrwire.Verify(receipt))
}
