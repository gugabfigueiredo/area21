package app

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"fiatjaf.com/nostr"
	"github.com/gorilla/websocket"
	"github.com/gugabfigueiredo/area21/internal/nostrwire"
	"github.com/gugabfigueiredo/area21/internal/nwc"
	"github.com/gugabfigueiredo/area21/internal/wait"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	short   = wait.Time(400 * time.Millisecond)
	patient = 15 * time.Second
)

var (
	walletKey = nostr.Generate()
	appKey    = nostr.Generate()
)

func TestApp_Beliefs(t *testing.T) {
	paid := answer{result: map[string]any{"preimage": preimage(0)}}
	secondPaid := answer{result: map[string]any{"preimage": preimage(1)}}
	refused := func(code string) answer { return answer{code: code} }
	settled := answer{result: map[string]any{"state": "settled", "settled_at": 1, "preimage": preimage(0)}}
	state := func(s string) answer { return answer{result: map[string]any{"state": s}} }
	silent := answer{silent: true}
	pay, lookup := "pay_invoice 0", "lookup_invoice 0"
	noAnswer := "no answer within 400ms"
	for _, tc := range []struct {
		name            string
		step            Step
		wallet          []answer
		expectedAsked   []string
		expectedBeliefs []string
		expectedEnd     Belief
	}{
		{name: "payment with its preimage - should believe it is paid", wallet: []answer{paid}, expectedAsked: []string{pay}, expectedBeliefs: []string{"0 paid: wallet answered with the preimage"}, expectedEnd: Paid},
		{name: "wallet with nip04 only - should pay in nip04", wallet: []answer{{result: paid.result, mode: "nip04"}}, expectedAsked: []string{pay}, expectedBeliefs: []string{"0 paid: wallet answered with the preimage"}, expectedEnd: Paid},
		{name: "preimage of another invoice - should not know", wallet: []answer{secondPaid}, expectedAsked: []string{pay}, expectedBeliefs: []string{"0 unknown: wallet says paid, but its preimage does not fit the invoice"}, expectedEnd: Unknown},
		{name: "result that is no object - should not know", wallet: []answer{{result: "yes"}}, expectedAsked: []string{pay}, expectedBeliefs: []string{"0 unknown: the result makes no sense: json: cannot unmarshal string into Go value of type struct { Preimage string \"json:\\\"preimage\\\"\"; State string \"json:\\\"state\\\"\"; SettledAt int64 \"json:\\\"settled_at\\\"\" }"}, expectedEnd: Unknown},
		{name: "refusal - should believe it is not paid and not ask again", step: Step{NoAnswer: SameInvoice}, wallet: []answer{refused("INTERNAL")}, expectedAsked: []string{pay}, expectedBeliefs: []string{"0 not paid: wallet refused pay_invoice: INTERNAL: no"}, expectedEnd: NotPaid},
		{name: "silence and giving up - should not know", wallet: []answer{silent}, expectedAsked: []string{pay}, expectedBeliefs: []string{"0 unknown: " + noAnswer}, expectedEnd: Unknown},
		{name: "answer after giving up - should not count", wallet: []answer{{result: paid.result, after: 600 * time.Millisecond}}, expectedAsked: []string{pay}, expectedBeliefs: []string{"0 unknown: " + noAnswer}, expectedEnd: Unknown},
		{name: "forged answer and then the real one - should wait for the real one", wallet: []answer{{result: refused("INTERNAL").result, code: "INTERNAL", forged: true, then: &paid}}, expectedAsked: []string{pay}, expectedBeliefs: []string{"0 paid: wallet answered with the preimage"}, expectedEnd: Paid},
		{name: "silence, asks, settled - should believe it is paid", step: Step{NoAnswer: Ask}, wallet: []answer{silent, settled}, expectedAsked: []string{pay, lookup}, expectedBeliefs: []string{"0 unknown: " + noAnswer, "0 paid: wallet looked it up: settled, with the preimage"}, expectedEnd: Paid},
		{name: "settled only by its time - should believe it is paid", step: Step{NoAnswer: Ask}, wallet: []answer{silent, {result: map[string]any{"settled_at": 1, "preimage": preimage(0)}}}, expectedAsked: []string{pay, lookup}, expectedBeliefs: []string{"0 unknown: " + noAnswer, "0 paid: wallet looked it up: settled, with the preimage"}, expectedEnd: Paid},
		{name: "settled without proof - should not know", step: Step{NoAnswer: Ask}, wallet: []answer{silent, state("settled")}, expectedAsked: []string{pay, lookup}, expectedBeliefs: []string{"0 unknown: " + noAnswer, `0 unknown: wallet looked it up: state "settled", preimage fits: false`}, expectedEnd: Unknown},
		{name: "pending and then failed - should ask until it knows", step: Step{NoAnswer: Ask, Tries: 3}, wallet: []answer{silent, state("pending"), state("failed")}, expectedAsked: []string{pay, lookup, lookup}, expectedBeliefs: []string{"0 unknown: " + noAnswer, `0 unknown: wallet looked it up: state "pending", preimage fits: false`, "0 not paid: wallet looked it up: failed"}, expectedEnd: NotPaid},
		{name: "expired - should not take the end of the invoice for the end of the payment", step: Step{NoAnswer: Ask}, wallet: []answer{silent, state("expired")}, expectedAsked: []string{pay, lookup}, expectedBeliefs: []string{"0 unknown: " + noAnswer, `0 unknown: wallet looked it up: state "expired", preimage fits: false`}, expectedEnd: Unknown},
		{name: "wallet does not know the payment - should believe it is not paid", step: Step{NoAnswer: Ask}, wallet: []answer{silent, refused("NOT_FOUND")}, expectedAsked: []string{pay, lookup}, expectedBeliefs: []string{"0 unknown: " + noAnswer, "0 not paid: wallet refused lookup_invoice: NOT_FOUND: no"}, expectedEnd: NotPaid},
		{name: "wallet does not know the payment yet - should ask again while it has tries", step: Step{NoAnswer: Ask, Tries: 2}, wallet: []answer{silent, refused("NOT_FOUND"), settled}, expectedAsked: []string{pay, lookup, lookup}, expectedBeliefs: []string{"0 unknown: " + noAnswer, "0 not paid: wallet refused lookup_invoice: NOT_FOUND: no", "0 paid: wallet looked it up: settled, with the preimage"}, expectedEnd: Paid},
		{name: "wallet cannot look it up - should not know", step: Step{NoAnswer: Ask}, wallet: []answer{silent, refused("INTERNAL")}, expectedAsked: []string{pay, lookup}, expectedBeliefs: []string{"0 unknown: " + noAnswer, "0 unknown: wallet refused lookup_invoice: INTERNAL: no"}, expectedEnd: Unknown},
		{name: "same invoice again, refused as paid - should wrongly believe it is not paid", step: Step{NoAnswer: SameInvoice}, wallet: []answer{silent, refused("INTERNAL")}, expectedAsked: []string{pay, pay}, expectedBeliefs: []string{"0 unknown: " + noAnswer, "0 not paid: wallet refused pay_invoice: INTERNAL: no"}, expectedEnd: NotPaid},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			relay := newRelay(t, tc.wallet...)
			tc.step.Pay, tc.step.Within = 21, short
			log := runApp(t, relay.settings(Steps{tc.step}), filepath.Join(t.TempDir(), "book"), "all steps done")
			assert.Equal(t, tc.expectedAsked, relay.asked())
			assert.Equal(t, tc.expectedBeliefs, log.beliefs())
			assert.Equal(t, []string{string(tc.expectedEnd)}, log.field("purchase over", "belief"))
		})
	}
}

func TestApp_ReceivedLog(t *testing.T) {
	paid := map[string]any{"preimage": preimage(0)}
	for _, tc := range []struct {
		name           string
		wallet         answer
		last           string
		expectedOutput []string
	}{
		{name: "answer twice - should take the first", wallet: answer{result: paid, then: &answer{result: paid}}, last: "answered before", expectedOutput: []string{"taken", "ignored: answered before"}},
		{name: "answer too late - should say so", wallet: answer{result: paid, after: 600 * time.Millisecond}, last: "too late", expectedOutput: []string{"ignored: too late"}},
		{name: "answer too late twice - should tell the copy apart", wallet: answer{result: paid, after: 600 * time.Millisecond, then: &answer{result: paid}}, last: "answered before", expectedOutput: []string{"ignored: too late", "ignored: answered before"}},
		{name: "changed answer - should refuse it by its signature", wallet: answer{result: paid, forged: true}, last: "signature", expectedOutput: []string{"ignored: answer signature is not valid"}},
		{name: "answer to another request - should not take it", wallet: answer{result: paid, to: strings.Repeat("ab", 32)}, last: "no request", expectedOutput: []string{"ignored: it answers no request of this app"}},
		{name: "answer for another method - should not take it", wallet: answer{result: paid, method: "get_info"}, last: "get_info", expectedOutput: []string{`ignored: answer is for "get_info", want "pay_invoice"`}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			relay := newRelay(t, tc.wallet)
			log := runApp(t, relay.settings(Steps{{Pay: 21, Within: short}}), filepath.Join(t.TempDir(), "book"), tc.last)
			var output []string
			for _, line := range log.lines("received") {
				if line["kind"] == float64(nostr.KindNWCWalletResponse) {
					output = append(output, strings.TrimSuffix(fmt.Sprint(line["did"], ": ", orNothing(line["because"])), ": "))
				}
			}
			assert.Equal(t, tc.expectedOutput, output)
			assert.NotContains(t, log.String(), appKey.Hex())
		})
	}
}

func TestApp_NothingSent(t *testing.T) {
	t.Run("no info event of the wallet - should send nothing and know that nothing is paid", func(t *testing.T) {
		t.Parallel()
		relay := newRelay(t)
		relay.noInfo = true
		log := runApp(t, relay.settings(Steps{{Pay: 21, Within: short}}), filepath.Join(t.TempDir(), "book"), "all steps done")
		assert.Empty(t, relay.asked())
		assert.Equal(t, []string{"0 not paid: no request to pay it was sent: the relay has no info event of the wallet"}, log.beliefs())
	})
	t.Run("info event that somebody changed - should not use it", func(t *testing.T) {
		t.Parallel()
		relay := newRelay(t)
		relay.forgedInfo = true
		log := runApp(t, relay.settings(Steps{{Pay: 21, Within: short}}), filepath.Join(t.TempDir(), "book"), "all steps done")
		assert.Empty(t, relay.asked())
		assert.Equal(t, []string{"wallet info signature is not valid"}, log.field("received", "because"))
	})
	t.Run("no relay there - should send nothing and know that nothing is paid", func(t *testing.T) {
		t.Parallel()
		relay := newRelay(t)
		settings := relay.settings(Steps{{Pay: 21, Within: short}})
		relay.server.Close()
		log := runApp(t, settings, filepath.Join(t.TempDir(), "book"), "all steps done")
		assert.Equal(t, []string{"0 not paid: no request to pay it was sent: no relay was reachable"}, log.beliefs())
	})
	t.Run("relay hung up after the first purchase - should connect again for the second", func(t *testing.T) {
		t.Parallel()
		relay := newRelay(t, answer{result: map[string]any{"preimage": preimage(0)}, hangUp: true}, answer{result: map[string]any{"preimage": preimage(1)}})
		log := runApp(t, relay.settings(Steps{{Pay: 21, Within: wait.Time(patient)}, {Pay: 21, Wait: short, Within: wait.Time(patient)}}), filepath.Join(t.TempDir(), "book"), "all steps done")
		assert.Equal(t, []string{"0 paid: wallet answered with the preimage", "1 paid: wallet answered with the preimage"}, log.beliefs())
		assert.Len(t, log.lines("connected"), 2)
	})
}

func TestApp_AsksOncePerWait(t *testing.T) {
	t.Parallel()
	pending := answer{result: map[string]any{"state": "pending"}}
	relay := newRelay(t, answer{silent: true}, pending, pending)
	start := time.Now()
	runApp(t, relay.settings(Steps{{Pay: 21, Within: short, NoAnswer: Ask, Tries: 2}}), filepath.Join(t.TempDir(), "book"), "all steps done")
	assert.GreaterOrEqual(t, time.Since(start), 3*time.Duration(short))
}

func TestApp_Pace(t *testing.T) {
	const pace = time.Second
	paid := func(n int) answer { return answer{result: map[string]any{"preimage": preimage(n)}} }
	for _, tc := range []struct {
		name         string
		steps        Steps
		wallet       []answer
		expectedGaps []time.Duration
	}{
		{name: "wallet answers at once, or never - should begin at the same pace", steps: Steps{{Pay: 21, Times: 3, Every: wait.Time(pace), Within: short}}, wallet: []answer{paid(0), {silent: true}, paid(2)}, expectedGaps: []time.Duration{pace, pace}},
		{name: "next step - should not wait for the pace of its own", steps: Steps{{Pay: 21, Within: short}, {Pay: 21, Times: 2, Every: wait.Time(pace), Within: short}}, wallet: []answer{paid(0), paid(1), paid(2)}, expectedGaps: []time.Duration{0, pace}},
		{name: "purchase takes longer than the pace - should go on at once", steps: Steps{{Pay: 21, Times: 2, Every: wait.Time(short) / 2, Within: short}}, wallet: []answer{{silent: true}, paid(1)}, expectedGaps: []time.Duration{time.Duration(short)}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			relay := newRelay(t, tc.wallet...)
			var asked []time.Time
			relay.onRequest = func(string) { asked = append(asked, time.Now()) }
			runApp(t, relay.settings(tc.steps), filepath.Join(t.TempDir(), "book"), "all steps done")
			require.Len(t, asked, len(tc.expectedGaps)+1)
			for i, gap := range tc.expectedGaps {
				assert.InDelta(t, gap, asked[i+1].Sub(asked[i]), float64(300*time.Millisecond))
			}
		})
	}
}

func TestApp_SavesBeforeItSends(t *testing.T) {
	t.Parallel()
	relay, book := newRelay(t, answer{silent: true}, answer{silent: true}), filepath.Join(t.TempDir(), "book")
	var saved []bool
	relay.onRequest = func(id string) {
		raw, err := os.ReadFile(book)
		saved = append(saved, err == nil && strings.Contains(string(raw), id))
	}
	runApp(t, relay.settings(Steps{{Pay: 21, Within: short, NoAnswer: SameInvoice}}), book, "all steps done")
	assert.Equal(t, []bool{true, true}, saved)
}

func TestApp_SavesAnAnswerThatSettlesNothing(t *testing.T) {
	t.Parallel()
	relay, book := newRelay(t, answer{silent: true}, answer{result: map[string]any{"state": "pending"}}), filepath.Join(t.TempDir(), "book")
	settings := relay.settings(Steps{{Pay: 21, Within: wait.Time(2 * time.Second), NoAnswer: Ask}})
	log := &logBuffer{}
	a, err := New(settings, book, log)
	require.NoError(t, err)
	ctx, stop := context.WithCancel(context.Background())
	ended := make(chan error, 1)
	go func() { ended <- a.Run(ctx) }()
	saved := false
	for end := time.Now().Add(patient); !saved && time.Now().Before(end) && !strings.Contains(log.String(), "all steps done"); time.Sleep(5 * time.Millisecond) {
		raw, err := os.ReadFile(book)
		require.NoError(t, err)
		saved = strings.Contains(string(raw), `"answered":true`) && strings.Contains(string(raw), `"done":false`)
	}
	stop()
	require.NoError(t, <-ended)
	assert.True(t, saved)
}

func TestApp_StoppedWhenTheAnswerComes(t *testing.T) {
	t.Parallel()
	relay, book := newRelay(t, answer{result: map[string]any{"preimage": preimage(0)}}), filepath.Join(t.TempDir(), "book")
	settings := relay.settings(Steps{{Pay: 21, Within: wait.Time(patient), NoAnswer: SameInvoice}})
	ctx, stop := context.WithCancel(context.Background())
	defer stop()
	log := &logBuffer{onWrite: func(line string) {
		if strings.Contains(line, `"method":"pay_invoice","did":"taken"`) {
			stop()
		}
	}}
	a, err := New(settings, book, log)
	require.NoError(t, err)
	require.NoError(t, a.Run(ctx))
	assert.Equal(t, []string{"0 paid: wallet answered with the preimage"}, log.beliefs())
	again := runApp(t, settings, book, "all steps done")
	assert.Empty(t, again.beliefs())
	assert.Equal(t, []string{"pay_invoice 0"}, relay.asked())
}

func TestApp_AnswerInTheLastInstant(t *testing.T) {
	t.Parallel()
	relay := newRelay(t)
	conn, _, err := websocket.DefaultDialer.Dial(relay.address(), nil)
	require.NoError(t, err)
	defer conn.Close()
	ended, cancel := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
	defer cancel()
	result, err := json.Marshal(map[string]any{"preimage": preimage(0)})
	require.NoError(t, err)
	for range 30 {
		a, err := New(relay.settings(Steps{{Pay: 21}}), filepath.Join(t.TempDir(), "book"), &bytes.Buffer{})
		require.NoError(t, err)
		a.links[0].hold(conn)
		a.wallet.Encryption = "nip44_v2"
		a.answers <- nwc.Reply{ResultType: payInvoice, Result: result}
		output, err := a.ask(ended, a.log, &entry{}, a.invoices[0], payInvoice, time.Second)
		require.NoError(t, err)
		require.Equal(t, outcome{belief: Paid, because: "wallet answered with the preimage", final: true}, output)
	}
}

func TestApp_RelayConnectsAfterItGaveUp(t *testing.T) {
	t.Parallel()
	silent, late := newRelay(t, answer{silent: true}), newRelay(t)
	late.opensAfter = 3 * time.Duration(short)
	settings := silent.settings(Steps{{Pay: 21, Within: short}})
	settings.Connection += "&relay=" + late.address()
	log := runApp(t, settings, filepath.Join(t.TempDir(), "book"), `"received","relay":"`+late.address())
	assert.Equal(t, []string{"[" + silent.address() + "]"}, log.field("sent", "relays"))
}

func TestApp_Learn(t *testing.T) {
	a, err := New(newRelay(t).settings(Steps{{Pay: 21}}), filepath.Join(t.TempDir(), "book"), &bytes.Buffer{})
	require.NoError(t, err)
	info := func(at nostr.Timestamp, mode string) nostr.Event {
		ev := nostr.Event{Kind: nostr.KindNWCWalletInfo, CreatedAt: at, Content: "pay_invoice", Tags: nostr.Tags{{"encryption", mode}}}
		require.NoError(t, nostrwire.Sign(&ev, walletKey))
		return ev
	}
	for _, step := range []struct {
		event    nostr.Event
		expected string
	}{{info(10, "nip04"), "nip04"}, {info(20, "nip44_v2"), "nip44_v2"}, {info(15, "nip04"), "nip44_v2"}, {info(20, "nip04"), "nip44_v2"}} {
		a.learn(a.log, step.event)
		assert.Equal(t, step.expected, a.wallet.Encryption)
	}
}

func TestLink_SubscriptionClosed(t *testing.T) {
	l := &link{log: slog.New(slog.DiscardHandler)}
	require.EqualError(t, l.read([]byte(`["CLOSED","a21-app","error: full"]`)), "relay closed the subscription: error: full")
}

func TestApp_StopWaiting(t *testing.T) {
	a := &App{requests: map[string]*request{}, answers: make(chan nwc.Reply, 1)}
	a.expect("1", &request{})
	a.answers <- nwc.Reply{ResultType: payInvoice}
	reply, answered := a.stopWaiting()
	assert.Equal(t, nwc.Reply{ResultType: payInvoice}, reply)
	assert.True(t, answered)
	_, answered = a.stopWaiting()
	assert.False(t, answered)
}

func TestLink_SilentRelay(t *testing.T) {
	t.Parallel()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := (&websocket.Upgrader{}).Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer conn.Close()
		<-r.Context().Done()
	}))
	t.Cleanup(server.CloseClientConnections)
	log := &logBuffer{}
	l := &link{url: "ws" + strings.TrimPrefix(server.URL, "http"), log: slog.New(slog.NewJSONHandler(log, nil)), connected: func(*link) {}, silence: 200 * time.Millisecond}
	ctx, stop := context.WithTimeout(context.Background(), patient)
	defer stop()
	connected, err := l.visit(ctx)
	require.ErrorContains(t, err, "i/o timeout")
	assert.True(t, connected)
	assert.False(t, l.open())
}

func TestApp_TwoRelays(t *testing.T) {
	t.Parallel()
	silent, honest := newRelay(t, answer{silent: true}), newRelay(t, answer{result: map[string]any{"preimage": preimage(0)}})
	settings := honest.settings(Steps{{Pay: 21, Wait: short, Within: wait.Time(patient)}})
	settings.Connection += "&relay=" + silent.address()
	log := runApp(t, settings, filepath.Join(t.TempDir(), "book"), "all steps done")
	assert.Equal(t, []string{"0 paid: wallet answered with the preimage"}, log.beliefs())
	assert.Equal(t, []string{"pay_invoice 0"}, silent.asked())
	assert.Equal(t, []string{"pay_invoice 0"}, honest.asked())
}

func TestApp_RelayConnectsLate(t *testing.T) {
	t.Parallel()
	paid := answer{result: map[string]any{"preimage": preimage(0)}}
	silent, late := newRelay(t, answer{silent: true}), newRelay(t, paid)
	late.opensAfter = 300 * time.Millisecond
	settings := silent.settings(Steps{{Pay: 21, Within: wait.Time(patient)}})
	settings.Connection += "&relay=" + late.address()
	log := runApp(t, settings, filepath.Join(t.TempDir(), "book"), "all steps done")
	assert.Equal(t, []string{"0 paid: wallet answered with the preimage"}, log.beliefs())
	assert.Equal(t, []string{"pay_invoice 0"}, silent.asked())
	assert.Equal(t, []string{"pay_invoice 0"}, late.asked())
	assert.Equal(t, []string{"[" + silent.address() + "]", "[" + late.address() + "]"}, log.field("sent", "relays"))
}

func TestApp_RelayComesBack(t *testing.T) {
	t.Parallel()
	relay := newRelay(t, answer{silent: true, hangUp: true})
	log := runApp(t, relay.settings(Steps{{Pay: 21, Within: wait.Time(3 * time.Second)}}), filepath.Join(t.TempDir(), "book"), "all steps done")
	assert.Len(t, log.lines("connected"), 2)
	assert.Equal(t, []string{"pay_invoice 0"}, relay.asked())
}

func TestApp_StartedAgain(t *testing.T) {
	t.Run("everything done before - should not pay again", func(t *testing.T) {
		t.Parallel()
		relay, book := newRelay(t, answer{result: map[string]any{"preimage": preimage(0)}}), filepath.Join(t.TempDir(), "book")
		runApp(t, relay.settings(Steps{{Pay: 21, Within: short}}), book, "all steps done")
		log := runApp(t, relay.settings(Steps{{Pay: 21, Within: short}}), book, "all steps done")
		assert.Equal(t, []string{"pay_invoice 0"}, relay.asked())
		assert.Empty(t, log.beliefs())
		assert.Empty(t, log.lines("purchase over"))
	})
	t.Run("stopped after a payment it first could not send - should not keep saying it is not paid", func(t *testing.T) {
		t.Parallel()
		relay, book := newRelay(t, answer{silent: true}), filepath.Join(t.TempDir(), "book")
		steps := Steps{{Pay: 21, Within: wait.Time(patient)}}
		require.NoError(t, os.WriteFile(book, []byte(`{"purchases":[{"belief":"not paid"}]}`), 0o600))
		runApp(t, relay.settings(steps), book, `"type":"OK"`)
		log := runApp(t, relay.settings(steps), book, "all steps done")
		assert.Equal(t, []string{"0 unknown: it stopped before an answer came"}, log.beliefs())
	})
	t.Run("answer to a request of the run before - should know it as its own", func(t *testing.T) {
		t.Parallel()
		relay, book, log := newRelay(t), filepath.Join(t.TempDir(), "book"), &logBuffer{}
		asked := nostr.Event{ID: nostr.ID{1}, PubKey: appKey.Public(), Tags: nostr.Tags{{"encryption", "nip44_v2"}}}
		saved := `{"purchases":[{"rounds":1,"done":true,"requests":[{"id":"` + asked.ID.Hex() + `","method":"pay_invoice","encryption":"nip44_v2"}]}]}`
		require.NoError(t, os.WriteFile(book, []byte(saved), 0o600))
		a, err := New(relay.settings(Steps{{Pay: 21}}), book, log)
		require.NoError(t, err)
		a.receive("ws://r", answer{result: map[string]any{"preimage": preimage(0)}}.event(asked, payInvoice))
		assert.Equal(t, []string{"too late"}, log.field("received", "because"))
	})
	t.Run("stopped in a purchase with a wait before it - should not wait again", func(t *testing.T) {
		t.Parallel()
		relay, book := newRelay(t), filepath.Join(t.TempDir(), "book")
		require.NoError(t, os.WriteFile(book, []byte(`{"purchases":[{"rounds":1,"requests":[{"id":"1","method":"pay_invoice"}]}]}`), 0o600))
		log := runApp(t, relay.settings(Steps{{Pay: 21, Wait: wait.Time(time.Hour)}}), book, "all steps done")
		assert.Equal(t, []string{"0 unknown: it stopped before an answer came"}, log.beliefs())
	})
	t.Run("purchases done at a pace - should not wait for them again", func(t *testing.T) {
		t.Parallel()
		relay, book := newRelay(t, answer{result: map[string]any{"preimage": preimage(2)}}), filepath.Join(t.TempDir(), "book")
		require.NoError(t, os.WriteFile(book, []byte(`{"purchases":[{"rounds":1,"done":true},{"rounds":1,"done":true},{}]}`), 0o600))
		log := runApp(t, relay.settings(Steps{{Pay: 21, Times: 3, Every: wait.Time(time.Hour), Within: short}}), book, "all steps done")
		assert.Equal(t, []string{"pay_invoice 2"}, relay.asked())
		assert.Equal(t, []string{"2 paid: wallet answered with the preimage"}, log.beliefs())
	})
	t.Run("stopped while it waited - should go on with what it does without an answer", func(t *testing.T) {
		t.Parallel()
		settled := answer{result: map[string]any{"state": "settled", "preimage": preimage(0)}}
		relay, book := newRelay(t, answer{silent: true}, settled), filepath.Join(t.TempDir(), "book")
		steps := Steps{{Pay: 21, Within: wait.Time(patient), NoAnswer: Ask}}
		first := runApp(t, relay.settings(steps), book, `"type":"OK"`)
		assert.Empty(t, first.beliefs())
		log := runApp(t, relay.settings(steps), book, "all steps done")
		assert.Equal(t, []string{"pay_invoice 0", "lookup_invoice 0"}, relay.asked())
		assert.Equal(t, []string{"0 paid: wallet looked it up: settled, with the preimage"}, log.beliefs())
	})
	t.Run("stopped in its last try - should not know and not pay again", func(t *testing.T) {
		t.Parallel()
		relay, book := newRelay(t, answer{silent: true}), filepath.Join(t.TempDir(), "book")
		steps := Steps{{Pay: 21, Within: wait.Time(patient)}}
		runApp(t, relay.settings(steps), book, `"type":"OK"`)
		log := runApp(t, relay.settings(steps), book, "all steps done")
		assert.Equal(t, []string{"pay_invoice 0"}, relay.asked())
		assert.Equal(t, []string{"0 unknown: it stopped before an answer came"}, log.beliefs())
	})
}

func TestNew_Refusals(t *testing.T) {
	good := (&relay{server: httptest.NewUnstartedServer(nil)}).connection("ws://r")
	steps, invoices := Steps{{Pay: 21}}, []Invoice{{Bolt11: "ln", Hash: "h"}}
	dir := t.TempDir()
	broken, other := filepath.Join(dir, "broken"), filepath.Join(dir, "other")
	require.NoError(t, os.WriteFile(broken, []byte("{"), 0o600))
	require.NoError(t, os.WriteFile(other, []byte(`{"purchases":[{},{}]}`), 0o600))
	for _, tc := range []struct {
		name          string
		input         Settings
		book          string
		expectedError string
	}{
		{name: "step without an amount - should refuse", input: Settings{Connection: good, Steps: Steps{{}}}, expectedError: "step 1: pay 0 is not from 1 to 100000000 sat"},
		{name: "no steps - should refuse", input: Settings{Connection: good}, expectedError: "the steps need 0 invoices, got 0"},
		{name: "invoice missing - should refuse", input: Settings{Connection: good, Steps: steps}, expectedError: "the steps need 1 invoices, got 0"},
		{name: "broken connection - should refuse", input: Settings{Connection: "x", Steps: steps, Invoices: invoices}, expectedError: `wallet connection: scheme is "", want nostr+walletconnect`},
		{name: "connection without a relay - should refuse", input: Settings{Connection: strings.Split(good, "&relay")[0], Steps: steps, Invoices: invoices}, expectedError: "wallet connection: it names no relay"},
		{name: "no folder for the book - should refuse before it pays", input: Settings{Connection: good, Steps: steps, Invoices: invoices}, book: "/none/book", expectedError: "save the book: open /none/"},
		{name: "broken book - should refuse instead of starting over", input: Settings{Connection: good, Steps: steps, Invoices: invoices}, book: broken, expectedError: "read the book: unexpected end of JSON input"},
		{name: "book of other steps - should refuse", input: Settings{Connection: good, Steps: steps, Invoices: invoices}, book: other, expectedError: "the book belongs to other steps"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			output, err := New(tc.input, orElse(tc.book, filepath.Join(t.TempDir(), "book")), &bytes.Buffer{})
			require.ErrorContains(t, err, tc.expectedError)
			assert.Nil(t, output)
		})
	}
}

func TestImage_PaysAndStops(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	source, program := filepath.Join(dir, "src"), filepath.Join(dir, "a21-app")
	require.NoError(t, WriteSource(source))
	build := exec.Command("go", "build", "-o", program, "./internal/app/image")
	build.Dir = source
	out, err := build.CombinedOutput()
	require.NoError(t, err, string(out))

	relay := newRelay(t, answer{result: map[string]any{"preimage": preimage(0)}})
	raw, err := json.Marshal(relay.settings(Steps{{Pay: 21, Within: wait.Time(patient)}}))
	require.NoError(t, err)
	settings := filepath.Join(dir, "app.json")
	require.NoError(t, os.WriteFile(settings, raw, 0o600))
	log := &logBuffer{}
	run := exec.Command(program)
	run.Env, run.Stdout, run.Stderr = []string{SettingsEnv + "=" + settings, BookEnv + "=" + filepath.Join(dir, "book")}, log, log
	require.NoError(t, run.Start())
	t.Cleanup(func() { _ = run.Process.Kill() })
	log.await(t, "all steps done")
	assert.Equal(t, []string{"0 paid: wallet answered with the preimage"}, log.beliefs())
	require.NoError(t, run.Process.Signal(syscall.SIGTERM))
	require.NoError(t, run.Wait())

	out, err = exec.Command(program).CombinedOutput()
	require.Error(t, err)
	assert.Equal(t, "a21-app: read A21_APP_SETTINGS: open : no such file or directory\n", string(out))
}

func runApp(t *testing.T, settings Settings, book, until string) *logBuffer {
	t.Helper()
	log := &logBuffer{}
	a, err := New(settings, book, log)
	require.NoError(t, err)
	ctx, stop := context.WithCancel(context.Background())
	ended := make(chan error, 1)
	go func() { ended <- a.Run(ctx) }()
	log.await(t, until)
	stop()
	select {
	case err := <-ended:
		require.NoError(t, err)
	case <-time.After(patient):
		t.Fatal("the app did not stop")
	}
	return log
}

type logBuffer struct {
	mu      sync.Mutex
	raw     bytes.Buffer
	onWrite func(line string)
}

func (l *logBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.onWrite != nil {
		l.onWrite(string(p))
	}
	return l.raw.Write(p)
}

func (l *logBuffer) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.raw.String()
}

func (l *logBuffer) await(t *testing.T, text string) {
	t.Helper()
	for end := time.Now().Add(patient); !strings.Contains(l.String(), text); time.Sleep(5 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatalf("no %q in the log:\n%s", text, l.String())
		}
	}
}

func (l *logBuffer) lines(msg string) []map[string]any {
	var out []map[string]any
	for line := range strings.Lines(l.String()) {
		var fields map[string]any
		if json.Unmarshal([]byte(line), &fields) == nil && fields["msg"] == msg {
			out = append(out, fields)
		}
	}
	return out
}

func (l *logBuffer) field(msg, name string) []string {
	var out []string
	for _, line := range l.lines(msg) {
		out = append(out, fmt.Sprint(line[name]))
	}
	return out
}

func (l *logBuffer) beliefs() []string {
	var out []string
	for _, line := range l.lines("believes") {
		out = append(out, fmt.Sprintf("%d %s: %s", invoiceNumber(line["invoice"].(string)), line["belief"], line["because"]))
	}
	return out
}

func orNothing(v any) any {
	if v == nil {
		return ""
	}
	return v
}

func orElse(value, fallback string) string {
	if value == "" {
		return fallback
	}
	return value
}

func preimage(i int) string { return strings.Repeat(fmt.Sprintf("%02x", i+1), 32) }

func hashOf(i int) string {
	raw, _ := hex.DecodeString(preimage(i))
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

func invoiceNumber(name string) int {
	for i := range mostInvoices {
		if name == hashOf(i) || name == fmt.Sprintf("ln%d", i) {
			return i
		}
	}
	return -1
}

type answer struct {
	result any
	code   string
	silent bool
	forged bool
	hangUp bool
	mode   string
	method string
	to     string
	after  time.Duration
	then   *answer
}

// relay is a relay with a wallet behind it that answers the first request with the first answer, and so on.
type relay struct {
	server     *httptest.Server
	answers    []answer
	noInfo     bool
	forgedInfo bool
	opensAfter time.Duration
	onRequest  func(id string)

	mu       sync.Mutex
	requests []string
}

func newRelay(t *testing.T, answers ...answer) *relay {
	t.Helper()
	r := &relay{answers: answers}
	r.server = httptest.NewServer(r)
	t.Cleanup(r.server.Close)
	return r
}

func (r *relay) address() string { return "ws" + strings.TrimPrefix(r.server.URL, "http") }

func (r *relay) connection(address string) string {
	return "nostr+walletconnect://" + walletKey.Public().Hex() + "?secret=" + appKey.Hex() + "&relay=" + address
}

func (r *relay) settings(steps Steps) Settings {
	s := Settings{Connection: r.connection(r.address()), Steps: steps}
	for i := range steps.Prices() {
		s.Invoices = append(s.Invoices, Invoice{Bolt11: fmt.Sprintf("ln%d", i), Hash: hashOf(i)})
	}
	return s
}

func (r *relay) asked() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.requests...)
}

func (r *relay) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	time.Sleep(r.opensAfter)
	conn, err := (&websocket.Upgrader{}).Upgrade(w, req, nil)
	if err != nil {
		return
	}
	defer conn.Close()
	var mu sync.Mutex
	send := func(message ...any) {
		mu.Lock()
		defer mu.Unlock()
		_ = conn.WriteJSON(message)
	}
	for {
		var message []json.RawMessage
		if conn.ReadJSON(&message) != nil {
			return
		}
		switch text(message[0]) {
		case "REQ":
			if !r.noInfo {
				send("EVENT", subscription, r.info())
			}
			send("EOSE", subscription)
		case "EVENT":
			ev, err := nostrwire.DecodeEvent(message[1])
			if err != nil || !nostrwire.Verify(ev) {
				send("NOTICE", "bad event")
				continue
			}
			if r.onRequest != nil {
				r.onRequest(ev.ID.Hex())
			}
			a, method := r.next(ev)
			send("OK", ev.ID.Hex(), true, "")
			go func() {
				for next := &a; next != nil && !next.silent; next = next.then {
					time.Sleep(next.after)
					send("EVENT", subscription, next.event(ev, method))
				}
				if a.hangUp {
					time.Sleep(50 * time.Millisecond)
					_ = conn.Close()
				}
			}()
		}
	}
}

func (r *relay) info() nostr.Event {
	ev := nostr.Event{Kind: nostr.KindNWCWalletInfo, CreatedAt: nostr.Now(), Content: "pay_invoice lookup_invoice", Tags: nostr.Tags{{"encryption", "nip44_v2 nip04"}}}
	if len(r.answers) > 0 && r.answers[0].mode != "" {
		ev.Tags = nostr.Tags{{"encryption", r.answers[0].mode}}
	}
	_ = nostrwire.Sign(&ev, walletKey)
	if r.forgedInfo {
		ev.Content += " get_info"
	}
	return ev
}

func (r *relay) next(ev nostr.Event) (answer, string) {
	box := nwc.Connection{Wallet: ev.PubKey, Secret: walletKey, Encryption: ev.Tags.Find("encryption")[1]}
	plain, err := box.Decrypt(ev.Content)
	if err != nil {
		plain = "{}"
	}
	var call struct {
		Method string
		Params struct {
			Invoice string
			Hash    string `json:"payment_hash"`
		}
	}
	_ = json.Unmarshal([]byte(plain), &call)
	r.mu.Lock()
	defer r.mu.Unlock()
	r.requests = append(r.requests, fmt.Sprintf("%s %d", call.Method, invoiceNumber(call.Params.Invoice+call.Params.Hash)))
	if len(r.requests) > len(r.answers) {
		return answer{silent: true}, call.Method
	}
	return r.answers[len(r.requests)-1], call.Method
}

func (a answer) event(request nostr.Event, method string) nostr.Event {
	box := nwc.Connection{Wallet: request.PubKey, Secret: walletKey, Encryption: request.Tags.Find("encryption")[1]}
	reply := map[string]any{"result_type": orElse(a.method, method), "result": a.result}
	if a.code != "" {
		reply["error"] = nwc.Error{Code: a.code, Message: "no"}
	}
	raw, _ := json.Marshal(reply)
	content, _ := box.Encrypt(string(raw))
	ev := nostr.Event{Kind: nostr.KindNWCWalletResponse, CreatedAt: nostr.Now(), Content: content, Tags: nostr.Tags{{"p", request.PubKey.Hex()}, {"e", orElse(a.to, request.ID.Hex())}}}
	_ = nostrwire.Sign(&ev, walletKey)
	if a.forged {
		ev.Content = "x" + ev.Content[1:]
	}
	return ev
}
