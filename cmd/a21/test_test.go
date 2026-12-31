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
	"strings"
	"testing"
	"time"

	"github.com/gugabfigueiredo/area21/internal/journal"
	"github.com/gugabfigueiredo/area21/internal/lights"
	"github.com/gugabfigueiredo/area21/lab"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestTestAll(t *testing.T) {
	cases := []lab.TestCase{
		{Name: "one - should hold", Expected: lab.Outcome{Paid: 1, BelievedPaid: 1, WorstLight: lab.NoLight}},
		{Name: "two\n - should hold", Changed: []string{"relay: a -> b", "for: 1s\a -> 2s"}, Expected: lab.Outcome{WorstLight: lights.Danger}},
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
		second = "case 2 of 2: two? - should hold\nchanged   relay: a -> b; for: 1s? -> 2s\n"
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
		expectedKept   []string
	}{
		{name: "one failed - should run them all and fail", results: []lab.TestResult{good, failed}, errs: []error{nil, nil}, expectedOutput: first + unmet + "FAILED: two? - should hold (changed: relay: a -> b; for: 1s? -> 2s)\n\n1 passed, 1 failed, 0 inconclusive, 0 not finished\n", expectedError: "not every case passed", expectedCode: 3, expectedKept: []string{"passed", "failed"}},
		{name: "one inconclusive - should not pass", results: []lab.TestResult{good, inconclusive}, errs: []error{nil, nil}, expectedOutput: first + unmet + "INCONCLUSIVE: two? - should hold (changed: relay: a -> b; for: 1s? -> 2s)\n\n1 passed, 0 failed, 1 inconclusive, 0 not finished\n", expectedError: "not every case showed what it is about", expectedCode: 4, expectedKept: []string{"passed", "inconclusive"}},
		{name: "second cannot run - should tell that from a failure", results: []lab.TestResult{good, {}}, errs: []error{nil, boom}, expectedOutput: first + second + "\n1 passed, 0 failed, 0 inconclusive, 1 not finished\n", expectedError: "boom", expectedCode: 1, expectedKept: []string{"passed", "not finished"}},
		{name: "first leaves its lab behind - should give its verdict and stop", results: []lab.TestResult{good}, errs: []error{boom}, expectedOutput: first + "1 passed, 0 failed, 0 inconclusive, 1 not finished\n", expectedError: "boom", expectedCode: 1, expectedKept: []string{"passed", "not finished"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var output bytes.Buffer
			ran := 0
			loki := newFakeLoki(t)
			rec := &recorder{keeper: startKeeper(context.Background(), journal.Loki{BaseURL: loki.URL}), stderr: io.Discard, now: time.Now}
			defer rec.keeper.close()
			err := testAll(cases, &output, rec, func(got lab.TestCase) (lab.TestResult, error) {
				assert.Equal(t, cases[ran], got)
				ran++
				return tc.results[ran-1], tc.errs[ran-1]
			})
			require.EqualError(t, err, tc.expectedError)
			assert.Equal(t, tc.expectedCode, exitCode(err))
			assert.Equal(t, tc.expectedKept, loki.verdicts(t))
			assert.Equal(t, tc.expectedOutput, output.String())
		})
	}
	t.Run("all passed - should succeed", func(t *testing.T) {
		require.NoError(t, testAll(cases[:1], io.Discard, &recorder{now: time.Now}, func(lab.TestCase) (lab.TestResult, error) { return good, nil }))
	})
	t.Run("one failed and one inconclusive - should fail", func(t *testing.T) {
		results := []lab.TestResult{failed, inconclusive}
		require.EqualError(t, testAll(cases, io.Discard, &recorder{now: time.Now}, func(lab.TestCase) (lab.TestResult, error) {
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

// noLabRunner fails the test at the first command for a lab, which would otherwise reach the cluster of whoever runs it.
type noLabRunner struct{ t *testing.T }

func (r noLabRunner) Run(_ context.Context, name string, args ...string) ([]byte, error) {
	r.t.Errorf("a lab was started: %s %v", name, args)
	return nil, errors.New("no lab in this test")
}

func (r noLabRunner) RunInput(ctx context.Context, _ []byte, name string, args ...string) ([]byte, error) {
	return r.Run(ctx, name, args...)
}

func TestRunTest_Refusals(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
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
		{name: "keep with several cases - should ask for one", args: []string{shipped, "--keep"}, expectedError: "usage: --keep and --run-id are for one case, and this runs 5; choose one with --case"},
		{name: "keep and run id with one case - should get past that", args: []string{shipped, "--case", "honest relay", "--keep", "--run-id", "x", "--file", "/nope.yaml"}, expectedError: "read /nope.yaml: open /nope.yaml: no such file or directory"},
		{name: "changed to something that cannot run - should say with what, before any lab starts", args: []string{shipped, "--case", "honest", "--set", "app.1.pay=0"}, expectedError: shipped + `: invalid change: with --set app.1.pay=0: invalid test file: case 1 ("honest relay - should pay without a warning"): app: invalid steps: step 1: pay 0 is not from 1 to 100000000 sat`},
		{name: "change without a value - should show the form", args: []string{shipped, "--use", "relay"}, expectedError: "invalid change: --use relay: it has the form <slot>=<part>, such as relay=khatru"},
		{name: "print with what a test file cannot hold - should refuse it", args: []string{shipped, "--print", "--keep", "--override", "strfry=1.0.4"}, expectedError: "usage: --print runs nothing, and a test file does not hold --keep, --override"},
		{name: "run id with several cases - should ask for one", args: []string{shipped, "--run-id", "x"}, expectedError: "usage: --keep and --run-id are for one case, and this runs 5; choose one with --case"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			require.EqualError(t, run(context.Background(), append([]string{"test"}, tc.args...), &stdout, &stderr, deps{labRun: noLabRunner{t}}), tc.expectedError)
			assert.Empty(t, stdout.String())
		})
	}
}

func TestRunTest_Changed(t *testing.T) {
	var stdout, stderr bytes.Buffer
	args := []string{"test", "../../testcases/payments.yaml", "--case", "honest", "--use", "relay=khatru", "--kubeconfig", filepath.Join(t.TempDir(), "kc.yaml")}
	require.Error(t, run(context.Background(), args, &stdout, &stderr, deps{labRun: &endedRunnerStub{}}))
	assert.Equal(t, "case 1 of 1: honest relay - should pay without a warning\nchanged   relay: strfry -> khatru\n\n0 passed, 0 failed, 0 inconclusive, 1 not finished\n", stdout.String())
	assert.Contains(t, stderr.String(), "starting a lab with bitcoind,cln,lnd,khatru\n")
}

func TestExitCode_InvalidChange(t *testing.T) {
	_, err := lab.Set("app.1.pay")
	assert.Equal(t, 2, exitCode(err))
}

func TestQuoted(t *testing.T) {
	for _, tc := range []struct{ name, input, expectedOutput string }{
		{name: "plain - should stay as it is", input: "relay=khatru", expectedOutput: "relay=khatru"},
		{name: "empty - should still be one argument", expectedOutput: "''"},
		{name: "space inside - should be one argument", input: "a b", expectedOutput: "'a b'"},
		{name: "line break inside - should be one line", input: "a\n'b\\", expectedOutput: `$'a\u000a\'b\\'`},
		{name: "quote inside - should be one argument", input: "app.1.x=it's", expectedOutput: `'app.1.x=it'\''s'`},
	} {
		t.Run(tc.name, func(t *testing.T) { assert.Equal(t, tc.expectedOutput, quoted(tc.input)) })
	}
}

func TestRunTest_PrintHeader(t *testing.T) {
	file := filepath.Join(t.TempDir(), "my cases.yaml")
	raw, err := os.ReadFile("../../testcases/payments.yaml")
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(file, raw, 0o600))
	var stdout, stderr bytes.Buffer
	args := []string{"test", file, "--print", "--case", "answer is", "--use", `relay={"image":"x"}`, "--set", "app.1.pay=\n5"}
	require.NoError(t, run(context.Background(), args, &stdout, &stderr, deps{labRun: noLabRunner{t}}))
	header, _, _ := strings.Cut(stdout.String(), "\n")
	assert.Equal(t, "# from '"+file+`' --case 'answer is' --use 'relay={"image":"x"}' --set $'app.1.pay=\u000a5'`, header)
}

func TestRunTest_Print(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	file := filepath.Join(t.TempDir(), "cases.yaml")
	const content = "parts: {chain: bitcoind, shop-node: cln, wallet-node: lnd, relay: strfry, wallet: alby-hub}\nfor: 30s\ncases:\n" +
		"  - name: a - should pay\n    app: [{pay: 21}]\n    expected: {paid: 1, believed-paid: 1, worst-light: none}\n" +
		"  - name: b - should pay\n    app: [{pay: 21}]\n    expected: {paid: 1, believed-paid: 1, worst-light: none}\n"
	require.NoError(t, os.WriteFile(file, []byte(content), 0o600))
	for _, tc := range []struct {
		name           string
		args           []string
		expectedOutput string
	}{
		{name: "nothing changed - should write the file as it is", expectedOutput: "# from " + file + "\n\n" + content},
		{
			name: "one case, changed by both flags in turn - should write that case in the order given",
			args: []string{"--set", "app.1.pay=1", "--use", "relay=khatru", "--set", "app.1.pay=2", "--case", "b -"},
			expectedOutput: "# from " + file + " --case 'b -' --set app.1.pay=1 --use relay=khatru --set app.1.pay=2\n\n" +
				"parts: {chain: bitcoind, shop-node: cln, wallet-node: lnd, relay: khatru, wallet: alby-hub}\nfor: 30s\ncases:\n" +
				"  - name: b - should pay\n    app: [{pay: 2}]\n    expected: {paid: 1, believed-paid: 1, worst-light: none}\n",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			require.NoError(t, run(context.Background(), append([]string{"test", file, "--print"}, tc.args...), &stdout, &stderr, deps{labRun: noLabRunner{t}}))
			assert.Equal(t, tc.expectedOutput, stdout.String())
			assert.Empty(t, stderr.String())
			kept, err := os.ReadFile(file)
			require.NoError(t, err)
			assert.Equal(t, content, string(kept))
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

func TestRunTest_Keeps(t *testing.T) {
	kc := filepath.Join(t.TempDir(), "kc.yaml")
	require.NoError(t, os.WriteFile(kc, []byte("current-context: k3d-elsewhere\n"), 0o600))
	for _, tc := range []struct {
		name           string
		args           []string
		expectedOutput []string
	}{
		{name: "a21 cannot start a lab - should keep every case as not finished", expectedOutput: []string{notFinished, notFinished, notFinished, notFinished, notFinished}},
		{name: "switched off - should keep nothing", args: []string{"--no-metrics"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			loki := newFakeLoki(t)
			args := append([]string{"test", "../../testcases/payments.yaml", "--kubeconfig", kc, "--loki", loki.URL}, tc.args...)
			require.Error(t, run(context.Background(), args, io.Discard, io.Discard, deps{labRun: &endedRunnerStub{}}))
			assert.Equal(t, tc.expectedOutput, loki.verdicts(t))
		})
	}
}
