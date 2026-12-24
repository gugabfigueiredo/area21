//go:build linux

package scan

import (
	"context"
	"crypto/tls"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"slices"
	"strconv"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestScanTarget(t *testing.T) {
	const address = "127.77.0.1"
	silent := listenOn(t, address)
	quiet := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusUnauthorized) }))
	quiet.Listener = listenOn(t, address)
	quiet.StartTLS()
	defer quiet.Close()

	started := time.Now()
	output := Scan(context.Background(), []Target{
		{Name: "both", Address: address, Questions: map[int]Question{portOf(quiet.Listener): {Method: "GET", Path: "/"}}},
		{Name: "nothing", Address: "127.77.0.2"},
	})
	require.Len(t, output, 2)
	assert.Equal(t, []string{"both", "nothing"}, []string{output[0].Name, output[1].Name})
	assert.Contains(t, output[0].Open, Port{Number: portOf(silent), TLS: TLSUnknown, Login: LoginUnknown})
	assert.Contains(t, output[0].Open, Port{Number: portOf(quiet.Listener), TLS: TLSYes, Login: LoginAsked})
	for _, port := range output[1].Open {
		assert.NotContains(t, []int{portOf(silent), portOf(quiet.Listener)}, port.Number)
	}
	assert.Equal(t, []int{0, 0}, []int{output[0].Unanswered, output[1].Unanswered})
	assert.Greater(t, time.Since(started), 2*lastPort*time.Second/portsPerSecond*9/10, "faster than the limit that protects the machine")
}

func TestScanTarget_Cancelled(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	assert.Equal(t, []Report{{Name: "part", Open: []Port{}, Unanswered: lastPort}}, Scan(ctx, []Target{{Name: "part", Address: "127.77.0.3"}}))
}

func TestScanTarget_SlowPort(t *testing.T) {
	const address = "127.77.0.5"
	fd, port := fullListener(t, address)
	time.AfterFunc(4300*time.Millisecond, func() {
		for {
			conn, _, err := syscall.Accept(fd)
			if err != nil {
				return
			}
			_ = syscall.Close(conn)
		}
	})
	output := scanTarget(context.Background(), Target{Name: "slow", Address: address})
	assert.Zero(t, output.Unanswered)
	assert.True(t, slices.ContainsFunc(output.Open, func(p Port) bool { return p.Number == port }), "a port that answers late was lost")
}

func TestAskTLS(t *testing.T) {
	certificate := httptest.NewUnstartedServer(nil)
	certificate.StartTLS()
	t.Cleanup(certificate.Close)
	pair := certificate.TLS.Certificates
	tlsServer := func(config *tls.Config, wait time.Duration) func(net.Conn) {
		config.Certificates = pair
		return func(c net.Conn) {
			time.Sleep(wait)
			_ = tls.Server(c, config).Handshake()
		}
	}
	tt := []struct {
		name           string
		serve          func(net.Conn)
		expectedOutput TLS
	}{
		{name: "ordinary server - should say yes", serve: tlsServer(&tls.Config{}, 0), expectedOutput: TLSYes},
		{name: "wants a client certificate - should say yes", serve: tlsServer(&tls.Config{ClientAuth: tls.RequireAnyClientCert, MaxVersion: tls.VersionTLS12}, 0), expectedOutput: TLSYes},
		{name: "old version only - should say yes", serve: tlsServer(&tls.Config{MinVersion: tls.VersionTLS10, MaxVersion: tls.VersionTLS11}, 0), expectedOutput: TLSYes},
		{name: "refuses an unknown server name - should say yes", serve: tlsServer(&tls.Config{GetConfigForClient: func(*tls.ClientHelloInfo) (*tls.Config, error) { return nil, errors.New("unknown name") }}, 0), expectedOutput: TLSYes},
		{name: "slow refusal - should say yes", serve: tlsServer(&tls.Config{GetConfigForClient: func(*tls.ClientHelloInfo) (*tls.Config, error) { return nil, errors.New("unknown name") }}, 1500*time.Millisecond), expectedOutput: TLSYes},
		{name: "speaks first in another protocol - should say no", serve: func(c net.Conn) { _, _ = c.Write([]byte("220 hello\r\n")) }, expectedOutput: TLSNo},
		{name: "echoes the greeting - should say no", serve: func(c net.Conn) { _, _ = io.Copy(c, c) }, expectedOutput: TLSNo},
		{name: "hangs up without a word - should not guess", serve: func(net.Conn) {}, expectedOutput: TLSUnknown},
		{name: "never answers - should not guess", serve: func(net.Conn) { time.Sleep(6 * time.Second) }, expectedOutput: TLSUnknown},
		{name: "hangs up on TLS and answers HTTP - should say no", serve: answerHTTP("200 OK"), expectedOutput: TLSNo},
		{name: "hangs up on TLS and calls HTTP a bad request - should not guess", serve: answerHTTP("400 Bad Request"), expectedOutput: TLSUnknown},
	}
	for _, tc := range tt {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			l := listenOn(t, "127.0.0.1")
			go func() {
				for {
					conn, err := l.Accept()
					if err != nil {
						return
					}
					go func() { defer conn.Close(); tc.serve(conn) }()
				}
			}()
			assert.Equal(t, tc.expectedOutput, askTLS(context.Background(), "127.0.0.1", portOf(l)))
		})
	}
	t.Run("nobody there - should not guess", func(t *testing.T) {
		assert.Equal(t, TLSUnknown, askTLS(context.Background(), "127.77.0.6", 1))
	})
}

func answerHTTP(status string) func(net.Conn) {
	return func(c net.Conn) {
		first := make([]byte, 3)
		if _, err := io.ReadFull(c, first); err == nil && string(first) == "GET" {
			_, _ = io.WriteString(c, "HTTP/1.1 "+status+"\r\nContent-Length: 0\r\n\r\n")
		}
	}
}

func TestTryPorts(t *testing.T) {
	const address = "127.77.0.4"
	open := listenOn(t, address)
	_, full := fullListener(t, address)

	accepted, silent := tryPorts(context.Background(), address, []int{portOf(open), full, 1}, 200*time.Millisecond)
	assert.Equal(t, []int{portOf(open)}, accepted)
	assert.Equal(t, []int{full}, silent)
}

func TestAsk(t *testing.T) {
	tt := []struct {
		name           string
		status         int
		body           string
		question       Question
		expectedOutput Login
	}{
		{name: "unauthorized - should say a login is asked", status: 401, expectedOutput: LoginAsked},
		{name: "forbidden - should say a login is asked", status: 403, expectedOutput: LoginAsked},
		{name: "error that names the missing key - should say a login is asked", status: 500, body: "expected 1 macaroon, got 0", question: Question{Refusal: "macaroon"}, expectedOutput: LoginAsked},
		{name: "answer that mentions a key - should say no login is asked", status: 200, body: "macaroon", question: Question{Refusal: "macaroon"}, expectedOutput: LoginNone},
		{name: "answer - should say no login is asked", status: 200, body: "{}", question: Question{Refusal: "macaroon"}, expectedOutput: LoginNone},
		{name: "unrelated error - should not guess", status: 500, body: "boom", question: Question{Refusal: "macaroon"}, expectedOutput: LoginUnknown},
		{name: "address is gone in a newer version - should not guess", status: 404, expectedOutput: LoginUnknown},
		{name: "sent elsewhere - should not guess", status: 302, expectedOutput: LoginUnknown},
	}
	for _, tc := range tt {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Location", "/")
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(tc.body))
			}))
			defer srv.Close()
			tc.question.Method, tc.question.Path = "GET", "/"
			assert.Equal(t, tc.expectedOutput, ask(context.Background(), "127.0.0.1", Port{Number: portOf(srv.Listener)}, tc.question))
		})
	}
	t.Run("hangs up - should not guess", func(t *testing.T) {
		l := listenOn(t, "127.0.0.1")
		go func() {
			if conn, err := l.Accept(); err == nil {
				_ = conn.Close()
			}
		}()
		assert.Equal(t, LoginUnknown, ask(context.Background(), "127.0.0.1", Port{Number: portOf(l)}, Question{Method: "GET", Path: "/"}))
	})
}

func TestWriteSource(t *testing.T) {
	dir := t.TempDir()
	require.NoError(t, WriteSource(dir))
	cmd := exec.Command("go", "build", "-o", dir+"/a21-scan", "./internal/scan/image")
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	require.NoError(t, err, string(out))
	assert.FileExists(t, dir+"/Dockerfile")
}

func listenOn(t *testing.T, address string) net.Listener {
	l, err := net.Listen("tcp", net.JoinHostPort(address, "0"))
	require.NoError(t, err)
	t.Cleanup(func() { _ = l.Close() })
	return l
}

func portOf(l net.Listener) int { return l.Addr().(*net.TCPAddr).Port }

// WHY: Linux ignores new connections once the queue of a listener that never accepts is full https://man7.org/linux/man-pages/man2/listen.2.html
func fullListener(t *testing.T, address string) (int, int) {
	fd, err := syscall.Socket(syscall.AF_INET, syscall.SOCK_STREAM, 0)
	require.NoError(t, err)
	t.Cleanup(func() { _ = syscall.Close(fd) })
	require.NoError(t, syscall.Bind(fd, &syscall.SockaddrInet4{Addr: [4]byte(net.ParseIP(address).To4())}))
	require.NoError(t, syscall.Listen(fd, 0))
	bound, err := syscall.Getsockname(fd)
	require.NoError(t, err)
	port := bound.(*syscall.SockaddrInet4).Port
	for range 3 {
		conn, err := net.DialTimeout("tcp", net.JoinHostPort(address, strconv.Itoa(port)), 100*time.Millisecond)
		if err == nil {
			t.Cleanup(func() { _ = conn.Close() })
		}
	}
	return fd, port
}
