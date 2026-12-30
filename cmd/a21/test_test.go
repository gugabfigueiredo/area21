package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/gugabfigueiredo/area21/internal/lights"
	"github.com/gugabfigueiredo/area21/lab"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestTestAll(t *testing.T) {
	cases := []lab.TestCase{
		{Name: "one - should hold", Expected: lab.Outcome{Paid: 1, BelievedPaid: 1, WorstLight: lab.NoLight}},
		{Name: "two\n - should hold", Expected: lab.Outcome{WorstLight: lights.Danger}},
	}
	good := lab.TestResult{
		Verdict: lab.Passed, Actual: cases[0].Expected, Summary: lab.WatchSummary{Requests: 1, Paid: map[string]bool{"h1": true}},
		Progress: lab.Progress{Purchases: []lab.Purchase{{Number: 1, Invoice: "h1", Because: "preimage"}}},
	}
	unpaid := lab.TestResult{
		Actual: lab.Outcome{WorstLight: lights.Harm}, Wrong: []string{"w\nx"}, Doubts: []string{"d"}, Summary: lab.WatchSummary{Requests: 1, Harm: 1},
		Progress: lab.Progress{Purchases: []lab.Purchase{{Number: 1, Invoice: "h2", Belief: "not paid", Because: "NO\a"}, {Number: 2, Invoice: "h3"}}},
	}
	failed, inconclusive := unpaid, unpaid
	failed.Verdict, inconclusive.Verdict = lab.Failed, lab.Inconclusive
	const (
		first  = "case 1 of 2: one - should hold\nrequests to a wallet: 1; lights: 0 harm, 0 danger, 0 watch\nexpected  paid: 1, believed-paid: 1, worst-light: none\nactual    paid: 1, believed-paid: 1, worst-light: none\nPASSED: one - should hold\n\n"
		second = "case 2 of 2: two? - should hold\n"
		unmet  = second + "requests to a wallet: 1; lights: 1 harm, 0 danger, 0 watch\npurchase 1 was not paid; the app believes \"not paid\", because: NO?\nexpected  paid: 0, believed-paid: 0, worst-light: danger\nactual    paid: 0, believed-paid: 0, worst-light: harm\n  wrong: w?x\n  doubt: d\n"
	)
	boom := errors.New("boom")
	for _, tc := range []struct {
		name           string
		results        []lab.TestResult
		errs           []error
		expectedOutput string
		expectedError  string
		expectedCode   int
	}{
		{name: "one failed - should run them all and fail", results: []lab.TestResult{good, failed}, errs: []error{nil, nil}, expectedOutput: first + unmet + "FAILED: two? - should hold\n\n1 passed, 1 failed, 0 inconclusive, 0 not finished\n", expectedError: "not every case passed", expectedCode: 3},
		{name: "one inconclusive - should not pass", results: []lab.TestResult{good, inconclusive}, errs: []error{nil, nil}, expectedOutput: first + unmet + "INCONCLUSIVE: two? - should hold\n\n1 passed, 0 failed, 1 inconclusive, 0 not finished\n", expectedError: "not every case showed what it is about", expectedCode: 4},
		{name: "second cannot run - should tell that from a failure", results: []lab.TestResult{good, {}}, errs: []error{nil, boom}, expectedOutput: first + second + "\n1 passed, 0 failed, 0 inconclusive, 1 not finished\n", expectedError: "boom", expectedCode: 1},
		{name: "first leaves its lab behind - should give its verdict and stop", results: []lab.TestResult{good}, errs: []error{boom}, expectedOutput: first + "1 passed, 0 failed, 0 inconclusive, 1 not finished\n", expectedError: "boom", expectedCode: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var output bytes.Buffer
			ran := 0
			err := testAll(cases, &output, func(got lab.TestCase) (lab.TestResult, error) {
				assert.Equal(t, cases[ran], got)
				ran++
				return tc.results[ran-1], tc.errs[ran-1]
			})
			require.EqualError(t, err, tc.expectedError)
			assert.Equal(t, tc.expectedCode, exitCode(err))
			assert.Equal(t, tc.expectedOutput, output.String())
		})
	}
	t.Run("all passed - should succeed", func(t *testing.T) {
		require.NoError(t, testAll(cases[:1], io.Discard, func(lab.TestCase) (lab.TestResult, error) { return good, nil }))
	})
	t.Run("one failed and one inconclusive - should fail", func(t *testing.T) {
		results := []lab.TestResult{failed, inconclusive}
		require.EqualError(t, testAll(cases, io.Discard, func(lab.TestCase) (lab.TestResult, error) {
			next := results[0]
			results = results[1:]
			return next, nil
		}), "not every case passed")
	})
}

func TestChooseCases(t *testing.T) {
	one, two := lab.TestCase{Name: "one - should hold"}, lab.TestCase{Name: "two - should hold"}
	for _, tc := range []struct {
		name           string
		input          string
		expectedOutput []lab.TestCase
		expectedError  string
	}{
		{name: "nothing asked - should take all", expectedOutput: []lab.TestCase{one, two}},
		{name: "part of one name - should take that", input: "two", expectedOutput: []lab.TestCase{two}},
		{name: "part of every name - should take all", input: "should", expectedOutput: []lab.TestCase{one, two}},
		{name: "in no name - should list the names", input: "three", expectedError: "usage: no case has \"three\" in its name; the file has:\n  one - should hold\n  two - should hold"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			output, err := chooseCases([]lab.TestCase{one, two}, tc.input)
			if tc.expectedError != "" {
				require.EqualError(t, err, tc.expectedError)
			} else {
				require.NoError(t, err)
			}
			assert.Equal(t, tc.expectedOutput, output)
		})
	}
}

func TestRunTest_Refusals(t *testing.T) {
	bad := filepath.Join(t.TempDir(), "bad.yaml")
	require.NoError(t, os.WriteFile(bad, []byte("for: 1h\n"), 0o600))
	const shipped = "../../testcases/payments.yaml"
	for _, tc := range []struct {
		name          string
		args          []string
		expectedError string
	}{
		{name: "no file - should ask for one", expectedError: "usage: test requires exactly one <file> with test cases"},
		{name: "two files - should refuse them", args: []string{"a", "b"}, expectedError: "usage: test requires exactly one <file> with test cases"},
		{name: "file that is not there - should say so", args: []string{"/nope.yaml"}, expectedError: "read test cases: open /nope.yaml: no such file or directory"},
		{name: "file that cannot be run - should name it, before any lab starts", args: []string{bad}, expectedError: bad + ": invalid test file: for says how long to watch each case after its app starts, up to 30m0s, such as 60s"},
		{name: "keep with several cases - should ask for one", args: []string{shipped, "--keep"}, expectedError: "usage: --keep and --run-id are for one case, and this runs 4; choose one with --case"},
		{name: "keep and run id with one case - should get past that", args: []string{shipped, "--case", "honest relay", "--keep", "--run-id", "x", "--file", "/nope.yaml"}, expectedError: "read /nope.yaml: open /nope.yaml: no such file or directory"},
		{name: "run id with several cases - should ask for one", args: []string{shipped, "--run-id", "x"}, expectedError: "usage: --keep and --run-id are for one case, and this runs 4; choose one with --case"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			require.EqualError(t, run(context.Background(), append([]string{"test"}, tc.args...), &stdout, &stderr, deps{}), tc.expectedError)
			assert.Empty(t, stdout.String())
		})
	}
}

type closedWriter struct{}

func (closedWriter) Write([]byte) (int, error) { return 0, errors.New("closed") }

// endedRunnerStub notes whether the run had ended by its first command; the ones after it clean up.
type endedRunnerStub struct {
	called bool
	ended  error
}

func (r *endedRunnerStub) Run(ctx context.Context, _ string, _ ...string) ([]byte, error) {
	if !r.called {
		r.called, r.ended = true, ctx.Err()
	}
	return nil, errors.New("stopped")
}

func (r *endedRunnerStub) RunInput(ctx context.Context, _ []byte, name string, args ...string) ([]byte, error) {
	return r.Run(ctx, name, args...)
}

func TestRunTest_NobodyReads(t *testing.T) {
	for _, tc := range []struct {
		name           string
		stdout, stderr io.Writer
		expectedEnded  error
	}{
		{name: "both read - should go on", stdout: io.Discard, stderr: io.Discard},
		{name: "output closed - should end the run", stdout: closedWriter{}, stderr: io.Discard, expectedEnded: context.Canceled},
		{name: "errors closed - should end the run", stdout: io.Discard, stderr: closedWriter{}, expectedEnded: context.Canceled},
	} {
		t.Run(tc.name, func(t *testing.T) {
			runner := &endedRunnerStub{}
			args := []string{"test", "../../testcases/payments.yaml", "--kubeconfig", filepath.Join(t.TempDir(), "kc.yaml")}
			require.Error(t, run(context.Background(), args, tc.stdout, tc.stderr, deps{labRun: runner}))
			assert.Equal(t, tc.expectedEnded, runner.ended)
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
