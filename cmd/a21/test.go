package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"slices"
	"strings"
	"syscall"
	"time"
	"unicode"

	"github.com/gugabfigueiredo/area21"
	"github.com/gugabfigueiredo/area21/lab"
)

var (
	errTestFailed       = errors.New("not every case passed")
	errTestInconclusive = errors.New("not every case showed what it is about")
)

func runTest(ctx context.Context, args []string, stdout, stderr io.Writer, d deps) error {
	fs := flag.NewFlagSet("test", flag.ContinueOnError)
	fs.SetOutput(stderr)
	kubeconfig := fs.String("kubeconfig", "", "path to isolated kubeconfig")
	kubeCtx := fs.String("context", "", "kubernetes context")
	wanted := fs.String("case", "", "run only the cases with this text in their name")
	runID := fs.String("run-id", "", "explicit run id (defaults to random); only with one case")
	keep := fs.Bool("keep", false, "leave the lab running afterwards; only with one case")
	file := fs.String("file", "", "path to versions.yaml (defaults to embedded manifest)")
	overrides := overrideMap{}
	fs.Var(&overrides, "override", "override a component tag (component=tag), repeatable")
	lokiURL := fs.String("loki", "", "explicit Loki URL that keeps the results for Grafana (defaults to local k3d ingress)")
	noMetrics := fs.Bool("no-metrics", false, "do not keep the results for Grafana")
	var asked []func() (lab.Change, error)
	collect := func(read func(string) (lab.Change, error)) func(string) error {
		return func(raw string) error {
			asked = append(asked, func() (lab.Change, error) { return read(raw) })
			return nil
		}
	}
	fs.Func("use", "use this part in a slot of the lab (slot=part, such as relay=khatru; or a description in YAML or JSON), repeatable", collect(lab.Use))
	fs.Func("set", "change a value of a case (path=value, such as app.1.pay=100; the value is YAML or JSON, null removes), repeatable", collect(lab.Set))
	show := fs.Bool("print", false, "write the chosen cases, with their changes, as a test file and run nothing")
	names, err := parseMixed(fs, args)
	if err != nil {
		return err
	}
	if len(names) != 1 {
		return fmt.Errorf("%w: test requires exactly one <file> with test cases", errUsage)
	}
	var changes []lab.Change
	for _, read := range asked {
		change, err := read()
		if err != nil {
			return err
		}
		changes = append(changes, change)
	}
	raw, err := os.ReadFile(names[0])
	if err != nil {
		return fmt.Errorf("read test cases: %w", err)
	}
	cases, err := lab.ParseTestCases(raw)
	if err != nil {
		return fmt.Errorf("%s: %w", names[0], err)
	}
	chosen, err := chooseCases(cases, *wanted)
	if err != nil {
		return err
	}
	if *show || len(changes) > 0 {
		changed, err := changeCases(raw, chosen, changes)
		if err != nil {
			return fmt.Errorf("%s: %w", names[0], err)
		}
		if *show {
			return printCases(fs, stdout, names[0], *wanted, changes, changed.YAML)
		}
		chosen = changed.Cases
	}
	if len(chosen) > 1 && (*keep || *runID != "") {
		return fmt.Errorf("%w: --keep and --run-id are for one case, and this runs %d; choose one with --case", errUsage, len(chosen))
	}
	kc, err := resolveKubeconfig(*kubeconfig)
	if err != nil {
		return err
	}
	m, err := loadManifest(*file, overrides)
	if err != nil {
		return err
	}
	ctx, stop := context.WithCancel(ctx)
	defer stop()
	defer survivePipes()()
	stdout, stderr = &endingWriter{Writer: stdout, end: stop}, &endingWriter{Writer: stderr, end: stop}
	mgr := lab.NewManager(d.labRun, lab.Options{Kubeconfig: kc, Context: *kubeCtx, NewID: d.newID, Notice: notice(stderr)})
	rec := &recorder{stderr: stderr, file: names[0], manifest: m, now: time.Now}
	if !*noMetrics {
		loki := lokiFor(kc, *lokiURL, d.httpClient)
		rec.keeper, rec.links = startKeeper(ctx, loki), loki.HostHeader != ""
		defer rec.keeper.close()
	}
	opts := rec.watching(lab.TestOptions{RunID: *runID, Keep: *keep, Manifest: m, ChartsFS: area21.ChartsFS(), Report: func(l lab.Light) { printLight(stdout, l) }})
	return testAll(chosen, stdout, rec, func(tc lab.TestCase) (lab.TestResult, error) {
		result, err := mgr.Test(ctx, tc, opts)
		if *keep && result.Namespace != "" {
			fmt.Fprintf(stderr, "a21: %s keeps running; a21 down %s deletes it\n", result.Namespace, result.Namespace)
		}
		return result, err
	})
}

func chooseCases(cases []lab.TestCase, wanted string) ([]lab.TestCase, error) {
	var chosen []lab.TestCase
	var names []string
	for _, tc := range cases {
		names = append(names, tc.Name)
		if strings.Contains(tc.Name, wanted) {
			chosen = append(chosen, tc)
		}
	}
	if len(chosen) == 0 {
		return nil, fmt.Errorf("%w: no case has %q in its name; the file has:\n  %s", errUsage, wanted, strings.Join(names, "\n  "))
	}
	return chosen, nil
}

func changeCases(raw []byte, chosen []lab.TestCase, changes []lab.Change) (lab.ChangedTests, error) {
	var names []string
	for _, tc := range chosen {
		names = append(names, tc.Name)
	}
	return lab.ChangeTestCases(raw, names, changes)
}

func printCases(fs *flag.FlagSet, w io.Writer, file, wanted string, changes []lab.Change, cases []byte) error {
	var lost []string
	fs.Visit(func(f *flag.Flag) {
		if !slices.Contains([]string{"print", "case", "use", "set"}, f.Name) {
			lost = append(lost, "--"+f.Name)
		}
	})
	if len(lost) > 0 {
		return fmt.Errorf("%w: --print runs nothing, and a test file does not hold %s", errUsage, strings.Join(lost, ", "))
	}
	from := []string{"# from", quoted(file)}
	if wanted != "" {
		from = append(from, "--case", quoted(wanted))
	}
	for _, change := range changes {
		name, value, _ := strings.Cut(change.String(), " ")
		from = append(from, name, quoted(value))
	}
	_, err := fmt.Fprintf(w, "%s\n\n%s", plain(strings.Join(from, " ")), cases)
	return err
}

// quoted writes an argument the way a shell takes it back as one.
func quoted(arg string) string {
	const safe = "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789-_./:=@%+,"
	if arg != "" && strings.Trim(arg, safe) == "" {
		return arg
	}
	if strings.ContainsFunc(arg, unicode.IsControl) {
		return "$" + ansiQuoted(arg)
	}
	return "'" + strings.ReplaceAll(arg, "'", `'\''`) + "'"
}

func ansiQuoted(arg string) string {
	var out strings.Builder
	for _, r := range arg {
		switch {
		case r == '\'' || r == '\\':
			out.WriteString(`\` + string(r))
		case unicode.IsControl(r):
			fmt.Fprintf(&out, `\u%04x`, r)
		default:
			out.WriteRune(r)
		}
	}
	return "'" + out.String() + "'"
}

// testAll runs one case after another and stops at the first that a21 cannot run, because the next ones would not fare better.
func testAll(cases []lab.TestCase, w io.Writer, rec *recorder, test func(lab.TestCase) (lab.TestResult, error)) error {
	verdicts := map[lab.Verdict]int{}
	var broken error
	for i, tc := range cases {
		if i > 0 {
			fmt.Fprintln(w)
		}
		fmt.Fprintf(w, "case %d of %d: %s\n", i+1, len(cases), plain(tc.Name))
		if len(tc.Changed) > 0 {
			fmt.Fprintf(w, "changed   %s\n", plain(strings.Join(tc.Changed, "; ")))
		}
		rec.begin(tc)
		result, err := test(tc)
		if result.Verdict != "" {
			verdicts[result.Verdict]++
			printResult(w, tc, result)
		}
		rec.end(tc, result, err)
		if err != nil {
			rec.skipped(cases[i+1:])
			broken = err
			break
		}
	}
	ended := verdicts[lab.Passed] + verdicts[lab.Failed] + verdicts[lab.Inconclusive]
	fmt.Fprintf(w, "\n%d passed, %d failed, %d inconclusive, %d not finished\n", verdicts[lab.Passed], verdicts[lab.Failed], verdicts[lab.Inconclusive], len(cases)-ended)
	switch {
	case broken != nil:
		return broken
	case verdicts[lab.Failed] > 0:
		return errTestFailed
	case verdicts[lab.Inconclusive] > 0:
		return errTestInconclusive
	default:
		return nil
	}
}

func printResult(w io.Writer, tc lab.TestCase, r lab.TestResult) {
	printWatchSummary(w, r.Summary, lab.AppPart)
	for _, purchase := range unpaid(r) {
		fmt.Fprintln(w, purchase)
	}
	fmt.Fprintf(w, "expected  %s\nactual    %s\n", tc.Expected, r.Actual)
	for _, wrong := range r.Wrong {
		fmt.Fprintf(w, "  wrong: %s\n", plain(wrong))
	}
	for _, doubt := range r.Doubts {
		fmt.Fprintf(w, "  doubt: %s\n", plain(doubt))
	}
	verdict := strings.ToUpper(string(r.Verdict)) + ": " + tc.Name
	if len(tc.Changed) > 0 {
		verdict += " (changed: " + strings.Join(tc.Changed, "; ") + ")"
	}
	fmt.Fprintln(w, plain(verdict))
}

func unpaid(r lab.TestResult) []string {
	var out []string
	for _, p := range r.Progress.Purchases {
		if !r.Summary.Paid[p.Invoice] && p.Because != "" {
			out = append(out, fmt.Sprintf("purchase %d was not paid; the app believes %q, because: %s", p.Number, p.Belief, plain(p.Because)))
		}
	}
	return out
}

// endingWriter ends the run when nobody reads its output any more, so that the lab is still deleted.
type endingWriter struct {
	io.Writer
	end func()
}

func (w *endingWriter) Write(p []byte) (int, error) {
	n, err := w.Writer.Write(p)
	if err != nil {
		w.end()
	}
	return n, err
}

// WHY: without a Notify for SIGPIPE a write to a closed standard output ends the program at once https://pkg.go.dev/os/signal#hdr-SIGPIPE
func survivePipes() (restore func()) {
	broken := make(chan os.Signal, 1)
	signal.Notify(broken, syscall.SIGPIPE)
	return func() { signal.Stop(broken) }
}
