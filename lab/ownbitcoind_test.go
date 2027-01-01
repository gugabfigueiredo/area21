package lab

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	cookieCall      = "kubectl --kubeconfig kc -n a21-demo exec -c bitcoind deploy/bitcoind -- cat /home/bitcoin/.bitcoin/regtest/.cookie"
	transactionCall = "kubectl --kubeconfig kc -n a21-demo exec -c bitcoind deploy/bitcoind -- bitcoin-cli -datadir=/home/bitcoin/.bitcoin -regtest getrawtransaction f1"
)

func TestManager_ReadBitcoindLogin(t *testing.T) {
	tt := []struct {
		name           string
		reply          scriptedReply
		expectedOutput Credentials
		expectedError  string
		expectedBlame  bool
	}{
		{name: "cookie is there - should split it into name and password", reply: scriptedReply{out: "__cookie__:a:b\n"}, expectedOutput: Credentials{BitcoindRPCUser: "__cookie__", BitcoindRPCPass: "a:b"}},
		{name: "cookie is cut short - should return no login", reply: scriptedReply{out: "__cookie__:"}, expectedError: "read the login of bitcoind: the cookie file holds no name and password"},
		{name: "cookie cannot be read - should blame bitcoind", reply: scriptedReply{err: errors.New("refused")}, expectedError: "read the login of bitcoind: refused", expectedBlame: true},
	}
	for _, tc := range tt {
		t.Run(tc.name, func(t *testing.T) {
			var output Credentials
			err := NewManager(&scriptedRunner{replies: map[string][]scriptedReply{cookieCall: {tc.reply}}}, Options{}).readBitcoindLogin(context.Background(), "kc", "a21-demo", &output)
			if tc.expectedError != "" {
				require.EqualError(t, err, tc.expectedError)
			} else {
				require.NoError(t, err)
			}
			assert.Equal(t, tc.expectedOutput, output)
			assert.Equal(t, tc.expectedBlame, errors.Is(err, errBitcoindCommand))
		})
	}
}

func TestManager_WaitTransaction(t *testing.T) {
	unknown := scriptedReply{err: errors.New("error code: -5")}
	t.Run("transaction is still on its way - should ask again until the miner has it", func(t *testing.T) {
		runner := &scriptedRunner{replies: map[string][]scriptedReply{transactionCall: {unknown, {out: "00"}}}}
		require.NoError(t, NewManager(runner, Options{}).waitTransaction(context.Background(), "kc", "a21-demo", "f1"))
		assert.Equal(t, []string{transactionCall, transactionCall}, runner.calls)
	})
	t.Run("transaction never arrives - should name it", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		err := NewManager(&scriptedRunner{replies: map[string][]scriptedReply{transactionCall: {unknown}}}, Options{}).waitTransaction(ctx, "kc", "a21-demo", "f1")
		require.EqualError(t, err, "transaction f1 did not reach the bitcoind part: timed out after 2m0s: context canceled")
	})
	t.Run("channels are opened - should mine only once the miner has their transactions", func(t *testing.T) {
		runner := &execRunnerStub{replies: lightningReplies}
		m := NewManager(runner, Options{})
		_, err := m.bootstrapCLN(context.Background(), "kc", "a21-demo")
		require.NoError(t, err)
		lnd, alice := m.lightning("kc", "a21-demo", lndNode, lndNode), m.lightning("kc", "a21-demo", clnNode, clnAliceNode)
		require.NoError(t, m.joinShop(context.Background(), "kc", "a21-demo", lnd, alice, "02lnd", "03cln"))
		for _, txid := range []string{"f1", "f2"} {
			i := slices.Index(runner.calls, "bitcoin-cli -datadir=/home/bitcoin/.bitcoin -regtest getrawtransaction "+txid)
			require.Positive(t, i)
			assert.Contains(t, runner.calls[i-1], "channel ")
			assert.Contains(t, runner.calls[i+2], "generatetoaddress 6")
		}
	})
}

func TestPodFailure_Program(t *testing.T) {
	assert.Equal(t, "the bitcoind of lnd", podFailure{container: "bitcoind"}.program("lnd"), "bitcoind next to a node - should name both")
	assert.Equal(t, "lnd", podFailure{container: "lnd"}.program("lnd"), "the node itself - should name the part")
	assert.Equal(t, "bitcoind", podFailure{container: "bitcoind"}.program("bitcoind"), "the bitcoind part - should name the part")
}

func TestCharts_BitcoindIsClosed(t *testing.T) {
	tt := []struct {
		name             string
		chart            string
		args             []string
		expectedServices []string
		expectedOpen     []string
	}{
		{name: "bitcoind part - should offer other nodes its peer port alone", chart: "bitcoind", expectedServices: []string{"p2p 18444"}},
		{name: "cln - should offer peer ports alone", chart: "cln", expectedServices: []string{"p2p 9735", "bitcoin-p2p 18444"}, expectedOpen: []string{"--bind-addr=0.0.0.0:9735"}},
		{name: "cln of a wallet - should offer its gRPC port too", chart: "cln", args: []string{"--set-string", "role=wallet-node"}, expectedServices: []string{"p2p 9735", "bitcoin-p2p 18444", "grpc 9736"}, expectedOpen: []string{"--bind-addr=0.0.0.0:9735", "--grpc-host=0.0.0.0"}},
		{name: "lnd - should offer peer ports and its own control ports", chart: "lnd", expectedServices: []string{"p2p 9735", "bitcoin-p2p 18444", "rest 8080", "grpc 10009"}, expectedOpen: []string{"--listen=0.0.0.0:9735", "--rpclisten=0.0.0.0:10009", "--restlisten=0.0.0.0:8080"}},
	}
	for _, tc := range tt {
		t.Run(tc.name, func(t *testing.T) {
			out := renderChart(t, tc.chart, tc.args...)
			var services []string
			for _, match := range regexp.MustCompile(`- name: (\S+)\s+port: (\d+)`).FindAllStringSubmatch(out, -1) {
				services = append(services, match[1]+" "+match[2])
			}
			assert.Equal(t, tc.expectedServices, services)
			assert.Equal(t, tc.expectedOpen, regexp.MustCompile(`--\S*0\.0\.0\.0\S*`).FindAllString(out, -1))
			assert.Contains(t, out, "-zmqpubrawblock=tcp://127.0.0.1:28332\n")
			assert.Contains(t, out, "-zmqpubrawtx=tcp://127.0.0.1:28333\n")
			for _, opening := range []string{"rpcallowip", "rpcbind", "rpcuser", "rpcpass", "rpcauth", "clnrest-host", "hostNetwork", "hostPort"} {
				assert.NotContains(t, out, opening)
			}
		})
	}
}

func TestCharts_SameBitcoindInEveryNode(t *testing.T) {
	block := func(chart string) string {
		raw, err := os.ReadFile("../charts/" + chart + "/templates/deployment.yaml")
		require.NoError(t, err)
		_, rest, found := strings.Cut(string(raw), "        - name: bitcoind\n")
		require.True(t, found)
		out, _, found := strings.Cut(rest, "\n        - name: ")
		require.True(t, found)
		return out
	}
	assert.Equal(t, block("cln"), block("lnd"))
}

func TestCharts_NodeUsesItsOwnBitcoind(t *testing.T) {
	readOnly := "mountPath: /bitcoin readOnly: true"
	tt := []struct {
		name           string
		chart          string
		expectedOutput []string
	}{
		{name: "cln - should read the login from the volume of its bitcoind", chart: "cln", expectedOutput: []string{"--bitcoin-datadir=/bitcoin ", "--bitcoin-rpcconnect=127.0.0.1 ", readOnly}},
		{name: "lnd - should read the login from the volume of its bitcoind", chart: "lnd", expectedOutput: []string{"--bitcoind.rpccookie=/bitcoin/regtest/.cookie ", "--bitcoind.rpchost=127.0.0.1:18443 ", readOnly}},
	}
	for _, tc := range tt {
		t.Run(tc.name, func(t *testing.T) {
			output := strings.Join(strings.Fields(renderChart(t, tc.chart)), " ")
			for _, expected := range append(tc.expectedOutput, "- -datadir=/bitcoin ", "publishNotReadyAddresses: true", `echo "waiting for the bitcoind of this pod to hold block 101, now: $now"`) {
				assert.Contains(t, output, expected)
			}
		})
	}
}

func TestManager_BitcoinCLI_NoLogin(t *testing.T) {
	const call = "kubectl --kubeconfig kc -n a21-demo exec -c bitcoind deploy/bitcoind -- bitcoin-cli -datadir=/home/bitcoin/.bitcoin -regtest getblockcount"
	runner := &scriptedRunner{replies: map[string][]scriptedReply{call: {{err: errors.New("error: Could not locate RPC credentials.")}}}}
	_, err := NewManager(runner, Options{}).blockCount(context.Background(), "kc", "a21-demo")
	require.EqualError(t, err, "getblockcount: bitcoind in a21-demo has no login file; if an older a21 made this lab, take it down and create it again: error: Could not locate RPC credentials.")
	assert.ErrorIs(t, err, errBitcoindCommand)
}

func TestManager_StartPortForwards_IntoPods(t *testing.T) {
	dir := t.TempDir()
	log := filepath.Join(dir, "calls")
	script := "#!/bin/sh\necho \"$6 $7\" >>" + log + "\necho 'Forwarding from 127.0.0.1:41234 -> 1'\nexec sleep 30\n"
	require.NoError(t, os.WriteFile(filepath.Join(dir, "kubectl"), []byte(script), 0o755))
	t.Setenv("PATH", dir+":"+os.Getenv("PATH"))
	env := &Env{Parts: mustParts("bitcoind", "cln", "lnd")}
	t.Cleanup(func() { _ = env.Close() })
	require.NoError(t, NewManager(nil, Options{}).startPortForwards(context.Background(), "kc", "a21-demo", env))
	output, err := os.ReadFile(log)
	require.NoError(t, err)
	assert.Equal(t, []string{
		"deployment/bitcoind 0:18443", "deployment/bitcoind 0:28332", "deployment/bitcoind 0:28333",
		"deployment/cln-alice 0:7171", "deployment/cln-bob 0:7171", "svc/lnd 0:10009", "svc/lnd 0:8080",
	}, strings.Split(strings.TrimSpace(string(output)), "\n"))
}

// WHY: the test cache notices a changed chart only when the test itself reads the file, not when helm does, and after a t.Chdir only by its full path https://pkg.go.dev/cmd/go#hdr-Test_packages
func renderChart(t *testing.T, chart string, args ...string) string {
	t.Helper()
	if _, err := exec.LookPath("helm"); err != nil {
		t.Skip("helm is not installed")
	}
	dir, err := filepath.Abs("../charts/" + chart)
	require.NoError(t, err)
	require.NoError(t, filepath.WalkDir(dir, func(path string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return err
		}
		_, err = os.ReadFile(path)
		return err
	}))
	out, err := exec.Command("helm", append([]string{"template", "x", dir}, args...)...).CombinedOutput()
	require.NoError(t, err, string(out))
	return string(out)
}
