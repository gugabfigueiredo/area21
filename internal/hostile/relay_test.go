package hostile

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	silence = 300 * time.Millisecond
	patient = 10 * time.Second
)

func TestRelay_Steps(t *testing.T) {
	kind := 1
	one, two := event("1", 1), event("2", 1)
	ok1, ok2 := `["OK","1",true,"honest"]`, `["OK","2",true,"honest"]`
	echo1, echo2 := `["EVENT","s",`+one+`]`, `["EVENT","s",`+two+`]`
	for _, tc := range []struct {
		name             string
		steps            Steps
		sent             []string
		expectedAnswers  []string
		expectedUpstream []string
	}{
		{name: "no steps - should pass everything on as it is", expectedAnswers: []string{ok1, echo1, ok2, echo2}, expectedUpstream: []string{one, two}},
		{name: "drop once from the client - should lose the first in silence", steps: Steps{{Do: Drop, From: FromClient, Kind: &kind, Times: 1}}, expectedAnswers: []string{ok2, echo2}, expectedUpstream: []string{two}},
		{name: "drop and claim it was accepted - should say so and lose it", steps: Steps{{Do: Drop, From: FromClient, Kind: &kind, Times: 1, Say: Accepted}}, expectedAnswers: []string{`["OK","1",true,""]`, ok2, echo2}, expectedUpstream: []string{two}},
		{name: "drop and refuse - should say so and lose it", steps: Steps{{Do: Drop, From: FromClient, Kind: &kind, Times: 1, Say: Refused}}, expectedAnswers: []string{`["OK","1",false,"blocked: not accepted here"]`, ok2, echo2}, expectedUpstream: []string{two}},
		{name: "drop from the relay after one - should hide the second", steps: Steps{{Do: Drop, From: FromRelay, Kind: &kind, Skip: 1}}, expectedAnswers: []string{ok1, echo1, ok2}, expectedUpstream: []string{one, two}},
		{name: "another kind - should leave the events alone", steps: Steps{{Do: Drop, From: FromRelay, Kind: new(int)}}, expectedAnswers: []string{ok1, echo1, ok2, echo2}, expectedUpstream: []string{one, two}},
		{name: "delay of the first event - should deliver it after the second", steps: Steps{{Do: Delay, From: FromRelay, Kind: &kind, Times: 1, Wait: Wait(150 * time.Millisecond)}}, expectedAnswers: []string{ok1, ok2, echo2, echo1}, expectedUpstream: []string{one, two}},
		{name: "repeat to the client - should deliver the first twice", steps: Steps{{Do: Repeat, From: FromRelay, Kind: &kind, Times: 1}}, expectedAnswers: []string{ok1, echo1, echo1, ok2, echo2}, expectedUpstream: []string{one, two}},
		{name: "change - should deliver other content under the same id", steps: Steps{{Do: Change, From: FromRelay, Kind: &kind, Times: 1}}, expectedAnswers: []string{ok1, `["EVENT","s",{"content":"heAlo","id":"1","kind":1,"pubkey":"a","sig":"x","tags":[["p","b"]]}]`, ok2, echo2}, expectedUpstream: []string{one, two}},
		{name: "skip one and act once - should leave the first and lose the second only", steps: Steps{{Do: Drop, From: FromClient, Message: "EVENT", Skip: 1, Times: 1}}, sent: []string{one, two, one}, expectedAnswers: []string{ok1, echo1, ok1, echo1}, expectedUpstream: []string{one, one}},
		{name: "delay of what the client sends - should hand it on after the later one", steps: Steps{{Do: Delay, From: FromClient, Kind: &kind, Times: 1, Wait: Wait(150 * time.Millisecond)}}, expectedAnswers: []string{ok2, echo2, ok1, echo1}, expectedUpstream: []string{two, one}},
		{name: "repeat after a wait - should deliver the copy after the later one", steps: Steps{{Do: Repeat, From: FromRelay, Kind: &kind, Times: 1, Wait: Wait(150 * time.Millisecond)}}, expectedAnswers: []string{ok1, echo1, ok2, echo2, echo1}, expectedUpstream: []string{one, two}},
		{name: "same delay for all - should keep the order", steps: Steps{{Do: Delay, From: FromRelay, Wait: Wait(50 * time.Millisecond)}}, sent: []string{one, two, one, two, one, two}, expectedAnswers: []string{ok1, echo1, ok2, echo2, ok1, echo1, ok2, echo2, ok1, echo1, ok2, echo2}, expectedUpstream: []string{one, two, one, two, one, two}},
		{name: "long delay before a short one - should deliver each when it is due", steps: Steps{{Do: Delay, From: FromRelay, Kind: &kind, Times: 1, Wait: Wait(450 * time.Millisecond)}, {Do: Delay, From: FromRelay, Kind: &kind, Times: 1, Wait: Wait(150 * time.Millisecond)}}, expectedAnswers: []string{ok1, ok2, echo2, echo1}, expectedUpstream: []string{one, two}},
		{name: "two steps for one message - should let the second act once the first is used up", steps: Steps{{Do: Drop, From: FromClient, Kind: &kind, Times: 1}, {Do: Drop, From: FromClient, Kind: &kind, Times: 1, Say: Refused}}, expectedAnswers: []string{`["OK","2",false,"blocked: not accepted here"]`}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			honest := newHonestRelay(t)
			client := connect(t, serve(t, honest.address, tc.steps, io.Discard))
			if tc.sent == nil {
				tc.sent = []string{one, two}
			}
			for _, ev := range tc.sent {
				require.NoError(t, client.WriteMessage(websocket.TextMessage, []byte(`["EVENT",`+ev+`]`)))
			}
			assert.Equal(t, tc.expectedAnswers, answers(client, len(tc.expectedAnswers)))
			assert.Equal(t, tc.expectedUpstream, honest.received())
		})
	}
}

func TestRelay_HangUp(t *testing.T) {
	t.Parallel()
	honest := newHonestRelay(t)
	address := serve(t, honest.address, Steps{{Do: HangUp, From: FromClient, Message: "REQ", Times: 1}}, io.Discard)
	client := connect(t, address)
	require.NoError(t, client.WriteMessage(websocket.TextMessage, []byte(`["REQ","s",{}]`)))
	_, _, err := client.ReadMessage()
	assert.True(t, websocket.IsCloseError(err, websocket.CloseAbnormalClosure), "%v", err)
	time.Sleep(silence)
	assert.Empty(t, honest.asked())

	again := connect(t, address)
	require.NoError(t, again.WriteMessage(websocket.TextMessage, []byte(`["REQ","s",{}]`)))
	assert.Equal(t, []string{`["EOSE","s"]`}, answers(again, 1))
}

func TestRelay_HangUp_SentInOnePacket(t *testing.T) {
	t.Parallel()
	honest := newHonestRelay(t)
	address := serve(t, honest.address, Steps{{Do: HangUp, From: FromClient, Message: "REQ"}}, io.Discard)
	conn := connect(t, address)
	frame := func(text string) []byte {
		return append([]byte{0x81, 0x80 | byte(len(text)), 0, 0, 0, 0}, text...)
	}
	_, err := conn.NetConn().Write(append(frame(`["REQ","s",{}]`), frame(`["EVENT",{"id":"1","kind":1}]`)...))
	require.NoError(t, err)
	_, _, err = conn.ReadMessage()
	require.Error(t, err)
	time.Sleep(silence)
	assert.Empty(t, honest.received())
}

func TestDelivery_FailedWrite(t *testing.T) {
	for _, tc := range []struct {
		name          string
		from          Sender
		expectedError error
	}{
		{name: "to the relay behind - should end that connection", from: FromClient, expectedError: net.ErrClosed},
		{name: "to a client - should leave what the client sent readable", from: FromRelay},
	} {
		t.Run(tc.name, func(t *testing.T) {
			conn := connect(t, newHonestRelay(t).address)
			require.NoError(t, conn.WriteMessage(websocket.TextMessage, []byte(`["REQ","s",{}]`)))
			require.NoError(t, conn.SetWriteDeadline(time.Now().Add(-time.Second)))
			var log bytes.Buffer
			delivery{from: tc.from, target: &side{conn: conn}, frame: websocket.TextMessage, raw: []byte("x"), log: slog.New(slog.NewJSONHandler(&log, nil))}.send("passed")
			assert.Contains(t, log.String(), `"msg":"not delivered","did":"passed"`)
			_, _, err := conn.ReadMessage()
			require.ErrorIs(t, err, tc.expectedError)
		})
	}
}

func TestDelivery_CountsBeforeItWrites(t *testing.T) {
	conn := connect(t, newHonestRelay(t).address)
	var log bytes.Buffer
	failFromNow := func() { require.NoError(t, conn.SetWriteDeadline(time.Now().Add(-time.Second))) }
	delivery{target: &side{conn: conn}, frame: websocket.TextMessage, raw: []byte("x"), before: failFromNow, log: slog.New(slog.NewJSONHandler(&log, nil))}.send("passed")
	assert.Contains(t, log.String(), "not delivered")
}

func TestHandover_RelayGone(t *testing.T) {
	h, gone := newHandover(), make(chan struct{})
	h.sent("1")
	close(gone)
	start := time.Now()
	assert.False(t, h.wait(gone, patient))
	assert.Less(t, time.Since(start), patient/2)
}

func TestRelay_HangUp_LosesWhatWasPostponed(t *testing.T) {
	kind := 1
	honest, log := newHonestRelay(t), &syncBuffer{}
	client := connect(t, serve(t, honest.address, Steps{{Do: Delay, From: FromRelay, Kind: &kind, Wait: Wait(time.Hour)}, {Do: HangUp, From: FromClient, Message: "CLOSE"}}, log))
	require.NoError(t, client.WriteMessage(websocket.TextMessage, []byte(`["EVENT",`+event("1", 1)+`]`)))
	assert.Equal(t, []string{`["OK","1",true,"honest"]`}, answers(client, 1))
	time.Sleep(silence)
	require.NoError(t, client.WriteMessage(websocket.TextMessage, []byte(`["CLOSE","s"]`)))
	assert.Eventually(t, func() bool {
		return strings.Contains(log.String(), `"did":"delayed","err":"the connection ended first"`)
	}, patient, 10*time.Millisecond)
}

func TestRelay_SlowSides(t *testing.T) {
	const count = 200
	big := strings.Repeat("x", 100_000)
	t.Run("client reads late - should still get everything in order", func(t *testing.T) {
		t.Parallel()
		honest := newHonestRelay(t)
		honest.stored = count
		honest.filler = big
		client := connect(t, serve(t, honest.address, nil, io.Discard))
		require.NoError(t, client.SetReadDeadline(time.Now().Add(time.Minute)))
		require.NoError(t, client.WriteMessage(websocket.TextMessage, []byte(`["REQ","s",{}]`)))
		time.Sleep(11 * time.Second)
		for i := range count {
			_, raw, err := client.ReadMessage()
			require.NoError(t, err)
			require.Equal(t, fmt.Sprint(i), read(raw).ID)
			require.Greater(t, len(raw), len(big))
		}
		assert.Equal(t, []string{`["EOSE","s"]`}, answers(client, 1))
	})
	t.Run("honest relay pauses - should hand it everything in the end", func(t *testing.T) {
		t.Parallel()
		honest := newHonestRelay(t)
		honest.pause = 11 * time.Second
		client := connect(t, serve(t, honest.address, nil, io.Discard))
		require.NoError(t, client.SetReadDeadline(time.Now().Add(time.Minute)))
		go func() {
			for i := range count {
				_ = client.WriteMessage(websocket.TextMessage, []byte(`["EVENT",{"id":"`+fmt.Sprint(i)+`","content":"`+big+`"}]`))
			}
		}()
		for range 2 * count {
			_, _, err := client.ReadMessage()
			require.NoError(t, err)
		}
		assert.Len(t, honest.received(), count)
	})
}

func TestRelay_ManyClients(t *testing.T) {
	kind := 1
	honest := newHonestRelay(t)
	address := serve(t, honest.address, Steps{{Do: Drop, From: FromClient, Kind: &kind, Skip: 10, Times: 30}}, io.Discard)
	before := runtime.NumGoroutine()
	var clients sync.WaitGroup
	for range 100 {
		clients.Go(func() {
			conn, _, err := websocket.DefaultDialer.Dial(address, nil)
			if !assert.NoError(t, err) {
				return
			}
			defer conn.Close()
			_ = conn.WriteMessage(websocket.TextMessage, []byte(`["EVENT",`+event("1", 1)+`]`))
			_ = conn.WriteMessage(websocket.TextMessage, []byte(`["REQ","s",{}]`))
			for {
				if _, raw, err := conn.ReadMessage(); !assert.NoError(t, err) || read(raw).Type == "EOSE" {
					return
				}
			}
		})
	}
	clients.Wait()
	assert.Len(t, honest.received(), 70)
	for deadline := time.Now().Add(patient); runtime.NumGoroutine() > before && time.Now().Before(deadline); {
		time.Sleep(20 * time.Millisecond)
	}
	assert.LessOrEqual(t, runtime.NumGoroutine(), before)
}

func TestRelay_IsAskedLikeTheRelayBehind(t *testing.T) {
	t.Parallel()
	honest := newHonestRelay(t)
	client, _, err := websocket.DefaultDialer.Dial(serve(t, honest.address, nil, io.Discard)+"/inbox?x=1", http.Header{"Origin": {"https://client.example.com"}})
	require.NoError(t, err)
	defer client.Close()
	require.NoError(t, client.WriteMessage(websocket.BinaryMessage, []byte(`["REQ","s",{}]`)))
	assert.Equal(t, []string{`["EOSE","s"]`}, answers(client, 1))
	require.NoError(t, client.WriteControl(websocket.CloseMessage, websocket.FormatCloseMessage(websocket.CloseGoingAway, "bye"), time.Now().Add(time.Second)))
	require.Eventually(t, func() bool { return honest.closedWith() != nil }, patient, 10*time.Millisecond)
	assert.Equal(t, &websocket.CloseError{Code: websocket.CloseGoingAway, Text: "bye"}, honest.closedWith())
	assert.Equal(t, []string{"/inbox?x=1 2"}, honest.asked())
}

func TestImage_FollowsItsSteps(t *testing.T) {
	t.Parallel()
	program := filepath.Join(t.TempDir(), "a21-hostile-relay")
	out, err := exec.Command("go", "build", "-o", program, "./image").CombinedOutput()
	require.NoError(t, err, string(out))

	limited, cancel := context.WithTimeout(context.Background(), patient)
	defer cancel()
	broken := exec.CommandContext(limited, program)
	broken.Env = []string{StepsEnv + `=[{"do":"drop"}]`, UpstreamEnv + "=ws://strfry:7777"}
	out, err = broken.CombinedOutput()
	require.EqualError(t, err, "exit status 1")
	assert.Equal(t, "a21-hostile-relay: step 1: from \"\" must be client or relay\n", string(out))

	free, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	require.NoError(t, free.Close())
	honest := newHonestRelay(t)
	cmd := exec.Command(program)
	cmd.Env = []string{StepsEnv + `=[{"do":"drop","from":"client","kind":1,"say":"refused"}]`, UpstreamEnv + "=" + honest.address, ListenEnv + "=" + free.Addr().String()}
	require.NoError(t, cmd.Start())
	t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
	address := "ws://" + free.Addr().String()
	require.Eventually(t, func() bool {
		conn, _, err := websocket.DefaultDialer.Dial(address, nil)
		if err == nil {
			_ = conn.Close()
		}
		return err == nil
	}, patient, 50*time.Millisecond)
	client := connect(t, address)
	require.NoError(t, client.WriteMessage(websocket.TextMessage, []byte(`["EVENT",`+event("1", 1)+`]`)))
	assert.Equal(t, []string{`["OK","1",false,"blocked: not accepted here"]`}, answers(client, 1))
}

func TestRelay_ClientLeavesAtOnce(t *testing.T) {
	kind := 1
	for _, tc := range []struct {
		name  string
		steps Steps
	}{
		{name: "no steps - should still deliver its events"},
		{name: "events held back - should still deliver them", steps: Steps{{Do: Delay, From: FromClient, Kind: &kind, Wait: Wait(200 * time.Millisecond)}}},
		{name: "events repeated - should deliver both copies", steps: Steps{{Do: Repeat, From: FromClient, Kind: &kind}}},
		{name: "client is hung up on - should still deliver what it sent before", steps: Steps{{Do: HangUp, From: FromClient, Message: "CLOSE"}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			honest, log := newHonestRelay(t), &syncBuffer{}
			honest.handling = 100 * time.Millisecond
			client := connect(t, serve(t, honest.address, tc.steps, log))
			expected := []string{event("1", 1), event("2", 1)}
			for _, ev := range expected {
				require.NoError(t, client.WriteMessage(websocket.TextMessage, []byte(`["EVENT",`+ev+`]`)))
			}
			require.NoError(t, client.WriteMessage(websocket.TextMessage, []byte(`["CLOSE","s"]`)))
			require.NoError(t, client.Close())
			if tc.steps != nil && tc.steps[0].Do == Repeat {
				expected = []string{expected[0], expected[0], expected[1], expected[1]}
			}
			assert.Eventually(t, func() bool { return strings.Contains(log.String(), `"msg":"disconnected"`) }, patient, 10*time.Millisecond)
			assert.Equal(t, expected, honest.received())
			assert.NotContains(t, log.String(), "left without an answer")
		})
	}
}

func TestRelay_HonestRelayNeverAnswers(t *testing.T) {
	t.Parallel()
	honest, log := newHonestRelay(t), &syncBuffer{}
	honest.handling = time.Hour
	client := connect(t, serve(t, honest.address, nil, log))
	require.NoError(t, client.WriteMessage(websocket.TextMessage, []byte(`["EVENT",`+event("1", 1)+`]`)))
	require.NoError(t, client.Close())
	assert.Eventually(t, func() bool {
		return strings.Contains(log.String(), "left without an answer to every event") && strings.Contains(log.String(), `"msg":"disconnected"`)
	}, patient, 10*time.Millisecond)
}

func TestRelay_HonestRelayCloses(t *testing.T) {
	t.Parallel()
	honest := newHonestRelay(t)
	client := connect(t, serve(t, honest.address, nil, io.Discard))
	require.NoError(t, client.WriteMessage(websocket.TextMessage, []byte(`["CLOSE","please"]`)))
	_, _, err := client.ReadMessage()
	assert.Equal(t, &websocket.CloseError{Code: websocket.ClosePolicyViolation, Text: "bye"}, err)
}

func TestRelay_Ping(t *testing.T) {
	t.Parallel()
	client := connect(t, serve(t, newHonestRelay(t).address, nil, io.Discard))
	ponged := ""
	client.SetPongHandler(func(data string) error { ponged = data; return nil })
	require.NoError(t, client.WriteControl(websocket.PingMessage, []byte("still there"), time.Now().Add(time.Second)))
	require.NoError(t, client.WriteMessage(websocket.TextMessage, []byte(`["REQ","s",{}]`)))
	assert.Equal(t, []string{`["EOSE","s"]`}, answers(client, 1))
	assert.Equal(t, "answered by the honest relay: still there", ponged)
}

func TestRelay_InformationPage(t *testing.T) {
	t.Parallel()
	resp, err := http.Get(strings.Replace(serve(t, newHonestRelay(t).address, nil, io.Discard), "ws://", "http://", 1))
	require.NoError(t, err)
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	assert.Equal(t, "I am honest", string(body))
}

func TestRelay_HonestRelayIsAway(t *testing.T) {
	t.Parallel()
	away := httptest.NewServer(http.NotFoundHandler())
	away.Close()
	_, resp, err := websocket.DefaultDialer.Dial(serve(t, strings.Replace(away.URL, "http", "ws", 1), nil, io.Discard), nil)
	require.EqualError(t, err, "websocket: bad handshake")
	assert.Equal(t, http.StatusBadGateway, resp.StatusCode)
}

func TestRelay_Log(t *testing.T) {
	t.Parallel()
	kind := 1
	log := &syncBuffer{}
	sent := `["EVENT",` + event("1", 1) + `]`
	client := connect(t, serve(t, newHonestRelay(t).address, Steps{{Do: Drop, From: FromClient, Kind: &kind}}, log))
	require.NoError(t, client.WriteMessage(websocket.TextMessage, []byte(sent)))
	var output map[string]any
	require.Eventually(t, func() bool {
		lines := strings.Split(strings.TrimSpace(log.String()), "\n")
		return len(lines) == 2 && json.Unmarshal([]byte(lines[1]), &output) == nil
	}, patient, 10*time.Millisecond)
	delete(output, "time")
	assert.Equal(t, map[string]any{
		"level": "INFO", "msg": "message", "visit": 1.0, "from": "client", "type": "EVENT", "size": float64(len(sent)),
		"id": "1", "kind": 1.0, "author": "a", "to": []any{"b"}, "step": 1.0, "did": "dropped", "said": "",
	}, output)
	assert.NotContains(t, log.String(), "hello")
}

func TestRelay_Log_HeldBack(t *testing.T) {
	t.Parallel()
	kind, log := 1, &syncBuffer{}
	client := connect(t, serve(t, newHonestRelay(t).address, Steps{{Do: Delay, From: FromClient, Kind: &kind, Wait: Wait(200 * time.Millisecond)}}, log))
	require.NoError(t, client.WriteMessage(websocket.TextMessage, []byte(`["EVENT",{"id":"1","kind":1,"tags":[["e","2"]]}]`)))
	require.Eventually(t, func() bool {
		return strings.Contains(log.String(), `"answers":"2","step":1,"did":"held back","wait":"200ms"`)
	}, patient, 10*time.Millisecond)
	assert.NotContains(t, log.String(), "delayed")
	assert.Eventually(t, func() bool { return strings.Contains(log.String(), `"answers":"2","step":1,"did":"delayed"`) }, patient, 10*time.Millisecond)
}

func TestNew_Refusals(t *testing.T) {
	_, err := New("http://strfry:7777", nil, io.Discard)
	require.EqualError(t, err, `"http://strfry:7777" is not a ws:// address`)
	_, err = New("ws://strfry:7777", Steps{{}}, io.Discard)
	require.EqualError(t, err, `step 1: do "" is not known (valid: drop, delay, repeat, change, hang-up)`)
}

func TestRead(t *testing.T) {
	kind := 1
	for _, tc := range []struct {
		name           string
		raw            string
		expectedOutput message
	}{
		{name: "not JSON - should know nothing", raw: "hello"},
		{name: "empty list - should know nothing", raw: "[]"},
		{name: "event without a body - should know its type", raw: `["EVENT"]`, expectedOutput: message{Type: "EVENT"}},
		{name: "malformed tags - should still know the kind", raw: `["EVENT",{"id":"1","kind":1,"tags":[1]}]`, expectedOutput: message{Type: "EVENT", ID: "1", Kind: &kind}},
		{name: "answer to an event - should know which", raw: `["OK","1",true,""]`, expectedOutput: message{Type: "OK", ID: "1"}},
		{name: "event about others - should know the first", raw: `["EVENT",{"id":"1","kind":1,"tags":[["e","2"],["e"],["e","3"]]}]`, expectedOutput: message{Type: "EVENT", ID: "1", Kind: &kind, Answers: "2"}},
	} {
		t.Run(tc.name, func(t *testing.T) { assert.Equal(t, tc.expectedOutput, read([]byte(tc.raw))) })
	}
}

func TestChangeContent(t *testing.T) {
	for _, tc := range []struct {
		name           string
		raw            string
		expectedOutput string
		expectedError  string
	}{
		{name: "the letter it would write is there - should write another", raw: `["EVENT",{"content":"xAx"}]`, expectedOutput: `["EVENT",{"content":"xBx"}]`},
		{name: "empty content - should fill it", raw: `["EVENT",{"content":""}]`, expectedOutput: `["EVENT",{"content":"A"}]`},
		{name: "no content - should refuse", raw: `["EVENT",{}]`, expectedError: "no event with content"},
		{name: "not a message - should refuse", raw: `{}`, expectedError: "not a Nostr message"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			output, err := changeContent([]byte(tc.raw))
			if tc.expectedError != "" {
				require.EqualError(t, err, tc.expectedError)
			} else {
				require.NoError(t, err)
			}
			assert.Equal(t, tc.expectedOutput, string(output))
		})
	}
}

func TestWriteSource(t *testing.T) {
	dir := t.TempDir()
	require.NoError(t, WriteSource(dir))
	cmd := exec.Command("go", "build", "-o", dir+"/a21-hostile-relay", "./internal/hostile/image")
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	require.NoError(t, err, string(out))
	assert.FileExists(t, dir+"/Dockerfile")

	for _, file := range []string{"go.mod", "go.sum"} {
		repo, err := os.ReadFile(filepath.Join("..", "..", file))
		require.NoError(t, err)
		image, err := os.ReadFile(filepath.Join(dir, file))
		require.NoError(t, err)
		for _, line := range strings.Split(string(image), "\n") {
			if strings.Contains(line, "gorilla") {
				assert.Contains(t, string(repo), strings.TrimPrefix(line, "require "))
			}
		}
	}
}

func event(id string, kind int) string {
	return fmt.Sprintf(`{"id":%q,"pubkey":"a","kind":%d,"tags":[["p","b"]],"content":"hello","sig":"x"}`, id, kind)
}

func serve(t *testing.T, upstream string, steps Steps, log io.Writer) string {
	relay, err := New(upstream, steps, log)
	require.NoError(t, err)
	server := httptest.NewServer(relay)
	t.Cleanup(server.Close)
	return strings.Replace(server.URL, "http", "ws", 1)
}

func connect(t *testing.T, address string) *websocket.Conn {
	conn, _, err := websocket.DefaultDialer.Dial(address, nil)
	require.NoError(t, err)
	t.Cleanup(func() { _ = conn.Close() })
	require.NoError(t, conn.SetReadDeadline(time.Now().Add(patient)))
	return conn
}

func answers(conn *websocket.Conn, expected int) []string {
	var out []string
	for {
		if len(out) >= expected {
			_ = conn.SetReadDeadline(time.Now().Add(silence))
		}
		_, raw, err := conn.ReadMessage()
		if err != nil {
			return out
		}
		out = append(out, string(raw))
	}
}

type honestRelay struct {
	address  string
	stored   int
	filler   string
	pause    time.Duration
	handling time.Duration
	mu       sync.Mutex
	events   []string
	reqs     []string
	closed   error
}

func newHonestRelay(t *testing.T) *honestRelay {
	h := &honestRelay{}
	server := httptest.NewServer(h)
	t.Cleanup(server.Close)
	h.address = strings.Replace(server.URL, "http", "ws", 1)
	return h
}

func (h *honestRelay) received() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.events
}

func (h *honestRelay) asked() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.reqs
}

func (h *honestRelay) closedWith() error {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.closed
}

func (h *honestRelay) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	if !websocket.IsWebSocketUpgrade(req) {
		_, _ = io.WriteString(w, "I am honest")
		return
	}
	conn, err := (&websocket.Upgrader{}).Upgrade(w, req, nil)
	if err != nil {
		return
	}
	defer conn.Close()
	conn.SetPingHandler(func(data string) error {
		return conn.WriteControl(websocket.PongMessage, []byte("answered by the honest relay: "+data), time.Now().Add(time.Second))
	})
	time.Sleep(h.pause)
	say := func(text string) { _ = conn.WriteMessage(websocket.TextMessage, []byte(text)) }
	gone, turns := make(chan struct{}), make(chan func(), 100)
	defer close(gone)
	go func() {
		for {
			select {
			case <-gone:
				return
			case handle := <-turns:
				select {
				case <-gone:
					return
				case <-time.After(h.handling):
					handle()
				}
			}
		}
	}()
	for {
		frame, raw, err := conn.ReadMessage()
		if err != nil {
			h.mu.Lock()
			h.closed = err
			h.mu.Unlock()
			return
		}
		switch m := read(raw); m.Type {
		case "EVENT":
			ev := string(bytes.TrimSuffix(bytes.TrimPrefix(raw, []byte(`["EVENT",`)), []byte("]")))
			handle := func() {
				h.mu.Lock()
				h.events = append(h.events, ev)
				h.mu.Unlock()
				say(`["OK","` + m.ID + `",true,"honest"]`)
				say(`["EVENT","s",` + ev + `]`)
			}
			if h.handling > 0 {
				turns <- handle
				continue
			}
			handle()
		case "REQ":
			h.mu.Lock()
			h.reqs = append(h.reqs, fmt.Sprint(req.URL, " ", frame))
			h.mu.Unlock()
			for i := range h.stored {
				say(`["EVENT","s",{"id":"` + fmt.Sprint(i) + `","content":"` + h.filler + `"}]`)
			}
			say(`["EOSE","s"]`)
		case "CLOSE":
			if h.handling > 0 {
				continue
			}
			_ = conn.WriteControl(websocket.CloseMessage, websocket.FormatCloseMessage(websocket.ClosePolicyViolation, "bye"), time.Now().Add(time.Second))
			return
		}
	}
}

type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}
