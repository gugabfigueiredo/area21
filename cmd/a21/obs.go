package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/gugabfigueiredo/area21"
	"github.com/gugabfigueiredo/area21/lab"
	"github.com/gugabfigueiredo/area21/verify"
)

const (
	localTraefikBaseURL  = "http://127.0.0.1:21080"
	localPushgatewayHost = "pushgateway.localhost"
	localPrometheusHost  = "prometheus.localhost"
	localGrafanaHost     = "grafana.localhost"
	envPushgatewayURL    = "A21_PUSHGATEWAY_URL"
	baselineTarget       = "baseline"
)

func runObs(ctx context.Context, args []string, stdout, stderr io.Writer, d deps) error {
	if len(args) == 0 {
		return fmt.Errorf("%w: obs requires subcommand (up | down | status | seed | verify)", errUsage)
	}
	switch args[0] {
	case "up":
		return runObsUp(ctx, args[1:], stdout, stderr, d)
	case "down":
		return runObsDown(ctx, args[1:], stdout, stderr, d)
	case "status":
		return runObsStatus(ctx, args[1:], stdout, stderr, d)
	case "seed":
		return runObsSeed(ctx, args[1:], stdout, stderr)
	case "verify":
		return runObsVerify(ctx, args[1:], stdout, stderr, d)
	default:
		return fmt.Errorf("%w: unknown obs subcommand %q", errUsage, args[0])
	}
}

func runObsUp(ctx context.Context, args []string, stdout, stderr io.Writer, d deps) error {
	fs := flag.NewFlagSet("obs up", flag.ContinueOnError)
	fs.SetOutput(stderr)
	kubeconfig := fs.String("kubeconfig", "", "path to isolated kubeconfig")
	kubeCtx := fs.String("context", "", "kubernetes context")
	file := fs.String("file", "", "path to versions.yaml (defaults to embedded manifest)")
	pushgatewayURL := fs.String("pushgateway", "", "explicit Pushgateway URL (defaults to local k3d ingress)")
	prometheusURL := fs.String("prometheus", "", "explicit Prometheus URL (defaults to local k3d ingress)")
	grafanaURL := fs.String("grafana", "", "explicit Grafana URL (defaults to local k3d ingress)")
	skipSeed := fs.Bool("no-seed", false, "skip seeding planned contract catalog and observability checks")
	overrides := overrideMap{}
	fs.Var(&overrides, "override", "override a component tag (component=tag), repeatable")
	if err := parseFlags(fs, args); err != nil {
		return err
	}
	if err := requireNoArgs(fs, "obs up"); err != nil {
		return err
	}

	kc, err := resolveKubeconfig(*kubeconfig)
	if err != nil {
		return err
	}
	m, err := loadManifest(*file, overrides)
	if err != nil {
		return err
	}

	mgr := lab.NewManager(d.labRun, lab.Options{Kubeconfig: kc, Context: *kubeCtx})
	info, err := mgr.ObservabilityUp(ctx, lab.ObservabilityOptions{
		Manifest: m,
		ChartsFS: area21.ChartsFS(),
	})
	if err != nil {
		if *skipSeed {
			return err
		}
		return errors.Join(err, resetOutdatedBaseline(ctx, kc, *pushgatewayURL, d.httpClient))
	}

	fmt.Fprintf(stdout, "namespace=%s installed=%t\n", info.Namespace, info.Installed)
	fmt.Fprintf(stdout, "grafana=%s\n", info.GrafanaURL)
	fmt.Fprintf(stdout, "prometheus=%s\n", info.PrometheusURL)
	fmt.Fprintf(stdout, "pushgateway=%s\n", info.PushgatewayURL)

	if *skipSeed {
		return nil
	}

	pushCfg, explicit := resolvePushConfig(kc, *pushgatewayURL, d.httpClient)
	if pushCfg.BaseURL == "" {
		return nil
	}
	if err := waitPushgatewayReady(ctx, pushCfg, 15*time.Second); err != nil {
		if explicit {
			return err
		}
		fmt.Fprintf(stderr, "a21: pushgateway not reachable via ingress yet; run `a21 obs seed` once ready (%v)\n", err)
		return nil
	}

	pinned, err := area21.DefaultManifest()
	if err != nil {
		return err
	}
	seeded, err := verify.SeedCatalog(ctx, pushCfg, pinned, baselineTarget, false)
	if err != nil {
		return fmt.Errorf("seed contract catalog: %w", err)
	}
	fmt.Fprintf(stdout, "seeded=%d total_catalog=%d target=baseline\n", seeded, len(verify.Catalog()))

	promURL, promHost := resolveEndpoint(kc, *prometheusURL, localPrometheusHost)
	grafURL, grafHost := resolveEndpoint(kc, *grafanaURL, localGrafanaHost)
	target, err := metricsTargetFor("", m, lab.ObservabilityComponents(), nil)
	if err != nil {
		return err
	}
	results := verify.WithImages(verify.CheckObservability(ctx, d.httpClient, promURL, promHost, grafURL, grafHost), m)
	printVerifyResults(stdout, results)
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("run interrupted; observability checks not published: %w", err)
	}
	if err := verify.PublishResults(ctx, pushCfg, target, results); err != nil {
		return fmt.Errorf("publish observability checks: %w", err)
	}
	if !verify.AllPassed(results) {
		return errors.New("observability verification failed")
	}
	return nil
}

func resetOutdatedBaseline(ctx context.Context, kc, pushgatewayURL string, client *http.Client) error {
	cfg, _ := resolvePushConfig(kc, pushgatewayURL, client)
	if !verify.PushgatewayReady(ctx, cfg) {
		return nil
	}
	pinned, err := area21.DefaultManifest()
	if err != nil {
		return err
	}
	if _, err := verify.SeedCatalog(ctx, cfg, pinned, baselineTarget, false); err != nil {
		return fmt.Errorf("reset outdated contracts: %w", err)
	}
	return nil
}

func runObsDown(ctx context.Context, args []string, stdout, stderr io.Writer, d deps) error {
	fs := flag.NewFlagSet("obs down", flag.ContinueOnError)
	force := fs.Bool("force", false, "confirm deleting the scorecard and its whole history")
	fs.SetOutput(stderr)
	kubeconfig := fs.String("kubeconfig", "", "path to isolated kubeconfig")
	kubeCtx := fs.String("context", "", "kubernetes context")
	if err := parseFlags(fs, args); err != nil {
		return err
	}
	if err := requireNoArgs(fs, "obs down"); err != nil {
		return err
	}

	kc, err := resolveKubeconfig(*kubeconfig)
	if err != nil {
		return err
	}
	mgr := lab.NewManager(d.labRun, lab.Options{Kubeconfig: kc, Context: *kubeCtx})
	if err := mgr.ObservabilityDown(ctx, lab.DownOptions{Force: *force}); err != nil {
		return err
	}
	fmt.Fprintf(stdout, "deleted %s\n", lab.ObservabilityNamespace)
	return nil
}

func runObsStatus(ctx context.Context, args []string, stdout, stderr io.Writer, d deps) error {
	fs := flag.NewFlagSet("obs status", flag.ContinueOnError)
	fs.SetOutput(stderr)
	kubeconfig := fs.String("kubeconfig", "", "path to isolated kubeconfig")
	kubeCtx := fs.String("context", "", "kubernetes context")
	pushgatewayURL := fs.String("pushgateway", "", "explicit Pushgateway URL")
	if err := parseFlags(fs, args); err != nil {
		return err
	}
	if err := requireNoArgs(fs, "obs status"); err != nil {
		return err
	}

	kc, err := resolveKubeconfig(*kubeconfig)
	if err != nil {
		return err
	}
	mgr := lab.NewManager(d.labRun, lab.Options{Kubeconfig: kc, Context: *kubeCtx})
	info, err := mgr.ObservabilityStatus(ctx)
	if err != nil {
		return err
	}
	if !info.Installed {
		fmt.Fprintf(stdout, "namespace=%s installed=false\n", info.Namespace)
		return nil
	}
	pushCfg, _ := resolvePushConfig(kc, *pushgatewayURL, d.httpClient)
	ready := verify.PushgatewayReady(ctx, pushCfg)
	fmt.Fprintf(stdout, "namespace=%s installed=true pushgateway_ready=%t\n", info.Namespace, ready)
	fmt.Fprintf(stdout, "grafana=%s\n", info.GrafanaURL)
	fmt.Fprintf(stdout, "prometheus=%s\n", info.PrometheusURL)
	fmt.Fprintf(stdout, "pushgateway=%s\n", info.PushgatewayURL)
	return nil
}

func runObsSeed(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("obs seed", flag.ContinueOnError)
	fs.SetOutput(stderr)
	kubeconfig := fs.String("kubeconfig", "", "path to isolated kubeconfig")
	pushgatewayURL := fs.String("pushgateway", "", "explicit Pushgateway URL (defaults to local k3d ingress)")
	target := fs.String("target", "baseline", "metrics target label")
	reset := fs.Bool("reset", false, "overwrite existing checks back to PLANNED (-1)")
	if err := parseFlags(fs, args); err != nil {
		return err
	}
	if err := requireNoArgs(fs, "obs seed"); err != nil {
		return err
	}

	kc, err := resolveKubeconfig(*kubeconfig)
	if err != nil {
		return err
	}
	pushCfg, _ := resolvePushConfig(kc, *pushgatewayURL, nil)
	if pushCfg.BaseURL == "" {
		return errors.New("pushgateway url could not be inferred; pass --pushgateway or set A21_PUSHGATEWAY_URL")
	}
	pinned, err := area21.DefaultManifest()
	if err != nil {
		return err
	}
	seeded, err := verify.SeedCatalog(ctx, pushCfg, pinned, *target, *reset)
	if err != nil {
		return err
	}
	fmt.Fprintf(stdout, "seeded=%d total_catalog=%d target=%s reset=%t\n", seeded, len(verify.Catalog()), *target, *reset)
	return nil
}

func runObsVerify(ctx context.Context, args []string, stdout, stderr io.Writer, d deps) error {
	fs := flag.NewFlagSet("obs verify", flag.ContinueOnError)
	fs.SetOutput(stderr)
	kubeconfig := fs.String("kubeconfig", "", "path to isolated kubeconfig")
	pushgatewayURL := fs.String("pushgateway", "", "explicit Pushgateway URL")
	prometheusURL := fs.String("prometheus", "", "explicit Prometheus URL")
	grafanaURL := fs.String("grafana", "", "explicit Grafana URL")
	kubeCtx := fs.String("context", "", "kubernetes context")
	requested := fs.String("target", "", "metrics target label (defaults to baseline, or override:<k=v> when the deployed images differ from the pinned manifest)")
	noMetrics := fs.Bool("no-metrics", false, "skip pushing results to Pushgateway")
	if err := parseFlags(fs, args); err != nil {
		return err
	}
	if err := requireNoArgs(fs, "obs verify"); err != nil {
		return err
	}

	kc, err := resolveKubeconfig(*kubeconfig)
	if err != nil {
		return err
	}
	promURL, promHost := resolveEndpoint(kc, *prometheusURL, localPrometheusHost)
	grafURL, grafHost := resolveEndpoint(kc, *grafanaURL, localGrafanaHost)
	if promURL == "" || grafURL == "" {
		return errors.New("observability urls could not be inferred; pass --prometheus and --grafana")
	}
	results := verify.CheckObservability(ctx, d.httpClient, promURL, promHost, grafURL, grafHost)
	printVerifyResults(stdout, results)
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("run interrupted; observability checks not published: %w", err)
	}

	if !*noMetrics {
		pushCfg, explicit := resolvePushConfig(kc, *pushgatewayURL, d.httpClient)
		if pushCfg.BaseURL != "" && (explicit || verify.PushgatewayReady(ctx, pushCfg)) {
			mgr := lab.NewManager(d.labRun, lab.Options{Kubeconfig: kc, Context: *kubeCtx})
			deployed, err := mgr.ObservabilityImages(ctx)
			if err != nil {
				return err
			}
			target, err := metricsTargetFor(*requested, deployed, lab.ObservabilityComponents(), nil)
			if err != nil {
				return err
			}
			if err := verify.PublishResults(ctx, pushCfg, target, verify.WithImages(results, deployed)); err != nil {
				return fmt.Errorf("publish metrics: %w", err)
			}
			fmt.Fprintf(stdout, "metrics=pushed target=%s count=%d\n", target, len(results))
		} else {
			fmt.Fprintln(stderr, "a21: pushgateway not reachable; scorecard not updated")
		}
	}
	if !verify.AllPassed(results) {
		return errors.New("observability verification failed")
	}
	return nil
}

func resolvePushConfig(kubeconfig, flagURL string, client *http.Client) (verify.PushConfig, bool) {
	raw := strings.TrimSpace(flagURL)
	if raw == "" {
		raw = strings.TrimSpace(os.Getenv(envPushgatewayURL))
	}
	if raw != "" {
		return verify.PushConfig{BaseURL: raw, HTTPClient: client}, true
	}
	if isLocal, _ := lab.KubeconfigOwnedByCluster(kubeconfig, "area21"); isLocal {
		return verify.PushConfig{
			BaseURL:    localTraefikBaseURL,
			HostHeader: localPushgatewayHost,
			HTTPClient: client,
		}, false
	}
	return verify.PushConfig{HTTPClient: client}, false
}

func resolveEndpoint(kubeconfig, flagURL, localHost string) (string, string) {
	if u := strings.TrimSpace(flagURL); u != "" {
		return u, ""
	}
	if isLocal, _ := lab.KubeconfigOwnedByCluster(kubeconfig, "area21"); isLocal {
		return localTraefikBaseURL, localHost
	}
	return "", ""
}

func waitPushgatewayReady(ctx context.Context, cfg verify.PushConfig, timeout time.Duration) error {
	deadline := time.Now().Add(timeout)
	for {
		if verify.PushgatewayReady(ctx, cfg) {
			return nil
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("pushgateway %s did not become ready within %s", cfg.BaseURL, timeout)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(300 * time.Millisecond):
		}
	}
}

func printVerifyResults(w io.Writer, results []verify.Result) {
	for _, r := range results {
		status := "PASS"
		detail := r.Detail
		if !r.Passed {
			status = "FAIL"
			detail = r.Err.Error()
		}
		check := r.Check
		if r.Variant != "" {
			check += "/" + r.Variant
		}
		fmt.Fprintf(w, "[%-4s] %-16s %-34s (%s) %s\n", status, r.Seam, check, r.Duration.Round(time.Millisecond), detail)
	}
}
