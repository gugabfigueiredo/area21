package lab

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gugabfigueiredo/area21/internal/app"
	"github.com/gugabfigueiredo/area21/internal/lights"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const plainQuestion = "question: q\nparts: [bitcoind, cln, lnd, strfry, alby-hub]\nfor: 1m\nstay-off: [danger]\n"

func TestParseQuestion(t *testing.T) {
	const twoPays = "app: {steps: [{pay: 21, times: 2}]}\n"
	for _, tc := range []struct {
		name              string
		input             string
		expectedPurchases int
		expectedPlanned   []plannedStep
		expectedError     string
	}{
		{name: "only an app - should count what it buys", input: plainQuestion + twoPays, expectedPurchases: 2},
		{name: "purchases given - should take those", input: plainQuestion + twoPays + "purchases: 1\n", expectedPurchases: 1},
		{
			name:              "hostile relay under another name - should plan each of its steps",
			input:             plainQuestion + twoPays + "add: [{part: hostile-relay, name: bad, in-front-of: strfry, steps: [{do: drop, from: relay, times: 1}, {do: delay, wait: 5s, from: relay}]}]\n",
			expectedPurchases: 2, expectedPlanned: []plannedStep{{"bad", 1, "drop"}, {"bad", 2, "delay"}},
		},
		{name: "empty file - should ask for the question", expectedError: "invalid question: question says in words what you want to know; it is missing"},
		{name: "unknown field - should refuse it", input: "asks: x\n", expectedError: "invalid question: yaml: unmarshal errors:\n  line 1: field asks not found in type lab.questionFile"},
		{name: "two documents - should refuse them", input: plainQuestion + twoPays + "---\nquestion: b\n", expectedError: "invalid question: a file holds one question"},
		{name: "no time - should ask for it", input: "question: q\nstay-off: [danger]\n", expectedError: "invalid question: for says how long to watch after the app starts, up to 30m0s, such as 60s"},
		{name: "too long - should refuse it", input: "question: q\nfor: 31m\nstay-off: [danger]\n", expectedError: "invalid question: for says how long to watch after the app starts, up to 30m0s, such as 60s"},
		{name: "purchases below zero - should refuse them", input: plainQuestion + "purchases: -1\n", expectedError: "invalid question: purchases cannot be negative"},
		{name: "nothing has to stay off - should refuse it", input: "question: q\nfor: 1m\n", expectedError: "invalid question: stay-off names the lights that should stay off, such as [danger, harm]; without any there is nothing to find"},
		{name: "blind as a light to stay off - should refuse it, because it is never about a part", input: "question: q\nfor: 1m\nstay-off: [blind]\n", expectedError: `invalid question: stay-off "blind" is not known (valid: watch, danger, harm)`},
		{name: "app among the added parts - should point to its place", input: plainQuestion + twoPays + "add: [{part: app, steps: [{pay: 1}]}]\n", expectedError: "invalid question: add app: the app has a place of its own in the file: app"},
		{name: "relay on this machine added - should refuse it", input: plainQuestion + twoPays + "add: [{part: \"local:7777\"}]\n", expectedError: "invalid question: add local:7777: a relay on this machine cannot be part of a question yet"},
		{name: "relay on this machine among the parts - should refuse it", input: "question: q\nparts: [\"local:7777\"]\nfor: 1m\nstay-off: [danger]\n", expectedError: "invalid question: parts: a relay on this machine cannot be part of a question yet"},
		{name: "app without steps - should ask for them", input: plainQuestion, expectedError: "invalid question: app: invalid steps: app does only what its steps say; give it a file with at least one, such as `steps: [{pay: 21}]`"},
		{name: "app with a name - should refuse it", input: plainQuestion + "app: {name: x, steps: [{pay: 1}]}\n", expectedError: "invalid question: app: it takes only steps"},
		{name: "app without a wallet - should say what is missing", input: "question: q\nparts: [bitcoind, cln, lnd, strfry]\nfor: 1m\nstay-off: [danger]\n" + twoPays, expectedError: "invalid question: app: invalid parts: app needs alby-hub, which the lab of this question does not have; add it first"},
		{name: "relay that is not there - should name those that are", input: plainQuestion + twoPays + "add: [{part: hostile-relay, in-front-of: strfri}]\n", expectedError: `invalid question: add hostile-relay: invalid relay option: the lab of this question has no relay called "strfri" (it has: strfry)`},
		{name: "same relay twice - should refuse it", input: plainQuestion + twoPays + "add: [{part: hostile-relay, in-front-of: strfry}, {part: hostile-relay, in-front-of: strfry}]\n", expectedError: "invalid question: add hostile-relay: invalid parts: hostile-relay is already in the lab of this question; choose another name with --name, or remove it first if an interrupted command left it half set up"},
		{name: "more purchases than the app makes - should refuse them", input: plainQuestion + twoPays + "purchases: 3\n", expectedError: "invalid question: app: its steps buy 2 times, so purchases cannot be 3"},
		{name: "app waits as long as the run - should refuse it", input: plainQuestion + "app: {steps: [{pay: 1, wait: 30s, times: 2}]}\n", expectedError: "invalid question: app: its steps wait 1m0s before they are through, and for ends after 1m0s"},
		{name: "wrong step - should say which", input: plainQuestion + "app: {steps: [{pay: 0}]}\n", expectedError: "invalid question: app: invalid steps: step 1: pay 0 is not from 1 to 100000000 sat"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			output, err := ParseQuestion([]byte(tc.input))
			if tc.expectedError != "" {
				require.EqualError(t, err, tc.expectedError)
				assert.Equal(t, Question{}, output)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tc.expectedPurchases, output.Purchases)
			assert.Equal(t, tc.expectedPlanned, output.planned)
		})
	}
}

func TestParseQuestion_Parts(t *testing.T) {
	output, err := ParseQuestion([]byte(`question: q
parts: [bitcoind, cln, lnd, strfry]
for: 1m
stay-off: [danger]
add:
  - {part: hostile-relay, name: bad, in-front-of: strfry}
  - {part: alby-hub, relays: [bad, strfry]}
app: {steps: [{pay: 21}]}
`))
	require.NoError(t, err)
	assert.Equal(t, []AddOptions{
		{Part: "hostile-relay", Name: "bad", InFrontOf: "strfry"},
		{Part: "alby-hub", Relays: []string{"bad", "strfry"}},
	}, output.Add)
	assert.Equal(t, []lights.Level{lights.Danger, lights.Harm}, output.StayOff)
	assert.Equal(t, AddOptions{Part: "app", Steps: []byte("steps: [{pay: 21}]\n")}, output.App)
}

func TestAndWorse(t *testing.T) {
	for _, tc := range []struct {
		name                  string
		input, expectedOutput []lights.Level
	}{
		{name: "watch - should take in all", input: []lights.Level{lights.Watch}, expectedOutput: []lights.Level{lights.Watch, lights.Danger, lights.Harm}},
		{name: "danger - should take in harm", input: []lights.Level{lights.Danger}, expectedOutput: []lights.Level{lights.Danger, lights.Harm}},
		{name: "harm - should stay alone", input: []lights.Level{lights.Harm}, expectedOutput: []lights.Level{lights.Harm}},
		{name: "in another order - should go by the mildest", input: []lights.Level{lights.Harm, lights.Watch}, expectedOutput: []lights.Level{lights.Watch, lights.Danger, lights.Harm}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.expectedOutput, andWorse(tc.input))
		})
	}
}

func TestManager_Progress(t *testing.T) {
	const (
		sent     = `{"msg":"sent","purchase":1,"method":"pay_invoice","request":"r1","invoice":"h1"}` + "\n"
		believes = `{"msg":"believes","purchase":1,"invoice":"h1","belief":"unknown","because":"no answer"}` + "\n" + `{"msg":"believes","purchase":1,"invoice":"h1","belief":"paid","because":"preimage"}` + "\n"
		over     = `{"time":"2026-12-30T12:00:00Z","msg":"purchase over","purchase":1,"belief":"paid"}` + "\n"
	)
	at := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)
	none := map[string]string{}
	for _, tc := range []struct {
		name           string
		log            string
		expectedOutput Progress
		expectedError  string
	}{
		{name: "asked for twice and over - should count it once, with the last belief", log: sent + sent + believes + over + "not json\n", expectedOutput: Progress{Purchases: []Purchase{{Number: 1, Invoice: "h1", Belief: app.Paid, Because: "preimage", Over: at}}, Sent: []string{"r1"}, Refused: none}},
		{name: "asked for again after a belief, and stopped there - should keep the belief", log: sent + believes + sent, expectedOutput: Progress{Purchases: []Purchase{{Number: 1, Invoice: "h1", Belief: app.Paid, Because: "preimage"}}, Sent: []string{"r1"}, Refused: none}},
		{name: "asked for and not over - should say so", log: sent, expectedOutput: Progress{Purchases: []Purchase{{Number: 1, Invoice: "h1"}}, Sent: []string{"r1"}, Refused: none}},
		{name: "given up without asking - should leave it out", log: believes + over + `{"msg":"all steps done"}`, expectedOutput: Progress{Refused: none}},
		{name: "request that could not be sent, and a lookup - should not count as asked", log: `{"msg":"not sent","purchase":1,"method":"pay_invoice","request":"r1"}` + "\n" + `{"msg":"sent","purchase":1,"method":"lookup_invoice","request":"r2"}` + "\n" + over, expectedOutput: Progress{Sent: []string{"r2"}, Refused: none}},
		{name: "one refused by a relay and one taken - should keep what the relay said", log: sent + `{"msg":"received","type":"OK","request":"r1","accepted":false,"says":"blocked"}` + "\n" + `{"msg":"received","type":"OK","request":"r2","accepted":true,"says":""}` + "\n", expectedOutput: Progress{Purchases: []Purchase{{Number: 1, Invoice: "h1"}}, Sent: []string{"r1"}, Refused: map[string]string{"r1": "blocked"}}},
		{name: "log cannot be read - should say so", expectedError: "read the log of app: refused"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := NewManager(&watchRunner{replies: map[string]string{"logs deploy/app": tc.log}}, Options{Kubeconfig: membersKC})
			output, err := m.Progress(context.Background(), "a21-demo")
			if tc.expectedError != "" {
				require.EqualError(t, err, tc.expectedError)
			} else {
				require.NoError(t, err)
			}
			assert.Equal(t, tc.expectedOutput, output)
		})
	}
}

func TestObservation_Ends(t *testing.T) {
	over := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)
	one := func(belief app.Belief) Purchase {
		return Purchase{Number: 1, Invoice: "0123456789", Belief: belief, Because: "x", Over: over}
	}
	mistake := func(belief, what, next string) []Light {
		return []Light{{Level: lights.Danger, At: over, What: what, Who: "the app, purchase 1, invoice 01234567", Evidence: []string{`by its log it believes "` + belief + `", because: x`}, Next: next}}
	}
	const (
		notKnowing = "the invoice is paid, and the app is done with it without knowing that"
		payAgain   = "its user is told that it failed, or pays again"
	)
	other := Purchase{Number: 2, Invoice: "other", Belief: app.Paid, Over: over}
	for _, tc := range []struct {
		name             string
		purchases        []Purchase
		paid             bool
		until            time.Duration
		expectedMistakes []Light
		expectedUnpaid   []string
	}{
		{name: "paid and known - should agree", purchases: []Purchase{one(app.Paid)}, paid: true, until: time.Minute},
		{name: "paid and not known - should be a danger", purchases: []Purchase{one(app.Unknown)}, paid: true, until: time.Minute, expectedMistakes: mistake("unknown", notKnowing, payAgain)},
		{name: "paid and taken for not paid - should be a danger", purchases: []Purchase{one(app.NotPaid)}, paid: true, expectedMistakes: mistake("not paid", notKnowing, payAgain)},
		{name: "taken for paid, and no money - should be a danger", purchases: []Purchase{one(app.Paid)}, until: time.Second, expectedMistakes: mistake("paid", "the app believes that the invoice is paid, and no node knows of the money", "its user expects goods that nobody will hand over"), expectedUnpaid: []string{"no payment was made, so nothing could go wrong with one; the app was told: x"}},
		{name: "taken for paid a moment ago - should not accuse the app before a node was asked", purchases: []Purchase{one(app.Paid)}, until: time.Second - 1, expectedUnpaid: []string{"no payment was made, so nothing could go wrong with one; the app was told: x"}},
		{name: "refused, and the app knows - should doubt a run without any payment", purchases: []Purchase{one(app.NotPaid)}, until: time.Minute, expectedUnpaid: []string{"no payment was made, so nothing could go wrong with one; the app was told: x"}},
		{name: "refused beside one that was paid - should agree", purchases: []Purchase{one(app.NotPaid), other}, until: time.Minute},
		{name: "not paid beside one that was, and the app does not know - should doubt it", purchases: []Purchase{one(app.Unknown), other}, until: time.Minute, expectedUnpaid: []string{"purchase 1 was not paid by then, and the app does not know (x); it may still be paid later"}},
		{name: "not over - should wait for it", purchases: []Purchase{{Number: 1, Invoice: "0123456789", Belief: app.Unknown}}, paid: true, until: time.Minute},
	} {
		t.Run(tc.name, func(t *testing.T) {
			seen := observation{progress: Progress{Purchases: tc.purchases}, summary: WatchSummary{Paid: map[string]bool{"other": true}, Until: over.Add(tc.until)}}
			if tc.paid {
				seen.summary.Paid["0123456789"] = true
			}
			assert.Equal(t, tc.expectedMistakes, seen.mistakes())
			assert.Equal(t, tc.expectedUnpaid, seen.unpaid())
		})
	}
}

func TestAsk_EndsDiffer(t *testing.T) {
	over := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)
	progress := Progress{Purchases: []Purchase{{Number: 1, Invoice: "h1", Belief: app.Unknown, Because: "no answer within 3s", Over: over}}}
	bench := &fakeBench{progress: progress, summary: WatchSummary{Paid: map[string]bool{"h1": true}}}
	question := Question{buys: 1, For: time.Millisecond, StayOff: []lights.Level{lights.Danger}}
	var reported []Light
	output, err := ask(context.Background(), bench, question, AskOptions{Report: func(l Light) { reported = append(reported, l) }}, func(string) {})
	require.NoError(t, err)
	expected := observation{progress: progress, summary: bench.summary}.mistakes()
	require.Len(t, expected, 1)
	assert.Equal(t, expected, reported)
	assert.Equal(t, Finding{Namespace: "a21-q", Against: expected, Progress: progress, Summary: WatchSummary{Danger: 1, Paid: map[string]bool{"h1": true}}}, output)
}

func TestParseQuestion_Shipped(t *testing.T) {
	files, err := filepath.Glob("../questions/*.yaml")
	require.NoError(t, err)
	require.NotEmpty(t, files)
	for _, file := range files {
		t.Run(filepath.Base(file), func(t *testing.T) {
			raw, err := os.ReadFile(file)
			require.NoError(t, err)
			_, err = ParseQuestion(raw)
			require.NoError(t, err)
		})
	}
}

type fakeBench struct {
	calls                   []string
	summary                 WatchSummary
	lights                  []Light
	upErr, addErr, watchErr error
	downErr                 error
	failing                 string
	endsAtOnce              bool
	watching                bool
	downCtx                 error
	unread                  error
	progress                Progress
	purchases               int
}

func (f *fakeBench) Up(_ context.Context, opts UpOptions) (Env, error) {
	f.calls = append(f.calls, "up "+opts.Parts.String())
	return Env{Namespace: "a21-q"}, f.upErr
}

func (f *fakeBench) Add(_ context.Context, ns string, opts AddOptions) (Env, error) {
	call := "add " + opts.Part + " to " + ns
	if f.watching {
		call += " while watching"
	}
	f.calls = append(f.calls, call)
	if opts.Part == f.failing {
		return Env{}, f.addErr
	}
	return Env{}, nil
}

func (f *fakeBench) Watch(ctx context.Context, _ string, opts WatchOptions) (WatchSummary, error) {
	f.purchases = opts.Purchases
	if f.endsAtOnce {
		return f.summary, f.watchErr
	}
	f.watching = true
	for _, l := range f.lights {
		opts.Report(l)
	}
	opts.Ready()
	<-ctx.Done()
	return f.summary, f.watchErr
}

func (f *fakeBench) Progress(context.Context, string) (Progress, error) {
	return f.progress, f.unread
}

func (f *fakeBench) Down(ctx context.Context, ns string, opts DownOptions) error {
	f.calls = append(f.calls, "down "+ns)
	f.downCtx = ctx.Err()
	return f.downErr
}

func TestAsk(t *testing.T) {
	danger, watch := Light{Level: lights.Danger, What: "d"}, Light{Level: lights.Watch, What: "w"}
	question := Question{
		Parts: Parts{{Name: "strfry"}}, Add: []AddOptions{{Part: "bad"}, {Part: "alby-hub"}}, App: AddOptions{Part: "app"},
		Purchases: 1, buys: 2, For: 20 * time.Millisecond, StayOff: []lights.Level{lights.Danger}, planned: []plannedStep{{"bad", 1, "drop"}, {"bad", 2, "delay"}},
	}
	both := map[string]bool{"h1": true, "h2": true}
	over := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)
	good := WatchSummary{Requests: 2, Acted: map[string][]int{"bad": {2, 1}}, Paid: both, Until: over.Add(time.Second)}
	done := func(number int) Purchase {
		return Purchase{Number: number, Invoice: fmt.Sprintf("h%d", number), Belief: app.Paid, Over: over}
	}
	refused := func(number int) Purchase {
		return Purchase{Number: number, Invoice: fmt.Sprintf("h%d", number), Belief: app.NotPaid, Because: "QUOTA_EXCEEDED", Over: over}
	}
	twoDone := Progress{Purchases: []Purchase{done(1), done(2)}}
	all := []string{"up strfry", "add bad to a21-q", "add alby-hub to a21-q", "add app to a21-q while watching", "down a21-q"}
	boom := errors.New("boom")
	for _, tc := range []struct {
		name             string
		bench            *fakeBench
		keep             bool
		stopped          bool
		expectedCalls    []string
		expectedFinding  Finding
		expectedReported []Light
		expectedError    string
	}{
		{name: "nothing came on - should watch before the app starts and take the lab down", bench: &fakeBench{progress: twoDone, summary: good}, expectedCalls: all, expectedFinding: Finding{Namespace: "a21-q", Summary: good, Progress: twoDone}},
		{name: "lights came on - should hold only those against it that should stay off", bench: &fakeBench{progress: twoDone, summary: good, lights: []Light{watch, danger}}, expectedCalls: all, expectedFinding: Finding{Namespace: "a21-q", Summary: good, Progress: twoDone, Against: []Light{danger}}, expectedReported: []Light{watch, danger}},
		{name: "keep - should leave the lab", bench: &fakeBench{progress: twoDone, summary: good}, keep: true, expectedCalls: all[:4], expectedFinding: Finding{Namespace: "a21-q", Summary: good, Progress: twoDone}},
		{
			name: "one step never acted, a purchase never began, something was hidden - should doubt the run", bench: &fakeBench{progress: Progress{Purchases: []Purchase{done(1), {Number: 2, Invoice: "h2"}}}, summary: WatchSummary{Paid: both, Open: 3, Blinds: 1, Acted: map[string][]int{"bad": {1}, "other": {2}}}}, expectedCalls: all,
			expectedFinding: Finding{Namespace: "a21-q", Progress: Progress{Purchases: []Purchase{done(1), {Number: 2, Invoice: "h2"}}}, Summary: WatchSummary{Paid: both, Open: 3, Blinds: 1, Acted: map[string][]int{"bad": {1}, "other": {2}}}, Doubts: []string{
				"step 2 of bad (delay) never acted, so the trouble it stands for did not happen",
				"by its own log, which a restart empties, the app asked for 2 of 2 payments and was done with 1 after 20ms; give it more time with for, or look there for why it did not ask",
				"the end of 3 requests or payments was not known yet; watch longer with for",
				"a21 could not see everything, so a light may be missing",
			}},
		},
		{
			name: "nobody was paid - should doubt the run", expectedCalls: all,
			bench:           &fakeBench{summary: WatchSummary{Acted: good.Acted}, progress: Progress{Purchases: []Purchase{refused(1), refused(2)}}},
			expectedFinding: Finding{Namespace: "a21-q", Summary: WatchSummary{Acted: good.Acted}, Progress: Progress{Purchases: []Purchase{refused(1), refused(2)}}, Doubts: []string{"no payment was made, so nothing could go wrong with one; the app was told: QUOTA_EXCEEDED"}},
		},
		{
			name: "requests that a21 never saw - should doubt the run for each, with what a relay said", expectedCalls: all,
			bench: &fakeBench{
				summary:  WatchSummary{Seen: map[string]bool{"seen01234": true}, Acted: good.Acted, Paid: both},
				progress: Progress{Purchases: twoDone.Purchases, Sent: []string{"seen01234", "refused0123", "lost01234"}, Refused: map[string]string{"refused0123": "blocked: no"}},
			},
			expectedFinding: Finding{
				Namespace: "a21-q", Summary: WatchSummary{Seen: map[string]bool{"seen01234": true}, Acted: good.Acted, Paid: both},
				Progress: Progress{Purchases: twoDone.Purchases, Sent: []string{"seen01234", "refused0123", "lost01234"}, Refused: map[string]string{"refused0123": "blocked: no"}},
				Doubts: []string{
					`the app sent request refused0 and a21 saw it on no relay; a relay refused it: "blocked: no"`,
					"the app sent request lost0123 and a21 saw it on no relay",
				},
			},
		},
		{name: "log of the app cannot be read - should doubt the run", bench: &fakeBench{progress: twoDone, summary: good, unread: boom}, expectedCalls: all, expectedFinding: Finding{Namespace: "a21-q", Summary: good, Progress: twoDone, Doubts: []string{"a21 cannot tell how far the app got: boom"}}},
		{name: "lab does not start - should have nothing to take down", bench: &fakeBench{upErr: boom}, expectedCalls: all[:1], expectedError: "boom"},
		{name: "part does not start - should take the lab down", bench: &fakeBench{addErr: boom, failing: "alby-hub"}, expectedCalls: []string{all[0], all[1], all[2], all[4]}, expectedFinding: Finding{Namespace: "a21-q"}, expectedError: "boom"},
		{name: "app does not start - should end the watch and take the lab down", bench: &fakeBench{addErr: boom, failing: "app"}, expectedCalls: all, expectedFinding: Finding{Namespace: "a21-q"}, expectedError: "boom"},
		{name: "lab goes away before the watch sees it - should not start the app", bench: &fakeBench{endsAtOnce: true, watchErr: ErrWatchEnded}, expectedCalls: []string{all[0], all[1], all[2], all[4]}, expectedFinding: Finding{Namespace: "a21-q"}, expectedError: "the watch ends here"},
		{name: "lab cannot be taken down - should say so beside the finding", bench: &fakeBench{progress: twoDone, summary: good, downErr: boom}, expectedCalls: all, expectedFinding: Finding{Namespace: "a21-q", Summary: good, Progress: twoDone}, expectedError: "take down a21-q: boom"},
		{name: "stopped by the user - should still take the lab down", bench: &fakeBench{progress: twoDone, summary: good}, stopped: true, expectedCalls: all, expectedFinding: Finding{Namespace: "a21-q", Summary: good}, expectedError: "context canceled"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			q := question
			if tc.stopped {
				q.For = time.Minute
				time.AfterFunc(20*time.Millisecond, cancel)
			}
			var reported []Light
			output, err := ask(ctx, tc.bench, q, AskOptions{Keep: tc.keep, Report: func(l Light) { reported = append(reported, l) }}, func(string) {})
			if tc.expectedError != "" {
				require.EqualError(t, err, tc.expectedError)
			} else {
				require.NoError(t, err)
			}
			assert.Equal(t, tc.expectedFinding, output)
			assert.Equal(t, tc.expectedCalls, tc.bench.calls)
			assert.Equal(t, tc.expectedReported, reported)
			assert.NoError(t, tc.bench.downCtx)
			if tc.bench.watching {
				assert.Equal(t, question.Purchases, tc.bench.purchases)
			}
		})
	}
}

// haltedCreate is a kubectl that Ctrl-C stops while it makes a namespace. mark says whose namespace is there afterwards.
type haltedCreate struct {
	interrupt context.CancelFunc
	mark      func(created string) string
	getErr    error
	deleted   bool
	created   string
}

func (r *haltedCreate) RunInput(_ context.Context, stdin []byte, _ string, _ ...string) ([]byte, error) {
	var made struct {
		Metadata struct {
			Annotations map[string]string `json:"annotations"`
		} `json:"metadata"`
	}
	if err := json.Unmarshal(stdin, &made); err != nil {
		return nil, err
	}
	r.created = made.Metadata.Annotations[markAnnotation]
	r.interrupt()
	return nil, errors.New("signal: interrupt")
}

func (r *haltedCreate) Run(ctx context.Context, _ string, args ...string) ([]byte, error) {
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	call := strings.Join(args, " ")
	if strings.Contains(call, "delete namespace a21-q ") {
		r.deleted = true
		return nil, nil
	}
	if strings.Contains(call, "get namespace a21-q ") {
		return []byte(r.mark(r.created)), r.getErr
	}
	return nil, errors.New("unexpected " + call)
}

func TestManager_Up_InterruptedCreate(t *testing.T) {
	for _, tc := range []struct {
		name            string
		mark            func(created string) string
		getErr          error
		expectedDeleted bool
		expectedError   string
	}{
		{name: "made all the same - should delete it", mark: func(created string) string { return created }, expectedDeleted: true, expectedError: "create namespace a21-q: signal: interrupt"},
		{name: "not made - should have nothing to delete", mark: func(string) string { return "" }, expectedError: "create namespace a21-q: signal: interrupt"},
		{name: "one of another run - should leave it", mark: func(string) string { return "other" }, expectedError: "create namespace a21-q: signal: interrupt"},
		{name: "cannot be told - should say that it may be left", mark: func(string) string { return "" }, getErr: errors.New("refused"), expectedError: "create namespace a21-q: signal: interrupt\na21-q may be left behind: refused"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			runner := &haltedCreate{interrupt: cancel, mark: tc.mark, getErr: tc.getErr}
			parts, err := ParseParts("strfry")
			require.NoError(t, err)
			_, err = NewManager(runner, Options{Kubeconfig: membersKC}).Up(ctx, UpOptions{RunID: "q", Parts: parts})
			require.EqualError(t, err, tc.expectedError)
			assert.Equal(t, tc.expectedDeleted, runner.deleted)
			assert.NotEmpty(t, runner.created)
		})
	}
}
