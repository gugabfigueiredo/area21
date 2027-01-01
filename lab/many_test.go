package lab

import (
	"cmp"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"fiatjaf.com/nostr"
	"github.com/gugabfigueiredo/area21/internal/lights"
	"github.com/gugabfigueiredo/area21/internal/nwc"
	"github.com/gugabfigueiredo/area21/versions"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"
)

// manyJSON is a part with a name of its own, as the charts label it.
func manyJSON(name, component, uses string) string {
	return strings.Replace(deploymentJSON("a21-demo", name, "", "x:1"), `"area21.dev/relay-variant":""`, `"app.kubernetes.io/component":"`+component+`","area21.dev/uses":"`+uses+`"`, 1)
}

func crowd(t *testing.T, items ...string) members {
	t.Helper()
	byLab, err := decodeMembers([]byte(deploymentList(items...)))
	require.NoError(t, err)
	return byLab["a21-demo"]
}

func crowded(t *testing.T) members {
	hub := strings.Replace(manyJSON("hub-2", "alby-hub", "lnd-2"), `"env":[]`, `"env":[{"name":"RELAY","value":"`+RelayURL("khatru")+`"}]`, 1)
	return crowd(t,
		deploymentJSON("a21-demo", "bitcoind", "", "x:1"), deploymentJSON("a21-demo", "cln-alice", "", "x:1"), deploymentJSON("a21-demo", "strfry", "strfry", "x:1"), deploymentJSON("a21-demo", "khatru", "khatru", "x:1"),
		manyJSON("lnd", "lnd", ""), manyJSON("lnd-2", "lnd", ""), walletJSON(RelayURL("strfry")), hub,
		manyJSON("app", "app", "alby-hub"), manyJSON("app-2", "app", "hub-2"), manyJSON("app-3", "app", "alby-hub"),
	)
}

func TestMembers_Crowd(t *testing.T) {
	ms := crowded(t)
	t.Run("two of each - should know every part, what it is and what it uses", func(t *testing.T) {
		type link struct{ Label, Uses string }
		var output []link
		for i, label := range ms.labels() {
			output = append(output, link{label, ms[i].uses})
		}
		assert.Equal(t, []link{
			{"bitcoind", ""}, {"cln", ""}, {"lnd", ""}, {"lnd-2(lnd)", ""}, {"khatru", ""}, {"strfry", ""},
			{"alby-hub", "lnd"}, {"hub-2(alby-hub)", "lnd-2"}, {"app", "alby-hub"}, {"app-2(app)", "hub-2"}, {"app-3(app)", "alby-hub"},
		}, output)
	})
	for _, tc := range []struct {
		name           string
		of             string
		expectedOutput []string
	}{
		{name: "first node - should have only its own wallet", of: "lnd", expectedOutput: []string{"alby-hub"}},
		{name: "second node - should have only its own wallet", of: "lnd-2", expectedOutput: []string{"hub-2"}},
		{name: "wallet with two apps - should have both", of: "alby-hub", expectedOutput: []string{"app", "app-3"}},
		{name: "second wallet - should have only its own app", of: "hub-2", expectedOutput: []string{"app-2"}},
		{name: "relay - should have the wallet and its apps", of: "khatru", expectedOutput: []string{"hub-2", "app-2"}},
		{name: "shop - should have every app", of: "cln", expectedOutput: []string{"app", "app-2", "app-3"}},
		{name: "chain - should have every node", of: "bitcoind", expectedOutput: []string{"cln", "lnd", "lnd-2"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			used, ok := ms.named(tc.of)
			require.True(t, ok)
			assert.Equal(t, tc.expectedOutput, ms.usersOf(used))
		})
	}
}

func TestMembers_NotUsedBy(t *testing.T) {
	hidden := strings.Replace(deploymentJSON("a21-demo", "bad", HostileRelay, "x:1"), `"env":[]`, `"env":[{"name":"A21_HOSTILE_UPSTREAM","value":"`+RelayURL("strfry")+`"}]`, 1)
	for _, tc := range []struct {
		name           string
		present        members
		app            string
		expectedOutput []string
	}{
		{name: "app with parts of its own beside another - should name the other's", present: crowded(t), app: "app-2", expectedOutput: []string{"lnd", "strfry", "alby-hub", "app", "app-3"}},
		{name: "app that shares its wallet - should name the other app and the other's parts", present: crowded(t), app: "app", expectedOutput: []string{"lnd-2", "khatru", "hub-2", "app-2", "app-3"}},
		{name: "relay behind a hostile one - should be used", present: crowd(t, hidden, deploymentJSON("a21-demo", "strfry", "strfry", "x:1"), manyJSON("lnd", "lnd", ""), walletJSON(RelayURL("bad")), manyJSON("app", "app", "alby-hub")), app: "app"},
		{name: "app that is not there - should name nothing, because its parts are not known", present: crowded(t), app: "app-9"},
		{name: "no app named - should name nothing", present: crowded(t)},
		{name: "name of another part - should name nothing", present: crowded(t), app: "lnd"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var output []string
			for _, m := range tc.present {
				if tc.present.notUsedBy(tc.app)[m.name] {
					output = append(output, m.name)
				}
			}
			assert.Equal(t, tc.expectedOutput, output)
		})
	}
}

func TestCheckAddition_Crowd(t *testing.T) {
	stopped := func(ms members, name string) members {
		for i := range ms {
			ms[i].stopped = ms[i].stopped || ms[i].name == name
		}
		return ms
	}
	for _, tc := range []struct {
		name          string
		present       members
		opts          AddOptions
		expectedUses  string
		expectedError string
	}{
		{name: "third wallet on the second node - should use that", present: crowded(t), opts: AddOptions{Part: "alby-hub", Name: "hub-3", Node: " lnd-2 "}, expectedUses: "lnd-2"},
		{name: "third wallet without a node - should ask which", present: crowded(t), opts: AddOptions{Part: "alby-hub", Name: "hub-3"}, expectedError: "invalid parts: a21-demo has several parts that hub-3 can use; name one with --node (one of lnd, lnd-2)"},
		{name: "another node - should need no choice", present: crowded(t), opts: AddOptions{Part: "lnd", Name: "lnd-3"}},
		{name: "name in use by a part of another kind - should refuse", present: crowded(t), opts: AddOptions{Part: "lnd", Name: "hub-2"}, expectedError: "invalid parts: hub-2 is already in a21-demo; choose another name with --name, or remove it first if an interrupted command left it half set up"},
		{name: "name of another kind of part - should refuse", present: crowded(t), opts: AddOptions{Part: "lnd", Name: "zap"}, expectedError: `invalid parts: name "zap" is taken by area21`},
		{name: "stopped node of another wallet - should not matter", present: stopped(crowded(t), "lnd"), opts: AddOptions{Part: "alby-hub", Name: "hub-3", Node: "lnd-2"}, expectedUses: "lnd-2"},
		{name: "its own node stopped - should ask to start it", present: stopped(crowded(t), "lnd-2"), opts: AddOptions{Part: "alby-hub", Name: "hub-3", Node: "lnd-2"}, expectedError: "part is stopped: cannot add hub-3 while lnd-2 in a21-demo is stopped; start it first"},
		{name: "node gone under its wallet, another there - should refuse to come back under that name", present: crowd(t, deploymentJSON("a21-demo", "bitcoind", "", "x:1"), manyJSON("lnd", "lnd", ""), manyJSON("hub-2", "alby-hub", "lnd-2")), opts: AddOptions{Part: "lnd", Name: "lnd-2"}, expectedError: "invalid parts: hub-2 in a21-demo still depend on the lnd-2 that was removed and cannot use a new one; remove them first"},
		{name: "zap service on the second node - should use that", present: crowded(t), opts: AddOptions{Part: "zap", Node: "lnd-2"}, expectedUses: "lnd-2"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			part, err := findPart(tc.opts.Part)
			require.NoError(t, err)
			var used member
			if part, err = part.called(tc.opts.Name); err == nil {
				err = checkAddition("a21-demo", tc.present, part, false)
			}
			if err == nil {
				used, err = chooseUsed("a21-demo", tc.present, part, tc.opts)
			}
			if tc.expectedError != "" {
				require.EqualError(t, err, tc.expectedError)
			} else {
				require.NoError(t, err)
			}
			assert.Equal(t, tc.expectedUses, used.name)
		})
	}
}

func TestPartReleases_OwnNameOnly(t *testing.T) {
	for role, component := range map[Role]string{RoleWalletNode: "lnd", RoleWallet: "alby-hub", RoleApp: "app"} {
		releases, secrets := partReleases(role, "second")
		assert.Equal(t, []string{"second"}, releases, component)
		for _, secret := range secrets {
			assert.True(t, strings.HasPrefix(secret, "second-"), secret)
		}
	}
}

func TestAlbyHubClient_ConnectOne(t *testing.T) {
	for _, tc := range []struct {
		name           string
		refuse         string
		expectedOutput string
		expectedCalls  []string
		expectedError  string
	}{
		{name: "hub that runs - should unlock it and make one connection", expectedOutput: "nostr+walletconnect://two", expectedCalls: []string{"/api/unlock", "/api/apps Bearer t area21-app-2"}},
		{name: "wrong password - should make none", refuse: "/api/unlock", expectedCalls: []string{"/api/unlock"}, expectedError: "alby-hub /api/unlock status 401: no"},
		{name: "hub refuses the connection - should say so", refuse: "/api/apps", expectedCalls: []string{"/api/unlock", "/api/apps Bearer t area21-app-2"}, expectedError: "alby-hub /api/apps status 401: no"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls []string
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var body map[string]any
				_ = json.NewDecoder(r.Body).Decode(&body)
				call := r.URL.Path
				if call == "/api/apps" {
					call += " " + r.Header.Get("Authorization") + " " + body["name"].(string)
				}
				calls = append(calls, call)
				if r.URL.Path == tc.refuse {
					http.Error(w, "no", http.StatusUnauthorized)
					return
				}
				_, _ = w.Write([]byte(`{"token":"t","pairingUri":"nostr+walletconnect://two"}`))
			}))
			defer srv.Close()
			hub := &albyHubClient{baseURL: srv.URL, password: "p", http: srv.Client(), limit: time.Minute}
			output, err := hub.connectOne(context.Background(), appConnection("app-2"))
			if tc.expectedError != "" {
				require.EqualError(t, err, tc.expectedError)
			} else {
				require.NoError(t, err)
			}
			assert.Equal(t, tc.expectedOutput, output)
			assert.Equal(t, tc.expectedCalls, calls)
		})
	}
}

type secretRunner struct {
	execRunnerStub
	patched  []string
	patchErr error
}

func (r *secretRunner) RunInput(_ context.Context, input []byte, _ string, args ...string) ([]byte, error) {
	r.patched = append(r.patched, strings.Join(args, " ")+" < "+string(input))
	return nil, r.patchErr
}

func TestManager_WalletConnection(t *testing.T) {
	asked := ""
	walletDeployers["granting"] = walletDeployer{grant: func(_ context.Context, _ *Manager, _, _, name string, grant walletGrant) (string, error) {
		asked = name + " for " + grant.name
		if grant.name == "refused" {
			return "", errors.New("no")
		}
		return "uri", nil
	}}
	t.Cleanup(func() { delete(walletDeployers, "granting") })
	for _, tc := range []struct {
		name            string
		app             string
		patchErr        error
		expectedOutput  string
		expectedAsked   string
		expectedPatched []string
		expectedError   string
	}{
		{name: "app without a connection - should ask its wallet and keep it out of the arguments", app: "app-2", expectedOutput: "uri", expectedAsked: "hub-2 for app-2", expectedPatched: []string{`--kubeconfig /tmp/kc.yaml -n a21-demo patch secret hub-2-connections --type=merge --patch-file=/dev/stdin < {"data":{"app-2":"dXJp"}}`}},
		{name: "wallet refuses - should keep nothing", app: "refused", expectedAsked: "hub-2 for refused", expectedError: "ask hub-2 for a connection for refused: no"},
		{name: "connection cannot be kept - should not hand it out", app: "app-2", patchErr: errors.New("boom"), expectedAsked: "hub-2 for app-2", expectedPatched: []string{`--kubeconfig /tmp/kc.yaml -n a21-demo patch secret hub-2-connections --type=merge --patch-file=/dev/stdin < {"data":{"app-2":"dXJp"}}`}, expectedError: "keep the connection of app-2: boom"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			asked = ""
			runner := &secretRunner{patchErr: tc.patchErr}
			output, err := NewManager(runner, Options{}).walletConnection(context.Background(), "/tmp/kc.yaml", "a21-demo", tc.app, member{name: "hub-2", component: "granting"})
			if tc.expectedError != "" {
				require.EqualError(t, err, tc.expectedError)
			} else {
				require.NoError(t, err)
			}
			assert.Equal(t, []any{tc.expectedOutput, tc.expectedAsked, tc.expectedPatched}, []any{output, asked, runner.patched})
		})
	}
}

func TestWatcher_ReadConnections_Crowd(t *testing.T) {
	wallet := nostr.Generate().Public().Hex()
	keys, data := map[string]string{}, map[string]string{}
	for _, grant := range []string{"payer", "app", "app-2"} {
		key := nostr.Generate()
		keys[grant] = key.Public().Hex()
		data[grant] = base64.StdEncoding.EncodeToString([]byte(fmt.Sprintf("nostr+walletconnect://%s?relay=%s&secret=%s", wallet, RelayURL("khatru"), key.Hex())))
	}
	secret, err := json.Marshal(map[string]any{"data": data})
	require.NoError(t, err)
	for _, tc := range []struct {
		name          string
		about         string
		expectedKnown bool
	}{
		{name: "app that uses this wallet - should be known by its connection", about: "app-2", expectedKnown: true},
		{name: "app that uses another wallet with a connection of the same name - should not be known here", about: "app"},
		{name: "connection that no app holds - should be nobody's", about: "payer"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			board := lights.NewBoard(time.Now(), 0)
			board.Focus(tc.about)
			w := &watcher{
				m: NewManager(&watchRunner{replies: map[string]string{"get secret hub-2-connections": string(secret)}}, Options{}), ns: "a21-demo", board: board,
				keys: map[string]nwc.Connection{}, sealed: map[string][]sealedMessage{},
			}
			w.readConnections(context.Background(), context.Background(), "hub-2", crowded(t))
			assert.Equal(t, 0, board.Count(lights.Blind))
			assert.Equal(t, tc.expectedKnown, board.Knows())
			for _, key := range keys {
				assert.Contains(t, w.keys, key)
			}
		})
	}
}

func TestWatcher_Nodes_Crowd(t *testing.T) {
	var output []string
	for name := range (&watcher{}).nodes(crowded(t)) {
		output = append(output, name)
	}
	assert.ElementsMatch(t, []string{"cln-alice", "cln-bob", "lnd", "lnd-2"}, output)
}

func TestWatcher_Nodes_Swapped(t *testing.T) {
	var output []string
	for name := range (&watcher{}).nodes(members{{name: lndShopNode, component: lndNode, role: RoleShopNode}, {name: clnWalletNode, component: clnNode, role: RoleWalletNode}}) {
		output = append(output, name)
	}
	assert.ElementsMatch(t, []string{"lnd-shop", "cln-wallet"}, output)
}

func TestCharts_NameOfTheirOwn(t *testing.T) {
	for _, tc := range []struct {
		chart         string
		old           string
		args          []string
		expectedName  string
		expectedUses  string
		expectedInEnv string
	}{
		{chart: "alby-hub", old: "alby-hub", args: []string{"--set-string", "name=second,node=lnd-2,secretName=second-secrets"}, expectedUses: "lnd-2", expectedInEnv: "lnd-2.example.com:10009"},
		{chart: "app", old: "app", args: []string{"--set-string", "name=second,wallet=hub-2,secretName=second-secrets"}, expectedUses: "hub-2"},
		{chart: "lnd", old: "lnd", args: []string{"--set-string", "nodeName=second,alias=second"}},
		{chart: "app", old: "app", args: []string{"--set-string", "name=on,wallet=null,secretName=on-secrets"}, expectedName: "on", expectedUses: "null"},
		{chart: "alby-hub", old: "alby-hub", args: []string{"--set-string", "name=on,node=no,secretName=on-secrets"}, expectedName: "on", expectedUses: "no"},
		{chart: "lnd", old: "lnd", args: []string{"--set-string", "nodeName=on,alias=on"}, expectedName: "on"},
	} {
		tc.expectedName = cmp.Or(tc.expectedName, "second")
		t.Run(tc.chart+" called "+tc.expectedName+" beside another - should share no name, claim or secret with it", func(t *testing.T) {
			rendered := renderChart(t, tc.chart, tc.args...)
			dec := yaml.NewDecoder(strings.NewReader(rendered))
			kinds := 0
			for {
				var object struct {
					Kind     string
					Metadata struct{ Name string }
					Spec     struct {
						Selector yaml.Node
						Template struct {
							Metadata struct{ Labels map[string]string }
							Spec     struct {
								Volumes []struct {
									Claim struct {
										ClaimName string `yaml:"claimName"`
									} `yaml:"persistentVolumeClaim"`
									Secret struct {
										SecretName string `yaml:"secretName"`
									}
								}
							}
						}
					}
				}
				if dec.Decode(&object) != nil {
					break
				}
				if object.Kind == "" {
					continue
				}
				kinds++
				assert.True(t, strings.HasPrefix(object.Metadata.Name, tc.expectedName), object.Kind+" "+object.Metadata.Name)
				if object.Kind != "Deployment" {
					continue
				}
				labels := object.Spec.Template.Metadata.Labels
				assert.Equal(t, []string{tc.expectedName, tc.old, tc.expectedUses}, []string{labels["app.kubernetes.io/name"], labels[componentLabel], labels[usesLabel]})
				for _, volume := range object.Spec.Template.Spec.Volumes {
					assert.True(t, strings.HasPrefix(volume.Secret.SecretName+volume.Claim.ClaimName, tc.expectedName+"-"), volume)
				}
			}
			assert.GreaterOrEqual(t, kinds, 2)
			assert.NotContains(t, rendered, "app.kubernetes.io/name: "+tc.old+"\n")
			assert.Contains(t, rendered, tc.expectedInEnv)
		})
	}
}

func TestLNDChart_PeerThatReadsAsNothing(t *testing.T) {
	assert.Contains(t, renderChart(t, "lnd", "--set-string", "bitcoind.peers={bitcoind,null}"), "-addnode=null:18444")
}

func TestZapChart_NamesItsNode(t *testing.T) {
	assert.Contains(t, renderChart(t, "zap", "--set-string", "node=lnd-2"), "area21.dev/uses: \"lnd-2\"\n")
}

func TestManager_Watch_WalletOfTheAppIsRemoved(t *testing.T) {
	t.Parallel()
	w := newWatchWorld(t)
	w.about = "app"
	all := strings.Replace(w.runner.replies["get deployments"], `{"items":[`, `{"items":[`+manyJSON("app", "app", "alby-hub")+",", 1)
	w.runner.set("get deployments", all)
	w.startReady(t)
	loses := func(id string) {
		w.log <- fmt.Sprintf(`{"time":%q,"msg":"message","from":"client","type":"EVENT","id":%q,"kind":23194,"author":%q,"did":"dropped"}`, stamp(), id, w.client.Client.Hex())
	}
	loses("1111111111")
	w.lights(t, 1)
	w.runner.set("get deployments", strings.Replace(all, walletJSON(RelayURL("bad"))+",", "", 1))
	w.lights(t, 2)
	loses("2222222222")
	assert.Equal(t, []string{"watch request 11111111 was lost", "watch alby-hub is gone", "watch request 22222222 was lost"}, w.lights(t, 3)[:3])
	w.stop()
	require.NoError(t, w.end(t))
	for _, l := range w.found {
		assert.False(t, l.Aside, l.What)
	}
	assert.Equal(t, []int{len(w.found), 0}, []int{w.summary.Watch, w.summary.Blinds})
	assert.True(t, w.summary.Known)
}

func TestManager_Watch_TroubleBeforeTheAppIsThere(t *testing.T) {
	t.Parallel()
	w := newWatchWorld(t)
	w.about = "app"
	without := w.runner.replies["get deployments"]
	w.startReady(t)
	w.log <- fmt.Sprintf(`{"time":%q,"msg":"message","from":"client","type":"EVENT","id":"1111111111","kind":23194,"author":"ffffffffffff","did":"dropped"}`, stamp())
	w.lights(t, 1)
	w.runner.set("get deployments", strings.Replace(without, `{"items":[`, `{"items":[`+manyJSON("app", "app", "alby-hub")+",", 1))
	w.log <- fmt.Sprintf(`{"time":%q,"msg":"message","from":"client","type":"EVENT","id":"2222222222","kind":23194,"author":%q,"did":"dropped"}`, stamp(), w.client.Client.Hex())
	w.lights(t, 2)
	time.Sleep(2 * watchEvery)
	w.stop()
	require.NoError(t, w.end(t))
	unmarked := 0
	for _, l := range w.found {
		if !l.Aside && strings.Contains(l.What, "11111111") {
			unmarked++
		}
	}
	assert.Equal(t, []int{1, unmarked}, []int{unmarked, w.summary.Unmarked})
}

func TestManager_Watch_StepMetSomebody(t *testing.T) {
	for _, tc := range []struct {
		name           string
		about          string
		beside         string
		message        string
		expectedActed  map[string][]int
		expectedMissed map[string][]int
	}{
		{name: "message of the app itself - should have acted", about: "app", expectedActed: map[string][]int{"bad": {3}}},
		{name: "message of nobody - should have acted, because only the app is there", about: "app", message: "REQ", expectedActed: map[string][]int{"bad": {3}}},
		{name: "message of nobody on a relay of another wallet too - should not be sure", about: "app", message: "REQ", beside: "bad", expectedActed: map[string][]int{}, expectedMissed: map[string][]int{"bad": {3}}},
		{name: "message of nobody, and the other wallet is elsewhere - should have acted", about: "app", message: "REQ", beside: "strfry", expectedActed: map[string][]int{"bad": {3}}},
		{name: "message of a neighbour - should miss the app", about: "app-2", expectedActed: map[string][]int{}, expectedMissed: map[string][]int{"bad": {3}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			w := newWatchWorld(t)
			w.about = tc.about
			there := manyJSON("app", "app", "alby-hub") + ","
			if tc.beside != "" {
				there += strings.Replace(manyJSON("hub-2", "alby-hub", "lnd-2"), `"env":[]`, `"env":[{"name":"RELAY","value":"`+RelayURL(tc.beside)+`"}]`, 1) + ","
			}
			about := `"type":"` + tc.message + `"`
			if tc.message == "" {
				there += manyJSON("app-2", "app", "alby-hub") + ","
				other := base64.StdEncoding.EncodeToString([]byte(fmt.Sprintf("nostr+walletconnect://%s?relay=%s&secret=%s", w.client.Wallet.Hex(), RelayURL("bad"), nostr.Generate().Hex())))
				w.runner.set("get secret", strings.Replace(w.runner.replies["get secret"], `{"data":{`, `{"data":{"app-2":"`+other+`",`, 1))
				about = `"type":"EVENT","id":"1111111111","kind":23194,"author":"` + w.client.Client.Hex() + `"`
			}
			w.runner.set("get deployments", strings.Replace(w.runner.replies["get deployments"], `{"items":[`, `{"items":[`+there, 1))
			w.startReady(t)
			w.log <- fmt.Sprintf(`{"time":%q,"msg":"message","from":"client",%s,"did":"dropped","step":3}`, stamp(), about)
			w.lights(t, 1)
			w.stop()
			require.NoError(t, w.end(t))
			assert.Equal(t, []map[string][]int{tc.expectedActed, tc.expectedMissed}, []map[string][]int{w.summary.Acted, w.summary.Missed})
		})
	}
}

func TestParseTestCases_Neighbours(t *testing.T) {
	const file = "parts: {chain: bitcoind, shop-node: cln, wallet-node: lnd, relay: strfry}\nfor: 1m\ncases:\n  - name: a - should b\n    expected: {paid: 1, believed-paid: 1, worst-light: none}\n    app: [{pay: 21}]\n"
	const inCase = `invalid test file: case 1 ("a - should b"): `
	const both = "    add:\n      - {part: alby-hub}\n      - {part: lnd, name: lnd-2}\n      - {part: alby-hub, name: hub-2, node: lnd-2}\n"
	for _, tc := range []struct {
		name          string
		input         string
		expectedAdds  []string
		expectedBuys  int
		expectedError string
	}{
		{name: "neighbour with a node, wallet and app of its own - should count only what the app under test buys", input: file + "    wallet: alby-hub\n" + both + "      - {part: app, name: app-2, wallet: hub-2, steps: [{pay: 7, times: 5}]}\n", expectedAdds: []string{" on ", "lnd-2 on ", "hub-2 on lnd-2", "app-2 on hub-2"}, expectedBuys: 1},
		{name: "several wallets and none named for the app - should ask which one", input: file + "    add:\n      - {part: alby-hub}\n      - {part: alby-hub, name: hub-2}\n", expectedError: inCase + "app: invalid parts: the lab of this case has several parts that app can use; name one with --wallet (one of alby-hub, hub-2)"},
		{name: "several nodes and none named for a wallet - should ask which one", input: file + "    add:\n      - {part: lnd, name: lnd-2}\n      - {part: alby-hub}\n", expectedError: inCase + "add alby-hub: invalid parts: the lab of this case has several parts that alby-hub can use; name one with --node (one of lnd, lnd-2)"},
		{name: "neighbour without a name - should point to the place of the app under test", input: file + "    add: [{part: alby-hub}, {part: app, steps: [{pay: 7}]}]\n", expectedError: inCase + "add app: the app under test has a place of its own in the case: app; give another app a name"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cases, err := ParseTestCases([]byte(tc.input))
			if tc.expectedError != "" {
				require.EqualError(t, err, tc.expectedError)
				assert.Empty(t, cases)
				return
			}
			require.NoError(t, err)
			var adds []string
			for _, add := range cases[0].Add {
				adds = append(adds, add.Name+" on "+add.Node+add.Wallet)
			}
			assert.Equal(t, tc.expectedAdds, adds)
			assert.Equal(t, tc.expectedBuys, cases[0].buys)
			assert.Equal(t, "alby-hub", cases[0].App.Wallet)
		})
	}
}

func TestManager_Add_SecondOfAKind(t *testing.T) {
	useTempCache(t)
	hub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"token":"t","running":true,"pairingUri":"nostr+walletconnect://x"}`))
	}))
	defer hub.Close()
	manifest := versions.Manifest{Components: map[string]versions.Component{"coredns": {Repository: "coredns/coredns", Tag: "1"}}}
	for _, name := range PartNames() {
		manifest.Components[name] = versions.Component{Repository: name, Tag: "1"}
	}
	replies := map[string]string{"lncli --network=regtest bakemacaroon " + strings.Join(albyHubPermissions, " "): "0201"}
	for call, reply := range lightningReplies {
		replies[call] = reply
	}
	base := []string{
		deploymentJSON("a21-demo", "bitcoind", "", "bitcoin/bitcoin:28.1"), deploymentJSON("a21-demo", "cln-alice", "", "x:1"),
		deploymentJSON("a21-demo", "strfry", "strfry", "x:1"), manyJSON("lnd", "lnd", ""),
	}
	for _, tc := range []struct {
		name         string
		present      []string
		opts         AddOptions
		expectedHelm []string
		expectedArgs []string
		expectedNode string
	}{
		{name: "second node - should set up that one and not the first", present: base, opts: AddOptions{Part: "lnd", Name: "lnd-2"}, expectedHelm: []string{"uninstall lnd-2", "install lnd-2"}, expectedArgs: []string{"nodeName=lnd-2", "alias=lnd-2"}, expectedNode: "lnd-2"},
		{name: "second wallet on the second node - should take its rights there", present: append(base, manyJSON("lnd-2", "lnd", ""), walletJSON(RelayURL("strfry"))), opts: AddOptions{Part: "alby-hub", Name: "hub-2", Node: "lnd-2"}, expectedHelm: []string{"uninstall hub-2", "install hub-2"}, expectedArgs: []string{"name=hub-2", "node=lnd-2", "secretName=hub-2-secrets"}, expectedNode: "lnd-2"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			runner := &labRunner{execRunnerStub: execRunnerStub{replies: replies}, deployments: deploymentList(tc.present...)}
			tc.opts.Manifest, tc.opts.ChartsFS = manifest, fstest.MapFS{}
			m := NewManager(runner, Options{Kubeconfig: membersKC})
			reached := ""
			m.reach = func(_ context.Context, _, _, part string, _ int) (string, func(), error) {
				reached = part
				return hub.URL, func() {}, nil
			}
			output, err := m.Add(context.Background(), "a21-demo", tc.opts)
			require.NoError(t, err)
			assert.Equal(t, tc.opts.Name, output.Parts.String())
			assert.Equal(t, tc.expectedHelm, runner.helm)
			for _, arg := range tc.expectedArgs {
				assert.Contains(t, strings.Fields(runner.installArgs), arg)
			}
			asked := map[string]bool{}
			for _, call := range append(runner.kubectl, runner.calls...) {
				if _, rest, ok := strings.Cut(call, "deploy/lnd"); ok {
					node, _, _ := strings.Cut("lnd"+rest, " ")
					asked[node] = true
				}
			}
			assert.Equal(t, map[string]bool{tc.expectedNode: true}, asked)
			if tc.opts.Part == "alby-hub" {
				assert.Equal(t, "hub-2", reached)
			}
		})
	}
}

func TestManager_Watch_OneAppAmongSeveral(t *testing.T) {
	for _, tc := range []struct {
		name           string
		about          string
		expectedAside  bool
		expectedDanger int
	}{
		{name: "trouble of a neighbour - should be aside", about: "app-2", expectedAside: true},
		{name: "trouble of the app itself - should count", about: "app", expectedDanger: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			w := newWatchWorld(t)
			w.about = tc.about
			other := base64.StdEncoding.EncodeToString([]byte(fmt.Sprintf("nostr+walletconnect://%s?relay=%s&secret=%s", w.client.Wallet.Hex(), RelayURL("bad"), nostr.Generate().Hex())))
			w.runner.set("get secret", strings.Replace(w.runner.replies["get secret"], `{"data":{`, `{"data":{"app-2":"`+other+`",`, 1))
			w.runner.set("get deployments", strings.Replace(w.runner.replies["get deployments"], `{"items":[`, `{"items":[`+manyJSON("app", "app", "alby-hub")+","+manyJSON("app-2", "app", "alby-hub")+",", 1))
			w.runner.set("listinvoices", `{"invoices":[{"bolt11":"lnbc1","payment_hash":"`+paidHash+`","amount_msat":501000,"status":"unpaid"}]}`)
			w.startReady(t)
			request := w.request(t, "pay_invoice", map[string]any{"invoice": "lnbc1"})
			w.relay.publish(request)
			w.relay.publish(w.answer(t, request, `{"result_type":"pay_invoice","result":{"preimage":"00"}}`))
			assert.Equal(t, []string{"danger the wallet told the app that the invoice is paid, and it is not"}, w.lights(t, 1))
			w.stop()
			require.NoError(t, w.end(t))
			assert.Equal(t, tc.expectedAside, w.found[0].Aside)
			assert.Equal(t, tc.expectedDanger, w.summary.Danger)
			assert.True(t, w.summary.Known)
		})
	}
}

func TestWatcher_ReadLab_TellsWhatTheAppDoesNotUse(t *testing.T) {
	world := newWatchWorld(t)
	world.runner.set("get deployments", deploymentList(manyJSON("app", "app", "alby-hub"), manyJSON("app-2", "app", "hub-2"), walletJSON(RelayURL("strfry")), manyJSON("hub-2", "alby-hub", "lnd")))
	board := lights.NewBoard(time.Now(), 0)
	board.Focus("app")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	w := &watcher{
		m: world.manager, kc: membersKC, ns: "a21-demo", opts: WatchOptions{App: "app"}, board: board, ready: make(chan struct{}), keys: map[string]nwc.Connection{},
		sealed: map[string][]sealedMessage{}, running: map[string]context.CancelFunc{}, starting: map[string]bool{},
	}
	require.NoError(t, w.readLab(ctx))
	aside := map[string]bool{}
	for _, part := range []string{"hub-2", "alby-hub"} {
		board.Blind("x of "+part, part, "gone", time.Now())
	}
	for _, l := range board.Look(time.Now()) {
		aside[l.What] = l.Aside
	}
	assert.Equal(t, []bool{true, false}, []bool{aside["a21 cannot see x of hub-2"], aside["a21 cannot see x of alby-hub"]})
}
