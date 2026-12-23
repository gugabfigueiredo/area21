package verify

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gugabfigueiredo/area21/lab"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestCheckLNDRPC(t *testing.T) {
	tt := []struct {
		name           string
		openToAnyone   bool
		noStatus       bool
		pubKey         string
		network        string
		macaroon       string
		otherCert      bool
		expectedOutput string
		expectedError  error
	}{
		{
			name:           "synced node that enforces macaroons - should pass",
			pubKey:         "02lnd",
			network:        "regtest",
			macaroon:       "0201",
			expectedOutput: "version=0.18.5-beta height=127 channels=1 grpc+macaroon verified",
		},
		{
			name:          "grpc answers without a macaroon - should fail",
			openToAnyone:  true,
			pubKey:        "02lnd",
			network:       "regtest",
			macaroon:      "0201",
			expectedError: errors.New(`lnd grpc GetInfo without macaroon was not refused: grpc-status="0"`),
		},
		{
			name:          "refusal carries no grpc status - should fail",
			noStatus:      true,
			pubKey:        "02lnd",
			network:       "regtest",
			macaroon:      "0201",
			expectedError: errors.New(`lnd grpc GetInfo without macaroon was not refused: grpc-status=""`),
		},
		{
			name:          "exported macaroon is refused - should fail",
			pubKey:        "02lnd",
			network:       "regtest",
			macaroon:      "ffff",
			expectedError: errors.New(`lnd grpc GetInfo with macaroon: grpc-status="2"`),
		},
		{
			name:          "another node answers - should fail",
			pubKey:        "02other",
			network:       "regtest",
			macaroon:      "0201",
			expectedError: errors.New(`lnd identity "02other" is not the bootstrapped node "02lnd"`),
		},
		{
			name:          "node is on mainnet - should fail",
			pubKey:        "02lnd",
			network:       "mainnet",
			macaroon:      "0201",
			expectedError: errors.New("lnd is not on regtest: chains=[{mainnet}]"),
		},
		{
			name:          "server presents another certificate - should fail",
			pubKey:        "02lnd",
			network:       "regtest",
			macaroon:      "0201",
			otherCert:     true,
			expectedError: errors.New("tls: failed to verify certificate: x509: certificate signed by unknown authority"),
		},
	}

	for _, tc := range tt {
		t.Run(tc.name, func(t *testing.T) {
			srv := newLNDServer(t, func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == lndGetInfoRPC {
					w.Header().Set("Trailer", "Grpc-Status")
					_, _ = w.Write(make([]byte, 5))
					status := "2"
					if tc.openToAnyone || r.Header.Get("Macaroon") == "0201" {
						status = "0"
					}
					if tc.noStatus && status != "0" {
						return
					}
					w.Header().Set("Grpc-Status", status)
					return
				}
				_ = json.NewEncoder(w).Encode(map[string]any{
					"identity_pubkey": tc.pubKey, "version": "0.18.5-beta commit=v0.18.5-beta", "block_height": 127,
					"synced_to_chain": true, "num_active_channels": 1, "chains": []map[string]string{{"network": tc.network}},
				})
			})
			env := lndEnv(srv, tc.macaroon)
			if tc.otherCert {
				env.Credentials.LNDTLSCert = selfSignedCert(t)
			}

			output, samples, err := checkLNDRPC(context.Background(), env, 127)
			if tc.expectedError != nil {
				require.ErrorContains(t, err, tc.expectedError.Error())
			} else {
				require.NoError(t, err)
			}
			assert.Equal(t, tc.expectedOutput, output)
			assert.Equal(t, tc.expectedError == nil, len(samples) == 3)
		})
	}
}

func TestWaitLNDSynced_NeverCatchesUp(t *testing.T) {
	tt := []struct {
		name   string
		height int
		synced bool
	}{
		{name: "height behind bitcoind - should not pass", height: 126, synced: true},
		{name: "synced_to_chain is false - should not pass", height: 127},
	}

	for _, tc := range tt {
		t.Run(tc.name, func(t *testing.T) {
			srv := newLNDServer(t, func(w http.ResponseWriter, _ *http.Request) {
				_ = json.NewEncoder(w).Encode(map[string]any{"identity_pubkey": "02lnd", "block_height": tc.height, "synced_to_chain": tc.synced, "chains": []map[string]string{{"network": "regtest"}}})
			})
			env := lndEnv(srv, "0201")
			client, err := lndClient(env)
			require.NoError(t, err)
			ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
			defer cancel()

			output, err := waitLNDSynced(ctx, client, env, 127)
			require.EqualError(t, err, "context deadline exceeded")
			assert.Empty(t, output)
		})
	}
}

func TestCheckCrossImplPayment(t *testing.T) {
	preimage := strings.Repeat("ab", 32)
	raw, err := hex.DecodeString(preimage)
	require.NoError(t, err)
	hash := sha256.Sum256(raw)
	hashHex := hex.EncodeToString(hash[:])

	tt := []struct {
		name          string
		clnPreimage   string
		lndStates     []string
		lndAmount     string
		lndPreimage   string
		lndPayStatus  string
		clnStatus     string
		clnPayStatus  string
		expectedError error
	}{
		{name: "both directions settle - should pass", clnPreimage: preimage, lndStates: []string{"SETTLED"}, lndPayStatus: "SUCCEEDED", clnStatus: "paid"},
		{
			name: "cln returns a preimage for another payment - should fail", clnPreimage: strings.Repeat("cd", 32), lndStates: []string{"SETTLED"}, lndPayStatus: "SUCCEEDED", clnStatus: "paid",
			expectedError: errors.New(`cln-alice to lnd: payment preimage does not match payment hash "` + hashHex + `"`),
		},
		{
			name: "cln payment is still pending - should fail", clnPreimage: preimage, lndStates: []string{"SETTLED"}, lndPayStatus: "SUCCEEDED", clnStatus: "paid", clnPayStatus: "pending",
			expectedError: errors.New(`cln-alice to lnd: payment did not settle: status="pending"`),
		},
		{
			name: "lnd invoice never settles - should fail", clnPreimage: preimage, lndStates: []string{"OPEN"}, lndPayStatus: "SUCCEEDED", clnStatus: "paid",
			expectedError: errors.New(`cln-alice to lnd: lnd did not receive the payment: state="OPEN" amt_paid_msat=10000`),
		},
		{name: "lnd settles a moment after the payer - should pass", clnPreimage: preimage, lndStates: []string{"ACCEPTED", "ACCEPTED", "SETTLED"}, lndPayStatus: "SUCCEEDED", clnStatus: "paid"},
		{
			name: "lnd received less than invoiced - should fail", clnPreimage: preimage, lndStates: []string{"SETTLED"}, lndAmount: "9999", lndPayStatus: "SUCCEEDED", clnStatus: "paid",
			expectedError: errors.New(`cln-alice to lnd: lnd did not receive the payment: state="SETTLED" amt_paid_msat=9999`),
		},
		{
			name: "lnd returns a preimage for another payment - should fail", clnPreimage: preimage, lndStates: []string{"SETTLED"}, lndPreimage: strings.Repeat("cd", 32), lndPayStatus: "SUCCEEDED", clnStatus: "paid",
			expectedError: errors.New(`lnd to cln-alice: payment preimage does not match payment hash "` + hashHex + `"`),
		},
		{
			name: "lnd finds no route - should fail", clnPreimage: preimage, lndStates: []string{"SETTLED"}, lndPayStatus: "FAILED", clnStatus: "unpaid",
			expectedError: errors.New(`lnd to cln-alice: payment did not settle: status="FAILED" reason="FAILURE_REASON_NO_ROUTE"`),
		},
		{
			name: "cln invoice stays unpaid - should fail", clnPreimage: preimage, lndStates: []string{"SETTLED"}, lndPayStatus: "SUCCEEDED", clnStatus: "unpaid",
			expectedError: errors.New("lnd to cln-alice: cln-alice did not receive the payment: invoices=[{unpaid}]"),
		},
	}

	for _, tc := range tt {
		t.Run(tc.name, func(t *testing.T) {
			lndAmount, lndPreimage, clnPayStatus := "10000", preimage, "complete"
			if tc.clnPayStatus != "" {
				clnPayStatus = tc.clnPayStatus
			}
			if tc.lndAmount != "" {
				lndAmount = tc.lndAmount
			}
			if tc.lndPreimage != "" {
				lndPreimage = tc.lndPreimage
			}
			reads := 0
			lnd := newLNDServer(t, func(w http.ResponseWriter, r *http.Request) {
				var reply any
				var body map[string]any
				_ = json.NewDecoder(r.Body).Decode(&body)
				switch r.URL.Path {
				case "/v1/invoices":
					assert.Equal(t, "10000", body["value_msat"])
					reply = map[string]any{"r_hash": hash[:], "payment_request": "lnbcrt1lnd"}
				case "/v1/invoice/" + hashHex:
					reply = map[string]any{"state": tc.lndStates[min(reads, len(tc.lndStates)-1)], "amt_paid_msat": lndAmount}
					reads++
				case "/v2/router/send":
					assert.Equal(t, "lnbcrt1cln", body["payment_request"])
					reply = map[string]any{"result": map[string]any{"status": tc.lndPayStatus, "payment_preimage": lndPreimage, "failure_reason": "FAILURE_REASON_NO_ROUTE"}}
				}
				_ = json.NewEncoder(w).Encode(reply)
			})
			cln := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var reply any
				var body map[string]any
				_ = json.NewDecoder(r.Body).Decode(&body)
				switch r.URL.Path {
				case "/v1/pay":
					assert.Equal(t, "lnbcrt1lnd", body["bolt11"])
					reply = map[string]any{"status": clnPayStatus, "payment_preimage": tc.clnPreimage}
				case "/v1/invoice":
					assert.InDelta(t, 10000, body["amount_msat"], 0)
					reply = map[string]any{"bolt11": "lnbcrt1cln", "payment_hash": hashHex}
				case "/v1/listinvoices":
					reply = map[string]any{"invoices": []map[string]string{{"status": tc.clnStatus}}}
				}
				_ = json.NewEncoder(w).Encode(reply)
			}))
			defer cln.Close()
			env := lndEnv(lnd, "0201")
			env.Endpoints.CLNAliceREST = cln.URL

			_, samples, err := checkCrossImplPayment(context.Background(), cln.Client(), env)
			if tc.expectedError != nil {
				require.EqualError(t, err, tc.expectedError.Error())
			} else {
				require.NoError(t, err)
			}
			assert.Equal(t, tc.expectedError == nil, len(samples) == 4)
		})
	}
}

func TestRunAll_LightningBehindTip(t *testing.T) {
	var mined atomic.Bool
	bitcoind := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Method string `json:"method"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		result := map[string]any{
			"getblockchaininfo": map[string]any{"chain": "regtest", "blocks": 130},
			"getnewaddress":     "bcrt1qtest",
			"generatetoaddress": []string{"00"},
			"getbalance":        1,
			"getmempoolinfo":    map[string]any{},
			"getindexinfo":      map[string]any{"txindex": map[string]any{"synced": true}},
		}[req.Method]
		if req.Method == "generatetoaddress" {
			mined.Store(true)
		}
		if req.Method == "getblockchaininfo" && mined.Load() {
			result = map[string]any{"chain": "regtest", "blocks": 131}
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"result": result})
	}))
	defer bitcoind.Close()
	stale := func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == lndGetInfoRPC {
			status := "2"
			if r.Header.Get("Macaroon") != "" {
				status = "0"
			}
			w.Header().Set("Grpc-Status", status)
			return
		}
		_, _ = w.Write([]byte(`{"blockheight":130,"network":"regtest","channels":[{"state":"CHANNELD_NORMAL","peer_id":"bob"}],
			"identity_pubkey":"02lnd","block_height":130,"synced_to_chain":true,"chains":[{"network":"regtest"}]}`))
	}
	cln := httptest.NewServer(http.HandlerFunc(stale))
	defer cln.Close()

	env := lndEnv(newLNDServer(t, stale), "0201")
	env.Credentials.CLNBobPubKey = "bob"
	env.Endpoints.BitcoindRPC, env.Endpoints.CLNAliceREST, env.Endpoints.CLNBobREST = bitcoind.URL, cln.URL, cln.URL
	env.Endpoints.BitcoindZMQBlock, env.Endpoints.BitcoindZMQTx = "tcp://127.0.0.1:1", "tcp://127.0.0.1:1"

	checks := contractChecks(env, Options{})
	output := make(map[string]string)
	for _, c := range checks {
		if c.seam == "cln<->cln" || c.seam == "cln<->lnd" {
			continue
		}
		ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
		r := runCheck(ctx, c)
		cancel()
		if c.name != "zmq-endpoints" {
			output[c.name] = r.Detail
			if r.Err != nil {
				output[c.name] = r.Err.Error()
			}
		}
	}
	assert.Equal(t, map[string]string{
		"rpc-and-mine":     "chain=regtest height=130->131 balance=1.00BTC txindex=true",
		"sync-and-channel": "context deadline exceeded",
		"rpc-and-sync":     "context deadline exceeded",
	}, output)
}

func TestRunAll_LightningContracts(t *testing.T) {
	env := lab.Env{Parts: mustParts("bitcoind", "cln", "lnd"), Endpoints: lab.Endpoints{
		BitcoindRPC: "http://127.0.0.1:1", BitcoindZMQBlock: "tcp://127.0.0.1:1", BitcoindZMQTx: "tcp://127.0.0.1:1",
	}}
	var output []string
	for _, r := range RunAll(context.Background(), env, Options{}) {
		assert.False(t, r.Passed)
		output = append(output, r.Seam+" "+r.Check)
	}
	assert.Equal(t, []string{
		"bitcoind rpc-and-mine", "bitcoind zmq-endpoints",
		"bitcoind<->cln sync-and-channel", "cln<->cln bolt11-payment",
		"lnd rpc-and-sync", "cln<->lnd cross-impl-payment",
	}, output)

	output = nil
	for _, r := range FailComponent(env, Options{}, "lnd", errors.New("boom")) {
		output = append(output, r.Seam+" "+r.Check)
	}
	assert.Equal(t, []string{"lnd rpc-and-sync", "cln<->lnd cross-impl-payment"}, output)

	output = nil
	for _, r := range FailComponent(env, Options{}, "cln<->lnd", errors.New("boom")) {
		output = append(output, r.Seam+" "+r.Check)
	}
	assert.Equal(t, []string{"cln<->lnd cross-impl-payment"}, output)
	assert.Equal(t, []string{"bitcoind", "lnd"}, contractComponents("lnd", ""))
}

func selfSignedCert(t *testing.T) string {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	require.NoError(t, err)
	tmpl := &x509.Certificate{SerialNumber: big.NewInt(1), IPAddresses: []net.IP{net.IPv4(127, 0, 0, 1)}}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	require.NoError(t, err)
	return string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}))
}

func newLNDServer(t *testing.T, handler http.HandlerFunc) *httptest.Server {
	t.Helper()
	srv := httptest.NewUnstartedServer(handler)
	srv.EnableHTTP2 = true
	srv.StartTLS()
	t.Cleanup(srv.Close)
	return srv
}

func lndEnv(srv *httptest.Server, macaroon string) lab.Env {
	cert := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw})
	return lab.Env{
		Parts:       mustParts("bitcoind", "cln", "lnd"),
		Endpoints:   lab.Endpoints{LNDREST: srv.URL, LNDGRPC: strings.TrimPrefix(srv.URL, "https://")},
		Credentials: lab.Credentials{LNDPubKey: "02lnd", LNDTLSCert: string(cert), LNDMacaroonHex: macaroon},
	}
}

func TestContractChecks_WithoutCLN(t *testing.T) {
	names := func(parts ...string) []string {
		var out []string
		list, err := lab.NewParts(parts...)
		require.NoError(t, err)
		for _, c := range contractChecks(lab.Env{Parts: list}, Options{}) {
			out = append(out, c.seam+"/"+c.name)
		}
		return out
	}
	assert.Equal(t, []string{"bitcoind/rpc-and-mine", "bitcoind/zmq-endpoints", "lnd/rpc-and-sync"}, names("bitcoind", "lnd"))
	assert.Contains(t, names("bitcoind", "cln", "lnd"), "cln<->lnd/cross-impl-payment")

	for _, service := range []string{"zap", "alby-hub"} {
		parts, err := lab.NewParts("bitcoind", "lnd", "strfry", service)
		require.NoError(t, err)
		checks := contractChecks(lab.Env{Parts: parts}, Options{})
		_, _, err = checks[len(checks)-1].run(context.Background())
		require.EqualError(t, err, "invalid parts: checking "+service+" needs cln, which pays in that check")
	}
}
