package lab

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"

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

func readSteps(part Part, opts AddOptions) (hostile.Steps, error) {
	if part.component() != HostileRelay {
		if opts.InFrontOf != "" || len(opts.Steps) > 0 {
			return nil, fmt.Errorf("%w: --in-front-of and --steps are for %s, not for %s", ErrInvalidRelayOption, HostileRelay, part.Name)
		}
		return nil, nil
	}
	var file struct {
		Steps hostile.Steps `yaml:"steps"`
	}
	dec := yaml.NewDecoder(bytes.NewReader(opts.Steps))
	dec.KnownFields(true)
	if err := dec.Decode(&file); err != nil && !errors.Is(err, io.EOF) {
		return nil, fmt.Errorf("%w: %w", ErrInvalidSteps, err)
	}
	if err := dec.Decode(new(any)); !errors.Is(err, io.EOF) {
		return nil, fmt.Errorf("%w: a steps file holds one document", ErrInvalidSteps)
	}
	if err := file.Steps.Validate(); err != nil {
		return nil, fmt.Errorf("%w: %w", ErrInvalidSteps, err)
	}
	if opts.Steps != nil && len(file.Steps) == 0 {
		return nil, fmt.Errorf("%w: the file has none; leave it out for a relay that passes everything on", ErrInvalidSteps)
	}
	return file.Steps, nil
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
