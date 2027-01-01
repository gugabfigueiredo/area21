package lab

import (
	"context"
	"encoding/json"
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

func TestManager_DeployWalletNode_LND(t *testing.T) {
	synced := map[string]string{
		"lncli --network=regtest newaddress p2wkh":                           `{"address":"bcrt1qlnd"}`,
		"lncli --network=regtest getinfo":                                    `{"identity_pubkey":"02lnd","synced_to_chain":true,"block_height":119}`,
		"lncli --network=regtest walletbalance":                              `{"confirmed_balance":"1000000000"}`,
		"lncli --network=regtest listchannels":                               `{"channels":[{"active":true,"remote_pubkey":"03alice"}]}`,
		"lightning-cli --network=regtest listfunds":                          `{"outputs":[{"status":"confirmed"}]}`,
		"lightning-cli --network=regtest listpeerchannels":                   `{"channels":[{"state":"CHANNELD_NORMAL","peer_id":"02lnd"}]}`,
		"bitcoin-cli -datadir=/home/bitcoin/.bitcoin -regtest getblockcount": "119\n",
		"bitcoin-cli -datadir=/home/bitcoin/.bitcoin -regtest getnewaddress": "bcrt1qminer\n",
		"cat /root/.lnd/tls.cert":                                            "PEM",
		"cat /root/.lnd/data/chain/bitcoin/regtest/admin.macaroon":           "\x02\x01",
	}
	open := "lncli --network=regtest openchannel --node_key=03alice --local_amt=1000000 --push_amt=500000"
	synced[open] = `{"funding_txid":"f2"}`

	tt := []struct {
		name            string
		alice           string
		replies         map[string]string
		failOn          string
		expectedOutput  Credentials
		expectedOpened  bool
		expectedAwaited bool
		expectedError   error
	}{
		{
			name:            "node funds and opens its channel - should return its identity, certificate and macaroon",
			alice:           "03alice",
			expectedOutput:  Credentials{LNDPubKey: "02lnd", LNDTLSCert: "PEM", LNDMacaroonHex: "0201"},
			expectedOpened:  true,
			expectedAwaited: true,
		},
		{
			name:          "address reply is empty - should fail before funding",
			alice:         "03alice",
			replies:       map[string]string{"lncli --network=regtest newaddress p2wkh": `{}`},
			expectedError: errors.New("lnd newaddress returned no address"),
		},
		{
			name:           "channel open is refused - should fail without credentials",
			alice:          "03alice",
			failOn:         open,
			expectedOpened: true,
			expectedError:  errors.New("open channel lnd->cln-alice: lnd openchannel: refused"),
		},
		{
			name:           "channel transaction is not named - should fail before mining for it",
			alice:          "03alice",
			replies:        map[string]string{open: `{}`},
			expectedOpened: true,
			expectedError:  errors.New("open channel lnd->cln-alice: the node named no transaction"),
		},
		{
			name:            "macaroon file is empty - should fail without credentials",
			alice:           "03alice",
			replies:         map[string]string{"cat /root/.lnd/data/chain/bitcoin/regtest/admin.macaroon": ""},
			expectedOpened:  true,
			expectedAwaited: true,
			expectedError:   errors.New("read lnd /root/.lnd/data/chain/bitcoin/regtest/admin.macaroon: file is empty"),
		},
		{
			name:           "no cln in the lab - should fund the node and open no channel",
			expectedOutput: Credentials{LNDPubKey: "02lnd", LNDTLSCert: "PEM", LNDMacaroonHex: "0201"},
		},
	}

	for _, tc := range tt {
		t.Run(tc.name, func(t *testing.T) {
			runner := &execRunnerStub{replies: synced, overrides: tc.replies, failOn: tc.failOn}
			d := &deployment{kc: "/tmp/kc.yaml", ns: "a21-demo", shopPub: tc.alice, opts: UpOptions{Manifest: versions.Manifest{Components: map[string]versions.Component{"lnd": {}, "bitcoind": {}}}}}
			if tc.alice != "" {
				d.present = members{{name: clnNode, component: clnNode, role: RoleShopNode}}
			}
			err := NewManager(runner, Options{}).deployWalletNode(context.Background(), d, Part{Name: lndNode, Role: RoleWalletNode})
			output := d.creds
			if tc.expectedError != nil {
				require.EqualError(t, err, tc.expectedError.Error())
			} else {
				require.NoError(t, err)
			}
			assert.Equal(t, tc.expectedOutput, output)
			assert.Equal(t, tc.expectedOpened, runner.called(open))
			assert.Equal(t, tc.expectedAwaited, runner.called("lightning-cli --network=regtest listpeerchannels"))
		})
	}
}

func TestManager_LightningWaits(t *testing.T) {
	tt := []struct {
		name          string
		replies       map[string]string
		wait          func(context.Context, *Manager) error
		expectedError string
	}{
		{
			name: "lnd has funds but is not synced - should keep waiting",
			replies: map[string]string{
				"lncli --network=regtest getinfo":       `{"synced_to_chain":false,"block_height":119}`,
				"lncli --network=regtest walletbalance": `{"confirmed_balance":"1"}`,
			},
			wait: func(ctx context.Context, m *Manager) error { return m.waitLNDFunded(ctx, "", "ns", "lnd", 119) },
		},
		{
			name:    "lnd channel is with another peer - should keep waiting",
			replies: map[string]string{"lncli --network=regtest listchannels": `{"channels":[{"active":true,"remote_pubkey":"other"}]}`},
			wait: func(ctx context.Context, m *Manager) error {
				return m.waitLNDChannelActive(ctx, "", "ns", "lnd", "03alice")
			},
		},
		{
			name:    "cln channel is with another peer - should keep waiting",
			replies: map[string]string{"lightning-cli --network=regtest listpeerchannels": `{"channels":[{"state":"CHANNELD_NORMAL","peer_id":"other"}]}`},
			wait: func(ctx context.Context, m *Manager) error {
				return m.waitChannelNormal(ctx, "", "ns", "cln-alice", "02lnd")
			},
			expectedError: "wait for the channel of cln-alice to 02lnd: ",
		},
		{
			name:          "cln funds are not confirmed - should keep waiting",
			replies:       map[string]string{"lightning-cli --network=regtest listfunds": `{"outputs":[{"status":"unconfirmed"}]}`},
			wait:          func(ctx context.Context, m *Manager) error { return m.waitCLNFunds(ctx, "", "ns", "cln-bob") },
			expectedError: "wait for confirmed funds of cln-bob: ",
		},
	}

	for _, tc := range tt {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
			defer cancel()
			err := tc.wait(ctx, NewManager(&execRunnerStub{replies: tc.replies}, Options{}))
			require.EqualError(t, err, tc.expectedError+"timed out after 2m0s: context deadline exceeded")
		})
	}
}

var lightningReplies = map[string]string{
	"cat /home/bitcoin/.bitcoin/regtest/.cookie":                                                 "__cookie__:secret\n",
	"lightning-cli --network=regtest -k fundchannel id=03cln amount=1000000 push_msat=500000000": `{"txid":"f1"}`,
	"lncli --network=regtest openchannel --node_key=03cln --local_amt=1000000 --push_amt=500000": `{"funding_txid":"f2"}`,
	"lightning-cli --network=regtest newaddr bech32":                                             `{"bech32":"bcrt1qcln"}`,
	"lightning-cli --network=regtest listfunds":                                                  `{"outputs":[{"status":"confirmed"}]}`,
	"lightning-cli --network=regtest getinfo":                                                    `{"id":"03cln"}`,
	"lightning-cli --network=regtest createrune":                                                 `{"rune":"rune"}`,
	"lightning-cli --network=regtest listpeerchannels":                                           `{"channels":[{"state":"CHANNELD_NORMAL","peer_id":"03cln"},{"state":"CHANNELD_NORMAL","peer_id":"02lnd"}]}`,
	"lncli --network=regtest newaddress p2wkh":                                                   `{"address":"bcrt1qlnd"}`,
	"lncli --network=regtest getinfo":                                                            `{"identity_pubkey":"02lnd","synced_to_chain":true,"block_height":119}`,
	"lncli --network=regtest walletbalance":                                                      `{"confirmed_balance":"1"}`,
	"lncli --network=regtest listchannels":                                                       `{"channels":[{"active":true,"remote_pubkey":"03cln"}]}`,
	"bitcoin-cli -datadir=/home/bitcoin/.bitcoin -regtest getblockcount":                         "119",
	"bitcoin-cli -datadir=/home/bitcoin/.bitcoin -regtest getnewaddress":                         "bcrt1qminer",
	"cat /root/.lnd/tls.cert":                                                                    "PEM",
	"cat /root/.lnd/data/chain/bitcoin/regtest/admin.macaroon":                                   "\x02\x01",
}

func TestManager_DeployLightning(t *testing.T) {
	runner := &execRunnerStub{replies: lightningReplies}
	manifest := versions.Manifest{Components: map[string]versions.Component{
		"coredns":  {Repository: "coredns/coredns", Tag: "1"},
		"bitcoind": {Repository: "bitcoin/bitcoin", Tag: "28.1"},
		"cln":      {Repository: "elementsproject/lightningd", Tag: "v24.11.1"},
		"lnd":      {Repository: "lightninglabs/lnd", Tag: "v0.18.5-beta"},
	}}
	output, err := deployAll(NewManager(runner, Options{}), context.Background(), "/tmp/kc.yaml", "a21-demo", "demo",
		UpOptions{Parts: mustParts("bitcoind", "cln", "lnd"), Manifest: manifest, ChartsFS: fstest.MapFS{}})
	require.NoError(t, err)
	assert.Equal(t, Credentials{
		BitcoindRPCUser: "__cookie__", BitcoindRPCPass: "secret",
		CLNAliceRune: "rune", CLNBobRune: "rune", CLNAlicePubKey: "03cln", CLNBobPubKey: "03cln",
		LNDPubKey: "02lnd", LNDTLSCert: "PEM", LNDMacaroonHex: "0201",
	}, output)
	assert.ElementsMatch(t, []string{"bitcoind", "cln-alice", "cln-bob", "lnd"}, runner.releases)
	assert.ElementsMatch(t, []string{
		"cln-alice bitcoind.peers={bitcoind,cln-bob}", "cln-bob bitcoind.peers={bitcoind,cln-alice}", "lnd bitcoind.peers={bitcoind,cln-alice,cln-bob}",
	}, runner.peers)

	for name, tc := range map[string]struct{ failOn, expectedBlame string }{
		"lnd chart does not install - should blame lnd":   {failOn: "helm lnd", expectedBlame: "lnd"},
		"lnd gives no funding address - should blame lnd": {failOn: "lncli --network=regtest newaddress p2wkh", expectedBlame: "lnd"},
		"bitcoind refuses to fund lnd - should blame bitcoind": {
			failOn: "bitcoin-cli -datadir=/home/bitcoin/.bitcoin -regtest sendtoaddress bcrt1qlnd 10", expectedBlame: "bitcoind",
		},
	} {
		t.Run(name, func(t *testing.T) {
			failing := &execRunnerStub{replies: runner.replies, failOn: tc.failOn}
			output, err := deployAll(NewManager(failing, Options{}), context.Background(), "/tmp/kc.yaml", "a21-demo", "demo",
				UpOptions{Parts: mustParts("bitcoind", "cln", "lnd"), Manifest: manifest, ChartsFS: fstest.MapFS{}})
			var deployErr *DeployError
			require.ErrorAs(t, err, &deployErr)
			assert.Equal(t, tc.expectedBlame, deployErr.Component)
			assert.Equal(t, Credentials{}, output)
		})
	}
}

func TestManager_LNDFailure(t *testing.T) {
	refused := &DeployError{Component: "cln<->lnd", Err: errors.New("open channel lnd->cln-alice: refused")}
	bitcoind := "bitcoin-cli -datadir=/home/bitcoin/.bitcoin -regtest getblockcount"
	tt := []struct {
		name          string
		cause         error
		failOn        string
		expectedError *DeployError
	}{
		{name: "lnd fails on its own - should blame lnd", cause: errors.New("boom"), expectedError: &DeployError{Component: "lnd", Err: errors.New("boom")}},
		{name: "bitcoind died while lnd was funded - should blame bitcoind", cause: errors.New("boom"), failOn: bitcoind, expectedError: &DeployError{Component: "bitcoind", Err: errors.New("boom")}},
		{
			name:          "bitcoind could not mine the channel - should blame bitcoind and not the seam",
			cause:         &DeployError{Component: "cln<->lnd", Err: &bitcoindCommandError{err: errors.New("confirm: refused")}},
			expectedError: &DeployError{Component: "bitcoind", Err: errors.New("confirm: refused")},
		},
		{name: "both nodes answer but the channel fails - should blame only the seam", cause: refused, expectedError: refused},
		{name: "cln died while the channel opened - should blame cln", cause: refused, failOn: "lightning-cli --network=regtest getinfo", expectedError: &DeployError{Component: "cln", Err: errors.New("cln-alice stopped answering: open channel lnd->cln-alice: refused")}},
		{name: "lnd died while the channel opened - should blame lnd", cause: refused, failOn: "lncli --network=regtest getinfo", expectedError: &DeployError{Component: "lnd", Err: errors.New("lnd stopped answering: open channel lnd->cln-alice: refused")}},
	}

	for _, tc := range tt {
		t.Run(tc.name, func(t *testing.T) {
			runner := &execRunnerStub{failOn: tc.failOn, replies: map[string]string{bitcoind: "119", "lightning-cli --network=regtest getinfo": `{"id":"03cln"}`, "lncli --network=regtest getinfo": `{"identity_pubkey":"02lnd"}`}}
			err := NewManager(runner, Options{}).deployFailure(context.Background(), &deployment{kc: "/tmp/kc.yaml", ns: "a21-demo", present: members{{name: clnNode, component: clnNode, role: RoleShopNode}}, adding: Part{Name: "lnd", Role: RoleWalletNode}}, "lnd", tc.cause)
			require.EqualError(t, err, tc.expectedError.Error())
			var output *DeployError
			require.ErrorAs(t, err, &output)
			assert.Equal(t, tc.expectedError.Component, output.Component)
		})
	}
}

func TestManager_LNDFailure_ClusterDown(t *testing.T) {
	cause := &DeployError{Component: "cln<->lnd", Err: errors.New("open channel lnd->cln-alice: refused")}
	err := NewManager(&probeRunnerStub{failOn: "namespace"}, Options{}).deployFailure(context.Background(), &deployment{kc: "/tmp/kc.yaml", ns: "a21-demo", adding: Part{Name: "lnd", Role: RoleWalletNode}}, "lnd", cause)
	require.EqualError(t, err, "the lab itself failed: the cluster does not answer: open channel lnd->cln-alice: refused")
	var output *DeployError
	assert.False(t, errors.As(err, &output))
}

func deployAll(m *Manager, ctx context.Context, kc, ns, runID string, opts UpOptions) (Credentials, error) {
	d := &deployment{kc: kc, ns: ns, runID: runID, opts: opts}
	if err := m.deployParts(ctx, d); err != nil {
		return Credentials{}, err
	}
	return d.creds, nil
}

type execRunnerStub struct {
	Runner
	replies   map[string]string
	overrides map[string]string
	failOn    string
	mu        sync.Mutex
	calls     []string
	releases  []string
	roles     []string
	peers     []string
	stdin     []byte
	inputs    [][]byte
	inputErr  error
}

func (r *execRunnerStub) RunInput(_ context.Context, stdin []byte, _ string, _ ...string) ([]byte, error) {
	r.stdin = stdin
	r.inputs = append(r.inputs, stdin)
	return nil, r.inputErr
}

type createdSecret struct {
	Metadata map[string]any    `json:"metadata"`
	Data     map[string][]byte `json:"data"`
}

func (r *execRunnerStub) secrets(t *testing.T) []createdSecret {
	t.Helper()
	out := make([]createdSecret, len(r.inputs))
	for i, raw := range r.inputs {
		require.NoError(t, json.Unmarshal(raw, &out[i]))
	}
	return out
}

func (r *execRunnerStub) Run(_ context.Context, name string, args ...string) ([]byte, error) {
	if out, ok := networkReply(name, args); ok {
		return out, nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if name == "helm" {
		r.releases = append(r.releases, args[2])
		if last := args[len(args)-1]; strings.HasPrefix(last, "bitcoind.peers=") {
			r.peers = append(r.peers, args[2]+" "+last)
		}
		for _, arg := range args {
			if role, ok := strings.CutPrefix(arg, "role="); ok {
				r.roles = append(r.roles, args[2]+" "+role)
			}
		}
		if r.failOn == "helm "+args[2] {
			return nil, errors.New("refused")
		}
		return nil, nil
	}
	_, command, _ := strings.Cut(strings.Join(args, " "), " -- ")
	r.calls = append(r.calls, command)
	if r.failOn != "" && command == r.failOn {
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
