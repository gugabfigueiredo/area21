package waitingshop

import (
	"bytes"
	"context"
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

const (
	askLimit     = 5 * time.Second
	mostAnswer   = 16 << 20
	mostInvoices = "10000"
)

type lnd struct {
	http     *http.Client
	baseURL  string
	macaroon string
}

type heldInvoice struct {
	memo  string
	hash  string
	since time.Time
}

func newLND(baseURL string, cert []byte, macaroon string) (*lnd, error) {
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(cert) {
		return nil, errors.New("lnd certificate is not valid PEM")
	}
	transport := &http.Transport{TLSClientConfig: &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12}}
	return &lnd{http: &http.Client{Timeout: askLimit, Transport: transport}, baseURL: strings.TrimRight(baseURL, "/"), macaroon: macaroon}, nil
}

// WHY: hold invoices are in the invoices service of LND https://lightning.engineering/api-docs/api/lnd/invoices/add-hold-invoice/
func (c *lnd) addHoldInvoice(ctx context.Context, memo string, hash []byte, sat int) (string, error) {
	var out struct {
		Request string `json:"payment_request"`
	}
	if err := c.call(ctx, http.MethodPost, "/v2/invoices/hodl", map[string]any{"memo": memo, "hash": hash, "value": sat}, &out); err != nil {
		return "", err
	}
	if out.Request == "" {
		return "", errors.New("lnd returned an incomplete invoice")
	}
	return out.Request, nil
}

// accepted lists the invoices whose money has arrived in full and is not taken yet.
func (c *lnd) accepted(ctx context.Context) ([]heldInvoice, error) {
	var list struct {
		Invoices []struct {
			Memo  string `json:"memo"`
			Hash  []byte `json:"r_hash"`
			State string `json:"state"`
			HTLCs []struct {
				Accepted int64 `json:"accept_time,string"`
			} `json:"htlcs"`
		} `json:"invoices"`
	}
	if err := c.call(ctx, http.MethodGet, "/v1/invoices?pending_only=true&num_max_invoices="+mostInvoices, nil, &list); err != nil {
		return nil, err
	}
	var out []heldInvoice
	for _, one := range list.Invoices {
		if one.State != "ACCEPTED" {
			continue
		}
		held := heldInvoice{memo: one.Memo, hash: hex.EncodeToString(one.Hash)}
		for _, htlc := range one.HTLCs {
			if at := time.Unix(htlc.Accepted, 0); at.After(held.since) {
				held.since = at
			}
		}
		out = append(out, held)
	}
	return out, nil
}

func (c *lnd) settle(ctx context.Context, preimage []byte) error {
	return c.call(ctx, http.MethodPost, "/v2/invoices/settle", map[string]any{"preimage": preimage}, &struct{}{})
}

func (c *lnd) call(ctx context.Context, method, path string, params, dst any) error {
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
	name, _, _ := strings.Cut(path, "?")
	body, err := io.ReadAll(io.LimitReader(resp.Body, mostAnswer))
	if err != nil {
		return fmt.Errorf("read lnd %s: %w", name, err)
	}
	if resp.StatusCode/100 != 2 {
		return fmt.Errorf("lnd %s status %d: %s", name, resp.StatusCode, bytes.TrimSpace(body))
	}
	if err := json.Unmarshal(body, dst); err != nil {
		return fmt.Errorf("decode lnd %s: %w", name, err)
	}
	return nil
}
