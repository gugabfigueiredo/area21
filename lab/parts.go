package lab

import (
	"errors"
	"fmt"
	"slices"
	"strings"
)

// Part names one thing a lab can deploy; it is also the name of its component in versions.yaml.
type Part string

// Role is what a part does in a lab. At most one part fills each role.
type Role string

const (
	RoleChain  Role = "chain"
	RoleCLN    Role = "cln"
	RoleLND    Role = "lnd"
	RoleRelay  Role = "relay"
	RoleZap    Role = "zap"
	RoleWallet Role = "wallet"
)

// ErrInvalidParts reports a list of parts that cannot form a lab.
var ErrInvalidParts = errors.New("invalid parts")

type partSpec struct {
	name  Part
	role  Role
	needs []Role
}

func partSpecs() []partSpec {
	specs := []partSpec{
		{name: "bitcoind", role: RoleChain},
		{name: "cln", role: RoleCLN, needs: []Role{RoleChain}},
		{name: lndNode, role: RoleLND, needs: []Role{RoleChain, RoleCLN}},
	}
	for _, relay := range relayVariants {
		specs = append(specs, partSpec{name: Part(relay), role: RoleRelay})
	}
	specs = append(specs, partSpec{name: zapNode, role: RoleZap, needs: []Role{RoleLND, RoleRelay}})
	for _, wallet := range WalletVariants() {
		specs = append(specs, partSpec{name: Part(wallet), role: RoleWallet, needs: []Role{RoleLND, RoleRelay}})
	}
	return specs
}

// Parts is the set of parts of one lab, in the order they are deployed.
type Parts []Part

// NewParts checks that names can form a lab and puts them in the order they are deployed.
func NewParts(names ...Part) (Parts, error) {
	if len(names) == 0 {
		return nil, fmt.Errorf("%w: the list is empty", ErrInvalidParts)
	}
	specs := partSpecs()
	filled := make(map[Role]Part, len(names))
	for _, name := range names {
		i := slices.IndexFunc(specs, func(s partSpec) bool { return s.name == name })
		if i < 0 {
			return nil, fmt.Errorf("%w: unknown part %q (valid: %s)", ErrInvalidParts, name, joinParts(PartNames()))
		}
		role := specs[i].role
		if other, taken := filled[role]; taken {
			if other == name {
				return nil, fmt.Errorf("%w: %s is listed twice", ErrInvalidParts, name)
			}
			return nil, fmt.Errorf("%w: %s and %s both fill the %s role", ErrInvalidParts, other, name, role)
		}
		filled[role] = name
	}

	var parts Parts
	var missing []string
	for _, spec := range specs {
		if filled[spec.role] != spec.name {
			continue
		}
		parts = append(parts, spec.name)
		for _, need := range spec.needs {
			if _, ok := filled[need]; !ok {
				missing = append(missing, fmt.Sprintf("%s needs %s", spec.name, describeRole(specs, need)))
			}
		}
	}
	if len(missing) > 0 {
		return nil, fmt.Errorf("%w: %s", ErrInvalidParts, strings.Join(missing, "; "))
	}
	return parts, nil
}

// ParseParts reads a comma-separated list of part names.
func ParseParts(raw string) (Parts, error) {
	if strings.TrimSpace(raw) == "" {
		return NewParts()
	}
	var names []Part
	for name := range strings.SplitSeq(raw, ",") {
		names = append(names, Part(strings.ToLower(strings.TrimSpace(name))))
	}
	return NewParts(names...)
}

// PartNames lists every part a lab can deploy.
func PartNames() []Part {
	specs := partSpecs()
	names := make([]Part, 0, len(specs))
	for _, spec := range specs {
		names = append(names, spec.name)
	}
	return names
}

// Filling returns the part that fills role, or "" when none does.
func (p Parts) Filling(role Role) Part {
	for _, spec := range partSpecs() {
		if spec.role == role && slices.Contains(p, spec.name) {
			return spec.name
		}
	}
	return ""
}

// Has reports whether a part fills role.
func (p Parts) Has(role Role) bool {
	return p.Filling(role) != ""
}

// Components lists the names of the parts as they appear in versions.yaml.
func (p Parts) Components() []string {
	var out []string
	for _, name := range p {
		out = append(out, string(name))
	}
	return out
}

func (p Parts) String() string {
	return strings.Join(p.Components(), ",")
}

func describeRole(specs []partSpec, role Role) string {
	var fits []Part
	for _, spec := range specs {
		if spec.role == role {
			fits = append(fits, spec.name)
		}
	}
	if len(fits) == 1 {
		return string(fits[0])
	}
	return fmt.Sprintf("a %s (%s)", role, joinParts(fits))
}

func joinParts(names []Part) string {
	return strings.Join(Parts(names).Components(), ", ")
}
