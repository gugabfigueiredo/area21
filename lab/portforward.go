package lab

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
)

var portForwardLine = regexp.MustCompile(`Forwarding from 127\.0\.0\.1:(\d+) ->`)

const maxStderrCapture = 8 * 1024

type cmdFactory func(ctx context.Context, name string, args ...string) *exec.Cmd

// PortForwarder manages background kubectl port-forward processes for one namespace.
type PortForwarder struct {
	kc      string
	kubeCtx string
	ns      string
	makeCmd cmdFactory

	mu     sync.Mutex
	closed bool
	procs  []*pfProc
}

type pfProc struct {
	cmd    *exec.Cmd
	cancel context.CancelFunc
	done   chan struct{}
	port   int
}

// NewPortForwarder constructs a PortForwarder bound to an isolated kubeconfig and namespace.
func NewPortForwarder(kc, kubeCtx, ns string) *PortForwarder {
	return &PortForwarder{
		kc:      kc,
		kubeCtx: kubeCtx,
		ns:      ns,
		makeCmd: exec.CommandContext,
	}
}

// Forward starts a local ephemeral port-forward to a Service and returns the allocated local port.
// A name such as deployment/bitcoind reaches ports that only answer inside the pod.
func (p *PortForwarder) Forward(ctx context.Context, svc string, remotePort int) (int, error) {
	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		return 0, errors.New("port-forwarder is closed")
	}
	p.mu.Unlock()

	target := svc
	if !strings.Contains(target, "/") {
		target = "svc/" + svc
	}
	args := []string{"--kubeconfig", p.kc}
	if p.kubeCtx != "" {
		args = append(args, "--context", p.kubeCtx)
	}
	args = append(args, "-n", p.ns, "port-forward", target, fmt.Sprintf("0:%d", remotePort))

	procCtx, cancel := context.WithCancel(context.Background())
	cmd := p.makeCmd(procCtx, "kubectl", args...)
	cmd.Env = ScrubbedEnv()

	portCh := make(chan int, 1)
	stdoutW := newPortScanWriter(portCh)
	stderrW := newCappedWriter(maxStderrCapture)
	cmd.Stdout = stdoutW
	cmd.Stderr = stderrW

	if err := cmd.Start(); err != nil {
		cancel()
		return 0, fmt.Errorf("start port-forward %s:%d: %w", svc, remotePort, err)
	}

	done := make(chan struct{})
	var waitErr error
	go func() {
		waitErr = cmd.Wait()
		close(done)
	}()

	waitCtx, waitCancel := context.WithTimeout(ctx, 20*time.Second)
	defer waitCancel()

	select {
	case port := <-portCh:
		proc := &pfProc{cmd: cmd, cancel: cancel, done: done, port: port}
		p.mu.Lock()
		if p.closed {
			p.mu.Unlock()
			cancel()
			<-done
			return 0, errors.New("port-forwarder is closed")
		}
		p.procs = append(p.procs, proc)
		p.mu.Unlock()
		return port, nil
	case <-done:
		cancel()
		msg := strings.TrimSpace(stderrW.String())
		if msg == "" && waitErr != nil {
			msg = waitErr.Error()
		}
		if msg == "" {
			msg = "process exited before forwarding started"
		}
		return 0, fmt.Errorf("port-forward %s:%d: %s", svc, remotePort, msg)
	case <-waitCtx.Done():
		cancel()
		<-done
		return 0, fmt.Errorf("port-forward %s:%d timed out: %w", svc, remotePort, waitCtx.Err())
	}
}

func (p *PortForwarder) ended(port int) <-chan struct{} {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, proc := range p.procs {
		if proc.port == port {
			return proc.done
		}
	}
	return nil
}

// Close stops all active port-forward subprocesses and waits for them to exit.
func (p *PortForwarder) Close() error {
	p.mu.Lock()
	p.closed = true
	procs := p.procs
	p.procs = nil
	p.mu.Unlock()

	for _, proc := range procs {
		proc.cancel()
	}
	for _, proc := range procs {
		<-proc.done
	}
	return nil
}

type portScanWriter struct {
	mu     sync.Mutex
	buf    bytes.Buffer
	found  bool
	portCh chan<- int
}

func newPortScanWriter(portCh chan<- int) *portScanWriter {
	return &portScanWriter{portCh: portCh}
}

func (w *portScanWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.found {
		return len(p), nil
	}
	_, _ = w.buf.Write(p)
	for {
		line, err := w.buf.ReadString('\n')
		if err != nil {
			// WHY: keep incomplete trailing line buffered until newline arrives.
			w.buf.WriteString(line)
			break
		}
		if m := portForwardLine.FindStringSubmatch(line); len(m) == 2 {
			if port, convErr := strconv.Atoi(m[1]); convErr == nil {
				w.found = true
				w.buf.Reset()
				w.portCh <- port
				break
			}
		}
	}
	return len(p), nil
}

type cappedWriter struct {
	mu    sync.Mutex
	limit int
	buf   bytes.Buffer
}

func newCappedWriter(limit int) *cappedWriter {
	return &cappedWriter{limit: limit}
}

func (w *cappedWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	rem := w.limit - w.buf.Len()
	if rem > 0 {
		if len(p) > rem {
			_, _ = w.buf.Write(p[:rem])
		} else {
			_, _ = w.buf.Write(p)
		}
	}
	return len(p), nil
}

func (w *cappedWriter) String() string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.buf.String()
}

func (m *Manager) forwardHTTP(ctx context.Context, kc, ns, svc string, port int) (string, func(), error) {
	pf := NewPortForwarder(kc, m.opts.Context, ns)
	local, err := pf.Forward(ctx, svc, port)
	if err != nil {
		_ = pf.Close()
		return "", nil, err
	}
	return fmt.Sprintf("http://127.0.0.1:%d", local), func() { _ = pf.Close() }, nil
}
