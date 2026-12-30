package main

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/gugabfigueiredo/area21/internal/lights"
	"github.com/gugabfigueiredo/area21/lab"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestPrintFinding(t *testing.T) {
	const counted = "requests to a wallet: 2; lights: 0 harm, 0 danger, 0 watch\npurchases the app asked its wallet to pay: 2; paid: 1\n"
	at := time.Date(2026, 12, 30, 12, 0, 1, 0, time.Local)
	question := lab.Question{StayOff: []lights.Level{lights.Danger, lights.Harm}}
	summary := lab.WatchSummary{Requests: 2, Paid: map[string]bool{"h1": true, "elsewhere": true}}
	progress := lab.Progress{Purchases: []lab.Purchase{{Invoice: "h1"}, {Invoice: "h2"}}}
	for _, tc := range []struct {
		name           string
		input          lab.Finding
		expectedOutput string
		expectedError  string
	}{
		{name: "nothing came on - should say that nothing was found", input: lab.Finding{Summary: summary, Progress: progress}, expectedOutput: counted + "found: nothing; every light that should stay off did (danger and harm)\n"},
		{name: "a light came on - should list it and still count as an answer", input: lab.Finding{Summary: summary, Progress: progress, Against: []lab.Light{{Level: lights.Danger, At: at, What: "not\ntold"}}}, expectedOutput: counted + "found: lights that should have stayed off (danger and harm) came on: 1\n  12:00:01  DANGER  not?told\n"},
		{name: "nothing came on and a step never acted - should not pass for an answer", input: lab.Finding{Summary: summary, Progress: progress, Doubts: []string{"step 1 never acted"}}, expectedOutput: counted + "but: step 1 never acted\n", expectedError: "this run does not answer the question"},
		{name: "a light came on and something is in doubt - should be an answer, with the doubt", input: lab.Finding{Summary: summary, Progress: progress, Against: []lab.Light{{Level: lights.Danger, At: at, What: "x"}}, Doubts: []string{"y"}}, expectedOutput: counted + "found: lights that should have stayed off (danger and harm) came on: 1\n  12:00:01  DANGER  x\nbut: y\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var output bytes.Buffer
			err := printFinding(&output, question, tc.input)
			if tc.expectedError != "" {
				require.EqualError(t, err, tc.expectedError)
			} else {
				require.NoError(t, err)
			}
			assert.Equal(t, tc.expectedOutput, output.String())
		})
	}
}

func TestRunAsk_Refusals(t *testing.T) {
	bad := filepath.Join(t.TempDir(), "bad.yaml")
	require.NoError(t, os.WriteFile(bad, []byte("question: q\n"), 0o600))
	for _, tc := range []struct {
		name          string
		args          []string
		expectedError string
	}{
		{name: "no file - should ask for one", expectedError: "usage: ask requires exactly one <file> with a question"},
		{name: "two files - should refuse them", args: []string{"a", "b"}, expectedError: "usage: ask requires exactly one <file> with a question"},
		{name: "file that is not there - should say so", args: []string{"/nope.yaml"}, expectedError: "read question: open /nope.yaml: no such file or directory"},
		{name: "question that cannot be asked - should name the file, before any lab starts", args: []string{bad}, expectedError: bad + ": invalid question: for says how long to watch after the app starts, up to 30m0s, such as 60s"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			require.EqualError(t, run(context.Background(), append([]string{"ask"}, tc.args...), &stdout, &stderr, deps{}), tc.expectedError)
			assert.Empty(t, stdout.String())
		})
	}
}

func TestEndingWriter(t *testing.T) {
	restore := survivePipes()
	defer restore()
	reader, writer, err := os.Pipe()
	require.NoError(t, err)
	defer writer.Close()
	ended := 0
	output := &endingWriter{Writer: writer, end: func() { ended++ }}
	_, err = output.Write([]byte("read"))
	require.NoError(t, err)
	assert.Equal(t, 0, ended)
	require.NoError(t, reader.Close())
	_, err = output.Write([]byte("unread"))
	require.EqualError(t, err, "write |1: broken pipe")
	assert.Equal(t, 1, ended)
}

func TestHarmless(t *testing.T) {
	assert.Equal(t, "one\n    two ?[31m?", harmless("one\n\ttwo \x1b[31m\a"))
}

func TestSurvivePipes(t *testing.T) {
	if os.Getenv("A21_TEST_CLOSED_OUTPUT") != "" {
		restore := survivePipes()
		defer restore()
		_, err := os.Stdout.WriteString("unread")
		fmt.Fprint(os.Stderr, err)
		return
	}
	reader, writer, err := os.Pipe()
	require.NoError(t, err)
	require.NoError(t, reader.Close())
	defer writer.Close()
	var said bytes.Buffer
	child := exec.Command(os.Args[0], "-test.run=^TestSurvivePipes$")
	child.Env = append(os.Environ(), "A21_TEST_CLOSED_OUTPUT=1")
	child.Stdout, child.Stderr = writer, &said
	_ = child.Run()
	assert.Contains(t, said.String(), "write /dev/stdout: broken pipe")
}
