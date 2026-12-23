package bridge

import (
	"errors"
	"io"
	"net"
	"time"
)

const (
	// ClientPort is where the bridge pod answers in place of the program.
	ClientPort = 7777
	// TunnelPort is where the machine that runs the program connects.
	TunnelPort = 7070

	// OwnerEnv names the variable that tells the bridge which a21 command it belongs to.
	OwnerEnv = "A21_BRIDGE_OWNER"
	// OwnerLength is the number of characters in an owner.
	OwnerLength = 16

	hello      = "a21-bridge/2 "
	ping       = "a21-bridge/? "
	stranger   = 'x'
	registered = 'r'
	wanted     = 'w'
	accepted   = 'a'
	refused    = 'n'

	helloTimeout  = 5 * time.Second
	answerTimeout = 10 * time.Second
	waitForTunnel = 10 * time.Second
	linger        = 10 * time.Second
	maxIdle       = 64
)

// ErrStranger reports a bridge that belongs to another a21 command.
var ErrStranger = errors.New("the bridge belongs to another a21 command")

// Serve hands every client connection to a waiting tunnel connection of owner until a listener closes.
func Serve(clients, tunnels net.Listener, owner string) error {
	idle := make(chan net.Conn, maxIdle)
	failed := make(chan error, 2)
	go func() { failed <- acceptAll(tunnels, func(c net.Conn) { register(c, idle, owner) }) }()
	go func() { failed <- acceptAll(clients, func(c net.Conn) { serveClient(c, idle) }) }()
	return <-failed
}

func acceptAll(l net.Listener, handle func(net.Conn)) error {
	for {
		conn, err := l.Accept()
		if err != nil {
			return err
		}
		go handle(conn)
	}
}

func register(tunnel net.Conn, idle chan net.Conn, owner string) {
	_ = tunnel.SetDeadline(time.Now().Add(helloTimeout))
	greeting := make([]byte, len(hello)+OwnerLength)
	if _, err := io.ReadFull(tunnel, greeting); err != nil {
		_ = tunnel.Close()
		return
	}
	kind, from := string(greeting[:len(hello)]), string(greeting[len(hello):])
	if kind != hello && kind != ping {
		_ = tunnel.Close()
		return
	}
	if from != owner {
		_, _ = tunnel.Write([]byte{stranger})
		closeGently(tunnel)
		return
	}
	if _, err := tunnel.Write([]byte{registered}); err != nil {
		_ = tunnel.Close()
		return
	}
	if kind == ping {
		closeGently(tunnel)
		return
	}
	_ = tunnel.SetDeadline(time.Time{})
	for {
		select {
		case idle <- tunnel:
			return
		default:
		}
		select {
		case oldest := <-idle:
			_ = oldest.Close()
		default:
		}
	}
}

func serveClient(client net.Conn, idle <-chan net.Conn) {
	giveUp := time.After(waitForTunnel)
	for {
		select {
		case tunnel := <-idle:
			switch ask(tunnel) {
			case accepted:
				Splice(client, tunnel)
				return
			case refused:
				_ = tunnel.Close()
				closeGently(client)
				return
			}
			_ = tunnel.Close()
		case <-giveUp:
			closeGently(client)
			return
		}
	}
}

func ask(tunnel net.Conn) byte {
	_ = tunnel.SetDeadline(time.Now().Add(answerTimeout))
	if _, err := tunnel.Write([]byte{wanted}); err != nil {
		return 0
	}
	answer, err := readByte(tunnel)
	if err != nil {
		return 0
	}
	_ = tunnel.SetDeadline(time.Time{})
	return answer
}

// Register announces a tunnel connection to the bridge and waits until the bridge has it.
func Register(tunnel net.Conn, owner string) error { return greet(tunnel, hello+owner) }

// Ping asks the bridge for an answer without offering it the connection.
func Ping(tunnel net.Conn, owner string) error { return greet(tunnel, ping+owner) }

func greet(tunnel net.Conn, greeting string) error {
	_ = tunnel.SetDeadline(time.Now().Add(helloTimeout))
	if _, err := io.WriteString(tunnel, greeting); err != nil {
		return err
	}
	answer, err := readByte(tunnel)
	if err != nil {
		return err
	}
	if answer == stranger {
		return ErrStranger
	}
	return tunnel.SetDeadline(time.Time{})
}

// AwaitClient blocks until the bridge has a client for this tunnel connection.
func AwaitClient(tunnel net.Conn) error {
	_, err := readByte(tunnel)
	return err
}

// Accept joins the waiting client to the program.
func Accept(tunnel, program net.Conn) {
	if _, err := tunnel.Write([]byte{accepted}); err != nil {
		_ = tunnel.Close()
		_ = program.Close()
		return
	}
	Splice(tunnel, program)
}

// Refuse tells the bridge that the program did not answer.
func Refuse(tunnel net.Conn) {
	_, _ = tunnel.Write([]byte{refused})
	closeGently(tunnel)
}

// Splice copies both ways until one side is done and the other had time to finish, then closes them.
func Splice(a, b net.Conn) {
	done := make(chan struct{}, 2)
	pump := func(dst, src net.Conn) {
		if _, err := io.Copy(dst, src); err != nil {
			_ = src.SetReadDeadline(time.Now().Add(linger))
			_, _ = io.Copy(io.Discard, src)
		}
		closeWrite(dst)
		done <- struct{}{}
	}
	go pump(a, b)
	go pump(b, a)
	<-done
	deadline := time.Now().Add(linger)
	_ = a.SetDeadline(deadline)
	_ = b.SetDeadline(deadline)
	<-done
	_ = a.Close()
	_ = b.Close()
}

// WHY: closing with unread bytes sends a reset, and kubectl port-forward ends for every connection on an error https://github.com/kubernetes/kubernetes/pull/103526
func closeGently(conn net.Conn) {
	closeWrite(conn)
	_ = conn.SetReadDeadline(time.Now().Add(time.Second))
	_, _ = io.Copy(io.Discard, conn)
	_ = conn.Close()
}

func closeWrite(conn net.Conn) {
	if half, ok := conn.(interface{ CloseWrite() error }); ok {
		_ = half.CloseWrite()
	}
}

func readByte(conn net.Conn) (byte, error) {
	var b [1]byte
	_, err := io.ReadFull(conn, b[:])
	return b[0], err
}
