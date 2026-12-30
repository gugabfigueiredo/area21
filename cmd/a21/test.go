package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strings"
	"syscall"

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
	names, err := parseMixed(fs, args)
	if err != nil {
		return err
	}
	if len(names) != 1 {
		return fmt.Errorf("%w: test requires exactly one <file> with test cases", errUsage)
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
	opts := lab.TestOptions{RunID: *runID, Keep: *keep, Manifest: m, ChartsFS: area21.ChartsFS(), Report: func(l lab.Light) { printLight(stdout, l) }}
	return testAll(chosen, stdout, func(tc lab.TestCase) (lab.TestResult, error) {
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

// testAll runs one case after another and stops at the first that a21 cannot run, because the next ones would not fare better.
func testAll(cases []lab.TestCase, w io.Writer, test func(lab.TestCase) (lab.TestResult, error)) error {
	verdicts := map[lab.Verdict]int{}
	var broken error
	for i, tc := range cases {
		if i > 0 {
			fmt.Fprintln(w)
		}
		fmt.Fprintf(w, "case %d of %d: %s\n", i+1, len(cases), plain(tc.Name))
		result, err := test(tc)
		if result.Verdict != "" {
			verdicts[result.Verdict]++
			printResult(w, tc, result)
		}
		if err != nil {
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
	printWatchSummary(w, r.Summary)
	for _, p := range r.Progress.Purchases {
		if !r.Summary.Paid[p.Invoice] && p.Because != "" {
			fmt.Fprintf(w, "purchase %d was not paid; the app believes %q, because: %s\n", p.Number, p.Belief, plain(p.Because))
		}
	}
	fmt.Fprintf(w, "expected  %s\nactual    %s\n", tc.Expected, r.Actual)
	for _, wrong := range r.Wrong {
		fmt.Fprintf(w, "  wrong: %s\n", plain(wrong))
	}
	for _, doubt := range r.Doubts {
		fmt.Fprintf(w, "  doubt: %s\n", plain(doubt))
	}
	fmt.Fprintf(w, "%s: %s\n", strings.ToUpper(string(r.Verdict)), plain(tc.Name))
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
