package verify

import (
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"fiatjaf.com/nostr"
	"github.com/gorilla/websocket"
	"github.com/gugabfigueiredo/area21/lab"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestCheckBitcoindRPC_VersionWarningsCompat(t *testing.T) {
	tt := []struct {
		name     string
		warnings any
	}{
		{
			name:     "bitcoin core v28 string warnings - should pass",
			warnings: "",
		},
		{
			name:     "bitcoin core v30 array warnings - should pass",
			warnings: []string{"regtest"},
		},
	}

	for _, tc := range tt {
		t.Run(tc.name, func(t *testing.T) {
			var height atomic.Int32
			height.Store(101)

			fakeBlock := make([]byte, 128)
			fakeBlock[0] = 0x02
			fakeBlock[79] = 0x99
			blockHash, err := blockHeaderHashHex(fakeBlock)
			require.NoError(t, err)

			zmqBlock, err := net.Listen("tcp", "127.0.0.1:0")
			require.NoError(t, err)
			defer zmqBlock.Close()

			mineNotify, txNotify := make(chan struct{}, 2), make(chan struct{}, 2)
			go serveMockZMQPub(zmqBlock, "rawblock", fakeBlock, mineNotify)

			zmqTx, err := net.Listen("tcp", "127.0.0.1:0")
			require.NoError(t, err)
			defer zmqTx.Close()
			go serveMockZMQPub(zmqTx, "rawtx", fakeBlock[81:], txNotify)

			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var req struct {
					Method string `json:"method"`
				}
				require.NoError(t, json.NewDecoder(r.Body).Decode(&req))
				var result any
				switch req.Method {
				case "getblockchaininfo":
					result = map[string]any{"chain": "regtest", "blocks": height.Load(), "warnings": tc.warnings}
				case "getnewaddress":
					result = "bcrt1qtest"
				case "generatetoaddress":
					height.Add(1)
					mineNotify <- struct{}{}
					txNotify <- struct{}{}
					result = []string{blockHash}
				case "getbalance":
					result = 500.0
				case "getmempoolinfo":
					result = map[string]any{"size": 0, "bytes": 0}
				case "getindexinfo":
					result = map[string]any{"txindex": map[string]any{"synced": true}}
				}
				_ = json.NewEncoder(w).Encode(map[string]any{"result": result, "error": nil})
			}))
			defer srv.Close()

			env := lab.Env{
				Parts: mustParts("bitcoind"),
				Endpoints: lab.Endpoints{
					BitcoindRPC:      srv.URL,
					BitcoindZMQBlock: "tcp://" + zmqBlock.Addr().String(),
					BitcoindZMQTx:    "tcp://" + zmqTx.Addr().String(),
				},
				Credentials: lab.Credentials{BitcoindRPCUser: "u", BitcoindRPCPass: "p"},
			}
			results := RunAll(context.Background(), env, Options{HTTPClient: srv.Client()})
			require.Len(t, results, 2)
			assert.True(t, results[0].Passed)
			assert.Equal(t, "chain=regtest height=101->102 balance=500.00BTC txindex=true", results[0].Detail)
			assert.NotEmpty(t, results[0].Metrics)
			assert.True(t, results[1].Passed)
			assert.Contains(t, results[1].Detail, "rawblock verified hash="+blockHash[:12])
			assert.NotEmpty(t, results[1].Metrics)
		})
	}
}

func TestCheckCLNContracts(t *testing.T) {
	var localMsat atomic.Int64
	localMsat.Store(500000000)

	aliceSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "alice-rune", r.Header.Get("Rune"))
		switch r.URL.Path {
		case "/v1/getinfo":
			_ = json.NewEncoder(w).Encode(map[string]any{"id": "02alice", "network": "regtest", "blockheight": 114})
		case "/v1/listpeerchannels":
			_ = json.NewEncoder(w).Encode(map[string]any{"channels": []map[string]any{{
				"state":      "CHANNELD_NORMAL",
				"peer_id":    "03bob",
				"total_msat": 1000000000,
				"to_us_msat": localMsat.Load(),
			}}})
		case "/v1/pay":
			localMsat.Add(-verifyPayAmount)
			_ = json.NewEncoder(w).Encode(map[string]any{"status": "complete", "payment_preimage": "abcdef"})
		}
	}))
	defer aliceSrv.Close()

	bobSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "bob-rune", r.Header.Get("Rune"))
		switch r.URL.Path {
		case "/v1/getinfo":
			_ = json.NewEncoder(w).Encode(map[string]any{"id": "03bob", "network": "regtest", "blockheight": 114})
		case "/v1/invoice":
			_ = json.NewEncoder(w).Encode(map[string]any{"bolt11": "lnbcrt100n1test", "payment_hash": "1234567890abcdef"})
		}
	}))
	defer bobSrv.Close()

	env := lab.Env{
		Endpoints: lab.Endpoints{
			CLNAliceREST: aliceSrv.URL,
			CLNBobREST:   bobSrv.URL,
		},
		Credentials: lab.Credentials{
			CLNAliceRune: "alice-rune",
			CLNBobRune:   "bob-rune",
			CLNBobPubKey: "03bob",
		},
	}

	syncDetail, syncMetrics, err := checkCLNSyncAndChannel(context.Background(), aliceSrv.Client(), env, 114)
	require.NoError(t, err)
	assert.Equal(t, "alice=114 bob=114 channel=CHANNELD_NORMAL cap=1000000sat local=500000sat", syncDetail)
	assert.NotEmpty(t, syncMetrics)

	payDetail, payMetrics, err := checkCLNPayment(context.Background(), aliceSrv.Client(), env)
	require.NoError(t, err)
	assert.Equal(t, "settled 10000msat hash=1234567890ab delta_ok=true", payDetail)
	assert.NotEmpty(t, payMetrics)
}

func TestRelayChecks_Ingress(t *testing.T) {
	var output string
	client := &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		output = r.Host
		return &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(`{"name":"x","supported_nips":[1,11]}`)), Request: r}, nil
	})}
	env := lab.Env{RunID: "demo", Parts: mustParts("khatru"), Relay: lab.RelayKhatru}
	for _, check := range relayChecks(client, env, Options{CheckIngress: true}) {
		if check.seam == "ingress" {
			_, _, err := check.run(context.Background())
			require.NoError(t, err)
		}
	}
	assert.Equal(t, "khatru.demo.localhost", output)
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestCheckIngressRoute_RetriesUntilReady(t *testing.T) {
	var attempts atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "strfry.abc.localhost", r.Host)
		if attempts.Add(1) < 2 {
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = w.Write([]byte("no available server"))
			return
		}
		w.Header().Set("Content-Type", "application/nostr+json")
		_ = json.NewEncoder(w).Encode(map[string]any{"name": "test-relay", "supported_nips": []int{1, 11}})
	}))
	defer srv.Close()

	detail, metrics, err := checkIngressRoute(context.Background(), srv.Client(), srv.URL, "strfry.abc.localhost", "strfry")
	require.NoError(t, err)
	assert.Equal(t, `name="test-relay" nips=[1 11]`, detail)
	assert.Len(t, metrics, 1)
	assert.Equal(t, int32(2), attempts.Load())
}

func serveMockZMQPub(ln net.Listener, topic string, payload []byte, trigger <-chan struct{}) {
	conn, err := ln.Accept()
	if err != nil {
		return
	}
	defer conn.Close()

	var greeting [64]byte
	if _, err := conn.Read(greeting[:]); err != nil {
		return
	}
	if _, err := conn.Write(greeting[:]); err != nil {
		return
	}
	if _, _, err := readZMTPFrame(conn); err != nil {
		return
	}
	if err := writeZMTPFrame(conn, zmtpFlagCommand, buildZMTPReady("PUB")); err != nil {
		return
	}
	if _, _, err := readZMTPFrame(conn); err != nil {
		return
	}
	<-trigger
	_ = writeZMTPFrame(conn, zmtpFlagMore, []byte(topic))
	_ = writeZMTPFrame(conn, zmtpFlagMore, payload)
	_ = writeZMTPFrame(conn, 0x00, []byte{1, 0, 0, 0})
}

func TestRunAll_BitcoindRejectsUnprovenSeams(t *testing.T) {
	block := make([]byte, 128)
	block[79], block[127] = 0x99, 0x77
	blockHash, err := blockHeaderHashHex(block)
	require.NoError(t, err)
	synced := map[string]any{"txindex": map[string]any{"synced": true}}

	tt := []struct {
		name              string
		txindex           map[string]any
		chain             string
		stuck             bool
		block             []byte
		rawTx             []byte
		expectedRPCError  string
		expectedZMQError  string
		expectedZMQPassed bool
	}{
		{
			name:              "txindex missing from getindexinfo - should fail rpc-and-mine",
			txindex:           map[string]any{},
			rawTx:             block[81:],
			expectedRPCError:  "txindex is not enabled",
			expectedZMQPassed: true,
		},
		{
			name:             "rawtx port accepts TCP but speaks no ZMTP - should fail zmq-endpoints",
			txindex:          map[string]any{"txindex": map[string]any{"synced": true}},
			expectedZMQError: "handshake: read greeting: EOF",
		},
		{
			name:              "node is not on regtest - should fail rpc-and-mine",
			txindex:           synced,
			chain:             "main",
			rawTx:             block[81:],
			expectedRPCError:  `expected regtest chain, got "main"`,
			expectedZMQPassed: true,
		},
		{
			name:              "mining does not advance the tip - should fail rpc-and-mine",
			txindex:           synced,
			stuck:             true,
			rawTx:             block[81:],
			expectedRPCError:  "height did not advance: before=101 after=101",
			expectedZMQPassed: true,
		},
		{
			name:             "rawblock is not the mined block - should fail zmq-endpoints",
			txindex:          synced,
			block:            make([]byte, 128),
			rawTx:            block[81:],
			expectedZMQError: "receive zmq rawblock for " + blockHash[:12] + ": EOF",
		},
		{
			name:             "rawtx is not in the mined block - should fail zmq-endpoints",
			txindex:          synced,
			rawTx:            []byte("another transaction"),
			expectedZMQError: "receive zmq rawtx of the mined block: EOF",
		},
	}

	for _, tc := range tt {
		t.Run(tc.name, func(t *testing.T) {
			blockLn, err := net.Listen("tcp", "127.0.0.1:0")
			require.NoError(t, err)
			defer blockLn.Close()
			txLn, err := net.Listen("tcp", "127.0.0.1:0")
			require.NoError(t, err)
			defer txLn.Close()

			blockMined, txMined := make(chan struct{}, 2), make(chan struct{}, 2)
			published := block
			if tc.block != nil {
				published = tc.block
			}
			go serveMockZMQPub(blockLn, "rawblock", published, blockMined)
			if tc.rawTx != nil {
				go serveMockZMQPub(txLn, "rawtx", tc.rawTx, txMined)
			} else {
				go acceptAndClose(txLn)
			}

			var height atomic.Int32
			height.Store(101)
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var req struct {
					Method string `json:"method"`
				}
				_ = json.NewDecoder(r.Body).Decode(&req)
				var result any
				switch req.Method {
				case "getblockchaininfo":
					chain := "regtest"
					if tc.chain != "" {
						chain = tc.chain
					}
					result = map[string]any{"chain": chain, "blocks": height.Load(), "warnings": ""}
				case "getnewaddress":
					result = "bcrt1qtest"
				case "generatetoaddress":
					if !tc.stuck {
						height.Add(1)
					}
					blockMined <- struct{}{}
					txMined <- struct{}{}
					result = []string{blockHash}
				case "getbalance":
					result = 500.0
				case "getmempoolinfo":
					result = map[string]any{"size": 0, "bytes": 0}
				case "getindexinfo":
					result = tc.txindex
				}
				_ = json.NewEncoder(w).Encode(map[string]any{"result": result, "error": nil})
			}))
			defer srv.Close()

			results := RunAll(context.Background(), lab.Env{
				Parts: mustParts("bitcoind"),
				Endpoints: lab.Endpoints{
					BitcoindRPC:      srv.URL,
					BitcoindZMQBlock: "tcp://" + blockLn.Addr().String(),
					BitcoindZMQTx:    "tcp://" + txLn.Addr().String(),
				},
			}, Options{HTTPClient: srv.Client()})

			require.Len(t, results, 2)
			if tc.expectedRPCError != "" {
				require.ErrorContains(t, results[0].Err, tc.expectedRPCError)
			} else {
				require.NoError(t, results[0].Err)
			}
			if tc.expectedZMQError != "" {
				require.ErrorContains(t, results[1].Err, tc.expectedZMQError)
			} else {
				require.NoError(t, results[1].Err)
			}
			assert.Equal(t, tc.expectedZMQPassed, results[1].Passed)
		})
	}
}

func TestCheckCLNPayment_SenderBalance(t *testing.T) {
	tt := []struct {
		name          string
		channels      []map[string]any
		expectedError string
	}{
		{
			name:          "pay completes but sender balance never moves - should fail",
			channels:      []map[string]any{{"state": "CHANNELD_NORMAL", "peer_id": "03bob", "total_msat": 1000000000, "to_us_msat": 500000000}},
			expectedError: "cln-alice channel balance did not drop by 10000msat: before=500000000 after=500000000",
		},
		{
			name:          "no active channel to the receiver - should fail before paying",
			expectedError: "cln-alice balance before payment: no CHANNELD_NORMAL channel to 03bob",
		},
	}

	for _, tc := range tt {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/v1/listpeerchannels":
					_ = json.NewEncoder(w).Encode(map[string]any{"channels": tc.channels})
				case "/v1/invoice":
					_ = json.NewEncoder(w).Encode(map[string]any{"bolt11": "lnbcrt100n1test", "payment_hash": "1234567890abcdef"})
				case "/v1/pay":
					_ = json.NewEncoder(w).Encode(map[string]any{"status": "complete", "payment_preimage": "abcdef"})
				}
			}))
			defer srv.Close()

			detail, samples, err := checkCLNPayment(context.Background(), srv.Client(), lab.Env{
				Endpoints:   lab.Endpoints{CLNAliceREST: srv.URL, CLNBobREST: srv.URL},
				Credentials: lab.Credentials{CLNBobPubKey: "03bob"},
			})
			require.EqualError(t, err, tc.expectedError)
			assert.Empty(t, detail)
			assert.Empty(t, samples)
		})
	}
}

func TestCheckRelayNIP11_RequiresAdvertisedNIPs(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{}`))
	}))
	defer srv.Close()

	detail, samples, err := checkRelayNIP11(context.Background(), srv.Client(), srv.URL, "", "strfry")
	require.EqualError(t, err, "nip11 document must advertise NIP-01 and NIP-11, got supported_nips=[]")
	assert.Empty(t, detail)
	assert.Empty(t, samples)
}

func acceptAndClose(ln net.Listener) {
	for {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		_ = conn.(*net.TCPConn).CloseWrite()
	}
}

func TestVerifyBadSigRejected_Reason(t *testing.T) {
	tt := []struct {
		name           string
		accepted       bool
		message        string
		expectedOutput float64
		expectedError  string
	}{
		{name: "refused as invalid - should report the signature check as proven", message: "invalid: bad event signature", expectedOutput: 1},
		{name: "refused by a rate limit - should fail", message: "rate-limited: slow down", expectedError: `forged event refused for another reason than its signature: msg="rate-limited: slow down"`},
		{name: "accepted - should fail", accepted: true, expectedError: `relay accepted forged event signature: msg=""`},
	}

	for _, tc := range tt {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				conn, err := (&websocket.Upgrader{}).Upgrade(w, r, nil)
				if err != nil {
					return
				}
				defer conn.Close()
				_, _, _ = conn.ReadMessage()
				_ = conn.WriteJSON([]any{"OK", "id", tc.accepted, tc.message})
			}))
			defer srv.Close()
			conn, _, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(srv.URL, "http"), nil)
			require.NoError(t, err)
			defer conn.Close()

			output, err := verifyBadSigRejected(conn, nostr.Event{Content: "note"})
			if tc.expectedError != "" {
				require.EqualError(t, err, tc.expectedError)
			} else {
				require.NoError(t, err)
			}
			assert.InDelta(t, tc.expectedOutput, output, 0)
		})
	}
}

func TestProbeGrafanaDatasource_NoSeries(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"data":{"result":[]}}`))
	}))
	defer srv.Close()

	output, err := probeGrafanaDatasource(context.Background(), srv.Client(), srv.URL, "")
	require.EqualError(t, err, "grafana sees no area21_contract_status series; run `a21 obs seed`")
	assert.Empty(t, output)
}
