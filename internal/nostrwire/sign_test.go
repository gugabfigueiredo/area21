package nostrwire

import (
	"os"
	"strings"
	"testing"

	"fiatjaf.com/nostr"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestSign_ControlCharacters(t *testing.T) {
	raw, err := os.ReadFile("testdata/control-characters.json")
	require.NoError(t, err)
	expectedOutput, err := DecodeEvent(raw)
	require.NoError(t, err)
	assert.True(t, Verify(expectedOutput))

	output := expectedOutput
	output.ID, output.PubKey, output.Sig = nostr.ID{}, nostr.PubKey{}, [64]byte{}
	require.NoError(t, Sign(&output, nostr.MustSecretKeyFromHex(strings.Repeat("a9", 32))))
	assert.True(t, Verify(output))
	output.Sig = expectedOutput.Sig
	assert.Equal(t, expectedOutput, output)
}

func TestVerify(t *testing.T) {
	tt := []struct {
		name           string
		change         func(*nostr.Event)
		expectedOutput bool
	}{
		{name: "signed event - should be valid", change: func(*nostr.Event) {}, expectedOutput: true},
		{name: "id of another event - should not be valid", change: func(ev *nostr.Event) { ev.ID = nostr.ID{1} }},
		{name: "content changed, id kept - should not be valid", change: func(ev *nostr.Event) { ev.Content = "forged" }},
		{name: "content and id changed - should not be valid", change: func(ev *nostr.Event) { ev.Content = "forged"; ev.ID = EventID(*ev) }},
		{name: "public key is not on the curve - should not be valid", change: func(ev *nostr.Event) { ev.PubKey = nostr.PubKey{31: 5}; ev.ID = EventID(*ev) }},
		{name: "signature is out of range - should not be valid", change: func(ev *nostr.Event) {
			for i := range ev.Sig {
				ev.Sig[i] = 0xff
			}
		}},
	}
	for _, tc := range tt {
		t.Run(tc.name, func(t *testing.T) {
			ev := nostr.Event{CreatedAt: 1700000000, Kind: 1, Content: "hello"}
			require.NoError(t, Sign(&ev, nostr.Generate()))
			tc.change(&ev)
			assert.Equal(t, tc.expectedOutput, Verify(ev))
		})
	}
}

func TestSign_MatchesLibraryOnPlainText(t *testing.T) {
	ev := nostr.Event{CreatedAt: 1700000000, Kind: 65535, Tags: nostr.Tags{{"a", ""}, {}, {"b"}}, Content: "ol\u00e1 <&> \"\\\n\r\t\u007f\u2028"}
	require.NoError(t, Sign(&ev, nostr.Generate()))
	assert.True(t, ev.CheckID())
	assert.True(t, ev.VerifySignature())
}
