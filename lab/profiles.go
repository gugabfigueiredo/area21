package lab

import (
	"errors"
	"fmt"
	"slices"
	"strings"
)

// Profile is a named list of the roles a lab fills.
type Profile string

const (
	ProfileNone      Profile = "none"
	ProfileCore      Profile = "core"
	ProfileBitcoin   Profile = "bitcoin"
	ProfileNostr     Profile = "nostr"
	ProfileLightning Profile = "lightning"
	ProfileZaps      Profile = "zaps"
	ProfileNWC       Profile = "nwc"
)

// RelayVariant selects which Nostr relay implementation backs nostr-relay.
type RelayVariant string

const (
	RelayStrfry  RelayVariant = "strfry"
	RelayNostrRS RelayVariant = "nostr-rs-relay"
	RelayKhatru  RelayVariant = "khatru"
)

var relayVariants = []RelayVariant{RelayStrfry, RelayNostrRS, RelayKhatru}

var profiles = []struct {
	name  Profile
	roles []Role
}{
	{name: ProfileNone},
	{name: ProfileCore, roles: []Role{RoleChain, RoleShopNode, RoleRelay}},
	{name: ProfileBitcoin, roles: []Role{RoleChain}},
	{name: ProfileNostr, roles: []Role{RoleRelay}},
	{name: ProfileLightning, roles: []Role{RoleChain, RoleShopNode, RoleWalletNode}},
	{name: ProfileZaps, roles: []Role{RoleChain, RoleShopNode, RoleWalletNode, RoleRelay, RoleZap}},
	{name: ProfileNWC, roles: []Role{RoleChain, RoleShopNode, RoleWalletNode, RoleRelay, RoleWallet}},
}

var (
	ErrUnknownProfile      = errors.New("unknown profile")
	ErrUnknownRelayVariant = errors.New("unknown relay variant")
)

// ParseProfile validates a profile name, defaulting empty to ProfileNone.
func ParseProfile(raw string) (Profile, error) {
	name := Profile(strings.ToLower(strings.TrimSpace(raw)))
	if name == "" {
		return ProfileNone, nil
	}
	var valid []string
	for _, profile := range profiles {
		if profile.name == name {
			return name, nil
		}
		valid = append(valid, string(profile.name))
	}
	return "", fmt.Errorf("%w: %q (valid: %s)", ErrUnknownProfile, raw, strings.Join(valid, ", "))
}

// ParseRelayVariant validates a relay variant name, defaulting empty to RelayStrfry.
// A reference to a relay of the user's own is returned as it is.
func ParseRelayVariant(raw string) (RelayVariant, error) {
	if ref := strings.TrimSpace(raw); isOutsideReference(ref) {
		return RelayVariant(ref), nil
	}
	name := RelayVariant(strings.ToLower(strings.TrimSpace(raw)))
	if name == "" {
		return RelayStrfry, nil
	}
	var valid []string
	for _, relay := range relayVariants {
		if relay == name {
			return name, nil
		}
		valid = append(valid, string(relay))
	}
	return "", fmt.Errorf("%w: %q (valid: %s, %s)", ErrUnknownRelayVariant, raw, strings.Join(valid, ", "), referenceForms)
}

// Has reports whether the profile fills role.
func (p Profile) Has(role Role) bool {
	return slices.Contains(p.roles(), role)
}

// Parts lists the parts of the profile, with relay and wallet in the roles they fill.
func (p Profile) Parts(relay RelayVariant, wallet WalletVariant) (Parts, error) {
	roles := p.roles()
	if isOutsideReference(string(relay)) && !p.Has(RoleRelay) {
		return nil, fmt.Errorf("%w: profile %s has no relay, so %s would not be used", ErrInvalidParts, p, relay)
	}
	if len(roles) == 0 {
		return nil, nil
	}
	specs := partSpecs()
	var names []string
	for _, role := range roles {
		switch role {
		case RoleRelay:
			names = append(names, string(relay))
		case RoleWallet:
			names = append(names, string(wallet))
		default:
			i := slices.IndexFunc(specs, func(s Part) bool { return s.Role == role })
			names = append(names, specs[i].Name)
		}
	}
	return NewParts(names...)
}

func (p Profile) roles() []Role {
	for _, profile := range profiles {
		if profile.name == p {
			return profile.roles
		}
	}
	return nil
}
