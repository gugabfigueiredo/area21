package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/gugabfigueiredo/area21"
	"github.com/gugabfigueiredo/area21/doctor"
	"github.com/gugabfigueiredo/area21/lab"
	"github.com/gugabfigueiredo/area21/versions"
)

var errUsage = errors.New("usage")

const usage = `usage: a21 <command> [flags]

commands:
  cluster     manage the isolated local k3d cluster (init, destroy)
  kubeconfig  print the isolated area21 kubeconfig path
  doctor      check local k3d, kubectl, helm, and isolated cluster readiness
  versions    print pinned component image versions (supports --override)
  up          create an isolated ephemeral area21 Kubernetes namespace
  down        delete an area21-managed Kubernetes namespace
  status      list active area21-managed Kubernetes namespaces`

type deps struct {
	lookup  doctor.Lookup
	docRun  doctor.Runner
	docStat doctor.Stat
	labRun  lab.Runner
	newID   func() (string, error)
}

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	err := run(ctx, os.Args[1:], os.Stdout, os.Stderr, deps{})
	switch {
	case err == nil:
	case errors.Is(err, errUsage):
		fmt.Fprintf(os.Stderr, "a21: %v\n%s\n", err, usage)
		os.Exit(2)
	default:
		fmt.Fprintln(os.Stderr, "a21:", err)
		os.Exit(1)
	}
}

func run(ctx context.Context, args []string, stdout, stderr io.Writer, d deps) error {
	if len(args) == 0 {
		return fmt.Errorf("%w: missing command", errUsage)
	}
	switch args[0] {
	case "-h", "--help", "help":
		fmt.Fprintln(stdout, usage)
		return nil
	case "cluster":
		return runCluster(ctx, args[1:], stdout, stderr, d)
	case "kubeconfig":
		return runKubeconfig(args[1:], stdout, stderr)
	case "doctor":
		return runDoctor(ctx, args[1:], stdout, stderr, d)
	case "versions":
		return runVersions(args[1:], stdout, stderr)
	case "up":
		return runUp(ctx, args[1:], stdout, stderr, d)
	case "down":
		return runDown(ctx, args[1:], stdout, stderr, d)
	case "status":
		return runStatus(ctx, args[1:], stdout, stderr, d)
	default:
		return fmt.Errorf("%w: unknown command %q", errUsage, args[0])
	}
}

func runKubeconfig(args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("kubeconfig", flag.ContinueOnError)
	fs.SetOutput(stderr)
	if err := fs.Parse(args); err != nil {
		return fmt.Errorf("%w: %w", errUsage, err)
	}
	if err := requireNoArgs(fs, "kubeconfig"); err != nil {
		return err
	}
	kc, err := lab.DefaultKubeconfig()
	if err != nil {
		return err
	}
	fmt.Fprintln(stdout, kc)
	return nil
}

func runCluster(ctx context.Context, args []string, stdout, stderr io.Writer, d deps) error {
	if len(args) == 0 {
		return fmt.Errorf("%w: cluster requires subcommand (init | destroy)", errUsage)
	}
	switch args[0] {
	case "init":
		return runClusterInit(ctx, args[1:], stdout, stderr, d)
	case "destroy":
		return runClusterDestroy(ctx, args[1:], stdout, stderr, d)
	default:
		return fmt.Errorf("%w: unknown cluster subcommand %q", errUsage, args[0])
	}
}

func runClusterInit(ctx context.Context, args []string, stdout, stderr io.Writer, d deps) error {
	fs := flag.NewFlagSet("cluster init", flag.ContinueOnError)
	fs.SetOutput(stderr)
	cfgPath := fs.String("config", "", "path to k3d cluster config (defaults to embedded template)")
	clusterName := fs.String("name", "area21", "k3d cluster name")
	kubeconfig := fs.String("kubeconfig", "", "isolated kubeconfig output path")
	if err := fs.Parse(args); err != nil {
		return fmt.Errorf("%w: %w", errUsage, err)
	}
	if err := requireNoArgs(fs, "cluster init"); err != nil {
		return err
	}
	if err := lab.ValidateClusterName(*clusterName); err != nil {
		return err
	}

	kc, err := resolveKubeconfig(*kubeconfig)
	if err != nil {
		return err
	}
	if err := ensureWritableKubeconfigTarget(kc, *clusterName); err != nil {
		return err
	}

	noopKC, cleanupNoop, err := newTempNoopKubeconfig()
	if err != nil {
		return err
	}
	defer cleanupNoop()

	probeRunner := d.labRun
	if probeRunner == nil {
		probeRunner = lab.ExecRunner{ExtraEnv: []string{"KUBECONFIG=" + noopKC}}
	}
	createRunner := d.labRun
	if createRunner == nil {
		createRunner = lab.ExecRunner{Stream: stderr, ExtraEnv: []string{"KUBECONFIG=" + noopKC}}
	}

	state, err := k3dClusterState(ctx, probeRunner, *clusterName)
	if err != nil {
		return err
	}
	created := false
	switch state {
	case clusterStopped:
		return fmt.Errorf("k3d cluster %q exists but is stopped; run `k3d cluster start %s` or `a21 cluster destroy --name %s`", *clusterName, *clusterName, *clusterName)
	case clusterMissing:
		resolvedCfg, cleanupCfg, err := resolveK3dConfig(*cfgPath, *clusterName)
		if err != nil {
			return err
		}
		defer cleanupCfg()

		createArgs := []string{
			"cluster", "create", *clusterName,
			"--config", resolvedCfg,
			"--kubeconfig-update-default=false",
			"--kubeconfig-switch-context=false",
		}
		if _, err := createRunner.Run(ctx, "k3d", createArgs...); err != nil {
			return fmt.Errorf("create k3d cluster: %w", err)
		}
		created = true
	case clusterRunning:
	}

	out, err := probeRunner.Run(ctx, "k3d", "kubeconfig", "get", *clusterName)
	if err != nil {
		rollbackCluster(ctx, probeRunner, *clusterName, created)
		return fmt.Errorf("export k3d kubeconfig: %w", err)
	}
	if len(bytes.TrimSpace(out)) == 0 {
		rollbackCluster(ctx, probeRunner, *clusterName, created)
		return fmt.Errorf("export k3d kubeconfig: empty output for cluster %q", *clusterName)
	}
	if err := writeIsolatedKubeconfig(kc, out); err != nil {
		rollbackCluster(ctx, probeRunner, *clusterName, created)
		return err
	}
	fmt.Fprintf(stdout, "cluster=%s kubeconfig=%s\n", *clusterName, kc)
	return nil
}

func runClusterDestroy(ctx context.Context, args []string, stdout, stderr io.Writer, d deps) error {
	fs := flag.NewFlagSet("cluster destroy", flag.ContinueOnError)
	fs.SetOutput(stderr)
	clusterName := fs.String("name", "area21", "k3d cluster name")
	kubeconfig := fs.String("kubeconfig", "", "isolated kubeconfig path to remove if matching")
	if err := fs.Parse(args); err != nil {
		return fmt.Errorf("%w: %w", errUsage, err)
	}
	if err := requireNoArgs(fs, "cluster destroy"); err != nil {
		return err
	}
	if err := lab.ValidateClusterName(*clusterName); err != nil {
		return err
	}

	kc, err := resolveKubeconfig(*kubeconfig)
	if err != nil {
		return err
	}
	ownsKC, err := lab.KubeconfigOwnedByCluster(kc, *clusterName)
	if err != nil {
		return err
	}

	noopKC, cleanupNoop, err := newTempNoopKubeconfig()
	if err != nil {
		return err
	}
	defer cleanupNoop()

	// WHY: k3d cluster delete rewrites $KUBECONFIG or ~/.kube/config; isolate to a throwaway file.
	runner := d.labRun
	if runner == nil {
		runner = lab.ExecRunner{Stream: stderr, ExtraEnv: []string{"KUBECONFIG=" + noopKC}}
	}
	if _, err := runner.Run(ctx, "k3d", "cluster", "delete", *clusterName); err != nil {
		return fmt.Errorf("delete k3d cluster: %w", err)
	}

	removed := "skipped"
	if ownsKC {
		if err := os.Remove(kc); err != nil && !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("remove kubeconfig %s: %w", kc, err)
		}
		removed = kc
	}
	fmt.Fprintf(stdout, "destroyed cluster=%s removed=%s\n", *clusterName, removed)
	return nil
}

func runDoctor(ctx context.Context, args []string, stdout, stderr io.Writer, d deps) error {
	fs := flag.NewFlagSet("doctor", flag.ContinueOnError)
	fs.SetOutput(stderr)
	kubeconfig := fs.String("kubeconfig", "", "path to isolated kubeconfig")
	kubeCtx := fs.String("context", "", "kubernetes context")
	remote := fs.Bool("remote", false, "skip local docker and k3d checks for remote clusters")
	if err := fs.Parse(args); err != nil {
		return fmt.Errorf("%w: %w", errUsage, err)
	}
	if err := requireNoArgs(fs, "doctor"); err != nil {
		return err
	}

	kc, err := resolveKubeconfig(*kubeconfig)
	if err != nil {
		return err
	}
	chk := doctor.NewChecker(d.lookup, d.docRun, doctor.Options{
		Kubeconfig: kc,
		Context:    *kubeCtx,
		Remote:     *remote,
		Stat:       d.docStat,
	})
	findings := chk.Run(ctx)
	for _, f := range findings {
		line := fmt.Sprintf("[%-5s] %-14s %s", f.Severity, f.Component, f.Message)
		if f.Hint != "" {
			line += " (" + f.Hint + ")"
		}
		fmt.Fprintln(stdout, line)
	}
	if doctor.HasErrors(findings) {
		return errors.New("environment checks failed")
	}
	return nil
}

func runVersions(args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("versions", flag.ContinueOnError)
	fs.SetOutput(stderr)
	file := fs.String("file", "", "path to versions.yaml (defaults to embedded manifest)")
	overrides := overrideMap{}
	fs.Var(&overrides, "override", "override a component tag (component=tag), repeatable")
	if err := fs.Parse(args); err != nil {
		return fmt.Errorf("%w: %w", errUsage, err)
	}
	if err := requireNoArgs(fs, "versions"); err != nil {
		return err
	}

	m, err := loadManifest(*file, overrides)
	if err != nil {
		return err
	}
	for _, name := range m.SortedNames() {
		c := m.Components[name]
		fmt.Fprintf(stdout, "%-16s %-48s %s\n", name, c.Image(), c.Milestone)
	}
	return nil
}

func runUp(ctx context.Context, args []string, stdout, stderr io.Writer, d deps) error {
	fs := flag.NewFlagSet("up", flag.ContinueOnError)
	fs.SetOutput(stderr)
	kubeconfig := fs.String("kubeconfig", "", "path to isolated kubeconfig")
	kubeCtx := fs.String("context", "", "kubernetes context")
	runID := fs.String("run-id", "", "explicit run id (defaults to random)")
	persist := fs.Bool("persist", false, "mark namespace as persistent staging")
	file := fs.String("file", "", "path to versions.yaml (defaults to embedded manifest)")
	overrides := overrideMap{}
	fs.Var(&overrides, "override", "override a component tag (component=tag), repeatable")
	if err := fs.Parse(args); err != nil {
		return fmt.Errorf("%w: %w", errUsage, err)
	}
	if err := requireNoArgs(fs, "up"); err != nil {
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

	mgr := lab.NewManager(d.labRun, lab.Options{
		Kubeconfig: kc,
		Context:    *kubeCtx,
		NewID:      d.newID,
	})
	env, err := mgr.Up(ctx, lab.UpOptions{
		RunID:      *runID,
		Persistent: *persist,
		Manifest:   m,
	})
	if err != nil {
		return err
	}
	fmt.Fprintf(stdout, "namespace=%s run_id=%s persistent=%t\n", env.Namespace, env.RunID, env.Persistent)
	return nil
}

func runDown(ctx context.Context, args []string, stdout, stderr io.Writer, d deps) error {
	fs := flag.NewFlagSet("down", flag.ContinueOnError)
	fs.SetOutput(stderr)
	kubeconfig := fs.String("kubeconfig", "", "path to isolated kubeconfig")
	kubeCtx := fs.String("context", "", "kubernetes context")
	force := fs.Bool("force", false, "allow deleting persistent staging namespaces")
	if err := fs.Parse(args); err != nil {
		return fmt.Errorf("%w: %w", errUsage, err)
	}
	if fs.NArg() != 1 {
		return fmt.Errorf("%w: down requires exactly one <namespace>", errUsage)
	}

	kc, err := resolveKubeconfig(*kubeconfig)
	if err != nil {
		return err
	}
	mgr := lab.NewManager(d.labRun, lab.Options{
		Kubeconfig: kc,
		Context:    *kubeCtx,
	})
	ns := fs.Arg(0)
	if err := mgr.Down(ctx, ns, lab.DownOptions{Force: *force}); err != nil {
		return err
	}
	fmt.Fprintf(stdout, "deleted %s\n", ns)
	return nil
}

func runStatus(ctx context.Context, args []string, stdout, stderr io.Writer, d deps) error {
	fs := flag.NewFlagSet("status", flag.ContinueOnError)
	fs.SetOutput(stderr)
	kubeconfig := fs.String("kubeconfig", "", "path to isolated kubeconfig")
	kubeCtx := fs.String("context", "", "kubernetes context")
	if err := fs.Parse(args); err != nil {
		return fmt.Errorf("%w: %w", errUsage, err)
	}
	if err := requireNoArgs(fs, "status"); err != nil {
		return err
	}

	kc, err := resolveKubeconfig(*kubeconfig)
	if err != nil {
		return err
	}
	mgr := lab.NewManager(d.labRun, lab.Options{
		Kubeconfig: kc,
		Context:    *kubeCtx,
	})
	items, err := mgr.List(ctx)
	if err != nil {
		return err
	}
	if len(items) == 0 {
		fmt.Fprintln(stdout, "no active area21 namespaces")
		return nil
	}
	for _, it := range items {
		fmt.Fprintf(stdout, "%-20s run_id=%-12s phase=%-12s ephemeral=%t\n", it.Name, it.RunID, it.Phase, it.Ephemeral)
	}
	return nil
}

type k3dState int

const (
	clusterMissing k3dState = iota
	clusterRunning
	clusterStopped
)

type k3dClusterInfo struct {
	Name           string `json:"name"`
	ServersRunning int    `json:"serversRunning"`
}

func k3dClusterState(ctx context.Context, runner lab.Runner, name string) (k3dState, error) {
	out, err := runner.Run(ctx, "k3d", "cluster", "list", "-o", "json")
	if err != nil {
		return clusterMissing, fmt.Errorf("list k3d clusters: %w", err)
	}
	if len(bytes.TrimSpace(out)) == 0 {
		return clusterMissing, nil
	}
	var clusters []k3dClusterInfo
	if err := json.Unmarshal(out, &clusters); err != nil {
		return clusterMissing, fmt.Errorf("decode k3d cluster list: %w", err)
	}
	for _, c := range clusters {
		if c.Name != name {
			continue
		}
		if c.ServersRunning > 0 {
			return clusterRunning, nil
		}
		return clusterStopped, nil
	}
	return clusterMissing, nil
}

func ensureWritableKubeconfigTarget(kc, clusterName string) error {
	info, err := os.Stat(kc)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return fmt.Errorf("stat kubeconfig %s: %w", kc, err)
	}
	if info.Size() == 0 {
		return nil
	}
	owned, err := lab.KubeconfigOwnedByCluster(kc, clusterName)
	if err != nil {
		return err
	}
	if !owned {
		return fmt.Errorf("refusing to overwrite %s: existing kubeconfig is not owned by k3d-%s", kc, clusterName)
	}
	return nil
}

func newTempNoopKubeconfig() (string, func(), error) {
	dir, err := os.MkdirTemp("", "a21-k3d-kc-*")
	if err != nil {
		return "", nil, fmt.Errorf("create temp kubeconfig dir: %w", err)
	}
	p := filepath.Join(dir, "noop.yaml")
	if err := os.WriteFile(p, nil, 0o600); err != nil {
		_ = os.RemoveAll(dir)
		return "", nil, fmt.Errorf("create temp kubeconfig file: %w", err)
	}
	return p, func() { _ = os.RemoveAll(dir) }, nil
}

func rollbackCluster(ctx context.Context, runner lab.Runner, name string, created bool) {
	if !created {
		return
	}
	cleanCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
	defer cancel()
	_, _ = runner.Run(cleanCtx, "k3d", "cluster", "delete", name)
}

func writeIsolatedKubeconfig(kc string, data []byte) error {
	dir := filepath.Dir(kc)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("create kubeconfig dir: %w", err)
	}
	tmp, err := os.CreateTemp(dir, ".area21-kc-*")
	if err != nil {
		return fmt.Errorf("create temp kubeconfig: %w", err)
	}
	tmpName := tmp.Name()
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
		return fmt.Errorf("chmod temp kubeconfig: %w", err)
	}
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
		return fmt.Errorf("write temp kubeconfig: %w", err)
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpName)
		return fmt.Errorf("close temp kubeconfig: %w", err)
	}
	if err := os.Rename(tmpName, kc); err != nil {
		_ = os.Remove(tmpName)
		return fmt.Errorf("rename kubeconfig %s: %w", kc, err)
	}
	return nil
}

func resolveK3dConfig(path, clusterName string) (string, func(), error) {
	if path != "" {
		return path, func() {}, nil
	}
	rendered, err := area21.RenderK3dConfig(clusterName)
	if err != nil {
		return "", nil, err
	}
	f, err := os.CreateTemp("", "area21-k3d-*.yaml")
	if err != nil {
		return "", nil, fmt.Errorf("create temp k3d config: %w", err)
	}
	if _, err := f.Write(rendered); err != nil {
		_ = f.Close()
		_ = os.Remove(f.Name())
		return "", nil, fmt.Errorf("write temp k3d config: %w", err)
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(f.Name())
		return "", nil, fmt.Errorf("close temp k3d config: %w", err)
	}
	return f.Name(), func() { _ = os.Remove(f.Name()) }, nil
}

func requireNoArgs(fs *flag.FlagSet, cmd string) error {
	if fs.NArg() != 0 {
		return fmt.Errorf("%w: %s takes no positional arguments, got %q", errUsage, cmd, strings.Join(fs.Args(), " "))
	}
	return nil
}

func resolveKubeconfig(flagVal string) (string, error) {
	if flagVal != "" {
		return lab.ValidateKubeconfig(flagVal)
	}
	return lab.DefaultKubeconfig()
}

func loadManifest(file string, overrides map[string]string) (versions.Manifest, error) {
	var (
		m   versions.Manifest
		err error
	)
	if file != "" {
		m, err = versions.Load(file)
	} else {
		m, err = area21.DefaultManifest()
	}
	if err != nil {
		return versions.Manifest{}, err
	}
	if len(overrides) == 0 {
		return m, nil
	}
	return m.WithOverrides(overrides)
}

type overrideMap map[string]string

func (o *overrideMap) String() string {
	return fmt.Sprint(map[string]string(*o))
}

func (o *overrideMap) Set(raw string) error {
	name, tag, err := versions.ParseOverride(raw)
	if err != nil {
		return err
	}
	if *o == nil {
		*o = make(map[string]string)
	}
	(*o)[name] = tag
	return nil
}
