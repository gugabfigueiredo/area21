package nwc

import (
	"testing"

	"fiatjaf.com/nostr"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestConnection_Read(t *testing.T) {
	wallet, client, stranger := nostr.Generate(), nostr.Generate(), nostr.Generate()
	theirs := Connection{Wallet: client.Public(), Secret: wallet}
	seal := func(encryption string) string {
		c := theirs
		c.Encryption = encryption
		content, err := c.Encrypt(`{"method":"get_info"}`)
		require.NoError(t, err)
		return content
	}
	for _, tc := range []struct {
		name           string
		secret         nostr.SecretKey
		content        string
		expectedOutput string
		expectedFail   bool
	}{
		{name: "NIP-44 text - should open it", secret: client, content: seal(modeNIP44), expectedOutput: `{"method":"get_info"}`},
		{name: "NIP-04 text - should open it", secret: client, content: seal(modeNIP04), expectedOutput: `{"method":"get_info"}`},
		{name: "text for somebody else - should fail", secret: stranger, content: seal(modeNIP44), expectedFail: true},
		{name: "nonsense - should fail", secret: client, content: "hello?iv=x", expectedFail: true},
		{name: "nothing - should fail", secret: client, expectedFail: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			output, err := Connection{Wallet: wallet.Public(), Secret: tc.secret, Encryption: "other"}.Read(tc.content)
			assert.Equal(t, tc.expectedFail, err != nil)
			assert.Equal(t, tc.expectedOutput, output)
		})
	}
}
