package lab

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"fiatjaf.com/nostr"
	"github.com/gorilla/websocket"
	"github.com/gugabfigueiredo/area21/internal/lights"
	"github.com/gugabfigueiredo/area21/internal/nostrwire"
	"github.com/gugabfigueiredo/area21/internal/nwc"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	watchPatient = 10 * time.Second
	paidHash     = "d33a8dd4f6e4a904663647abbe16f8c78979d59693877aff04d28bc2cef520a9"
)

func TestManager_Watch(t *testing.T) {
	t.Parallel()
	w := newWatchWorld(t)
	w.startReady(t)
	request := w.request(t, "pay_invoice", map[string]any{"invoice": "lnbc1"})
	answer := w.answer(t, request, `{"result_type":"pay_invoice","result":{"preimage":"00"}}`)
	w.relay.publish(request)
	w.relay.publish(answer)
	w.log <- fmt.Sprintf(`{"time":%q,"msg":"message","from":"client","type":"EVENT","id":%q,"kind":23194,"author":%q,"to":[%q],"did":"passed"}`, stamp(), request.ID.Hex(), request.PubKey.Hex(), answer.PubKey.Hex())
	w.log <- fmt.Sprintf(`{"time":%q,"msg":"message","from":"relay","type":"EVENT","id":%q,"kind":23195,"author":%q,"to":[%q],"answers":%q,"step":3,"did":"dropped"}`, stamp(), answer.ID.Hex(), answer.PubKey.Hex(), request.PubKey.Hex(), request.ID.Hex())
	w.runner.set("listinvoices", `{"invoices":[{"bolt11":"lnbc1","payment_hash":"`+paidHash+`","amount_msat":501000,"status":"paid"}]}`)

	assert.Equal(t, []string{"watch answer " + answer.ID.Hex()[:8] + " was lost", "danger the invoice is paid, and the app was not told"}, w.lights(t, 2))
	assert.Equal(t, `the app with the connection "app" of alby-hub, invoice d33a8dd4, 501 sat`, w.found[1].Who)

	w.runner.set("get namespace ", `{"metadata":{"labels":{"app.kubernetes.io/managed-by":"area21"}},"status":{"phase":"Terminating"}}`)
	require.EqualError(t, w.end(t), "the watch ends here: a21-demo is being deleted")
	assert.False(t, w.summary.Until.IsZero())
	assert.Greater(t, time.Since(w.summary.Until), watchEvery/2, "no node was asked in the last round")
	w.summary.Until = time.Time{}
	assert.Equal(t, WatchSummary{Requests: 1, Watch: 1, Danger: 1, Open: 1, Acted: map[string][]int{"bad": {3}}, Seen: map[string]bool{request.ID.Hex(): true}, Waiting: map[string]bool{paidHash: true}, Paid: map[string]bool{paidHash: true}}, w.summary)
}

func TestManager_Watch_NothingWrong(t *testing.T) {
	t.Parallel()
	w := newWatchWorld(t)
	w.relay.publish(w.old(t))
	w.startReady(t)
	request := w.request(t, "pay_invoice", map[string]any{"invoice": "lnbc1"})
	w.relay.publish(request)
	w.relay.publish(w.answer(t, request, `{"result_type":"pay_invoice","error":{"code":"QUOTA_EXCEEDED","message":"no"}}`))
	time.Sleep(3 * watchEvery)
	w.stop()
	require.NoError(t, w.end(t))
	assert.Empty(t, w.found)
	w.summary.Until = time.Time{}
	assert.Equal(t, WatchSummary{Requests: 1, Acted: map[string][]int{}, Seen: map[string]bool{request.ID.Hex(): true}, Waiting: map[string]bool{}, Paid: map[string]bool{}}, w.summary)
}

func TestManager_Watch_Restarted(t *testing.T) {
	t.Parallel()
	w := newWatchWorld(t)
	w.startReady(t)
	w.runner.set("get pods", strings.Replace(w.runner.replies["get pods"], `"uid":"lnd"`, `"uid":"another"`, 1))
	assert.Equal(t, []string{"watch lnd was replaced by a new one"}, w.lights(t, 1))
	w.stop()
	require.NoError(t, w.end(t))
	assert.Equal(t, []string{"lnd"}, w.summary.Restarted)
}

func TestManager_Watch_Ready(t *testing.T) {
	t.Parallel()
	w := newWatchWorld(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	called := 0
	_, err := w.manager.Watch(ctx, "a21-demo", WatchOptions{Report: func(Light) {}, Ready: func() {
		called++
		cancel()
	}})
	require.NoError(t, err)
	assert.Equal(t, 1, called)
	assert.Empty(t, w.ready)
}

func TestManager_Watch_CannotSee(t *testing.T) {
	for _, tc := range []struct {
		name             string
		change           func(w *watchWorld)
		expectedWhat     string
		expectedEvidence string
	}{
		{name: "node does not answer - should say so", change: func(w *watchWorld) { w.runner.set("listpayments", "") }, expectedWhat: "a21 cannot see the payments at lnd", expectedEvidence: "lnd listpayments: refused"},
		{name: "node answers nonsense - should say so", change: func(w *watchWorld) { w.runner.set("listinvoices", "hello") }, expectedWhat: "a21 cannot see the payments at cln-alice", expectedEvidence: "decode cln-alice listinvoices: invalid character 'h' looking for beginning of value"},
		{name: "node gives no start time - should say so", change: func(w *watchWorld) {
			w.runner.set("listpayments", `{"payments":[{"value_msat":"1","creation_time_ns":"x"}]}`)
		}, expectedWhat: "a21 cannot see the payments at lnd", expectedEvidence: `decode lnd listpayments: start time "x"`},
		{name: "node gives no amount - should say so", change: func(w *watchWorld) {
			w.runner.set("listpayments", `{"payments":[{"value_msat":"","creation_time_ns":"1"}]}`)
		}, expectedWhat: "a21 cannot see the payments at lnd", expectedEvidence: `decode lnd listpayments: value ""`},
		{name: "connections cannot be read - should say so", change: func(w *watchWorld) { w.runner.set("get secret", "") }, expectedWhat: "a21 cannot see the connections of alby-hub", expectedEvidence: "refused"},
		{name: "connection that is not valid - should name it and not show it", change: func(w *watchWorld) { w.runner.set("get secret", `{"data":{"app":"c2VjcmV0"}}`) }, expectedWhat: "a21 cannot see the connections of alby-hub", expectedEvidence: "the connection app is not valid"},
		{name: "pods cannot be listed - should say so", change: func(w *watchWorld) { w.runner.set("get pods", "") }, expectedWhat: "a21 cannot see the state of the parts", expectedEvidence: "list the pods of a21-demo: refused"},
		{name: "relay hides them from strangers - should say so", change: func(w *watchWorld) { w.relay.set("restricted: not for you", false) }, expectedWhat: "a21 cannot see the messages on strfry", expectedEvidence: "the relay does not show them to a stranger: restricted: not for you"},
		{name: "relay refuses the login of a stranger - should say so", change: func(w *watchWorld) { w.relay.set("no strangers", true) }, expectedWhat: "a21 cannot see the messages on strfry", expectedEvidence: "the relay refuses the login of a stranger: no strangers"},
		{name: "relay asks for a login again after it accepted one - should not wait for ever", change: func(w *watchWorld) { w.relay.set("", true); w.relay.never = true }, expectedWhat: "a21 cannot see the messages on strfry", expectedEvidence: "the relay does not show them to a stranger: auth-required: log in"},
		{name: "log cannot be read - should say so", change: func(w *watchWorld) { w.logError = errors.New("no such pod") }, expectedWhat: "a21 cannot see the log of bad", expectedEvidence: "no such pod"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			w := newWatchWorld(t)
			tc.change(w)
			w.start(t)
			w.lights(t, 1)
			w.stop()
			require.NoError(t, w.end(t))
			assert.Equal(t, []Light{{Level: lights.Blind, At: w.found[0].At, What: tc.expectedWhat, Evidence: []string{tc.expectedEvidence}, Next: "what goes wrong there stays dark until a21 can see it again"}}, w.found)
		})
	}
}

func TestManager_Watch_WalletLies(t *testing.T) {
	t.Parallel()
	w := newWatchWorld(t)
	w.runner.set("listinvoices", `{"invoices":[{"bolt11":"lnbc1","payment_hash":"`+paidHash+`","amount_msat":501000,"status":"unpaid"}]}`)
	w.startReady(t)
	request := w.request(t, "pay_invoice", map[string]any{"invoice": "lnbc1"})
	w.relay.publish(request)
	w.relay.publish(w.answer(t, request, `{"result_type":"pay_invoice","result":{"preimage":"00"}}`))
	assert.Equal(t, []string{"danger the wallet told the app that the invoice is paid, and it is not"}, w.lights(t, 1))
}

func TestManager_Watch_LogReadTwice(t *testing.T) {
	t.Parallel()
	w := newWatchWorld(t)
	w.runner.set("listinvoices", `{"invoices":[{"bolt11":"lnbc1","payment_hash":"`+paidHash+`","amount_msat":501000,"status":"unpaid"}]}`)
	w.startReady(t)
	held, question := w.request(t, "pay_invoice", map[string]any{"invoice": "lnbc1"}), w.request(t, "lookup_invoice", map[string]any{"payment_hash": paidHash})
	line := func(did string) string {
		return fmt.Sprintf(`{"time":%q,"msg":"message","from":"client","type":"EVENT","id":%q,"kind":23194,"author":%q,"did":%q}`, stamp(), held.ID.Hex(), held.PubKey.Hex(), did)
	}
	first := line("held back")
	w.log <- first
	w.log <- first
	w.log <- line("delayed")
	w.relay.publish(question)
	w.relay.publish(w.answer(t, question, `{"result_type":"lookup_invoice","error":{"code":"NOT_FOUND"}}`))
	time.Sleep(2 * watchEvery)
	assert.Equal(t, []string{"watch request " + held.ID.Hex()[:8] + " is held back"}, w.lights(t, 1))
}

func TestManager_Watch_RelayWithLogin(t *testing.T) {
	t.Parallel()
	w := newWatchWorld(t)
	w.relay.set("", true)
	w.startReady(t)
	w.relay.publish(w.request(t, "get_info", nil))
	assert.Equal(t, []string{"watch get_info " + w.relay.last().ID.Hex()[:8] + " has no answer after 5s"}, w.lights(t, 1))
}

func TestManager_Watch_RelayComesBack(t *testing.T) {
	t.Parallel()
	w := newWatchWorld(t)
	w.startReady(t)
	w.relay.hangUp()
	assert.Equal(t, []string{"blind a21 cannot see the messages on strfry"}, w.lights(t, 1))
	missed := w.request(t, "get_info", nil)
	w.relay.publish(missed)
	assert.Equal(t, []string{"blind a21 cannot see the messages on strfry", "watch get_info " + missed.ID.Hex()[:8] + " has no answer after 5s"}, w.lights(t, 2))
}

func TestManager_Watch_StoredNewestFirst(t *testing.T) {
	t.Parallel()
	w := newWatchWorld(t)
	w.startReady(t)
	made := func(ev nostr.Event, secret nostr.SecretKey, seconds int) nostr.Event {
		ev.CreatedAt += nostr.Timestamp(seconds)
		require.NoError(t, nostrwire.Sign(&ev, secret))
		return ev
	}
	time.Sleep(4 * time.Second)
	refused := made(w.request(t, "pay_invoice", map[string]any{"invoice": "lnbc1"}), w.client.Secret, -3)
	no := made(w.answer(t, refused, `{"result_type":"pay_invoice","error":{"code":"PAYMENT_FAILED"}}`), w.wallet.Secret, -2)
	again := made(w.request(t, "pay_invoice", map[string]any{"invoice": "lnbc1"}), w.client.Secret, -1)
	w.runner.set("listpayments", `{"payments":[{"payment_request":"lnbc1","payment_hash":"`+paidHash+`","value_msat":"501000","status":"IN_FLIGHT","creation_time_ns":"`+fmt.Sprint(again.CreatedAt.Time().UnixNano())+`"}]}`)
	w.relay.store(again, no, refused)
	assert.Equal(t, []string{"blind a21 cannot see the messages on strfry", "watch pay_invoice " + again.ID.Hex()[:8] + " has no answer after 5s"}, w.lights(t, 2))
	assert.Equal(t, "asked at "+again.CreatedAt.Time().Local().Format("15:04:05"), w.found[1].Evidence[0])
	w.stop()
	require.NoError(t, w.end(t))
	assert.Equal(t, []lights.Payment{{Bolt11: "lnbc1", Hash: paidHash, Msat: 501000, State: lights.UnderWay, Started: again.CreatedAt.Time()}}, w.summary.Payments)
}

func TestManager_Watch_HostileRelayStopped(t *testing.T) {
	t.Parallel()
	w := newWatchWorld(t)
	w.startReady(t)
	w.runner.set("get pods", strings.Replace(w.runner.replies["get pods"], "bad-", "gone-", 1))
	w.lights(t, 1)
	close(w.log)
	time.Sleep(3 * time.Second)
	assert.Equal(t, []string{"watch bad is no longer running", "blind a21 cannot see the log of bad"}, w.lights(t, 2))
}

func TestManager_Watch_ConnectionReadLater(t *testing.T) {
	t.Parallel()
	w := newWatchWorld(t)
	connections := w.runner.replies["get secret"]
	w.runner.set("get secret", "")
	w.runner.set("get pods", strings.Replace(w.runner.replies["get pods"], "alby-hub", "gone", 1))
	w.runner.set("listinvoices", `{"invoices":[{"bolt11":"lnbc1","payment_hash":"`+paidHash+`","amount_msat":501000,"status":"unpaid"}]}`)
	w.startReady(t)
	request := w.request(t, "pay_invoice", map[string]any{"invoice": "lnbc1"})
	w.relay.publish(request)
	w.relay.publish(w.answer(t, request, `{"result_type":"pay_invoice","result":{"preimage":"00"}}`))
	time.Sleep(watchEvery)
	w.runner.set("get secret", connections)
	assert.Equal(t, []string{"blind a21 cannot see the connections of alby-hub", "danger the wallet told the app that the invoice is paid, and it is not"}, w.lights(t, 2))
}

func TestEar_Listen_NeverShowsAll(t *testing.T) {
	t.Parallel()
	relay := newWatchRelay(t)
	relay.mute = true
	conn, _, err := websocket.DefaultDialer.Dial(strings.Replace(relay.address, "http", "ws", 1), nil)
	require.NoError(t, err)
	defer conn.Close()
	e := &ear{conn: conn, relay: "strfry", silence: 300 * time.Millisecond}
	require.EqualError(t, e.listen(), "the relay does not say when it has shown everything it had")
}

func TestWatcher_Take_KeepsALimit(t *testing.T) {
	w := &watcher{keys: map[string]nwc.Connection{}, sealed: map[string][]sealedMessage{}, board: lights.NewBoard(time.Now(), 0)}
	key := nostr.Generate().Public()
	for range mostSealed + 5 {
		w.take("strfry", time.Now(), nostr.Event{Kind: lights.KindRequest, PubKey: key})
	}
	assert.Len(t, w.sealed[key.Hex()], mostSealed)
}

func TestPartsNow(t *testing.T) {
	var deployments struct{ Items []k8sDeployment }
	require.NoError(t, json.Unmarshal([]byte(deploymentList(deploymentJSON("a21-demo", "strfry", "strfry", "x:1"))), &deployments))
	var pods struct{ Items []surfacePod }
	require.NoError(t, json.Unmarshal([]byte(`{"items":[{"metadata":{"name":"strfry-58645f7b54-ht7m6","uid":"u1"},"status":{"phase":"Running","podIP":"10.42.0.9","conditions":[{"type":"Ready","status":"True"}],"containerStatuses":[
		{"restartCount":1,"state":{"running":{"startedAt":"2026-12-30T04:00:02Z"}}},{"restartCount":2,"state":{"running":{"startedAt":"2026-12-30T04:00:01Z"}}}]}}]}`), &pods))
	assert.Equal(t, []lights.Part{{Name: "strfry", State: stateRunning, Running: true, Pod: "u1", Restarts: 3, Since: time.Date(2026, 12, 30, 4, 0, 2, 0, time.UTC)}}, partsNow(deployments.Items, pods.Items))
}

func TestManager_NodeTimes(t *testing.T) {
	runner := &watchRunner{replies: map[string]string{
		"listinvoices": `{"invoices":[{"bolt11":"lnbc1","payment_hash":"h1","amount_msat":21000,"status":"paid","paid_at":1798600000},{"bolt11":"lnbc2","payment_hash":"h2","amount_msat":21000,"status":"unpaid"}]}`,
		"listpayments": `{"payments":[{"payment_request":"lnbc1","payment_hash":"h1","value_msat":"21000","status":"SUCCEEDED","creation_time_ns":"1798600000000000001","htlcs":[{"status":"FAILED","resolve_time_ns":"1798600009000000000"},{"status":"SUCCEEDED","resolve_time_ns":"1798600002000000000"},{"status":"SUCCEEDED","resolve_time_ns":"x"}]},{"payment_request":"lnbc2","payment_hash":"h2","value_msat":"5","status":"IN_FLIGHT","creation_time_ns":"1798600000000000001"}]}`,
	}}
	m := NewManager(runner, Options{Kubeconfig: membersKC})
	invoices, err := m.clnInvoices(context.Background(), membersKC, "a21-demo", clnAliceNode)
	require.NoError(t, err)
	assert.Equal(t, lights.Report{Invoices: []lights.Invoice{{Bolt11: "lnbc1", Hash: "h1", Msat: 21000, Paid: true, PaidAt: time.Unix(1798600000, 0)}, {Bolt11: "lnbc2", Hash: "h2", Msat: 21000}}}, invoices)
	payments, err := m.lndPayments(context.Background(), membersKC, "a21-demo", "lnd")
	require.NoError(t, err)
	assert.Equal(t, lights.Report{Payments: []lights.Payment{
		{Bolt11: "lnbc1", Hash: "h1", Msat: 21000, State: lights.Succeeded, Started: time.Unix(1798600000, 1), Ended: time.Unix(1798600002, 0)},
		{Bolt11: "lnbc2", Hash: "h2", Msat: 5, State: lights.UnderWay, Started: time.Unix(1798600000, 1)},
	}}, payments)
}

func TestManager_Watch_ForgedEvent(t *testing.T) {
	t.Parallel()
	w := newWatchWorld(t)
	w.startReady(t)
	forged := w.request(t, "get_info", nil)
	forged.Content += "x"
	w.relay.publish(forged)
	assert.Equal(t, []string{"watch strfry hands out event " + forged.ID.Hex()[:8] + " of kind 23194, whose signature does not fit"}, w.lights(t, 1))
}

func TestManager_Watch_Refusals(t *testing.T) {
	t.Parallel()
	w := newWatchWorld(t)
	_, err := w.manager.Watch(context.Background(), ObservabilityNamespace, WatchOptions{})
	require.EqualError(t, err, "namespace is not managed by area21: a21-observability is the observability stack, not a lab")
	w.runner.set("get namespace ", " ")
	_, err = w.manager.Watch(context.Background(), "a21-demo", WatchOptions{})
	require.EqualError(t, err, "namespace not found: a21-demo")
}

func TestManager_FollowPodLog_Quiet(t *testing.T) {
	bin := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(bin, "kubectl"), []byte("#!/bin/sh\nexec sleep 30\n"), 0o755))
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
	ctx, cancel := context.WithTimeout(context.Background(), watchPatient)
	defer cancel()
	opened := 0
	err := NewManager(nil, Options{Context: "there"}).followPodLog(ctx, "kc", "a21-demo", "bad", time.Now(), func() { opened++; cancel() }, func(string) {})
	require.EqualError(t, err, "signal: killed")
	assert.Equal(t, 1, opened)
	assert.ErrorIs(t, ctx.Err(), context.Canceled)
}

func TestManager_FollowPodLog(t *testing.T) {
	since := time.Date(2026, 12, 30, 3, 45, 51, 6, time.UTC)
	for _, tc := range []struct {
		name          string
		script        string
		expectedLines []string
		expectedError string
	}{
		{name: "log that ends - should give every line and the time it was asked from", script: `echo "$*"; printf 'two\nhalf'`, expectedLines: []string{"--kubeconfig kc --context there -n a21-demo logs -f deploy/bad --since-time=2026-12-30T03:45:51Z", "two"}},
		{name: "kubectl fails - should say why in its words", script: `echo "no such pod" >&2; echo "and more" >&2; exit 1`, expectedError: "no such pod"},
		{name: "kubectl fails without a word - should still fail", script: `exit 3`, expectedError: "exit status 3"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			bin := t.TempDir()
			require.NoError(t, os.WriteFile(filepath.Join(bin, "kubectl"), []byte("#!/bin/sh\n"+tc.script+"\n"), 0o755))
			t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
			var lines []string
			opened := false
			err := NewManager(nil, Options{Context: "there"}).followPodLog(context.Background(), "kc", "a21-demo", "bad", since, func() { opened = true }, func(line string) { lines = append(lines, line) })
			if tc.expectedError != "" {
				require.EqualError(t, err, tc.expectedError)
			} else {
				require.NoError(t, err)
			}
			assert.Equal(t, tc.expectedError == "", opened)
			assert.Equal(t, tc.expectedLines, lines)
		})
	}
}

func TestDecodePassage(t *testing.T) {
	when := time.Date(2026, 12, 30, 3, 45, 51, 610994493, time.UTC)
	line := func(rest string) string { return `{"time":"2026-12-30T03:45:51.610994493Z",` + rest + `}` }
	for _, tc := range []struct {
		name           string
		input          string
		expectedOutput lights.Passage
		expectedOK     bool
	}{
		{name: "answer dropped - should know all of it", input: line(`"msg":"message","from":"relay","type":"EVENT","id":"1","kind":23195,"author":"w","to":["a","b"],"answers":"r","did":"dropped"`), expectedOK: true,
			expectedOutput: lights.Passage{At: when, Relay: "bad", Type: "EVENT", ID: "1", Kind: 23195, Author: "w", To: "a", Answers: "r", Did: "dropped"}},
		{name: "event of a client lost - should keep the reason", input: line(`"msg":"not delivered","from":"client","type":"EVENT","did":"passed","err":"gone"`), expectedOK: true,
			expectedOutput: lights.Passage{At: when, Relay: "bad", FromClient: true, Type: "EVENT", Did: "passed", Undone: "gone"}},
		{name: "no relay behind - should be about no message", input: line(`"msg":"no relay behind this one","err":"refused"`), expectedOK: true, expectedOutput: lights.Passage{At: when, Relay: "bad", Undone: lights.NoRelayBehind}},
		{name: "events not confirmed - should be about no message", input: line(`"msg":"left without an answer to every event"`), expectedOK: true, expectedOutput: lights.Passage{At: when, Relay: "bad", Undone: lights.Unconfirmed}},
		{name: "a client connects - should leave it out", input: line(`"msg":"connected"`)},
		{name: "not JSON - should leave it out", input: "panic: oh no"},
		{name: "no time - should leave it out", input: `{"msg":"message"}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			output, ok := decodePassage("bad", tc.input)
			assert.Equal(t, tc.expectedOK, ok)
			assert.Equal(t, tc.expectedOutput, output)
		})
	}
}

func TestDecodeReply(t *testing.T) {
	for _, tc := range []struct {
		name           string
		input          string
		expectedOutput *lights.Reply
	}{
		{name: "payment refused - should be not paid", input: `{"result_type":"pay_invoice","error":{"code":"INTERNAL","message":"already paid"}}`, expectedOutput: &lights.Reply{Claim: lights.NotPaid, Text: "INTERNAL already paid"}},
		{name: "payment made - should be paid", input: `{"result_type":"pay_invoice","result":{"preimage":"00"}}`, expectedOutput: &lights.Reply{Claim: lights.Paid, Text: "paid"}},
		{name: "lookup finds nothing - should be not paid", input: `{"result_type":"lookup_invoice","error":{"code":"NOT_FOUND"}}`, expectedOutput: &lights.Reply{Claim: lights.NotPaid, Text: "NOT_FOUND"}},
		{name: "lookup fails - should be unclear", input: `{"result_type":"lookup_invoice","error":{"code":"INTERNAL"}}`, expectedOutput: &lights.Reply{Claim: lights.Unclear, Text: "INTERNAL"}},
		{name: "lookup settled - should be paid", input: `{"result_type":"lookup_invoice","result":{"state":"settled"}}`, expectedOutput: &lights.Reply{Claim: lights.Paid, Text: "settled"}},
		{name: "lookup of a wallet without states, settled - should be paid", input: `{"result_type":"lookup_invoice","result":{"settled_at":5}}`, expectedOutput: &lights.Reply{Claim: lights.Paid, Text: "settled"}},
		{name: "lookup failed - should be not paid", input: `{"result_type":"lookup_invoice","result":{"state":"failed"}}`, expectedOutput: &lights.Reply{Claim: lights.NotPaid, Text: "failed"}},
		{name: "lookup expired - should be not paid", input: `{"result_type":"lookup_invoice","result":{"state":"expired"}}`, expectedOutput: &lights.Reply{Claim: lights.NotPaid, Text: "expired"}},
		{name: "lookup pending - should be unclear", input: `{"result_type":"lookup_invoice","result":{"state":"pending"}}`, expectedOutput: &lights.Reply{Claim: lights.Unclear, Text: "pending"}},
		{name: "not JSON - should know nothing", input: "hello"},
	} {
		t.Run(tc.name, func(t *testing.T) { assert.Equal(t, tc.expectedOutput, decodeReply(tc.input)) })
	}
}

func stamp() string { return time.Now().UTC().Format(time.RFC3339Nano) }

type watchWorld struct {
	about    string
	manager  *Manager
	runner   *watchRunner
	relay    *watchRelay
	client   nwc.Connection
	wallet   nwc.Connection
	log      chan string
	logError error
	stop     context.CancelFunc
	ended    chan error
	ready    chan struct{}
	summary  WatchSummary

	mu    sync.Mutex
	found []Light
}

func newWatchWorld(t *testing.T) *watchWorld {
	walletKey, appKey := nostr.Generate(), nostr.Generate()
	uri := fmt.Sprintf("nostr+walletconnect://%s?relay=%s&secret=%s", walletKey.Public().Hex(), RelayURL("bad"), appKey.Hex())
	client, err := nwc.Parse(uri)
	require.NoError(t, err)
	client.Encryption = "nip44_v2"
	pod := func(name string) string {
		return fmt.Sprintf(`{"metadata":{"name":"%s-58645f7b54-ht7m6","uid":%q},"status":{"phase":"Running","podIP":"10.42.0.9","conditions":[{"type":"Ready","status":"True"}]}}`, name, name)
	}
	hostileRelay := strings.Replace(deploymentJSON("a21-demo", "bad", HostileRelay, "x:1"), `"env":[]`, `"env":[{"name":"A21_HOSTILE_UPSTREAM","value":"`+RelayURL("strfry")+`"}]`, 1)
	w := &watchWorld{
		client: client, wallet: nwc.Connection{Wallet: appKey.Public(), Secret: walletKey, Encryption: "nip44_v2"},
		relay: newWatchRelay(t), log: make(chan string, 10), ended: make(chan error, 1), ready: make(chan struct{}, 1),
		runner: &watchRunner{replies: map[string]string{
			"get namespace ":  `{"metadata":{"labels":{"app.kubernetes.io/managed-by":"area21"}},"status":{"phase":"Active"}}`,
			"get deployments": deploymentList(deploymentJSON("a21-demo", "strfry", "strfry", "x:1"), hostileRelay, walletJSON(RelayURL("bad")), deploymentJSON("a21-demo", "cln-alice", "", "x:1"), deploymentJSON("a21-demo", "lnd", "", "x:1")),
			"get pods":        deploymentList(pod("strfry"), pod("bad"), pod("alby-hub"), pod("cln-alice"), pod("lnd")),
			"get secret":      `{"data":{"app":"` + base64.StdEncoding.EncodeToString([]byte(uri)) + `"}}`,
			"listinvoices":    `{"invoices":[]}`,
			"listpayments":    `{"payments":[]}`,
		}},
	}
	w.manager = NewManager(w.runner, Options{Kubeconfig: membersKC, Notice: func(string) { w.ready <- struct{}{} }})
	w.manager.reach = func(context.Context, string, string, string, int) (string, func(), error) {
		return w.relay.address, func() {}, nil
	}
	w.manager.followLog = func(ctx context.Context, _, _, part string, _ time.Time, open func(), line func(string)) error {
		assert.Equal(t, "bad", part)
		if w.logError != nil {
			return w.logError
		}
		open()
		for {
			select {
			case <-ctx.Done():
				return nil
			case text, more := <-w.log:
				if !more {
					return errors.New("the log ended")
				}
				line(text)
			}
		}
	}
	return w
}

func (w *watchWorld) start(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	w.stop = cancel
	t.Cleanup(cancel)
	go func() {
		summary, err := w.manager.Watch(ctx, "a21-demo", WatchOptions{App: w.about, Report: func(l Light) {
			w.mu.Lock()
			defer w.mu.Unlock()
			w.found = append(w.found, l)
		}})
		w.summary = summary
		w.ended <- err
	}()
}

func (w *watchWorld) startReady(t *testing.T) {
	w.start(t)
	select {
	case <-w.ready:
	case <-time.After(watchPatient):
		t.Fatal("the watch never got ready")
	}
}

func (w *watchWorld) end(t *testing.T) error {
	select {
	case err := <-w.ended:
		return err
	case <-time.After(watchPatient):
		t.Fatal("the watch did not end")
		return nil
	}
}

func (w *watchWorld) lights(t *testing.T, count int) []string {
	var out []string
	require.Eventually(t, func() bool {
		w.mu.Lock()
		defer w.mu.Unlock()
		out = nil
		for _, l := range w.found {
			out = append(out, string(l.Level)+" "+l.What)
		}
		return len(out) >= count
	}, watchPatient, 10*time.Millisecond, "want %d lights, have %v", count, &w.found)
	return out
}

func (w *watchWorld) request(t *testing.T, method string, params any) nostr.Event {
	ev, err := w.client.Request(method, params)
	require.NoError(t, err)
	return ev
}

func (w *watchWorld) answer(t *testing.T, request nostr.Event, plain string) nostr.Event {
	content, err := w.wallet.Encrypt(plain)
	require.NoError(t, err)
	ev := nostr.Event{Kind: lights.KindAnswer, CreatedAt: nostr.Now(), Content: content, Tags: nostr.Tags{{"p", request.PubKey.Hex()}, {"e", request.ID.Hex()}}}
	require.NoError(t, nostrwire.Sign(&ev, w.wallet.Secret))
	return ev
}

func (w *watchWorld) old(t *testing.T) nostr.Event {
	ev := w.request(t, "get_info", nil)
	ev.CreatedAt -= 60
	require.NoError(t, nostrwire.Sign(&ev, w.client.Secret))
	return ev
}

type watchRunner struct {
	Runner
	mu      sync.Mutex
	replies map[string]string
}

func (r *watchRunner) set(call, reply string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.replies[call] = reply
}

func (r *watchRunner) Run(_ context.Context, name string, args ...string) ([]byte, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	call := name + " " + strings.Join(args, " ")
	for part, reply := range r.replies {
		if strings.Contains(call, part) && reply != "" {
			return []byte(reply), nil
		}
	}
	return nil, errors.New("refused")
}

// watchRelay shows events to a stranger like a relay does, asks for a login, or refuses.
type watchRelay struct {
	address string

	mu     sync.Mutex
	why    string
	login  bool
	never  bool
	mute   bool
	events []nostr.Event
	conns  map[*websocket.Conn]bool
}

func newWatchRelay(t *testing.T) *watchRelay {
	r := &watchRelay{conns: map[*websocket.Conn]bool{}}
	server := httptest.NewServer(http.HandlerFunc(r.serve))
	t.Cleanup(server.Close)
	r.address = server.URL
	return r
}

func (r *watchRelay) set(why string, login bool) { r.why, r.login = why, login }

func (r *watchRelay) last() nostr.Event {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.events[len(r.events)-1]
}

func (r *watchRelay) publish(ev nostr.Event) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.events = append(r.events, ev)
	for conn := range r.conns {
		_ = conn.WriteJSON([]any{"EVENT", "a21-watch", ev})
	}
}

func (r *watchRelay) store(events ...nostr.Event) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.events = events
	for conn := range r.conns {
		_ = conn.Close()
	}
}

func (r *watchRelay) hangUp() {
	r.mu.Lock()
	defer r.mu.Unlock()
	for conn := range r.conns {
		_ = conn.Close()
	}
}

func (r *watchRelay) serve(rw http.ResponseWriter, req *http.Request) {
	upgrader := websocket.Upgrader{}
	conn, err := upgrader.Upgrade(rw, req, nil)
	if err != nil {
		return
	}
	defer func() {
		r.mu.Lock()
		defer r.mu.Unlock()
		delete(r.conns, conn)
		_ = conn.Close()
	}()
	send := func(message ...any) {
		r.mu.Lock()
		defer r.mu.Unlock()
		_ = conn.WriteJSON(message)
	}
	known := !r.login
	if r.login {
		send("AUTH", "challenge-1")
	}
	for {
		var message []json.RawMessage
		if err := conn.ReadJSON(&message); err != nil {
			return
		}
		switch string(message[0]) {
		case `"AUTH"`:
			ev, err := nostrwire.DecodeEvent(message[1])
			known = r.why == "" && err == nil && nostrwire.Verify(ev) && slices.Contains(ev.Tags.Find("challenge"), "challenge-1") && slices.Contains(ev.Tags.Find("relay"), RelayURL("strfry"))
			send("OK", ev.ID.Hex(), known, r.why)
		case `"REQ"`:
			switch {
			case r.mute:
			case !known || r.never:
				send("CLOSED", "a21-watch", "auth-required: log in")
			case r.why != "":
				send("CLOSED", "a21-watch", r.why)
			default:
				r.mu.Lock()
				for _, ev := range r.events {
					_ = conn.WriteJSON([]any{"EVENT", "a21-watch", ev})
				}
				r.conns[conn] = true
				_ = conn.WriteJSON([]any{"EOSE", "a21-watch"})
				r.mu.Unlock()
			}
		}
	}
}
