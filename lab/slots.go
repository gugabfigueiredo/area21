package lab

import (
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	"gopkg.in/yaml.v3"
)

// startRelay is what a test file calls the relay that its lab starts with, whichever part that is.
const startRelay = string(RoleRelay)

// slots names the part that does each job in the lab of a test file.
type slots map[Role]slotPart

// slotPart is a part named as NewParts takes it, or a part of the user's own described with the fields of a part file.
type slotPart struct {
	name      string
	described *yaml.Node
}

func (p *slotPart) UnmarshalYAML(node *yaml.Node) error {
	if node.Kind == yaml.MappingNode {
		if err := node.Decode(new(any)); err != nil {
			return err
		}
		p.described = expand(node)
		return nil
	}
	return node.Decode(&p.name)
}

func (s *slots) UnmarshalYAML(node *yaml.Node) error {
	if node.Kind != yaml.MappingNode {
		return errors.New("parts names a part for each job, such as {chain: bitcoind, shop-node: cln, wallet-node: lnd, relay: strfry}")
	}
	return node.Decode((*map[Role]slotPart)(s))
}

func (s slots) parts() (Parts, error) {
	var found []Part
	for _, slot := range slices.Sorted(maps.Keys(s)) {
		part, err := s[slot].fill(slot)
		if err != nil {
			return nil, err
		}
		found = append(found, part)
	}
	return formParts(found)
}

func (p slotPart) fill(slot Role) (Part, error) {
	if !slices.Contains(deployOrder, slot) {
		var valid []string
		for _, role := range deployOrder {
			valid = append(valid, string(role))
		}
		return Part{}, fmt.Errorf("%w: there is no slot %q (valid: %s)", ErrInvalidParts, slot, strings.Join(valid, ", "))
	}
	if p.described != nil {
		outside, err := describedPart(slot, p.described)
		if err != nil {
			return Part{}, fmt.Errorf("%w in the %s slot: %w", ErrInvalidPart, slot, err)
		}
		return Part{Name: outside.Name, Role: outside.Role, Outside: &outside}, nil
	}
	part, err := findPart(p.name)
	if err != nil {
		return Part{}, err
	}
	if part.Role != slot {
		for _, spec := range partSpecs() {
			if spec.Role == slot && spec.component() == part.component() {
				return spec, nil
			}
		}
		return Part{}, fmt.Errorf("%w: %s fills the %s slot, not %s", ErrInvalidParts, part.Name, part.Role, slot)
	}
	return part, nil
}

// resolve turns the name of the relay slot into the relay that fills it.
func (p casePart) resolve(filling string) (casePart, error) {
	name := p.Name
	if part, err := findPart(p.Part); err == nil && name == "" {
		name = part.Name
	}
	if name == startRelay {
		return p, fmt.Errorf("%w: %s stands for the relay the lab starts with; give this part another name", ErrInvalidParts, startRelay)
	}
	relays := slices.Clone(p.Relays)
	for i, name := range relays {
		var err error
		if relays[i], err = resolveRelay(name, filling); err != nil {
			return p, err
		}
	}
	hidden, err := resolveRelay(p.InFrontOf, filling)
	if err != nil {
		return p, err
	}
	p.Relays, p.InFrontOf = relays, hidden
	return p, nil
}

func resolveRelay(name, filling string) (string, error) {
	switch name = strings.TrimSpace(name); {
	case filling == "" || name == "":
		return name, nil
	case name == startRelay:
		return filling, nil
	case name == filling:
		return "", fmt.Errorf("%w: write %s instead of %s, so that the case still holds with another relay in that slot", ErrInvalidRelayOption, startRelay, name)
	}
	return name, nil
}
