package waitingshop

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const secretKey = "0123456789abcdef0123456789abcdef"

type fakeLND struct {
	*httptest.Server
	mu    sync.Mutex
	calls []string
	list  string
	fail  map[string]string
}

func newFakeLND(t *testing.T) *fakeLND {
	t.Helper()
	f := &fakeLND{list: `{"invoices":[]}`, fail: map[string]string{}}
	f.Server = httptest.NewTLSServer(f)
	t.Cleanup(f.Close)
	return f
}

func (f *fakeLND) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	body, _ := io.ReadAll(r.Body)
	if r.Header.Get("Grpc-Metadata-Macaroon") != "0102" {
		http.Error(w, "no macaroon", http.StatusUnauthorized)
		return
	}
	if r.Method == http.MethodPost {
		f.calls = append(f.calls, r.URL.Path+" "+string(body))
	}
	if answer, ok := f.fail[r.URL.Path]; ok {
		http.Error(w, answer, http.StatusInternalServerError)
		return
	}
	switch r.Method + " " + r.URL.String() {
	case "POST /v2/invoices/hodl":
		fmt.Fprint(w, `{"payment_request":"lnbcrt1"}`)
	case "POST /v2/invoices/settle":
		fmt.Fprint(w, `{}`)
	case "GET /v1/invoices?pending_only=true&num_max_invoices=10000":
		fmt.Fprint(w, f.list)
	default:
		http.NotFound(w, r)
	}
}

func (f *fakeLND) set(list, path, failure string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.list = list
	delete(f.fail, path)
	if failure != "" {
		f.fail[path] = failure
	}
}

func (f *fakeLND) posted() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.calls...)
}

func (f *fakeLND) env(t *testing.T, hold string) map[string]string {
	t.Helper()
	dir := t.TempDir()
	cert := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: f.Certificate().Raw})
	for name, content := range map[string]string{CertFile: string(cert), MacaroonFile: "0102\n", KeyFile: secretKey} {
		require.NoError(t, os.WriteFile(filepath.Join(dir, name), []byte(content), 0o600))
	}
	return map[string]string{LNDEnv: f.URL + "/", HoldEnv: hold, SecretsEnv: dir}
}

func (f *fakeLND) shop(t *testing.T, log io.Writer) *Shop {
	t.Helper()
	env := f.env(t, "20s")
	shop, err := New(func(name string) string { return env[name] }, log)
	require.NoError(t, err)
	return shop
}

func pending(memo string, hash []byte, state string, arrived ...int64) string {
	var htlcs []string
	for _, at := range arrived {
		htlcs = append(htlcs, fmt.Sprintf(`{"accept_time":"%d"}`, at))
	}
	return fmt.Sprintf(`{"invoices":[{"memo":%q,"r_hash":%q,"state":%q,"htlcs":[%s]}]}`, memo, base64.StdEncoding.EncodeToString(hash), state, strings.Join(htlcs, ","))
}

func TestNew_Refusals(t *testing.T) {
	node := newFakeLND(t)
	for _, tc := range []struct {
		name          string
		change        func(env map[string]string)
		expectedError string
	}{
		{name: "no address - should ask for it", change: func(env map[string]string) { env[LNDEnv] = "" }, expectedError: "A21_SHOP_LND_URL is required"},
		{name: "time without a unit - should explain the form", change: func(env map[string]string) { env[HoldEnv] = "20" }, expectedError: `A21_SHOP_HOLD "20" is not a time such as 20s`},
		{name: "no time at all - should refuse it", change: func(env map[string]string) { env[HoldEnv] = "0s" }, expectedError: `A21_SHOP_HOLD "0s" is not a time such as 20s`},
		{name: "certificate that is none - should say so", change: func(env map[string]string) {
			require.NoError(t, os.WriteFile(filepath.Join(env[SecretsEnv], CertFile), []byte("x"), 0o600))
		}, expectedError: "lnd certificate is not valid PEM"},
		{name: "empty key - should not guess one", change: func(env map[string]string) {
			require.NoError(t, os.WriteFile(filepath.Join(env[SecretsEnv], KeyFile), nil, 0o600))
		}, expectedError: "secret key is too short"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			env := node.env(t, "20s")
			tc.change(env)
			output, err := New(func(name string) string { return env[name] }, io.Discard)
			require.EqualError(t, err, tc.expectedError)
			assert.Nil(t, output)
		})
	}
}

func TestShop_Invoice(t *testing.T) {
	node := newFakeLND(t)
	shop := node.shop(t, io.Discard)
	hash := sha256.Sum256(shop.preimage("a"))

	output, err := shop.Invoice(t.Context(), "a", 21)
	require.NoError(t, err)
	assert.Equal(t, Invoice{Bolt11: "lnbcrt1", Hash: hex.EncodeToString(hash[:])}, output)
	require.Len(t, node.posted(), 1)
	assert.Equal(t, fmt.Sprintf(`/v2/invoices/hodl {"hash":%q,"memo":"a","value":21}`, base64.StdEncoding.EncodeToString(hash[:])), node.posted()[0])
	assert.NotEqual(t, shop.preimage("a"), shop.preimage("b"))

	for _, bad := range []struct {
		memo string
		sat  int
	}{{"", 21}, {"a", 0}} {
		output, err = shop.Invoice(t.Context(), bad.memo, bad.sat)
		require.EqualError(t, err, "an invoice needs a memo and a price of at least 1 sat")
		assert.Equal(t, Invoice{}, output)
	}
	node.set("", "/v2/invoices/hodl", "invoice exists")
	output, err = shop.Invoice(t.Context(), "a", 21)
	require.EqualError(t, err, "lnd /v2/invoices/hodl status 500: invoice exists")
	assert.Equal(t, Invoice{}, output)
}

func TestShop_Look(t *testing.T) {
	const arrived = 1_800_000_000
	for _, tc := range []struct {
		name          string
		list          func(hash []byte) string
		after         int64
		failure       string
		expectedTaken bool
		expectedError string
	}{
		{name: "waited long enough - should take the money", list: func(h []byte) string { return pending("a", h, "ACCEPTED", arrived) }, after: 20, expectedTaken: true},
		{name: "a moment too early - should hold it", list: func(h []byte) string { return pending("a", h, "ACCEPTED", arrived) }, after: 19},
		{name: "last part came later - should count from there", list: func(h []byte) string { return pending("a", h, "ACCEPTED", arrived, arrived+5) }, after: 24},
		{name: "not paid yet - should leave it", list: func(h []byte) string { return pending("a", h, "OPEN") }, after: 100},
		{name: "invoice of somebody else - should leave it", list: func([]byte) string { return pending("a", bytes.Repeat([]byte{1}, 32), "ACCEPTED", arrived) }, after: 100},
		{name: "lnd refuses to settle - should say so", list: func(h []byte) string { return pending("a", h, "ACCEPTED", arrived) }, after: 20, failure: "busy", expectedTaken: true, expectedError: "lnd /v2/invoices/settle status 500: busy"},
		{name: "answer that is no json - should say so", list: func([]byte) string { return "<html>" }, after: 20, expectedError: "decode lnd /v1/invoices: invalid character '<' looking for beginning of value"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			node := newFakeLND(t)
			shop := node.shop(t, io.Discard)
			shop.now = func() time.Time { return time.Unix(arrived+tc.after, 0) }
			hash := sha256.Sum256(shop.preimage("a"))
			node.set(tc.list(hash[:]), "/v2/invoices/settle", tc.failure)
			err := shop.look(t.Context())
			if tc.expectedError != "" {
				require.EqualError(t, err, tc.expectedError)
			} else {
				require.NoError(t, err)
			}
			var expected []string
			if tc.expectedTaken {
				expected = []string{fmt.Sprintf(`/v2/invoices/settle {"preimage":%q}`, base64.StdEncoding.EncodeToString(shop.preimage("a")))}
			}
			assert.Equal(t, expected, node.posted())
		})
	}
}

func TestShop_Complain(t *testing.T) {
	log := &bytes.Buffer{}
	shop := newFakeLND(t).shop(t, log)
	for _, err := range []error{nil, io.EOF, io.EOF, io.ErrUnexpectedEOF, nil, nil} {
		shop.complain(err)
	}
	var said []string
	for _, line := range regexp.MustCompile(`"msg":"([^"]*)"`).FindAllStringSubmatch(log.String(), -1) {
		said = append(said, line[1])
	}
	assert.Equal(t, []string{"EOF", "unexpected EOF", "lnd answers again"}, said)
}

func TestImage_SellsAndTakesTheMoney(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	source, program := filepath.Join(dir, "src"), filepath.Join(dir, "a21-waiting-shop")
	require.NoError(t, WriteSource(source))
	build := exec.Command("go", "build", "-o", program, "./internal/waitingshop/image")
	build.Dir = source
	out, err := build.CombinedOutput()
	require.NoError(t, err, string(out))

	node := newFakeLND(t)
	var env []string
	for name, value := range node.env(t, "1s") {
		env = append(env, name+"="+value)
	}
	command := func(ctx context.Context, args ...string) *exec.Cmd {
		cmd := exec.CommandContext(ctx, program, args...)
		cmd.Env = env
		return cmd
	}
	out, err = command(t.Context(), "invoice", "a", "21").Output()
	require.NoError(t, err)
	var invoice Invoice
	require.NoError(t, json.Unmarshal(out, &invoice))
	hash, err := hex.DecodeString(invoice.Hash)
	require.NoError(t, err)
	node.set(pending("a", hash, "ACCEPTED", time.Now().Unix()), "", "")

	run := command(t.Context())
	require.NoError(t, run.Start())
	t.Cleanup(func() { _ = run.Process.Kill() })
	require.Eventually(t, func() bool { return len(node.posted()) > 1 }, 20*time.Second, 50*time.Millisecond)
	assert.Contains(t, node.posted()[1], "/v2/invoices/settle ")
	require.NoError(t, run.Process.Signal(syscall.SIGTERM))
	require.NoError(t, run.Wait())

	for _, tc := range []struct{ args, expectedOutput string }{
		{"sell a 21", "a21-waiting-shop: usage: a21-waiting-shop [invoice <memo> <sat>]\n"},
		{"invoice a much", "a21-waiting-shop: price \"much\" is not a number\n"},
	} {
		out, err = command(t.Context(), strings.Fields(tc.args)...).CombinedOutput()
		require.Error(t, err)
		assert.Equal(t, tc.expectedOutput, string(out))
	}
}
