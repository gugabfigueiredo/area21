package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"strconv"
	"text/tabwriter"

	"github.com/gugabfigueiredo/area21/lab"
	"github.com/gugabfigueiredo/area21/verify"
)

func runSurfaces(ctx context.Context, args []string, stdout, stderr io.Writer, d deps) error {
	fs := flag.NewFlagSet("surfaces", flag.ContinueOnError)
	fs.SetOutput(stderr)
	kubeconfig := fs.String("kubeconfig", "", "path to isolated kubeconfig")
	kubeCtx := fs.String("context", "", "kubernetes context")
	pushgatewayURL := fs.String("pushgateway", "", "explicit Pushgateway URL for the lab dashboard")
	noMetrics := fs.Bool("no-metrics", false, "do not show the result on the lab dashboard")
	names, err := parseMixed(fs, args)
	if err != nil {
		return err
	}
	if len(names) != 1 {
		return fmt.Errorf("%w: surfaces requires exactly one <lab>", errUsage)
	}
	kc, err := resolveKubeconfig(*kubeconfig)
	if err != nil {
		return err
	}
	ns := labNamespace(names[0])
	mgr := lab.NewManager(d.labRun, lab.Options{Kubeconfig: kc, Context: *kubeCtx, Notice: notice(stderr)})
	fmt.Fprintln(stderr, "a21: trying every port of every part, which takes a few seconds per part; the first time, building the scanner can take a minute")
	found, err := mgr.Surfaces(ctx, ns)
	if err != nil {
		return err
	}
	printSurfaces(stdout, found)
	if *noMetrics {
		return nil
	}
	cfg, explicit := resolvePushConfig(kc, *pushgatewayURL, d.httpClient)
	if cfg.BaseURL == "" || (!explicit && !verify.PushgatewayReady(ctx, cfg)) {
		fmt.Fprintln(stderr, "a21: pushgateway not reachable; the lab dashboard does not show this result (start it with `a21 obs up`, or pass --no-metrics)")
		return nil
	}
	return verify.PublishSurfaces(ctx, cfg, ns, found)
}

func reportSurfaces(ctx context.Context, mgr *lab.Manager, ns string, stdout, stderr io.Writer) {
	if ctx.Err() != nil {
		return
	}
	found, err := mgr.Surfaces(ctx, ns)
	if err != nil {
		fmt.Fprintf(stderr, "a21: the results above do not say what is open in this lab: %v\n", err)
		return
	}
	printSurfaces(stdout, found)
}

func forgetSurfaces(ctx context.Context, stderr io.Writer, kc, pushgatewayURL, ns string, d deps) {
	cfg, explicit := resolvePushConfig(kc, pushgatewayURL, d.httpClient)
	if cfg.BaseURL == "" || (!explicit && !verify.PushgatewayReady(ctx, cfg)) {
		return
	}
	if err := verify.ForgetSurfaces(ctx, cfg, ns); err != nil {
		fmt.Fprintf(stderr, "a21: warning: %v\n", err)
	}
}

func printSurfaces(w io.Writer, found lab.Surfaces) {
	fmt.Fprintf(w, "open surfaces, as an outsider without any key finds them (TCP only): %d on %d parts\n", len(found.Open), len(found.Scanned))
	table := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	fmt.Fprintln(table, "PART\tPORT\tWHAT\tENCRYPTED\tLOGIN\tOPENED BY")
	for _, s := range found.Open {
		fmt.Fprintf(table, "%s\t%s\t%s\t%s\t%s\t%s\n", s.Part, strconv.Itoa(s.Port), s.What, s.Encrypted, s.Login, s.OpenedBy)
	}
	_ = table.Flush()
	for _, u := range found.Unseen {
		fmt.Fprintf(w, "not known: %s %s\n", u.Part, u.Reason)
	}
}
