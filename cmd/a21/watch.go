package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"strings"
	"time"
	"unicode"

	"github.com/gugabfigueiredo/area21/lab"
)

// asideMark stands before a light that is about somebody else than the app under test.
const asideMark = "(aside, not about the app under test) "

func runWatch(ctx context.Context, args []string, stdout, stderr io.Writer, d deps) error {
	fs := flag.NewFlagSet("watch", flag.ContinueOnError)
	fs.SetOutput(stderr)
	kubeconfig := fs.String("kubeconfig", "", "path to isolated kubeconfig")
	kubeCtx := fs.String("context", "", "kubernetes context")
	purchases := fs.Int("purchases", 0, "how many purchases are made while watching; more paid invoices than that is harm")
	app := fs.String("app", "", "name of the app that it is about; lights about others are marked as aside, and --purchases counts only its own")
	limit := fs.Duration("for", 0, "stop after this time, such as 2m; without it, Ctrl-C stops")
	lokiURL := fs.String("loki", "", "explicit Loki URL that keeps the lights for Grafana (defaults to local k3d ingress)")
	noMetrics := fs.Bool("no-metrics", false, "do not keep the lights for Grafana")
	names, err := parseMixed(fs, args)
	if err != nil {
		return err
	}
	switch {
	case len(names) != 1:
		return fmt.Errorf("%w: watch requires exactly one <lab>", errUsage)
	case *purchases < 0 || *limit < 0:
		return fmt.Errorf("%w: --purchases and --for cannot be negative", errUsage)
	}
	kc, err := resolveKubeconfig(*kubeconfig)
	if err != nil {
		return err
	}
	if *limit > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, *limit)
		defer cancel()
	}
	mgr := lab.NewManager(d.labRun, lab.Options{Kubeconfig: kc, Context: *kubeCtx, Notice: notice(stderr)})
	ns, lit := labNamespace(names[0]), false
	var kept *keeper
	if !*noMetrics {
		kept = startKeeper(ctx, lokiFor(kc, *lokiURL, d.httpClient))
		defer kept.close()
	}
	summary, err := mgr.Watch(ctx, ns, lab.WatchOptions{Purchases: *purchases, App: *app, Report: func(l lab.Light) {
		printLight(stdout, l)
		if kept != nil {
			lit = true
			kept.later(lineOfLight(l, map[string]string{"lab": ns}))
		}
	}})
	if lit {
		limited, cancel := context.WithTimeout(context.WithoutCancel(ctx), keepLimit)
		defer cancel()
		if lost := kept.now(limited); lost != nil {
			fmt.Fprintf(stderr, "a21: Grafana does not show every light (start or update the monitoring with `a21 obs up`, or pass --no-metrics): %s\n", plain(lost.Error()))
		}
	}
	if err == nil || errors.Is(err, lab.ErrWatchEnded) {
		printWatchSummary(stdout, summary, *app)
		if *app != "" && !summary.Known {
			fmt.Fprintf(stdout, "a21 never read a connection of an app called %q, so what is not marked as aside may still be about others, and paid invoices were not counted\n", plain(*app))
		}
	}
	return err
}

func printLight(w io.Writer, l lab.Light) {
	aside := ""
	if l.Aside {
		aside = asideMark
	}
	fmt.Fprintf(w, "%s  %-6s  %s%s\n", l.At.Local().Format(time.TimeOnly), strings.ToUpper(string(l.Level)), aside, plain(l.What))
	if l.Who != "" {
		fmt.Fprintf(w, "          who:   %s\n", plain(l.Who))
	}
	for _, line := range l.Evidence {
		fmt.Fprintf(w, "          shows: %s\n", plain(line))
	}
	fmt.Fprintf(w, "          next:  %s\n", l.Next)
}

// plain keeps what relays, apps and wallets wrote from steering the terminal.
func plain(text string) string {
	return strings.Map(func(r rune) rune {
		if !unicode.IsPrint(r) {
			return '?'
		}
		return r
	}, text)
}

// harmless keeps the lines of a text and takes out what could steer a terminal.
func harmless(text string) string {
	lines := strings.Split(strings.ReplaceAll(text, "\t", "    "), "\n")
	for i, line := range lines {
		lines[i] = plain(line)
	}
	return strings.Join(lines, "\n")
}

func printWatchSummary(w io.Writer, s lab.WatchSummary, app string) {
	fmt.Fprintf(w, "requests to a wallet: %d; lights: %d harm, %d danger, %d watch\n", s.Requests, s.Harm, s.Danger, s.Watch)
	if s.Requests == 0 {
		who := "no app asked a wallet for anything"
		if app != "" {
			who = fmt.Sprintf("the app %q asked no wallet for anything", plain(app))
		}
		fmt.Fprintln(w, who+", so this says nothing about payments")
	}
	if s.Unmarked > 0 {
		fmt.Fprintf(w, "lights above that came on when a21 could not tell yet, and turned out to be about others: %d (not counted)\n", s.Unmarked)
	}
	if s.Blinds > 0 {
		fmt.Fprintf(w, "a21 could not see everything: %d times, listed above as BLIND\n", s.Blinds)
	}
}
