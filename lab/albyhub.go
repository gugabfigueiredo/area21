package lab

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

const (
	albyHubNode       = string(WalletAlbyHub)
	albyHubPort       = 8080
	albyHubStartup    = 60 * time.Second
	albyHubSetupLimit = 2 * time.Minute
)

// WHY: Alby Hub gets what NIP-47 needs from LND and no right to spend on-chain coins or open channels https://github.com/lightningnetwork/lnd/blob/master/docs/macaroons.md
var albyHubPermissions = []string{"info:read", "offchain:read", "offchain:write", "onchain:read", "invoices:read", "invoices:write"}

func deployAlbyHub(ctx context.Context, m *Manager, t walletTarget) ([]string, error) {
	password, err := randomSecret()
	if err != nil {
		return nil, fmt.Errorf("%w: generate wallet password: %w", ErrLabFault, err)
	}
	access, err := m.albyHubAccess(ctx, t)
	if err != nil {
		return nil, &DeployError{Component: t.software, Err: err}
	}
	access["password"] = []byte(password)
	if err := m.createSecret(ctx, t.kc, t.ns, t.name+secretsSuffix, access); err != nil {
		return nil, err
	}
	if err := m.installAlbyHub(ctx, t); err != nil {
		return nil, err
	}
	hub, closeForward, err := m.albyHub(ctx, t.kc, t.ns, t.name, password)
	if err != nil {
		return nil, err
	}
	defer closeForward()
	return hub.connect(ctx, t.software, t.grants)
}

// albyHubAccess reads what lets the wallet into its node.
func (m *Manager) albyHubAccess(ctx context.Context, t walletTarget) (map[string][]byte, error) {
	if t.software != clnNode {
		macaroon, err := m.bakeMacaroon(ctx, t.kc, t.ns, t.node, albyHubPermissions)
		if err != nil {
			return nil, err
		}
		return map[string][]byte{"tls.cert": []byte(t.lndCert), "lnd.macaroon": macaroon}, nil
	}
	// WHY: Core Lightning documents no way to limit a client key of its gRPC port, so this one may spend everything https://docs.corelightning.org/docs/grpc
	access := map[string][]byte{}
	for _, file := range []string{"ca.pem", "client.pem", "client-key.pem"} {
		out, err := m.runner.Run(ctx, "kubectl", m.kubectlArgs(t.kc, "-n", t.ns, "exec", "-c", "lightningd", "deploy/"+t.node, "--", "cat", clnCertificates+file)...)
		if err != nil {
			return nil, fmt.Errorf("read %s of %s: %w", file, t.node, err)
		}
		if len(out) == 0 {
			return nil, fmt.Errorf("read %s of %s: file is empty", file, t.node)
		}
		access[file] = out
	}
	return access, nil
}

func (m *Manager) albyHub(ctx context.Context, kc, ns, name, password string) (*albyHubClient, func(), error) {
	baseURL, closeForward, err := m.reach(ctx, kc, ns, name, albyHubPort)
	if err != nil {
		return nil, nil, fmt.Errorf("%w: reach %s: %w", ErrLabFault, name, err)
	}
	return &albyHubClient{baseURL: baseURL, password: password, http: &http.Client{Timeout: 10 * time.Second}, limit: albyHubSetupLimit}, closeForward, nil
}

// grantAlbyHub makes one more connection at a wallet that runs, as its owner would for a new app.
func grantAlbyHub(ctx context.Context, m *Manager, kc, ns, name string, grant walletGrant) (string, error) {
	password, err := m.secretValue(ctx, kc, ns, name+secretsSuffix, "password")
	if err != nil {
		return "", fmt.Errorf("read the password of %s: %w", name, err)
	}
	if password == "" {
		return "", fmt.Errorf("%w: %s in %s has no password that a21 knows; remove it and add it again", ErrInvalidParts, name, ns)
	}
	hub, closeForward, err := m.albyHub(ctx, kc, ns, name, password)
	if err != nil {
		return "", err
	}
	defer closeForward()
	return hub.connectOne(ctx, grant)
}

func (m *Manager) installAlbyHub(ctx context.Context, t walletTarget) error {
	comp, ok := t.manifest.Components[albyHubNode]
	if !ok {
		return errors.New("install alby-hub: component missing from manifest")
	}
	args := m.partArgs(t.kc, t.ns, t.name, t.charts, albyHubNode,
		"--set-string", "name="+t.name,
		"--set-string", "node="+t.node,
		"--set-string", "backend="+strings.ToUpper(t.software),
		"--set-string", "image.repository="+comp.Repository,
		"--set-string", "image.tag="+comp.Tag,
		"--set-string", "image.digest="+comp.Digest,
		"--set-string", "secretName="+t.name+secretsSuffix,
		"--set-string", "relay="+strings.Join(t.relays, `\,`),
	)
	if err := m.installRelease(ctx, t.kc, t.ns, t.name, args); err != nil {
		return fmt.Errorf("helm install alby-hub: %w", err)
	}
	return nil
}

type albyHubClient struct {
	http     *http.Client
	baseURL  string
	password string
	token    string
	limit    time.Duration
}

// WHY: Alby does not treat this HTTP API as public, so an upgrade can break it https://github.com/getAlby/hub/blob/master/README.md
func (c *albyHubClient) connect(ctx context.Context, software string, grants []walletGrant) ([]string, error) {
	ctx, cancel := context.WithTimeout(ctx, c.limit)
	defer cancel()
	setup := map[string]any{"backendType": strings.ToUpper(software), "unlockPassword": c.password}
	if err := c.call(ctx, http.MethodPost, "/api/setup", setup, nil); err != nil {
		return nil, err
	}
	var started struct {
		Token string `json:"token"`
	}
	if err := c.call(ctx, http.MethodPost, "/api/start", map[string]any{"unlockPassword": c.password}, &started); err != nil {
		return nil, err
	}
	c.token = started.Token
	if err := c.waitRunning(ctx); err != nil {
		return nil, err
	}
	var uris []string
	for _, grant := range grants {
		uri, err := c.createApp(ctx, grant)
		if err != nil {
			return nil, err
		}
		uris = append(uris, uri)
	}
	return uris, nil
}

// connectOne makes a connection at a hub that was set up before.
func (c *albyHubClient) connectOne(ctx context.Context, grant walletGrant) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, c.limit)
	defer cancel()
	var opened struct {
		Token string `json:"token"`
	}
	if err := c.call(ctx, http.MethodPost, "/api/unlock", map[string]any{"unlockPassword": c.password, "permission": "full"}, &opened); err != nil {
		return "", err
	}
	c.token = opened.Token
	return c.createApp(ctx, grant)
}

func (c *albyHubClient) waitRunning(ctx context.Context) error {
	var info struct {
		Running      bool   `json:"running"`
		StartupError string `json:"startupError"`
	}
	var lastErr error
	err := pollUntil(ctx, albyHubStartup, 500*time.Millisecond, func(ctx context.Context) (bool, error) {
		if err := c.call(ctx, http.MethodGet, "/api/info", nil, &info); err != nil {
			if ctx.Err() == nil {
				lastErr = err
			}
			return false, nil
		}
		lastErr = nil
		if info.StartupError != "" {
			return false, fmt.Errorf("alby-hub did not start: %s", info.StartupError)
		}
		return info.Running, nil
	})
	if err != nil && lastErr != nil {
		return fmt.Errorf("wait for alby-hub to run: %w (last error: %w)", err, lastErr)
	}
	if err != nil {
		return fmt.Errorf("wait for alby-hub to run: %w", err)
	}
	return nil
}

func (c *albyHubClient) createApp(ctx context.Context, grant walletGrant) (string, error) {
	var app struct {
		PairingURI string `json:"pairingUri"`
	}
	req := map[string]any{
		"name": "area21-" + grant.name, "scopes": grant.methods, "budgetRenewal": "never",
		"maxAmountSat": grant.budgetSat, "unlockPassword": c.password,
	}
	if err := c.call(ctx, http.MethodPost, "/api/apps", req, &app); err != nil {
		return "", err
	}
	if app.PairingURI == "" {
		return "", fmt.Errorf("alby-hub gave no connection for %s", grant.name)
	}
	return app.PairingURI, nil
}

func (c *albyHubClient) call(ctx context.Context, method, path string, params, dst any) error {
	raw, err := json.Marshal(params)
	if err != nil {
		return err
	}
	for {
		status, body, err := c.send(ctx, method, path, raw)
		if err != nil {
			return fmt.Errorf("alby-hub %s: %w", path, err)
		}
		if status == http.StatusTooManyRequests {
			select {
			case <-ctx.Done():
				return fmt.Errorf("alby-hub %s: still busy: %w", path, ctx.Err())
			case <-time.After(time.Second):
				continue
			}
		}
		if status/100 != 2 {
			return fmt.Errorf("alby-hub %s status %d: %.200s", path, status, bytes.TrimSpace(body))
		}
		if dst == nil {
			return nil
		}
		if err := json.Unmarshal(body, dst); err != nil {
			return fmt.Errorf("decode alby-hub %s: %w", path, err)
		}
		return nil
	}
}

func (c *albyHubClient) send(ctx context.Context, method, path string, raw []byte) (int, []byte, error) {
	req, err := http.NewRequestWithContext(ctx, method, c.baseURL+path, bytes.NewReader(raw))
	if err != nil {
		return 0, nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	if c.token != "" {
		req.Header.Set("Authorization", "Bearer "+c.token)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	return resp.StatusCode, body, err
}

func (m *Manager) bakeMacaroon(ctx context.Context, kc, ns, node string, permissions []string) ([]byte, error) {
	out, err := m.lndCLI(ctx, kc, ns, node, append([]string{"bakemacaroon"}, permissions...)...)
	if err != nil {
		return nil, fmt.Errorf("lnd bakemacaroon: %w", err)
	}
	macaroon, err := hex.DecodeString(strings.TrimSpace(string(out)))
	if err != nil || len(macaroon) == 0 {
		return nil, errors.New("lnd bakemacaroon returned no macaroon")
	}
	return macaroon, nil
}

func randomSecret() (string, error) {
	var b [32]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(b[:]), nil
}
