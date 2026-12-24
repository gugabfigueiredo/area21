// Package scan looks at parts of a lab the way an outsider does: it tries every TCP port and holds no key.
package scan

import (
	"context"
	"crypto/tls"
	"errors"
	"io"
	"net"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

const (
	// TargetsEnv names the variable that holds the targets as JSON.
	TargetsEnv = "A21_SCAN_TARGETS"
	// TargetLimit is the longest one target may take; ports not tried by then count as unanswered.
	TargetLimit = 20 * time.Second
	// DescribeLimit is the longest that looking at the open ports of one target may take on top.
	DescribeLimit = 10 * time.Second

	lastPort        = 65535
	workers         = 512
	patientLimit    = 128
	quickTimeout    = time.Second
	greetingTimeout = 4 * time.Second
	patientWait     = 3 * time.Second
	maxAnswer       = 4 << 10
	// WHY: Linux remembers a refused connection for 10 seconds, and a full table drops connections of the whole machine https://docs.kernel.org/networking/nf_conntrack-sysctl.html
	portsPerSecond = 24000
	pace           = 10 * time.Millisecond
)

// TLS says whether a port answered a TLS greeting in kind.
type TLS string

const (
	TLSYes     TLS = "yes"
	TLSNo      TLS = "no"
	TLSUnknown TLS = "unknown"
)

// Login says what a request without any key got.
type Login string

const (
	LoginAsked   Login = "yes"
	LoginNone    Login = "no"
	LoginUnknown Login = "unknown"
)

// Question is a request without any key that a port answers only to those who need none.
type Question struct {
	Method  string `json:"method"`
	Path    string `json:"path"`
	Body    string `json:"body,omitempty"`
	Refusal string `json:"refusal,omitempty"`
}

// Target is one address to try, with the questions for the ports it is known to have.
type Target struct {
	Name      string           `json:"name"`
	Address   string           `json:"address"`
	Questions map[int]Question `json:"questions,omitempty"`
}

// Port is one port that accepted a connection.
type Port struct {
	Number int   `json:"number"`
	TLS    TLS   `json:"tls"`
	Login  Login `json:"login"`
}

// Report is what an outsider sees of one target. Unanswered ports neither accepted nor refused.
type Report struct {
	Name       string `json:"name"`
	Open       []Port `json:"open"`
	Unanswered int    `json:"unanswered"`
}

// Scan tries every TCP port of every target, one target after another.
func Scan(ctx context.Context, targets []Target) []Report {
	reports := make([]Report, 0, len(targets))
	for _, target := range targets {
		reports = append(reports, scanTarget(ctx, target))
	}
	return reports
}

func scanTarget(ctx context.Context, target Target) Report {
	limited, cancel := context.WithTimeout(ctx, TargetLimit)
	defer cancel()

	ports := make([]int, lastPort)
	for i := range ports {
		ports[i] = i + 1
	}
	open, silent := tryPorts(limited, target.Address, ports, quickTimeout)
	if len(silent) > 0 && len(silent) <= patientLimit {
		var late []int
		late, silent = tryPorts(limited, target.Address, silent, patientWait)
		open = append(open, late...)
		slices.Sort(open)
	}

	report := Report{Name: target.Name, Open: make([]Port, len(open)), Unanswered: len(silent)}
	var wg sync.WaitGroup
	for i, port := range open {
		wg.Go(func() { report.Open[i] = describe(ctx, target, port) })
	}
	wg.Wait()
	return report
}

func tryPorts(ctx context.Context, address string, ports []int, timeout time.Duration) (open, silent []int) {
	queue := make(chan int)
	go feed(ctx, queue, ports)

	var mu sync.Mutex
	answered := make(map[int]bool, len(ports))
	var wg sync.WaitGroup
	for range min(workers, len(ports)) {
		wg.Go(func() {
			for port := range queue {
				accepted, known := try(ctx, address, port, timeout)
				if !known {
					continue
				}
				mu.Lock()
				answered[port] = true
				if accepted {
					open = append(open, port)
				}
				mu.Unlock()
			}
		})
	}
	wg.Wait()
	for _, port := range ports {
		if !answered[port] {
			silent = append(silent, port)
		}
	}
	slices.Sort(open)
	return open, silent
}

func feed(ctx context.Context, queue chan<- int, ports []int) {
	defer close(queue)
	ticker := time.NewTicker(pace)
	defer ticker.Stop()
	for batch := range slices.Chunk(ports, int(portsPerSecond*pace/time.Second)) {
		for _, port := range batch {
			select {
			case queue <- port:
			case <-ctx.Done():
				return
			}
		}
		select {
		case <-ticker.C:
		case <-ctx.Done():
			return
		}
	}
}

func try(ctx context.Context, address string, port int, timeout time.Duration) (accepted, known bool) {
	conn, err := dial(ctx, address, port, timeout)
	if err != nil {
		return false, errors.Is(err, syscall.ECONNREFUSED)
	}
	_ = conn.Close()
	return true, true
}

func dial(ctx context.Context, address string, port int, timeout time.Duration) (net.Conn, error) {
	dialer := net.Dialer{Timeout: timeout}
	return dialer.DialContext(ctx, "tcp", net.JoinHostPort(address, strconv.Itoa(port)))
}

func describe(ctx context.Context, target Target, port int) Port {
	ctx, cancel := context.WithTimeout(ctx, DescribeLimit)
	defer cancel()

	found := Port{Number: port, TLS: askTLS(ctx, target.Address, port), Login: LoginUnknown}
	if question, ok := target.Questions[port]; ok {
		found.Login = ask(ctx, target.Address, found, question)
	}
	return found
}

func askTLS(ctx context.Context, address string, port int) TLS {
	conn, err := dial(ctx, address, port, quickTimeout)
	if err != nil {
		return TLSUnknown
	}
	defer conn.Close()
	greeted, cancel := context.WithTimeout(ctx, greetingTimeout)
	defer cancel()
	heard := &recorder{Conn: conn}
	if err := tls.Client(heard, strangerTLS()).HandshakeContext(greeted); err == nil {
		return TLSYes
	}
	switch {
	case answersTLS(heard.first):
		return TLSYes
	case len(heard.first) > 0:
		return TLSNo
	case greeted.Err() == nil && answersHTTP(ctx, address, port):
		return TLSNo
	default:
		return TLSUnknown
	}
}

// WHY: a server that refuses this client still answers with a TLS alert or its own hello, and an echo sends back the client's https://www.rfc-editor.org/rfc/rfc8446#section-5.1
func answersTLS(first []byte) bool {
	const alert, handshake, major, serverHello = 21, 22, 3, 2
	if len(first) < 6 || first[1] != major {
		return false
	}
	return first[0] == alert || first[0] == handshake && first[5] == serverHello
}

type recorder struct {
	net.Conn
	first []byte
}

func (r *recorder) Read(b []byte) (int, error) {
	n, err := r.Conn.Read(b)
	if missing := 6 - len(r.first); missing > 0 {
		r.first = append(r.first, b[:min(n, missing)]...)
	}
	return n, err
}

// WHY: servers that speak TLS answer plain HTTP with 400, so that status proves nothing https://nginx.org/en/docs/http/ngx_http_ssl_module.html#errors
func answersHTTP(ctx context.Context, address string, port int) bool {
	resp, err := request(ctx, "http", address, port, Question{Method: http.MethodGet, Path: "/"})
	if err != nil {
		return false
	}
	defer resp.Body.Close()
	return resp.StatusCode != http.StatusBadRequest
}

// WHY: the question is whether a port encrypts, not whose certificate it shows, and an outsider cannot know the certificates of the parts.
func strangerTLS() *tls.Config {
	return &tls.Config{InsecureSkipVerify: true, MinVersion: tls.VersionTLS10}
}

func ask(ctx context.Context, address string, port Port, question Question) Login {
	scheme := "http"
	if port.TLS == TLSYes {
		scheme = "https"
	}
	resp, err := request(ctx, scheme, address, port.Number, question)
	if err != nil {
		return LoginUnknown
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, maxAnswer))
	switch {
	case resp.StatusCode/100 == 2:
		return LoginNone
	case resp.StatusCode == http.StatusUnauthorized, resp.StatusCode == http.StatusForbidden:
		return LoginAsked
	case question.Refusal != "" && strings.Contains(string(body), question.Refusal):
		return LoginAsked
	default:
		return LoginUnknown
	}
}

func request(ctx context.Context, scheme, address string, port int, question Question) (*http.Response, error) {
	url := scheme + "://" + net.JoinHostPort(address, strconv.Itoa(port)) + question.Path
	req, err := http.NewRequestWithContext(ctx, question.Method, url, strings.NewReader(question.Body))
	if err != nil {
		return nil, err
	}
	if question.Body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	client := http.Client{
		Transport:     &http.Transport{TLSClientConfig: strangerTLS(), DisableKeepAlives: true},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	return client.Do(req)
}
