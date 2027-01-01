package lab

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const demoKubectl = "kubectl --kubeconfig " + membersKC + " -n a21-demo "

func scaleCall(replicas string, releases ...string) string {
	return demoKubectl + "scale deployment " + strings.Join(releases, " ") + " --replicas=" + replicas
}

func podsGoneCall(releases string) string {
	return demoKubectl + "wait --for=delete pod -l app.kubernetes.io/name in (" + releases + ") --timeout=2m0s"
}

func readyCall(release string) string {
	return demoKubectl + "wait --for=jsonpath={.status.readyReplicas}=1 deployment/" + release + " --timeout=3m"
}

func TestManager_Stop(t *testing.T) {
	useTempCache(t)
	bitcoind := keptJSON(deploymentJSON("a21-demo", "bitcoind", "", "x:1"))
	alice := keptJSON(deploymentJSON("a21-demo", "cln-alice", "", "x:1"))
	bob := keptJSON(deploymentJSON("a21-demo", "cln-bob", "", "x:1"))
	lnd := keptJSON(deploymentJSON("a21-demo", "lnd", "", "x:1"))
	strfry := keptJSON(deploymentJSON("a21-demo", "strfry", "strfry", "x:1"))
	khatru := deploymentJSON("a21-demo", "khatru", "khatru", "x:1")
	local := deploymentJSON("a21-demo", "local-relay", "local-relay", "area21/bridge:0123")
	old := strings.Replace(strfry, `"persistentVolumeClaim":{"claimName":"d"}`, `"emptyDir":{}`, 1)
	refused := errors.New("refused")

	tt := []struct {
		name           string
		running        []string
		part           string
		replies        map[string][]scriptedReply
		expectedOutput Stopped
		expectedCalls  []string
		expectedError  string
	}{
		{name: "relay a wallet uses - should name the wallet", running: []string{strfry, walletJSON("ws://strfry.example.com:7777")}, part: " strfry ", expectedOutput: Stopped{Part: "strfry", UsedBy: []string{"alby-hub"}}, expectedCalls: []string{scaleCall("0", "strfry"), podsGoneCall("strfry")}},
		{name: "part of two nodes - should stop both", running: []string{bitcoind, alice, bob}, part: "cln", expectedOutput: Stopped{Part: "cln"}, expectedCalls: []string{scaleCall("0", "cln-alice", "cln-bob"), podsGoneCall("cln-alice,cln-bob")}},
		{name: "relay a wallet of an older lab uses - should name the wallet", running: []string{strfry, walletJSON("ws://strfry:7777")}, part: "strfry", expectedOutput: Stopped{Part: "strfry", UsedBy: []string{"alby-hub"}}, expectedCalls: []string{scaleCall("0", "strfry"), podsGoneCall("strfry")}},
		{name: "one user already stopped - should name the other alone", running: []string{bitcoind, stoppedJSON(alice), bob, lnd}, part: "bitcoind", expectedOutput: Stopped{Part: "bitcoind", UsedBy: []string{"lnd"}}, expectedCalls: []string{scaleCall("0", "bitcoind"), podsGoneCall("bitcoind")}},
		{name: "already stopped - should finish what is left", running: []string{stoppedJSON(strfry)}, part: "strfry", expectedOutput: Stopped{Part: "strfry"}, expectedCalls: []string{scaleCall("0", "strfry"), podsGoneCall("strfry")}},
		{name: "waiting shop - should not speak of data", running: []string{deploymentJSON("a21-demo", "waiting-shop", "", "x:1")}, part: "waiting-shop", expectedOutput: Stopped{Part: "waiting-shop"}, expectedCalls: []string{scaleCall("0", "waiting-shop"), podsGoneCall("waiting-shop")}},
		{name: "part without a volume - should say it forgets", running: []string{khatru}, part: "khatru", expectedOutput: Stopped{Part: "khatru", Forgets: true}, expectedCalls: []string{scaleCall("0", "khatru"), podsGoneCall("khatru")}},
		{name: "part of an older a21 - should refuse instead of losing its data", running: []string{old}, part: "strfry", expectedError: "invalid parts: strfry was added by an older a21 without a volume, so stopping it would lose its data; remove it and add it again"},
		{name: "program on this machine - should leave it to its owner", running: []string{local}, part: "local-relay", expectedError: "part is held by the a21 command that connects it: local-relay runs on this machine, so stop and start your own program; the lab keeps its address"},
		{name: "part is not there - should list what is", running: []string{strfry}, part: "khatru", expectedError: `no such part in the lab: "khatru" (a21-demo has: strfry)`},
		{name: "cluster refuses to scale - should not wait", running: []string{strfry}, part: "strfry", replies: map[string][]scriptedReply{scaleCall("0", "strfry"): {{err: refused}}}, expectedCalls: []string{scaleCall("0", "strfry")}, expectedError: "stop strfry: refused"},
		{name: "pod does not end - should report no stop", running: []string{strfry}, part: "strfry", replies: map[string][]scriptedReply{podsGoneCall("strfry"): {{err: refused}}}, expectedCalls: []string{scaleCall("0", "strfry"), podsGoneCall("strfry")}, expectedError: "stop strfry: wait for the pods of strfry to end: refused"},
	}
	for _, tc := range tt {
		t.Run(tc.name, func(t *testing.T) {
			runner := labScript(tc.running, tc.replies)
			output, err := NewManager(runner, Options{Kubeconfig: membersKC}).Stop(context.Background(), "a21-demo", tc.part)
			if tc.expectedError != "" {
				require.EqualError(t, err, tc.expectedError)
			} else {
				require.NoError(t, err)
			}
			assert.Equal(t, tc.expectedOutput, output)
			assert.Equal(t, append([]string{namespaceCall, membersCall}, tc.expectedCalls...), runner.calls)
		})
	}
}

func TestManager_Start(t *testing.T) {
	useTempCache(t)
	bitcoind := deploymentJSON("a21-demo", "bitcoind", "", "x:1")
	alice := stoppedJSON(deploymentJSON("a21-demo", "cln-alice", "", "x:1"))
	bob := stoppedJSON(deploymentJSON("a21-demo", "cln-bob", "", "x:1"))
	lnd := deploymentJSON("a21-demo", "lnd", "", "x:1")
	hub := stoppedJSON(walletJSON("ws://strfry.example.com:7777"))
	strfry := stoppedJSON(deploymentJSON("a21-demo", "strfry", "strfry", "x:1"))
	refused := errors.New("refused")

	tt := []struct {
		name          string
		running       []string
		part          string
		replies       map[string][]scriptedReply
		expectedCalls []string
		expectedError string
	}{
		{name: "part of two nodes - should start both and wait for each", running: []string{bitcoind, alice, bob}, part: "cln", expectedCalls: []string{scaleCall("1", "cln-alice", "cln-bob"), readyCall("cln-alice"), readyCall("cln-bob")}},
		{name: "wallet while its relay is stopped - should start it", running: []string{bitcoind, lnd, strfry, hub}, part: " alby-hub ", expectedCalls: []string{scaleCall("1", "alby-hub"), readyCall("alby-hub")}},
		{name: "wallet whose relay was removed - should start it", running: []string{bitcoind, lnd, hub}, part: "alby-hub", expectedCalls: []string{scaleCall("1", "alby-hub"), readyCall("alby-hub")}},
		{name: "chain is stopped - should start it on its own copy", running: []string{stoppedJSON(bitcoind), alice, bob}, part: "cln", expectedCalls: []string{scaleCall("1", "cln-alice", "cln-bob"), readyCall("cln-alice"), readyCall("cln-bob")}},
		{name: "lnd is stopped - should ask to start it first", running: []string{bitcoind, stoppedJSON(lnd), hub}, part: "alby-hub", expectedError: "part is stopped: cannot start alby-hub while lnd in a21-demo is stopped; start it first"},
		{name: "lnd was removed - should say it is missing", running: []string{bitcoind, hub}, part: "alby-hub", expectedError: "invalid parts: alby-hub needs lnd or wallet-node=cln, which a21-demo does not have"},
		{name: "part is not there - should list what is", running: []string{bitcoind}, part: "lnd", expectedError: `no such part in the lab: "lnd" (a21-demo has: bitcoind)`},
		{name: "cluster refuses to scale - should not wait", running: []string{strfry}, part: "strfry", replies: map[string][]scriptedReply{scaleCall("1", "strfry"): {{err: refused}}}, expectedCalls: []string{scaleCall("1", "strfry")}, expectedError: "start strfry: refused"},
	}
	for _, tc := range tt {
		t.Run(tc.name, func(t *testing.T) {
			runner := labScript(tc.running, tc.replies)
			err := NewManager(runner, Options{Kubeconfig: membersKC}).Start(context.Background(), "a21-demo", tc.part)
			if tc.expectedError != "" {
				require.EqualError(t, err, tc.expectedError)
			} else {
				require.NoError(t, err)
			}
			assert.Equal(t, append([]string{namespaceCall, membersCall}, tc.expectedCalls...), runner.calls)
		})
	}

	for _, tc := range []struct {
		name          string
		replies       map[string][]scriptedReply
		expectedError string
		expectedBlame bool
	}{
		{name: "never gets ready - should be the trouble of the part", replies: map[string][]scriptedReply{readyCall("strfry"): {{err: errors.New("error: timed out waiting for the condition on deployments/strfry")}}}, expectedError: "start strfry: error: timed out waiting for the condition on deployments/strfry", expectedBlame: true},
		{name: "cluster does not answer while it waits - should not blame the part", replies: map[string][]scriptedReply{readyCall("strfry"): {{err: refused}}}, expectedError: "start strfry: refused"},
		{name: "cluster refuses to scale - should not blame the part", replies: map[string][]scriptedReply{scaleCall("1", "strfry"): {{err: refused}}}, expectedError: "start strfry: refused"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := NewManager(labScript([]string{strfry}, tc.replies), Options{Kubeconfig: membersKC}).Start(context.Background(), "a21-demo", "strfry")
			require.EqualError(t, err, tc.expectedError)
			assert.Equal(t, tc.expectedBlame, errors.As(err, new(partFailure)))
		})
	}
}

func TestManager_StopStart_Interrupted(t *testing.T) {
	useTempCache(t)
	const hint = " khatru: interrupted, so it may be half done; `a21 status` shows the state, and running it again finishes it: context canceled"
	manager := func(t *testing.T) (context.Context, *Manager) {
		ctx, cancel := context.WithCancel(context.Background())
		t.Cleanup(cancel)
		runner := &interruptedRunner{scriptedRunner: labScript([]string{deploymentJSON("a21-demo", "khatru", "khatru", "x:1")}, nil), cancel: cancel}
		return ctx, NewManager(runner, Options{Kubeconfig: membersKC})
	}
	t.Run("stop - should say how to finish it", func(t *testing.T) {
		ctx, m := manager(t)
		output, err := m.Stop(ctx, "a21-demo", "khatru")
		require.EqualError(t, err, "stop"+hint)
		assert.Equal(t, Stopped{}, output)
	})
	t.Run("start - should say how to finish it", func(t *testing.T) {
		ctx, m := manager(t)
		require.EqualError(t, m.Start(ctx, "a21-demo", "khatru"), "start"+hint)
	})
}

type interruptedRunner struct {
	*scriptedRunner
	cancel func()
}

func (r *interruptedRunner) Run(ctx context.Context, name string, args ...string) ([]byte, error) {
	if strings.Contains(strings.Join(args, " "), " scale ") {
		r.cancel()
		return nil, errors.New("signal: interrupt")
	}
	return r.scriptedRunner.Run(ctx, name, args...)
}

func TestManager_MineAndFund_WhileBitcoindIsStopped(t *testing.T) {
	stopped := []string{stoppedJSON(deploymentJSON("a21-demo", "bitcoind", "", "x:1"))}
	t.Run("mine - should ask to start it first", func(t *testing.T) {
		runner := labScript(stopped, nil)
		height, err := NewManager(runner, Options{Kubeconfig: membersKC}).Mine(context.Background(), "a21-demo", 1)
		require.EqualError(t, err, "part is stopped: cannot mine while bitcoind in a21-demo is stopped; start it first")
		assert.Zero(t, height)
		assert.Equal(t, []string{namespaceCall, membersCall}, runner.calls)
	})
	t.Run("fund - should ask to start it first", func(t *testing.T) {
		runner := labScript(stopped, nil)
		txid, err := NewManager(runner, Options{Kubeconfig: membersKC}).Fund(context.Background(), "a21-demo", "bcrt1q", 1)
		require.EqualError(t, err, "part is stopped: cannot fund while bitcoind in a21-demo is stopped; start it first")
		assert.Empty(t, txid)
		assert.Equal(t, []string{namespaceCall, membersCall}, runner.calls)
	})
}

func TestCharts_Volumes(t *testing.T) {
	tt := []struct {
		name          string
		chart         string
		values        string
		expectedClaim string
	}{
		{name: "bitcoind - should keep its chain", chart: "bitcoind", expectedClaim: "bitcoind-data"},
		{name: "one node of a pair - should have a volume of its own", chart: "cln", values: "nodeName=cln-bob", expectedClaim: "cln-bob-data"},
		{name: "bitcoind of a node - should keep its chain", chart: "cln", values: "nodeName=cln-bob", expectedClaim: "cln-bob-bitcoin"},
		{name: "bitcoind of lnd - should keep its chain", chart: "lnd", expectedClaim: "lnd-bitcoin"},
		{name: "lnd - should keep its wallet", chart: "lnd", expectedClaim: "lnd-data"},
		{name: "alby-hub - should keep its connections", chart: "alby-hub", expectedClaim: "alby-hub-data"},
		{name: "relay under another name - should name the volume after it", chart: "nostr-relay", values: "name=two,variant=strfry", expectedClaim: "two-data"},
		{name: "relay that stores nothing - should have no volume", chart: "nostr-relay", values: "name=khatru,variant=khatru"},
	}
	for _, tc := range tt {
		t.Run(tc.name, func(t *testing.T) {
			output := strings.Join(strings.Fields(renderChart(t, tc.chart, "--set-string", tc.values)), " ")
			assert.NotContains(t, output, "emptyDir")
			if tc.expectedClaim == "" {
				assert.NotContains(t, output, "PersistentVolumeClaim")
				return
			}
			assert.Contains(t, output, "kind: PersistentVolumeClaim metadata: name: "+tc.expectedClaim+" ")
			assert.Contains(t, output, "persistentVolumeClaim: claimName: "+tc.expectedClaim)
			assert.Contains(t, output, "strategy: type: Recreate")
		})
	}
}

func labScript(running []string, replies map[string][]scriptedReply) *scriptedRunner {
	all := map[string][]scriptedReply{namespaceCall: {{out: demoNamespace}}, membersCall: {{out: deploymentList(running...)}}}
	for call, reply := range replies {
		all[call] = reply
	}
	return &scriptedRunner{replies: all}
}

func stoppedJSON(deployment string) string {
	return strings.Replace(deployment, `"spec":{`, `"spec":{"replicas":0,`, 1)
}

func keptJSON(deployment string) string {
	return strings.Replace(deployment, `"spec":{"containers"`, `"spec":{"volumes":[{"name":"data","persistentVolumeClaim":{"claimName":"d"}},{"name":"config","configMap":{}}],"containers"`, 1)
}
