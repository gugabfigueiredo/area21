package verify

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/gugabfigueiredo/area21/lab"
)

const lndGetInfoRPC = "/lnrpc.Lightning/GetInfo"

type lndInfo struct {
	PubKey         string `json:"identity_pubkey"`
	Version        string `json:"version"`
	BlockHeight    int    `json:"block_height"`
	SyncedToChain  bool   `json:"synced_to_chain"`
	ActiveChannels int    `json:"num_active_channels"`
	Chains         []struct {
		Network string `json:"network"`
	} `json:"chains"`
}

func lndChecks(client *http.Client, env lab.Env, minHeight *int) []contractCheck {
	checks := []contractCheck{
		{seam: "lnd", name: "rpc-and-sync", run: needsTip(minHeight, func(ctx context.Context) (string, []MetricSample, error) {
			return checkLNDRPC(ctx, env, *minHeight)
		})},
	}
	if env.Parts.Has(lab.RoleShopNode) {
		checks = append(checks, contractCheck{seam: "cln<->lnd", name: "cross-impl-payment", run: needsTip(minHeight, func(ctx context.Context) (string, []MetricSample, error) {
			return checkCrossImplPayment(ctx, client, env)
		})})
	}
	return checks
}

func checkLNDRPC(ctx context.Context, env lab.Env, minHeight int) (string, []MetricSample, error) {
	client, err := lndClient(env)
	if err != nil {
		return "", nil, err
	}
	status, err := lndGRPCStatus(ctx, client, env.Endpoints.LNDGRPC, env.Credentials.LNDMacaroonHex)
	if err != nil {
		return "", nil, err
	}
	if status != "0" {
		return "", nil, fmt.Errorf("lnd grpc GetInfo with macaroon: grpc-status=%q", status)
	}
	status, err = lndGRPCStatus(ctx, client, env.Endpoints.LNDGRPC, "")
	if err != nil {
		return "", nil, err
	}
	if status == "0" || status == "" {
		return "", nil, fmt.Errorf("lnd grpc GetInfo without macaroon was not refused: grpc-status=%q", status)
	}

	info, err := waitLNDSynced(ctx, client, env, minHeight)
	if err != nil {
		return "", nil, err
	}
	labels := map[string]string{"node": "lnd"}
	samples := []MetricSample{
		{Component: "lightning", Variant: "lnd", Name: "area21_ln_block_height", Help: "Synced block height of the Lightning node.", Labels: labels, Value: float64(info.BlockHeight)},
		{Component: "lightning", Variant: "lnd", Name: "area21_ln_sync_lag_blocks", Help: "Block height lag between bitcoind tip and Lightning node.", Labels: labels, Value: float64(max(minHeight-info.BlockHeight, 0))},
		{Component: "lightning", Variant: "lnd", Name: "area21_ln_channels_active", Help: "Active CHANNELD_NORMAL channels on the Lightning node.", Labels: labels, Value: float64(info.ActiveChannels)},
	}
	version, _, _ := strings.Cut(info.Version, " ")
	return fmt.Sprintf("version=%s height=%d channels=%d grpc+macaroon verified", version, info.BlockHeight, info.ActiveChannels), samples, nil
}

func waitLNDSynced(ctx context.Context, client *http.Client, env lab.Env, minHeight int) (lndInfo, error) {
	deadline := time.Now().Add(20 * time.Second)
	for {
		var info lndInfo
		if err := lndREST(ctx, client, env, http.MethodGet, "/v1/getinfo", nil, &info); err != nil {
			return lndInfo{}, err
		}
		if len(info.Chains) != 1 || info.Chains[0].Network != "regtest" {
			return lndInfo{}, fmt.Errorf("lnd is not on regtest: chains=%v", info.Chains)
		}
		if info.PubKey != env.Credentials.LNDPubKey {
			return lndInfo{}, fmt.Errorf("lnd identity %q is not the bootstrapped node %q", info.PubKey, env.Credentials.LNDPubKey)
		}
		if info.SyncedToChain && info.BlockHeight >= minHeight {
			return info, nil
		}
		if time.Now().After(deadline) {
			return lndInfo{}, fmt.Errorf("lnd did not catch up to bitcoind height=%d: height=%d synced_to_chain=%t", minHeight, info.BlockHeight, info.SyncedToChain)
		}
		select {
		case <-ctx.Done():
			return lndInfo{}, ctx.Err()
		case <-time.After(500 * time.Millisecond):
		}
	}
}

func checkCrossImplPayment(ctx context.Context, client *http.Client, env lab.Env) (string, []MetricSample, error) {
	lnd, err := lndClient(env)
	if err != nil {
		return "", nil, err
	}
	toLND, err := payCLNToLND(ctx, client, lnd, env)
	if err != nil {
		return "", nil, fmt.Errorf("cln-alice to lnd: %w", err)
	}
	toCLN, err := payLNDToCLN(ctx, client, lnd, env)
	if err != nil {
		return "", nil, fmt.Errorf("lnd to cln-alice: %w", err)
	}

	outbound := map[string]string{"sender": "cln-alice", "receiver": "lnd"}
	inbound := map[string]string{"sender": "lnd", "receiver": "cln-alice"}
	const settleName, settleHelp = "area21_ln_payment_settle_seconds", "End-to-end BOLT11 payment settlement latency."
	const amountName, amountHelp = "area21_ln_payment_settled_msat", "Amount settled in millisatoshis during verification."
	samples := []MetricSample{
		{Component: "lightning", Variant: "lnd", Name: settleName, Help: settleHelp, Labels: outbound, Value: toLND.Seconds()},
		{Component: "lightning", Variant: "lnd", Name: settleName, Help: settleHelp, Labels: inbound, Value: toCLN.Seconds()},
		{Component: "lightning", Variant: "lnd", Name: amountName, Help: amountHelp, Labels: outbound, Value: float64(verifyPayAmount)},
		{Component: "lightning", Variant: "lnd", Name: amountName, Help: amountHelp, Labels: inbound, Value: float64(verifyPayAmount)},
	}
	return fmt.Sprintf("settled %dmsat each way cln->lnd=%s lnd->cln=%s", verifyPayAmount, toLND.Round(time.Millisecond), toCLN.Round(time.Millisecond)), samples, nil
}

func payCLNToLND(ctx context.Context, client, lnd *http.Client, env lab.Env) (time.Duration, error) {
	var inv struct {
		Hash    []byte `json:"r_hash"`
		Request string `json:"payment_request"`
	}
	if err := lndREST(ctx, lnd, env, http.MethodPost, "/v1/invoices", map[string]any{"value_msat": fmt.Sprint(verifyPayAmount), "memo": "area21 contract verification payment"}, &inv); err != nil {
		return 0, err
	}
	hash := hex.EncodeToString(inv.Hash)

	var pay struct {
		Status   string `json:"status"`
		Preimage string `json:"payment_preimage"`
	}
	start := time.Now()
	if err := clnREST(ctx, client, env.Endpoints.CLNAliceREST, env.Credentials.CLNAliceRune, "pay", map[string]any{"bolt11": inv.Request, "retry_for": payRetrySeconds}, &pay); err != nil {
		return 0, fmt.Errorf("cln-alice pay: %w", err)
	}
	took := time.Since(start)
	if pay.Status != "complete" {
		return 0, fmt.Errorf("payment did not settle: status=%q", pay.Status)
	}
	if err := verifyPreimage(pay.Preimage, hash); err != nil {
		return 0, err
	}

	if err := waitLNDInvoiceSettled(ctx, lnd, env, hash); err != nil {
		return 0, err
	}
	return took, nil
}

func waitLNDInvoiceSettled(ctx context.Context, lnd *http.Client, env lab.Env, hash string) error {
	// WHY: the payer learns the preimage before LND commits the HTLC, so the invoice stays ACCEPTED for a moment.
	deadline := time.Now().Add(5 * time.Second)
	for {
		var inv struct {
			State   string `json:"state"`
			AmtMsat int64  `json:"amt_paid_msat,string"`
		}
		if err := lndREST(ctx, lnd, env, http.MethodGet, "/v1/invoice/"+hash, nil, &inv); err != nil {
			return err
		}
		if inv.State == "SETTLED" && inv.AmtMsat >= verifyPayAmount {
			return nil
		}
		if inv.State != "ACCEPTED" || time.Now().After(deadline) {
			return fmt.Errorf("lnd did not receive the payment: state=%q amt_paid_msat=%d", inv.State, inv.AmtMsat)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(100 * time.Millisecond):
		}
	}
}

func payLNDToCLN(ctx context.Context, client, lnd *http.Client, env lab.Env) (time.Duration, error) {
	label := fmt.Sprintf("a21-verify-lnd-%d", time.Now().UnixNano())
	var inv struct {
		Bolt11 string `json:"bolt11"`
		Hash   string `json:"payment_hash"`
	}
	invReq := map[string]any{"amount_msat": verifyPayAmount, "label": label, "description": "area21 contract verification payment"}
	if err := clnREST(ctx, client, env.Endpoints.CLNAliceREST, env.Credentials.CLNAliceRune, "invoice", invReq, &inv); err != nil {
		return 0, fmt.Errorf("cln-alice invoice: %w", err)
	}

	var pay struct {
		Result struct {
			Status        string `json:"status"`
			Preimage      string `json:"payment_preimage"`
			FailureReason string `json:"failure_reason"`
		} `json:"result"`
	}
	// WHY: /v2/router/send streams updates; no_inflight_updates makes the final state its only message.
	payReq := map[string]any{"payment_request": inv.Bolt11, "timeout_seconds": payRetrySeconds, "fee_limit_msat": "1000", "no_inflight_updates": true}
	start := time.Now()
	if err := lndREST(ctx, lnd, env, http.MethodPost, "/v2/router/send", payReq, &pay); err != nil {
		return 0, err
	}
	took := time.Since(start)
	if pay.Result.Status != "SUCCEEDED" {
		return 0, fmt.Errorf("payment did not settle: status=%q reason=%q", pay.Result.Status, pay.Result.FailureReason)
	}
	if err := verifyPreimage(pay.Result.Preimage, inv.Hash); err != nil {
		return 0, err
	}

	var paid struct {
		Invoices []struct {
			Status string `json:"status"`
		} `json:"invoices"`
	}
	if err := clnREST(ctx, client, env.Endpoints.CLNAliceREST, env.Credentials.CLNAliceRune, "listinvoices", map[string]any{"label": label}, &paid); err != nil {
		return 0, fmt.Errorf("cln-alice listinvoices: %w", err)
	}
	if len(paid.Invoices) != 1 || paid.Invoices[0].Status != "paid" {
		return 0, fmt.Errorf("cln-alice did not receive the payment: invoices=%v", paid.Invoices)
	}
	return took, nil
}

func verifyPreimage(preimageHex, hashHex string) error {
	preimage, err := hex.DecodeString(preimageHex)
	if err != nil {
		return fmt.Errorf("decode payment preimage: %w", err)
	}
	if sum := sha256.Sum256(preimage); len(preimage) != sha256.Size || hex.EncodeToString(sum[:]) != hashHex {
		return fmt.Errorf("payment preimage does not match payment hash %q", hashHex)
	}
	return nil
}

func lndClient(env lab.Env) (*http.Client, error) {
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM([]byte(env.Credentials.LNDTLSCert)) {
		return nil, errors.New("lnd tls certificate is not valid PEM")
	}
	return &http.Client{
		Timeout: 30 * time.Second,
		Transport: &http.Transport{
			TLSClientConfig:   &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12},
			ForceAttemptHTTP2: true,
		},
	}, nil
}

func lndGRPCStatus(ctx context.Context, client *http.Client, addr, macaroonHex string) (string, error) {
	// WHY: a gRPC message is a 5-byte prefix plus the protobuf body; GetInfoRequest has no fields, so its body is empty.
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "https://"+addr+lndGetInfoRPC, bytes.NewReader(make([]byte, 5)))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/grpc")
	req.Header.Set("TE", "trailers")
	if macaroonHex != "" {
		req.Header.Set("Macaroon", macaroonHex)
	}
	resp, err := client.Do(req)
	if err != nil {
		return "", fmt.Errorf("lnd grpc GetInfo: %w", err)
	}
	defer resp.Body.Close()
	if _, err := io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<20)); err != nil {
		return "", fmt.Errorf("read lnd grpc GetInfo: %w", err)
	}
	if status := resp.Trailer.Get("Grpc-Status"); status != "" {
		return status, nil
	}
	return resp.Header.Get("Grpc-Status"), nil
}

func lndREST(ctx context.Context, client *http.Client, env lab.Env, method, path string, params, dst any) error {
	var payload io.Reader
	if params != nil {
		raw, err := json.Marshal(params)
		if err != nil {
			return err
		}
		payload = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, env.Endpoints.LNDREST+path, payload)
	if err != nil {
		return err
	}
	req.Header.Set("Grpc-Metadata-Macaroon", env.Credentials.LNDMacaroonHex)
	resp, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("lnd %s: %w", path, err)
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return fmt.Errorf("read lnd %s: %w", path, err)
	}
	if resp.StatusCode/100 != 2 {
		return fmt.Errorf("lnd %s status %d: %s", path, resp.StatusCode, bytes.TrimSpace(body))
	}
	if err := json.Unmarshal(body, dst); err != nil {
		return fmt.Errorf("decode lnd %s: %w", path, err)
	}
	return nil
}
