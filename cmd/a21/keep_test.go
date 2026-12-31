package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gugabfigueiredo/area21/internal/journal"
	"github.com/gugabfigueiredo/area21/internal/lights"
	"github.com/gugabfigueiredo/area21/lab"
	"github.com/gugabfigueiredo/area21/versions"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type keptLine struct {
	Labels map[string]string
	Body   string
}

// fakeLoki answers with each status in turn, then takes everything.
type fakeLoki struct {
	*httptest.Server
	mu       sync.Mutex
	statuses []int
	kept     []keptLine
}

func newFakeLoki(t *testing.T, statuses ...int) *fakeLoki {
	f := &fakeLoki{statuses: statuses}
	f.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		if len(f.statuses) > 0 {
			w.WriteHeader(f.statuses[0])
			f.statuses = f.statuses[1:]
			return
		}
		var got struct {
			Streams []struct {
				Stream map[string]string
				Values [][2]string
			}
		}
		assert.NoError(t, json.NewDecoder(r.Body).Decode(&got))
		for _, s := range got.Streams {
			f.kept = append(f.kept, keptLine{Labels: s.Stream, Body: s.Values[0][1]})
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	t.Cleanup(f.Close)
	return f
}

func (f *fakeLoki) verdicts(t *testing.T) []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []string
	for _, line := range f.kept {
		if line.Labels["record"] == "result" {
			var got resultLine
			require.NoError(t, json.Unmarshal([]byte(line.Body), &got))
			out = append(out, got.Verdict)
		}
	}
	return out
}

func TestKeeper(t *testing.T) {
	line := func(body string) journal.Line {
		return journal.Line{At: time.Unix(1, 0), Labels: map[string]string{"record": "light"}, Body: body}
	}
	light, result := keptLine{Labels: map[string]string{"record": "light"}, Body: `"light"`}, keptLine{Labels: map[string]string{"record": "light"}, Body: `"result"`}
	for _, tc := range []struct {
		name          string
		statuses      []int
		expectedKept  []keptLine
		expectedError string
	}{
		{name: "loki answers - should keep all in order", expectedKept: []keptLine{light, result}},
		{name: "loki is away for a moment - should send the light with the result", statuses: []int{503}, expectedKept: []keptLine{light, result}, expectedError: "write to loki: 503 Service Unavailable: "},
		{name: "loki refuses the light - should keep the result and say so", statuses: []int{400}, expectedKept: []keptLine{result}, expectedError: "up to 1 lines were not kept: loki refuses these lines: "},
		{name: "loki stays away - should say so", statuses: []int{503, 503, 503}, expectedError: "write to loki: 503 Service Unavailable: \nwrite to loki: 503 Service Unavailable: "},
	} {
		t.Run(tc.name, func(t *testing.T) {
			loki := newFakeLoki(t, tc.statuses...)
			ctx, cancel := context.WithCancel(context.Background())
			k := startKeeper(ctx, journal.Loki{BaseURL: loki.URL})
			defer k.close()
			cancel()
			k.later(line("light"))
			early := k.now(context.Background())
			err := errors.Join(early, k.now(context.Background(), line("result")))
			assert.Equal(t, tc.expectedKept, loki.kept)
			if tc.expectedError == "" {
				require.NoError(t, err)
				return
			}
			require.EqualError(t, err, tc.expectedError)
		})
	}
	t.Run("more lights than fit - should not wait, and say how many are missing", func(t *testing.T) {
		k := &keeper{batches: make(chan batchOfLines, 1)}
		k.later(line("1"))
		k.later(line("2"), line("3"))
		assert.Equal(t, 2, k.missed)
		<-k.batches
		go func() { (<-k.batches).sent <- nil }()
		require.EqualError(t, k.now(context.Background()), "2 lines came too fast to be kept")
		assert.Zero(t, k.missed)
	})
	t.Run("loki hangs - should wait no longer than allowed and stop at once", func(t *testing.T) {
		held := make(chan struct{})
		server := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { <-held }))
		defer server.Close()
		defer close(held)
		k := startKeeper(context.Background(), journal.Loki{BaseURL: server.URL})
		ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
		defer cancel()
		began := time.Now()
		require.EqualError(t, k.now(ctx, line("result")), "loki answers too slowly")
		k.close()
		assert.Less(t, time.Since(began), 2*time.Second)
	})
	t.Run("many lights and a slow loki - should send them together", func(t *testing.T) {
		pushes := 0
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			pushes++
			time.Sleep(20 * time.Millisecond)
			w.WriteHeader(http.StatusNoContent)
		}))
		defer server.Close()
		k := startKeeper(context.Background(), journal.Loki{BaseURL: server.URL})
		defer k.close()
		for range 100 {
			k.later(line("light"))
		}
		require.NoError(t, k.now(context.Background()))
		assert.LessOrEqual(t, pushes, 3)
	})
}

func TestRecorder(t *testing.T) {
	const ns = "a21-0b77d43a"
	begun := time.UnixMilli(1_798_500_000_000)
	labels := func(record string) map[string]string {
		return map[string]string{"record": record, "test": "lost? 'Sx' - should learn", "run": "2026-12-28 23:20:00 0b77d43a", "lab": ns}
	}
	tcase := lab.TestCase{
		Name: "lost\n \"$x\" - should learn", Changed: []string{"relay: a -> b"}, Parts: lab.Parts{{Name: "strfry"}, {Name: "mine", Outside: &lab.OutsidePart{Image: "x/y:1"}}},
		Expected: lab.Outcome{Paid: 1, BelievedPaid: 1, WorstLight: lab.NoLight},
	}
	manifest := versions.Manifest{Components: map[string]versions.Component{"strfry": {Tag: "1.1.4"}}}
	body := func(verdict, why string) string {
		return `{"test":"lost? \"$x\" - should learn","changed":"relay: a -\u003e b","row":"lost? \"$x\" - should learn (relay: a -\u003e b)","picked":"lost? 'Sx' - should learn","started":"` + begun.Format("01-02 15:04:05") + `","run":"2026-12-28 23:20:00 0b77d43a","lab":"a21-0b77d43a","file":"f.yaml","verdict":"` + verdict +
			`","why":"` + why + `","parts":"strfry 1.1.4, mine image:x/y:1","batch":1798500000000,"began":1798500000000,"from":1798499995000,"to":1798500066000,"seconds":61}`
	}
	for _, tc := range []struct {
		name         string
		result       lab.TestResult
		err          error
		expectedKept []keptLine
	}{
		{
			name:   "passed - should keep what was expected beside what was seen",
			result: lab.TestResult{Verdict: lab.Passed, Actual: tcase.Expected},
			expectedKept: []keptLine{
				{Labels: labels("check"), Body: `{"what":"purchases that were paid","expected":"1","actual":"1","holds":"yes"}`},
				{Labels: labels("check"), Body: `{"what":"purchases that the app believes are paid","expected":"1","actual":"1","holds":"yes"}`},
				{Labels: labels("check"), Body: `{"what":"worst light","expected":"at most none","actual":"none","holds":"yes"}`},
				{Labels: labels("result"), Body: body("passed", "")},
			},
		},
		{
			name: "failed - should keep every reason",
			result: lab.TestResult{
				Verdict: lab.Failed, Actual: lab.Outcome{Paid: 0, BelievedPaid: 1, WorstLight: lights.Harm}, Wrong: []string{"w"}, Doubts: []string{"d\a"},
				Progress: lab.Progress{Purchases: []lab.Purchase{{Number: 1, Invoice: "h", Belief: "paid", Because: "NO"}}},
			},
			expectedKept: []keptLine{
				{Labels: labels("note"), Body: `{"kind":"wrong","text":"w"}`},
				{Labels: labels("note"), Body: `{"kind":"doubt","text":"d?"}`},
				{Labels: labels("note"), Body: `{"kind":"purchase","text":"purchase 1 was not paid; the app believes \"paid\", because: NO"}`},
				{Labels: labels("check"), Body: `{"what":"purchases that were paid","expected":"1","actual":"0","holds":"no"}`},
				{Labels: labels("check"), Body: `{"what":"purchases that the app believes are paid","expected":"1","actual":"1","holds":"yes"}`},
				{Labels: labels("check"), Body: `{"what":"worst light","expected":"at most none","actual":"harm","holds":"no"}`},
				{Labels: labels("result"), Body: body("failed", "w; d?")},
			},
		},
		{
			name: "a21 stopped before the end - should not give a verdict or compare", err: errors.New("boom\nand the logs"),
			expectedKept: []keptLine{
				{Labels: labels("note"), Body: `{"kind":"a21 stopped","text":"boom"}`},
				{Labels: labels("result"), Body: body("not finished", "boom")},
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			loki := newFakeLoki(t)
			var stderr bytes.Buffer
			now := begun
			r := &recorder{keeper: startKeeper(context.Background(), journal.Loki{BaseURL: loki.URL}), stderr: &stderr, file: "f.yaml", manifest: manifest, links: true, now: func() time.Time { return now }}
			defer r.keeper.close()
			r.begin(tcase)
			r.lab = ns
			r.light(lab.Light{Level: lights.Watch, At: begun, What: "w", Who: "x\n", Evidence: []string{"1", "2"}, Next: "n"})
			now = begun.Add(61 * time.Second)
			r.end(tcase, tc.result, tc.err)
			light := keptLine{Labels: labels("light"), Body: `{"level":"watch","what":"w","who":"x?","shows":"1; 2","next":"n"}`}
			light.Labels["level"] = "watch"
			assert.Equal(t, append([]keptLine{light}, tc.expectedKept...), loki.kept)
			assert.Equal(t, "a21: see this run at http://grafana.localhost:21080/d/area21-run?from=1798499995000&to=1798500066000&var-run=2026-12-28+23%3A20%3A00+0b77d43a&var-test=lost%3F+%27Sx%27+-+should+learn\n", stderr.String())
		})
	}
	const incomplete = "a21: Grafana does not show everything of this run (start or update the monitoring with `a21 obs up`, or pass --no-metrics): "
	t.Run("loki comes and goes - should say so for each run that lacks something", func(t *testing.T) {
		loki := newFakeLoki(t)
		var stderr bytes.Buffer
		r := &recorder{keeper: startKeeper(context.Background(), journal.Loki{BaseURL: loki.URL}), stderr: &stderr, now: time.Now}
		defer r.keeper.close()
		for _, statuses := range [][]int{{503}, nil, {400}, {503}} {
			loki.mu.Lock()
			loki.statuses = statuses
			loki.mu.Unlock()
			r.begin(tcase)
			r.end(tcase, lab.TestResult{Verdict: lab.Passed}, nil)
		}
		assert.Equal(t, incomplete+"write to loki: 503 Service Unavailable: \n"+incomplete+"up to 4 lines were not kept: loki refuses these lines: \n"+incomplete+"write to loki: 503 Service Unavailable: \n", stderr.String())
		assert.Equal(t, []string{"passed", "passed"}, loki.verdicts(t))
	})
	t.Run("lights refused - should show in the run that they are missing", func(t *testing.T) {
		loki := newFakeLoki(t, 400)
		var stderr bytes.Buffer
		r := &recorder{keeper: startKeeper(context.Background(), journal.Loki{BaseURL: loki.URL}), stderr: &stderr, now: time.Now}
		defer r.keeper.close()
		r.begin(tcase)
		r.light(lab.Light{Level: lights.Harm})
		r.end(tcase, lab.TestResult{Verdict: lab.Passed}, nil)
		assert.Equal(t, incomplete+"up to 1 lines were not kept: loki refuses these lines: \n", stderr.String())
		assert.Equal(t, `{"kind":"lights lost","text":"warning lights of this run are missing here; up to 1 lines were not kept: loki refuses these lines: "}`, loki.kept[0].Body)
	})
	t.Run("cases that never started - should each be kept as not finished", func(t *testing.T) {
		loki := newFakeLoki(t)
		r := &recorder{keeper: startKeeper(context.Background(), journal.Loki{BaseURL: loki.URL}), lab: ns, now: func() time.Time { return begun }}
		defer r.keeper.close()
		r.skipped([]lab.TestCase{{Name: "b"}, {Name: "c"}})
		assert.Equal(t, []string{notFinished, notFinished}, loki.verdicts(t))
		assert.Equal(t, map[string]string{"record": "result", "test": "c", "run": "2026-12-28 23:20:00"}, loki.kept[3].Labels)
		assert.Contains(t, loki.kept[3].Body, `"why":"a21 stopped before it came to this case"`)
	})
	t.Run("very long texts - should be cut so that loki takes them whole", func(t *testing.T) {
		r := &recorder{now: time.Now}
		long := lab.TestCase{Name: strings.Repeat("é", 3000)}
		r.begin(long)
		for _, line := range r.lines(long, lab.TestResult{Verdict: lab.Inconclusive, Doubts: []string{strings.Repeat("x", 300_000), "y"}}, nil, lostError{}) {
			body, err := json.Marshal(line.Body)
			require.NoError(t, err)
			assert.Less(t, len(body), 100_000)
			assert.Less(t, len(line.Labels["test"]), 2048)
		}
	})
	t.Run("switched off - should keep nothing and say nothing", func(t *testing.T) {
		var stderr bytes.Buffer
		r := &recorder{stderr: &stderr, now: time.Now}
		r.begin(tcase)
		r.light(lab.Light{})
		r.end(tcase, lab.TestResult{}, nil)
		r.skipped([]lab.TestCase{tcase})
		assert.Empty(t, stderr.String())
	})
	t.Run("told by a test - should learn its lab and its lights, and pass them on", func(t *testing.T) {
		loki := newFakeLoki(t)
		r := &recorder{keeper: startKeeper(context.Background(), journal.Loki{BaseURL: loki.URL}), now: func() time.Time { return begun }}
		defer r.keeper.close()
		var printed []lab.Light
		opts := r.watching(lab.TestOptions{RunID: "x", Report: func(l lab.Light) { printed = append(printed, l) }})
		r.begin(tcase)
		opts.Began(ns)
		opts.Report(lab.Light{Level: lights.Blind})
		require.NoError(t, r.keeper.now(context.Background()))
		expected := labels("light")
		expected["level"] = "blind"
		assert.Equal(t, []keptLine{{Labels: expected, Body: `{"level":"blind","what":"","who":"","shows":"","next":""}`}}, loki.kept)
		assert.Equal(t, []lab.Light{{Level: lights.Blind}}, printed)
		assert.Equal(t, "x", opts.RunID)
	})
}

func TestDashboards(t *testing.T) {
	written := map[string]bool{"Time": true, "tsNs": true, "id": true}
	for _, body := range []any{resultLine{}, checkLine{}, noteLine{}, lightLine{}} {
		of := reflect.TypeOf(body)
		for i := range of.NumField() {
			written[of.Field(i).Tag.Get("json")] = true
		}
	}
	record := regexp.MustCompile(`record="([^"]*)"`)
	for _, name := range []string{"area21-tests", "area21-run"} {
		t.Run(name+" - should only ask for what a21 writes", func(t *testing.T) {
			raw, err := os.ReadFile("../../charts/observability/files/" + name + ".json")
			require.NoError(t, err)
			var board struct {
				Panels []struct {
					Title           string
					Targets         []struct{ Expr string }
					Transformations []struct {
						ID      string
						Options struct {
							IndexByName, ExcludeByName, Fields map[string]any
							ColumnField, RowField, ValueField  string
							Sort                               []struct {
								Field string
								Desc  bool
							}
						}
					}
				}
			}
			require.NoError(t, json.Unmarshal(raw, &board))
			found := record.FindAllStringSubmatch(string(bytes.ReplaceAll(raw, []byte(`\"`), []byte(`"`))), -1)
			require.NotEmpty(t, found)
			for _, match := range found {
				assert.Contains(t, []string{"result", "check", "note", "light"}, match[1])
			}
			for _, panel := range board.Panels {
				var asked []string
				for i, step := range panel.Transformations {
					o := step.Options
					asked = slices.Concat(asked, slices.Collect(maps.Keys(o.IndexByName)), slices.Collect(maps.Keys(o.ExcludeByName)), slices.Collect(maps.Keys(o.Fields)))
					if step.ID == "groupingToMatrix" {
						asked = append(asked, o.ColumnField, o.RowField, o.ValueField)
					}
					if step.ID == "groupBy" {
						assert.Equal(t, "run", panel.Transformations[i-1].Options.Sort[0].Field, "the last one must be the newest run")
						assert.False(t, panel.Transformations[i-1].Options.Sort[0].Desc)
					}
				}
				for _, field := range asked {
					field, _, _ = strings.Cut(field, " (")
					assert.True(t, written[field], "%s asks for %q", panel.Title, field)
				}
			}
		})
	}
	t.Run("one run - should ask for each kind of line", func(t *testing.T) {
		raw, err := os.ReadFile("../../charts/observability/files/area21-run.json")
		require.NoError(t, err)
		for _, kind := range []string{"result", "check", "note"} {
			assert.Contains(t, string(raw), `"expr": "{record=\"`+kind+`\", test=\"$test\", run=\"$run\"}"`)
		}
		assert.Contains(t, string(raw), `"expr": "{record=\"light\", test=\"$test\", run=\"$run\"}"`)
	})
}

func TestLineOfLight(t *testing.T) {
	at := time.Unix(1, 0)
	for _, tc := range []struct {
		name           string
		input          lab.Light
		expectedOutput journal.Line
	}{
		{name: "about the app under test - should be found by its level", input: lab.Light{Level: "harm", At: at, What: "x"}, expectedOutput: journal.Line{At: at, Labels: map[string]string{"record": "light", "level": "harm", "lab": "a21-x"}, Body: lightLine{Level: "harm", What: "x"}}},
		{name: "about another app - should not be among the lights of its level", input: lab.Light{Level: "harm", At: at, What: "x", Aside: true}, expectedOutput: journal.Line{At: at, Labels: map[string]string{"record": "light", "level": "aside", "lab": "a21-x"}, Body: lightLine{Level: "harm", What: "(aside, not about the app under test) x"}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.expectedOutput, lineOfLight(tc.input, map[string]string{"lab": "a21-x", "test": ""}))
		})
	}
}
