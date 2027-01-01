package lab

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"slices"
	"time"

	"github.com/gugabfigueiredo/area21/internal/app"
	"github.com/gugabfigueiredo/area21/internal/lights"
	"github.com/gugabfigueiredo/area21/versions"
)

const (
	downLimit = 3 * time.Minute
	// shopKnowsWithin is how long a node gets to report a payment that the app was told about.
	shopKnowsWithin = time.Second
)

// Verdict is how a case ended. It is empty when the run stopped before the end.
type Verdict string

const (
	Passed       Verdict = "passed"
	Failed       Verdict = "failed"
	Inconclusive Verdict = "inconclusive"
)

// TestOptions configures one run of a case. Keep leaves the lab running afterwards.
type TestOptions struct {
	RunID    string
	Keep     bool
	Manifest versions.Manifest
	ChartsFS fs.FS
	Report   func(Light)
	// Began is told the namespace of the lab once its first parts run.
	Began func(namespace string)
}

// TestResult is what a run showed. Wrong lists what was not as expected, Doubts why the run may not show what happened.
type TestResult struct {
	Namespace string
	Verdict   Verdict
	Actual    Outcome
	Wrong     []string
	Doubts    []string
	Summary   WatchSummary
	Progress  Progress
}

type bench interface {
	Up(ctx context.Context, opts UpOptions) (Env, error)
	Add(ctx context.Context, namespace string, opts AddOptions) (Env, error)
	Watch(ctx context.Context, namespace string, opts WatchOptions) (WatchSummary, error)
	Progress(ctx context.Context, namespace string) (Progress, error)
	Stop(ctx context.Context, namespace, name string) (Stopped, error)
	Start(ctx context.Context, namespace, name string) error
	Down(ctx context.Context, namespace string, opts DownOptions) error
}

// Test starts a lab for a case, lets its app act while it watches, compares the end with what was expected, and takes the lab down.
func (m *Manager) Test(ctx context.Context, tc TestCase, opts TestOptions) (TestResult, error) {
	return runCase(ctx, m, tc, opts, m.opts.Notice)
}

func runCase(ctx context.Context, b bench, tc TestCase, opts TestOptions, notice func(string)) (result TestResult, err error) {
	notice("starting a lab with " + tc.Parts.String())
	env, err := b.Up(ctx, UpOptions{RunID: opts.RunID, Parts: tc.Parts, Manifest: opts.Manifest, ChartsFS: opts.ChartsFS})
	if err != nil {
		return TestResult{}, err
	}
	result.Namespace = env.Namespace
	if opts.Began != nil {
		opts.Began(env.Namespace)
	}
	if !opts.Keep {
		defer func() {
			clean, cancel := context.WithTimeout(context.WithoutCancel(ctx), downLimit)
			defer cancel()
			if gone := b.Down(clean, env.Namespace, DownOptions{}); gone != nil {
				err = errors.Join(err, fmt.Errorf("take down %s: %w", env.Namespace, gone))
			}
		}()
	}
	add := func(ctx context.Context, part AddOptions) error {
		notice("adding " + cmp.Or(part.Name, part.Part))
		part.Manifest, part.ChartsFS = opts.Manifest, opts.ChartsFS
		_, err := b.Add(ctx, env.Namespace, part)
		return err
	}
	for _, part := range tc.Add {
		if err := add(ctx, part); err != nil {
			return result, err
		}
	}
	seen, err := observe(ctx, b, tc, env.Namespace, func(ctx context.Context) error { return add(ctx, tc.App) }, opts.Report, notice)
	result.Summary = seen.summary
	if err != nil {
		return result, err
	}
	for _, light := range seen.mistakes() {
		opts.Report(light)
		result.Summary.Danger++
	}
	result.Progress = seen.progress
	tc.judge(&result, seen)
	return result, nil
}

type observation struct {
	summary  WatchSummary
	progress Progress
	outages  []outageSeen
	unread   error
}

// observe watches from before the app starts, so that nothing it does is missed.
func observe(ctx context.Context, b bench, tc TestCase, namespace string, start func(context.Context) error, report func(Light), notice func(string)) (observation, error) {
	watching, stop := context.WithCancel(ctx)
	defer stop()
	ready, ended := make(chan struct{}), make(chan struct{})
	var seen observation
	var watchErr error
	go func() {
		defer close(ended)
		seen.summary, watchErr = b.Watch(watching, namespace, WatchOptions{Purchases: tc.buys, App: AppPart, Report: report, Ready: func() { close(ready) }})
	}()
	var startErr error
	select {
	case <-ended:
	case <-ready:
		if startErr = start(watching); startErr == nil {
			notice(fmt.Sprintf("the app is running; watching for %s", tc.For))
			over := time.After(tc.For)
			outages, cut := context.WithCancel(watching)
			broken, done := make(chan struct{}), make(chan struct{})
			go func() {
				defer close(done)
				if seen.outages, startErr = runOutages(outages, b, namespace, tc.During, notice); startErr != nil {
					close(broken)
				}
			}()
			select {
			case <-ended:
			case <-ctx.Done():
			case <-broken:
			case <-over:
				seen.progress, seen.unread = b.Progress(ctx, namespace)
			}
			cut()
			<-done
		}
	}
	stop()
	<-ended
	return seen, errors.Join(startErr, watchErr, ctx.Err())
}

// judge compares the end of a run with what was expected. Too much of something is a failure whatever is in doubt,
// but too little of it can be the fault of the run, so with a doubt that proves nothing.
func (tc TestCase) judge(result *TestResult, seen observation) {
	actual, expected := seen.outcome(result.Summary), tc.Expected
	var tooMuch, tooLittle []string
	compare := func(what string, got, want int) {
		line := fmt.Sprintf("%s: %d, and %d expected", what, got, want)
		switch {
		case got > want:
			tooMuch = append(tooMuch, line)
		case got < want:
			tooLittle = append(tooLittle, line)
		}
	}
	compare("purchases that were paid", actual.Paid, expected.Paid)
	compare("purchases that the app believes are paid", actual.BelievedPaid, expected.BelievedPaid)
	if actual.WorseThan(expected) {
		tooMuch = append(tooMuch, fmt.Sprintf("the worst light is %s, and %s expected", actual.WorstLight, expected.WorstLight))
	}
	if wrong, allowed := len(seen.mistakes()), max(expected.Paid-expected.BelievedPaid, expected.BelievedPaid-expected.Paid); wrong > allowed {
		tooMuch = append(tooMuch, fmt.Sprintf("purchases that the app is wrong about: %d, and %d expected", wrong, allowed))
	}
	result.Actual, result.Doubts = actual, tc.doubts(seen)
	result.Wrong = append(tooMuch, tooLittle...)
	switch {
	case len(tooMuch) > 0:
		result.Verdict = Failed
	case len(result.Doubts) > 0:
		result.Verdict = Inconclusive
	case len(tooLittle) > 0:
		result.Verdict = Failed
	default:
		result.Verdict = Passed
	}
}

func (seen observation) outcome(s WatchSummary) Outcome {
	out := Outcome{WorstLight: NoLight}
	for _, p := range seen.progress.Purchases {
		if seen.summary.Paid[p.Invoice] {
			out.Paid++
		}
		if p.Belief == app.Paid {
			out.BelievedPaid++
		}
	}
	switch {
	case s.Harm > 0:
		out.WorstLight = lights.Harm
	case s.Danger > 0:
		out.WorstLight = lights.Danger
	case s.Watch > 0:
		out.WorstLight = lights.Watch
	}
	return out
}

// mistakes compares the two ends of each purchase: what a node knows about the money, and what the app believes when it is done.
func (seen observation) mistakes() []Light {
	var out []Light
	for _, p := range seen.progress.Purchases {
		light := Light{
			Level: lights.Danger, At: p.Over, Who: fmt.Sprintf("the app, purchase %d, invoice %.8s", p.Number, p.Invoice),
			Evidence: []string{fmt.Sprintf("by its log it believes %q, because: %s", p.Belief, p.Because)},
		}
		paid := seen.summary.Paid[p.Invoice]
		switch {
		case p.Over.IsZero() || paid == (p.Belief == app.Paid):
			continue
		case paid:
			light.What = "the invoice is paid, and the app is done with it without knowing that"
			light.Next = "its user is told that it failed, or pays again"
		case seen.summary.Until.Sub(p.Over) < shopKnowsWithin:
			continue
		default:
			light.What = "the app believes that the invoice is paid, and no node knows of the money"
			light.Next = "its user expects goods that nobody will hand over"
		}
		out = append(out, light)
	}
	return out
}

// unsettled lists the purchases that were not paid at the end of the run and may be a moment later.
func (seen observation) unsettled() []string {
	var out []string
	for _, p := range seen.progress.Purchases {
		if p.Over.IsZero() || seen.summary.Paid[p.Invoice] {
			continue
		}
		switch {
		case p.Belief == app.Paid && seen.summary.Until.Sub(p.Over) < shopKnowsWithin:
			out = append(out, fmt.Sprintf("the app took purchase %d for paid just before the end, and no node was asked since; watch longer with for", p.Number))
		case seen.summary.Waiting[p.Invoice] || seen.summary.Waiting[""]:
			out = append(out, fmt.Sprintf("purchase %d was not paid by then, and the app is done with it (%s); a relay may still have a request that the wallet did not refuse, so it may be paid later", p.Number, p.Because))
		}
	}
	return out
}

// doubts lists why a run may not show what it was meant to show.
func (tc TestCase) doubts(seen observation) []string {
	var out []string
	s := seen.summary
	for _, p := range tc.planned {
		switch {
		case slices.Contains(s.Acted[p.relay], p.step):
		case slices.Contains(s.Missed[p.relay], p.step):
			out = append(out, fmt.Sprintf("step %d of %s (%s) acted on messages of others, or on one that does not tell whose it is, so the app may not have had the trouble it stands for", p.step, p.relay, p.do))
		default:
			out = append(out, fmt.Sprintf("step %d of %s (%s) never acted, so the trouble it stands for did not happen", p.step, p.relay, p.do))
		}
	}
	out = append(out, tc.outageDoubts(seen)...)
	switch {
	case seen.unread != nil:
		out = append(out, fmt.Sprintf("a21 cannot tell how far the app got: %v", seen.unread))
	case seen.progress.over() < tc.buys:
		out = append(out, fmt.Sprintf("by its own log, which a restart empties, the app asked for %d of %d payments and was done with %d after %s; give it more time with for, or look there for why it did not ask", len(seen.progress.Purchases), tc.buys, seen.progress.over(), tc.For))
	}
	if slices.Contains(s.Restarted, AppPart) {
		out = append(out, "the app was started again, and its log does not show what it did before")
	}
	out = append(out, seen.unsettled()...)
	for _, id := range seen.progress.Sent {
		if s.Seen[id] {
			continue
		}
		doubt := fmt.Sprintf("the app sent request %.8s and a21 saw it on no relay", id)
		if says, ok := seen.progress.Refused[id]; ok {
			doubt += fmt.Sprintf("; a relay refused it: %q", says)
		}
		out = append(out, doubt)
	}
	if s.Open > 0 {
		out = append(out, fmt.Sprintf("the end of %d requests or payments was not known yet; watch longer with for", s.Open))
	}
	if !s.Known {
		out = append(out, "a21 never read the connection of the app, so it cannot tell its payments from those of others")
	}
	if s.Blinds > 0 {
		out = append(out, "a21 could not see everything, so a light may be missing")
	}
	return out
}
