package bridge

import (
	"bytes"
	"io"
	"net"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestServe(t *testing.T) {
	large := bytes.Repeat([]byte("0123456789abcdef"), 1<<18)
	tt := []struct {
		name           string
		before         func(t *testing.T, tunnels string)
		program        func(tunnel net.Conn)
		expectedOutput []byte
	}{
		{
			name:           "program answers and hangs up - should deliver every byte",
			program:        func(tunnel net.Conn) { Accept(tunnel, programThat(t, func(c net.Conn) { _, _ = c.Write(large) })) },
			expectedOutput: large,
		},
		{
			name:           "program is down - should end the client's connection",
			program:        Refuse,
			expectedOutput: []byte{},
		},
		{
			name: "an earlier connection died while waiting - should use the next one",
			before: func(t *testing.T, tunnels string) {
				dead := dial(t, tunnels)
				require.NoError(t, Register(dead, testOwner))
				require.NoError(t, dead.Close())
			},
			program: func(tunnel net.Conn) {
				Accept(tunnel, programThat(t, func(c net.Conn) { _, _ = c.Write([]byte("hi")) }))
			},
			expectedOutput: []byte("hi"),
		},
		{
			name: "stranger on the tunnel port - should not get a client",
			before: func(t *testing.T, tunnels string) {
				stranger := dial(t, tunnels)
				_, err := stranger.Write([]byte("GET / HTTP/1.1\r\n\r\n"))
				require.NoError(t, err)
				output := make([]byte, 1)
				n, _ := stranger.Read(output)
				assert.Zero(t, n, "the bridge registered a stranger")
			},
			program: func(tunnel net.Conn) {
				Accept(tunnel, programThat(t, func(c net.Conn) { _, _ = c.Write([]byte("hi")) }))
			},
			expectedOutput: []byte("hi"),
		},
	}
	for _, tc := range tt {
		t.Run(tc.name, func(t *testing.T) {
			clients, tunnels := serve(t)
			if tc.before != nil {
				tc.before(t, tunnels)
			}
			tunnel := dial(t, tunnels)
			require.NoError(t, Register(tunnel, testOwner))
			go func() {
				if AwaitClient(tunnel) == nil {
					tc.program(tunnel)
				}
			}()
			output, err := io.ReadAll(dial(t, clients))
			require.NoError(t, err)
			assert.Equal(t, tc.expectedOutput, output)
		})
	}
}

const testOwner = "0123456789abcdef"

func TestServe_AnotherOwner(t *testing.T) {
	clients, tunnels := serve(t)
	other := strings.Repeat("f", OwnerLength)
	require.ErrorIs(t, Ping(dial(t, tunnels), other), ErrStranger)
	require.ErrorIs(t, Register(dial(t, tunnels), other), ErrStranger)

	mine := dial(t, tunnels)
	require.NoError(t, Register(mine, testOwner))
	dial(t, clients)
	require.NoError(t, AwaitClient(mine), "the client must reach the owner")
}

func TestPing(t *testing.T) {
	clients, tunnels := serve(t)
	for range maxIdle + 1 {
		conn := dial(t, tunnels)
		require.NoError(t, Ping(conn, testOwner))
		require.NoError(t, conn.Close())
	}
	tunnel := dial(t, tunnels)
	require.NoError(t, Register(tunnel, testOwner))
	dial(t, clients)
	require.NoError(t, AwaitClient(tunnel), "a ping must not take a place among the waiting connections")
}

func TestServe_QueueOfDeadConnections(t *testing.T) {
	clients, tunnels := serve(t)
	oldest := dial(t, tunnels)
	require.NoError(t, Register(oldest, testOwner))
	for range maxIdle - 1 {
		dead := dial(t, tunnels)
		require.NoError(t, Register(dead, testOwner))
		require.NoError(t, dead.Close())
	}
	tunnel := dial(t, tunnels)
	require.NoError(t, Register(tunnel, testOwner))
	require.ErrorIs(t, AwaitClient(oldest), io.EOF)
	dial(t, clients)
	require.NoError(t, AwaitClient(tunnel), "a full queue must drop the oldest connection, not the newest")
}

func TestServe_ClientHangsUp(t *testing.T) {
	clients, tunnels := serve(t)
	tunnel := dial(t, tunnels)
	require.NoError(t, Register(tunnel, testOwner))
	client := dial(t, clients)
	require.NoError(t, AwaitClient(tunnel))
	_, err := tunnel.Write([]byte{accepted})
	require.NoError(t, err)
	require.NoError(t, client.(*net.TCPConn).SetLinger(0))
	require.NoError(t, client.Close())

	_, err = tunnel.Write(make([]byte, 8<<20))
	require.NoError(t, err, "the tunnel must stay readable, a reset ends every other connection")
	require.NoError(t, tunnel.(*net.TCPConn).CloseWrite())
	_, err = io.ReadAll(tunnel)
	require.NoError(t, err)
}

func TestWriteSource(t *testing.T) {
	dir := t.TempDir()
	require.NoError(t, WriteSource(dir))
	cmd := exec.Command("go", "build", "-o", dir+"/a21-bridge", "./internal/bridge/image")
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	require.NoError(t, err, string(out))
	assert.FileExists(t, dir+"/Dockerfile")
}

func serve(t *testing.T) (clients, tunnels string) {
	c, u := listen(t), listen(t)
	go func() { _ = Serve(c, u, testOwner) }()
	return c.Addr().String(), u.Addr().String()
}

func listen(t *testing.T) net.Listener {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	t.Cleanup(func() { _ = l.Close() })
	return l
}

func dial(t *testing.T, address string) net.Conn {
	conn, err := net.Dial("tcp", address)
	require.NoError(t, err)
	require.NoError(t, conn.SetDeadline(time.Now().Add(20*time.Second)))
	t.Cleanup(func() { _ = conn.Close() })
	return conn
}

func programThat(t *testing.T, answer func(net.Conn)) net.Conn {
	l := listen(t)
	go func() {
		if conn, err := l.Accept(); err == nil {
			answer(conn)
			_ = conn.Close()
		}
	}()
	conn, err := net.Dial("tcp", l.Addr().String())
	if err != nil {
		panic(err)
	}
	return conn
}
