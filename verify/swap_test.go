package verify

import (
	"testing"

	"github.com/gugabfigueiredo/area21/lab"
	"github.com/stretchr/testify/require"
)

func TestCheckParts_Places(t *testing.T) {
	tt := []struct {
		name          string
		input         string
		expectedError string
	}{
		{name: "nodes in their default places - should take them", input: "bitcoind,cln,lnd,strfry,alby-hub"},
		{name: "wallet without a shop - should say who pays", input: "bitcoind,lnd,strfry,alby-hub", expectedError: "invalid parts: checking alby-hub needs cln, which pays in that check"},
		{name: "lnd as the shop - should refuse what it cannot judge", input: "bitcoind,shop-node=lnd", expectedError: "invalid parts: verify checks cln as the shop-node, not lnd; `a21 test` takes either"},
		{name: "cln behind wallets - should refuse what it cannot judge", input: "bitcoind,cln,wallet-node=cln", expectedError: "invalid parts: verify checks lnd as the wallet-node, not cln; `a21 test` takes either"},
	}
	for _, tc := range tt {
		t.Run(tc.name, func(t *testing.T) {
			parts, err := lab.ParseParts(tc.input)
			require.NoError(t, err)
			if err := CheckParts(parts); tc.expectedError != "" {
				require.EqualError(t, err, tc.expectedError)
			} else {
				require.NoError(t, err)
			}
		})
	}
}
