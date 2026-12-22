package verify

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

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
					result = []string{"0000hash"}
				}
				_ = json.NewEncoder(w).Encode(map[string]any{"result": result, "error": nil})
			}))
			defer srv.Close()

			zmqBlock, err := net.Listen("tcp", "127.0.0.1:0")
			require.NoError(t, err)
			defer zmqBlock.Close()
			zmqTx, err := net.Listen("tcp", "127.0.0.1:0")
			require.NoError(t, err)
			defer zmqTx.Close()

			env := lab.Env{
				Profile: lab.ProfileBitcoin,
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
			assert.Equal(t, "chain=regtest height=101->102", results[0].Detail)
			assert.True(t, results[1].Passed)
		})
	}
}

func TestCheckCLNContracts(t *testing.T) {
	aliceSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "alice-rune", r.Header.Get("Rune"))
		switch r.URL.Path {
		case "/v1/getinfo":
			_ = json.NewEncoder(w).Encode(map[string]any{"id": "02alice", "network": "regtest", "blockheight": 114})
		case "/v1/listpeerchannels":
			_ = json.NewEncoder(w).Encode(map[string]any{"channels": []map[string]any{{"state": "CHANNELD_NORMAL", "peer_id": "03bob"}}})
		case "/v1/pay":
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

	syncDetail, err := checkCLNSyncAndChannel(context.Background(), aliceSrv.Client(), env, 114)
	require.NoError(t, err)
	assert.Equal(t, "alice=114 bob=114 channel=CHANNELD_NORMAL", syncDetail)

	payDetail, err := checkCLNPayment(context.Background(), aliceSrv.Client(), env)
	require.NoError(t, err)
	assert.Equal(t, "settled 10000msat hash=1234567890ab", payDetail)
}

func TestCheckIngressRoute_RetriesUntilReady(t *testing.T) {
	var attempts atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "relay-abc.localhost", r.Host)
		if attempts.Add(1) < 2 {
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = w.Write([]byte("no available server"))
			return
		}
		w.Header().Set("Content-Type", "application/nostr+json")
		_ = json.NewEncoder(w).Encode(map[string]any{"name": "test-relay", "supported_nips": []int{1, 11}})
	}))
	defer srv.Close()

	detail, err := checkIngressRoute(context.Background(), srv.Client(), srv.URL, "relay-abc.localhost")
	require.NoError(t, err)
	assert.Equal(t, `name="test-relay" nips=[1 11]`, detail)
	assert.Equal(t, int32(2), attempts.Load())
}
