package lab

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"sync"

	"github.com/gugabfigueiredo/area21/versions"
)

// DeployError names the component whose installation or bootstrap failed.
type DeployError struct {
	Component string
	Err       error
}

func (e *DeployError) Error() string { return e.Err.Error() }

// Unwrap returns the underlying failure.
func (e *DeployError) Unwrap() error { return e.Err }

func (m *Manager) deployProfile(ctx context.Context, kc, ns, runID string, opts UpOptions) (Credentials, error) {
	if opts.Profile == "" || opts.Profile == ProfileNone {
		return Credentials{}, nil
	}
	if opts.ChartsFS == nil {
		return Credentials{}, fmt.Errorf("deploy profile %s: charts filesystem is required", opts.Profile)
	}

	chartRoot, cleanupCharts, err := extractCharts(opts.ChartsFS)
	if err != nil {
		return Credentials{}, err
	}
	defer cleanupCharts()

	creds := Credentials{
		BitcoindRPCUser: DefaultBitcoindUser,
		BitcoindRPCPass: DefaultBitcoindPass,
	}

	if opts.Profile.HasBitcoind() {
		if err := m.installBitcoind(ctx, kc, ns, chartRoot, opts.Manifest); err != nil {
			return Credentials{}, &DeployError{Component: "bitcoind", Err: err}
		}
		if err := m.bootstrapBitcoind(ctx, kc, ns); err != nil {
			return Credentials{}, &DeployError{Component: "bitcoind", Err: err}
		}
	}

	if opts.Profile.HasCLN() {
		if err := m.installCLNPair(ctx, kc, ns, chartRoot, opts.Manifest); err != nil {
			return Credentials{}, &DeployError{Component: "cln", Err: err}
		}
		clnCreds, err := m.bootstrapCLN(ctx, kc, ns)
		if err != nil {
			return Credentials{}, &DeployError{Component: "cln", Err: err}
		}
		creds.CLNAliceRune = clnCreds.CLNAliceRune
		creds.CLNBobRune = clnCreds.CLNBobRune
		creds.CLNAlicePubKey = clnCreds.CLNAlicePubKey
		creds.CLNBobPubKey = clnCreds.CLNBobPubKey
	}

	if opts.Profile.HasLND() {
		if err := m.installLND(ctx, kc, ns, chartRoot, opts.Manifest); err != nil {
			return Credentials{}, &DeployError{Component: "lnd", Err: err}
		}
		if err := m.bootstrapLND(ctx, kc, ns, creds.CLNAlicePubKey, &creds); err != nil {
			return Credentials{}, &DeployError{Component: "lnd", Err: err}
		}
	}

	if opts.Profile.HasRelay() {
		if err := m.installRelay(ctx, kc, ns, runID, chartRoot, opts.Relay, opts.RequireAuth, opts.Manifest); err != nil {
			return Credentials{}, &DeployError{Component: string(opts.Relay), Err: err}
		}
	}
	return creds, nil
}

func (m *Manager) installCLNPair(ctx context.Context, kc, ns, chartRoot string, manifest versions.Manifest) error {
	var (
		wg       sync.WaitGroup
		aliceErr error
		bobErr   error
	)
	wg.Add(2)
	go func() {
		defer wg.Done()
		aliceErr = m.installCLN(ctx, kc, ns, chartRoot, "cln-alice", "alice", manifest)
	}()
	go func() {
		defer wg.Done()
		bobErr = m.installCLN(ctx, kc, ns, chartRoot, "cln-bob", "bob", manifest)
	}()
	wg.Wait()
	return errors.Join(aliceErr, bobErr)
}

func (m *Manager) installBitcoind(ctx context.Context, kc, ns, chartRoot string, manifest versions.Manifest) error {
	comp, ok := manifest.Components["bitcoind"]
	if !ok {
		return fmt.Errorf("install bitcoind: component missing from manifest")
	}
	args := m.helmArgs(kc, ns, "bitcoind", filepath.Join(chartRoot, "charts", "bitcoind"),
		"--set-string", "image.repository="+comp.Repository,
		"--set-string", "image.tag="+comp.Tag,
		"--set-string", "image.digest="+comp.Digest,
	)
	if err := m.installRelease(ctx, kc, ns, "bitcoind", args); err != nil {
		return fmt.Errorf("helm install bitcoind: %w", err)
	}
	return nil
}

func (m *Manager) installCLN(ctx context.Context, kc, ns, chartRoot, nodeName, alias string, manifest versions.Manifest) error {
	clnComp, ok := manifest.Components["cln"]
	if !ok {
		return fmt.Errorf("install %s: cln component missing from manifest", nodeName)
	}
	btcComp, ok := manifest.Components["bitcoind"]
	if !ok {
		return fmt.Errorf("install %s: bitcoind component missing from manifest", nodeName)
	}
	args := m.helmArgs(kc, ns, nodeName, filepath.Join(chartRoot, "charts", "cln"),
		"--set-string", "nodeName="+nodeName,
		"--set-string", "alias="+alias,
		"--set-string", "image.repository="+clnComp.Repository,
		"--set-string", "image.tag="+clnComp.Tag,
		"--set-string", "image.digest="+clnComp.Digest,
		"--set-string", "bitcoind.image="+btcComp.Image(),
	)
	if err := m.installRelease(ctx, kc, ns, nodeName, args); err != nil {
		return fmt.Errorf("helm install %s: %w", nodeName, err)
	}
	return nil
}

func (m *Manager) installRelay(ctx context.Context, kc, ns, runID, chartRoot string, variant RelayVariant, requireAuth bool, manifest versions.Manifest) error {
	compKey := string(variant)
	comp, ok := manifest.Components[compKey]
	if !ok {
		return fmt.Errorf("install nostr-relay: component %q missing from manifest", compKey)
	}
	args := m.helmArgs(kc, ns, "nostr-relay", filepath.Join(chartRoot, "charts", "nostr-relay"),
		"--set-string", "variant="+string(variant),
		"--set-string", "runID="+runID,
		"--set-string", "image.repository="+comp.Repository,
		"--set-string", "image.tag="+comp.Tag,
		"--set-string", "image.digest="+comp.Digest,
		"--set", "khatru.requireAuth="+strconv.FormatBool(requireAuth),
	)
	if err := m.installRelease(ctx, kc, ns, "nostr-relay", args); err != nil {
		return fmt.Errorf("helm install nostr-relay: %w", err)
	}
	return nil
}

func (m *Manager) helmArgs(kc, ns, release, chartPath string, extra ...string) []string {
	args := []string{
		"upgrade", "--install", release, chartPath,
		"--kubeconfig", kc,
		"--namespace", ns,
		"--wait",
		"--timeout", "3m",
	}
	if m.opts.Context != "" {
		args = append(args, "--kube-context", m.opts.Context)
	}
	return append(args, extra...)
}

func extractCharts(chartsFS fs.FS) (string, func(), error) {
	dir, err := os.MkdirTemp("", "area21-charts-*")
	if err != nil {
		return "", nil, fmt.Errorf("create temp charts dir: %w", err)
	}
	err = fs.WalkDir(chartsFS, ".", func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		target := filepath.Join(dir, filepath.FromSlash(path))
		if d.IsDir() {
			return os.MkdirAll(target, 0o755)
		}
		data, readErr := fs.ReadFile(chartsFS, path)
		if readErr != nil {
			return readErr
		}
		return os.WriteFile(target, data, 0o600)
	})
	if err != nil {
		_ = os.RemoveAll(dir)
		return "", nil, fmt.Errorf("extract charts: %w", err)
	}
	return dir, func() { _ = os.RemoveAll(dir) }, nil
}
