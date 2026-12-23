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
			expectedError: errors.New(`unknown relay variant: "unknown" (valid: strfry, nostr-rs-relay, khatru)`),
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
