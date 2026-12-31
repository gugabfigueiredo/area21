package lab

import (
	"cmp"
	"errors"
	"fmt"
	"strings"
)

// Part is one thing a lab can deploy. Its name is also its component in versions.yaml and on the scorecard.
// Component is set when Name is one the user gave with AddOptions.Name.
type Part struct {
	Name      string
	Component string
	Role      Role
	Needs     []Role
	Outside   *OutsidePart
}

func (p Part) component() string { return cmp.Or(p.Component, p.Name) }

// Role is what a part does in a lab. A lab starts with at most one part for each, and Add takes more of those in named.
type Role string

const (
	RoleChain      Role = "chain"
	RoleShopNode   Role = "shop-node"
	RoleWalletNode Role = "wallet-node"
	RoleRelay      Role = "relay"
	RoleZap        Role = "zap"
	RoleWallet     Role = "wallet"
	RoleApp        Role = "app"
)

// named has the roles of which a lab can have many, each part with a name of its own.
var named = []Role{RoleWalletNode, RoleRelay, RoleWallet, RoleApp}

var deployOrder = []Role{RoleChain, RoleShopNode, RoleWalletNode, RoleRelay, RoleZap, RoleWallet, RoleApp}

// ErrInvalidParts reports a list of parts that cannot form a lab.
var ErrInvalidParts = errors.New("invalid parts")

func partSpecs() []Part {
	specs := []Part{
		{Name: "bitcoind", Role: RoleChain},
		{Name: "cln", Role: RoleShopNode, Needs: []Role{RoleChain}},
		{Name: lndNode, Role: RoleWalletNode, Needs: []Role{RoleChain}},
	}
	for _, relay := range relayVariants {
		specs = append(specs, Part{Name: string(relay), Role: RoleRelay})
	}
	specs = append(specs, Part{Name: zapNode, Role: RoleZap, Needs: []Role{RoleWalletNode, RoleRelay}})
	for _, wallet := range WalletVariants() {
		specs = append(specs, Part{Name: string(wallet), Role: RoleWallet, Needs: []Role{RoleWalletNode, RoleRelay}})
	}
	return specs
}

// actorSpecs lists the parts that play somebody. They join a running lab, and versions.yaml has no image of them.
func actorSpecs() []Part {
	return []Part{
		{Name: HostileRelay, Role: RoleRelay},
		{Name: AppPart, Role: RoleApp, Needs: []Role{RoleShopNode, RoleWallet}},
	}
}

func knownSpecs() []Part { return append(partSpecs(), actorSpecs()...) }

// Parts is the set of parts of one lab, in the order they are deployed.
type Parts []Part

// NewParts checks that names can form a lab and puts them in the order they are deployed.
// A name is a part area21 ships, image:<image>, build:<folder> or the path of a part file.
func NewParts(names ...string) (Parts, error) {
	var found []Part
	for _, name := range names {
		part, err := findPart(name)
		if err != nil {
			return nil, err
		}
		found = append(found, part)
	}
	return formParts(found)
}

func formParts(found []Part) (Parts, error) {
	if len(found) == 0 {
		return nil, fmt.Errorf("%w: the list is empty", ErrInvalidParts)
	}
	filled := make(map[Role]Part, len(found))
	for _, part := range found {
		switch part.Name {
		case HostileRelay:
			return nil, fmt.Errorf("%w: %s stands in front of a relay that runs; add it to the running lab", ErrInvalidParts, HostileRelay)
		case AppPart:
			return nil, fmt.Errorf("%w: %s uses a wallet that runs; add it to the running lab", ErrInvalidParts, AppPart)
		}
		if other, taken := filled[part.Role]; taken {
			if other.Name == part.Name {
				return nil, fmt.Errorf("%w: %s is listed twice", ErrInvalidParts, part.Name)
			}
			if part.Role == RoleRelay {
				return nil, fmt.Errorf("%w: a lab starts with one relay, got %s and %s; add the others to the running lab", ErrInvalidParts, other.Name, part.Name)
			}
			return nil, fmt.Errorf("%w: %s and %s both fill the %s role", ErrInvalidParts, other.Name, part.Name, part.Role)
		}
		filled[part.Role] = part
	}

	var parts Parts
	var missing []string
	for _, role := range deployOrder {
		part, ok := filled[role]
		if !ok {
			continue
		}
		parts = append(parts, part)
		for _, need := range part.Needs {
			if _, ok := filled[need]; !ok {
				missing = append(missing, fmt.Sprintf("%s needs %s", part.Name, describeRole(need)))
			}
		}
	}
	if len(missing) > 0 {
		return nil, fmt.Errorf("%w: %s", ErrInvalidParts, strings.Join(missing, "; "))
	}
	return parts, nil
}

func findPart(raw string) (Part, error) {
	raw = strings.TrimSpace(raw)
	if isOutsideReference(raw) {
		outside, err := parseOutsidePart(raw)
		if err != nil {
			return Part{}, err
		}
		return Part{Name: outside.Name, Role: outside.Role, Outside: &outside}, nil
	}
	name := strings.ToLower(raw)
	for _, spec := range knownSpecs() {
		if spec.Name == name {
			return spec, nil
		}
	}
	return Part{}, fmt.Errorf("%w: unknown part %q (valid: %s, %s)", ErrInvalidParts, raw, strings.Join(PartNames(), ", "), referenceForms)
}

// ParseParts reads a comma-separated list of parts, each as NewParts takes it.
func ParseParts(raw string) (Parts, error) {
	if strings.TrimSpace(raw) == "" {
		return NewParts()
	}
	return NewParts(strings.Split(raw, ",")...)
}

// ParsePart reads one part without asking for what it needs.
func ParsePart(raw string) (Parts, error) {
	part, err := findPart(raw)
	if err != nil {
		return nil, err
	}
	return Parts{part}, nil
}

// ActorNames lists the parts that play somebody and join a running lab.
func ActorNames() []string {
	return Parts(actorSpecs()).Components()
}

// PartNames lists every part area21 ships.
func PartNames() []string {
	return Parts(partSpecs()).Components()
}

// Filling returns the name of the part that fills role, or "" when none does.
func (p Parts) Filling(role Role) string {
	for _, part := range p {
		if part.Role == role {
			return part.Name
		}
	}
	return ""
}

// Has reports whether a part fills role.
func (p Parts) Has(role Role) bool {
	return p.Filling(role) != ""
}

// Outside lists the parts that area21 does not ship.
func (p Parts) Outside() []OutsidePart {
	var out []OutsidePart
	for _, part := range p {
		if part.Outside != nil {
			out = append(out, *part.Outside)
		}
	}
	return out
}

func (p Parts) local() *OutsidePart {
	for _, part := range p {
		if part.Outside != nil && part.Outside.Local != "" {
			return part.Outside
		}
	}
	return nil
}

// Components lists the component of each part in versions.yaml.
func (p Parts) Components() []string {
	var out []string
	for _, part := range p {
		out = append(out, part.component())
	}
	return out
}

func (p Parts) String() string {
	var names []string
	for _, part := range p {
		names = append(names, part.Name)
	}
	return strings.Join(names, ",")
}

func describeRole(role Role) string {
	var fits []string
	for _, spec := range partSpecs() {
		if spec.Role == role {
			fits = append(fits, spec.Name)
		}
	}
	if len(fits) == 1 {
		return fits[0]
	}
	return fmt.Sprintf("a %s (%s)", role, strings.Join(fits, ", "))
}
