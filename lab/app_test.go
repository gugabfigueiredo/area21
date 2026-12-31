package lab

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/gugabfigueiredo/area21/internal/app"
	"github.com/gugabfigueiredo/area21/versions"
)

const paySteps = "steps: [{pay: 21}, {pay: 7, no-answer: ask}]"

func appLab(items ...string) string {
	return deploymentList(append(items,
		deploymentJSON("a21-demo", "bitcoind", "", "bitcoin/bitcoin:28.1"), deploymentJSON("a21-demo", "cln-alice", "", "x:1"),
		deploymentJSON("a21-demo", "lnd", "", "x:1"), deploymentJSON("a21-demo", "strfry", "strfry", "x:1"),
	)...)
}

func TestManager_Add_App(t *testing.T) {
	useTempCache(t)
	kc := filepath.Join(t.TempDir(), "kc.yaml")
	require.NoError(t, os.WriteFile(kc, []byte("current-context: k3d-area21\n"), 0o600))
	manifest := versions.Manifest{Components: map[string]versions.Component{"coredns": {Repository: "coredns/coredns", Tag: "1"}}}
	wallet, second := walletJSON(RelayURL("strfry")), manyJSON("hub-2", "alby-hub", "lnd")
	add := func(present string, opts AddOptions, change func(*appRunner)) (Env, *appRunner, error) {
		runner := &appRunner{
			hostileAddRunner: hostileAddRunner{labRunner: labRunner{execRunnerStub: execRunnerStub{replies: lightningReplies}, deployments: present}, build: bridgeBuildRunner{image: appImageRepo}},
			connection:       "nostr+walletconnect://app",
			invoice:          `{"bolt11":"lnbcrt1","payment_hash":"beef"}`,
		}
		if change != nil {
			change(runner)
		}
		opts.Part, opts.Manifest, opts.ChartsFS = AppPart, manifest, fstest.MapFS{}
		output, err := NewManager(runner, Options{Kubeconfig: kc}).Add(context.Background(), "a21-demo", opts)
		return output, runner, err
	}

	t.Run("wallet and shop there - should hand it the connection and one invoice for each purchase", func(t *testing.T) {
		output, runner, err := add(appLab(wallet), AddOptions{Steps: []byte(paySteps)}, nil)
		require.NoError(t, err)
		assert.Equal(t, "app", output.Parts.String())
		assert.True(t, runner.build.sourceComplete)
		assert.Equal(t, []string{"uninstall app", "install app"}, runner.helm)
		assert.Contains(t, runner.installArgs, "--set-string image.repository=area21/app --set-string image.tag=0123456789abcdef --set-string secretName=app-secrets")

		secrets := runner.secrets(t)
		require.Len(t, secrets, 1)
		assert.Equal(t, "app-secrets", secrets[0].Metadata["name"])
		var settings app.Settings
		require.NoError(t, json.Unmarshal(secrets[0].Data["app.json"], &settings))
		bill := app.Invoice{Bolt11: "lnbcrt1", Hash: "beef"}
		assert.Equal(t, app.Settings{Connection: "nostr+walletconnect://app", Steps: app.Steps{{Pay: 21}, {Pay: 7, NoAnswer: app.Ask}}, Invoices: []app.Invoice{bill, bill}}, settings)

		require.Len(t, runner.invoices, 2)
		assert.Regexp(t, regexp.MustCompile(`^invoice 21000 a21-app-[0-9a-f]{8}-1 area21 shop$`), runner.invoices[0])
		assert.Regexp(t, regexp.MustCompile(`^invoice 7000 a21-app-[0-9a-f]{8}-2 area21 shop$`), runner.invoices[1])
		assert.NotContains(t, runner.installArgs, "walletconnect")
		assert.Contains(t, strings.Fields(runner.installArgs), "wallet=alby-hub")
	})

	t.Run("second app on the second wallet - should get what is its own there", func(t *testing.T) {
		output, runner, err := add(appLab(wallet, second), AddOptions{Steps: []byte("steps: [{pay: 21}]"), Name: "app-2", Wallet: "hub-2"}, nil)
		require.NoError(t, err)
		assert.Equal(t, "app-2", output.Parts.String())
		assert.Equal(t, []string{"uninstall app-2", "install app-2"}, runner.helm)
		for _, arg := range []string{"name=app-2", "wallet=hub-2", "secretName=app-2-secrets"} {
			assert.Contains(t, strings.Fields(runner.installArgs), arg)
		}
	})

	steps := AddOptions{Steps: []byte(paySteps)}
	for _, tc := range []struct {
		name          string
		present       string
		opts          AddOptions
		change        func(*appRunner)
		expectedHelm  []string
		expectedError string
	}{
		{name: "no steps - should ask for some", present: appLab(wallet), expectedError: "invalid steps: app does only what its steps say; give it a file with at least one, such as `steps: [{pay: 21}]`"},
		{name: "wrong step - should say which", present: appLab(wallet), opts: AddOptions{Steps: []byte("steps: [{pay: 21, no-answer: cry}]")}, expectedError: `invalid steps: step 1: no-answer "cry" is not known (valid: give-up, ask, same-invoice)`},
		{name: "step of the hostile relay - should refuse it", present: appLab(wallet), opts: AddOptions{Steps: []byte("steps: [{do: drop}]")}, expectedError: "invalid steps: yaml: unmarshal errors:\n  line 1: field do not found in type app.Step"},
		{name: "told which relay to use - should refuse", present: appLab(wallet), opts: AddOptions{Steps: []byte(paySteps), Relays: []string{"strfry"}}, expectedError: "invalid relay option: --relay is for wallets, app is not told which relays to use"},
		{name: "name of a connection that is not for apps - should refuse", present: appLab(wallet), opts: AddOptions{Steps: []byte(paySteps), Name: "payer"}, expectedError: `invalid parts: name "payer" is taken by area21`},
		{name: "several wallets - should ask which one", present: appLab(wallet, second), opts: steps, expectedError: "invalid parts: a21-demo has several parts that app can use; name one with --wallet (one of alby-hub, hub-2)"},
		{name: "wallet that is not there - should name those that are", present: appLab(wallet, second), opts: AddOptions{Steps: []byte(paySteps), Wallet: "hub-3"}, expectedError: `invalid parts: a21-demo has no wallet called "hub-3" (it has: alby-hub, hub-2)`},
		{name: "node instead of a wallet - should say whom that is for", present: appLab(wallet), opts: AddOptions{Steps: []byte(paySteps), Node: "lnd"}, expectedError: "invalid parts: --node is for wallets and the zap service, not for app"},
		{name: "no wallet - should ask for one", present: appLab(), opts: steps, expectedError: "invalid parts: app needs alby-hub, which a21-demo does not have; add it first"},
		{name: "stopped wallet - should ask to start it", present: appLab(stoppedJSON(wallet)), opts: steps, expectedError: "part is stopped: cannot add app while alby-hub in a21-demo is stopped; start it first"},
		{name: "app there already - should refuse", present: appLab(wallet, deploymentJSON("a21-demo", "app", "", "x:1")), opts: steps, expectedError: "invalid parts: app is already in a21-demo; choose another name with --name, or remove it first if an interrupted command left it half set up"},
		{name: "wallet of an older a21 - should say how to get a connection", present: appLab(wallet), opts: steps, change: func(r *appRunner) { r.connection = "" }, expectedError: "ask alby-hub for a connection for app: invalid parts: alby-hub in a21-demo has no password that a21 knows; remove it and add it again"},
		{name: "connections cannot be read - should say so", present: appLab(wallet), opts: steps, change: func(r *appRunner) { r.connectionErr = errors.New("forbidden") }, expectedError: "read the connections of alby-hub: forbidden"},
		{name: "image does not build - should blame the lab", present: appLab(wallet), opts: steps, change: func(r *appRunner) { r.build.err = errors.New("refused") }, expectedError: "prepare app: the lab itself failed: app: build image: refused"},
		{name: "shop gives no invoice - should not start the app", present: appLab(wallet), opts: steps, change: func(r *appRunner) { r.invoice = "{}" }, expectedHelm: []string{"uninstall app", "uninstall app"}, expectedError: "add app: cln-alice returned an incomplete invoice (app was removed again, the other parts of a21-demo were left alone)"},
		{name: "shop refuses - should say so", present: appLab(wallet), opts: steps, change: func(r *appRunner) { r.invoiceErr = errors.New("no") }, expectedHelm: []string{"uninstall app", "uninstall app"}, expectedError: "add app: cln-alice invoice: no (app was removed again, the other parts of a21-demo were left alone)"},
		{name: "chart does not install - should clean up", present: appLab(wallet), opts: steps, change: func(r *appRunner) { r.failOn = "install app" }, expectedHelm: []string{"uninstall app", "install app", "uninstall app"}, expectedError: "add app: helm install app: refused (app was removed again, the other parts of a21-demo were left alone)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			output, runner, err := add(tc.present, tc.opts, tc.change)
			require.Error(t, err)
			reason, _, _ := strings.Cut(err.Error(), "\n\n")
			assert.Equal(t, tc.expectedError, reason)
			assert.Equal(t, Env{}, output)
			assert.Equal(t, tc.expectedHelm, runner.helm)
		})
	}
}

func TestMembers_App(t *testing.T) {
	present, err := decodeMembers([]byte(appLab(walletJSON(RelayURL("strfry")), deploymentJSON("a21-demo", "app", "", "x:1"))))
	require.NoError(t, err)
	ms := present["a21-demo"]
	assert.Equal(t, []string{"bitcoind", "cln", "lnd", "strfry", "alby-hub", "app"}, ms.labels())
	for part, expected := range map[string][]string{"strfry": {"alby-hub", "app"}, "alby-hub": {"app"}, "cln": {"app"}, "app": nil} {
		used, ok := ms.named(part)
		require.True(t, ok)
		assert.Equal(t, expected, ms.usersOf(used), part)
	}
	running, _ := ms.named("app")
	assert.Empty(t, needsOf(running))
	releases, secrets := partReleases(RoleApp, AppPart)
	assert.Equal(t, []string{"app"}, releases)
	assert.Equal(t, []string{"app-secrets"}, secrets)
	_, secrets = partReleases(RoleWallet, "alby-hub")
	assert.Equal(t, []string{"alby-hub-secrets", "alby-hub-connections"}, secrets)
}

func TestNewParts_App(t *testing.T) {
	_, err := NewParts("bitcoind", AppPart)
	require.EqualError(t, err, "invalid parts: app uses a wallet that runs; add it to the running lab")
	_, err = Part{Name: "strfry", Role: RoleRelay}.called(AppPart)
	require.EqualError(t, err, `invalid parts: name "app" is taken by area21`)
}

type appRunner struct {
	hostileAddRunner
	connection    string
	connectionErr error
	invoice       string
	invoiceErr    error
	invoices      []string
}

func (r *appRunner) Run(ctx context.Context, name string, args ...string) ([]byte, error) {
	call := strings.Join(args, " ")
	if strings.Contains(call, "get secret alby-hub-connections --ignore-not-found=true -o jsonpath={.data.app}") || strings.Contains(call, "get secret hub-2-connections --ignore-not-found=true -o jsonpath={.data.app-2}") {
		return []byte(base64.StdEncoding.EncodeToString([]byte(r.connection))), r.connectionErr
	}
	if _, bill, ok := strings.Cut(call, "deploy/cln-alice -- lightning-cli --network=regtest invoice "); ok {
		r.invoices = append(r.invoices, "invoice "+bill)
		return []byte(r.invoice), r.invoiceErr
	}
	return r.hostileAddRunner.Run(ctx, name, args...)
}
