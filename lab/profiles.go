package lab

import (
	"errors"
	"fmt"
	"strings"
)

// Profile selects which group of Helm modules to deploy into a namespace.
type Profile string

const (
	ProfileNone      Profile = "none"
	ProfileCore      Profile = "core"
	ProfileBitcoin   Profile = "bitcoin"
	ProfileNostr     Profile = "nostr"
	ProfileLightning Profile = "lightning"
)

// RelayVariant selects which Nostr relay implementation backs nostr-relay.
type RelayVariant string

const (
	RelayStrfry  RelayVariant = "strfry"
	RelayNostrRS RelayVariant = "nostr-rs-relay"
	RelayKhatru  RelayVariant = "khatru"
)

var (
	ErrUnknownProfile      = errors.New("unknown profile")
	ErrUnknownRelayVariant = errors.New("unknown relay variant")
)

// ParseProfile validates a profile name, defaulting empty to ProfileNone.
func ParseProfile(raw string) (Profile, error) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "", "none":
		return ProfileNone, nil
	case "core":
		return ProfileCore, nil
	case "bitcoin":
		return ProfileBitcoin, nil
	case "nostr":
		return ProfileNostr, nil
	case "lightning":
		return ProfileLightning, nil
	default:
		return "", fmt.Errorf("%w: %q (valid: none, core, bitcoin, nostr, lightning)", ErrUnknownProfile, raw)
	}
}

// Components lists the manifest components the profile deploys with relay.
func (p Profile) Components(relay RelayVariant) []string {
	var out []string
	if p.HasBitcoind() {
		out = append(out, "bitcoind")
	}
	if p.HasCLN() {
		out = append(out, "cln")
	}
	if p.HasLND() {
		out = append(out, "lnd")
	}
	if p.HasRelay() {
		out = append(out, string(relay))
	}
	return out
}

// ParseRelayVariant validates a relay variant name, defaulting empty to RelayStrfry.
func ParseRelayVariant(raw string) (RelayVariant, error) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "", "strfry":
		return RelayStrfry, nil
	case "nostr-rs-relay":
		return RelayNostrRS, nil
	case "khatru":
		return RelayKhatru, nil
	default:
		return "", fmt.Errorf("%w: %q (valid: strfry, nostr-rs-relay, khatru)", ErrUnknownRelayVariant, raw)
	}
}

// HasBitcoind reports whether the profile deploys bitcoind.
func (p Profile) HasBitcoind() bool {
	return p == ProfileCore || p == ProfileBitcoin || p == ProfileLightning
}

// HasCLN reports whether the profile deploys cln-alice and cln-bob.
func (p Profile) HasCLN() bool {
	return p == ProfileCore || p == ProfileLightning
}

// HasLND reports whether the profile deploys lnd.
func (p Profile) HasLND() bool {
	return p == ProfileLightning
}

// HasRelay reports whether the profile deploys nostr-relay.
func (p Profile) HasRelay() bool {
	return p == ProfileCore || p == ProfileNostr
}
