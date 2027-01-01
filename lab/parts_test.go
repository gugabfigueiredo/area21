package lab

import (
	"os"
	"testing"

	"github.com/gugabfigueiredo/area21/versions"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestParseParts(t *testing.T) {
	tt := []struct {
		name           string
		input          string
		expectedOutput []string
		expectedError  string
	}{
		{name: "one part - should accept it", input: "strfry", expectedOutput: []string{"strfry"}},
		{name: "a mix no profile has - should accept it", input: "bitcoind,khatru", expectedOutput: []string{"bitcoind", "khatru"}},
		{name: "any order, case and spacing - should give the deploy order", input: " Zap, khatru,LND ,cln,bitcoind", expectedOutput: []string{"bitcoind", "cln", "lnd", "khatru", "zap"}},
		{name: "every role filled - should accept it", input: "bitcoind,cln,lnd,strfry,zap,alby-hub", expectedOutput: []string{"bitcoind", "cln", "lnd", "strfry", "zap", "alby-hub"}},
		{name: "nothing - should refuse", input: " ", expectedError: "invalid parts: the list is empty"},
		{name: "empty entry - should refuse", input: "strfry,", expectedError: `invalid parts: unknown part "" (valid: bitcoind, cln, lnd, strfry, nostr-rs-relay, khatru, zap, alby-hub, image:<image>, build:<folder>, local:<port> or a part file such as ./my-relay.yaml)`},
		{name: "unknown part - should list the valid ones", input: "strfry,electrs", expectedError: `invalid parts: unknown part "electrs" (valid: bitcoind, cln, lnd, strfry, nostr-rs-relay, khatru, zap, alby-hub, image:<image>, build:<folder>, local:<port> or a part file such as ./my-relay.yaml)`},
		{name: "same part twice - should refuse", input: "strfry,strfry", expectedError: "invalid parts: strfry is listed twice"},
		{name: "two relays - should say how to add the second", input: "strfry,khatru", expectedError: "invalid parts: a lab starts with one relay, got strfry and khatru; add the others to the running lab"},
		{name: "cln without a chain - should name what it needs", input: "cln", expectedError: "invalid parts: cln needs bitcoind"},
		{name: "lnd without cln - should accept it", input: "bitcoind,lnd", expectedOutput: []string{"bitcoind", "lnd"}},
		{name: "lnd without a chain - should name what it needs", input: "lnd", expectedError: "invalid parts: lnd needs bitcoind"},
		{name: "several things missing - should name them all", input: "zap,alby-hub", expectedError: "invalid parts: zap needs lnd; zap needs a relay (strfry, nostr-rs-relay, khatru); alby-hub needs lnd or wallet-node=cln; alby-hub needs a relay (strfry, nostr-rs-relay, khatru)"},
	}
	for _, tc := range tt {
		t.Run(tc.name, func(t *testing.T) {
			output, err := ParseParts(tc.input)
			if tc.expectedError != "" {
				require.EqualError(t, err, tc.expectedError)
			} else {
				require.NoError(t, err)
			}
			assert.Equal(t, tc.expectedOutput, output.Components())
		})
	}
}

func TestParts_Filling(t *testing.T) {
	parts := mustParts("bitcoind", "khatru")
	output := map[Role]string{}
	for _, role := range []Role{RoleChain, RoleShopNode, RoleWalletNode, RoleRelay, RoleZap, RoleWallet} {
		if parts.Has(role) {
			output[role] = parts.Filling(role)
		}
	}
	assert.Equal(t, map[Role]string{RoleChain: "bitcoind", RoleRelay: "khatru"}, output)
}

func TestPartNames(t *testing.T) {
	raw, err := os.ReadFile("../versions.yaml")
	require.NoError(t, err)
	manifest, err := versions.Parse(raw)
	require.NoError(t, err)
	for _, name := range PartNames() {
		t.Run(name+" - should be pinned in versions.yaml", func(t *testing.T) {
			assert.Contains(t, manifest.Components, name)
		})
	}
}

func TestResolveParts(t *testing.T) {
	tt := []struct {
		name           string
		input          UpOptions
		expectedOutput UpOptions
		expectedError  string
	}{
		{
			name:           "nothing chosen - should deploy nothing",
			expectedOutput: UpOptions{Profile: ProfileNone, Relay: RelayStrfry},
		},
		{
			name:           "profile alone - should take the default relay and wallet",
			input:          UpOptions{Profile: ProfileNWC},
			expectedOutput: UpOptions{Profile: ProfileNWC, Relay: RelayStrfry, Wallet: WalletAlbyHub, Parts: mustParts("bitcoind", "cln", "lnd", "strfry", "alby-hub")},
		},
		{
			name:           "wallet for a profile without one - should drop it",
			input:          UpOptions{Profile: ProfileNostr, Relay: RelayNostrRS, Wallet: WalletAlbyHub},
			expectedOutput: UpOptions{Profile: ProfileNostr, Relay: RelayNostrRS, Parts: mustParts("nostr-rs-relay")},
		},
		{
			name:           "khatru among the parts with required login - should accept it",
			input:          UpOptions{Parts: mustParts("khatru"), RequireAuth: true},
			expectedOutput: UpOptions{Relay: RelayKhatru, Parts: mustParts("khatru"), RequireAuth: true},
		},
		{name: "parts next to a profile - should refuse", input: UpOptions{Profile: ProfileCore, Parts: mustParts("strfry")}, expectedError: "invalid parts: a list of parts replaces the profile, relay and wallet"},
		{name: "parts next to a relay - should refuse", input: UpOptions{Relay: RelayStrfry, Parts: mustParts("strfry")}, expectedError: "invalid parts: a list of parts replaces the profile, relay and wallet"},
		{name: "parts next to a wallet - should refuse", input: UpOptions{Wallet: WalletAlbyHub, Parts: mustParts("strfry")}, expectedError: "invalid parts: a list of parts replaces the profile, relay and wallet"},
		{name: "unknown profile - should refuse", input: UpOptions{Profile: "ecash"}, expectedError: `unknown profile: "ecash" (valid: none, core, bitcoin, nostr, lightning, zaps, nwc)`},
		{name: "unknown relay - should refuse", input: UpOptions{Profile: ProfileNostr, Relay: "nostream"}, expectedError: `unknown relay variant: "nostream" (valid: strfry, nostr-rs-relay, khatru, image:<image>, build:<folder>, local:<port> or a part file such as ./my-relay.yaml)`},
		{name: "required login without khatru - should refuse", input: UpOptions{Parts: mustParts("strfry"), RequireAuth: true}, expectedError: "invalid relay option: --require-auth needs khatru among the parts, got strfry"},
		{name: "required login next to the zap service - should refuse", input: UpOptions{Parts: mustParts("bitcoind", "cln", "lnd", "khatru", "zap"), RequireAuth: true}, expectedError: "invalid relay option: --require-auth does not work with parts bitcoind,cln,lnd,khatru,zap: its services cannot log in to a relay"},
	}
	for _, tc := range tt {
		t.Run(tc.name, func(t *testing.T) {
			output, err := resolveParts(tc.input)
			if tc.expectedError != "" {
				require.EqualError(t, err, tc.expectedError)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tc.expectedOutput, output)
		})
	}
}

func mustParts(names ...string) Parts {
	parts, err := NewParts(names...)
	if err != nil {
		panic(err)
	}
	return parts
}
