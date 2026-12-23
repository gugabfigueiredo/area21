package verify

import (
	"slices"
	"strings"

	"github.com/gugabfigueiredo/area21/lab"
	"github.com/gugabfigueiredo/area21/versions"
)

func contractComponents(seam, variant string) []string {
	switch seam {
	case "bitcoind":
		return []string{"bitcoind"}
	case "bitcoind<->cln", "cln<->cln":
		return []string{"bitcoind", "cln"}
	case "lnd":
		return []string{"bitcoind", "lnd"}
	case "cln<->lnd":
		return []string{"bitcoind", "cln", "lnd"}
	case "lnurl<->nostr":
		return []string{"bitcoind", "cln", "lnd", "zap", variant}
	case "nwc":
		wallet, relay, _ := strings.Cut(variant, "/")
		return []string{"bitcoind", "cln", "lnd", wallet, relay}
	case "nostr-relay", "ingress":
		return []string{variant}
	case "observability":
		return lab.ObservabilityComponents()
	default:
		return nil
	}
}

func contractImages(m versions.Manifest, seam, variant string) string {
	var parts []string
	for _, name := range contractComponents(seam, variant) {
		if c, ok := m.Components[name]; ok {
			parts = append(parts, name+"="+c.Image())
		}
	}
	slices.Sort(parts)
	return strings.Join(parts, ",")
}

// WithImages records on each Result the images in m that its contract exercised.
func WithImages(results []Result, m versions.Manifest) []Result {
	out := slices.Clone(results)
	for i := range out {
		out[i].Images = contractImages(m, out[i].Seam, out[i].Variant)
	}
	return out
}
