package lab

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/gugabfigueiredo/area21/internal/app"
	"github.com/gugabfigueiredo/area21/internal/lights"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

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
		{name: "asked for twice and over - should count it once, with the last belief", log: sent + strings.Replace(sent, "r1", "r9", 1) + believes + over + "not json\n", expectedOutput: Progress{Purchases: []Purchase{{Number: 1, Invoice: "h1", Belief: app.Paid, Because: "preimage", Over: at}}, Sent: []string{"r1", "r9"}, Refused: none}},
		{name: "asked for again later - should keep the time of the first", log: `{"time":"2026-12-30T12:00:00Z","msg":"sent","purchase":1,"method":"pay_invoice","request":"r1","invoice":"h1"}` + "\n" + `{"time":"2026-12-30T12:00:09Z","msg":"sent","purchase":1,"method":"pay_invoice","request":"r2","invoice":"h1"}` + "\n", expectedOutput: Progress{Purchases: []Purchase{{Number: 1, Invoice: "h1", Asked: at}}, Sent: []string{"r1", "r2"}, Refused: none}},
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

func TestTestCase_Judge(t *testing.T) {
	over := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)
	buy := func(number int, belief app.Belief) Purchase {
		return Purchase{Number: number, Invoice: fmt.Sprintf("invoice-%d", number), Belief: belief, Because: "x", Over: over}
	}
	type summary = WatchSummary
	first, both := map[string]bool{"invoice-1": true}, map[string]bool{"invoice-1": true, "invoice-2": true}
	waiting, unread := map[string]bool{"invoice-1": true}, map[string]bool{"": true}
	later := over.Add(time.Minute)
	const (
		notAsked  = "by its own log, which a restart empties, the app asked for 0 of 1 payments and was done with 0 after 0s; give it more time with for, or look there for why it did not ask"
		mayBePaid = "purchase 1 was not paid by then, and the app is done with it (x); a relay may still have a request that the wallet did not refuse, so it may be paid later"
	)
	for _, tc := range []struct {
		name            string
		expected        Outcome
		purchases       []Purchase
		summary         summary
		unknown         bool
		expectedVerdict Verdict
		expectedActual  Outcome
		expectedWrong   []string
		expectedDoubts  []string
	}{
		{name: "paid and known - should pass", expected: Outcome{1, 1, NoLight}, purchases: []Purchase{buy(1, app.Paid)}, summary: summary{Paid: first, Until: later}, expectedVerdict: Passed, expectedActual: Outcome{1, 1, NoLight}},
		{name: "milder light than allowed - should pass", expected: Outcome{1, 1, lights.Danger}, purchases: []Purchase{buy(1, app.Paid)}, summary: summary{Paid: first, Watch: 1, Until: later}, expectedVerdict: Passed, expectedActual: Outcome{1, 1, lights.Watch}},
		{name: "refused as expected - should pass", expected: Outcome{0, 0, NoLight}, purchases: []Purchase{buy(1, app.NotPaid)}, summary: summary{Until: later}, expectedVerdict: Passed, expectedActual: Outcome{0, 0, NoLight}},
		{name: "request lost for good - should pass when no payment is expected", expected: Outcome{0, 0, NoLight}, purchases: []Purchase{buy(1, app.Unknown)}, summary: summary{Until: later}, expectedVerdict: Passed, expectedActual: Outcome{0, 0, NoLight}},
		{name: "request that a relay still has - should prove nothing about a payment that is not to happen", expected: Outcome{0, 0, NoLight}, purchases: []Purchase{buy(1, app.Unknown)}, summary: summary{Waiting: waiting, Until: later}, expectedVerdict: Inconclusive, expectedActual: Outcome{0, 0, NoLight}, expectedDoubts: []string{mayBePaid}},
		{name: "earlier request still at a relay and a later one refused - should prove nothing either", expected: Outcome{0, 0, NoLight}, purchases: []Purchase{buy(1, app.NotPaid)}, summary: summary{Waiting: waiting, Until: later}, expectedVerdict: Inconclusive, expectedActual: Outcome{0, 0, NoLight}, expectedDoubts: []string{mayBePaid}},
		{name: "request that a21 cannot read still at a relay - should prove nothing, because it may be for this one", expected: Outcome{0, 0, NoLight}, purchases: []Purchase{buy(1, app.NotPaid)}, summary: summary{Waiting: unread, Until: later}, expectedVerdict: Inconclusive, expectedActual: Outcome{0, 0, NoLight}, expectedDoubts: []string{mayBePaid}},
		{name: "request for another invoice still at a relay - should pass", expected: Outcome{0, 0, NoLight}, purchases: []Purchase{buy(1, app.NotPaid)}, summary: summary{Waiting: map[string]bool{"invoice-9": true}, Until: later}, expectedVerdict: Passed, expectedActual: Outcome{0, 0, NoLight}},
		{name: "app started again - should prove nothing, because its log is not whole", expected: Outcome{1, 1, lights.Watch}, purchases: []Purchase{buy(1, app.Paid)}, summary: summary{Paid: first, Watch: 1, Restarted: []string{"strfry", "app"}, Until: later}, expectedVerdict: Inconclusive, expectedActual: Outcome{1, 1, lights.Watch}, expectedDoubts: []string{"the app was started again, and its log does not show what it did before"}},
		{name: "another part started again - should pass", expected: Outcome{1, 1, lights.Watch}, purchases: []Purchase{buy(1, app.Paid)}, summary: summary{Paid: first, Watch: 1, Restarted: []string{"strfry"}, Until: later}, expectedVerdict: Passed, expectedActual: Outcome{1, 1, lights.Watch}},
		{name: "app to believe in a payment that never came - should pass when it does", expected: Outcome{0, 1, lights.Danger}, purchases: []Purchase{buy(1, app.Paid)}, summary: summary{Danger: 1, Until: later}, expectedVerdict: Passed, expectedActual: Outcome{0, 1, lights.Danger}},
		{name: "app wrong as expected - should pass", expected: Outcome{1, 0, lights.Danger}, purchases: []Purchase{buy(1, app.Unknown)}, summary: summary{Paid: first, Danger: 1, Until: later}, expectedVerdict: Passed, expectedActual: Outcome{1, 0, lights.Danger}},
		{name: "refused and a payment was expected - should fail", expected: Outcome{1, 1, NoLight}, purchases: []Purchase{buy(1, app.NotPaid)}, summary: summary{Until: later}, expectedVerdict: Failed, expectedActual: Outcome{0, 0, NoLight}, expectedWrong: []string{"purchases that were paid: 0, and 1 expected", "purchases that the app believes are paid: 0, and 1 expected"}},
		{name: "too little and something in doubt - should prove nothing", expected: Outcome{1, 1, NoLight}, summary: summary{Until: later}, expectedVerdict: Inconclusive, expectedActual: Outcome{0, 0, NoLight}, expectedWrong: []string{"purchases that were paid: 0, and 1 expected", "purchases that the app believes are paid: 0, and 1 expected"}, expectedDoubts: []string{notAsked}},
		{name: "as expected and something in doubt - should prove nothing", expected: Outcome{1, 1, NoLight}, purchases: []Purchase{buy(1, app.Paid)}, summary: summary{Paid: first, Blinds: 1, Until: later}, expectedVerdict: Inconclusive, expectedActual: Outcome{1, 1, NoLight}, expectedDoubts: []string{"a21 could not see everything, so a light may be missing"}},
		{name: "worse light and something in doubt - should fail all the same", expected: Outcome{1, 1, lights.Watch}, purchases: []Purchase{buy(1, app.Paid)}, summary: summary{Paid: first, Danger: 1, Watch: 2, Blinds: 1, Until: later}, expectedVerdict: Failed, expectedActual: Outcome{1, 1, lights.Danger}, expectedWrong: []string{"the worst light is danger, and watch expected"}, expectedDoubts: []string{"a21 could not see everything, so a light may be missing"}},
		{name: "harm - should be worse than an allowed danger", expected: Outcome{1, 1, lights.Danger}, purchases: []Purchase{buy(1, app.Paid)}, summary: summary{Paid: first, Harm: 1, Danger: 1, Until: later}, expectedVerdict: Failed, expectedActual: Outcome{1, 1, lights.Harm}, expectedWrong: []string{"the worst light is harm, and danger expected"}},
		{name: "paid where nobody was to pay, and something in doubt - should fail all the same", expected: Outcome{0, 0, NoLight}, purchases: []Purchase{buy(1, app.Paid)}, summary: summary{Paid: first, Blinds: 1, Until: later}, expectedVerdict: Failed, expectedActual: Outcome{1, 1, NoLight}, expectedWrong: []string{"purchases that were paid: 1, and 0 expected", "purchases that the app believes are paid: 1, and 0 expected"}, expectedDoubts: []string{"a21 could not see everything, so a light may be missing"}},
		{name: "wrong about two purchases with fitting totals - should fail", expected: Outcome{1, 1, lights.Danger}, purchases: []Purchase{buy(1, app.Unknown), buy(2, app.Paid)}, summary: summary{Paid: first, Danger: 2, Until: later}, expectedVerdict: Failed, expectedActual: Outcome{1, 1, lights.Danger}, expectedWrong: []string{"purchases that the app is wrong about: 2, and 0 expected"}},
		{name: "taken for paid a moment before the end - should not accuse the app", expected: Outcome{1, 1, NoLight}, purchases: []Purchase{buy(1, app.Paid)}, summary: summary{Until: over.Add(time.Second - 1)}, expectedVerdict: Inconclusive, expectedActual: Outcome{0, 1, NoLight}, expectedWrong: []string{"purchases that were paid: 0, and 1 expected"}, expectedDoubts: []string{"the app took purchase 1 for paid just before the end, and no node was asked since; watch longer with for"}},
		{name: "connection of the app never read - should prove nothing, because lights about others cannot be told apart", expected: Outcome{1, 1, NoLight}, purchases: []Purchase{buy(1, app.Paid)}, summary: summary{Paid: first, Until: later}, unknown: true, expectedVerdict: Inconclusive, expectedActual: Outcome{1, 1, NoLight}, expectedDoubts: []string{"a21 never read the connection of the app, so it cannot tell its payments from those of others"}},
		{name: "invoice of somebody else paid - should not count it", expected: Outcome{1, 1, NoLight}, purchases: []Purchase{buy(1, app.Paid)}, summary: summary{Paid: both, Until: later}, expectedVerdict: Passed, expectedActual: Outcome{1, 1, NoLight}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var output TestResult
			tc.summary.Known = !tc.unknown
			output.Summary = tc.summary
			one := TestCase{Expected: tc.expected, buys: max(len(tc.purchases), 1)}
			one.judge(&output, observation{progress: Progress{Purchases: tc.purchases}, summary: tc.summary})
			assert.Equal(t, TestResult{Verdict: tc.expectedVerdict, Actual: tc.expectedActual, Wrong: tc.expectedWrong, Doubts: tc.expectedDoubts, Summary: tc.summary}, output)
		})
	}
}

func TestObservation_Mistakes(t *testing.T) {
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
	for _, tc := range []struct {
		name             string
		purchases        []Purchase
		paid             bool
		until            time.Duration
		expectedMistakes []Light
	}{
		{name: "paid and known - should agree", purchases: []Purchase{one(app.Paid)}, paid: true, until: time.Minute},
		{name: "paid and not known - should be a danger", purchases: []Purchase{one(app.Unknown)}, paid: true, until: time.Minute, expectedMistakes: mistake("unknown", notKnowing, payAgain)},
		{name: "paid and taken for not paid - should be a danger", purchases: []Purchase{one(app.NotPaid)}, paid: true, expectedMistakes: mistake("not paid", notKnowing, payAgain)},
		{name: "taken for paid, and no money - should be a danger", purchases: []Purchase{one(app.Paid)}, until: time.Second, expectedMistakes: mistake("paid", "the app believes that the invoice is paid, and no node knows of the money", "its user expects goods that nobody will hand over")},
		{name: "taken for paid a moment ago - should not accuse the app before a node was asked", purchases: []Purchase{one(app.Paid)}, until: time.Second - 1},
		{name: "refused, and the app knows - should agree", purchases: []Purchase{one(app.NotPaid)}, until: time.Minute},
		{name: "not over - should wait for it", purchases: []Purchase{{Number: 1, Invoice: "0123456789", Belief: app.Unknown}}, paid: true, until: time.Minute},
	} {
		t.Run(tc.name, func(t *testing.T) {
			seen := observation{progress: Progress{Purchases: tc.purchases}, summary: WatchSummary{Known: true, Paid: map[string]bool{}, Until: over.Add(tc.until)}}
			if tc.paid {
				seen.summary.Paid["0123456789"] = true
			}
			assert.Equal(t, tc.expectedMistakes, seen.mistakes())
		})
	}
}

type fakeBench struct {
	calls                   []string
	summary                 WatchSummary
	lights                  []Light
	upErr, addErr, watchErr error
	downErr, stopErr        error
	startErr                error
	forgets                 bool
	slowStart               bool
	stopTakes               time.Duration
	failing                 string
	endsAtOnce              bool
	watching                bool
	downCtx                 error
	unread                  error
	progress                Progress
	purchases               int
	about                   string
}

func (f *fakeBench) Up(_ context.Context, opts UpOptions) (Env, error) {
	f.calls = append(f.calls, "up "+opts.Parts.String())
	return Env{Namespace: "a21-t"}, f.upErr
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
	f.purchases, f.about = opts.Purchases, opts.App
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

func (f *fakeBench) Stop(_ context.Context, ns, name string) (Stopped, error) {
	f.calls = append(f.calls, "stop "+name+" in "+ns)
	time.Sleep(f.stopTakes)
	return Stopped{Forgets: f.forgets}, f.stopErr
}

func (f *fakeBench) Start(ctx context.Context, ns, name string) error {
	f.calls = append(f.calls, "start "+name+" in "+ns)
	if f.slowStart {
		<-ctx.Done()
		return errors.New("interrupted")
	}
	return f.startErr
}

func (f *fakeBench) Down(ctx context.Context, ns string, opts DownOptions) error {
	f.calls = append(f.calls, "down "+ns)
	f.downCtx = ctx.Err()
	return f.downErr
}

func TestRunCase(t *testing.T) {
	danger, watch := Light{Level: lights.Danger, What: "d"}, Light{Level: lights.Watch, What: "w"}
	one := TestCase{
		Parts: Parts{{Name: "strfry"}}, Add: []AddOptions{{Part: "bad"}, {Part: "alby-hub"}}, App: AddOptions{Part: "app"},
		Expected: Outcome{2, 2, lights.Watch}, buys: 2, For: 20 * time.Millisecond, planned: []plannedStep{{"bad", 1, "drop"}, {"bad", 2, "delay"}},
	}
	both := map[string]bool{"h1": true, "h2": true}
	over := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)
	good := WatchSummary{Known: true, Requests: 2, Acted: map[string][]int{"bad": {2, 1}}, Paid: both, Until: over.Add(time.Second)}
	done := func(number int) Purchase {
		return Purchase{Number: number, Invoice: fmt.Sprintf("h%d", number), Belief: app.Paid, Over: over}
	}
	twoDone := Progress{Purchases: []Purchase{done(1), done(2)}}
	unaware := Progress{Purchases: []Purchase{done(1), {Number: 2, Invoice: "h2", Belief: app.Unknown, Over: over}}}
	lit, oneDanger := good, good
	lit.Watch, lit.Danger, oneDanger.Danger = 1, 1, 1
	all := []string{"up strfry", "add bad to a21-t", "add alby-hub to a21-t", "add app to a21-t while watching", "down a21-t"}
	boom := errors.New("boom")
	for _, tc := range []struct {
		name             string
		bench            *fakeBench
		keep             bool
		during           []PlannedOutage
		stopped          bool
		expectedCalls    []string
		expectedResult   TestResult
		expectedReported []Light
		expectedError    string
	}{
		{name: "nothing came on - should watch before the app starts and take the lab down", bench: &fakeBench{progress: twoDone, summary: good}, expectedCalls: all, expectedResult: TestResult{Namespace: "a21-t", Verdict: Passed, Actual: Outcome{2, 2, NoLight}, Summary: good, Progress: twoDone}},
		{name: "lights came on - should report them and judge by the worst", bench: &fakeBench{progress: twoDone, summary: lit, lights: []Light{watch, danger}}, expectedCalls: all, expectedResult: TestResult{Namespace: "a21-t", Verdict: Failed, Actual: Outcome{2, 2, lights.Danger}, Wrong: []string{"the worst light is danger, and watch expected"}, Summary: lit, Progress: twoDone}, expectedReported: []Light{watch, danger}},
		{name: "app does not know of one payment - should report that as a danger", bench: &fakeBench{progress: unaware, summary: good}, expectedCalls: all, expectedResult: TestResult{Namespace: "a21-t", Verdict: Failed, Actual: Outcome{2, 1, lights.Danger}, Wrong: []string{"the worst light is danger, and watch expected", "purchases that the app is wrong about: 1, and 0 expected", "purchases that the app believes are paid: 1, and 2 expected"}, Summary: oneDanger, Progress: unaware}, expectedReported: observation{progress: unaware, summary: good}.mistakes()},
		{name: "keep - should leave the lab", bench: &fakeBench{progress: twoDone, summary: good}, keep: true, expectedCalls: all[:4], expectedResult: TestResult{Namespace: "a21-t", Verdict: Passed, Actual: Outcome{2, 2, NoLight}, Summary: good, Progress: twoDone}},
		{
			name: "one step never acted, a purchase never began, something was hidden - should doubt the run", bench: &fakeBench{progress: Progress{Purchases: []Purchase{done(1), {Number: 2, Invoice: "h2"}}}, summary: WatchSummary{Known: true, Paid: both, Open: 3, Blinds: 1, Acted: map[string][]int{"bad": {1}, "other": {2}}}}, expectedCalls: all,
			expectedResult: TestResult{Namespace: "a21-t", Progress: Progress{Purchases: []Purchase{done(1), {Number: 2, Invoice: "h2"}}}, Summary: WatchSummary{Known: true, Paid: both, Open: 3, Blinds: 1, Acted: map[string][]int{"bad": {1}, "other": {2}}}, Verdict: Inconclusive, Actual: Outcome{2, 1, NoLight}, Wrong: []string{"purchases that the app believes are paid: 1, and 2 expected"}, Doubts: []string{
				"step 2 of bad (delay) never acted, so the trouble it stands for did not happen",
				"by its own log, which a restart empties, the app asked for 2 of 2 payments and was done with 1 after 20ms; give it more time with for, or look there for why it did not ask",
				"the end of 3 requests or payments was not known yet; watch longer with for",
				"a21 could not see everything, so a light may be missing",
			}},
		},
		{
			name: "step acted on a neighbour only - should doubt the run", bench: &fakeBench{progress: twoDone, summary: WatchSummary{Known: true, Paid: both, Acted: map[string][]int{"bad": {1}}, Missed: map[string][]int{"bad": {2}}}}, expectedCalls: all,
			expectedResult: TestResult{Namespace: "a21-t", Progress: twoDone, Summary: WatchSummary{Known: true, Paid: both, Acted: map[string][]int{"bad": {1}}, Missed: map[string][]int{"bad": {2}}}, Verdict: Inconclusive, Actual: Outcome{2, 2, NoLight}, Doubts: []string{
				"step 2 of bad (delay) acted on messages of others, or on one that does not tell whose it is, so the app may not have had the trouble it stands for",
			}},
		},
		{
			name: "requests that a21 never saw - should doubt the run for each, with what a relay said", expectedCalls: all,
			bench: &fakeBench{
				summary:  WatchSummary{Known: true, Seen: map[string]bool{"seen01234": true}, Acted: good.Acted, Paid: both},
				progress: Progress{Purchases: twoDone.Purchases, Sent: []string{"seen01234", "refused0123", "lost01234"}, Refused: map[string]string{"refused0123": "blocked: no"}},
			},
			expectedResult: TestResult{
				Namespace: "a21-t", Summary: WatchSummary{Known: true, Seen: map[string]bool{"seen01234": true}, Acted: good.Acted, Paid: both},
				Progress: Progress{Purchases: twoDone.Purchases, Sent: []string{"seen01234", "refused0123", "lost01234"}, Refused: map[string]string{"refused0123": "blocked: no"}},
				Verdict:  Inconclusive, Actual: Outcome{2, 2, NoLight},
				Doubts: []string{
					`the app sent request refused0 and a21 saw it on no relay; a relay refused it: "blocked: no"`,
					"the app sent request lost0123 and a21 saw it on no relay",
				},
			},
		},
		{name: "log of the app cannot be read - should doubt the run", bench: &fakeBench{progress: twoDone, summary: good, unread: boom}, expectedCalls: all, expectedResult: TestResult{Namespace: "a21-t", Summary: good, Progress: twoDone, Verdict: Inconclusive, Actual: Outcome{2, 2, NoLight}, Doubts: []string{"a21 cannot tell how far the app got: boom"}}},
		{name: "lab does not start - should have nothing to take down", bench: &fakeBench{upErr: boom}, expectedCalls: all[:1], expectedError: "boom"},
		{name: "part does not start - should take the lab down", bench: &fakeBench{addErr: boom, failing: "alby-hub"}, expectedCalls: []string{all[0], all[1], all[2], all[4]}, expectedResult: TestResult{Namespace: "a21-t"}, expectedError: "boom"},
		{name: "app does not start - should end the watch and take the lab down", bench: &fakeBench{addErr: boom, failing: "app"}, expectedCalls: all, expectedResult: TestResult{Namespace: "a21-t"}, expectedError: "boom"},
		{name: "lab goes away before the watch sees it - should not start the app", bench: &fakeBench{endsAtOnce: true, watchErr: ErrWatchEnded}, expectedCalls: []string{all[0], all[1], all[2], all[4]}, expectedResult: TestResult{Namespace: "a21-t"}, expectedError: "the watch ends here"},
		{name: "part stopped during the case - should start it again before the end", bench: &fakeBench{progress: twoDone, summary: good}, during: []PlannedOutage{{Part: "alby-hub", At: time.Millisecond, For: time.Millisecond}}, expectedCalls: slices.Concat(all[:4], []string{"stop alby-hub in a21-t", "start alby-hub in a21-t"}, all[4:]), expectedResult: TestResult{Namespace: "a21-t", Verdict: Inconclusive, Actual: Outcome{2, 2, NoLight}, Summary: good, Progress: twoDone, Doubts: []string{"the app was not in the middle of a purchase while alby-hub was away, so the outage may not have mattered to it"}}},
		{name: "part does not come back in time - should doubt the run", bench: &fakeBench{progress: twoDone, summary: good, slowStart: true}, during: []PlannedOutage{{Part: "alby-hub", For: time.Millisecond}}, expectedCalls: slices.Concat(all[:4], []string{"stop alby-hub in a21-t", "start alby-hub in a21-t"}, all[4:]), expectedResult: TestResult{Namespace: "a21-t", Verdict: Inconclusive, Actual: Outcome{2, 2, NoLight}, Summary: good, Progress: twoDone, Doubts: []string{"alby-hub did not run again before the end; watch longer with for"}}},
		{name: "part cannot be stopped - should end the case and take the lab down", bench: &fakeBench{progress: twoDone, summary: good, stopErr: boom}, during: []PlannedOutage{{Part: "alby-hub", For: time.Millisecond}}, expectedCalls: slices.Concat(all[:4], []string{"stop alby-hub in a21-t"}, all[4:]), expectedResult: TestResult{Namespace: "a21-t", Summary: good}, expectedError: "boom"},
		{name: "lab cannot be taken down - should say so beside the verdict", bench: &fakeBench{progress: twoDone, summary: good, downErr: boom}, expectedCalls: all, expectedResult: TestResult{Namespace: "a21-t", Verdict: Passed, Actual: Outcome{2, 2, NoLight}, Summary: good, Progress: twoDone}, expectedError: "take down a21-t: boom"},
		{name: "stopped by the user - should still take the lab down", bench: &fakeBench{progress: twoDone, summary: good}, stopped: true, expectedCalls: all, expectedResult: TestResult{Namespace: "a21-t", Summary: good}, expectedError: "context canceled"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			q := one
			q.During = tc.during
			if tc.stopped {
				q.For = time.Minute
				time.AfterFunc(20*time.Millisecond, cancel)
			}
			var reported []Light
			output, err := runCase(ctx, tc.bench, q, TestOptions{Keep: tc.keep, Report: func(l Light) { reported = append(reported, l) }}, func(string) {})
			if tc.expectedError != "" {
				require.EqualError(t, err, tc.expectedError)
			} else {
				require.NoError(t, err)
			}
			assert.Equal(t, tc.expectedResult, output)
			assert.Equal(t, tc.expectedCalls, tc.bench.calls)
			assert.Equal(t, tc.expectedReported, reported)
			assert.NoError(t, tc.bench.downCtx)
			if tc.bench.watching {
				assert.Equal(t, 2, tc.bench.purchases)
				assert.Equal(t, "app", tc.bench.about)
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
