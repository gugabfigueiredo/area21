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

const longestQuestion = 30 * time.Minute

// ErrInvalidQuestion reports a question file that cannot be asked.
var ErrInvalidQuestion = errors.New("invalid question")

var errLocalInQuestion = errors.New("a relay on this machine cannot be part of a question yet")

// Question is one thing to find out about an app, a wallet or a relay, with the lab it is asked in.
type Question struct {
	Text      string
	Parts     Parts
	Add       []AddOptions
	App       AddOptions
	Purchases int
	For       time.Duration
	StayOff   []lights.Level

	planned []plannedStep
	present members
	buys    int
}

type plannedStep struct {
	relay string
	step  int
	do    string
}

type questionFile struct {
	Question  string         `yaml:"question"`
	Parts     []string       `yaml:"parts"`
	Add       []questionPart `yaml:"add"`
	App       questionPart   `yaml:"app"`
	Purchases int            `yaml:"purchases"`
	For       wait.Time      `yaml:"for"`
	StayOff   []lights.Level `yaml:"stay-off"`
}

type questionPart struct {
	Part      string    `yaml:"part"`
	Name      string    `yaml:"name"`
	Relays    []string  `yaml:"relays"`
	InFrontOf string    `yaml:"in-front-of"`
	Steps     yaml.Node `yaml:"steps"`
}

// ParseQuestion reads a question file and refuses what could be known to fail before a lab starts.
func ParseQuestion(raw []byte) (Question, error) {
	var file questionFile
	dec := yaml.NewDecoder(bytes.NewReader(raw))
	dec.KnownFields(true)
	if err := dec.Decode(&file); err != nil && !errors.Is(err, io.EOF) {
		return Question{}, fmt.Errorf("%w: %w", ErrInvalidQuestion, err)
	}
	if err := dec.Decode(new(any)); !errors.Is(err, io.EOF) {
		return Question{}, fmt.Errorf("%w: a file holds one question", ErrInvalidQuestion)
	}
	q := Question{Text: strings.TrimSpace(file.Question), Purchases: file.Purchases, For: time.Duration(file.For), StayOff: file.StayOff}
	if err := q.validate(); err != nil {
		return Question{}, fmt.Errorf("%w: %w", ErrInvalidQuestion, err)
	}
	var err error
	if q.Parts, err = ParseParts(strings.Join(file.Parts, ",")); err != nil {
		return Question{}, fmt.Errorf("%w: parts: %w", ErrInvalidQuestion, err)
	}
	if q.Parts.local() != nil {
		return Question{}, fmt.Errorf("%w: parts: %w", ErrInvalidQuestion, errLocalInQuestion)
	}
	for _, part := range q.Parts {
		q.present = append(q.present, member{name: part.Name, component: part.component(), role: part.Role})
	}
	for _, part := range file.Add {
		if err := q.plan(part); err != nil {
			return Question{}, fmt.Errorf("%w: add %s: %w", ErrInvalidQuestion, part.Part, err)
		}
	}
	if err := q.planApp(file.App); err != nil {
		return Question{}, fmt.Errorf("%w: app: %w", ErrInvalidQuestion, err)
	}
	q.StayOff = andWorse(q.StayOff)
	return q, nil
}

// andWorse adds the lights that are worse than the mildest one, because a harm is never fine where a danger is not.
func andWorse(levels []lights.Level) []lights.Level {
	all := []lights.Level{lights.Watch, lights.Danger, lights.Harm}
	return all[slices.IndexFunc(all, func(level lights.Level) bool { return slices.Contains(levels, level) }):]
}

func (q Question) validate() error {
	switch {
	case q.Text == "":
		return errors.New("question says in words what you want to know; it is missing")
	case q.For <= 0 || q.For > longestQuestion:
		return fmt.Errorf("for says how long to watch after the app starts, up to %s, such as 60s", longestQuestion)
	case q.Purchases < 0:
		return errors.New("purchases cannot be negative")
	case len(q.StayOff) == 0:
		return errors.New("stay-off names the lights that should stay off, such as [danger, harm]; without any there is nothing to find")
	}
	for _, level := range q.StayOff {
		if !slices.Contains([]lights.Level{lights.Watch, lights.Danger, lights.Harm}, level) {
			return fmt.Errorf("stay-off %q is not known (valid: watch, danger, harm)", level)
		}
	}
	return nil
}

func (p questionPart) options() (AddOptions, Part, actorSteps, error) {
	opts := AddOptions{Part: p.Part, Name: p.Name, Relays: p.Relays, InFrontOf: p.InFrontOf}
	if !p.Steps.IsZero() {
		steps, err := yaml.Marshal(map[string]*yaml.Node{"steps": &p.Steps})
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

func (q *Question) plan(p questionPart) error {
	opts, part, steps, err := p.options()
	switch {
	case err != nil:
		return err
	case part.Role == RoleApp:
		return errors.New("the app has a place of its own in the file: app")
	case part.Outside != nil && part.Outside.Local != "":
		return errLocalInQuestion
	}
	if err := q.join(part, opts); err != nil {
		return err
	}
	for i, step := range steps.hostile {
		q.planned = append(q.planned, plannedStep{relay: part.Name, step: i + 1, do: string(step.Do)})
	}
	q.Add = append(q.Add, opts)
	return nil
}

func (q *Question) planApp(p questionPart) error {
	if p.Part != "" || p.Name != "" || len(p.Relays) > 0 || p.InFrontOf != "" {
		return errors.New("it takes only steps")
	}
	p.Part = AppPart
	opts, part, steps, err := p.options()
	if err != nil {
		return err
	}
	if err := q.join(part, opts); err != nil {
		return err
	}
	var pauses time.Duration
	for _, step := range steps.app {
		pauses += time.Duration(step.Wait) * time.Duration(max(step.Times, 1))
	}
	q.App, q.buys = opts, len(steps.app.Prices())
	switch {
	case pauses >= q.For:
		return fmt.Errorf("its steps wait %s before they are through, and for ends after %s", pauses, q.For)
	case q.Purchases > q.buys:
		return fmt.Errorf("its steps buy %d times, so purchases cannot be %d", q.buys, q.Purchases)
	case q.Purchases == 0:
		q.Purchases = q.buys
	}
	return nil
}

// join refuses a part that the lab would refuse at this point, and otherwise counts it as present for the next one.
func (q *Question) join(part Part, opts AddOptions) error {
	const here = "the lab of this question"
	if err := checkAddition(here, q.present, part, false); err != nil {
		return err
	}
	if _, err := chooseRelays(here, q.present, part, opts); err != nil {
		return err
	}
	q.present = append(q.present, member{name: part.Name, component: part.component(), role: part.Role})
	return nil
}
