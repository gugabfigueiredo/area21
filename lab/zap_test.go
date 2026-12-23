package lab

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"testing"
	"testing/fstest"

	"fiatjaf.com/nostr"
	"github.com/gugabfigueiredo/area21/versions"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const readInvoiceMacaroon = "cat /root/.lnd/data/chain/bitcoin/regtest/invoice.macaroon"

func TestManager_DeployZaps(t *testing.T) {
	manifest := versions.Manifest{Components: map[string]versions.Component{
		"bitcoind": {Repository: "bitcoin/bitcoin", Tag: "28.1"},
		"cln":      {Repository: "elementsproject/lightningd", Tag: "v24.11.1"},
		"lnd":      {Repository: "lightninglabs/lnd", Tag: "v0.18.5-beta"},
		"strfry":   {Repository: "dockurr/strfry", Tag: "1.0.4"},
		"zap":      {Repository: "ghcr.io/gugabfigueiredo/area21-zap", Tag: "0.1.0"},
	}}
	replies := maps.Clone(lightningReplies)
	replies[readInvoiceMacaroon] = "\x03\x04"
	opts := UpOptions{Profile: ProfileZaps, Relay: RelayStrfry, Manifest: manifest, ChartsFS: fstest.MapFS{}}

	t.Run("everything answers - should give the service its own key and only the invoice macaroon", func(t *testing.T) {
		runner := &execRunnerStub{replies: replies}
		output, err := NewManager(runner, Options{}).deployProfile(context.Background(), "/tmp/kc.yaml", "a21-demo", "demo", opts)
		require.NoError(t, err)
		assert.Subset(t, runner.releases, []string{"bitcoind", "cln-alice", "cln-bob", "lnd", "nostr-relay", "zap"})

		var secret struct {
			Kind     string            `json:"kind"`
			Metadata map[string]any    `json:"metadata"`
			Data     map[string][]byte `json:"data"`
		}
		require.NoError(t, json.Unmarshal(runner.stdin, &secret))
		assert.Equal(t, "Secret", secret.Kind)
		assert.Equal(t, map[string]any{"name": "zap-secrets", "namespace": "a21-demo", "labels": map[string]any{ManagedByLabel: ManagedByValue}}, secret.Metadata)
		key, err := nostr.SecretKeyFromHex(string(secret.Data["nostr.key"]))
		require.NoError(t, err)
		assert.Equal(t, key.Public().Hex(), output.ZapNostrPubKey)
		delete(secret.Data, "nostr.key")
		assert.Equal(t, map[string][]byte{"lnd.cert": []byte("PEM"), "lnd.macaroon.hex": []byte("0304")}, secret.Data)
	})

	tt := []struct {
		name          string
		failOn        string
		inputErr      error
		expectedBlame string
	}{
		{name: "zap chart does not install - should blame zap", failOn: "helm zap", expectedBlame: "zap"},
		{name: "relay chart does not install - should blame the relay", failOn: "helm nostr-relay", expectedBlame: "strfry"},
		{name: "lnd has no invoice macaroon - should blame lnd", failOn: readInvoiceMacaroon, expectedBlame: "lnd"},
		{name: "cluster refuses the secret - should blame no component", inputErr: errors.New("forbidden")},
	}
	for _, tc := range tt {
		t.Run(tc.name, func(t *testing.T) {
			runner := &execRunnerStub{replies: replies, failOn: tc.failOn, inputErr: tc.inputErr}
			output, err := NewManager(runner, Options{}).deployProfile(context.Background(), "/tmp/kc.yaml", "a21-demo", "demo", opts)
			assert.Equal(t, Credentials{}, output)
			var deployErr *DeployError
			if tc.expectedBlame == "" {
				require.ErrorIs(t, err, ErrLabFault)
				assert.NotErrorAs(t, err, &deployErr)
				return
			}
			require.ErrorAs(t, err, &deployErr)
			assert.Equal(t, tc.expectedBlame, deployErr.Component)
		})
	}
}

func TestProfile_Components(t *testing.T) {
	tt := []struct {
		profile        Profile
		expectedOutput []string
	}{
		{profile: ProfileNone},
		{profile: ProfileNostr, expectedOutput: []string{"khatru"}},
		{profile: ProfileCore, expectedOutput: []string{"bitcoind", "cln", "khatru"}},
		{profile: ProfileLightning, expectedOutput: []string{"bitcoind", "cln", "lnd"}},
		{profile: ProfileNWC, expectedOutput: []string{"bitcoind", "cln", "lnd", "khatru", "alby-hub"}},
		{profile: ProfileZaps, expectedOutput: []string{"bitcoind", "cln", "lnd", "khatru", "zap"}},
	}
	for _, tc := range tt {
		t.Run(string(tc.profile)+" profile - should list exactly what it deploys", func(t *testing.T) {
			assert.Equal(t, tc.expectedOutput, tc.profile.Components(RelayKhatru, WalletAlbyHub))
		})
	}
}
