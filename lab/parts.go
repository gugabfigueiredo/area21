package lab

import (
	"cmp"
	"errors"
	"fmt"
	"slices"
	"strings"
)

// Part is one thing a lab can deploy. Its name is also its component in versions.yaml and on the scorecard.
// Component is set when Name is another one, as the user gave it with AddOptions.Name or as area21 does for a node in the other place.
type Part struct {
	Name      string
	Component string
	Role      Role
	Needs     []Role
	Outside   *OutsidePart
}

func (p Part) component() string { return cmp.Or(p.Component, p.Name) }

// standsIn tells whether pods with this role label are parts like p. A part without the label is in the place its software has by default.
func (p Part) standsIn(role Role) bool {
	return role == p.Role || role == "" && p.Component == ""
}

// Role is what a part does in a lab. A lab starts with at most one part for each, and Add takes more of those in named.
type Role string

const (
	RoleChain      Role = "chain"
	RoleShopNode   Role = "shop-node"
	RoleWalletNode Role = "wallet-node"
	RoleRelay      Role = "relay"
	RoleZap        Role = "zap"
	RoleWallet     Role = "wallet"
	RoleShop       Role = "shop"
	RoleApp        Role = "app"
)

// named has the roles of which a lab can have many, each part with a name of its own.
var named = []Role{RoleWalletNode, RoleRelay, RoleWallet, RoleApp}

var deployOrder = []Role{RoleChain, RoleShopNode, RoleWalletNode, RoleRelay, RoleZap, RoleWallet, RoleShop, RoleApp}

// ErrInvalidParts reports a list of parts that cannot form a lab.
var ErrInvalidParts = errors.New("invalid parts")

func partSpecs() []Part {
	specs := []Part{
		{Name: "bitcoind", Role: RoleChain},
		{Name: clnNode, Role: RoleShopNode, Needs: []Role{RoleChain}},
		{Name: lndNode, Role: RoleWalletNode, Needs: []Role{RoleChain}},
		{Name: lndShopNode, Component: lndNode, Role: RoleShopNode, Needs: []Role{RoleChain}},
		{Name: clnWalletNode, Component: clnNode, Role: RoleWalletNode, Needs: []Role{RoleChain}},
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
		{Name: WaitingShop, Role: RoleShop, Needs: []Role{RoleShopNode}},
		{Name: AppPart, Role: RoleApp, Needs: []Role{RoleShopNode, RoleWallet}},
	}
}

func knownSpecs() []Part { return append(partSpecs(), actorSpecs()...) }

// Parts is the set of parts of one lab, in the order they are deployed.
type Parts []Part

// NewParts checks that names can form a lab and puts them in the order they are deployed.
// A name is a part area21 ships, image:<image>, build:<folder> or the path of a part file. A slot in front of it,
// as in shop-node=lnd, gives the part that place.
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
		case WaitingShop:
			return nil, fmt.Errorf("%w: %s sells for a node that runs; add it to the running lab", ErrInvalidParts, WaitingShop)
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
				missing = append(missing, fmt.Sprintf("%s needs %s", part.Name, part.describeNeed(need)))
			}
		}
	}
	if len(missing) > 0 {
		return nil, fmt.Errorf("%w: %s", ErrInvalidParts, strings.Join(missing, "; "))
	}
	if zap, ok := filled[RoleZap]; ok && filled[RoleWalletNode].component() != lndNode {
		return nil, fmt.Errorf("%w: %s works with lnd only, not with %s", ErrInvalidParts, zap.Name, filled[RoleWalletNode].Name)
	}
	return parts, nil
}

func findPart(raw string) (Part, error) {
	raw = strings.TrimSpace(raw)
	if slot, name, ok := strings.Cut(raw, "="); ok && slices.Contains(deployOrder, Role(slot)) {
		return slotPart{name: name}.fill(Role(slot))
	}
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

// PartNames lists every part area21 ships, each once, in the place it takes when none is named.
func PartNames() []string {
	var out []string
	for _, spec := range partSpecs() {
		if spec.Component == "" {
			out = append(out, spec.Name)
		}
	}
	return out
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

// Software returns the component of the part that fills role, or "" when none does.
func (p Parts) Software(role Role) string {
	for _, part := range p {
		if part.Role == role {
			return part.component()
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

// describeNeed names what can fill a role for this part. The zap service holds a macaroon, which only lnd has.
func (p Part) describeNeed(role Role) string {
	if p.Role == RoleZap && role == RoleWalletNode {
		return lndNode
	}
	return describeRole(role)
}

func describeRole(role Role) string {
	var fits []string
	for _, spec := range partSpecs() {
		switch {
		case spec.Role != role:
		case spec.Component != "":
			fits = append(fits, string(role)+"="+spec.Component)
		default:
			fits = append(fits, spec.Name)
		}
	}
	if len(fits) == 1 {
		return fits[0]
	}
	if role == RoleShopNode || role == RoleWalletNode {
		return strings.Join(fits, " or ")
	}
	return fmt.Sprintf("a %s (%s)", role, strings.Join(fits, ", "))
}
