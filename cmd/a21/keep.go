package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/gugabfigueiredo/area21/internal/journal"
	"github.com/gugabfigueiredo/area21/lab"
	"github.com/gugabfigueiredo/area21/versions"
)

var errNotReached = errors.New("a21 stopped before it came to this case")

const (
	localLokiHost = "loki.localhost"
	grafanaOnHost = "http://grafana.localhost:21080"
	queuedLines   = 256
	keepLimit     = 10 * time.Second
	notFinished   = "not finished"
	// WHY: Loki refuses labels over 2048 bytes and cuts lines at 256 KB https://grafana.com/docs/loki/latest/configure/#limits_config
	longestName = 500
	longestText = 4000
	// aroundRun is shown before and after a run, so that its first and last seconds are not at the edge.
	aroundRun = 5 * time.Second
)

type batchOfLines struct {
	lines []journal.Line
	sent  chan error
}

// keeper sends lines to the monitoring beside the run, so that a slow Loki does not hold up a watch.
// Lines that could not be sent go with the next ones.
type keeper struct {
	batches chan batchOfLines
	ended   chan struct{}
	missed  int
	stop    context.CancelFunc
}

// lostError tells how many lines will never arrive.
type lostError struct {
	lines int
	cause error
}

func (e lostError) Error() string {
	if e.cause == nil {
		return fmt.Sprintf("%d lines came too fast to be kept", e.lines)
	}
	return fmt.Sprintf("up to %d lines were not kept: %s", e.lines, e.cause)
}

func (e lostError) Unwrap() error { return e.cause }

func startKeeper(ctx context.Context, loki journal.Loki) *keeper {
	ctx, cancel := context.WithCancel(context.WithoutCancel(ctx))
	k := &keeper{batches: make(chan batchOfLines, queuedLines), ended: make(chan struct{}), stop: cancel}
	go k.send(ctx, loki)
	return k
}

func (k *keeper) send(ctx context.Context, loki journal.Loki) {
	defer close(k.ended)
	var waiting []journal.Line
	var refused lostError
	for batch := range k.batches {
		waiting = append(waiting, batch.lines...)
		for more := true; more && batch.sent == nil; {
			var next batchOfLines
			select {
			case next, more = <-k.batches:
				waiting = append(waiting, next.lines...)
				batch.sent = next.sent
			default:
				more = false
			}
		}
		var err error
		if len(waiting) > 0 {
			err = loki.Write(ctx, waiting)
		}
		if errors.Is(err, journal.ErrRefused) {
			refused.lines, refused.cause, err = refused.lines+len(waiting), err, nil
		}
		if err == nil {
			waiting = nil
		}
		if batch.sent == nil {
			continue
		}
		if err == nil && refused.lines > 0 {
			err = refused
		}
		if err == nil || refused.lines > 0 && errors.Is(err, journal.ErrRefused) {
			refused = lostError{}
		}
		batch.sent <- err
	}
}

// later queues lines. It is only called from one goroutine at a time, and never waits.
func (k *keeper) later(lines ...journal.Line) {
	select {
	case k.batches <- batchOfLines{lines: lines}:
	default:
		k.missed += len(lines)
	}
}

// now sends these lines and all that wait. A lostError means that the rest has arrived.
func (k *keeper) now(ctx context.Context, lines ...journal.Line) error {
	sent := make(chan error, 1)
	select {
	case k.batches <- batchOfLines{lines: lines, sent: sent}:
	case <-ctx.Done():
		return errors.New("loki answers too slowly")
	}
	select {
	case err := <-sent:
		if missed := k.missed; err == nil && missed > 0 {
			k.missed = 0
			return lostError{lines: missed}
		}
		return err
	case <-ctx.Done():
		return errors.New("loki answers too slowly")
	}
}

// close gives up what still waits, which now has reported.
func (k *keeper) close() {
	k.stop()
	close(k.batches)
	<-k.ended
}

func lokiFor(kc, flagURL string, client *http.Client) journal.Loki {
	base, host := resolveEndpoint(kc, flagURL, localLokiHost)
	return journal.Loki{BaseURL: base, HostHeader: host, Client: client}
}

// kept is a text as Grafana gets it: on one line, and cut when it is very long.
func kept(text string, longest int) string {
	runes := []rune(plain(text))
	if len(runes) <= longest {
		return string(runes)
	}
	return string(runes[:longest]) + "… (cut)"
}

type lightLine struct {
	Level string `json:"level"`
	What  string `json:"what"`
	Who   string `json:"who"`
	Shows string `json:"shows"`
	Next  string `json:"next"`
}

func lineOfLight(l lab.Light, labels map[string]string) journal.Line {
	all := map[string]string{"record": "light", "level": string(l.Level)}
	for name, value := range labels {
		if value != "" {
			all[name] = value
		}
	}
	what := l.What
	if l.Aside {
		all["level"], what = "aside", asideMark+what
	}
	return journal.Line{At: l.At, Labels: all, Body: lightLine{Level: string(l.Level), What: kept(what, longestText), Who: kept(l.Who, longestText), Shows: kept(strings.Join(l.Evidence, "; "), longestText), Next: kept(l.Next, longestText)}}
}

type resultLine struct {
	Test    string `json:"test"`
	Changed string `json:"changed"`
	Row     string `json:"row"`
	Picked  string `json:"picked"`
	Started string `json:"started"`
	Run     string `json:"run"`
	Lab     string `json:"lab"`
	File    string `json:"file"`
	Verdict string `json:"verdict"`
	Why     string `json:"why"`
	Parts   string `json:"parts"`
	Batch   int64  `json:"batch"`
	Began   int64  `json:"began"`
	From    int64  `json:"from"`
	To      int64  `json:"to"`
	Seconds int64  `json:"seconds"`
}

type checkLine struct {
	What     string `json:"what"`
	Expected string `json:"expected"`
	Actual   string `json:"actual"`
	Holds    string `json:"holds"`
}

type noteLine struct {
	Kind string `json:"kind"`
	Text string `json:"text"`
}

// recorder keeps what a run of a test file showed. Without a keeper it does nothing.
type recorder struct {
	keeper   *keeper
	stderr   io.Writer
	file     string
	manifest versions.Manifest
	links    bool
	now      func() time.Time

	batch, from time.Time
	test, lab   string
}

func (r *recorder) begin(tc lab.TestCase) {
	r.from, r.test, r.lab = r.now(), tc.Name, ""
	if r.batch.IsZero() {
		r.batch = r.from
	}
}

// run names a run so that the newest comes first in a list sorted from Z to A.
func (r *recorder) run() string {
	return strings.TrimSpace(r.from.UTC().Format(time.DateTime) + " " + strings.TrimPrefix(r.lab, "a21-"))
}

// picked is the name of the test as the queries of the dashboards can carry it.
func (r *recorder) picked() string {
	return strings.NewReplacer(`"`, "'", "`", "'", `\`, "/", "$", "S").Replace(kept(r.test, longestName))
}

func (r *recorder) labels() map[string]string {
	return map[string]string{"test": r.picked(), "run": r.run(), "lab": r.lab}
}

func (r *recorder) light(l lab.Light) {
	if r.keeper != nil {
		r.keeper.later(lineOfLight(l, r.labels()))
	}
}

// watching makes a test tell the recorder its lab and its lights, beside what opts already does with them.
func (r *recorder) watching(opts lab.TestOptions) lab.TestOptions {
	report := opts.Report
	opts.Began = func(namespace string) { r.lab = namespace }
	opts.Report = func(l lab.Light) {
		report(l)
		r.light(l)
	}
	return opts
}

func (r *recorder) end(tc lab.TestCase, result lab.TestResult, broken error) {
	if r.keeper == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), keepLimit)
	defer cancel()
	var lost lostError
	early := r.keeper.now(ctx)
	errors.As(early, &lost)
	err := r.keeper.now(ctx, r.lines(tc, result, broken, lost)...)
	if err == nil && lost.lines > 0 {
		err = lost
	}
	if err != nil {
		fmt.Fprintf(r.stderr, "a21: Grafana does not show everything of this run (start or update the monitoring with `a21 obs up`, or pass --no-metrics): %s\n", plain(err.Error()))
		return
	}
	if r.links {
		fmt.Fprintf(r.stderr, "a21: see this run at %s\n", r.link())
	}
}

// skipped keeps that these cases never started, so that an older verdict does not pass for theirs.
func (r *recorder) skipped(cases []lab.TestCase) {
	if r.keeper == nil || len(cases) == 0 {
		return
	}
	var lines []journal.Line
	for _, tc := range cases {
		r.begin(tc)
		lines = append(lines, r.lines(tc, lab.TestResult{}, errNotReached, lostError{})...)
	}
	ctx, cancel := context.WithTimeout(context.Background(), keepLimit)
	defer cancel()
	if err := r.keeper.now(ctx, lines...); err != nil {
		fmt.Fprintf(r.stderr, "a21: Grafana does not show that %d cases never started: %s\n", len(cases), plain(err.Error()))
	}
}

func (r *recorder) link() string {
	return grafanaOnHost + "/d/area21-run?" + url.Values{
		"var-test": {r.picked()}, "var-run": {r.run()},
		"from": {strconv.FormatInt(r.from.Add(-aroundRun).UnixMilli(), 10)}, "to": {strconv.FormatInt(r.now().Add(aroundRun).UnixMilli(), 10)},
	}.Encode()
}

func (r *recorder) lines(tc lab.TestCase, result lab.TestResult, broken error, lost lostError) []journal.Line {
	to := r.now()
	var out []journal.Line
	add := func(record string, body any) {
		labels := map[string]string{"record": record}
		for name, value := range r.labels() {
			if value != "" {
				labels[name] = value
			}
		}
		// WHY: Grafana sorts by milliseconds https://grafana.com/developers/dataplane/timeseries
		out = append(out, journal.Line{At: to.Add(time.Duration(len(out)) * time.Millisecond), Labels: labels, Body: body})
	}
	name, changed := kept(tc.Name, longestName), kept(strings.Join(tc.Changed, "; "), longestText)
	head := resultLine{
		Test: name, Changed: changed, Row: name, Picked: r.picked(), Started: r.batch.Format("01-02 15:04:05"), Run: r.run(), Lab: r.lab, File: kept(r.file, longestText), Verdict: string(result.Verdict), Parts: kept(r.versions(tc), longestText),
		Batch: r.batch.UnixMilli(), Began: r.from.UnixMilli(), From: r.from.Add(-aroundRun).UnixMilli(), To: to.Add(aroundRun).UnixMilli(), Seconds: int64(to.Sub(r.from).Seconds()),
	}
	if changed != "" {
		head.Row += " (" + changed + ")"
	}
	var why []string
	note := func(kind string, texts ...string) {
		for _, text := range texts {
			text = kept(text, longestText)
			why = append(why, text)
			add("note", noteLine{Kind: kind, Text: text})
		}
	}
	note("wrong", result.Wrong...)
	note("doubt", result.Doubts...)
	if broken != nil {
		first, _, _ := strings.Cut(broken.Error(), "\n")
		note("a21 stopped", first)
	}
	if lost.lines > 0 {
		note("lights lost", "warning lights of this run are missing here; "+lost.Error())
	}
	if result.Verdict == "" {
		head.Verdict = notFinished
	} else {
		for _, purchase := range unpaid(result) {
			add("note", noteLine{Kind: "purchase", Text: kept(purchase, longestText)})
		}
		for _, check := range checksOf(tc.Expected, result.Actual) {
			add("check", check)
		}
	}
	head.Why = kept(strings.Join(why, "; "), longestText)
	add("result", head)
	return out
}

func checksOf(expected, actual lab.Outcome) []checkLine {
	count := func(what string, want, got int) checkLine {
		return checkLine{What: what, Expected: strconv.Itoa(want), Actual: strconv.Itoa(got), Holds: yesOrNo(want == got)}
	}
	return []checkLine{
		count("purchases that were paid", expected.Paid, actual.Paid),
		count("purchases that the app believes are paid", expected.BelievedPaid, actual.BelievedPaid),
		{What: "worst light", Expected: "at most " + string(expected.WorstLight), Actual: string(actual.WorstLight), Holds: yesOrNo(!actual.WorseThan(expected))},
	}
}

func yesOrNo(yes bool) string {
	if yes {
		return "yes"
	}
	return "no"
}

// versions lists the parts of a case that are not actors, with the version or the image that ran.
func (r *recorder) versions(tc lab.TestCase) string {
	parts := append(lab.Parts{}, tc.Parts...)
	for _, added := range tc.Add {
		if found, err := lab.ParsePart(added.Part); err == nil {
			parts = append(parts, found...)
		}
	}
	var out []string
	for _, part := range parts {
		switch component, known := r.manifest.Components[part.Name]; {
		case part.Outside != nil:
			out = append(out, part.Name+" "+part.Outside.Source())
		case known:
			out = append(out, part.Name+" "+component.Tag)
		}
	}
	return strings.Join(out, ", ")
}
