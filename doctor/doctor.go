package doctor

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"slices"
	"strings"

	"github.com/gugabfigueiredo/area21/lab"
)

// Severity classifies a doctor check outcome.
type Severity string

const (
	SeverityOK    Severity = "ok"
	SeverityWarn  Severity = "warn"
	SeverityError Severity = "error"
)

// Finding describes the outcome of a single prerequisite or cluster check.
type Finding struct {
	Severity  Severity
	Component string
	Message   string
	Hint      string
}

// Lookup resolves executable binaries on PATH.
type Lookup interface {
	LookPath(file string) (string, error)
}

// Runner executes external CLI commands for environment probing.
type Runner interface {
	Run(ctx context.Context, name string, args ...string) ([]byte, error)
}

// Stat checks whether the isolated kubeconfig file exists.
type Stat func(name string) (os.FileInfo, error)

// Options configures which isolated kubeconfig and context the checker inspects.
type Options struct {
	Kubeconfig string
	Context    string
	Remote     bool
	Stat       Stat
}

// Checker verifies local toolchain and isolated Kubernetes cluster readiness.
type Checker struct {
	lookup Lookup
	runner Runner
	opts   Options
}

// NewChecker returns a Checker with default exec implementations when nil.
func NewChecker(lookup Lookup, runner Runner, opts Options) *Checker {
	if lookup == nil {
		lookup = ExecLookup{}
	}
	if runner == nil {
		runner = ExecRunner{}
	}
	if opts.Stat == nil {
		opts.Stat = os.Stat
	}
	return &Checker{lookup: lookup, runner: runner, opts: opts}
}

// Run executes all toolchain and isolated cluster readiness checks in order.
func (c *Checker) Run(ctx context.Context) []Finding {
	bins := []string{"docker", "k3d", "kubectl", "helm"}
	if c.opts.Remote {
		bins = []string{"kubectl", "helm"}
	}

	findings := make([]Finding, 0, len(bins)+4)
	hasBinary := make(map[string]bool, len(bins))
	for _, bin := range bins {
		f := c.checkBinary(bin)
		findings = append(findings, f)
		hasBinary[bin] = f.Severity == SeverityOK
	}

	if !c.opts.Remote && hasBinary["docker"] {
		findings = append(findings, c.checkDocker(ctx))
	}

	kcFinding, kcPath := c.checkKubeconfig()
	findings = append(findings, kcFinding)
	if hasBinary["kubectl"] && kcFinding.Severity == SeverityOK {
		ctxFinding := c.checkKubeContext(ctx, kcPath)
		findings = append(findings, ctxFinding)
		if ctxFinding.Severity == SeverityOK {
			ready := c.checkClusterReady(ctx, kcPath)
			findings = append(findings, ready)
			if !c.opts.Remote && ready.Severity == SeverityOK {
				findings = append(findings, c.checkNetworkRules(ctx, kcPath), c.checkPodIPv6(ctx, kcPath))
			}
		}
	}
	return findings
}

// HasErrors reports whether any finding has SeverityError.
func HasErrors(findings []Finding) bool {
	for _, f := range findings {
		if f.Severity == SeverityError {
			return true
		}
	}
	return false
}

func (c *Checker) checkBinary(bin string) Finding {
	path, err := c.lookup.LookPath(bin)
	if err != nil {
		hint := "run `mise install` in the area21 repo"
		if bin == "docker" {
			hint = "install and start Docker Engine"
		}
		return Finding{
			Severity:  SeverityError,
			Component: bin,
			Message:   "not found on PATH",
			Hint:      hint,
		}
	}
	return Finding{
		Severity:  SeverityOK,
		Component: bin,
		Message:   path,
	}
}

func (c *Checker) checkDocker(ctx context.Context) Finding {
	out, err := c.runner.Run(ctx, "docker", "info", "--format", "{{.ServerVersion}}")
	if err != nil {
		return Finding{
			Severity:  SeverityError,
			Component: "docker-daemon",
			Message:   strings.TrimSpace(err.Error()),
			Hint:      "start the docker daemon (`sudo systemctl start docker`)",
		}
	}
	return Finding{
		Severity:  SeverityOK,
		Component: "docker-daemon",
		Message:   "server " + strings.TrimSpace(string(out)),
	}
}

func (c *Checker) checkKubeconfig() (Finding, string) {
	kc, err := lab.ValidateKubeconfig(c.opts.Kubeconfig)
	if err != nil {
		return Finding{
			Severity:  SeverityError,
			Component: "kubeconfig",
			Message:   err.Error(),
			Hint:      "area21 uses an isolated kubeconfig (default ~/.config/area21/kubeconfig.yaml); never ~/.kube/config",
		}, ""
	}
	fi, err := c.opts.Stat(kc)
	if err != nil {
		hint := "run `a21 cluster init` to create the isolated k3d cluster without touching ~/.kube/config"
		if c.opts.Remote {
			hint = "provide an existing isolated remote kubeconfig via --kubeconfig or A21_KUBECONFIG"
		}
		return Finding{
			Severity:  SeverityError,
			Component: "kubeconfig",
			Message:   fmt.Sprintf("%s not found", kc),
			Hint:      hint,
		}, ""
	}
	if fi != nil && fi.IsDir() {
		return Finding{
			Severity:  SeverityError,
			Component: "kubeconfig",
			Message:   fmt.Sprintf("%s is a directory", kc),
			Hint:      "point --kubeconfig or A21_KUBECONFIG to a kubeconfig file",
		}, ""
	}
	return Finding{
		Severity:  SeverityOK,
		Component: "kubeconfig",
		Message:   kc,
	}, kc
}

func (c *Checker) checkKubeContext(ctx context.Context, kc string) Finding {
	if c.opts.Context != "" {
		out, err := c.runner.Run(ctx, "kubectl", "--kubeconfig", kc, "config", "get-contexts", "-o", "name")
		if err != nil {
			return Finding{
				Severity:  SeverityError,
				Component: "kube-context",
				Message:   "list contexts failed: " + strings.TrimSpace(err.Error()),
			}
		}
		contexts := splitNonEmptyLines(string(out))
		if !slices.Contains(contexts, c.opts.Context) {
			return Finding{
				Severity:  SeverityError,
				Component: "kube-context",
				Message:   fmt.Sprintf("context %q not found in %s", c.opts.Context, kc),
			}
		}
		return Finding{
			Severity:  SeverityOK,
			Component: "kube-context",
			Message:   c.opts.Context,
		}
	}
	args := c.kubectlArgs(kc, "config", "current-context")
	out, err := c.runner.Run(ctx, "kubectl", args...)
	cur := strings.TrimSpace(string(out))
	if err != nil || cur == "" {
		hint := "run `a21 cluster init` to regenerate " + kc
		if c.opts.Remote {
			hint = "set a current-context in " + kc + " or pass --context"
		}
		return Finding{
			Severity:  SeverityError,
			Component: "kube-context",
			Message:   "no active context in isolated kubeconfig",
			Hint:      hint,
		}
	}
	return Finding{
		Severity:  SeverityOK,
		Component: "kube-context",
		Message:   cur,
	}
}

func (c *Checker) checkClusterReady(ctx context.Context, kc string) Finding {
	args := c.kubectlArgs(kc, "get", "--raw=/readyz")
	out, err := c.runner.Run(ctx, "kubectl", args...)
	if err != nil {
		hint := "ensure the k3d cluster is running (`k3d cluster list`) or check A21_KUBECONFIG"
		if c.opts.Remote {
			hint = "verify network access and credentials in " + kc
		}
		return Finding{
			Severity:  SeverityError,
			Component: "cluster",
			Message:   "unreachable: " + strings.TrimSpace(err.Error()),
			Hint:      hint,
		}
	}
	body := strings.TrimSpace(string(out))
	if body != "ok" {
		return Finding{
			Severity:  SeverityWarn,
			Component: "cluster",
			Message:   fmt.Sprintf("readyz returned %q", body),
		}
	}
	return Finding{
		Severity:  SeverityOK,
		Component: "cluster",
		Message:   "readyz ok",
	}
}

func (c *Checker) checkNetworkRules(ctx context.Context, kc string) Finding {
	finding := Finding{Severity: SeverityOK, Component: "network-rules", Message: "every node applies them"}
	err := lab.CheckNetworkRules(ctx, c.runner, kc, c.opts.Context)
	var broken *lab.BrokenRulesError
	switch {
	case err == nil:
		return finding
	case errors.Is(err, lab.ErrRulesUnchecked):
		finding.Severity = SeverityWarn
	case errors.As(err, &broken):
		finding.Severity = SeverityError
		finding.Hint = "run `" + broken.Repair() + "`; it interrupts every lab, keeps volumes, and empties parts that keep their data in memory"
	default:
		finding.Severity = SeverityError
		finding.Hint = "if the cluster has just started, run it again in half a minute; if that does not help, `docker restart` the node that `kubectl --kubeconfig " + kc + " get nodes` shows as NotReady"
	}
	finding.Message = err.Error()
	return finding
}

func (c *Checker) checkPodIPv6(ctx context.Context, kc string) Finding {
	finding := Finding{Severity: SeverityOK, Component: "pod-ipv6", Message: "no part gets past the rules over IPv6"}
	err := lab.CheckPodIPv6(ctx, c.runner, kc, c.opts.Context)
	var open *lab.PodIPv6Error
	switch {
	case err == nil:
		return finding
	case errors.Is(err, lab.ErrPodIPv6Untried):
		finding.Severity = SeverityWarn
	case errors.As(err, &open):
		finding.Severity = SeverityError
		finding.Hint = "run `a21 cluster init --name " + open.Cluster + " --kubeconfig " + kc + "`; it adds the rule and interrupts nothing"
	default:
		finding.Severity = SeverityError
		finding.Hint = "check that docker and every node of the cluster run"
	}
	finding.Message = err.Error()
	return finding
}

func splitNonEmptyLines(s string) []string {
	var out []string
	for _, line := range strings.Split(s, "\n") {
		if trimmed := strings.TrimSpace(line); trimmed != "" {
			out = append(out, trimmed)
		}
	}
	return out
}

func (c *Checker) kubectlArgs(kc string, base ...string) []string {
	args := make([]string, 0, len(base)+4)
	args = append(args, "--kubeconfig", kc)
	if c.opts.Context != "" {
		args = append(args, "--context", c.opts.Context)
	}
	return append(args, base...)
}

// ExecLookup implements Lookup using os/exec.LookPath.
type ExecLookup struct{}

var _ Lookup = ExecLookup{}

// LookPath resolves a binary on the process PATH.
func (ExecLookup) LookPath(file string) (string, error) {
	return exec.LookPath(file)
}

// ExecRunner implements Runner with scrubbed KUBECONFIG env and split stdout/stderr.
type ExecRunner struct{}

var _ Runner = ExecRunner{}

// Run executes name with args and returns stdout only.
func (ExecRunner) Run(ctx context.Context, name string, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Env = lab.ScrubbedEnv()
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		detail := strings.TrimSpace(stderr.String())
		if detail == "" {
			detail = strings.TrimSpace(stdout.String())
		}
		return stdout.Bytes(), fmt.Errorf("%s %s: %w: %s", name, strings.Join(args, " "), err, detail)
	}
	return stdout.Bytes(), nil
}
