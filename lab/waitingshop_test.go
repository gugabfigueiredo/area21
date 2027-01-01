package lab

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/gugabfigueiredo/area21/internal/app"
	"github.com/gugabfigueiredo/area21/versions"
)

func sellerJSON() string { return deploymentJSON("a21-demo", WaitingShop, "", "x:1") }

func lndShopLab(items ...string) string {
	return deploymentList(append(items, deploymentJSON("a21-demo", "bitcoind", "", "x:1"), strings.Replace(manyJSON(lndShopNode, "lnd", ""), `"area21.dev/uses":""`, `"area21.dev/role":"shop-node"`, 1), deploymentJSON("a21-demo", "lnd", "", "x:1"), deploymentJSON("a21-demo", "strfry", "strfry", "x:1"))...)
}

type sellerRunner struct {
	appRunner
	invoiceErr error
	bills      []string
}

func (r *sellerRunner) Run(ctx context.Context, name string, args ...string) ([]byte, error) {
	call := strings.Join(args, " ")
	if _, bill, ok := strings.Cut(call, "exec deploy/waiting-shop -- /a21-waiting-shop "); ok {
		r.bills = append(r.bills, bill)
		return []byte(r.invoice), r.invoiceErr
	}
	for file, content := range map[string]string{lndTLSCertPath: "PEM", lndInvoiceMacaroonPath: "\x01\x02"} {
		if strings.Contains(call, "deploy/lnd-shop -- cat "+file) {
			return []byte(content), nil
		}
	}
	return r.appRunner.Run(ctx, name, args...)
}

func addToLab(t *testing.T, present string, opts AddOptions, change func(*sellerRunner)) (Env, *sellerRunner, error) {
	t.Helper()
	kc := filepath.Join(t.TempDir(), "kc.yaml")
	require.NoError(t, os.WriteFile(kc, []byte("current-context: k3d-area21\n"), 0o600))
	repository := waitingShopImageRepo
	if opts.Part == AppPart {
		repository = appImageRepo
	}
	runner := &sellerRunner{appRunner: appRunner{
		hostileAddRunner: hostileAddRunner{labRunner: labRunner{execRunnerStub: execRunnerStub{replies: lightningReplies}, deployments: present}, build: bridgeBuildRunner{image: repository}},
		connection:       "nostr+walletconnect://app", invoice: `{"bolt11":"lnbcrt1","payment_hash":"beef"}`,
	}}
	if change != nil {
		change(runner)
	}
	opts.Manifest, opts.ChartsFS = versions.Manifest{Components: map[string]versions.Component{"coredns": {Repository: "coredns/coredns", Tag: "1"}}}, fstest.MapFS{}
	env, err := NewManager(runner, Options{Kubeconfig: kc}).Add(context.Background(), "a21-demo", opts)
	return env, runner, err
}

func TestManager_Add_WaitingShop(t *testing.T) {
	useTempCache(t)
	output, runner, err := addToLab(t, lndShopLab(), AddOptions{Part: WaitingShop, Hold: 20 * time.Second}, nil)
	require.NoError(t, err)
	assert.Equal(t, WaitingShop, output.Parts.String())
	assert.True(t, runner.build.sourceComplete)
	assert.Equal(t, []string{"uninstall waiting-shop", "install waiting-shop"}, runner.helm)
	assert.Contains(t, runner.installArgs, "--set-string name=waiting-shop --set-string node=lnd-shop --set-string hold=20s --set-string image.repository=area21/waiting-shop --set-string image.tag=0123456789abcdef --set-string secretName=waiting-shop-secrets")

	secrets := runner.secrets(t)
	require.Len(t, secrets, 1)
	assert.Equal(t, "waiting-shop-secrets", secrets[0].Metadata["name"])
	assert.Regexp(t, "^[0-9a-f]{64}$", string(secrets[0].Data["key"]))
	delete(secrets[0].Data, "key")
	assert.Equal(t, map[string][]byte{"lnd.cert": []byte("PEM"), "lnd.macaroon.hex": []byte("0102")}, secrets[0].Data)
}

func TestManager_Add_WaitingShop_Refusals(t *testing.T) {
	useTempCache(t)
	hold := AddOptions{Part: WaitingShop, Hold: 20 * time.Second}
	for _, tc := range []struct {
		name          string
		present       string
		opts          AddOptions
		change        func(*sellerRunner)
		expectedHelm  []string
		expectedError string
	}{
		{name: "no time - should ask for one", present: lndShopLab(), opts: AddOptions{Part: WaitingShop}, expectedError: "invalid hold: waiting-shop needs to know how long it holds a payment, from 1s to 1h0m0s, such as 20s"},
		{name: "too long - should refuse", present: lndShopLab(), opts: AddOptions{Part: WaitingShop, Hold: 61 * time.Minute}, expectedError: "invalid hold: waiting-shop needs to know how long it holds a payment, from 1s to 1h0m0s, such as 20s"},
		{name: "time for another part - should refuse", present: lndShopLab(), opts: AddOptions{Part: "khatru", Hold: time.Second}, expectedError: "invalid hold: only waiting-shop holds payments, not khatru"},
		{name: "shop on cln - should say what it needs", present: appLab(), opts: hold, expectedError: "invalid parts: waiting-shop works with lnd only, and the shop's node in a21-demo is cln; use shop-node=lnd"},
		{name: "no shop - should ask for one", present: deploymentList(deploymentJSON("a21-demo", "strfry", "strfry", "x:1")), opts: hold, expectedError: "invalid parts: waiting-shop needs cln or shop-node=lnd, which a21-demo does not have; add it first"},
		{name: "name of its own - should refuse", present: lndShopLab(), opts: AddOptions{Part: WaitingShop, Name: "shop-2", Hold: time.Second}, expectedError: "invalid parts: only a wallet's node, a relay, a wallet or an app can have a name of its own, waiting-shop keeps its name"},
		{name: "there already - should refuse", present: lndShopLab(sellerJSON()), opts: hold, expectedError: "invalid parts: waiting-shop is already in a21-demo; if an interrupted command left it half set up, remove it first"},
		{name: "image does not build - should blame the lab", present: lndShopLab(), opts: hold, change: func(r *sellerRunner) { r.build.err = errors.New("refused") }, expectedError: "prepare waiting-shop: the lab itself failed: waiting-shop: build image: refused"},
		{name: "chart does not install - should clean up", present: lndShopLab(), opts: hold, change: func(r *sellerRunner) { r.failOn = "install waiting-shop" }, expectedHelm: []string{"uninstall waiting-shop", "install waiting-shop", "uninstall waiting-shop"}, expectedError: "add waiting-shop: helm install waiting-shop: refused (waiting-shop was removed again, the other parts of a21-demo were left alone)"},
		{name: "app while it is stopped - should ask to start it", present: lndShopLab(walletJSON(RelayURL("strfry")), stoppedJSON(sellerJSON())), opts: AddOptions{Part: AppPart, Steps: []byte(paySteps)}, expectedError: "part is stopped: cannot add app while waiting-shop in a21-demo is stopped; start it first"},
		{name: "app that gets no bill - should blame the waiting shop", present: lndShopLab(walletJSON(RelayURL("strfry")), sellerJSON()), opts: AddOptions{Part: AppPart, Steps: []byte(paySteps)}, change: func(r *sellerRunner) { r.invoiceErr = errors.New("no") }, expectedHelm: []string{"uninstall app", "uninstall app"}, expectedError: "add app: waiting-shop invoice: no (app was removed again, the other parts of a21-demo were left alone)"},
		{name: "app that gets half a bill - should not start it", present: lndShopLab(walletJSON(RelayURL("strfry")), sellerJSON()), opts: AddOptions{Part: AppPart, Steps: []byte(paySteps)}, change: func(r *sellerRunner) { r.invoice = "{}" }, expectedHelm: []string{"uninstall app", "uninstall app"}, expectedError: "add app: waiting-shop returned an incomplete invoice (app was removed again, the other parts of a21-demo were left alone)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			output, runner, err := addToLab(t, tc.present, tc.opts, tc.change)
			require.Error(t, err)
			reason, _, _ := strings.Cut(err.Error(), "\n\n")
			assert.Equal(t, tc.expectedError, reason)
			assert.Equal(t, Env{}, output)
			assert.Equal(t, tc.expectedHelm, runner.helm)
		})
	}
}

func TestManager_Add_AppBuysAtTheWaitingShop(t *testing.T) {
	useTempCache(t)
	_, runner, err := addToLab(t, lndShopLab(walletJSON(RelayURL("strfry")), sellerJSON()), AddOptions{Part: AppPart, Steps: []byte(paySteps)}, nil)
	require.NoError(t, err)
	require.Len(t, runner.bills, 2)
	assert.Regexp(t, "^invoice a21-app-[0-9a-f]{8}-1 21$", runner.bills[0])
	assert.Regexp(t, "^invoice a21-app-[0-9a-f]{8}-2 7$", runner.bills[1])
	secrets := runner.secrets(t)
	require.Len(t, secrets, 1)
	var settings app.Settings
	require.NoError(t, json.Unmarshal(secrets[0].Data["app.json"], &settings))
	bill := app.Invoice{Bolt11: "lnbcrt1", Hash: "beef"}
	assert.Equal(t, []app.Invoice{bill, bill}, settings.Invoices)
}

func TestMembers_WaitingShop(t *testing.T) {
	ms := crowd(t, sellerJSON(), strings.Replace(manyJSON(lndShopNode, "lnd", ""), `"area21.dev/uses":""`, `"area21.dev/role":"shop-node"`, 1))
	assert.Equal(t, []string{"lnd-shop(lnd)", "waiting-shop"}, ms.labels())
	node, _ := ms.named(lndShopNode)
	assert.Equal(t, []string{WaitingShop}, ms.usersOf(node))
	shop, _ := ms.named(WaitingShop)
	assert.Empty(t, needsOf(shop))
	_, err := NewParts("bitcoind", WaitingShop)
	require.EqualError(t, err, "invalid parts: waiting-shop sells for a node that runs; add it to the running lab")
}
