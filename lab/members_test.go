package lab

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/gugabfigueiredo/area21/versions"
)

const (
	cliPrefix        = "bitcoin-cli -regtest -rpcuser=area21 -rpcpassword=area21pass "
	blockCountCall   = cliPrefix + "getblockcount"
	walletsCall      = cliPrefix + "listwallets"
	createWalletCall = cliPrefix + "createwallet default false false  false true"

	membersKC      = "/tmp/area21-kc.yaml"
	membersCall    = "kubectl --kubeconfig " + membersKC + " -n a21-demo get deployments -o json"
	namespaceCall  = "kubectl --kubeconfig " + membersKC + " get namespace a21-demo -o json --ignore-not-found=true"
	demoNamespace  = `{"metadata":{"name":"a21-demo","labels":{"app.kubernetes.io/managed-by":"area21","area21.dev/ephemeral":"true"}}}`
	stagingLab     = `{"metadata":{"name":"a21-demo","labels":{"app.kubernetes.io/managed-by":"area21","area21.dev/ephemeral":"false"}}}`
	uninstallRelay = "helm uninstall nostr-relay --ignore-not-found --wait --timeout 2m0s --kubeconfig " + membersKC + " --namespace a21-demo"
)

func TestManager_Add_Refusals(t *testing.T) {
	useTempCache(t)
	bitcoind := deploymentJSON("a21-demo", "bitcoind", "", "bitcoin/bitcoin:28.1")
	alice := deploymentJSON("a21-demo", "cln-alice", "", "x:1")
	bob := deploymentJSON("a21-demo", "cln-bob", "", "x:1")
	lnd := deploymentJSON("a21-demo", "lnd", "", "x:1")
	strfry := deploymentJSON("a21-demo", "nostr-relay", "strfry", "x:1")
	login := strings.Replace(deploymentJSON("a21-demo", "nostr-relay", "khatru", "x:1"), `"env":[]`, `"env":[{"name":"A21_RELAY_REQUIRE_AUTH","value":"true"}]`, 1)
	zap := deploymentJSON("a21-demo", "zap", "", "x:1")
	hub := deploymentJSON("a21-demo", "alby-hub", "", "x:1")

	tt := []struct {
		name          string
		lab           string
		namespace     string
		running       []string
		part          string
		requireAuth   bool
		expectedError string
	}{
		{name: "unknown part - should list the valid ones", part: "electrs", expectedError: `invalid parts: unknown part "electrs" (valid: ` + strings.Join(PartNames(), ", ") + ", " + referenceForms + ")"},
		{name: "not a lab name - should refuse", lab: "kube-system", part: "strfry", expectedError: `namespace is not managed by area21: "kube-system" must match a21-<run-id>`},
		{name: "monitoring namespace - should refuse", lab: ObservabilityNamespace, part: "strfry", expectedError: "namespace is not managed by area21: a21-observability is the observability stack, not a lab"},
		{name: "no such lab - should say so", namespace: " ", part: "strfry", expectedError: "namespace not found: a21-demo"},
		{name: "same part already there - should say so", running: []string{strfry}, part: "strfry", expectedError: "invalid parts: strfry is already in a21-demo; if an interrupted command left it half set up, remove it first"},
		{name: "role taken by another part - should name it", running: []string{strfry}, part: "khatru", expectedError: "invalid parts: strfry already fills the relay role in a21-demo; remove it first"},
		{name: "half of the cln pair left - should count as cln", running: []string{bitcoind, bob}, part: "cln", expectedError: "invalid parts: cln is already in a21-demo; if an interrupted command left it half set up, remove it first"},
		{name: "needs are missing - should name them all", running: []string{bitcoind}, part: "zap", expectedError: "invalid parts: zap needs lnd and a relay (strfry, nostr-rs-relay, khatru), which a21-demo does not have; add it first"},
		{name: "new chain under old nodes - should refuse", running: []string{alice, bob, lnd}, part: "bitcoind", expectedError: "invalid parts: cln and lnd in a21-demo still depend on the bitcoind that was removed and cannot use a new one; remove them first"},
		{name: "new lnd under an old wallet - should refuse", running: []string{bitcoind, strfry, hub}, part: "lnd", expectedError: "invalid parts: alby-hub in a21-demo still depend on the lnd that was removed and cannot use a new one; remove them first"},
		{name: "program on this machine in a persistent lab - should refuse", namespace: stagingLab, part: "local:7777", expectedError: "invalid part: local-relay runs on this machine, so it cannot join a persistent lab"},
		{name: "login on another relay - should refuse", part: "strfry", requireAuth: true, expectedError: "invalid relay option: --require-auth is only supported with khatru, got strfry"},
		{name: "login while a service uses the relay - should refuse", running: []string{bitcoind, lnd, zap}, part: "khatru", requireAuth: true, expectedError: "invalid relay option: --require-auth does not work with zap: they cannot log in to a relay"},
		{name: "service on a relay that demands login - should refuse", running: []string{bitcoind, lnd, login}, part: "zap", expectedError: "invalid relay option: zap cannot log in to khatru, which was added with --require-auth"},
	}
	for _, tc := range tt {
		t.Run(tc.name, func(t *testing.T) {
			runner := &scriptedRunner{replies: map[string][]scriptedReply{
				namespaceCall: {{out: orDefault(tc.namespace, demoNamespace)}},
				membersCall:   {{out: deploymentList(tc.running...)}},
			}}
			output, err := NewManager(runner, Options{Kubeconfig: membersKC}).Add(context.Background(), orDefault(tc.lab, "a21-demo"), AddOptions{Part: tc.part, RequireAuth: tc.requireAuth})
			require.EqualError(t, err, tc.expectedError)
			assert.Equal(t, Env{}, output)
			assert.Subset(t, []string{namespaceCall, membersCall}, runner.calls, "a refusal must change nothing")
		})
	}
}

func TestManager_Add(t *testing.T) {
	useTempCache(t)
	manifest := versions.Manifest{Components: map[string]versions.Component{
		"strfry": {Repository: "strfry", Tag: "1"}, "cln": {Repository: "cln", Tag: "1"}, "bitcoind": {Repository: "bitcoin/bitcoin", Tag: "default"},
		"lnd": {Repository: "lnd", Tag: "1"}, "zap": {Repository: "zap", Tag: "1"},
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
			Endpoints:   Endpoints{NostrRelayIngress: "ws://relay-demo.localhost:21080"},
			Credentials: Credentials{BitcoindRPCUser: DefaultBitcoindUser, BitcoindRPCPass: DefaultBitcoindPass},
		}, output)
		assert.Equal(t, []string{"uninstall nostr-relay", "install nostr-relay"}, runner.helm)
	})

	t.Run("cln next to a running lnd - should use the chain that runs and open the channel", func(t *testing.T) {
		runner := &labRunner{execRunnerStub: execRunnerStub{replies: lightningReplies}, deployments: deploymentList(chain, deploymentJSON("a21-demo", "lnd", "", "x:1"))}
		output, err := add(runner, "cln", false)
		require.NoError(t, err)
		assert.Equal(t, versions.Component{Repository: "bitcoin/bitcoin", Tag: "29.0"}, output.Manifest.Components["bitcoind"])
		assert.Equal(t, "default", manifest.Components["bitcoind"].Tag)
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
	})

	t.Run("zap next to a running lnd - should hand it the certificate of that lnd", func(t *testing.T) {
		runner := &labRunner{execRunnerStub: execRunnerStub{replies: lightningReplies, overrides: map[string]string{"cat " + lndInvoiceMacaroonPath: "m"}}, deployments: deploymentList(chain, deploymentJSON("a21-demo", "lnd", "", "x:1"), deploymentJSON("a21-demo", "nostr-relay", "strfry", "x:1"))}
		_, err := add(runner, "zap", false)
		require.NoError(t, err)
		assert.Contains(t, string(runner.stdin), `"lnd.cert":"`+base64.StdEncoding.EncodeToString([]byte(lightningReplies["cat /root/.lnd/tls.cert"]))+`"`)
		assert.Contains(t, strings.Join(runner.kubectl, "\n"), "delete secret -l app.kubernetes.io/managed-by=area21 --field-selector metadata.name=zap-secrets --ignore-not-found=true")
	})

	t.Run("part does not start - should remove that part only and blame it", func(t *testing.T) {
		runner := &labRunner{execRunnerStub: execRunnerStub{replies: lightningReplies, failOn: "install nostr-relay"}, deployments: deploymentList(chain)}
		output, err := add(runner, "strfry", false)
		require.ErrorContains(t, err, "add strfry: helm install nostr-relay: refused (strfry was removed again, the other parts of a21-demo were left alone)")
		var deployErr *DeployError
		require.ErrorAs(t, err, &deployErr)
		assert.Equal(t, "strfry", deployErr.Component)
		assert.Equal(t, "29.0", deployErr.Manifest.Components["bitcoind"].Tag)
		assert.Equal(t, Env{}, output)
		assert.Equal(t, []string{"uninstall nostr-relay", "install nostr-relay", "uninstall nostr-relay"}, runner.helm)
		assert.NotContains(t, strings.Join(runner.kubectl, "\n"), "delete namespace")
	})

	t.Run("part does not start and is to be kept - should leave it", func(t *testing.T) {
		runner := &labRunner{execRunnerStub: execRunnerStub{replies: lightningReplies, failOn: "install nostr-relay"}, deployments: deploymentList()}
		_, err := add(runner, "strfry", true)
		require.ErrorContains(t, err, "add strfry: helm install nostr-relay: refused\n")
		assert.Equal(t, []string{"uninstall nostr-relay", "install nostr-relay"}, runner.helm)
	})

	t.Run("release of area21 without a deployment - should clear it", func(t *testing.T) {
		runner := &labRunner{execRunnerStub: execRunnerStub{replies: lightningReplies}, deployments: deploymentList(), releasesLeft: "nostr-relay\n", manifest: "labels:\n  app.kubernetes.io/managed-by: area21\n"}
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
			runner:        &labRunner{deployments: deploymentList(), releasesLeft: "nostr-relay\n", manifest: "kind: ConfigMap\n"},
			expectedError: "add strfry: in the way and not made by area21: helm release nostr-relay in a21-demo; remove it or use another lab",
		},
		{
			name:          "deployment of somebody else - should leave it alone",
			runner:        &labRunner{deployments: deploymentList(), foreign: "deployment.apps/nostr-relay\n"},
			expectedError: "add strfry: in the way and not made by area21: deployment.apps/nostr-relay in a21-demo; remove it or use another lab",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := add(tc.runner, "strfry", false)
			require.EqualError(t, err, tc.expectedError)
			assert.Empty(t, tc.runner.helm)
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
			expectedError: "add lnd: the running bitcoind lost its chain (0 blocks, a lab starts with 101), as when its pod is replaced; remove it and the parts that use it, then add them again",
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
		runner := &labRunner{execRunnerStub: execRunnerStub{replies: lightningReplies, failOn: "uninstall nostr-relay"}, deployments: deploymentList()}
		_, err := add(runner, "strfry", false)
		require.EqualError(t, err, "add strfry: helm uninstall nostr-relay: refused")
		assert.Equal(t, []string{"uninstall nostr-relay"}, runner.helm)
	})
}

func TestManager_Remove(t *testing.T) {
	useTempCache(t)
	bitcoind := deploymentJSON("a21-demo", "bitcoind", "", "x:1")
	lnd := deploymentJSON("a21-demo", "lnd", "", "x:1")
	strfry := deploymentJSON("a21-demo", "nostr-relay", "strfry", "x:1")
	zap := deploymentJSON("a21-demo", "zap", "", "x:1")
	local := deploymentJSON("a21-demo", "nostr-relay", "local-relay", "area21/bridge:0123")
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
		{name: "relay under a service - should name who used it and that another can follow", running: []string{bitcoind, lnd, strfry, zap}, part: "strfry", expectedOutput: Removal{Part: "strfry", Role: RoleRelay, UsedBy: []string{"zap"}, Replaceable: true}, expectedUninstall: uninstallRelay},
		{name: "chain under a node - should name the node", running: []string{bitcoind, lnd}, part: "bitcoind", expectedOutput: Removal{Part: "bitcoind", Role: RoleChain, UsedBy: []string{"lnd"}}, expectedUninstall: strings.Replace(uninstallRelay, "nostr-relay", "bitcoind", 1)},
		{name: "part nobody uses - should name nobody", running: []string{strfry}, part: " strfry ", expectedOutput: Removal{Part: "strfry", Role: RoleRelay, Replaceable: true}, expectedUninstall: uninstallRelay},
		{name: "part is not there - should list what is", running: []string{bitcoind, strfry}, part: "khatru", expectedError: `no such part in the lab: "khatru" (a21-demo has: bitcoind, strfry)`},
		{name: "empty lab - should say so", part: "strfry", expectedError: `no such part in the lab: "strfry" (a21-demo has: no parts)`},
		{name: "deployment of somebody else - should not touch it", running: []string{foreign}, part: "zap", expectedError: `no such part in the lab: "zap" (a21-demo has: no parts)`},
		{name: "program on this machine - should leave it to the command that holds it", running: []string{local}, part: "local-relay", expectedError: "part is held by the a21 command that connects it: press Ctrl-C there to remove local-relay, or pass --force when that command is gone"},
		{name: "program on this machine, forced - should remove it", running: []string{local}, part: "local-relay", force: true, expectedOutput: Removal{Part: "local-relay", Role: RoleRelay, Replaceable: true}, expectedUninstall: uninstallRelay},
		{name: "helm refuses - should report no removal", running: []string{strfry}, part: "strfry", uninstallErr: errors.New("refused"), expectedUninstall: uninstallRelay, expectedError: "remove strfry: helm uninstall nostr-relay: refused"},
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

func TestManager_Release(t *testing.T) {
	useTempCache(t)
	mine := strings.Replace(deploymentJSON("a21-demo", "nostr-relay", "local-relay", "area21/bridge:1"), `"env":[]`, `"env":[{"name":"A21_BRIDGE_OWNER","value":"`+testOwner+`"}]`, 1)
	theirs := strings.Replace(mine, testOwner, "another-a21-cmd1", 1)
	deleteLab := "kubectl --kubeconfig " + membersKC + " delete namespace a21-demo --ignore-not-found=true --wait=true"

	tt := []struct {
		name            string
		running         string
		wholeLab        bool
		expectedOutput  bool
		expectedCall    string
		notExpectedCall string
	}{
		{name: "relay added by this command - should remove the relay only", running: mine, expectedOutput: true, expectedCall: uninstallRelay, notExpectedCall: deleteLab},
		{name: "lab made by this command - should delete the lab", running: mine, wholeLab: true, expectedOutput: true, expectedCall: deleteLab},
		{name: "relay of another command - should change nothing", running: theirs, notExpectedCall: uninstallRelay},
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
			env := &Env{Namespace: "a21-demo", Kubeconfig: membersKC, link: &localLink{owner: testOwner, wholeLab: tc.wholeLab}}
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
	theirs := strings.Replace(deploymentJSON("a21-demo", "nostr-relay", "local-relay", "area21/bridge:1"), `"env":[]`, `"env":[{"name":"A21_BRIDGE_OWNER","value":"another-a21-cmd1"}]`, 1)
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
			env := &Env{Namespace: "a21-demo", Kubeconfig: membersKC, link: &localLink{owner: testOwner, tunnel: &tunnel{gone: make(chan struct{})}}}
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
	deployments  string
	foreign      string
	releasesLeft string
	manifest     string
	helm         []string
	kubectl      []string
}

func (r *labRunner) Run(ctx context.Context, name string, args ...string) ([]byte, error) {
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
		r.helm = append(r.helm, action)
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

func deploymentList(items ...string) string {
	return `{"items":[` + strings.Join(items, ",") + `]}`
}

func orDefault(value, fallback string) string {
	if value == "" {
		return fallback
	}
	return value
}
