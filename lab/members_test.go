package lab

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/gugabfigueiredo/area21/versions"
)

const (
	cliPrefix        = "bitcoin-cli -datadir=/home/bitcoin/.bitcoin -regtest "
	blockCountCall   = cliPrefix + "getblockcount"
	walletsCall      = cliPrefix + "listwallets"
	createWalletCall = cliPrefix + "createwallet default false false  false true true"

	membersKC      = "/tmp/area21-kc.yaml"
	membersCall    = "kubectl --kubeconfig " + membersKC + " -n a21-demo get deployments -o json"
	namespaceCall  = "kubectl --kubeconfig " + membersKC + " get namespace a21-demo -o json --ignore-not-found=true"
	demoNamespace  = `{"metadata":{"name":"a21-demo","labels":{"app.kubernetes.io/managed-by":"area21","area21.dev/ephemeral":"true"}}}`
	stagingLab     = `{"metadata":{"name":"a21-demo","labels":{"app.kubernetes.io/managed-by":"area21","area21.dev/ephemeral":"false"}}}`
	uninstallRelay = "helm uninstall strfry --ignore-not-found --wait --timeout 2m0s --kubeconfig " + membersKC + " --namespace a21-demo"
)

func TestManager_Add_Refusals(t *testing.T) {
	useTempCache(t)
	bitcoind := deploymentJSON("a21-demo", "bitcoind", "", "bitcoin/bitcoin:28.1")
	alice := deploymentJSON("a21-demo", "cln-alice", "", "x:1")
	bob := deploymentJSON("a21-demo", "cln-bob", "", "x:1")
	lnd := deploymentJSON("a21-demo", "lnd", "", "x:1")
	strfry := deploymentJSON("a21-demo", "strfry", "strfry", "x:1")
	login := strings.Replace(deploymentJSON("a21-demo", "khatru", "khatru", "x:1"), `"env":[]`, `"env":[{"name":"A21_RELAY_REQUIRE_AUTH","value":"true"}]`, 1)
	zap := deploymentJSON("a21-demo", "zap", "", "x:1")
	hub := deploymentJSON("a21-demo", "alby-hub", "", "x:1")
	hubOnStrfry := walletJSON("ws://khatru.example.com:7777,ws://strfry.example.com:7777")
	nostrRS := deploymentJSON("a21-demo", "nostr-rs-relay", "nostr-rs-relay", "x:1")

	tt := []struct {
		name          string
		lab           string
		namespace     string
		running       []string
		part          string
		as            string
		relays        []string
		requireAuth   bool
		expectedError string
	}{
		{name: "unknown part - should list the valid ones", part: "electrs", expectedError: `invalid parts: unknown part "electrs" (valid: ` + strings.Join(PartNames(), ", ") + ", " + referenceForms + ")"},
		{name: "not a lab name - should refuse", lab: "kube-system", part: "strfry", expectedError: `namespace is not managed by area21: "kube-system" must match a21-<run-id>`},
		{name: "monitoring namespace - should refuse", lab: ObservabilityNamespace, part: "strfry", expectedError: "namespace is not managed by area21: a21-observability is the observability stack, not a lab"},
		{name: "no such lab - should say so", namespace: " ", part: "strfry", expectedError: "namespace not found: a21-demo"},
		{name: "same part already there - should say so", running: []string{strfry}, part: "strfry", expectedError: "invalid parts: strfry is already in a21-demo; choose another name with --name, or remove it first if an interrupted command left it half set up"},
		{name: "name taken by another relay - should say so", running: []string{strfry}, part: "khatru", as: "strfry", expectedError: "invalid parts: strfry is already in a21-demo; choose another name with --name, or remove it first if an interrupted command left it half set up"},
		{name: "name of a part that is no relay - should refuse", part: "khatru", as: "lnd", expectedError: `invalid parts: name "lnd" is taken by area21`},
		{name: "name of the lab's name server - should refuse", part: "khatru", as: "lab-dns", expectedError: `invalid parts: name "lab-dns" is taken by area21`},
		{name: "name of half a pair - should refuse", part: "khatru", as: "cln-bob", expectedError: `invalid parts: name "cln-bob" is taken by area21`},
		{name: "name that is no address - should refuse", part: "khatru", as: "My_Relay", expectedError: `invalid parts: name "My_Relay" must start with a letter and have only lowercase letters, digits and dashes, at most 40 in all`},
		{name: "name that starts with a digit - should refuse", part: "khatru", as: "2nd", expectedError: `invalid parts: name "2nd" must start with a letter and have only lowercase letters, digits and dashes, at most 40 in all`},
		{name: "name for a part of which there is one - should refuse", part: "cln", as: "cln-2", expectedError: "invalid parts: only a wallet's node, a relay, a wallet or an app can have a name of its own, cln keeps its name"},
		{name: "wallet among several relays - should ask which", running: []string{bitcoind, lnd, strfry, nostrRS}, part: "alby-hub", expectedError: "invalid relay option: a21-demo has several relays; say which ones alby-hub uses with --relay (one or more of nostr-rs-relay,strfry)"},
		{name: "wallet on a relay that is not there - should list what is", running: []string{bitcoind, lnd, strfry}, part: "alby-hub", relays: []string{"strfry", "khatru"}, expectedError: `invalid relay option: a21-demo has no relay called "khatru" (it has: strfry)`},
		{name: "wallet on a part that is no relay - should refuse", running: []string{bitcoind, lnd, strfry}, part: "alby-hub", relays: []string{"lnd"}, expectedError: `invalid relay option: a21-demo has no relay called "lnd" (it has: strfry)`},
		{name: "wallet on the same relay twice - should refuse", running: []string{bitcoind, lnd, strfry}, part: "alby-hub", relays: []string{"strfry", " strfry"}, expectedError: "invalid relay option: relay strfry is listed twice"},
		{name: "relays for a part that takes none - should refuse", running: []string{bitcoind, lnd, strfry}, part: "zap", relays: []string{"strfry"}, expectedError: "invalid relay option: --relay is for wallets, zap is not told which relays to use"},
		{name: "wallet on a relay that demands login - should refuse", running: []string{bitcoind, lnd, strfry, login}, part: "alby-hub", relays: []string{"strfry", "khatru"}, expectedError: "invalid relay option: alby-hub cannot log in to khatru, which was added with --require-auth"},
		{name: "login on an address a wallet uses - should refuse", running: []string{bitcoind, lnd, strfry, hubOnStrfry}, part: "khatru", requireAuth: true, expectedError: "invalid relay option: --require-auth does not work with alby-hub: it cannot log in to a relay"},
		{name: "login on another relay under a new name - should refuse", part: "strfry", as: "khatru", requireAuth: true, expectedError: "invalid relay option: --require-auth is only supported with khatru, got strfry"},
		{name: "half of the cln pair left - should count as cln", running: []string{bitcoind, bob}, part: "cln", expectedError: "invalid parts: cln is already in a21-demo; if an interrupted command left it half set up, remove it first"},
		{name: "needs are missing - should name them all", running: []string{bitcoind}, part: "zap", expectedError: "invalid parts: zap needs lnd and a relay (strfry, nostr-rs-relay, khatru), which a21-demo does not have; add it first"},
		{name: "new chain under old nodes - should refuse", running: []string{alice, bob, lnd}, part: "bitcoind", expectedError: "invalid parts: cln and lnd in a21-demo still depend on the bitcoind that was removed and cannot use a new one; remove them first"},
		{name: "new lnd under an old wallet - should refuse", running: []string{bitcoind, strfry, hub}, part: "lnd", expectedError: "invalid parts: alby-hub in a21-demo still depend on the lnd that was removed and cannot use a new one; remove them first"},
		{name: "wallet while lnd is stopped - should refuse", running: []string{bitcoind, stoppedJSON(lnd), strfry}, part: "alby-hub", expectedError: "part is stopped: cannot add alby-hub while lnd in a21-demo is stopped; start it first"},
		{name: "lnd while the cln it opens a channel with is stopped - should refuse", running: []string{bitcoind, stoppedJSON(alice), bob}, part: "lnd", expectedError: "part is stopped: cannot add lnd while cln in a21-demo is stopped; start it first"},
		{name: "cln while the lnd it gets a channel from is stopped - should refuse", running: []string{bitcoind, stoppedJSON(lnd)}, part: "cln", expectedError: "part is stopped: cannot add cln while lnd in a21-demo is stopped; start it first"},
		{name: "program on this machine in a persistent lab - should refuse", namespace: stagingLab, part: "local:7777", expectedError: "invalid part: local-relay runs on this machine, so it cannot join a persistent lab"},
		{name: "login on another relay - should refuse", part: "strfry", requireAuth: true, expectedError: "invalid relay option: --require-auth is only supported with khatru, got strfry"},
		{name: "login on the only relay of a zap service - should refuse", running: []string{bitcoind, lnd, zap}, part: "khatru", requireAuth: true, expectedError: "invalid relay option: zap cannot log in to a relay, and a21-demo would have no relay without --require-auth"},
		{name: "service on a relay that demands login - should refuse", running: []string{bitcoind, lnd, login}, part: "zap", expectedError: "invalid relay option: zap cannot log in to a relay, and a21-demo would have no relay without --require-auth"},
	}
	for _, tc := range tt {
		t.Run(tc.name, func(t *testing.T) {
			runner := &scriptedRunner{replies: map[string][]scriptedReply{
				namespaceCall: {{out: orDefault(tc.namespace, demoNamespace)}},
				membersCall:   {{out: deploymentList(tc.running...)}},
			}}
			output, err := NewManager(runner, Options{Kubeconfig: membersKC}).Add(context.Background(), orDefault(tc.lab, "a21-demo"), AddOptions{Part: tc.part, Name: tc.as, Relays: tc.relays, RequireAuth: tc.requireAuth})
			require.EqualError(t, err, tc.expectedError)
			assert.Equal(t, Env{}, output)
			assert.Subset(t, []string{namespaceCall, membersCall}, runner.calls, "a refusal must change nothing")
		})
	}
}

func TestManager_Add(t *testing.T) {
	useTempCache(t)
	manifest := versions.Manifest{Components: map[string]versions.Component{
		"coredns": {Repository: "coredns/coredns", Tag: "1"},
		"strfry":  {Repository: "strfry", Tag: "1"}, "cln": {Repository: "cln", Tag: "1"}, "bitcoind": {Repository: "bitcoin/bitcoin", Tag: "default"},
		"lnd": {Repository: "lnd", Tag: "1"}, "zap": {Repository: "zap", Tag: "1"}, "khatru": {Repository: "khatru", Tag: "1"},
	}}
	now := time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)
	chain := deploymentJSON("a21-demo", "bitcoind", "", "bitcoin/bitcoin:29.0")
	add := func(runner *labRunner, part string, keep bool) (Env, error) {
		m := NewManager(runner, Options{Kubeconfig: membersKC, Now: func() time.Time { return now }})
		return m.Add(context.Background(), "a21-demo", AddOptions{Part: part, KeepOnFailure: keep, Manifest: manifest, ChartsFS: fstest.MapFS{}})
	}

	t.Run("relay in an empty lab - should clear leftovers, install it and describe it alone", func(t *testing.T) {
		runner := &labRunner{execRunnerStub: execRunnerStub{replies: lightningReplies}, deployments: deploymentList()}
		output, err := add(runner, "strfry", false)
		require.NoError(t, err)
		assert.Equal(t, Env{
			RunID: "demo", Namespace: "a21-demo", Parts: mustParts("strfry"), Relay: RelayStrfry, Kubeconfig: membersKC, Manifest: manifest, CreatedAt: now,
			Endpoints: Endpoints{NostrRelayIngress: "ws://strfry.demo.localhost:21080"},
		}, output)
		assert.Equal(t, []string{"uninstall strfry", "install strfry"}, runner.helm)
	})

	t.Run("second relay of a kind under its own name - should install it there and leave the first alone", func(t *testing.T) {
		runner := &labRunner{execRunnerStub: execRunnerStub{replies: lightningReplies}, deployments: deploymentList(deploymentJSON("a21-demo", "khatru", "khatru", "x:1"))}
		m := NewManager(runner, Options{Kubeconfig: membersKC, Now: func() time.Time { return now }})
		output, err := m.Add(context.Background(), "a21-demo", AddOptions{Part: "khatru", Name: "khatru-2", RequireAuth: true, Manifest: manifest, ChartsFS: fstest.MapFS{}})
		require.NoError(t, err)
		assert.Equal(t, Parts{{Name: "khatru-2", Component: "khatru", Role: RoleRelay}}, output.Parts)
		assert.Equal(t, RelayKhatru, output.Relay)
		assert.Equal(t, "ws://khatru-2.demo.localhost:21080", output.Endpoints.NostrRelayIngress)
		assert.Equal(t, []string{"uninstall khatru-2", "install khatru-2"}, runner.helm)
		assert.Contains(t, runner.installArgs, "--set-string dns.server=10.43.0.53 --set-string dns.domain=example.com")
		assert.False(t, runner.networkStarted, "lab with a name server - should not start another")
		assert.Contains(t, runner.installArgs, "--set-string name=khatru-2 --set-string variant=khatru --set-string runID=demo --set-string image.repository=khatru")
	})

	t.Run("cln next to a running lnd - should use the chain that runs and open the channel", func(t *testing.T) {
		runner := &labRunner{execRunnerStub: execRunnerStub{replies: lightningReplies}, deployments: deploymentList(chain, deploymentJSON("a21-demo", "lnd", "", "x:1"))}
		output, err := add(runner, "cln", false)
		require.NoError(t, err)
		assert.Equal(t, versions.Component{Repository: "bitcoin/bitcoin", Tag: "29.0"}, output.Manifest.Components["bitcoind"])
		assert.Equal(t, "default", manifest.Components["bitcoind"].Tag)
		assert.Contains(t, runner.installArgs, "--set-string bitcoind.image=bitcoin/bitcoin:29.0 --set-string bitcoind.peers={bitcoind,lnd,cln-")
		assert.True(t, runner.called("lncli --network=regtest openchannel --node_key="+output.Credentials.CLNAlicePubKey+" --local_amt=1000000 --push_amt=500000"))
	})

	t.Run("cln without lnd - should open no channel to it", func(t *testing.T) {
		runner := &labRunner{execRunnerStub: execRunnerStub{replies: lightningReplies}, deployments: deploymentList(chain)}
		_, err := add(runner, "cln", false)
		require.NoError(t, err)
		assert.NotContains(t, strings.Join(runner.calls, "\n"), "lncli")
	})

	t.Run("lnd next to a running cln - should open the channel", func(t *testing.T) {
		runner := &labRunner{execRunnerStub: execRunnerStub{replies: lightningReplies}, deployments: deploymentList(chain, deploymentJSON("a21-demo", "cln-alice", "", "x:1"))}
		_, err := add(runner, "lnd", false)
		require.NoError(t, err)
		assert.Contains(t, strings.Join(runner.calls, "\n"), "lncli --network=regtest openchannel")
		assert.Contains(t, runner.installArgs, "--set-string bitcoind.image=bitcoin/bitcoin:29.0 --set-string bitcoind.peers={bitcoind,cln-alice,cln-bob}")
		assert.Contains(t, strings.Join(runner.kubectl, "\n"), "get persistentvolumeclaims --ignore-not-found=true -o name lnd-data lnd-bitcoin")
	})

	t.Run("zap next to a running lnd - should hand it the certificate of that lnd", func(t *testing.T) {
		runner := &labRunner{execRunnerStub: execRunnerStub{replies: lightningReplies, overrides: map[string]string{"cat " + lndInvoiceMacaroonPath: "m"}}, deployments: deploymentList(chain, deploymentJSON("a21-demo", "lnd", "", "x:1"), deploymentJSON("a21-demo", "strfry", "strfry", "x:1"))}
		_, err := add(runner, "zap", false)
		require.NoError(t, err)
		assert.Contains(t, string(runner.stdin), `"lnd.cert":"`+base64.StdEncoding.EncodeToString([]byte(lightningReplies["cat /root/.lnd/tls.cert"]))+`"`)
		assert.Contains(t, strings.Join(runner.kubectl, "\n"), "delete secret -l app.kubernetes.io/managed-by=area21 --field-selector metadata.name=zap-secrets --ignore-not-found=true")
	})

	t.Run("part does not start - should remove that part only and blame it", func(t *testing.T) {
		runner := &labRunner{execRunnerStub: execRunnerStub{replies: lightningReplies, failOn: "install strfry"}, deployments: deploymentList(chain)}
		output, err := add(runner, "strfry", false)
		require.ErrorContains(t, err, "add strfry: helm install strfry: refused (strfry was removed again, the other parts of a21-demo were left alone)")
		var deployErr *DeployError
		require.ErrorAs(t, err, &deployErr)
		assert.Equal(t, "strfry", deployErr.Component)
		assert.Equal(t, "29.0", deployErr.Manifest.Components["bitcoind"].Tag)
		assert.Equal(t, Env{}, output)
		assert.Equal(t, []string{"uninstall strfry", "install strfry", "uninstall strfry"}, runner.helm)
		assert.NotContains(t, strings.Join(runner.kubectl, "\n"), "delete namespace")
	})

	t.Run("part does not start and is to be kept - should leave it", func(t *testing.T) {
		runner := &labRunner{execRunnerStub: execRunnerStub{replies: lightningReplies, failOn: "install strfry"}, deployments: deploymentList()}
		_, err := add(runner, "strfry", true)
		require.ErrorContains(t, err, "add strfry: helm install strfry: refused\n")
		assert.Equal(t, []string{"uninstall strfry", "install strfry"}, runner.helm)
	})

	t.Run("release of area21 without a deployment - should clear it", func(t *testing.T) {
		runner := &labRunner{execRunnerStub: execRunnerStub{replies: lightningReplies}, deployments: deploymentList(), releasesLeft: "strfry\n", manifest: "labels:\n  app.kubernetes.io/managed-by: area21\n"}
		_, err := add(runner, "strfry", false)
		require.NoError(t, err)
	})

	for _, tc := range []struct {
		name          string
		runner        *labRunner
		expectedError string
	}{
		{
			name:          "helm release of somebody else - should leave it alone",
			runner:        &labRunner{deployments: deploymentList(), releasesLeft: "strfry\n", manifest: "kind: ConfigMap\n"},
			expectedError: "add strfry: in the way and not made by area21: helm release strfry in a21-demo; remove it or use another lab",
		},
		{
			name:          "deployment of somebody else - should leave it alone",
			runner:        &labRunner{deployments: deploymentList(), foreign: "deployment.apps/strfry\n"},
			expectedError: "add strfry: in the way and not made by area21: deployment.apps/strfry in a21-demo; remove it or use another lab",
		},
		{
			name:          "service of somebody else - should leave it alone",
			runner:        &labRunner{deployments: deploymentList(), foreignService: "service/strfry\n"},
			expectedError: "add strfry: in the way and not made by area21: service/strfry in a21-demo; remove it or use another lab",
		},
		{
			name:          "volume claim of somebody else - should leave it alone",
			runner:        &labRunner{deployments: deploymentList(), foreignClaim: "persistentvolumeclaim/strfry-data\n"},
			expectedError: "add strfry: in the way and not made by area21: persistentvolumeclaim/strfry-data in a21-demo; remove it or use another lab",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := add(tc.runner, "strfry", false)
			require.EqualError(t, err, tc.expectedError)
			assert.NotContains(t, tc.runner.helm, "install strfry")
		})
	}

	for _, tc := range []struct {
		name              string
		replies           map[string]string
		expectedComponent string
		expectedError     string
	}{
		{
			name: "bitcoind lost its chain - should blame bitcoind before installing", replies: map[string]string{blockCountCall: "0"}, expectedComponent: "bitcoind",
			expectedError: "add lnd: the running bitcoind lost its chain (0 blocks, a lab starts with 101); remove it and the parts that use it, then add them again",
		},
		{name: "running cln does not answer - should blame cln", replies: map[string]string{"lightning-cli --network=regtest getinfo": "{}"}, expectedComponent: "cln", expectedError: "add lnd: read the running cln: cln-alice getinfo returned no id"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			runner := &labRunner{execRunnerStub: execRunnerStub{replies: lightningReplies, overrides: tc.replies}, deployments: deploymentList(chain, deploymentJSON("a21-demo", "cln-alice", "", "x:1"))}
			_, err := add(runner, "lnd", false)
			require.EqualError(t, err, tc.expectedError)
			var deployErr *DeployError
			require.ErrorAs(t, err, &deployErr)
			assert.Equal(t, tc.expectedComponent, deployErr.Component)
			assert.Equal(t, "29.0", deployErr.Manifest.Components["bitcoind"].Tag)
			assert.Empty(t, runner.helm)
		})
	}

	t.Run("bitcoind restarted without its wallet - should load it", func(t *testing.T) {
		runner := &labRunner{execRunnerStub: execRunnerStub{replies: lightningReplies, overrides: map[string]string{walletsCall: "[]"}, failOn: createWalletCall}, deployments: deploymentList(chain)}
		_, err := add(runner, "lnd", false)
		require.NoError(t, err)
		assert.True(t, runner.called(cliPrefix+"loadwallet default"))
	})

	t.Run("leftovers cannot be cleared - should install nothing", func(t *testing.T) {
		runner := &labRunner{execRunnerStub: execRunnerStub{replies: lightningReplies, failOn: "uninstall strfry"}, deployments: deploymentList()}
		_, err := add(runner, "strfry", false)
		require.EqualError(t, err, "add strfry: helm uninstall strfry: refused")
		assert.Equal(t, []string{"uninstall strfry"}, runner.helm)
	})
}

func TestManager_Remove(t *testing.T) {
	useTempCache(t)
	bitcoind := deploymentJSON("a21-demo", "bitcoind", "", "x:1")
	lnd := deploymentJSON("a21-demo", "lnd", "", "x:1")
	strfry := deploymentJSON("a21-demo", "strfry", "strfry", "x:1")
	zap := deploymentJSON("a21-demo", "zap", "", "x:1")
	khatru := deploymentJSON("a21-demo", "khatru", "khatru", "x:1")
	hub := walletJSON("ws://strfry.example.com:7777,ws://strfry-2.example.com:7777")
	uninstall := func(name string) string { return strings.Replace(uninstallRelay, "strfry", name, 1) }
	local := deploymentJSON("a21-demo", "local-relay", "local-relay", "area21/bridge:0123")
	foreign := strings.Replace(deploymentJSON("a21-demo", "zap", "", "x:1"), `"app.kubernetes.io/managed-by":"area21"`, `"app.kubernetes.io/managed-by":"someone"`, 1)

	tt := []struct {
		name              string
		running           []string
		part              string
		force             bool
		uninstallErr      error
		expectedOutput    Removal
		expectedUninstall string
		expectedError     string
	}{
		{name: "relay a wallet uses - should name the wallet and that another can follow", running: []string{bitcoind, lnd, strfry, khatru, zap, hub}, part: "strfry", expectedOutput: Removal{Part: "strfry", Role: RoleRelay, UsedBy: []string{"alby-hub"}, Replaceable: true}, expectedUninstall: uninstallRelay},
		{name: "relay beside the one a wallet uses - should name nobody", running: []string{bitcoind, lnd, strfry, khatru, zap, hub}, part: "khatru", expectedOutput: Removal{Part: "khatru", Role: RoleRelay, Replaceable: true}, expectedUninstall: uninstall("khatru")},
		{name: "chain under a node - should name the node", running: []string{bitcoind, lnd}, part: "bitcoind", expectedOutput: Removal{Part: "bitcoind", Role: RoleChain, UsedBy: []string{"lnd"}}, expectedUninstall: uninstall("bitcoind")},
		{name: "part nobody uses - should name nobody", running: []string{strfry}, part: " strfry ", expectedOutput: Removal{Part: "strfry", Role: RoleRelay, Replaceable: true}, expectedUninstall: uninstallRelay},
		{name: "part is not there - should list what is", running: []string{bitcoind, strfry}, part: "khatru", expectedError: `no such part in the lab: "khatru" (a21-demo has: bitcoind, strfry)`},
		{name: "empty lab - should say so", part: "strfry", expectedError: `no such part in the lab: "strfry" (a21-demo has: no parts)`},
		{name: "deployment of somebody else - should not touch it", running: []string{foreign}, part: "zap", expectedError: `no such part in the lab: "zap" (a21-demo has: no parts)`},
		{name: "program on this machine - should leave it to the command that holds it", running: []string{local}, part: "local-relay", expectedError: "part is held by the a21 command that connects it: press Ctrl-C there to remove local-relay, or pass --force when that command is gone"},
		{name: "program on this machine, forced - should remove it", running: []string{local}, part: "local-relay", force: true, expectedOutput: Removal{Part: "local-relay", Role: RoleRelay, Replaceable: true}, expectedUninstall: uninstall("local-relay")},
		{name: "helm refuses - should report no removal", running: []string{strfry}, part: "strfry", uninstallErr: errors.New("refused"), expectedUninstall: uninstallRelay, expectedError: "remove strfry: helm uninstall strfry: refused"},
	}
	for _, tc := range tt {
		t.Run(tc.name, func(t *testing.T) {
			runner := &scriptedRunner{replies: map[string][]scriptedReply{
				namespaceCall:  {{out: demoNamespace}},
				membersCall:    {{out: deploymentList(tc.running...)}},
				uninstallRelay: {{err: tc.uninstallErr}},
			}}
			output, err := NewManager(runner, Options{Kubeconfig: membersKC}).Remove(context.Background(), "a21-demo", tc.part, RemoveOptions{Force: tc.force})
			if tc.expectedError != "" {
				require.EqualError(t, err, tc.expectedError)
			} else {
				require.NoError(t, err)
			}
			assert.Equal(t, tc.expectedOutput, output)
			if tc.expectedUninstall == "" {
				assert.Equal(t, []string{namespaceCall, membersCall}, runner.calls)
			} else {
				assert.Contains(t, runner.calls, tc.expectedUninstall)
			}
		})
	}
}

func TestManager_WalletGetsItsRelays(t *testing.T) {
	useTempCache(t)
	var output []string
	walletDeployers["other"] = walletDeployer{deploy: func(_ context.Context, _ *Manager, t walletTarget) ([]string, error) {
		output = t.relays
		return []string{"payer", "reader", "app"}, nil
	}}
	t.Cleanup(func() { delete(walletDeployers, "other") })
	manifest := versions.Manifest{Components: map[string]versions.Component{"coredns": {Repository: "coredns/coredns", Tag: "1"}}}
	for _, name := range PartNames() {
		manifest.Components[name] = versions.Component{Repository: name, Tag: "1"}
	}
	strfryJSON := deploymentJSON("a21-demo", "strfry", "strfry", "x:1")
	running := func(more ...string) string {
		return deploymentList(append(more, deploymentJSON("a21-demo", "bitcoind", "", "bitcoin/bitcoin:29.0"), deploymentJSON("a21-demo", "lnd", "", "x:1"),
			strfryJSON)...)
	}
	khatru := deploymentJSON("a21-demo", "khatru", "khatru", "x:1")
	add := func(deployments string, relays ...string) error {
		output = nil
		runner := &labRunner{execRunnerStub: execRunnerStub{replies: lightningReplies}, deployments: deployments}
		_, err := NewManager(runner, Options{Kubeconfig: membersKC}).Add(context.Background(), "a21-demo", AddOptions{Part: "other", Relays: relays, Manifest: manifest, ChartsFS: fstest.MapFS{}})
		return err
	}

	t.Run("one relay in the lab - should use it", func(t *testing.T) {
		require.NoError(t, add(running()))
		assert.Equal(t, []string{"ws://strfry.example.com:7777"}, output)
	})
	t.Run("its relay is stopped - should still use it", func(t *testing.T) {
		require.NoError(t, add(strings.Replace(running(), strfryJSON, stoppedJSON(strfryJSON), 1)))
		assert.Equal(t, []string{"ws://strfry.example.com:7777"}, output)
	})
	t.Run("relays named - should use those in that order", func(t *testing.T) {
		require.NoError(t, add(running(khatru), "strfry", " khatru"))
		assert.Equal(t, []string{"ws://strfry.example.com:7777", "ws://khatru.example.com:7777"}, output)
	})
	t.Run("another wallet is there - should join it", func(t *testing.T) {
		require.NoError(t, add(running(deploymentJSON("a21-demo", "alby-hub", "", "x:1"))))
		assert.Equal(t, []string{"ws://strfry.example.com:7777"}, output)
	})
	t.Run("lab made with a relay and a wallet - should use that relay", func(t *testing.T) {
		output = nil
		runner := &labRunner{execRunnerStub: execRunnerStub{replies: lightningReplies}}
		_, err := NewManager(runner, Options{Kubeconfig: membersKC}).Up(context.Background(), UpOptions{RunID: "demo", Parts: mustParts("bitcoind", "cln", "lnd", "khatru", "other"), Manifest: manifest, ChartsFS: fstest.MapFS{}})
		require.NoError(t, err)
		assert.Equal(t, []string{"ws://khatru.example.com:7777"}, output)
	})
	t.Run("alby-hub on two relays - should pass both past helm, which splits at commas", func(t *testing.T) {
		runner := &labRunner{}
		target := walletTarget{kc: membersKC, ns: "a21-demo", charts: labCharts{root: "/charts", dns: "10.43.0.53"}, manifest: manifest, relays: []string{"ws://a.example.com:7777", "ws://b.example.com:7777"}}
		require.NoError(t, NewManager(runner, Options{}).installAlbyHub(context.Background(), target))
		assert.Contains(t, runner.installArgs, `--set-string relay=ws://a.example.com:7777\,ws://b.example.com:7777`)
	})
}

func TestManager_Release(t *testing.T) {
	useTempCache(t)
	mine := strings.Replace(deploymentJSON("a21-demo", "local-relay", "local-relay", "area21/bridge:1"), `"env":[]`, `"env":[{"name":"A21_BRIDGE_OWNER","value":"`+testOwner+`"}]`, 1)
	theirs := strings.Replace(mine, testOwner, "another-a21-cmd1", 1)
	removeRelay := strings.Replace(uninstallRelay, "strfry", "local-relay", 1)
	deleteLab := "kubectl --kubeconfig " + membersKC + " delete namespace a21-demo --ignore-not-found=true --wait=true"

	tt := []struct {
		name            string
		running         string
		wholeLab        bool
		expectedOutput  bool
		expectedCall    string
		notExpectedCall string
	}{
		{name: "relay added by this command - should remove the relay only", running: deploymentJSON("a21-demo", "khatru", "khatru", "x:1") + "," + mine, expectedOutput: true, expectedCall: removeRelay, notExpectedCall: deleteLab},
		{name: "lab made by this command - should delete the lab", running: mine, wholeLab: true, expectedOutput: true, expectedCall: deleteLab},
		{name: "relay of another command - should change nothing", running: theirs, notExpectedCall: removeRelay},
		{name: "same lab name made again by another command - should change nothing", running: theirs, wholeLab: true, notExpectedCall: deleteLab},
		{name: "relay is gone - should change nothing", wholeLab: true, notExpectedCall: deleteLab},
	}
	for _, tc := range tt {
		t.Run(tc.name, func(t *testing.T) {
			var running []string
			if tc.running != "" {
				running = []string{tc.running}
			}
			runner := &scriptedRunner{replies: map[string][]scriptedReply{namespaceCall: {{out: demoNamespace}}, membersCall: {{out: deploymentList(running...)}}}}
			env := &Env{Namespace: "a21-demo", Kubeconfig: membersKC, link: &localLink{relay: "local-relay", owner: testOwner, wholeLab: tc.wholeLab}}
			output, err := NewManager(runner, Options{Kubeconfig: membersKC}).Release(context.Background(), env)
			require.NoError(t, err)
			assert.Equal(t, tc.expectedOutput, output)
			if tc.expectedCall != "" {
				assert.Contains(t, runner.calls, tc.expectedCall)
			}
			assert.NotContains(t, runner.calls, tc.notExpectedCall)
		})
	}
}

func TestManager_AwaitLoss(t *testing.T) {
	theirs := strings.Replace(deploymentJSON("a21-demo", "local-relay", "local-relay", "area21/bridge:1"), `"env":[]`, `"env":[{"name":"A21_BRIDGE_OWNER","value":"another-a21-cmd1"}]`, 1)
	mine := strings.Replace(theirs, "another-a21-cmd1", testOwner, 1)
	tt := []struct {
		name           string
		replies        []scriptedReply
		expectedOutput bool
	}{
		{name: "relay is there - should wait for Ctrl-C", replies: []scriptedReply{{out: deploymentList(mine)}}},
		{name: "cluster does not answer - should not call it lost", replies: []scriptedReply{{err: errors.New("refused")}}},
		{name: "relay is gone - should report it", replies: []scriptedReply{{out: deploymentList(mine)}, {out: deploymentList()}}, expectedOutput: true},
		{name: "another command took its place - should report it", replies: []scriptedReply{{out: deploymentList(theirs)}}, expectedOutput: true},
	}
	for _, tc := range tt {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
			defer cancel()
			env := &Env{Namespace: "a21-demo", Kubeconfig: membersKC, link: &localLink{relay: "local-relay", owner: testOwner, tunnel: &tunnel{gone: make(chan struct{})}}}
			m := NewManager(&scriptedRunner{replies: map[string][]scriptedReply{membersCall: tc.replies}}, Options{Kubeconfig: membersKC})
			m.ownerPoll = 10 * time.Millisecond
			assert.Equal(t, tc.expectedOutput, m.AwaitLoss(ctx, env))
		})
	}
}

func TestManager_TakesTurns(t *testing.T) {
	useTempCache(t)
	unlock, err := NewManager(nil, Options{}).lockLab(context.Background(), "a21-demo")
	require.NoError(t, err)
	defer unlock()

	for name, change := range map[string]func(context.Context, *Manager) error{
		"up":   func(ctx context.Context, m *Manager) error { _, err := m.Up(ctx, UpOptions{RunID: "demo"}); return err },
		"down": func(ctx context.Context, m *Manager) error { return m.Down(ctx, "a21-demo", DownOptions{}) },
		"add": func(ctx context.Context, m *Manager) error {
			_, err := m.Add(ctx, "a21-demo", AddOptions{Part: "strfry"})
			return err
		},
		"remove": func(ctx context.Context, m *Manager) error {
			_, err := m.Remove(ctx, "a21-demo", "strfry", RemoveOptions{})
			return err
		},
	} {
		t.Run(name+" while another command changes the lab - should say so and wait", func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			runner := &scriptedRunner{}
			m := NewManager(runner, Options{Kubeconfig: membersKC, Notice: func(message string) {
				assert.Equal(t, "waiting for another a21 command that is changing a21-demo", message)
				cancel()
			}})
			require.ErrorIs(t, change(ctx, m), context.Canceled)
			assert.Empty(t, runner.calls)
		})
	}
}

func TestTakeLock(t *testing.T) {
	useTempCache(t)
	unlock, err := takeLock(context.Background(), "demo", func() { t.Error("a free lock must not wait") })
	require.NoError(t, err)

	waiting, taken := make(chan struct{}), make(chan error, 1)
	go func() {
		second, err := takeLock(context.Background(), "demo", func() { close(waiting) })
		if err == nil {
			second()
		}
		taken <- err
	}()
	<-waiting
	select {
	case <-taken:
		t.Fatal("two holders at once")
	case <-time.After(2 * lockPollInterval):
	}
	other, err := takeLock(context.Background(), "other", func() { t.Error("another lab must not wait") })
	require.NoError(t, err)
	other()
	unlock()
	require.NoError(t, <-taken)

	cache, err := os.UserCacheDir()
	require.NoError(t, err)
	left, err := filepath.Glob(filepath.Join(cache, "area21", "*"))
	require.NoError(t, err)
	assert.Empty(t, left)
}

type labRunner struct {
	execRunnerStub
	deployments    string
	foreign        string
	foreignService string
	foreignClaim   string
	installArgs    string
	networkStarted bool
	releasesLeft   string
	manifest       string
	helm           []string
	kubectl        []string
}

func (r *labRunner) Run(ctx context.Context, name string, args ...string) ([]byte, error) {
	r.mu.Lock()
	r.networkStarted = r.networkStarted || name == "helm" && slices.Contains(args, labDNS)
	r.mu.Unlock()
	if out, ok := networkReply(name, args); ok {
		return out, nil
	}
	call := strings.Join(args, " ")
	r.mu.Lock()
	switch {
	case name == "helm" && args[0] == "uninstall":
		action := "uninstall " + args[1]
		r.helm = append(r.helm, action)
		r.mu.Unlock()
		if r.failOn == action {
			return nil, errors.New("refused")
		}
		return nil, nil
	case name == "helm" && args[0] == "list":
		r.mu.Unlock()
		return []byte(r.releasesLeft), nil
	case name == "helm" && args[0] == "get":
		r.mu.Unlock()
		return []byte(r.manifest), nil
	case name == "helm":
		action := "install " + args[2]
		r.helm, r.installArgs = append(r.helm, action), call
		r.mu.Unlock()
		if r.failOn == action {
			return nil, errors.New("refused")
		}
		return nil, nil
	}
	r.kubectl = append(r.kubectl, call)
	r.mu.Unlock()
	switch {
	case strings.Contains(call, "get deployments --ignore-not-found=true"):
		return []byte(r.foreign), nil
	case strings.Contains(call, "get services --ignore-not-found=true"):
		return []byte(r.foreignService), nil
	case strings.HasSuffix(call, "get persistentvolumeclaims --ignore-not-found=true -o name strfry-data"):
		return []byte(r.foreignClaim), nil
	case strings.Contains(call, "get deployments"):
		return []byte(r.deployments), nil
	case strings.Contains(call, "get namespace a21-demo -o json"):
		return []byte(demoNamespace), nil
	}
	return r.execRunnerStub.Run(ctx, name, args...)
}

func deploymentJSON(ns, name, variant, image string) string {
	return fmt.Sprintf(`{"metadata":{"name":%q,"namespace":%q,"labels":{"app.kubernetes.io/managed-by":"Helm"}},"spec":{"template":{"metadata":{"labels":{"app.kubernetes.io/managed-by":"area21","area21.dev/relay-variant":%q}},"spec":{"containers":[{"image":%q,"env":[]}]}}}}`, name, ns, variant, image)
}

func walletJSON(relays string) string {
	return strings.Replace(deploymentJSON("a21-demo", "alby-hub", "", "x:1"), `"env":[]`, `"env":[{"name":"RELAY","value":"`+relays+`"}]`, 1)
}

func deploymentList(items ...string) string {
	return `{"items":[` + strings.Join(items, ",") + `]}`
}

func orDefault(value, fallback string) string {
	if value == "" {
		return fallback
	}
	return value
}

func networkReply(name string, args []string) ([]byte, bool) {
	call := strings.Join(args, " ")
	switch {
	case name == "helm" && strings.HasPrefix(call, "upgrade --install lab-dns "):
		return nil, true
	case name == "kubectl" && strings.Contains(call, "get deployments,services -l app.kubernetes.io/name=lab-dns "):
		return []byte(`{"items":[{"kind":"Deployment","status":{"readyReplicas":1}},{"kind":"Service","spec":{"clusterIP":"10.43.0.53"}}]}`), true
	case name == "kubectl" && strings.Contains(call, "get pods ") && strings.Contains(call, "name=lab-dns "):
		return []byte(`{"items":[{"metadata":{"name":"lab-dns-1"}}]}`), true
	}
	return nil, false
}
