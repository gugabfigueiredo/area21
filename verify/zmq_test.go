package verify

import (
	"context"
	"net"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestDialZMQSub_ReceivesRawBlockAndVerifiesHash(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	defer ln.Close()

	fakeBlock := make([]byte, 128)
	fakeBlock[0] = 0x01
	fakeBlock[79] = 0x42
	wantHash, err := blockHeaderHashHex(fakeBlock)
	require.NoError(t, err)

	errCh := make(chan error, 1)
	go func() {
		conn, acceptErr := ln.Accept()
		if acceptErr != nil {
			errCh <- acceptErr
			return
		}
		defer conn.Close()

		var greeting [64]byte
		if _, err := conn.Read(greeting[:]); err != nil {
			errCh <- err
			return
		}
		if _, err := conn.Write(greeting[:]); err != nil {
			errCh <- err
			return
		}
		if _, _, err := readZMTPFrame(conn); err != nil {
			errCh <- err
			return
		}
		if err := writeZMTPFrame(conn, zmtpFlagCommand, buildZMTPReady("PUB")); err != nil {
			errCh <- err
			return
		}
		_, subPayload, err := readZMTPFrame(conn)
		if err != nil {
			errCh <- err
			return
		}
		if string(subPayload) != "\x01rawblock" {
			errCh <- assert.AnError
			return
		}
		if err := writeZMTPFrame(conn, zmtpFlagMore, []byte("rawblock")); err != nil {
			errCh <- err
			return
		}
		if err := writeZMTPFrame(conn, zmtpFlagMore, fakeBlock); err != nil {
			errCh <- err
			return
		}
		if err := writeZMTPFrame(conn, 0x00, []byte{1, 0, 0, 0}); err != nil {
			errCh <- err
			return
		}
		errCh <- nil
	}()

	sub, err := dialZMQSub(context.Background(), "tcp://"+ln.Addr().String(), "rawblock")
	require.NoError(t, err)
	defer sub.Close()

	parts, err := sub.ReadMultipart(time.Now().Add(3 * time.Second))
	require.NoError(t, err)
	require.Len(t, parts, 3)
	assert.Equal(t, "rawblock", string(parts[0]))
	gotHash, err := blockHeaderHashHex(parts[1])
	require.NoError(t, err)
	assert.Equal(t, wantHash, gotHash)
	require.NoError(t, <-errCh)
}
