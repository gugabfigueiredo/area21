package lab

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
)

// ExecRunner implements Runner via os/exec with scrubbed KUBECONFIG/HELM env and split stdout/stderr.
type ExecRunner struct {
	Stream   io.Writer
	ExtraEnv []string
}

var _ Runner = ExecRunner{}

// Run executes name with args and returns stdout only, keeping stderr out of machine-parsed output.
func (r ExecRunner) Run(ctx context.Context, name string, args ...string) ([]byte, error) {
	return r.RunInput(ctx, nil, name, args...)
}

// RunInput executes name with args and optional stdin, returning stdout only.
func (r ExecRunner) RunInput(ctx context.Context, stdin []byte, name string, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Env = ScrubbedEnv(r.ExtraEnv...)
	if len(stdin) > 0 {
		cmd.Stdin = bytes.NewReader(stdin)
	}

	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	errWriter := io.Writer(&stderr)
	if r.Stream != nil {
		errWriter = io.MultiWriter(&stderr, r.Stream)
	}
	cmd.Stderr = errWriter

	if err := cmd.Run(); err != nil {
		detail := strings.TrimSpace(stderr.String())
		if detail == "" {
			detail = strings.TrimSpace(stdout.String())
		}
		return stdout.Bytes(), fmt.Errorf("%s %s: %w: %s", name, strings.Join(args, " "), err, detail)
	}
	return stdout.Bytes(), nil
}

// ScrubbedEnv removes KUBECONFIG and HELM cluster-target overrides so subprocesses cannot inherit work contexts.
func ScrubbedEnv(extra ...string) []string {
	raw := os.Environ()
	env := make([]string, 0, len(raw)+len(extra))
	for _, kv := range raw {
		if isScrubbedEnvVar(kv) {
			continue
		}
		env = append(env, kv)
	}
	return append(env, extra...)
}

func isScrubbedEnvVar(kv string) bool {
	return strings.HasPrefix(kv, "KUBECONFIG=") ||
		strings.HasPrefix(kv, "HELM_KUBE") ||
		strings.HasPrefix(kv, "HELM_NAMESPACE=")
}
