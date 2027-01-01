package main

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"math"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/gugabfigueiredo/area21"
	"github.com/gugabfigueiredo/area21/doctor"
	"github.com/gugabfigueiredo/area21/lab"
	"github.com/gugabfigueiredo/area21/verify"
	"github.com/gugabfigueiredo/area21/versions"
)

var errUsage = errors.New("usage")

var partsUsage = "comma-separated parts instead of a profile, such as bitcoind,strfry (" + strings.Join(lab.PartNames(), ", ") + ", or your own as in --relay)"

const relayUsage = "nostr relay: strfry, nostr-rs-relay, khatru, or your own as image:<image>, build:<folder>, local:<port> (already running here) or a part file such as ./my-relay.yaml"

const usage = `usage: a21 <command> [flags]

commands:
  cluster     manage the isolated local k3d cluster (init, destroy)
  kubeconfig  print the isolated area21 kubeconfig path
  doctor      check local k3d, kubectl, helm, and isolated cluster readiness
  versions    print pinned component image versions (supports --override)
  up          create an isolated area21 namespace, empty or with a profile (--profile core) or parts (--parts bitcoind,strfry)
  add         add one part to a running lab (add <lab> <part>)
  rm          remove one part of a running lab with its data (rm <lab> <part>)
  stop        stop one part and keep its address and data (stop <lab> <part>)
  start       bring a stopped part back (start <lab> <part>)
  down        delete an area21-managed Kubernetes namespace
  status      list active area21-managed Kubernetes namespaces and their parts; with a <lab>, how each part is doing
  verify      run cross-seam contract checks in an ephemeral namespace (supports --override)
  obs         manage cluster-wide Prometheus + Grafana observability stack (up, down, status, seed, verify)
  relay       build and import the programmable a21-relay image into local k3d (build)
  zap         build and import the LNURL-pay and NIP-57 a21-zap image into local k3d (build)
  mine        mine regtest blocks in an active area21 namespace
  fund        send regtest BTC from bitcoind to an address in a namespace
  surfaces    list what an outsider finds open in a lab: every TCP port of every part (surfaces <lab>)
  watch       warn at the first sign that payments in a lab go wrong, while they do (watch <lab>)
  test        run the test cases of a file, each in a lab of its own, and say which hold; --use and --set change them (test <file>)
  logs        dump pod status, Kubernetes events, and recent logs for a namespace`

type deps struct {
	lookup     doctor.Lookup
	docRun     doctor.Runner
	docStat    doctor.Stat
	labRun     lab.Runner
	httpClient *http.Client
	newID      func() (string, error)
}

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), endingSignals()...)
	defer stop()

	err := run(ctx, os.Args[1:], os.Stdout, os.Stderr, deps{})
	switch {
	case err == nil, errors.Is(err, flag.ErrHelp):
	case errors.Is(err, errUsage):
		fmt.Fprintf(os.Stderr, "a21: %s\n%s\n", harmless(err.Error()), usage)
		os.Exit(2)
	default:
		fmt.Fprintln(os.Stderr, "a21:", harmless(err.Error()))
		os.Exit(exitCode(err))
	}
}

// exitCode tells a wrong change and a test that did not pass from an a21 that could not do its work.
func exitCode(err error) int {
	switch {
	case errors.Is(err, lab.ErrInvalidChange):
		return 2
	case errors.Is(err, errTestFailed):
		return 3
	case errors.Is(err, errTestInconclusive):
		return 4
	default:
		return 1
	}
}

// endingSignals leaves out a hangup that whoever started a21 chose to ignore, as nohup does.
func endingSignals() []os.Signal {
	out := []os.Signal{os.Interrupt, syscall.SIGTERM}
	if !signal.Ignored(syscall.SIGHUP) {
		out = append(out, syscall.SIGHUP)
	}
	return out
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
	case "add":
		return runAdd(ctx, args[1:], stdout, stderr, d)
	case "rm":
		return runRemove(ctx, args[1:], stdout, stderr, d)
	case "stop", "start":
		return runStopStart(ctx, args[0], args[1:], stdout, stderr, d)
	case "down":
		return runDown(ctx, args[1:], stdout, stderr, d)
	case "status":
		return runStatus(ctx, args[1:], stdout, stderr, d)
	case "verify":
		return runVerify(ctx, args[1:], stdout, stderr, d)
	case "obs":
		return runObs(ctx, args[1:], stdout, stderr, d)
	case "relay":
		return runImage(ctx, relayImage, args[1:], stdout, stderr, d)
	case "zap":
		return runImage(ctx, zapImage, args[1:], stdout, stderr, d)
	case "mine":
		return runMine(ctx, args[1:], stdout, stderr, d)
	case "fund":
		return runFund(ctx, args[1:], stdout, stderr, d)
	case "surfaces":
		return runSurfaces(ctx, args[1:], stdout, stderr, d)
	case "watch":
		return runWatch(ctx, args[1:], stdout, stderr, d)
	case "test":
		return runTest(ctx, args[1:], stdout, stderr, d)
	case "logs":
		return runLogs(ctx, args[1:], stdout, stderr, d)
	default:
		return fmt.Errorf("%w: unknown command %q", errUsage, args[0])
	}
}

func parseFlags(fs *flag.FlagSet, args []string) error {
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return flag.ErrHelp
		}
		return fmt.Errorf("%w: %w", errUsage, err)
	}
	return nil
}

func runKubeconfig(args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("kubeconfig", flag.ContinueOnError)
	fs.SetOutput(stderr)
	if err := parseFlags(fs, args); err != nil {
		return err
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
	if err := parseFlags(fs, args); err != nil {
		return err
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
		return fmt.Errorf("k3d cluster %q exists but is stopped; run `k3d cluster start %s` or `a21 cluster destroy --name %s --kubeconfig %s --force`, which also deletes the scorecard and its history", *clusterName, *clusterName, *clusterName, kc)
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
		if *cfgPath == "" {
			if err := lab.FixNodeAddresses(ctx, createRunner, *clusterName); err != nil {
				rollbackCluster(ctx, probeRunner, *clusterName, created)
				return err
			}
		}
	case clusterRunning:
	}
	ours := created || *clusterName == defaultClusterName
	if !ours {
		// WHY: a missing or unreadable file proves nothing, and then the cluster may be one that somebody else made https://k3d.io/stable/usage/kubeconfig/
		ours, _ = lab.KubeconfigOwnedByCluster(kc, *clusterName)
	}
	if ours {
		if err := lab.KeepPodIPv6Out(ctx, probeRunner, *clusterName); err != nil {
			rollbackCluster(ctx, probeRunner, *clusterName, created)
			return err
		}
	} else {
		fmt.Fprintf(stderr, "a21: warning: cluster %s was not made by this a21, so its nodes stay as they are; `a21 doctor` tells whether parts can get past the network rules over IPv6\n", *clusterName)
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

const defaultClusterName = "area21"

func runClusterDestroy(ctx context.Context, args []string, stdout, stderr io.Writer, d deps) error {
	fs := flag.NewFlagSet("cluster destroy", flag.ContinueOnError)
	fs.SetOutput(stderr)
	clusterName := fs.String("name", defaultClusterName, "k3d cluster name")
	kubeconfig := fs.String("kubeconfig", "", "isolated kubeconfig path to remove if matching")
	force := fs.Bool("force", false, "confirm deleting the cluster with the scorecard, its history and every lab")
	if err := parseFlags(fs, args); err != nil {
		return err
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

	if *clusterName != defaultClusterName && !ownsKC {
		return fmt.Errorf("refusing to destroy cluster %s: %s does not belong to it, so area21 may not have created it", *clusterName, kc)
	}
	if !*force {
		return fmt.Errorf("destroying cluster %s also deletes the scorecard, its history and every lab; pass --force to confirm", *clusterName)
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
	if err := parseFlags(fs, args); err != nil {
		return err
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
	if err := parseFlags(fs, args); err != nil {
		return err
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
	profileRaw := fs.String("profile", "none", "module profile (none, core, bitcoin, nostr, lightning, zaps, nwc)")
	relayRaw := fs.String("relay", "strfry", relayUsage)
	walletRaw := fs.String("wallet", "", "wallet service for profile nwc (default alby-hub)")
	partsRaw := fs.String("parts", "", partsUsage)
	requireAuth := fs.Bool("require-auth", false, "require NIP-42 login: khatru, or your own relay when its settings demand it")
	persist := fs.Bool("persist", false, "mark namespace as persistent staging")
	keepOnFailure := fs.Bool("keep-on-failure", false, "keep namespace if deployment fails")
	file := fs.String("file", "", "path to versions.yaml (defaults to embedded manifest)")
	overrides := overrideMap{}
	fs.Var(&overrides, "override", "override a component tag (component=tag), repeatable")
	if err := parseFlags(fs, args); err != nil {
		return err
	}
	if err := requireNoArgs(fs, "up"); err != nil {
		return err
	}

	chosen, err := chooseParts(fs, *profileRaw, *relayRaw, *walletRaw, *partsRaw)
	if err != nil {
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
		Notice:     notice(stderr),
	})
	announceOutside(stderr, chosen.deployed)
	env, err := mgr.Up(ctx, lab.UpOptions{
		RunID:         *runID,
		Profile:       chosen.profile,
		Relay:         chosen.relay,
		Wallet:        chosen.wallet,
		Parts:         chosen.parts,
		RequireAuth:   *requireAuth,
		Persistent:    *persist,
		KeepOnFailure: *keepOnFailure,
		Manifest:      m,
		ChartsFS:      area21.ChartsFS(),
	})
	if err != nil {
		return err
	}
	if env.Profile == "" {
		fmt.Fprintf(stdout, "namespace=%s run_id=%s parts=%s persistent=%t\n", env.Namespace, env.RunID, env.Parts, env.Persistent)
	} else {
		fmt.Fprintf(stdout, "namespace=%s run_id=%s profile=%s relay=%s persistent=%t\n", env.Namespace, env.RunID, env.Profile, cmp.Or(env.Parts.Filling(lab.RoleRelay), "none"), env.Persistent)
	}
	printParts(stdout, env)
	warnNetworkRules(ctx, stderr, d.labRun, kc, *kubeCtx)
	return holdLocal(ctx, mgr, &env, stderr, "takes the lab down", "deleted "+env.Namespace)
}

func warnNetworkRules(ctx context.Context, stderr io.Writer, runner lab.CommandRunner, kc, kubeCtx string) {
	if runner == nil {
		runner = lab.ExecRunner{}
	}
	var open *lab.PodIPv6Error
	err := lab.CheckPodIPv6(ctx, runner, kc, kubeCtx)
	switch {
	case err == nil, errors.Is(err, lab.ErrPodIPv6Untried):
	case errors.As(err, &open):
		fmt.Fprintf(stderr, "a21: warning: %v; run `a21 cluster init --name %s --kubeconfig %s`, which interrupts nothing\n", err, open.Cluster, kc)
	default:
		fmt.Fprintf(stderr, "a21: warning: %v\n", err)
	}
	err = lab.CheckNetworkRules(ctx, runner, kc, kubeCtx)
	var broken *lab.BrokenRulesError
	switch {
	case err == nil, errors.Is(err, lab.ErrRulesUnchecked) && !errors.Is(err, lab.ErrNodeNotAsked):
	case errors.As(err, &broken):
		fmt.Fprintf(stderr, "a21: warning: %v; parts can reach what a rule forbids until you run `%s`, which interrupts every lab and empties parts that keep their data in memory\n", err, broken.Repair())
	default:
		fmt.Fprintf(stderr, "a21: warning: %v\n", err)
	}
}

func printParts(stdout io.Writer, env lab.Env) {
	if env.Parts.Has(lab.RoleChain) {
		fmt.Fprintf(stdout, "bitcoind_rpc_user=%s bitcoind_rpc_pass=%s\n", env.Credentials.BitcoindRPCUser, env.Credentials.BitcoindRPCPass)
		fmt.Fprintf(stdout, "bitcoind_rpc_login=kubectl --kubeconfig %s -n %s exec deploy/bitcoind -- cat /home/bitcoin/.bitcoin/regtest/.cookie\n", env.Kubeconfig, env.Namespace)
		fmt.Fprintf(stdout, "port_forward_bitcoind=kubectl --kubeconfig %s -n %s port-forward deployment/bitcoind :18443 :28332 :28333\n", env.Kubeconfig, env.Namespace)
	}
	if env.Parts.Software(lab.RoleShopNode) == "cln" {
		fmt.Fprintf(stdout, "cln_alice_pubkey=%s cln_alice_rune=%s\n", env.Credentials.CLNAlicePubKey, env.Credentials.CLNAliceRune)
		fmt.Fprintf(stdout, "cln_bob_pubkey=%s cln_bob_rune=%s\n", env.Credentials.CLNBobPubKey, env.Credentials.CLNBobRune)
		fmt.Fprintf(stdout, "port_forward_cln=kubectl --kubeconfig %s -n %s port-forward deployment/cln-alice :7171\n", env.Kubeconfig, env.Namespace)
	}
	if node := env.Parts.Filling(lab.RoleWalletNode); env.Parts.Software(lab.RoleWalletNode) == "lnd" {
		fmt.Fprintf(stdout, "lnd_pubkey=%s\n", env.Credentials.LNDPubKey)
		fmt.Fprintf(stdout, "lnd_macaroon_hex=kubectl --kubeconfig %s -n %s exec deploy/%s -c lnd -- cat /root/.lnd/data/chain/bitcoin/regtest/admin.macaroon | od -An -v -tx1 | tr -d ' \\n'\n", env.Kubeconfig, env.Namespace, node)
		fmt.Fprintf(stdout, "lnd_tls_cert=kubectl --kubeconfig %s -n %s exec deploy/%s -c lnd -- cat /root/.lnd/tls.cert\n", env.Kubeconfig, env.Namespace, node)
		fmt.Fprintf(stdout, "port_forward_lnd=kubectl --kubeconfig %s -n %s port-forward svc/%s :10009 :8080\n", env.Kubeconfig, env.Namespace, node)
	}
	if env.Endpoints.NostrRelayIngress != "" {
		fmt.Fprintf(stdout, "relay=%s\n", lab.RelayURL(env.Parts.Filling(lab.RoleRelay)))
		fmt.Fprintf(stdout, "relay_ingress=%s\n", env.Endpoints.NostrRelayIngress)
		fmt.Fprintf(stdout, "port_forward_relay=kubectl --kubeconfig %s -n %s port-forward svc/%s :7777\n", env.Kubeconfig, env.Namespace, env.Parts.Filling(lab.RoleRelay))
	}
	if env.Parts.Has(lab.RoleZap) {
		fmt.Fprintf(stdout, "zap_nostr_pubkey=%s zap_lnurlp_path=/.well-known/lnurlp/%s\n", env.Credentials.ZapNostrPubKey, lab.ZapUser)
		fmt.Fprintf(stdout, "port_forward_zap=kubectl --kubeconfig %s -n %s port-forward svc/zap :8080\n", env.Kubeconfig, env.Namespace)
	}
	if env.Parts.Has(lab.RoleWallet) {
		fmt.Fprintf(stdout, "wallet=%s wallet_budget_sat=%d\n", env.Parts.Filling(lab.RoleWallet), lab.WalletBudgetSat)
		fmt.Fprintf(stdout, "wallet_payer_uri=%s\nwallet_reader_uri=%s\nwallet_app_uri=%s\n", env.Credentials.WalletPayerURI, env.Credentials.WalletReaderURI, env.Credentials.WalletAppURI)
	}
}

func holdLocal(ctx context.Context, mgr *lab.Manager, env *lab.Env, stderr io.Writer, effect, done string) error {
	for _, part := range env.Parts.Outside() {
		if part.Local == "" {
			continue
		}
		name := env.Parts.Filling(lab.RoleRelay)
		fmt.Fprintf(stderr, "a21: the lab reaches %s at %s through this command; Ctrl-C %s\n", name, part.Local, effect)
		if mgr.AwaitLoss(ctx, env) {
			_ = env.Close()
			return fmt.Errorf("%s was removed from %s, so this command has nothing left to connect", name, env.Namespace)
		}
		cleanCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Minute)
		defer cancel()
		released, err := mgr.Release(cleanCtx, env)
		if err != nil {
			return fmt.Errorf("cleanup %s: %w", env.Namespace, err)
		}
		if released {
			fmt.Fprintf(stderr, "a21: %s\n", done)
		} else {
			fmt.Fprintf(stderr, "a21: %s was removed from %s before; nothing changed\n", name, env.Namespace)
		}
		return nil
	}
	return nil
}

func runAdd(ctx context.Context, args []string, stdout, stderr io.Writer, d deps) error {
	fs := flag.NewFlagSet("add", flag.ContinueOnError)
	fs.SetOutput(stderr)
	kubeconfig := fs.String("kubeconfig", "", "path to isolated kubeconfig")
	kubeCtx := fs.String("context", "", "kubernetes context")
	name := fs.String("name", "", "name and address of a wallet's node, relay, wallet or app in the lab (default: the part's own name)")
	relays := fs.String("relay", "", "relays a wallet uses, by name, separated by commas (default: the only relay)")
	node := fs.String("node", "", "Lightning node behind a wallet or the zap service, by name (default: the only one)")
	wallet := fs.String("wallet", "", "wallet that an app uses, by name (default: the only one)")
	requireAuth := fs.Bool("require-auth", false, "require NIP-42 login on khatru")
	inFrontOf := fs.String("in-front-of", "", "relay that "+lab.HostileRelay+" hides, by name (default: the only relay)")
	stepsFile := fs.String("steps", "", "file with what an actor does: "+lab.AppPart+" needs one, and without one "+lab.HostileRelay+" passes on everything")
	hold := fs.Duration("hold", 0, "how long "+lab.WaitingShop+" holds a payment before it takes the money, such as 20s")
	keepOnFailure := fs.Bool("keep-on-failure", false, "keep the part if it does not start")
	file := fs.String("file", "", "path to versions.yaml (defaults to embedded manifest)")
	overrides := overrideMap{}
	fs.Var(&overrides, "override", "override a component tag (component=tag), repeatable")
	rest, err := parseMixed(fs, args)
	if err != nil {
		return err
	}
	if len(rest) != 2 {
		return fmt.Errorf("%w: add takes <lab> <part>; parts: %s, or your own as in up --relay", errUsage, strings.Join(slices.Concat(lab.PartNames(), lab.ActorNames()), ", "))
	}
	parts, err := lab.ParsePart(rest[1])
	if err != nil {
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
	var steps []byte
	if *stepsFile != "" {
		if steps, err = os.ReadFile(*stepsFile); err != nil {
			return fmt.Errorf("read steps: %w", err)
		}
	}
	mgr := lab.NewManager(d.labRun, lab.Options{Kubeconfig: kc, Context: *kubeCtx, Notice: notice(stderr)})
	announceOutside(stderr, parts)
	if name := parts.String(); slices.Contains(lab.ActorNames(), name) {
		fmt.Fprintf(stderr, "a21: preparing %s; a first build can take a minute\n", name)
	}
	env, err := mgr.Add(ctx, labNamespace(rest[0]), lab.AddOptions{
		Part: rest[1], Name: *name, Relays: splitList(*relays), Node: *node, Wallet: *wallet, InFrontOf: *inFrontOf, Steps: steps, Hold: *hold, RequireAuth: *requireAuth, KeepOnFailure: *keepOnFailure, Manifest: m, ChartsFS: area21.ChartsFS(),
	})
	if err != nil {
		return err
	}
	fmt.Fprintf(stdout, "namespace=%s run_id=%s added=%s\n", env.Namespace, env.RunID, env.Parts)
	printParts(stdout, env)
	if env.Parts.Has(lab.RoleApp) {
		fmt.Fprintf(stdout, "app_log=kubectl --kubeconfig %s -n %s logs deploy/%s\n", env.Kubeconfig, env.Namespace, env.Parts.Filling(lab.RoleApp))
	}
	warnNetworkRules(ctx, stderr, d.labRun, kc, *kubeCtx)
	return holdLocal(ctx, mgr, &env, stderr, "removes it from the lab", "removed "+env.Parts.String()+" from "+env.Namespace)
}

func runRemove(ctx context.Context, args []string, stdout, stderr io.Writer, d deps) error {
	fs := flag.NewFlagSet("rm", flag.ContinueOnError)
	fs.SetOutput(stderr)
	kubeconfig := fs.String("kubeconfig", "", "path to isolated kubeconfig")
	kubeCtx := fs.String("context", "", "kubernetes context")
	force := fs.Bool("force", false, "remove a relay that runs on this machine although its a21 command is gone")
	rest, err := parseMixed(fs, args)
	if err != nil {
		return err
	}
	if len(rest) != 2 {
		return fmt.Errorf("%w: rm takes <lab> <part>", errUsage)
	}
	kc, err := resolveKubeconfig(*kubeconfig)
	if err != nil {
		return err
	}
	mgr := lab.NewManager(d.labRun, lab.Options{Kubeconfig: kc, Context: *kubeCtx, Notice: notice(stderr)})
	ns := labNamespace(rest[0])
	removed, err := mgr.Remove(ctx, ns, rest[1], lab.RemoveOptions{Force: *force})
	if err != nil {
		return err
	}
	fmt.Fprintf(stdout, "removed %s from %s\n", removed.Part, ns)
	if len(removed.UsedBy) == 0 {
		return nil
	}
	users := strings.Join(removed.UsedBy, " and ")
	if removed.Replaceable {
		fmt.Fprintf(stderr, "a21: %s is set to use %s; a relay you add with --name %s takes over that address and starts empty\n", users, lab.RelayURL(removed.Part), removed.Part)
		return nil
	}
	fmt.Fprintf(stderr, "a21: %s depended on it and cannot use a new %s, so remove them before you add one\n", users, removed.Part)
	return nil
}

func runStopStart(ctx context.Context, action string, args []string, stdout, stderr io.Writer, d deps) error {
	fs := flag.NewFlagSet(action, flag.ContinueOnError)
	fs.SetOutput(stderr)
	kubeconfig := fs.String("kubeconfig", "", "path to isolated kubeconfig")
	kubeCtx := fs.String("context", "", "kubernetes context")
	rest, err := parseMixed(fs, args)
	if err != nil {
		return err
	}
	if len(rest) != 2 {
		return fmt.Errorf("%w: %s takes <lab> <part>", errUsage, action)
	}
	kc, err := resolveKubeconfig(*kubeconfig)
	if err != nil {
		return err
	}
	mgr := lab.NewManager(d.labRun, lab.Options{Kubeconfig: kc, Context: *kubeCtx, Notice: notice(stderr)})
	ns := labNamespace(rest[0])
	if action == "start" {
		if err := mgr.Start(ctx, ns, rest[1]); err != nil {
			return err
		}
		fmt.Fprintf(stdout, "started %s in %s\n", strings.TrimSpace(rest[1]), ns)
		return nil
	}
	stopped, err := mgr.Stop(ctx, ns, rest[1])
	if err != nil {
		return err
	}
	fmt.Fprintf(stdout, "stopped %s in %s\n", stopped.Part, ns)
	if len(stopped.UsedBy) > 0 {
		fmt.Fprintf(stderr, "a21: still running without %s: %s\n", stopped.Part, strings.Join(stopped.UsedBy, " and "))
	}
	if stopped.Forgets {
		fmt.Fprintf(stderr, "a21: %s keeps its data in memory only, so it comes back without it\n", stopped.Part)
	}
	return nil
}

func splitList(raw string) []string {
	if raw == "" {
		return nil
	}
	return strings.Split(raw, ",")
}

// parseMixed reads flags before, between and after the other arguments, which it returns.
func parseMixed(fs *flag.FlagSet, args []string) ([]string, error) {
	var rest []string
	for {
		if err := parseFlags(fs, args); err != nil {
			return nil, err
		}
		if fs.NArg() == 0 {
			return rest, nil
		}
		rest, args = append(rest, fs.Arg(0)), fs.Args()[1:]
	}
}

func notice(stderr io.Writer) func(string) {
	return func(message string) { fmt.Fprintf(stderr, "a21: %s\n", message) }
}

func labNamespace(name string) string {
	if strings.HasPrefix(name, lab.NamespacePrefix) {
		return name
	}
	return lab.NamespacePrefix + name
}

type partChoice struct {
	name     string
	profile  lab.Profile
	relay    lab.RelayVariant
	wallet   lab.WalletVariant
	parts    lab.Parts
	deployed lab.Parts
}

func chooseParts(fs *flag.FlagSet, profileRaw, relayRaw, walletRaw, partsRaw string) (partChoice, error) {
	if flagWasSet(fs, "parts") {
		for _, name := range []string{"profile", "relay", "wallet"} {
			if flagWasSet(fs, name) {
				return partChoice{}, fmt.Errorf("%w: --parts already names every part; drop --%s", errUsage, name)
			}
		}
		parts, err := lab.ParseParts(partsRaw)
		if err != nil {
			return partChoice{}, err
		}
		return partChoice{name: "--parts " + parts.String(), parts: parts, deployed: parts}, nil
	}

	profile, err := lab.ParseProfile(profileRaw)
	if err != nil {
		return partChoice{}, err
	}
	relay, err := lab.ParseRelayVariant(relayRaw)
	if err != nil {
		return partChoice{}, err
	}
	wallet, err := parseWallet(walletRaw, profile)
	if err != nil {
		return partChoice{}, err
	}
	deployed, err := profile.Parts(relay, wallet)
	if err != nil {
		return partChoice{}, err
	}
	return partChoice{name: "profile " + string(profile), profile: profile, relay: relay, wallet: wallet, deployed: deployed}, nil
}

func announceOutside(stderr io.Writer, parts lab.Parts) {
	for _, part := range parts.Outside() {
		if part.Local != "" {
			fmt.Fprintf(stderr, "a21: connecting the lab to %s at %s; the first time, building the bridge can take a minute\n", part.Name, part.Local)
			continue
		}
		fmt.Fprintf(stderr, "a21: preparing %s from %s; a first build or pull can take minutes\n", part.Name, part.Source())
	}
}

func outsideNames(parts lab.Parts) []string {
	var names []string
	for _, part := range parts.Outside() {
		names = append(names, part.Name)
	}
	return names
}

func parseWallet(raw string, profile lab.Profile) (lab.WalletVariant, error) {
	if !profile.Has(lab.RoleWallet) {
		if raw != "" {
			return "", fmt.Errorf("%w: --wallet has no effect: profile %s deploys no wallet service", errUsage, profile)
		}
		return "", nil
	}
	return lab.ParseWalletVariant(raw)
}

type imageBuild struct {
	command    string
	component  string
	dockerfile string
}

var (
	relayImage = imageBuild{command: "relay", component: "khatru", dockerfile: "Dockerfile.relay"}
	zapImage   = imageBuild{command: "zap", component: "zap", dockerfile: "Dockerfile.zap"}
)

func runImage(ctx context.Context, img imageBuild, args []string, stdout, stderr io.Writer, d deps) error {
	if len(args) == 0 {
		return fmt.Errorf("%w: %s requires subcommand (build)", errUsage, img.command)
	}
	if args[0] != "build" {
		return fmt.Errorf("%w: unknown %s subcommand %q", errUsage, img.command, args[0])
	}
	return runImageBuild(ctx, img, args[1:], stdout, stderr, d)
}

func runImageBuild(ctx context.Context, build imageBuild, args []string, stdout, stderr io.Writer, d deps) error {
	fs := flag.NewFlagSet(build.command+" build", flag.ContinueOnError)
	fs.SetOutput(stderr)
	clusterName := fs.String("cluster", "area21", "k3d cluster name to import image into")
	contextDir := fs.String("dir", ".", "area21 repository directory containing "+build.dockerfile)
	skipImport := fs.Bool("no-import", false, "build docker image without importing into k3d")
	if err := parseFlags(fs, args); err != nil {
		return err
	}
	if err := requireNoArgs(fs, build.command+" build"); err != nil {
		return err
	}
	if !*skipImport {
		if err := lab.ValidateClusterName(*clusterName); err != nil {
			return err
		}
	}

	m, err := area21.DefaultManifest()
	if err != nil {
		return err
	}
	comp, ok := m.Components[build.component]
	if !ok {
		return fmt.Errorf("%s component missing from versions.yaml", build.component)
	}
	img := comp.Image()
	dockerfile := filepath.Join(*contextDir, build.dockerfile)

	runner := d.labRun
	if runner == nil {
		runner = lab.ExecRunner{Stream: stderr}
	}
	if _, err := runner.Run(ctx, "docker", "build", "-f", dockerfile, "-t", img, *contextDir); err != nil {
		return fmt.Errorf("build %s image %s: %w", build.command, img, err)
	}
	if !*skipImport {
		if err := lab.NewManager(runner, lab.Options{}).ImportImage(ctx, *clusterName, img); err != nil {
			return fmt.Errorf("import %s image %s into k3d-%s: %w", build.command, img, *clusterName, err)
		}
		fmt.Fprintf(stdout, "image=%s cluster=%s\n", img, *clusterName)
		return nil
	}
	fmt.Fprintf(stdout, "image=%s\n", img)
	return nil
}

func runVerify(ctx context.Context, args []string, stdout, stderr io.Writer, d deps) error {
	fs := flag.NewFlagSet("verify", flag.ContinueOnError)
	fs.SetOutput(stderr)
	kubeconfig := fs.String("kubeconfig", "", "path to isolated kubeconfig")
	kubeCtx := fs.String("context", "", "kubernetes context")
	profileRaw := fs.String("profile", "core", "module profile to verify (core, bitcoin, nostr, lightning, zaps, nwc)")
	relayRaw := fs.String("relay", "strfry", relayUsage)
	walletRaw := fs.String("wallet", "", "wallet service for profile nwc (default alby-hub)")
	partsRaw := fs.String("parts", "", partsUsage)
	requireAuth := fs.Bool("require-auth", false, "verify that the relay demands a NIP-42 login: khatru, or your own relay when its settings demand it")
	checkIngress := fs.Bool("check-ingress", true, "verify local k3d Traefik ingress routing on 127.0.0.1:21080")
	keepOnFailure := fs.Bool("keep-on-failure", false, "keep namespace when a contract check fails")
	pushgatewayURL := fs.String("pushgateway", "", "explicit Pushgateway URL for publishing contract metrics")
	metricsTarget := fs.String("target", "", "metrics target label (defaults to baseline, to override:<k=v> when images differ from the pinned manifest, or to the name of your own part)")
	noMetrics := fs.Bool("no-metrics", false, "skip publishing contract metrics to Pushgateway")
	file := fs.String("file", "", "path to versions.yaml (defaults to embedded manifest)")
	overrides := overrideMap{}
	fs.Var(&overrides, "override", "override a component tag (component=tag), repeatable")
	if err := parseFlags(fs, args); err != nil {
		return err
	}
	if err := requireNoArgs(fs, "verify"); err != nil {
		return err
	}

	if profile, err := lab.ParseProfile(*profileRaw); err == nil && profile == lab.ProfileNone && !flagWasSet(fs, "parts") {
		return fmt.Errorf("%w: verify requires a profile with modules (core, bitcoin, nostr, lightning, zaps, nwc)", errUsage)
	}
	chosen, err := chooseParts(fs, *profileRaw, *relayRaw, *walletRaw, *partsRaw)
	if err != nil {
		return err
	}
	if err := verify.CheckParts(chosen.deployed); err != nil {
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

	doIngress := *checkIngress
	if doIngress && !flagWasSet(fs, "check-ingress") {
		if isLocalK3d, _ := lab.KubeconfigOwnedByCluster(kc, "area21"); !isLocalK3d {
			doIngress = false
		}
	}

	deployed := chosen.deployed.Components()
	for name := range overrides {
		if name == "coredns" {
			return fmt.Errorf("%w: --override coredns: the name server is equipment of the lab, not a part that verify judges; `a21 up` and `a21 add` take it", errUsage)
		}
		if !slices.Contains(deployed, name) {
			return fmt.Errorf("%w: --override %s has no effect: %s deploys only %s", errUsage, name, chosen.name, strings.Join(deployed, ", "))
		}
	}
	target, err := metricsTargetFor(*metricsTarget, m, deployed, outsideNames(chosen.deployed))
	if err != nil {
		return err
	}
	publish := func(results []verify.Result) error {
		if *noMetrics {
			return nil
		}
		pushCfg, explicit := resolvePushConfig(kc, *pushgatewayURL, d.httpClient)
		return publishVerifyResults(ctx, stdout, stderr, pushCfg, explicit, target, results)
	}
	verifyOpts := verify.Options{RequireAuth: *requireAuth, CheckIngress: doIngress}

	mgr := lab.NewManager(d.labRun, lab.Options{
		Kubeconfig: kc,
		Context:    *kubeCtx,
		NewID:      d.newID,
		Notice:     notice(stderr),
	})
	announceOutside(stderr, chosen.deployed)
	env, err := mgr.Up(ctx, lab.UpOptions{
		Profile:       chosen.profile,
		Relay:         chosen.relay,
		Wallet:        chosen.wallet,
		Parts:         chosen.parts,
		RequireAuth:   *requireAuth,
		KeepOnFailure: *keepOnFailure,
		PortForward:   true,
		Manifest:      m,
		ChartsFS:      area21.ChartsFS(),
	})
	if errors.Is(err, lab.ErrInvalidRelayOption) {
		return err
	}
	if err != nil {
		var deployErr *lab.DeployError
		if !errors.As(err, &deployErr) || errors.Is(err, exec.ErrNotFound) {
			fmt.Fprintln(stderr, "a21: no component could be blamed; scorecard not updated")
			return err
		}
		wanted := lab.Env{
			Parts:    chosen.deployed,
			Relay:    lab.RelayVariant(chosen.deployed.Filling(lab.RoleRelay)),
			Wallet:   lab.WalletVariant(chosen.deployed.Filling(lab.RoleWallet)),
			Manifest: deployErr.Manifest,
		}
		failed := verify.FailComponent(wanted, verifyOpts, deployErr.Component, deployErr.Err)
		printVerifyResults(stdout, failed)
		fmt.Fprintf(stderr, "a21: %s did not come up; contracts not listed above did not run\n", deployErr.Component)
		return errors.Join(err, publish(failed))
	}

	results := verify.RunAll(ctx, env, verifyOpts)
	passed := verify.AllPassed(results)
	var unjudged []verify.Result
	lost := "its connection to " + string(env.Relay)
	if !passed {
		outages, refused := env.LocalProblems()
		if refused != nil {
			fmt.Fprintf(stderr, "a21: %s did not accept every connection: %v\n", env.Relay, refused)
		}
		results, unjudged = splitUnjudged(results, outages)
		if mgr.NetworkLost(ctx, env) {
			judged := results
			results = nil
			for _, r := range judged {
				if r.Passed {
					results = append(results, r)
				} else {
					unjudged = append(unjudged, r)
				}
			}
			lost = "its name server lab-dns"
		}
	}
	_ = env.Close()

	printVerifyResults(stdout, results)
	var verifyErr error
	if len(results) > 0 {
		verifyErr = publish(results)
	}
	for _, r := range unjudged {
		fmt.Fprintf(stderr, "a21: not judged and not published: %s %s failed while the lab had lost %s: %v\n", r.Seam, r.Check, lost, r.Err)
	}
	if len(unjudged) > 0 {
		verifyErr = errors.Join(fmt.Errorf("%w: it lost %s during %d checks", lab.ErrLabFault, lost, len(unjudged)), verifyErr)
	}

	if len(results) > 0 && !verify.AllPassed(results) {
		verifyErr = errors.Join(errors.New("contract verification failed"), verifyErr)
	}
	reportSurfaces(ctx, mgr, env.Namespace, stdout, stderr)
	if !passed {
		diagCtx, diagCancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
		if diag, diagErr := mgr.Diagnostics(diagCtx, env.Namespace); diagErr == nil {
			fmt.Fprintln(stderr, diag)
		}
		diagCancel()
		if *keepOnFailure {
			fmt.Fprintf(stderr, "a21: keeping namespace %s for inspection\n", env.Namespace)
			return verifyErr
		}
	}

	cleanCtx, cleanCancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Minute)
	defer cleanCancel()
	if err := mgr.Down(cleanCtx, env.Namespace, lab.DownOptions{}); err != nil {
		return errors.Join(verifyErr, fmt.Errorf("cleanup %s: %w", env.Namespace, err))
	}
	return verifyErr
}

func splitUnjudged(results []verify.Result, outages []lab.Outage) (judged, unjudged []verify.Result) {
	for _, r := range results {
		during := slices.ContainsFunc(outages, func(o lab.Outage) bool { return o.Overlaps(r.StartedAt, r.StartedAt.Add(r.Duration)) })
		if !r.Passed && during {
			unjudged = append(unjudged, r)
		} else {
			judged = append(judged, r)
		}
	}
	return judged, unjudged
}

func publishVerifyResults(ctx context.Context, stdout, stderr io.Writer, cfg verify.PushConfig, explicit bool, target string, results []verify.Result) error {
	if ctx.Err() != nil {
		fmt.Fprintln(stderr, "a21: run interrupted; scorecard not updated")
		return nil
	}
	if cfg.BaseURL == "" || (!explicit && !verify.PushgatewayReady(ctx, cfg)) {
		fmt.Fprintln(stderr, "a21: pushgateway not reachable; scorecard not updated (start it with `a21 obs up`, or pass --no-metrics)")
		return nil
	}
	var seedErr error
	if target == baselineTarget {
		pinned, err := area21.DefaultManifest()
		if err != nil {
			return err
		}
		if _, err := verify.SeedCatalog(ctx, cfg, pinned, target, false); err != nil {
			seedErr = fmt.Errorf("reset outdated contracts: %w", err)
		}
	}
	if err := verify.PublishResults(ctx, cfg, target, results); err != nil {
		return errors.Join(seedErr, fmt.Errorf("publish verify metrics: %w", err))
	}
	if seedErr != nil {
		return seedErr
	}
	fmt.Fprintf(stdout, "metrics=pushed target=%s count=%d\n", target, len(results))
	return nil
}

func metricsTargetFor(requested string, m versions.Manifest, components, outside []string) (string, error) {
	pinned, err := area21.DefaultManifest()
	if err != nil {
		return "", err
	}
	actual := verify.TargetFor(pinned, m, components, outside)
	requested = strings.TrimSpace(requested)
	if requested == "" {
		return actual, nil
	}
	if requested == baselineTarget && actual != baselineTarget {
		return "", fmt.Errorf("%w: --target baseline is only for the parts and versions area21 pins; this run is %s", errUsage, actual)
	}
	if strings.HasPrefix(requested, "override:") && requested != actual {
		return "", fmt.Errorf("%w: --target %s names versions this run does not use; this run is %s", errUsage, requested, actual)
	}
	return requested, nil
}

func runMine(ctx context.Context, args []string, stdout, stderr io.Writer, d deps) error {
	fs := flag.NewFlagSet("mine", flag.ContinueOnError)
	fs.SetOutput(stderr)
	kubeconfig := fs.String("kubeconfig", "", "path to isolated kubeconfig")
	kubeCtx := fs.String("context", "", "kubernetes context")
	if err := parseFlags(fs, args); err != nil {
		return err
	}
	if fs.NArg() < 1 || fs.NArg() > 2 {
		return fmt.Errorf("%w: mine requires <namespace> [blocks]", errUsage)
	}
	blocks := 1
	if fs.NArg() == 2 {
		n, err := strconv.Atoi(fs.Arg(1))
		if err != nil || n <= 0 {
			return fmt.Errorf("%w: blocks must be a positive integer, got %q", errUsage, fs.Arg(1))
		}
		blocks = n
	}

	kc, err := resolveKubeconfig(*kubeconfig)
	if err != nil {
		return err
	}
	mgr := lab.NewManager(d.labRun, lab.Options{Kubeconfig: kc, Context: *kubeCtx})
	height, err := mgr.Mine(ctx, fs.Arg(0), blocks)
	if err != nil {
		return err
	}
	fmt.Fprintf(stdout, "namespace=%s mined=%d height=%d\n", fs.Arg(0), blocks, height)
	return nil
}

func runFund(ctx context.Context, args []string, stdout, stderr io.Writer, d deps) error {
	fs := flag.NewFlagSet("fund", flag.ContinueOnError)
	fs.SetOutput(stderr)
	kubeconfig := fs.String("kubeconfig", "", "path to isolated kubeconfig")
	kubeCtx := fs.String("context", "", "kubernetes context")
	if err := parseFlags(fs, args); err != nil {
		return err
	}
	if fs.NArg() != 3 {
		return fmt.Errorf("%w: fund requires <namespace> <address> <btc>", errUsage)
	}
	amount, err := strconv.ParseFloat(fs.Arg(2), 64)
	if err != nil || math.IsNaN(amount) || math.IsInf(amount, 0) || amount <= 0 {
		return fmt.Errorf("%w: btc amount must be a finite positive number, got %q", errUsage, fs.Arg(2))
	}

	kc, err := resolveKubeconfig(*kubeconfig)
	if err != nil {
		return err
	}
	mgr := lab.NewManager(d.labRun, lab.Options{Kubeconfig: kc, Context: *kubeCtx})
	txid, err := mgr.Fund(ctx, fs.Arg(0), fs.Arg(1), amount)
	if err != nil {
		return err
	}
	fmt.Fprintf(stdout, "namespace=%s txid=%s\n", fs.Arg(0), txid)
	return nil
}

func runLogs(ctx context.Context, args []string, stdout, stderr io.Writer, d deps) error {
	fs := flag.NewFlagSet("logs", flag.ContinueOnError)
	fs.SetOutput(stderr)
	kubeconfig := fs.String("kubeconfig", "", "path to isolated kubeconfig")
	kubeCtx := fs.String("context", "", "kubernetes context")
	if err := parseFlags(fs, args); err != nil {
		return err
	}
	if fs.NArg() != 1 {
		return fmt.Errorf("%w: logs requires exactly one <namespace>", errUsage)
	}
	kc, err := resolveKubeconfig(*kubeconfig)
	if err != nil {
		return err
	}
	mgr := lab.NewManager(d.labRun, lab.Options{Kubeconfig: kc, Context: *kubeCtx})
	diag, err := mgr.Diagnostics(ctx, fs.Arg(0))
	if err != nil {
		return err
	}
	fmt.Fprint(stdout, diag)
	return nil
}

func flagWasSet(fs *flag.FlagSet, name string) bool {
	found := false
	fs.Visit(func(f *flag.Flag) {
		if f.Name == name {
			found = true
		}
	})
	return found
}

func runDown(ctx context.Context, args []string, stdout, stderr io.Writer, d deps) error {
	fs := flag.NewFlagSet("down", flag.ContinueOnError)
	fs.SetOutput(stderr)
	kubeconfig := fs.String("kubeconfig", "", "path to isolated kubeconfig")
	kubeCtx := fs.String("context", "", "kubernetes context")
	force := fs.Bool("force", false, "allow deleting persistent staging namespaces")
	pushgatewayURL := fs.String("pushgateway", "", "explicit Pushgateway URL that a21 surfaces published to")
	if err := parseFlags(fs, args); err != nil {
		return err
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
		Notice:     notice(stderr),
	})
	ns := fs.Arg(0)
	if err := mgr.Down(ctx, ns, lab.DownOptions{Force: *force}); err != nil {
		return err
	}
	fmt.Fprintf(stdout, "deleted %s\n", ns)
	forgetSurfaces(ctx, stderr, kc, *pushgatewayURL, ns, d)
	return nil
}

func runStatus(ctx context.Context, args []string, stdout, stderr io.Writer, d deps) error {
	fs := flag.NewFlagSet("status", flag.ContinueOnError)
	fs.SetOutput(stderr)
	kubeconfig := fs.String("kubeconfig", "", "path to isolated kubeconfig")
	kubeCtx := fs.String("context", "", "kubernetes context")
	names, err := parseMixed(fs, args)
	if err != nil {
		return err
	}
	if len(names) > 1 {
		return fmt.Errorf("%w: status takes one <lab>, or none to list them all", errUsage)
	}

	kc, err := resolveKubeconfig(*kubeconfig)
	if err != nil {
		return err
	}
	mgr := lab.NewManager(d.labRun, lab.Options{
		Kubeconfig: kc,
		Context:    *kubeCtx,
	})
	if len(names) == 1 {
		state, err := mgr.Inspect(ctx, labNamespace(names[0]))
		if err != nil {
			return err
		}
		printLabState(stdout, state)
		return nil
	}
	items, err := mgr.List(ctx)
	if err != nil {
		return err
	}
	if len(items) == 0 {
		fmt.Fprintln(stdout, "no active area21 namespaces")
		return nil
	}
	for _, it := range items {
		fmt.Fprintf(stdout, "%-20s run_id=%-12s phase=%-12s ephemeral=%t parts=%s%s\n", it.Name, it.RunID, it.Phase, it.Ephemeral, strings.Join(it.Parts, ","), namesNote(it))
	}
	return nil
}

func namesNote(it lab.NamespaceInfo) string {
	switch it.NameServer {
	case "":
		return ""
	case lab.NameServerMissing:
		return " name-server=missing (made by an older a21: nothing keeps its parts in the lab)"
	}
	return " name-server=" + it.NameServer
}

func printLabState(w io.Writer, state lab.LabState) {
	if len(state.Parts) == 0 && !state.Limited {
		fmt.Fprintf(w, "%s: empty; the first `a21 add` starts its name server and its network rule\n", state.Namespace)
		return
	}
	fmt.Fprintf(w, "%s: name server %s\n", state.Namespace, state.NameServer)
	if !state.Limited {
		fmt.Fprintln(w, "NOTHING KEEPS THESE PARTS IN THE LAB: its network rule is missing, so they can reach the internet and tries to leave are not counted. It was deleted, or an older a21 made the lab; take the lab down and create it again.")
	}
	fmt.Fprintf(w, "%-20s %-10s %s\n", "PART", "STATE", "REFUSED")
	for _, part := range state.Parts {
		fmt.Fprintf(w, "%-20s %-10s %s\n", part.Name, part.State, refusedText(part))
	}
	if !state.Limited {
		return
	}
	fmt.Fprintln(w, `REFUSED counts what the network turned away since the pod started, or since its node did:
  counted      tries to leave the lab, to reach a stopped part or a port that is not there, and UDP answers to a program that hung up
  not counted  what got through (by address in the first second), anything over IPv6, multicast, most of many tries at once,
               and names that do not exist, which are in the log of lab-dns`)
}

func refusedText(part lab.PartState) string {
	text := strconv.Itoa(part.Refused)
	switch {
	case part.Uncounted != "":
		text = "unknown: " + part.Uncounted
	case part.Refused > 0:
		text = "at least " + text
	}
	if part.OutsideLab {
		text += "  (its bridge only: the relay runs on your machine, outside the network of the lab)"
	}
	return text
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
