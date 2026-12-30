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
	"time"

	"github.com/gugabfigueiredo/area21"
	"github.com/gugabfigueiredo/area21/lab"
)

var errUnanswered = errors.New("this run does not answer the question")

func runAsk(ctx context.Context, args []string, stdout, stderr io.Writer, d deps) error {
	fs := flag.NewFlagSet("ask", flag.ContinueOnError)
	fs.SetOutput(stderr)
	kubeconfig := fs.String("kubeconfig", "", "path to isolated kubeconfig")
	kubeCtx := fs.String("context", "", "kubernetes context")
	runID := fs.String("run-id", "", "explicit run id (defaults to random)")
	keep := fs.Bool("keep", false, "leave the lab running afterwards")
	file := fs.String("file", "", "path to versions.yaml (defaults to embedded manifest)")
	overrides := overrideMap{}
	fs.Var(&overrides, "override", "override a component tag (component=tag), repeatable")
	names, err := parseMixed(fs, args)
	if err != nil {
		return err
	}
	if len(names) != 1 {
		return fmt.Errorf("%w: ask requires exactly one <file> with a question", errUsage)
	}
	raw, err := os.ReadFile(names[0])
	if err != nil {
		return fmt.Errorf("read question: %w", err)
	}
	question, err := lab.ParseQuestion(raw)
	if err != nil {
		return fmt.Errorf("%s: %w", names[0], err)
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
	fmt.Fprintf(stdout, "question: %s\n", plain(question.Text))
	mgr := lab.NewManager(d.labRun, lab.Options{Kubeconfig: kc, Context: *kubeCtx, NewID: d.newID, Notice: notice(stderr)})
	found, err := mgr.Ask(ctx, question, lab.AskOptions{
		RunID: *runID, Keep: *keep, Manifest: m, ChartsFS: area21.ChartsFS(), Report: func(l lab.Light) { printLight(stdout, l) },
	})
	if *keep && found.Namespace != "" {
		fmt.Fprintf(stderr, "a21: %s keeps running; a21 down %s deletes it\n", found.Namespace, found.Namespace)
	}
	if err != nil {
		return err
	}
	return printFinding(stdout, question, found)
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

// printFinding returns an error only when the run proves nothing: a light that came on is an answer, whatever else is in doubt.
func printFinding(w io.Writer, q lab.Question, f lab.Finding) error {
	printWatchSummary(w, f.Summary)
	paid := 0
	for _, p := range f.Progress.Purchases {
		if f.Summary.Paid[p.Invoice] {
			paid++
		}
	}
	fmt.Fprintf(w, "purchases the app asked its wallet to pay: %d; paid: %d\n", len(f.Progress.Purchases), paid)
	levels := make([]string, 0, len(q.StayOff))
	for _, level := range q.StayOff {
		levels = append(levels, string(level))
	}
	names := strings.Join(levels, " and ")
	if len(f.Against) > 0 {
		fmt.Fprintf(w, "found: lights that should have stayed off (%s) came on: %d\n", names, len(f.Against))
		for _, l := range f.Against {
			fmt.Fprintf(w, "  %s  %-6s  %s\n", l.At.Local().Format(time.TimeOnly), strings.ToUpper(string(l.Level)), plain(l.What))
		}
	}
	for _, doubt := range f.Doubts {
		fmt.Fprintf(w, "but: %s\n", plain(doubt))
	}
	switch {
	case len(f.Against) > 0:
	case len(f.Doubts) > 0:
		return errUnanswered
	default:
		fmt.Fprintf(w, "found: nothing; every light that should stay off did (%s)\n", names)
	}
	return nil
}
