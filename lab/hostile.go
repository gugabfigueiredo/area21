package lab

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"

	"github.com/gugabfigueiredo/area21/internal/app"
	"github.com/gugabfigueiredo/area21/internal/hostile"
	"gopkg.in/yaml.v3"
)

const (
	// HostileRelay is the part that stands in front of an honest relay and works against its users.
	HostileRelay = "hostile-relay"

	hostileImageRepo = "area21/hostile-relay"
)

// ErrInvalidSteps reports a steps file that an actor cannot follow.
var ErrInvalidSteps = errors.New("invalid steps")

type actorSteps struct {
	hostile hostile.Steps
	app     app.Steps
}

func readSteps(part Part, opts AddOptions) (actorSteps, error) {
	var steps actorSteps
	if err := checkHold(part, opts.Hold); err != nil {
		return steps, err
	}
	if part.component() != HostileRelay && opts.InFrontOf != "" {
		return steps, fmt.Errorf("%w: --in-front-of is for %s, not for %s", ErrInvalidRelayOption, HostileRelay, part.Name)
	}
	switch part.component() {
	case HostileRelay:
		if err := decodeSteps(opts.Steps, &steps.hostile); err != nil {
			return steps, err
		}
		if opts.Steps != nil && len(steps.hostile) == 0 {
			return steps, fmt.Errorf("%w: the file has none; leave it out for a relay that passes everything on", ErrInvalidSteps)
		}
	case AppPart:
		if err := decodeSteps(opts.Steps, &steps.app); err != nil {
			return steps, err
		}
		if len(steps.app) == 0 {
			return steps, fmt.Errorf("%w: %s does only what its steps say; give it a file with at least one, such as `steps: [{pay: 21}]`", ErrInvalidSteps, AppPart)
		}
	default:
		if len(opts.Steps) > 0 {
			return steps, fmt.Errorf("%w: only %s follow steps, not %s", ErrInvalidSteps, HostileRelay+" and "+AppPart, part.Name)
		}
	}
	return steps, nil
}

func decodeSteps[S interface{ Validate() error }](raw []byte, steps *S) error {
	var file struct {
		Steps S `yaml:"steps"`
	}
	dec := yaml.NewDecoder(bytes.NewReader(raw))
	dec.KnownFields(true)
	if err := dec.Decode(&file); err != nil && !errors.Is(err, io.EOF) {
		return fmt.Errorf("%w: %w", ErrInvalidSteps, err)
	}
	if err := dec.Decode(new(any)); !errors.Is(err, io.EOF) {
		return fmt.Errorf("%w: a steps file holds one document", ErrInvalidSteps)
	}
	var numbers yaml.Node
	if err := yaml.Unmarshal(raw, &numbers); err != nil {
		return fmt.Errorf("%w: %w", ErrInvalidSteps, err)
	}
	if err := checkNumbers(&numbers); err != nil {
		return fmt.Errorf("%w: %w", ErrInvalidSteps, err)
	}
	if err := file.Steps.Validate(); err != nil {
		return fmt.Errorf("%w: %w", ErrInvalidSteps, err)
	}
	*steps = file.Steps
	return nil
}

func chooseHidden(ns string, present members, part Part, asked string) ([]string, error) {
	relays := present.relays()
	switch asked = strings.TrimSpace(asked); {
	case len(relays) == 0:
		return nil, fmt.Errorf("%w: %s stands in front of a relay, and %s has none; add one first", ErrInvalidRelayOption, part.Name, ns)
	case asked == "" && len(relays) > 1:
		return nil, fmt.Errorf("%w: %s has several relays; say which one %s hides with --in-front-of (one of %s)", ErrInvalidRelayOption, ns, part.Name, strings.Join(relays.names(), ", "))
	case asked == "":
		asked = relays[0].name
	}
	if _, ok := relays.named(asked); !ok {
		return nil, fmt.Errorf("%w: %s has no relay called %q (it has: %s)", ErrInvalidRelayOption, ns, asked, strings.Join(relays.names(), ", "))
	}
	if relays.leadsTo(asked, part.Name) {
		return nil, fmt.Errorf("%w: %s stands in front of %s already, so the two would only call each other", ErrInvalidRelayOption, asked, part.Name)
	}
	return []string{asked}, nil
}

func (ms members) leadsTo(from, name string) bool {
	for range ms {
		if slices.Contains(ms.usingRelay(name), from) {
			return true
		}
		i := slices.IndexFunc(ms, func(m member) bool { return slices.Contains(ms.usingRelay(m.name), from) })
		if i < 0 {
			return false
		}
		from = ms[i].name
	}
	return false
}

func hostilePart(name, hidden string, steps hostile.Steps) (*OutsidePart, error) {
	raw, err := json.Marshal(steps)
	if err != nil {
		return nil, fmt.Errorf("encode steps: %w", err)
	}
	return &OutsidePart{
		Name: name, Role: RoleRelay, Port: hostile.Port, hostile: true,
		Env: map[string]string{hostile.UpstreamEnv: RelayURL(hidden), hostile.StepsEnv: string(raw)},
	}, nil
}
