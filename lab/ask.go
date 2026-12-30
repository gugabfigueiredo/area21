package lab

import (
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

// AskOptions configures one run of a question. Keep leaves the lab running afterwards.
type AskOptions struct {
	RunID    string
	Keep     bool
	Manifest versions.Manifest
	ChartsFS fs.FS
	Report   func(Light)
}

// Finding is what a run showed. Against holds the lights that should have stayed off, Doubts why the run does not answer the question.
type Finding struct {
	Namespace string
	Against   []Light
	Doubts    []string
	Summary   WatchSummary
	Progress  Progress
}

type bench interface {
	Up(ctx context.Context, opts UpOptions) (Env, error)
	Add(ctx context.Context, namespace string, opts AddOptions) (Env, error)
	Watch(ctx context.Context, namespace string, opts WatchOptions) (WatchSummary, error)
	Progress(ctx context.Context, namespace string) (Progress, error)
	Down(ctx context.Context, namespace string, opts DownOptions) error
}

// Ask starts a lab for a question, lets its app act while it watches, and takes the lab down again.
func (m *Manager) Ask(ctx context.Context, q Question, opts AskOptions) (Finding, error) {
	return ask(ctx, m, q, opts, m.opts.Notice)
}

func ask(ctx context.Context, b bench, q Question, opts AskOptions, notice func(string)) (found Finding, err error) {
	notice("starting a lab with " + q.Parts.String())
	env, err := b.Up(ctx, UpOptions{RunID: opts.RunID, Parts: q.Parts, Manifest: opts.Manifest, ChartsFS: opts.ChartsFS})
	if err != nil {
		return Finding{}, err
	}
	found.Namespace = env.Namespace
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
		notice("adding " + part.Part)
		part.Manifest, part.ChartsFS = opts.Manifest, opts.ChartsFS
		_, err := b.Add(ctx, env.Namespace, part)
		return err
	}
	for _, part := range q.Add {
		if err := add(ctx, part); err != nil {
			return found, err
		}
	}
	report := func(l Light) {
		opts.Report(l)
		if slices.Contains(q.StayOff, l.Level) {
			found.Against = append(found.Against, l)
		}
	}
	seen, err := observe(ctx, b, q, env.Namespace, func(ctx context.Context) error { return add(ctx, q.App) }, report, notice)
	found.Summary = seen.summary
	if err != nil {
		return found, err
	}
	for _, light := range seen.mistakes() {
		report(light)
		found.Summary.Danger++
	}
	found.Progress, found.Doubts = seen.progress, q.doubts(seen)
	return found, nil
}

type observation struct {
	summary  WatchSummary
	progress Progress
	unread   error
}

// observe watches from before the app starts, so that nothing it does is missed.
func observe(ctx context.Context, b bench, q Question, namespace string, start func(context.Context) error, report func(Light), notice func(string)) (observation, error) {
	watching, stop := context.WithCancel(ctx)
	defer stop()
	ready, ended := make(chan struct{}), make(chan struct{})
	var seen observation
	var watchErr error
	go func() {
		defer close(ended)
		seen.summary, watchErr = b.Watch(watching, namespace, WatchOptions{Purchases: q.Purchases, Report: report, Ready: func() { close(ready) }})
	}()
	var startErr error
	select {
	case <-ended:
	case <-ready:
		if startErr = start(watching); startErr == nil {
			notice(fmt.Sprintf("the app is running; watching for %s", q.For))
			select {
			case <-ended:
			case <-ctx.Done():
			case <-time.After(q.For):
				seen.progress, seen.unread = b.Progress(ctx, namespace)
			}
		}
	}
	stop()
	<-ended
	return seen, errors.Join(startErr, watchErr, ctx.Err())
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

// unpaid lists the payments that never happened without the app knowing it, or all of them when none happened.
func (seen observation) unpaid() []string {
	var out []string
	over, paid := 0, 0
	for _, p := range seen.progress.Purchases {
		switch {
		case p.Over.IsZero():
			continue
		case seen.summary.Paid[p.Invoice]:
			paid++
		case p.Belief == app.Unknown:
			out = append(out, fmt.Sprintf("purchase %d was not paid by then, and the app does not know (%s); it may still be paid later", p.Number, p.Because))
		}
		over++
	}
	if over > 0 && paid == 0 && len(out) == 0 {
		out = append(out, fmt.Sprintf("no payment was made, so nothing could go wrong with one; the app was told: %s", seen.progress.Purchases[0].Because))
	}
	return out
}

// doubts lists why a run in which nothing came on would prove nothing.
func (q Question) doubts(seen observation) []string {
	var out []string
	s := seen.summary
	for _, p := range q.planned {
		if !slices.Contains(s.Acted[p.relay], p.step) {
			out = append(out, fmt.Sprintf("step %d of %s (%s) never acted, so the trouble it stands for did not happen", p.step, p.relay, p.do))
		}
	}
	switch {
	case seen.unread != nil:
		out = append(out, fmt.Sprintf("a21 cannot tell how far the app got: %v", seen.unread))
	case seen.progress.over() < q.buys:
		out = append(out, fmt.Sprintf("by its own log, which a restart empties, the app asked for %d of %d payments and was done with %d after %s; give it more time with for, or look there for why it did not ask", len(seen.progress.Purchases), q.buys, seen.progress.over(), q.For))
	}
	out = append(out, seen.unpaid()...)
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
	if s.Blinds > 0 {
		out = append(out, "a21 could not see everything, so a light may be missing")
	}
	return out
}
