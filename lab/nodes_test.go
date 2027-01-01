package lab

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/gugabfigueiredo/area21/internal/app"
	"github.com/gugabfigueiredo/area21/internal/lights"
	"github.com/gugabfigueiredo/area21/versions"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// inPlace labels a Deployment the way the charts of the two nodes do.
func inPlace(deployment, component, role string) string {
	return strings.Replace(deployment, `"area21.dev/relay-variant":""`, `"app.kubernetes.io/component":"`+component+`","area21.dev/role":"`+role+`"`, 1)
}

func TestNewParts_Places(t *testing.T) {
	chain := Part{Name: "bitcoind", Role: RoleChain}
	needs := []Role{RoleChain}
	tt := []struct {
		name           string
		input          string
		expectedOutput Parts
		expectedError  string
	}{
		{name: "no place named - should keep cln as the shop and lnd for wallets", input: "bitcoind,cln,lnd", expectedOutput: Parts{chain, {Name: "cln", Role: RoleShopNode, Needs: needs}, {Name: "lnd", Role: RoleWalletNode, Needs: needs}}},
		{name: "both traded - should give each a name of its own", input: "bitcoind,shop-node=lnd,wallet-node=cln", expectedOutput: Parts{chain, {Name: "lnd-shop", Component: "lnd", Role: RoleShopNode, Needs: needs}, {Name: "cln-wallet", Component: "cln", Role: RoleWalletNode, Needs: needs}}},
		{name: "lnd in both places - should hold two parts", input: "bitcoind,shop-node=lnd,lnd", expectedOutput: Parts{chain, {Name: "lnd-shop", Component: "lnd", Role: RoleShopNode, Needs: needs}, {Name: "lnd", Role: RoleWalletNode, Needs: needs}}},
		{name: "cln in both places - should hold two parts", input: "bitcoind,cln,wallet-node=cln", expectedOutput: Parts{chain, {Name: "cln", Role: RoleShopNode, Needs: needs}, {Name: "cln-wallet", Component: "cln", Role: RoleWalletNode, Needs: needs}}},
		{name: "default place named - should be the same as without it", input: "bitcoind,shop-node=cln", expectedOutput: Parts{chain, {Name: "cln", Role: RoleShopNode, Needs: needs}}},
		{name: "two shops - should refuse", input: "bitcoind,cln,shop-node=lnd", expectedError: "invalid parts: cln and lnd-shop both fill the shop-node role"},
		{name: "part that cannot take the place - should name its own", input: "bitcoind,shop-node=strfry", expectedError: "invalid parts: strfry fills the relay slot, not shop-node"},
		{name: "zap on a cln - should refuse, because it speaks to lnd alone", input: "bitcoind,wallet-node=cln,strfry,zap", expectedError: "invalid parts: zap works with lnd only, not with cln-wallet"},
	}
	for _, tc := range tt {
		t.Run(tc.name, func(t *testing.T) {
			output, err := ParseParts(tc.input)
			if tc.expectedError != "" {
				require.EqualError(t, err, tc.expectedError)
			} else {
				require.NoError(t, err)
			}
			assert.Equal(t, tc.expectedOutput, output)
		})
	}
}

func TestMembers_Places(t *testing.T) {
	older := deploymentJSON("a21-demo", "lnd-shop", "", "x:1")
	tt := []struct {
		name           string
		input          []string
		expectedOutput members
	}{
		{name: "nodes of an older a21 without a place - should stay where they were", input: []string{deploymentJSON("a21-demo", "cln-alice", "", "x:1"), deploymentJSON("a21-demo", "cln-bob", "", "x:1"), inPlace(deploymentJSON("a21-demo", "lnd-2", "", "x:1"), "lnd", "")},
			expectedOutput: members{{name: "cln", component: "cln", role: RoleShopNode, image: "x:1"}, {name: "lnd-2", component: "lnd", role: RoleWalletNode, image: "x:1"}}},
		{name: "older node that has the name of a shop - should still be a wallet's node", input: []string{inPlace(older, "lnd", "")}, expectedOutput: members{{name: "lnd-shop", component: "lnd", role: RoleWalletNode, image: "x:1"}}},
		{name: "nodes that traded places - should read the place from the label", input: []string{inPlace(older, "lnd", "shop-node"), inPlace(deploymentJSON("a21-demo", "mine", "", "x:1"), "cln", "wallet-node")},
			expectedOutput: members{{name: "lnd-shop", component: "lnd", role: RoleShopNode, image: "x:1"}, {name: "mine", component: "cln", role: RoleWalletNode, image: "x:1"}}},
	}
	for _, tc := range tt {
		t.Run(tc.name, func(t *testing.T) {
			output, err := decodeMembers([]byte(deploymentList(tc.input...)))
			require.NoError(t, err)
			assert.Equal(t, tc.expectedOutput, output["a21-demo"])
		})
	}
}

func TestChooseUsed_ZapOnCLN(t *testing.T) {
	present := members{{name: "cln-wallet", component: clnNode, role: RoleWalletNode}}
	_, err := chooseUsed("a21-demo", present, Part{Name: zapNode, Role: RoleZap}, AddOptions{})
	require.EqualError(t, err, "invalid parts: zap works with lnd only, and cln-wallet is cln; name an lnd with --node")
}

func TestManager_Up_EveryMix(t *testing.T) {
	useTempCache(t)
	manifest := versions.Manifest{Components: map[string]versions.Component{"coredns": {}, "bitcoind": {}, "cln": {}, "lnd": {}}}
	tt := []struct {
		name             string
		input            string
		expectedOpen     string
		expectedReleases []string
		expectedRoles    []string
	}{
		{name: "cln sells and lnd pays - should open from lnd", input: "bitcoind,cln,lnd", expectedOpen: "lncli --network=regtest openchannel --node_key=03cln", expectedReleases: []string{"bitcoind", "cln-alice", "cln-bob", "lnd"}, expectedRoles: []string{"cln-alice shop-node", "cln-bob shop-node", "lnd wallet-node"}},
		{name: "lnd sells and cln pays - should open from cln", input: "bitcoind,shop-node=lnd,wallet-node=cln", expectedOpen: "lightning-cli --network=regtest -k fundchannel id=02lnd", expectedReleases: []string{"bitcoind", "lnd-shop", "cln-wallet"}, expectedRoles: []string{"lnd-shop shop-node", "cln-wallet wallet-node"}},
		{name: "lnd on both sides - should open from lnd", input: "bitcoind,shop-node=lnd,lnd", expectedOpen: "lncli --network=regtest openchannel --node_key=02lnd", expectedReleases: []string{"bitcoind", "lnd-shop", "lnd"}, expectedRoles: []string{"lnd-shop shop-node", "lnd wallet-node"}},
		{name: "cln on both sides - should open from cln", input: "bitcoind,cln,wallet-node=cln", expectedOpen: "lightning-cli --network=regtest -k fundchannel id=03cln", expectedReleases: []string{"bitcoind", "cln-alice", "cln-bob", "cln-wallet"}, expectedRoles: []string{"cln-alice shop-node", "cln-bob shop-node", "cln-wallet wallet-node"}},
	}
	for _, tc := range tt {
		t.Run(tc.name, func(t *testing.T) {
			parts, err := ParseParts(tc.input)
			require.NoError(t, err)
			runner := &execRunnerStub{replies: bothKinds()}
			_, err = deployAll(NewManager(runner, Options{}), context.Background(), "kc", "a21-demo", "demo", UpOptions{Parts: parts, Manifest: manifest, ChartsFS: fstest.MapFS{}})
			require.NoError(t, err)
			assert.ElementsMatch(t, tc.expectedReleases, runner.releases)
			assert.ElementsMatch(t, tc.expectedRoles, runner.roles)
			assert.Contains(t, strings.Join(runner.calls, "\n"), tc.expectedOpen)
		})
	}
}

// bothKinds answers for every node of a kind alike, with channels to either kind.
func bothKinds() map[string]string {
	const cln, lnd = "lightning-cli --network=regtest ", "lncli --network=regtest "
	out := map[string]string{}
	for command, reply := range lightningReplies {
		out[command] = reply
	}
	for command, reply := range map[string]string{
		cln + "getinfo":          `{"id":"03cln"}`,
		cln + "newaddr bech32":   `{"bech32":"bcrt1qcln"}`,
		cln + "listfunds":        `{"outputs":[{"status":"confirmed"}]}`,
		cln + "listpeerchannels": `{"channels":[{"state":"CHANNELD_NORMAL","peer_id":"02lnd"},{"state":"CHANNELD_NORMAL","peer_id":"03cln"}]}`,
		lnd + "newaddress p2wkh": `{"address":"bcrt1qlnd"}`,
		lnd + "getinfo":          `{"identity_pubkey":"02lnd","synced_to_chain":true,"block_height":1000}`,
		lnd + "walletbalance":    `{"confirmed_balance":"1000000000"}`,
		lnd + "listchannels":     `{"channels":[{"active":true,"remote_pubkey":"03cln"},{"active":true,"remote_pubkey":"02lnd"}]}`,
		"bitcoin-cli -datadir=/home/bitcoin/.bitcoin -regtest getblockcount": "119",
	} {
		out[command] = reply
	}
	for _, peer := range []string{"02lnd", "03cln"} {
		out[cln+"-k fundchannel id="+peer+" amount=1000000 push_msat=500000000"] = `{"txid":"f1"}`
		out[lnd+"openchannel --node_key="+peer+" --local_amt=1000000 --push_amt=500000"] = `{"funding_txid":"f2"}`
	}
	return out
}

func TestManager_JoinShop_Failures(t *testing.T) {
	const open = "lightning-cli --network=regtest -k fundchannel id=02lnd amount=1000000 push_msat=500000000"
	tt := []struct {
		name          string
		replies       map[string]string
		failOn        string
		expectedError string
	}{
		{name: "shop is not reached - should name both", failOn: "lightning-cli --network=regtest connect 02lnd lnd-shop 9735", expectedError: "connect cln-wallet to lnd-shop: refused"},
		{name: "channel is refused - should name both", failOn: open, expectedError: "open channel cln-wallet->lnd-shop: cln-wallet fundchannel: refused"},
		{name: "channel is not readable - should say so", replies: map[string]string{open: "{"}, expectedError: "open channel cln-wallet->lnd-shop: decode cln-wallet fundchannel: unexpected end of JSON input"},
		{name: "height is unknown - should open nothing", failOn: "bitcoin-cli -datadir=/home/bitcoin/.bitcoin -regtest getblockcount", expectedError: "getblockcount: refused"},
	}
	for _, tc := range tt {
		t.Run(tc.name, func(t *testing.T) {
			m := NewManager(&execRunnerStub{replies: bothKinds(), overrides: tc.replies, failOn: tc.failOn}, Options{})
			err := m.joinShop(context.Background(), "kc", "a21-demo", m.lightning("kc", "a21-demo", clnNode, clnWalletNode), m.lightning("kc", "a21-demo", lndNode, lndShopNode), "03cln", "02lnd")
			require.EqualError(t, err, tc.expectedError)
		})
	}
}

func TestCLNAt_Payments(t *testing.T) {
	tt := []struct {
		name           string
		input          string
		expectedOutput lights.Report
		expectedError  string
	}{
		{name: "one of each - should tell a payment under way from one that failed", input: `{"pays":[
			{"bolt11":"lnbc1","payment_hash":"h1","amount_msat":21000,"status":"complete","created_at":10,"completed_at":12},
			{"bolt11":"lnbc2","payment_hash":"h2","amount_msat":5,"status":"pending","created_at":11},
			{"bolt11":"lnbc3","payment_hash":"h3","status":"failed","created_at":12}]}`,
			expectedOutput: lights.Report{Payments: []lights.Payment{
				{Bolt11: "lnbc1", Hash: "h1", Msat: 21000, State: lights.Succeeded, Started: time.Unix(10, 0), Rounded: time.Second, Tries: 1, Ended: time.Unix(12, 0)},
				{Bolt11: "lnbc2", Hash: "h2", Msat: 5, State: lights.UnderWay, Started: time.Unix(11, 0), Rounded: time.Second, Tries: 1},
				{Bolt11: "lnbc3", Hash: "h3", State: lights.Failed, Started: time.Unix(12, 0), Rounded: time.Second, Tries: 1},
			}}},
		{name: "state that a21 does not know - should count as under way, because the money may be gone", input: `{"pays":[{"payment_hash":"h1","status":"odd","created_at":10}]}`,
			expectedOutput: lights.Report{Payments: []lights.Payment{{Hash: "h1", State: lights.UnderWay, Started: time.Unix(10, 0), Rounded: time.Second, Tries: 1}}}},
		{name: "second try failed while the first goes on - should be under way", input: `{"pays":[{"payment_hash":"h1","status":"pending","created_at":10},{"payment_hash":"h1","status":"failed","created_at":20}]}`,
			expectedOutput: lights.Report{Payments: []lights.Payment{{Hash: "h1", State: lights.UnderWay, Started: time.Unix(10, 0), Rounded: time.Second, Tries: 2}}}},
		{name: "failed try listed before the one that paid - should have paid", input: `{"pays":[{"payment_hash":"h1","status":"failed","created_at":10},{"payment_hash":"h1","status":"complete","created_at":20,"completed_at":21},{"payment_hash":"h1","status":"pending","created_at":22}]}`,
			expectedOutput: lights.Report{Payments: []lights.Payment{{Hash: "h1", State: lights.Succeeded, Started: time.Unix(20, 0), Rounded: time.Second, Tries: 3, Ended: time.Unix(21, 0)}}}},
		{name: "two tries under way - should count from the first, because the money may be on its way since then", input: `{"pays":[{"payment_hash":"h1","status":"pending","created_at":20},{"payment_hash":"h1","status":"pending","created_at":10}]}`,
			expectedOutput: lights.Report{Payments: []lights.Payment{{Hash: "h1", State: lights.UnderWay, Started: time.Unix(10, 0), Rounded: time.Second, Tries: 2}}}},
		{name: "two tries failed - should count from the last", input: `{"pays":[{"payment_hash":"h1","status":"failed","created_at":20},{"payment_hash":"h1","status":"failed","created_at":10}]}`,
			expectedOutput: lights.Report{Payments: []lights.Payment{{Hash: "h1", State: lights.Failed, Started: time.Unix(20, 0), Rounded: time.Second, Tries: 2}}}},
		{name: "answer is cut short - should not be taken for no payments", input: `{"pays":[`, expectedError: "decode cln-wallet listpays: unexpected end of JSON input"},
	}
	for _, tc := range tt {
		t.Run(tc.name, func(t *testing.T) {
			m := NewManager(&execRunnerStub{replies: map[string]string{"lightning-cli --network=regtest listpays": tc.input}}, Options{})
			output, err := m.lightning("kc", "a21-demo", clnNode, clnWalletNode).payments(context.Background())
			if tc.expectedError != "" {
				require.EqualError(t, err, tc.expectedError)
			} else {
				require.NoError(t, err)
			}
			assert.Equal(t, tc.expectedOutput, output)
		})
	}
}

func TestLNDAt_Invoices(t *testing.T) {
	const command = "lncli --network=regtest listinvoices --max_invoices 500"
	m := NewManager(&execRunnerStub{replies: map[string]string{command: `{"invoices":[
		{"payment_request":"lnbc1","r_hash":"h1","value_msat":"21000","state":"SETTLED","settle_date":"1798600000"},
		{"payment_request":"lnbc2","r_hash":"h2","value_msat":"5","state":"ACCEPTED","settle_date":"0"}]}`}}, Options{})
	output, err := m.lightning("kc", "a21-demo", lndNode, lndShopNode).invoices(context.Background())
	require.NoError(t, err)
	assert.Equal(t, lights.Report{Invoices: []lights.Invoice{{Bolt11: "lnbc1", Hash: "h1", Msat: 21000, Paid: true, PaidAt: time.Unix(1798600000, 0)}, {Bolt11: "lnbc2", Hash: "h2", Msat: 5}}}, output)

	m = NewManager(&execRunnerStub{failOn: command}, Options{})
	_, err = m.lightning("kc", "a21-demo", lndNode, lndShopNode).invoices(context.Background())
	require.EqualError(t, err, "lnd listinvoices: refused")
}

func TestLightningNode_Invoice(t *testing.T) {
	const cln, lnd = "lightning-cli --network=regtest invoice 21000 a21-1 area21 shop", "lncli --network=regtest addinvoice --memo=a21-1 --amt=21"
	tt := []struct {
		name           string
		component      string
		replies        map[string]string
		expectedOutput app.Invoice
		expectedError  string
	}{
		{name: "cln sells - should ask in millisatoshis", component: clnNode, replies: map[string]string{cln: `{"bolt11":"lnbc1","payment_hash":"h1"}`}, expectedOutput: app.Invoice{Bolt11: "lnbc1", Hash: "h1"}},
		{name: "lnd sells - should ask in satoshis", component: lndNode, replies: map[string]string{lnd: `{"payment_request":"lnbc1","r_hash":"h1"}`}, expectedOutput: app.Invoice{Bolt11: "lnbc1", Hash: "h1"}},
		{name: "invoice without a hash - should refuse it", component: lndNode, replies: map[string]string{lnd: `{"payment_request":"lnbc1"}`}, expectedError: "shop returned an incomplete invoice"},
	}
	for _, tc := range tt {
		t.Run(tc.name, func(t *testing.T) {
			m := NewManager(&execRunnerStub{replies: tc.replies}, Options{})
			output, err := m.lightning("kc", "a21-demo", tc.component, "shop").invoice(context.Background(), "a21-1", 21)
			if tc.expectedError != "" {
				require.EqualError(t, err, tc.expectedError)
			} else {
				require.NoError(t, err)
			}
			assert.Equal(t, tc.expectedOutput, output)
		})
	}
}

func TestManager_AlbyHubAccess_CLN(t *testing.T) {
	files := map[string]string{"cat /root/.lightning/regtest/ca.pem": "CA", "cat /root/.lightning/regtest/client.pem": "CERT", "cat /root/.lightning/regtest/client-key.pem": "KEY"}
	tt := []struct {
		name           string
		overrides      map[string]string
		failOn         string
		expectedOutput map[string][]byte
		expectedError  error
	}{
		{name: "cln behind the wallet - should hand over its own key and never the one that makes keys", expectedOutput: map[string][]byte{"ca.pem": []byte("CA"), "client.pem": []byte("CERT"), "client-key.pem": []byte("KEY")}},
		{name: "key is empty - should hand over nothing", overrides: map[string]string{"cat /root/.lightning/regtest/client-key.pem": ""}, expectedError: errors.New("read client-key.pem of cln-wallet: file is empty")},
		{name: "node does not answer - should hand over nothing", failOn: "cat /root/.lightning/regtest/ca.pem", expectedError: errors.New("read ca.pem of cln-wallet: refused")},
	}
	for _, tc := range tt {
		t.Run(tc.name, func(t *testing.T) {
			runner := &execRunnerStub{replies: files, overrides: tc.overrides, failOn: tc.failOn}
			output, err := NewManager(runner, Options{}).albyHubAccess(context.Background(), walletTarget{kc: "kc", ns: "a21-demo", node: clnWalletNode, software: clnNode})
			if tc.expectedError != nil {
				require.EqualError(t, err, tc.expectedError.Error())
			} else {
				require.NoError(t, err)
			}
			assert.Equal(t, tc.expectedOutput, output)
			assert.NotContains(t, strings.Join(runner.calls, " "), "ca-key.pem")
		})
	}
}

func TestAlbyHubChart_Node(t *testing.T) {
	tt := []struct {
		name           string
		args           []string
		expectedOutput []string
	}{
		{name: "lnd - should hold its certificate and a macaroon", expectedOutput: []string{"LN_BACKEND_TYPE LND", "LND_ADDRESS lnd.example.com:10009", "tls.cert", "lnd.macaroon"}},
		{name: "cln - should hold the key of a client", args: []string{"--set-string", "backend=CLN,node=cln-wallet"}, expectedOutput: []string{"LN_BACKEND_TYPE CLN", "CLN_ADDRESS cln-wallet.example.com:9736", "ca.pem", "client.pem", "client-key.pem"}},
	}
	for _, tc := range tt {
		t.Run(tc.name, func(t *testing.T) {
			var output []string
			for _, found := range regexp.MustCompile(`- name: (LN_BACKEND_TYPE|LND_ADDRESS|CLN_ADDRESS)\s+value: "([^"]+)"|- key: (\S+\.\S+)`).FindAllStringSubmatch(renderChart(t, "alby-hub", tc.args...), -1) {
				output = append(output, strings.TrimSpace(found[1]+" "+found[2]+found[3]))
			}
			assert.Equal(t, tc.expectedOutput, output)
		})
	}
}

func TestManager_JoinShop_WaitsForTheShop(t *testing.T) {
	runner := &execRunnerStub{replies: bothKinds()}
	m := NewManager(runner, Options{})
	require.NoError(t, m.joinShop(context.Background(), "kc", "a21-demo", m.lightning("kc", "a21-demo", clnNode, clnWalletNode), m.lightning("kc", "a21-demo", lndNode, lndShopNode), "03cln", "02lnd"))
	synced := slices.Index(runner.calls, "lncli --network=regtest walletbalance")
	require.GreaterOrEqual(t, synced, 0, "the shop was never asked whether it is at the height of the chain")
	assert.Less(t, synced, slices.Index(runner.calls, "lightning-cli --network=regtest -k fundchannel id=02lnd amount=1000000 push_msat=500000000"))
}

func TestWatcher_Nodes_AsksEachInItsWay(t *testing.T) {
	tt := []struct {
		name           string
		input          members
		expectedOutput map[string]string
	}{
		{name: "default places - should ask cln for invoices and lnd for payments", input: members{{name: clnNode, component: clnNode, role: RoleShopNode}, {name: lndNode, component: lndNode, role: RoleWalletNode}},
			expectedOutput: map[string]string{"cln-alice": "lightning-cli --network=regtest listinvoices", "cln-bob": "lightning-cli --network=regtest listinvoices", "lnd": "lncli --network=regtest listpayments --include_incomplete --max_payments 500"}},
		{name: "traded places - should ask lnd for invoices and cln for payments", input: members{{name: lndShopNode, component: lndNode, role: RoleShopNode}, {name: clnWalletNode, component: clnNode, role: RoleWalletNode}},
			expectedOutput: map[string]string{"lnd-shop": "lncli --network=regtest listinvoices --max_invoices 500", "cln-wallet": "lightning-cli --network=regtest listpays"}},
	}
	for _, tc := range tt {
		t.Run(tc.name, func(t *testing.T) {
			output := map[string]string{}
			runner := &execRunnerStub{}
			for name, ask := range (&watcher{m: NewManager(runner, Options{})}).nodes(tc.input) {
				_, err := ask(context.Background())
				require.Error(t, err)
				output[name] = runner.calls[len(runner.calls)-1]
			}
			assert.Equal(t, tc.expectedOutput, output)
		})
	}
}

func TestCharts_CarryThePlace(t *testing.T) {
	for _, chart := range []string{"cln", "lnd"} {
		for _, role := range []Role{RoleShopNode, RoleWalletNode} {
			t.Run(chart+" as "+string(role)+" - should say so on its pod", func(t *testing.T) {
				_, template, found := strings.Cut(renderChart(t, chart, "--set-string", "role="+string(role)), "  template:\n")
				require.True(t, found)
				assert.Contains(t, template, `area21.dev/role: "`+string(role)+`"`)
			})
		}
	}
}

func TestManager_InstallAlbyHub_Backend(t *testing.T) {
	for software, expected := range map[string]string{clnNode: "backend=CLN", lndNode: "backend=LND"} {
		t.Run("wallet on "+software+" - should tell the chart", func(t *testing.T) {
			runner := &labRunner{}
			require.NoError(t, NewManager(runner, Options{}).installAlbyHub(context.Background(), walletTarget{name: "hub", software: software, charts: labCharts{dns: "10.43.0.53"}, manifest: versions.Manifest{Components: map[string]versions.Component{"alby-hub": {}}}}))
			assert.Contains(t, runner.installArgs, "--set-string "+expected+" ")
		})
	}
}

func TestAlbyHubClient_Setup_Backend(t *testing.T) {
	for software, expected := range map[string]string{clnNode: "CLN", lndNode: "LND"} {
		t.Run("wallet on "+software+" - should name it at the setup", func(t *testing.T) {
			stub := &hubStub{}
			srv := httptest.NewServer(stub)
			defer srv.Close()
			_, err := (&albyHubClient{baseURL: srv.URL, http: http.DefaultClient, limit: time.Minute}).connect(context.Background(), software, walletGrants)
			require.NoError(t, err)
			assert.Equal(t, expected, stub.calls[0].body["backendType"])
		})
	}
}

func TestManager_DeployFailure_Places(t *testing.T) {
	cause := errors.New("refused by the other side")
	present := members{{name: lndShopNode, component: lndNode, role: RoleShopNode}, {name: clnWalletNode, component: clnNode, role: RoleWalletNode}}
	tt := []struct {
		name              string
		component         string
		cause             error
		failOn            string
		expectedComponent string
		expectedError     string
	}{
		{name: "cln of a wallet died - should blame it and not the wallet", component: "alby-hub", cause: cause, failOn: "lightning-cli --network=regtest getinfo", expectedComponent: "cln", expectedError: "cln-wallet stopped answering: refused by the other side"},
		{name: "cln of a wallet answers - should blame the wallet", component: "alby-hub", cause: cause, expectedComponent: "alby-hub", expectedError: "refused by the other side"},
		{name: "lnd of the shop died while the channel opened - should blame it", component: "cln", cause: &DeployError{Component: "cln<->lnd", Err: cause}, failOn: "lncli --network=regtest getinfo", expectedComponent: "lnd", expectedError: "lnd-shop stopped answering: refused by the other side"},
	}
	for _, tc := range tt {
		t.Run(tc.name, func(t *testing.T) {
			d := &deployment{kc: "kc", ns: "a21-demo", uses: clnWalletNode, present: present}
			err := NewManager(&execRunnerStub{replies: bothKinds(), failOn: tc.failOn}, Options{}).deployFailure(context.Background(), d, tc.component, tc.cause)
			var blamed *DeployError
			require.ErrorAs(t, err, &blamed)
			require.EqualError(t, err, tc.expectedError)
			assert.Equal(t, tc.expectedComponent, blamed.Component)
		})
	}
}

func TestManager_DeployApp_BlamesTheShop(t *testing.T) {
	d := &deployment{kc: "kc", ns: "a21-demo", adding: Part{Name: AppPart, Role: RoleApp}, present: members{{name: lndShopNode, component: lndNode, role: RoleShopNode}},
		opts: UpOptions{app: &app.Settings{Steps: app.Steps{{Pay: 21}}}}}
	blamed, err := NewManager(&execRunnerStub{}, Options{}).deployApp(context.Background(), d)
	require.EqualError(t, err, "decode lnd addinvoice: unexpected end of JSON input")
	assert.Equal(t, "lnd", blamed)
}

func TestManager_ReadRunning_Places(t *testing.T) {
	const certificate = "cat /root/.lnd/tls.cert"
	shop := member{name: lndShopNode, component: lndNode, role: RoleShopNode}
	wallet := Part{Name: "alby-hub", Role: RoleWallet, Needs: []Role{RoleWalletNode, RoleRelay}}
	replies := bothKinds()
	replies[certificate] = "PEM"
	tt := []struct {
		name            string
		node            string
		adding          Part
		expectedCert    string
		expectedShopPub string
	}{
		{name: "wallet on cln - should not look for the certificate of an lnd", node: clnNode, adding: wallet},
		{name: "wallet on lnd - should read its certificate", node: lndNode, adding: wallet, expectedCert: "PEM"},
		{name: "node joins a shop on lnd - should read the key of that shop", node: lndNode, adding: Part{Name: "cln-2", Component: clnNode, Role: RoleWalletNode}, expectedShopPub: "02lnd"},
	}
	for _, tc := range tt {
		t.Run(tc.name, func(t *testing.T) {
			present := members{shop, {name: "node", component: tc.node, role: RoleWalletNode}}
			runner := &execRunnerStub{replies: replies}
			d := &deployment{kc: "kc", ns: "a21-demo", uses: "node", present: present}
			_, err := NewManager(runner, Options{}).readRunning(context.Background(), d, present, tc.adding)
			require.NoError(t, err)
			assert.Equal(t, tc.expectedCert, d.creds.LNDTLSCert)
			assert.Equal(t, tc.expectedCert != "", runner.called(certificate))
			assert.Equal(t, tc.expectedShopPub, d.shopPub)
		})
	}
}
