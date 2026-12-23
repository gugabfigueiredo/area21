package lab

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"testing/fstest"
	"time"

	"github.com/gugabfigueiredo/area21/versions"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestManager_BootstrapLND(t *testing.T) {
	synced := map[string]string{
		"lncli --network=regtest newaddress p2wkh":                                   `{"address":"bcrt1qlnd"}`,
		"lncli --network=regtest getinfo":                                            `{"identity_pubkey":"02lnd","synced_to_chain":true,"block_height":119}`,
		"lncli --network=regtest walletbalance":                                      `{"confirmed_balance":"1000000000"}`,
		"lncli --network=regtest listchannels":                                       `{"channels":[{"active":true,"remote_pubkey":"03alice"}]}`,
		"lightning-cli --network=regtest listpeerchannels":                           `{"channels":[{"state":"CHANNELD_NORMAL","peer_id":"02lnd"}]}`,
		"bitcoin-cli -regtest -rpcuser=area21 -rpcpassword=area21pass getblockcount": "119\n",
		"bitcoin-cli -regtest -rpcuser=area21 -rpcpassword=area21pass getnewaddress": "bcrt1qminer\n",
		"cat /root/.lnd/tls.cert":                                                    "PEM",
		"cat /root/.lnd/data/chain/bitcoin/regtest/admin.macaroon":                   "\x02\x01",
	}
	open := "lncli --network=regtest openchannel --node_key=03alice --local_amt=1000000 --push_amt=500000"

	tt := []struct {
		name           string
		replies        map[string]string
		failOn         string
		expectedOutput Credentials
		expectedOpened bool
		expectedError  error
	}{
		{
			name:           "node funds and opens its channel - should return its identity, certificate and macaroon",
			expectedOutput: Credentials{LNDPubKey: "02lnd", LNDTLSCert: "PEM", LNDMacaroonHex: "0201"},
			expectedOpened: true,
		},
		{
			name:          "address reply is empty - should fail before funding",
			replies:       map[string]string{"lncli --network=regtest newaddress p2wkh": `{}`},
			expectedError: errors.New("lnd newaddress returned no address"),
		},
		{
			name:           "channel open is refused - should fail without credentials",
			failOn:         open,
			expectedOpened: true,
			expectedError:  errors.New("open channel lnd->cln-alice: refused"),
		},
		{
			name:           "macaroon file is empty - should fail without credentials",
			replies:        map[string]string{"cat /root/.lnd/data/chain/bitcoin/regtest/admin.macaroon": ""},
			expectedOpened: true,
			expectedError:  errors.New("read lnd /root/.lnd/data/chain/bitcoin/regtest/admin.macaroon: file is empty"),
		},
	}

	for _, tc := range tt {
		t.Run(tc.name, func(t *testing.T) {
			runner := &execRunnerStub{replies: synced, overrides: tc.replies, failOn: tc.failOn}
			var output Credentials
			err := NewManager(runner, Options{}).bootstrapLND(context.Background(), "/tmp/kc.yaml", "a21-demo", "03alice", &output)
			if tc.expectedError != nil {
				require.EqualError(t, err, tc.expectedError.Error())
			} else {
				require.NoError(t, err)
			}
			assert.Equal(t, tc.expectedOutput, output)
			assert.Equal(t, tc.expectedOpened, runner.called(open))
		})
	}
}

func TestManager_LightningWaits(t *testing.T) {
	tt := []struct {
		name    string
		replies map[string]string
		wait    func(context.Context, *Manager) error
	}{
		{
			name: "lnd has funds but is not synced - should keep waiting",
			replies: map[string]string{
				"lncli --network=regtest getinfo":       `{"synced_to_chain":false,"block_height":119}`,
				"lncli --network=regtest walletbalance": `{"confirmed_balance":"1"}`,
			},
			wait: func(ctx context.Context, m *Manager) error { return m.waitLNDFunded(ctx, "", "ns", 119) },
		},
		{
			name:    "lnd channel is with another peer - should keep waiting",
			replies: map[string]string{"lncli --network=regtest listchannels": `{"channels":[{"active":true,"remote_pubkey":"other"}]}`},
			wait:    func(ctx context.Context, m *Manager) error { return m.waitLNDChannelActive(ctx, "", "ns", "03alice") },
		},
		{
			name:    "cln channel is with another peer - should keep waiting",
			replies: map[string]string{"lightning-cli --network=regtest listpeerchannels": `{"channels":[{"state":"CHANNELD_NORMAL","peer_id":"other"}]}`},
			wait: func(ctx context.Context, m *Manager) error {
				return m.waitChannelNormal(ctx, "", "ns", "cln-alice", "02lnd")
			},
		},
	}

	for _, tc := range tt {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
			defer cancel()
			err := tc.wait(ctx, NewManager(&execRunnerStub{replies: tc.replies}, Options{}))
			require.ErrorContains(t, err, "context deadline exceeded")
		})
	}
}

func TestManager_DeployLightning(t *testing.T) {
	runner := &execRunnerStub{replies: map[string]string{
		"lightning-cli --network=regtest newaddr bech32":                             `{"bech32":"bcrt1qcln"}`,
		"lightning-cli --network=regtest listfunds":                                  `{"outputs":[{"status":"confirmed"}]}`,
		"lightning-cli --network=regtest getinfo":                                    `{"id":"03cln"}`,
		"lightning-cli --network=regtest createrune":                                 `{"rune":"rune"}`,
		"lightning-cli --network=regtest listpeerchannels":                           `{"channels":[{"state":"CHANNELD_NORMAL","peer_id":"03cln"},{"state":"CHANNELD_NORMAL","peer_id":"02lnd"}]}`,
		"lncli --network=regtest newaddress p2wkh":                                   `{"address":"bcrt1qlnd"}`,
		"lncli --network=regtest getinfo":                                            `{"identity_pubkey":"02lnd","synced_to_chain":true,"block_height":119}`,
		"lncli --network=regtest walletbalance":                                      `{"confirmed_balance":"1"}`,
		"lncli --network=regtest listchannels":                                       `{"channels":[{"active":true,"remote_pubkey":"03cln"}]}`,
		"bitcoin-cli -regtest -rpcuser=area21 -rpcpassword=area21pass getblockcount": "119",
		"bitcoin-cli -regtest -rpcuser=area21 -rpcpassword=area21pass getnewaddress": "bcrt1qminer",
		"cat /root/.lnd/tls.cert":                                                    "PEM",
		"cat /root/.lnd/data/chain/bitcoin/regtest/admin.macaroon":                   "\x02\x01",
	}}
	manifest := versions.Manifest{Components: map[string]versions.Component{
		"bitcoind": {Repository: "bitcoin/bitcoin", Tag: "28.1"},
		"cln":      {Repository: "elementsproject/lightningd", Tag: "v24.11.1"},
		"lnd":      {Repository: "lightninglabs/lnd", Tag: "v0.18.5-beta"},
	}}
	output, err := NewManager(runner, Options{}).deployProfile(context.Background(), "/tmp/kc.yaml", "a21-demo", "demo",
		UpOptions{Profile: ProfileLightning, Manifest: manifest, ChartsFS: fstest.MapFS{}})
	require.NoError(t, err)
	assert.Equal(t, Credentials{
		BitcoindRPCUser: DefaultBitcoindUser, BitcoindRPCPass: DefaultBitcoindPass,
		CLNAliceRune: "rune", CLNBobRune: "rune", CLNAlicePubKey: "03cln", CLNBobPubKey: "03cln",
		LNDPubKey: "02lnd", LNDTLSCert: "PEM", LNDMacaroonHex: "0201",
	}, output)
	assert.ElementsMatch(t, []string{"bitcoind", "cln-alice", "cln-bob", "lnd"}, runner.releases)
}

type execRunnerStub struct {
	Runner
	replies   map[string]string
	overrides map[string]string
	failOn    string
	mu        sync.Mutex
	calls     []string
	releases  []string
}

func (r *execRunnerStub) Run(_ context.Context, name string, args ...string) ([]byte, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if name == "helm" {
		r.releases = append(r.releases, args[2])
		return nil, nil
	}
	_, command, _ := strings.Cut(strings.Join(args, " "), " -- ")
	r.calls = append(r.calls, command)
	if command == r.failOn {
		return nil, errors.New("refused")
	}
	if reply, ok := r.overrides[command]; ok {
		return []byte(reply), nil
	}
	return []byte(r.replies[command]), nil
}

func (r *execRunnerStub) called(command string) bool {
	for _, c := range r.calls {
		if c == command {
			return true
		}
	}
	return false
}
