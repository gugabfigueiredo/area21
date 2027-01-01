package lab

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"time"

	"github.com/gugabfigueiredo/area21/internal/lights"
	"github.com/gugabfigueiredo/area21/internal/wait"
	"gopkg.in/yaml.v3"
)

const (
	longestCase = 30 * time.Minute
	expectation = " - should "

	// NoLight as the worst light of a case means that none may come on.
	NoLight lights.Level = "none"
)

// ErrInvalidTests reports a file with test cases that cannot be run.
var ErrInvalidTests = errors.New("invalid test file")

var errLocalInTest = errors.New("a relay on this machine cannot be part of a test yet")

// severity has the lights that are about a part, from the mildest to the worst. Blind is not among them.
var severity = []lights.Level{NoLight, lights.Watch, lights.Danger, lights.Harm}

// TestCase is one situation for an app, a wallet and relays, with the lab it happens in and what should come of it.
type TestCase struct {
	Name     string
	Parts    Parts
	Add      []AddOptions
	App      AddOptions
	During   []PlannedOutage
	For      time.Duration
	Expected Outcome

	// Changed says what was changed after the case was read from its file.
	Changed []string

	planned []plannedStep
	present members
	buys    int
	pause   time.Duration
}

// Outcome is how a case ends: purchases that the shop was paid for, purchases that the app believes it paid for, and the worst light.
type Outcome struct {
	Paid         int
	BelievedPaid int
	WorstLight   lights.Level
}

func (o Outcome) String() string {
	return fmt.Sprintf("paid: %d, believed-paid: %d, worst-light: %s", o.Paid, o.BelievedPaid, o.WorstLight)
}

// WorseThan reports whether a worse light came on than the other outcome has.
func (o Outcome) WorseThan(other Outcome) bool {
	return slices.Index(severity, o.WorstLight) > slices.Index(severity, other.WorstLight)
}

type plannedStep struct {
	relay string
	step  int
	do    string
}

type testFile struct {
	Parts slots      `yaml:"parts"`
	For   wait.Time  `yaml:"for"`
	Cases []caseFile `yaml:"cases"`
}

type caseFile struct {
	Name     string       `yaml:"name"`
	Add      []casePart   `yaml:"add"`
	App      yaml.Node    `yaml:"app"`
	Wallet   string       `yaml:"wallet"`
	During   []outageFile `yaml:"during"`
	Expected expectedFile `yaml:"expected"`
}

type expectedFile struct {
	Paid         *int         `yaml:"paid"`
	BelievedPaid *int         `yaml:"believed-paid"`
	WorstLight   lights.Level `yaml:"worst-light"`
}

type casePart struct {
	Part      string    `yaml:"part"`
	Name      string    `yaml:"name"`
	Relays    []string  `yaml:"relays"`
	Node      string    `yaml:"node"`
	Wallet    string    `yaml:"wallet"`
	InFrontOf string    `yaml:"in-front-of"`
	Hold      wait.Time `yaml:"hold"`
	Steps     yaml.Node `yaml:"steps"`
}

// ParseTestCases reads a file with test cases and refuses what could be known to fail before a lab starts.
func ParseTestCases(raw []byte) ([]TestCase, error) {
	cases, err := parseTestCases(raw)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrInvalidTests, err)
	}
	return cases, nil
}

func parseTestCases(raw []byte) ([]TestCase, error) {
	var file testFile
	dec := yaml.NewDecoder(bytes.NewReader(raw))
	dec.KnownFields(true)
	if err := dec.Decode(&file); err != nil && !errors.Is(err, io.EOF) {
		return nil, err
	}
	if err := dec.Decode(new(any)); !errors.Is(err, io.EOF) {
		return nil, errors.New("only one YAML document fits in a file; put every case under cases")
	}
	var numbers yaml.Node
	if err := yaml.Unmarshal(raw, &numbers); err != nil {
		return nil, err
	}
	if err := checkNumbers(&numbers); err != nil {
		return nil, err
	}
	limit := time.Duration(file.For)
	switch {
	case limit <= 0 || limit > longestCase:
		return nil, fmt.Errorf("for says how long to watch each case after its app starts, up to %s, such as 60s", longestCase)
	case len(file.Cases) == 0:
		return nil, errors.New("cases is empty; there is nothing to test")
	}
	parts, err := file.Parts.parts()
	if err != nil {
		return nil, fmt.Errorf("parts: %w", err)
	}
	if parts.local() != nil {
		return nil, fmt.Errorf("parts: %w", errLocalInTest)
	}
	var out []TestCase
	for i, one := range file.Cases {
		tc, err := one.testCase(parts, limit)
		if err != nil {
			return nil, fmt.Errorf("case %d (%q): %w", i+1, one.Name, err)
		}
		if slices.ContainsFunc(out, func(other TestCase) bool { return other.Name == tc.Name }) {
			return nil, fmt.Errorf("case %d (%q): another case has this name", i+1, one.Name)
		}
		out = append(out, tc)
	}
	return out, nil
}

func (f caseFile) testCase(parts Parts, limit time.Duration) (TestCase, error) {
	tc := TestCase{Name: strings.TrimSpace(f.Name), Parts: parts, For: limit}
	scenario, expected, found := strings.Cut(tc.Name, expectation)
	if !found || strings.TrimSpace(scenario) == "" || strings.TrimSpace(expected) == "" {
		return TestCase{}, errors.New(`name has the form "<scenario> - should <expectation>"`)
	}
	for _, part := range parts {
		used, _ := usedRole(part)
		tc.present = append(tc.present, member{name: part.Name, component: part.component(), role: part.Role, uses: parts.Filling(used)})
	}
	for _, part := range f.Add {
		part, err := part.resolve(parts.Filling(RoleRelay))
		if err != nil {
			return TestCase{}, fmt.Errorf("add %s: %w", part.Part, err)
		}
		if err := tc.plan(part); err != nil {
			return TestCase{}, fmt.Errorf("add %s: %w", part.Part, err)
		}
	}
	if err := tc.planApp(casePart{Part: AppPart, Wallet: f.Wallet, Steps: f.App}); err != nil {
		return TestCase{}, fmt.Errorf("app: %w", err)
	}
	if err := tc.planOutages(f.During); err != nil {
		return TestCase{}, fmt.Errorf("during %w", err)
	}
	var err error
	if tc.Expected, err = f.Expected.outcome(tc.buys); err != nil {
		return TestCase{}, fmt.Errorf("expected: %w", err)
	}
	return tc, nil
}

func (e expectedFile) outcome(buys int) (Outcome, error) {
	switch {
	case e.Paid == nil || e.BelievedPaid == nil || e.WorstLight == "":
		return Outcome{}, errors.New("it needs paid, believed-paid and worst-light, such as {paid: 1, believed-paid: 1, worst-light: none}")
	case *e.Paid < 0 || *e.Paid > buys || *e.BelievedPaid < 0 || *e.BelievedPaid > buys:
		return Outcome{}, fmt.Errorf("paid and believed-paid count purchases, and the steps of the app make %d", buys)
	case !slices.Contains([]lights.Level{NoLight, lights.Watch, lights.Danger}, e.WorstLight):
		return Outcome{}, fmt.Errorf("worst-light %q is not known (valid: none, watch, danger)", e.WorstLight)
	case *e.Paid != *e.BelievedPaid && e.WorstLight != lights.Danger:
		return Outcome{}, errors.New("an app that is wrong about a payment is a danger, so worst-light has to be danger when paid and believed-paid differ")
	}
	return Outcome{Paid: *e.Paid, BelievedPaid: *e.BelievedPaid, WorstLight: e.WorstLight}, nil
}

func (p casePart) options() (AddOptions, Part, actorSteps, error) {
	opts := AddOptions{Part: p.Part, Name: p.Name, Relays: p.Relays, Node: p.Node, Wallet: p.Wallet, InFrontOf: p.InFrontOf, Hold: time.Duration(p.Hold)}
	if !p.Steps.IsZero() {
		var plain any
		if err := p.Steps.Decode(&plain); err != nil {
			return AddOptions{}, Part{}, actorSteps{}, err
		}
		steps, err := yaml.Marshal(map[string]any{"steps": plain})
		if err != nil {
			return AddOptions{}, Part{}, actorSteps{}, err
		}
		opts.Steps = steps
	}
	part, err := findPart(p.Part)
	if err != nil {
		return AddOptions{}, Part{}, actorSteps{}, err
	}
	if part, err = part.called(p.Name); err != nil {
		return AddOptions{}, Part{}, actorSteps{}, err
	}
	steps, err := readSteps(part, opts)
	return opts, part, steps, err
}

func (tc *TestCase) plan(p casePart) error {
	opts, part, steps, err := p.options()
	switch {
	case err != nil:
		return err
	case part.Name == AppPart:
		return errors.New("the app under test has a place of its own in the case: app; give another app a name")
	case part.Outside != nil && part.Outside.Local != "":
		return errLocalInTest
	}
	if err := tc.join(part, opts); err != nil {
		return err
	}
	for i, step := range steps.hostile {
		tc.planned = append(tc.planned, plannedStep{relay: part.Name, step: i + 1, do: string(step.Do)})
	}
	tc.Add = append(tc.Add, opts)
	return nil
}

func (tc *TestCase) planApp(p casePart) error {
	opts, part, steps, err := p.options()
	if err != nil {
		return err
	}
	if err := tc.join(part, opts); err != nil {
		return err
	}
	if pauses := steps.app.Pauses(); pauses >= tc.For {
		return fmt.Errorf("its steps wait %s before they are through, and for ends after %s", pauses, tc.For)
	}
	tc.App, tc.buys, tc.pause = opts, len(steps.app.Prices()), time.Duration(steps.app[0].Wait)
	return nil
}

// join refuses a part that the lab would refuse at this point, and otherwise counts it as present for the next one.
func (tc *TestCase) join(part Part, opts AddOptions) error {
	const here = "the lab of this case"
	if err := checkAddition(here, tc.present, part, false); err != nil {
		return err
	}
	if _, err := chooseRelays(here, tc.present, part, opts); err != nil {
		return err
	}
	used, err := chooseUsed(here, tc.present, part, opts)
	if err != nil {
		return err
	}
	tc.present = append(tc.present, member{name: part.Name, component: part.component(), role: part.Role, uses: used.name})
	return nil
}
