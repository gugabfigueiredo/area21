package main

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
)

const invoiceExpiry = 10 * time.Minute

type invoice struct {
	Request string
	Hash    string
}

type invoiceState struct {
	State     string
	SettledAt int64
	Preimage  string
}

type lndClient struct {
	http     *http.Client
	baseURL  string
	macaroon string
}

func newLNDClient(baseURL string, cert []byte, macaroon string) (*lndClient, error) {
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(cert) {
		return nil, errors.New("lnd certificate is not valid PEM")
	}
	transport := &http.Transport{TLSClientConfig: &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12}}
	return &lndClient{
		http:     &http.Client{Timeout: 10 * time.Second, Transport: transport},
		baseURL:  strings.TrimRight(baseURL, "/"),
		macaroon: macaroon,
	}, nil
}

func (c *lndClient) addInvoice(ctx context.Context, amountMsat int64, description string) (invoice, error) {
	hash := sha256.Sum256([]byte(description))
	req := map[string]any{"value_msat": amountMsat, "description_hash": hash[:], "expiry": int64(invoiceExpiry.Seconds())}
	var resp struct {
		Hash    []byte `json:"r_hash"`
		Request string `json:"payment_request"`
	}
	if err := c.call(ctx, http.MethodPost, "/v1/invoices", req, &resp); err != nil {
		return invoice{}, err
	}
	if len(resp.Hash) != sha256.Size || resp.Request == "" {
		return invoice{}, errors.New("lnd returned an incomplete invoice")
	}
	return invoice{Request: resp.Request, Hash: hex.EncodeToString(resp.Hash)}, nil
}

func (c *lndClient) lookupInvoice(ctx context.Context, hash string) (invoiceState, error) {
	var resp struct {
		State      string `json:"state"`
		SettleDate int64  `json:"settle_date,string"`
		Preimage   []byte `json:"r_preimage"`
	}
	if err := c.call(ctx, http.MethodGet, "/v1/invoice/"+hash, nil, &resp); err != nil {
		return invoiceState{}, err
	}
	return invoiceState{State: resp.State, SettledAt: resp.SettleDate, Preimage: hex.EncodeToString(resp.Preimage)}, nil
}

func (c *lndClient) call(ctx context.Context, method, path string, params, dst any) error {
	var payload io.Reader
	if params != nil {
		raw, err := json.Marshal(params)
		if err != nil {
			return err
		}
		payload = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.baseURL+path, payload)
	if err != nil {
		return err
	}
	req.Header.Set("Grpc-Metadata-Macaroon", c.macaroon)
	resp, err := c.http.Do(req)
	if err != nil {
		return fmt.Errorf("lnd: %w", err)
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
