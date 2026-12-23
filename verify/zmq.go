package verify

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"io"
	"net"
	"slices"
	"strings"
	"time"
)

const (
	zmtpFlagMore    = 0x01
	zmtpFlagLong    = 0x02
	zmtpFlagCommand = 0x04
	maxZMTPFrameLen = 8 << 20
)

type zmqSubConn struct {
	conn net.Conn
}

func dialZMQSub(ctx context.Context, rawAddr, topic string) (*zmqSubConn, error) {
	addr := strings.TrimPrefix(rawAddr, "tcp://")
	dialer := net.Dialer{Timeout: 5 * time.Second}
	conn, err := dialer.DialContext(ctx, "tcp", addr)
	if err != nil {
		return nil, fmt.Errorf("dial zmq %s: %w", addr, err)
	}
	if err := zmtpHandshakeAndSub(conn, topic); err != nil {
		_ = conn.Close()
		return nil, fmt.Errorf("zmq %s handshake: %w", addr, err)
	}
	return &zmqSubConn{conn: conn}, nil
}

func (z *zmqSubConn) Close() error {
	if z == nil || z.conn == nil {
		return nil
	}
	return z.conn.Close()
}

func (z *zmqSubConn) ReadMultipart(deadline time.Time) ([][]byte, error) {
	if err := z.conn.SetReadDeadline(deadline); err != nil {
		return nil, err
	}
	var parts [][]byte
	for {
		flags, payload, err := readZMTPFrame(z.conn)
		if err != nil {
			return nil, err
		}
		if flags&zmtpFlagCommand != 0 {
			continue
		}
		parts = append(parts, payload)
		if flags&zmtpFlagMore == 0 {
			return parts, nil
		}
	}
}

func zmtpHandshakeAndSub(conn net.Conn, topic string) error {
	if err := conn.SetDeadline(time.Now().Add(5 * time.Second)); err != nil {
		return err
	}
	var greeting [64]byte
	greeting[0] = 0xFF
	greeting[9] = 0x7F
	greeting[10] = 0x03
	greeting[11] = 0x00
	copy(greeting[12:], "NULL")
	if _, err := conn.Write(greeting[:]); err != nil {
		return fmt.Errorf("write greeting: %w", err)
	}

	var peerGreeting [64]byte
	if _, err := io.ReadFull(conn, peerGreeting[:]); err != nil {
		return fmt.Errorf("read greeting: %w", err)
	}
	if peerGreeting[0] != 0xFF || peerGreeting[9] != 0x7F {
		return fmt.Errorf("invalid zmtp greeting signature")
	}

	readyPayload := buildZMTPReady("SUB")
	if err := writeZMTPFrame(conn, zmtpFlagCommand, readyPayload); err != nil {
		return fmt.Errorf("write READY: %w", err)
	}

	flags, _, err := readZMTPFrame(conn)
	if err != nil {
		return fmt.Errorf("read peer READY: %w", err)
	}
	if flags&zmtpFlagCommand == 0 {
		return fmt.Errorf("expected peer READY command frame, got flags=0x%02x", flags)
	}

	subPayload := make([]byte, 1+len(topic))
	subPayload[0] = 0x01
	copy(subPayload[1:], topic)
	if err := writeZMTPFrame(conn, 0x00, subPayload); err != nil {
		return fmt.Errorf("write subscribe %q: %w", topic, err)
	}
	return conn.SetDeadline(time.Time{})
}

func buildZMTPReady(socketType string) []byte {
	const propName = "Socket-Type"
	out := make([]byte, 0, 1+5+1+len(propName)+4+len(socketType))
	out = append(out, byte(len("READY")))
	out = append(out, "READY"...)
	out = append(out, byte(len(propName)))
	out = append(out, propName...)
	var lenBuf [4]byte
	binary.BigEndian.PutUint32(lenBuf[:], uint32(len(socketType)))
	out = append(out, lenBuf[:]...)
	out = append(out, socketType...)
	return out
}

func writeZMTPFrame(w io.Writer, flags byte, payload []byte) error {
	if len(payload) <= 255 {
		hdr := [2]byte{flags, byte(len(payload))}
		if _, err := w.Write(hdr[:]); err != nil {
			return err
		}
	} else {
		var hdr [9]byte
		hdr[0] = flags | zmtpFlagLong
		binary.BigEndian.PutUint64(hdr[1:], uint64(len(payload)))
		if _, err := w.Write(hdr[:]); err != nil {
			return err
		}
	}
	_, err := w.Write(payload)
	return err
}

func readZMTPFrame(r io.Reader) (byte, []byte, error) {
	var flagBuf [1]byte
	if _, err := io.ReadFull(r, flagBuf[:]); err != nil {
		return 0, nil, err
	}
	flags := flagBuf[0]
	var length uint64
	if flags&zmtpFlagLong != 0 {
		var lenBuf [8]byte
		if _, err := io.ReadFull(r, lenBuf[:]); err != nil {
			return 0, nil, err
		}
		length = binary.BigEndian.Uint64(lenBuf[:])
	} else {
		var lenBuf [1]byte
		if _, err := io.ReadFull(r, lenBuf[:]); err != nil {
			return 0, nil, err
		}
		length = uint64(lenBuf[0])
	}
	if length > maxZMTPFrameLen {
		return 0, nil, fmt.Errorf("zmtp frame too large: %d bytes", length)
	}
	payload := make([]byte, length)
	if _, err := io.ReadFull(r, payload); err != nil {
		return 0, nil, err
	}
	return flags, payload, nil
}

func blockHeaderHashHex(rawBlock []byte) (string, error) {
	if len(rawBlock) < 80 {
		return "", fmt.Errorf("rawblock too short: %d bytes", len(rawBlock))
	}
	first := sha256.Sum256(rawBlock[:80])
	second := sha256.Sum256(first[:])
	rev := make([]byte, len(second))
	copy(rev, second[:])
	slices.Reverse(rev)
	return hex.EncodeToString(rev), nil
}
