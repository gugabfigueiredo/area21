package verify

import (
	"testing"

	"github.com/gugabfigueiredo/area21/lab"
	"github.com/stretchr/testify/assert"
)

func TestContractChecks_Mixes(t *testing.T) {
	tt := []struct {
		name           string
		env            lab.Env
		expectedOutput []string
	}{
		{
			name:           "bitcoind and a relay - should check both",
			env:            lab.Env{Parts: mustParts("bitcoind", "khatru"), Relay: lab.RelayKhatru},
			expectedOutput: []string{"bitcoind rpc-and-mine ", "bitcoind zmq-endpoints ", "nostr-relay nip11-info khatru", "nostr-relay nip01-roundtrip khatru", "ingress traefik-relay-route khatru"},
		},
		{
			name: "every role filled - should check them all",
			env:  lab.Env{Parts: mustParts("bitcoind", "cln", "lnd", "khatru", "zap", "alby-hub"), Relay: lab.RelayKhatru, Wallet: lab.WalletAlbyHub},
			expectedOutput: []string{
				"bitcoind rpc-and-mine ", "bitcoind zmq-endpoints ", "bitcoind<->cln sync-and-channel ", "cln<->cln bolt11-payment ", "lnd rpc-and-sync ", "cln<->lnd cross-impl-payment ",
				"nostr-relay nip11-info khatru", "nostr-relay nip01-roundtrip khatru", "ingress traefik-relay-route khatru", "lnurl<->nostr nip57-zap-receipt khatru", "nwc nip47-pay-invoice alby-hub/khatru",
			},
		},
	}
	for _, tc := range tt {
		t.Run(tc.name, func(t *testing.T) {
			var output []string
			for _, c := range contractChecks(tc.env, Options{CheckIngress: true}) {
				output = append(output, c.seam+" "+c.name+" "+c.variant)
			}
			assert.Equal(t, tc.expectedOutput, output)
		})
	}
}

func mustParts(names ...string) lab.Parts {
	parts, err := lab.NewParts(names...)
	if err != nil {
		panic(err)
	}
	return parts
}
