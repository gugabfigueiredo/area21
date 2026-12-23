package nostrwire

import (
	"strings"
	"testing"

	"fiatjaf.com/nostr"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestDecodeEvent(t *testing.T) {
	event := nostr.Event{CreatedAt: 1700000000, Kind: 1, Tags: nostr.Tags{{"p", "x", ""}, {}}, Content: "ol\u00e1 <&> \"\\\n\u2028"}
	require.NoError(t, event.Sign(nostr.MustSecretKeyFromHex(strings.Repeat("a9", 32))))
	id, pubKey, sig := event.ID.Hex(), event.PubKey.Hex(), nostr.HexEncodeToString(event.Sig[:])
	swap := func(from, to string) func(string) string {
		return func(raw string) string { return strings.Replace(raw, from, to, 1) }
	}

	tt := []struct {
		name          string
		edit          func(string) string
		expectedError string
	}{
		{name: "event as the library writes it - should decode to the same event"},
		{name: "kind of 1 plus 65536 - should be refused", edit: swap(`"kind":1`, `"kind":65537`), expectedError: "kind must be a number from 0 to 65535"},
		{name: "kind of 1 minus 65536 - should be refused", edit: swap(`"kind":1`, `"kind":-65535`), expectedError: "kind must be a number from 0 to 65535"},
		{name: "id in capitals - should be refused", edit: swap(id, strings.ToUpper(id)), expectedError: "id must be 64 lowercase hex digits"},
		{name: "id is too short - should be refused", edit: swap(id, id[:62]), expectedError: "id must be 64 lowercase hex digits"},
		{name: "public key in capitals - should be refused", edit: swap(pubKey, strings.ToUpper(pubKey)), expectedError: "pubkey must be 64 lowercase hex digits"},
		{name: "public key with letters outside hex - should be refused", edit: swap(pubKey, "p"+pubKey[1:]), expectedError: "pubkey must be 64 lowercase hex digits"},
		{name: "public key is a number - should be refused", edit: swap(`"`+pubKey+`"`, "1"), expectedError: "pubkey must be 64 lowercase hex digits"},
		{name: "signature with letters outside hex - should be refused", edit: swap(sig, "q"+sig[1:]), expectedError: "sig must be 128 lowercase hex digits"},
		{name: "signature is too long - should be refused", edit: swap(sig, sig+"00"), expectedError: "sig must be 128 lowercase hex digits"},
		{name: "date is text - should be refused", edit: swap("1700000000", `"1700000000"`), expectedError: "created_at must be a whole number"},
		{name: "content is a number - should be refused", edit: swap(`"content":"`, `"content":1,"x":"`), expectedError: "event must have exactly the 7 fields of NIP-01"},
		{name: "tags are text - should be refused", edit: swap(`[["p","x",""],[]]`, `"p"`), expectedError: "tags must be lists of text"},
		{name: "null tag - should be refused", edit: swap(`,[]]`, `,null]`), expectedError: "tags must be lists of text"},
		{name: "null inside a tag - should be refused", edit: swap(`"x",""`, `"x",null`), expectedError: "tags must be lists of text"},
		{name: "null content - should be refused", edit: func(raw string) string {
			i, j := strings.Index(raw, `"content":`), strings.Index(raw, `,"sig"`)
			return raw[:i] + `"content":null` + raw[j:]
		}, expectedError: "content must be text"},
		{name: "extra field - should be refused", edit: swap("{", `{"x":1,`), expectedError: "event must have exactly the 7 fields of NIP-01"},
		{name: "second kind spelled with a capital - should be refused", edit: swap("{", `{"Kind":7,`), expectedError: "event must have exactly the 7 fields of NIP-01"},
		{name: "same field twice - should be refused", edit: swap("{", `{"kind":7,`), expectedError: "event has more than one kind"},
		{name: "data after the event - should be refused", edit: func(raw string) string { return raw + "{}" }, expectedError: "event is not a JSON object"},
		{name: "capital field in place of the real one - should be refused", edit: swap(`"kind"`, `"Kind"`), expectedError: "event has no kind"},
		{name: "text that is not UTF-8 - should be refused", edit: swap("ol", "ol\xff"), expectedError: "event is not UTF-8 text"},
		{name: "not an object - should be refused", edit: func(string) string { return "[]" }, expectedError: "event is not a JSON object"},
		{name: "null - should be refused", edit: func(string) string { return "null" }, expectedError: "event is not a JSON object"},
		{name: "cut short - should be refused", edit: func(raw string) string { return raw[:len(raw)-1] }, expectedError: "event is not a JSON object"},
	}
	for _, tc := range tt {
		t.Run(tc.name, func(t *testing.T) {
			raw, expectedOutput := event.String(), event
			if tc.edit != nil {
				edited := tc.edit(raw)
				require.NotEqual(t, raw, edited)
				raw, expectedOutput = edited, nostr.Event{}
			}
			output, err := DecodeEvent([]byte(raw))
			if tc.expectedError != "" {
				require.EqualError(t, err, tc.expectedError)
			} else {
				require.NoError(t, err)
			}
			assert.Equal(t, expectedOutput, output)
		})
	}
}

func TestSentID(t *testing.T) {
	tt := []struct {
		name           string
		input          string
		expectedOutput string
	}{
		{name: "malformed id - should come back as sent", input: `{"id":"AB"}`, expectedOutput: "AB"},
		{name: "second id in capitals - should be ignored", input: `{"id":"a","ID":"b"}`, expectedOutput: "a"},
		{name: "id is a number - should be empty", input: `{"id":1}`},
		{name: "not an object - should be empty", input: `[]`},
	}
	for _, tc := range tt {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.expectedOutput, SentID([]byte(tc.input)))
		})
	}
}
