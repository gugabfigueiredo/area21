package lab

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/fstest"
	"time"

	"github.com/gugabfigueiredo/area21/internal/bridge"
	"github.com/gugabfigueiredo/area21/versions"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestTunnel(t *testing.T) {
	program := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("hi")) }))
	defer program.Close()
	address := strings.TrimPrefix(program.URL, "http://")

	t.Run("many clients at once - should reach the program every time", func(t *testing.T) {
		fw := startBridge(t)
		tun, err := openTunnel(context.Background(), "local-relay", address, testOwner, func() forwarder { return fw })
		require.NoError(t, err)
		defer tun.close()
		var wg sync.WaitGroup
		for range 50 {
			wg.Go(func() {
				output, err := get(fw.clients)
				assert.NoError(t, err)
				assert.Equal(t, "hi", output)
			})
		}
		wg.Wait()
		outages, refused := tun.problems()
		assert.Empty(t, outages)
		assert.NoError(t, refused)
	})

	t.Run("program stops - should end the client and remember the refusal", func(t *testing.T) {
		fw := startBridge(t)
		gone := listenOnce(t)
		tun, err := openTunnel(context.Background(), "local-relay", gone, testOwner, func() forwarder { return fw })
		require.NoError(t, err)
		defer tun.close()
		_, err = get(fw.clients)
		require.Error(t, err)
		outages, refused := tun.problems()
		assert.Empty(t, outages)
		assert.ErrorContains(t, refused, "connection refused")
	})

	t.Run("port-forward dies - should open another and remember the loss", func(t *testing.T) {
		fw := startBridge(t)
		tun, err := openTunnel(context.Background(), "local-relay", address, testOwner, func() forwarder { return fw })
		require.NoError(t, err)
		defer tun.close()
		dropped := time.Now()
		fw.drop()
		outages, _ := tun.problems()
		require.NotEmpty(t, outages)
		assert.True(t, outages[0].Overlaps(dropped, dropped))
		require.Eventually(t, func() bool {
			output, err := get(fw.clients)
			return err == nil && output == "hi"
		}, 10*time.Second, 50*time.Millisecond)
		later := time.Now()
		outages, _ = tun.problems()
		for _, outage := range outages {
			assert.False(t, outage.To.IsZero())
			assert.True(t, outage.To.Before(later.Add(time.Second)))
		}
	})

	t.Run("bridge restarts behind a living port-forward - should remember the loss", func(t *testing.T) {
		fw := startBridge(t)
		tun, err := openTunnel(context.Background(), "local-relay", address, testOwner, func() forwarder { return fw })
		require.NoError(t, err)
		defer tun.close()
		cut := time.Now()
		fw.cut()
		outages, _ := tun.problems()
		require.NotEmpty(t, outages)
		assert.True(t, outages[0].Overlaps(cut, cut))
		assert.Equal(t, int32(1), fw.opened.Load())
	})

	for _, tc := range []struct {
		name           string
		bridgeCut      bool
		checksEnd      bool
		expectedOutput bool
	}{
		{name: "pod replaced, so the checks lost their port-forward too - should excuse later checks", bridgeCut: true, checksEnd: true, expectedOutput: true},
		{name: "bridge came back and the checks kept their port-forward - should judge later checks", bridgeCut: true},
		{name: "only the checks lost their port-forward - should not excuse the relay", checksEnd: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fw := startBridge(t)
			tun, err := openTunnel(context.Background(), "local-relay", address, testOwner, func() forwarder { return fw })
			require.NoError(t, err)
			defer tun.close()
			checks := make(chan struct{})
			tun.checks = checks
			if tc.bridgeCut {
				fw.cut()
				require.Eventually(t, func() bool {
					tun.mu.Lock()
					defer tun.mu.Unlock()
					return len(tun.outages) > 0 && !tun.outages[len(tun.outages)-1].To.IsZero()
				}, 5*time.Second, 5*time.Millisecond)
			}
			if tc.checksEnd {
				close(checks)
			}
			time.Sleep(300 * time.Millisecond)
			later := time.Now()
			outages, _ := tun.problems()
			assert.Equal(t, tc.expectedOutput, slices.ContainsFunc(outages, func(o Outage) bool { return o.Overlaps(later, later) }))
		})
	}

	t.Run("port-forward stalls without ending - should replace it", func(t *testing.T) {
		stalled, healthy := startBridge(t), startBridge(t)
		healthy.tunnels = stalled.tunnels
		var opened atomic.Int32
		tun, err := openTunnel(context.Background(), "local-relay", address, testOwner, func() forwarder {
			if opened.Add(1) == 1 {
				return stalled
			}
			return healthy
		})
		require.NoError(t, err)
		defer tun.close()
		require.Eventually(t, func() bool {
			stalled.mu.Lock()
			defer stalled.mu.Unlock()
			return len(stalled.conns) >= 2*idleTunnels
		}, 5*time.Second, 5*time.Millisecond)
		before := time.Now()
		stalled.stalled.Store(true)
		require.Eventually(t, func() bool { return healthy.opened.Load() == 1 }, 25*time.Second, 100*time.Millisecond)
		assert.True(t, stalled.closed.Load())
		assert.Greater(t, time.Since(before), 10*time.Second, "one slow answer must not cut every connection")
		output, err := get(stalled.clients)
		require.NoError(t, err)
		assert.Equal(t, "hi", output)
		outages, _ := tun.problems()
		require.NotEmpty(t, outages)
		assert.False(t, outages[0].From.Before(before), "a stall must not excuse what failed before it")
	})

	t.Run("closed during a long connection - should end it", func(t *testing.T) {
		held := make(chan net.Conn, 1)
		l, err := net.Listen("tcp", "127.0.0.1:0")
		require.NoError(t, err)
		defer l.Close()
		go func() {
			if conn, err := l.Accept(); err == nil {
				held <- conn
			}
		}()
		fw := startBridge(t)
		tun, err := openTunnel(context.Background(), "local-relay", l.Addr().String(), testOwner, func() forwarder { return fw })
		require.NoError(t, err)
		client, err := net.Dial("tcp", fw.clients)
		require.NoError(t, err)
		defer client.Close()
		conn := <-held
		defer conn.Close()
		start := time.Now()
		tun.close()
		assert.Less(t, time.Since(start), 5*time.Second)
		assert.True(t, fw.closed.Load())
	})

	t.Run("bridge cannot be reached - should fail and close the port-forward", func(t *testing.T) {
		fw := &forwarderStub{err: errors.New("no pod")}
		_, err := openTunnel(context.Background(), "local-relay", address, testOwner, func() forwarder { return fw })
		require.EqualError(t, err, "reach the bridge: no pod")
		assert.True(t, fw.closed.Load())
	})
}

func TestTunnel_WithChecks(t *testing.T) {
	at := func(second int) time.Time { return time.Date(2026, 12, 23, 12, 0, second, 0, time.UTC) }
	ended := make(chan struct{})
	close(ended)
	stall := Outage{From: at(1), To: at(2)}
	cut := Outage{From: at(3), To: at(4), cut: true}
	endless := Outage{From: at(3), cut: true}
	tt := []struct {
		name           string
		checks         chan struct{}
		input          []Outage
		expectedOutput []Outage
	}{
		{name: "checks still have their port-forward - should change nothing", checks: make(chan struct{}), input: []Outage{stall, cut}, expectedOutput: []Outage{stall, cut}},
		{name: "relay stalled the lab and broke the checks' port-forward - should not excuse it for longer", checks: ended, input: []Outage{stall}, expectedOutput: []Outage{stall}},
		{name: "bridge was cut off after a stall - should extend the cut only", checks: ended, input: []Outage{stall, cut}, expectedOutput: []Outage{stall, endless}},
	}
	for _, tc := range tt {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.expectedOutput, (&tunnel{checks: tc.checks}).withChecks(tc.input))
		})
	}
}

func TestOutage_Overlaps(t *testing.T) {
	at := func(second int) time.Time { return time.Date(2026, 12, 23, 12, 0, second, 0, time.UTC) }
	tt := []struct {
		name           string
		outage         Outage
		expectedOutput bool
	}{
		{name: "over before the check - should not touch it", outage: Outage{From: at(1), To: at(9)}},
		{name: "began after the check - should not touch it", outage: Outage{From: at(21)}},
		{name: "ended during the check - should touch it", outage: Outage{From: at(1), To: at(11)}, expectedOutput: true},
		{name: "began during the check - should touch it", outage: Outage{From: at(19), To: at(30)}, expectedOutput: true},
		{name: "still going on - should touch it", outage: Outage{From: at(1)}, expectedOutput: true},
	}
	for _, tc := range tt {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.expectedOutput, tc.outage.Overlaps(at(10), at(20)))
		})
	}
}

func TestCheckProgram(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/up" {
			w.WriteHeader(http.StatusServiceUnavailable)
		}
	}))
	defer srv.Close()
	address := strings.TrimPrefix(srv.URL, "http://")
	gone := listenOnce(t)
	tt := []struct {
		name          string
		part          OutsidePart
		expectedError string
	}{
		{name: "port answers - should accept", part: OutsidePart{Name: "r", Local: address}},
		{name: "health answers - should accept", part: OutsidePart{Name: "r", Local: address, Health: "/up"}},
		{name: "health reports a problem - should refuse", part: OutsidePart{Name: "r", Local: address, Health: "/down"}, expectedError: "r is not healthy: http://" + address + "/down answered 503 Service Unavailable"},
		{name: "nothing listens - should ask to start it", part: OutsidePart{Name: "r", Local: gone}, expectedError: "nothing answers on " + gone + ", so start r first: dial tcp " + gone + ": connect: connection refused"},
		{name: "nothing listens for the health check - should refuse", part: OutsidePart{Name: "r", Local: gone, Health: "/up"}, expectedError: `r is not healthy: Get "http://` + gone + `/up": dial tcp ` + gone + ": connect: connection refused"},
	}
	for _, tc := range tt {
		t.Run(tc.name, func(t *testing.T) {
			err := checkProgram(context.Background(), tc.part)
			if tc.expectedError != "" {
				require.EqualError(t, err, tc.expectedError)
			} else {
				require.NoError(t, err)
			}
		})
	}
}

func TestManager_PrepareOutsideParts_Local(t *testing.T) {
	useTempCache(t)
	kc := filepath.Join(t.TempDir(), "kc.yaml")
	require.NoError(t, os.WriteFile(kc, []byte("current-context: k3d-area21\n"), 0o600))
	srv := httptest.NewServer(http.NotFoundHandler())
	defer srv.Close()
	host, port, err := net.SplitHostPort(strings.TrimPrefix(srv.URL, "http://"))
	require.NoError(t, err)
	part := OutsidePart{Name: "local-relay", Role: RoleRelay, Local: net.JoinHostPort(host, port)}
	input := UpOptions{Parts: Parts{{Name: part.Name, Role: RoleRelay, Outside: &part}}}

	runner := &bridgeBuildRunner{}
	output, err := NewManager(runner, Options{}).prepareOutsideParts(context.Background(), kc, input)
	require.NoError(t, err)
	assert.True(t, runner.sourceComplete)
	assert.NoDirExists(t, runner.dir)
	assert.Equal(t, map[string]versions.Component{"local-relay": {Repository: host, Tag: port}}, output.Manifest.Components)
	assert.Equal(t, versions.Component{Repository: "area21/bridge", Tag: "0123456789abcdef"}, output.Parts[0].Outside.bridge)

	_, err = NewManager(&bridgeBuildRunner{err: errors.New("refused")}, Options{}).prepareOutsideParts(context.Background(), kc, input)
	require.EqualError(t, err, "prepare local-relay: the lab itself failed: bridge: build image: refused")
	require.ErrorIs(t, err, ErrLabFault)
}

func TestManager_PrepareOutsideParts_LocalIsDown(t *testing.T) {
	kc := filepath.Join(t.TempDir(), "kc.yaml")
	require.NoError(t, os.WriteFile(kc, []byte("current-context: k3d-area21\n"), 0o600))
	gone := listenOnce(t)
	part := OutsidePart{Name: "local-relay", Role: RoleRelay, Local: gone}
	runner := &scriptedRunner{}
	_, err := NewManager(runner, Options{}).prepareOutsideParts(context.Background(), kc, UpOptions{Parts: Parts{{Name: part.Name, Role: RoleRelay, Outside: &part}}})
	require.EqualError(t, err, "prepare local-relay: nothing answers on "+gone+", so start local-relay first: dial tcp "+gone+": connect: connection refused")
	assert.Empty(t, runner.calls)
}

func TestManager_Up_LocalDeployFails(t *testing.T) {
	useTempCache(t)
	kc := filepath.Join(t.TempDir(), "kc.yaml")
	require.NoError(t, os.WriteFile(kc, []byte("current-context: k3d-area21\n"), 0o600))
	srv := httptest.NewServer(http.NotFoundHandler())
	defer srv.Close()
	parts, err := NewParts("bitcoind", "cln", "lnd", "local:"+strings.TrimPrefix(srv.URL, "http://"), "zap")
	require.NoError(t, err)
	manifest := versions.Manifest{Components: map[string]versions.Component{"coredns": {Repository: "coredns/coredns", Tag: "1"}}}
	for _, name := range PartNames() {
		manifest.Components[name] = versions.Component{Repository: "me/" + name, Tag: "1"}
	}
	var fw *forwarderStub
	runner := &localUpRunner{execRunnerStub: execRunnerStub{replies: lightningReplies, overrides: map[string]string{readInvoiceMacaroon: "\x03"}, failOn: "helm zap"}}
	m := NewManager(runner, Options{Kubeconfig: kc})
	m.forwarder = func(string, string) forwarder {
		fw = startBridgeOf(t, runner.owner)
		return fw
	}
	_, err = m.Up(context.Background(), UpOptions{RunID: "demo", Parts: parts, Manifest: manifest, ChartsFS: fstest.MapFS{}, KeepOnFailure: true})
	require.ErrorContains(t, err, "helm install zap (its image comes from `a21 zap build`): refused")
	assert.True(t, fw.closed.Load())
}

const testOwner = "0123456789abcdef"

func TestTunnel_BridgeOfAnotherOwner(t *testing.T) {
	first, second := startBridge(t), startBridgeOf(t, "another-a21-cmd1")
	current := first
	tun, err := openTunnel(context.Background(), "local-relay", "127.0.0.1:9", testOwner, func() forwarder { return current })
	require.NoError(t, err)
	defer tun.close()
	select {
	case <-tun.gone:
		t.Fatal("ended while its own bridge runs")
	case <-time.After(100 * time.Millisecond):
	}
	tun.replacing.Lock()
	current = second
	tun.replacing.Unlock()
	first.cut()
	first.closed.Store(true)
	tun.replaceForward(tun.currentPort())
	select {
	case <-tun.gone:
	case <-time.After(10 * time.Second):
		t.Fatal("kept offering its program to the bridge of another command")
	}
}

func TestManager_InstallRelay_Local(t *testing.T) {
	part := OutsidePart{Name: "local-relay", Role: RoleRelay, Local: "127.0.0.1:9", Metrics: "/m", owner: testOwner, bridge: versions.Component{Repository: "area21/bridge", Tag: "1"}}
	opts := UpOptions{
		Relay: "local-relay", ChartsFS: fstest.MapFS{},
		Parts:    Parts{{Name: "local-relay", Role: RoleRelay, Outside: &part}},
		Manifest: versions.Manifest{Components: map[string]versions.Component{"local-relay": {Repository: "127.0.0.1", Tag: "9"}}},
	}
	install := func(ctx context.Context, runner Runner, fw forwarder) (*localLink, error) {
		m := NewManager(runner, Options{})
		m.forwarder = func(string, string) forwarder { return fw }
		opts.link = &localLink{owner: testOwner}
		return opts.link, m.installRelay(ctx, "/tmp/kc.yaml", "a21-demo", "demo", labCharts{root: "/charts"}, "local-relay", opts)
	}

	t.Run("bridge comes up - should run its image and connect", func(t *testing.T) {
		runner := &scriptedRunner{}
		link, err := install(context.Background(), runner, startBridge(t))
		require.NoError(t, err)
		require.NotNil(t, link.tunnel)
		link.close()
		assert.Contains(t, runner.calls[0], "image.repository=area21/bridge --set-string image.tag=1")
		assert.Contains(t, runner.calls[0], `--set-json outside={"env":{"A21_BRIDGE_OWNER":"0123456789abcdef"},"metrics":"/m","name":"local-relay","port":7777,"tunnel":7070}`)
	})
	t.Run("bridge does not come up - should blame the lab, not the relay", func(t *testing.T) {
		_, err := install(context.Background(), &rolloutRunnerStub{pods: `{"items":[{"status":{"containerStatuses":[{"restartCount":1}]}}]}`, helmErr: errors.New("timed out")}, startBridge(t))
		require.EqualError(t, err, "start local-relay: the lab itself failed: bridge to 127.0.0.1:9: timed out")
	})
	t.Run("bridge cannot be reached - should blame the lab, not the relay", func(t *testing.T) {
		link, err := install(context.Background(), &scriptedRunner{}, &forwarderStub{err: errors.New("no pod")})
		require.EqualError(t, err, "start local-relay: the lab itself failed: bridge to 127.0.0.1:9: reach the bridge: no pod")
		link.close()
	})
}

func TestManager_Up_LocalIsNotPersistent(t *testing.T) {
	kc := filepath.Join(t.TempDir(), "kc.yaml")
	require.NoError(t, os.WriteFile(kc, []byte("current-context: k3d-area21\n"), 0o600))
	runner := &scriptedRunner{}
	parts, err := NewParts("local:9")
	require.NoError(t, err)
	_, err = NewManager(runner, Options{Kubeconfig: kc}).Up(context.Background(), UpOptions{Parts: parts, Persistent: true})
	require.EqualError(t, err, "invalid part: local-relay runs on this machine, so its lab cannot be persistent")
	assert.Empty(t, runner.calls)
}

func get(address string) (string, error) {
	client := http.Client{Timeout: 5 * time.Second, Transport: &http.Transport{DisableKeepAlives: true}}
	resp, err := client.Get("http://" + address)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(resp.Body)
	return string(raw), err
}

func listenOnce(t *testing.T) string {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	require.NoError(t, l.Close())
	return l.Addr().String()
}

type forwarderStub struct {
	err     error
	clients string
	tunnels string

	mu    sync.Mutex
	proxy net.Listener
	conns []net.Conn

	opened  atomic.Int32
	closed  atomic.Bool
	stalled atomic.Bool
}

func startBridge(t *testing.T) *forwarderStub { return startBridgeOf(t, testOwner) }

func startBridgeOf(t *testing.T, owner string) *forwarderStub {
	clients, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	tunnels, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	go func() { _ = bridge.Serve(clients, tunnels, owner) }()
	fw := &forwarderStub{clients: clients.Addr().String(), tunnels: tunnels.Addr().String()}
	t.Cleanup(func() { _, _, _ = clients.Close(), tunnels.Close(), fw.Close() })
	return fw
}

func (f *forwarderStub) Forward(_ context.Context, svc string, _ int) (int, error) {
	f.opened.Add(1)
	if svc != "local-relay" {
		return 0, fmt.Errorf("no service %s", svc)
	}
	if f.err != nil {
		return 0, f.err
	}
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return 0, err
	}
	f.mu.Lock()
	f.proxy = l
	f.mu.Unlock()
	go func() {
		for {
			local, err := l.Accept()
			if err != nil {
				return
			}
			if f.stalled.Load() {
				f.mu.Lock()
				f.conns = append(f.conns, local)
				f.mu.Unlock()
				continue
			}
			remote, err := net.Dial("tcp", f.tunnels)
			if err != nil {
				_ = local.Close()
				continue
			}
			f.mu.Lock()
			f.conns = append(f.conns, local, remote)
			f.mu.Unlock()
			go bridge.Splice(local, remote)
		}
	}()
	_, port, _ := net.SplitHostPort(l.Addr().String())
	return strconv.Atoi(port)
}

func (f *forwarderStub) drop() {
	f.mu.Lock()
	if f.proxy != nil {
		_ = f.proxy.Close()
	}
	f.mu.Unlock()
	f.cut()
}

func (f *forwarderStub) cut() {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, conn := range f.conns {
		_ = conn.Close()
	}
	f.conns = nil
}

func (f *forwarderStub) Close() error {
	f.drop()
	f.closed.Store(true)
	return nil
}

type localUpRunner struct {
	owner string
	execRunnerStub
	build bridgeBuildRunner
}

func (r *localUpRunner) Run(ctx context.Context, name string, args ...string) ([]byte, error) {
	if _, after, ok := strings.Cut(strings.Join(args, " "), `"A21_BRIDGE_OWNER":"`); ok {
		r.owner = after[:bridge.OwnerLength]
	}
	if name == "env" || name == "docker" || name == "k3d" {
		return r.build.Run(ctx, name, args...)
	}
	return r.execRunnerStub.Run(ctx, name, args...)
}

type bridgeBuildRunner struct {
	Runner
	err            error
	image          string
	dir            string
	sourceComplete bool
}

func (r *bridgeBuildRunner) Run(_ context.Context, name string, args ...string) ([]byte, error) {
	switch {
	case name == "env":
		r.dir = args[len(args)-1]
		_, dockerfile := os.Stat(filepath.Join(r.dir, "Dockerfile"))
		_, module := os.Stat(filepath.Join(r.dir, "go.mod"))
		r.sourceComplete = dockerfile == nil && module == nil
		return []byte(relayImageID), r.err
	case name == "docker" && args[0] == "image":
		return []byte(`[{"Id":"` + relayImageID + `"}]`), nil
	case name == "k3d" && args[0] == "node":
		return []byte(twoNodes), nil
	case name == "docker" && args[0] == "exec":
		return []byte("docker.io/" + cmp.Or(r.image, "area21/bridge") + ":0123456789abcdef"), nil
	}
	return nil, nil
}
