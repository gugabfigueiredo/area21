package lab

import (
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestParseProfile(t *testing.T) {
	tt := []struct {
		name           string
		input          string
		expectedOutput Profile
		expectedError  error
	}{
		{
			name:           "empty profile - should default to none",
			input:          "",
			expectedOutput: ProfileNone,
		},
		{
			name:           "core profile - should parse core",
			input:          "CORE",
			expectedOutput: ProfileCore,
		},
		{
			name:           "lightning profile - should parse lightning",
			input:          "lightning",
			expectedOutput: ProfileLightning,
		},
		{
			name:           "zaps profile - should parse zaps",
			input:          "zaps",
			expectedOutput: ProfileZaps,
		},
		{
			name:           "nwc profile - should parse nwc",
			input:          "nwc",
			expectedOutput: ProfileNWC,
		},
		{
			name:          "unknown profile - should return validation error",
			input:         "ecash",
			expectedError: errors.New(`unknown profile: "ecash" (valid: none, core, bitcoin, nostr, lightning, zaps, nwc)`),
		},
	}

	for _, tc := range tt {
		t.Run(tc.name, func(t *testing.T) {
			output, err := ParseProfile(tc.input)
			if tc.expectedError != nil {
				require.EqualError(t, err, tc.expectedError.Error())
			} else {
				require.NoError(t, err)
			}
			assert.Equal(t, tc.expectedOutput, output)
		})
	}
}

func TestParseRelayVariant(t *testing.T) {
	tt := []struct {
		name           string
		input          string
		expectedOutput RelayVariant
		expectedError  error
	}{
		{
			name:           "empty relay variant - should default to strfry",
			input:          "",
			expectedOutput: RelayStrfry,
		},
		{
			name:           "khatru relay variant - should parse khatru",
			input:          "khatru",
			expectedOutput: RelayKhatru,
		},
		{
			name:          "unknown relay variant - should return validation error",
			input:         "unknown",
			expectedError: errors.New(`unknown relay variant: "unknown" (valid: strfry, nostr-rs-relay, khatru, image:<image>, build:<folder>, local:<port> or a part file such as ./my-relay.yaml)`),
		},
	}

	for _, tc := range tt {
		t.Run(tc.name, func(t *testing.T) {
			output, err := ParseRelayVariant(tc.input)
			if tc.expectedError != nil {
				require.EqualError(t, err, tc.expectedError.Error())
			} else {
				require.NoError(t, err)
			}
			assert.Equal(t, tc.expectedOutput, output)
		})
	}
}

func TestProfile_Parts(t *testing.T) {
	tt := []struct {
		profile        Profile
		expectedOutput []string
	}{
		{profile: ProfileNone},
		{profile: ProfileBitcoin, expectedOutput: []string{"bitcoind"}},
		{profile: ProfileNostr, expectedOutput: []string{"khatru"}},
		{profile: ProfileCore, expectedOutput: []string{"bitcoind", "cln", "khatru"}},
		{profile: ProfileLightning, expectedOutput: []string{"bitcoind", "cln", "lnd"}},
		{profile: ProfileNWC, expectedOutput: []string{"bitcoind", "cln", "lnd", "khatru", "alby-hub"}},
		{profile: ProfileZaps, expectedOutput: []string{"bitcoind", "cln", "lnd", "khatru", "zap"}},
	}
	var covered []Profile
	for _, tc := range tt {
		covered = append(covered, tc.profile)
		t.Run(string(tc.profile)+" profile - should list exactly what it deploys", func(t *testing.T) {
			output, err := tc.profile.Parts(RelayKhatru, WalletAlbyHub)
			require.NoError(t, err)
			assert.Equal(t, tc.expectedOutput, output.Components())
		})
	}
	var known []Profile
	for _, profile := range profiles {
		known = append(known, profile.name)
	}
	assert.ElementsMatch(t, known, covered)
}
