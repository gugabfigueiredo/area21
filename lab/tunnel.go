package lab

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"slices"
	"sync"
	"time"

	"github.com/gugabfigueiredo/area21/internal/bridge"
)

const (
	idleTunnels     = 8
	programTimeout  = 5 * time.Second
	tunnelRetryWait = 200 * time.Millisecond
	tunnelPingEvery = 2 * time.Second
	stallsAllowed   = 1
	cutNoticedAfter = time.Second
)

type forwarder interface {
	Forward(ctx context.Context, svc string, remotePort int) (int, error)
	Close() error
}

// Outage is a time in which area21 could not carry connections between the lab and a program on this machine.
type Outage struct {
	From  time.Time
	To    time.Time
	Cause error

	cut bool
}

// Overlaps says whether the outage touched the given time; one without an end is still going on.
func (o Outage) Overlaps(from, to time.Time) bool {
	return !o.From.After(to) && (o.To.IsZero() || !o.To.Before(from))
}

// tunnel carries the connections a bridge pod accepts to a program on this machine.
type tunnel struct {
	service string
	program string
	owner   string
	open    func() forwarder
	ctx     context.Context
	cancel  context.CancelFunc
	workers sync.WaitGroup

	replacing sync.Mutex
	forward   forwarder

	mu      sync.Mutex
	port    int
	outages []Outage
	checks  <-chan struct{}
	refused error
	gone    chan struct{}
	ended   bool
}

func openTunnel(ctx context.Context, service, program, owner string, open func() forwarder) (*tunnel, error) {
	t := &tunnel{service: service, program: program, owner: owner, open: open, forward: open(), gone: make(chan struct{})}
	t.ctx, t.cancel = context.WithCancel(context.WithoutCancel(ctx))
	port, err := t.forward.Forward(ctx, service, bridge.TunnelPort)
	if err != nil {
		t.close()
		return nil, fmt.Errorf("reach the bridge: %w", err)
	}
	t.port = port
	first, err := t.connect(port, bridge.Register)
	if err != nil {
		t.close()
		return nil, fmt.Errorf("reach the bridge: %w", err)
	}
	t.workers.Go(func() { t.work(first) })
	for range idleTunnels - 1 {
		t.workers.Go(func() { t.work(nil) })
	}
	t.workers.Go(t.watch)
	return t, nil
}

func (t *tunnel) work(conn net.Conn) {
	for t.ctx.Err() == nil {
		if conn == nil {
			if conn = t.reconnect(); conn == nil {
				continue
			}
		}
		if err := bridge.AwaitClient(conn); err != nil {
			_ = conn.Close()
			conn = nil
			t.cut(err)
			t.pause(tunnelRetryWait)
			continue
		}
		client := conn
		t.workers.Go(func() { t.serve(client) })
		conn = nil
	}
	if conn != nil {
		_ = conn.Close()
	}
}

func (t *tunnel) serve(client net.Conn) {
	program, err := net.DialTimeout("tcp", t.program, programTimeout)
	if err != nil {
		t.mu.Lock()
		t.refused = err
		t.mu.Unlock()
		bridge.Refuse(client)
		return
	}
	stop := context.AfterFunc(t.ctx, func() { _ = program.Close() })
	defer stop()
	bridge.Accept(client, program)
}

func (t *tunnel) reconnect() net.Conn {
	port := t.currentPort()
	conn, err := t.connect(port, bridge.Register)
	if errors.Is(err, bridge.ErrStranger) {
		t.end()
		return nil
	}
	if err != nil {
		t.cut(err)
		t.replaceForward(port)
		return nil
	}
	t.restored()
	return conn
}

func (t *tunnel) watch() {
	var stalls int
	for t.pause(tunnelPingEvery); t.ctx.Err() == nil; t.pause(tunnelPingEvery) {
		port, asked := t.currentPort(), time.Now()
		err := t.ping(port)
		if err == nil {
			stalls = 0
			t.restored()
			continue
		}
		if errors.Is(err, bridge.ErrStranger) {
			t.end()
			return
		}
		if isTimeout(err) {
			t.lost(Outage{From: asked, Cause: err})
			if stalls++; stalls <= stallsAllowed {
				continue
			}
		} else {
			t.cut(err)
		}
		stalls = 0
		t.replaceForward(port)
	}
}

func (t *tunnel) end() {
	t.cut(bridge.ErrStranger)
	t.mu.Lock()
	defer t.mu.Unlock()
	if !t.ended {
		t.ended = true
		close(t.gone)
	}
	t.cancel()
}

func (t *tunnel) ping(port int) error {
	conn, err := t.connect(port, bridge.Ping)
	if err != nil {
		return err
	}
	return conn.Close()
}

// cut notes a connection that ended by itself; what it carried may have ended a moment earlier.
func (t *tunnel) cut(cause error) {
	t.lost(Outage{From: time.Now().Add(-cutNoticedAfter), Cause: cause, cut: true})
}

func (t *tunnel) lost(outage Outage) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.ctx.Err() != nil {
		return
	}
	if n := len(t.outages); n > 0 && t.outages[n-1].To.IsZero() {
		return
	}
	t.outages = append(t.outages, outage)
}

func (t *tunnel) restored() {
	t.mu.Lock()
	defer t.mu.Unlock()
	if n := len(t.outages); n > 0 && t.outages[n-1].To.IsZero() {
		t.outages[n-1].To = time.Now()
	}
}

func (t *tunnel) currentPort() int {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.port
}

func (t *tunnel) replaceForward(broken int) {
	t.replacing.Lock()
	defer t.replacing.Unlock()
	if t.ctx.Err() != nil || t.currentPort() != broken {
		return
	}
	_ = t.forward.Close()
	t.forward = t.open()
	port, err := t.forward.Forward(t.ctx, t.service, bridge.TunnelPort)
	if err != nil {
		t.pause(tunnelRetryWait)
		return
	}
	t.mu.Lock()
	t.port = port
	t.mu.Unlock()
}

func (t *tunnel) connect(port int, greet func(net.Conn, string) error) (net.Conn, error) {
	raw, err := net.DialTimeout("tcp", fmt.Sprintf("127.0.0.1:%d", port), programTimeout)
	if err != nil {
		return nil, err
	}
	conn := &tunnelConn{TCPConn: raw.(*net.TCPConn)}
	conn.stop = context.AfterFunc(t.ctx, func() { _ = raw.Close() })
	if err := greet(conn, t.owner); err != nil {
		_ = conn.Close()
		return nil, err
	}
	return conn, nil
}

func (t *tunnel) pause(d time.Duration) {
	select {
	case <-t.ctx.Done():
	case <-time.After(d):
	}
}

func (t *tunnel) close() {
	t.cancel()
	t.workers.Wait()
	_ = t.forward.Close()
}

func (t *tunnel) problems() ([]Outage, error) {
	asked := time.Now()
	if err := t.ping(t.currentPort()); isTimeout(err) {
		t.lost(Outage{From: asked, Cause: err})
	} else if err != nil {
		t.cut(err)
	}
	t.pause(tunnelRetryWait)
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.withChecks(slices.Clone(t.outages)), t.refused
}

// withChecks extends the outage that replaced the pod when the port-forward of the checks ended too, because nothing reopens that one.
func (t *tunnel) withChecks(outages []Outage) []Outage {
	select {
	case <-t.checks:
	default:
		return outages
	}
	if i := slices.IndexFunc(outages, func(o Outage) bool { return o.cut }); i >= 0 {
		outages[i].To = time.Time{}
	}
	return outages
}

type tunnelConn struct {
	*net.TCPConn
	stop func() bool
}

func (c *tunnelConn) Close() error {
	c.stop()
	return c.TCPConn.Close()
}

func isTimeout(err error) bool {
	var timeout net.Error
	return errors.As(err, &timeout) && timeout.Timeout()
}

func checkProgram(ctx context.Context, part OutsidePart) error {
	ctx, cancel := context.WithTimeout(ctx, programTimeout)
	defer cancel()
	if part.Health == "" {
		conn, err := new(net.Dialer).DialContext(ctx, "tcp", part.Local)
		if err != nil {
			return fmt.Errorf("nothing answers on %s, so start %s first: %w", part.Local, part.Name, err)
		}
		return conn.Close()
	}
	url := "http://" + part.Local + part.Health
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return err
	}
	resp, err := (&http.Client{Transport: &http.Transport{DisableKeepAlives: true}}).Do(req)
	if err != nil {
		return fmt.Errorf("%s is not healthy: %w", part.Name, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 400 {
		return fmt.Errorf("%s is not healthy: %s answered %s", part.Name, url, resp.Status)
	}
	return nil
}

// localLink holds the tunnel of a lab, which outlives the deployment that opens it.
type localLink struct {
	tunnel   *tunnel
	relay    string
	owner    string
	wholeLab bool
}

func (l *localLink) close() {
	if l != nil && l.tunnel != nil {
		l.tunnel.close()
	}
}

// LocalProblems says when area21 lost the connection between the lab and a program on this machine, and why the program last refused one.
func (e *Env) LocalProblems() (outages []Outage, refused error) {
	if e == nil || e.link == nil || e.link.tunnel == nil {
		return nil, nil
	}
	return e.link.tunnel.problems()
}
