package lab

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"sync"
	"testing"
	"testing/fstest"
	"time"

	"github.com/gugabfigueiredo/area21/versions"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const bakeWalletMacaroon = "lncli --network=regtest bakemacaroon info:read offchain:read offchain:write onchain:read invoices:read invoices:write"

func TestManager_DeployWallet(t *testing.T) {
	manifest := versions.Manifest{Components: map[string]versions.Component{
		"coredns":  {Repository: "coredns/coredns", Tag: "1"},
		"bitcoind": {Repository: "bitcoin/bitcoin", Tag: "28.1"},
		"cln":      {Repository: "elementsproject/lightningd", Tag: "v24.11.1"},
		"lnd":      {Repository: "lightninglabs/lnd", Tag: "v0.18.5-beta"},
		"strfry":   {Repository: "dockurr/strfry", Tag: "1.0.4"},
		"alby-hub": {Repository: "ghcr.io/getalby/hub", Tag: "v1.24.11"},
	}}
	replies := maps.Clone(lightningReplies)
	replies[bakeWalletMacaroon] = "0304\n"
	opts := UpOptions{Parts: mustParts("bitcoind", "cln", "lnd", "strfry", "alby-hub"), Relay: RelayStrfry, Wallet: WalletAlbyHub, Manifest: manifest, ChartsFS: fstest.MapFS{}}
	deploy := func(runner *execRunnerStub, hub *hubStub, opts UpOptions, reachErr error) (Credentials, bool, error) {
		srv := httptest.NewServer(hub)
		defer srv.Close()
		closed := false
		m := NewManager(runner, Options{})
		m.reach = func(_ context.Context, _, ns, svc string, port int) (string, func(), error) {
			assert.Equal(t, []any{"a21-demo", "alby-hub", 8080}, []any{ns, svc, port})
			return srv.URL, func() { closed = true }, reachErr
		}
		creds, err := deployAll(m, context.Background(), "/tmp/kc.yaml", "a21-demo", "demo", opts)
		return creds, closed, err
	}

	t.Run("everything answers - should create one limited connection per grant", func(t *testing.T) {
		runner, hub := &execRunnerStub{replies: replies}, &hubStub{busy: 1, starting: 1}
		output, closed, err := deploy(runner, hub, opts, nil)
		require.NoError(t, err)
		assert.True(t, closed)
		assert.Subset(t, runner.releases, []string{"bitcoind", "cln-alice", "cln-bob", "lnd", "strfry", "alby-hub"})
		assert.Equal(t, "nostr+walletconnect://area21-payer", output.WalletPayerURI)
		assert.Equal(t, "nostr+walletconnect://area21-reader", output.WalletReaderURI)
		assert.Equal(t, "nostr+walletconnect://area21-app", output.WalletAppURI)

		secrets := runner.secrets(t)
		require.Len(t, secrets, 2)
		assert.Equal(t, "alby-hub-connections", secrets[1].Metadata["name"])
		assert.Equal(t, map[string][]byte{"payer": []byte(output.WalletPayerURI), "reader": []byte(output.WalletReaderURI), "app": []byte(output.WalletAppURI)}, secrets[1].Data)
		secret := secrets[0]
		assert.Equal(t, "alby-hub-secrets", secret.Metadata["name"])
		password := string(secret.Data["password"])
		assert.Len(t, password, 64)
		assert.Equal(t, map[string][]byte{"tls.cert": []byte("PEM"), "lnd.macaroon": {3, 4}, "password": []byte(password)}, secret.Data)
		assert.Equal(t, []hubCall{
			{path: "/api/setup", body: map[string]any{"backendType": "LND", "unlockPassword": password}},
			{path: "/api/start", body: map[string]any{"unlockPassword": password}},
			{path: "/api/apps", token: "Bearer jwt", body: map[string]any{
				"name": "area21-payer", "scopes": []any{"get_info", "pay_invoice", "make_invoice", "lookup_invoice"},
				"maxAmountSat": 100.0, "budgetRenewal": "never", "unlockPassword": password,
			}},
			{path: "/api/apps", token: "Bearer jwt", body: map[string]any{
				"name": "area21-reader", "scopes": []any{"get_info"},
				"maxAmountSat": 0.0, "budgetRenewal": "never", "unlockPassword": password,
			}},
			{path: "/api/apps", token: "Bearer jwt", body: map[string]any{
				"name": "area21-app", "scopes": []any{"get_info", "pay_invoice", "make_invoice", "lookup_invoice"},
				"maxAmountSat": 10000.0, "budgetRenewal": "never", "unlockPassword": password,
			}},
		}, hub.calls)
	})

	noWallet := opts
	noWallet.Manifest = versions.Manifest{Components: maps.Clone(manifest.Components)}
	delete(noWallet.Manifest.Components, "alby-hub")
	unknown := opts
	unknown.Wallet = "lnbits"
	badMacaroon := maps.Clone(replies)
	badMacaroon[bakeWalletMacaroon] = "not hex"
	noMacaroon := maps.Clone(replies)
	noMacaroon[bakeWalletMacaroon] = ""

	tt := []struct {
		name          string
		opts          UpOptions
		replies       map[string]string
		failOn        string
		inputErr      error
		reachErr      error
		hub           *hubStub
		expectedBlame string
		expectedError string
	}{
		{name: "wallet chart does not install - should blame the wallet", failOn: "helm alby-hub", expectedBlame: "alby-hub", expectedError: "helm install alby-hub: refused"},
		{name: "wallet is not in the manifest - should blame the wallet", opts: noWallet, expectedBlame: "alby-hub", expectedError: "install alby-hub: component missing from manifest"},
		{name: "wallet has no deployer - should name it", opts: unknown, expectedBlame: "lnbits", expectedError: `unknown wallet variant: "lnbits"`},
		{name: "lnd does not bake a macaroon - should blame lnd", failOn: bakeWalletMacaroon, expectedBlame: "lnd", expectedError: "lnd bakemacaroon: refused"},
		{name: "lnd bakes something else - should blame lnd", replies: badMacaroon, expectedBlame: "lnd", expectedError: "lnd bakemacaroon returned no macaroon"},
		{name: "lnd bakes nothing - should blame lnd", replies: noMacaroon, expectedBlame: "lnd", expectedError: "lnd bakemacaroon returned no macaroon"},
		{name: "cluster refuses the secret - should blame no component", inputErr: errors.New("forbidden"), expectedError: "create secret alby-hub-secrets: forbidden"},
		{name: "port-forward fails - should blame no component", reachErr: errors.New("no route"), expectedError: "reach alby-hub: no route"},
		{name: "wallet refuses the setup - should blame the wallet", hub: &hubStub{failPath: "/api/setup"}, expectedBlame: "alby-hub", expectedError: "alby-hub /api/setup status 500: broken"},
		{name: "wallet refuses to start - should blame the wallet", hub: &hubStub{failPath: "/api/start"}, expectedBlame: "alby-hub", expectedError: "alby-hub /api/start status 500: broken"},
		{name: "wallet cannot reach lnd - should blame the wallet", hub: &hubStub{startupError: "connect to LND"}, expectedBlame: "alby-hub", expectedError: "wait for alby-hub to run: alby-hub did not start: connect to LND"},
		{name: "wallet refuses a connection - should blame the wallet", hub: &hubStub{failPath: "/api/apps"}, expectedBlame: "alby-hub", expectedError: "alby-hub /api/apps status 500: broken"},
		{name: "wallet gives no connection - should blame the wallet", hub: &hubStub{noURI: true}, expectedBlame: "alby-hub", expectedError: "alby-hub gave no connection for payer"},
		{name: "wallet answers with something else - should blame the wallet", hub: &hubStub{garbage: true}, expectedBlame: "alby-hub", expectedError: "decode alby-hub /api/start: "},
	}
	for _, tc := range tt {
		t.Run(tc.name, func(t *testing.T) {
			if tc.opts.Parts == nil {
				tc.opts = opts
			}
			if tc.replies == nil {
				tc.replies = replies
			}
			if tc.hub == nil {
				tc.hub = &hubStub{}
			}
			output, _, err := deploy(&execRunnerStub{replies: tc.replies, failOn: tc.failOn, inputErr: tc.inputErr}, tc.hub, tc.opts, tc.reachErr)
			assert.Equal(t, Credentials{}, output)
			require.ErrorContains(t, err, tc.expectedError)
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

func TestManager_DeployWallet_WrongConnectionCount(t *testing.T) {
	walletDeployers["one-uri"] = walletDeployer{deploy: func(context.Context, *Manager, walletTarget) ([]string, error) { return []string{"uri"}, nil }}
	t.Cleanup(func() { delete(walletDeployers, "one-uri") })
	var creds Credentials
	err := NewManager(&execRunnerStub{}, Options{}).deployWallet(context.Background(), "one-uri", walletTarget{}, &creds)
	require.EqualError(t, err, "one-uri gave 1 wallet connections, want 3")
	assert.Equal(t, Credentials{}, creds)
}

func TestAlbyHubClient_Interrupted(t *testing.T) {
	srv := httptest.NewServer(&hubStub{busy: 1000})
	defer srv.Close()
	ctx, cancel := context.WithCancel(context.Background())
	hub := &albyHubClient{baseURL: srv.URL, http: &http.Client{Transport: cancelAfter{cancel: cancel}}, limit: time.Minute}
	output, err := hub.connect(ctx, lndNode, walletGrants)
	require.ErrorIs(t, err, context.Canceled)
	assert.Empty(t, output)
}

func TestAlbyHubClient_GivesUp(t *testing.T) {
	tt := []struct {
		name          string
		hub           *hubStub
		expectedError string
	}{
		{name: "wallet stays busy - should stop waiting", hub: &hubStub{busy: 1000}, expectedError: "alby-hub /api/setup: still busy: context deadline exceeded"},
		{name: "wallet never runs - should say so", hub: &hubStub{starting: 1000}, expectedError: "wait for alby-hub to run: timed out after 1m0s: context deadline exceeded"},
		{name: "wallet status is broken - should name the last error", hub: &hubStub{infoBroken: true}, expectedError: "context deadline exceeded (last error: alby-hub /api/info status 500: broken)"},
	}
	for _, tc := range tt {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			srv := httptest.NewServer(tc.hub)
			defer srv.Close()
			hub := &albyHubClient{baseURL: srv.URL, http: http.DefaultClient, limit: 700 * time.Millisecond}
			output, err := hub.connect(context.Background(), lndNode, walletGrants)
			require.ErrorContains(t, err, tc.expectedError)
			assert.Empty(t, output)
		})
	}
}

func TestAlbyHubChart(t *testing.T) {
	tt := []struct {
		name  string
		file  string
		lines []string
	}{
		{name: "reporting to Alby - should be off", file: "deployment.yaml", lines: []string{"- name: SEND_EVENTS_TO_ALBY\n              value: \"false\"", "- name: AUTO_LINK_ALBY_ACCOUNT\n              value: \"false\""}},
		{name: "container restart - should unlock the wallet again", file: "deployment.yaml", lines: []string{"- name: AUTO_UNLOCK_PASSWORD\n              valueFrom:\n                secretKeyRef:\n                  name: {{ .Values.secretName }}\n                  key: password"}},
	}
	for _, tc := range tt {
		t.Run(tc.name, func(t *testing.T) {
			raw, err := os.ReadFile("../charts/alby-hub/templates/" + tc.file)
			require.NoError(t, err)
			for _, line := range tc.lines {
				assert.Contains(t, string(raw), line)
			}
		})
	}
}

func TestParseWalletVariant(t *testing.T) {
	tt := []struct {
		name           string
		input          string
		expectedOutput WalletVariant
		expectedError  string
	}{
		{name: "no wallet named - should default to alby-hub", expectedOutput: WalletAlbyHub},
		{name: "another case and spaces - should parse alby-hub", input: " Alby-Hub ", expectedOutput: WalletAlbyHub},
		{name: "unknown wallet - should list the valid ones", input: "lnbits", expectedError: `unknown wallet variant: "lnbits" (valid: alby-hub)`},
	}
	for _, tc := range tt {
		t.Run(tc.name, func(t *testing.T) {
			output, err := ParseWalletVariant(tc.input)
			if tc.expectedError != "" {
				require.EqualError(t, err, tc.expectedError)
			} else {
				require.NoError(t, err)
			}
			assert.Equal(t, tc.expectedOutput, output)
		})
	}
}

func TestEnv_HostWalletURI(t *testing.T) {
	tt := []struct {
		name           string
		relay          string
		input          string
		expectedOutput string
		expectedError  string
	}{
		{name: "relay is forwarded - should name the local relay", relay: "ws://127.0.0.1:4242", input: "nostr+walletconnect://beef?relay=ws%3A%2F%2Fstrfry%3A7777&secret=cafe", expectedOutput: "nostr+walletconnect://beef?relay=ws%3A%2F%2F127.0.0.1%3A4242&secret=cafe"},
		{name: "relay is not forwarded - should fail", input: "nostr+walletconnect://beef?secret=cafe", expectedError: "the relay has no port-forward on this machine"},
		{name: "broken connection - should fail without printing it", relay: "ws://127.0.0.1:4242", input: "nostr+walletconnect://%zz?secret=cafe", expectedError: "wallet connection is not a valid URI"},
	}
	for _, tc := range tt {
		t.Run(tc.name, func(t *testing.T) {
			output, err := Env{Endpoints: Endpoints{NostrRelayWS: tc.relay}}.HostWalletURI(tc.input)
			if tc.expectedError != "" {
				require.EqualError(t, err, tc.expectedError)
			} else {
				require.NoError(t, err)
			}
			assert.Equal(t, tc.expectedOutput, output)
		})
	}
}

type hubCall struct {
	path  string
	token string
	body  map[string]any
}

type hubStub struct {
	busy         int
	starting     int
	failPath     string
	startupError string
	noURI        bool
	garbage      bool
	infoBroken   bool

	mu    sync.Mutex
	calls []hubCall
}

func (h *hubStub) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if r.URL.Path == "/api/info" && h.infoBroken || r.URL.Path == "/api/apps" && h.starting > 0 {
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte("broken\n"))
		return
	}
	if r.URL.Path == "/api/info" {
		h.starting--
		_ = json.NewEncoder(w).Encode(map[string]any{"running": h.starting < 0 && h.startupError == "", "startupError": h.startupError})
		return
	}
	if h.busy > 0 {
		h.busy--
		w.WriteHeader(http.StatusTooManyRequests)
		return
	}
	if r.URL.Path == h.failPath {
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte("broken\n"))
		return
	}
	call := hubCall{path: r.URL.Path, token: r.Header.Get("Authorization")}
	_ = json.NewDecoder(r.Body).Decode(&call.body)
	h.calls = append(h.calls, call)
	switch {
	case r.URL.Path == "/api/setup":
		w.WriteHeader(http.StatusNoContent)
	case h.garbage:
		_, _ = w.Write([]byte("<html>"))
	case r.URL.Path == "/api/start":
		_, _ = w.Write([]byte(`{"token":"jwt"}`))
	case h.noURI:
		_, _ = w.Write([]byte(`{}`))
	default:
		_ = json.NewEncoder(w).Encode(map[string]any{"pairingUri": "nostr+walletconnect://" + call.body["name"].(string)})
	}
}

type cancelAfter struct {
	cancel context.CancelFunc
}

func (c cancelAfter) RoundTrip(r *http.Request) (*http.Response, error) {
	resp, err := http.DefaultTransport.RoundTrip(r)
	c.cancel()
	return resp, err
}
