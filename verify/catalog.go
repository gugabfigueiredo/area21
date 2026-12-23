package verify

// Contract defines a planned or implemented cross-seam verification check.
type Contract struct {
	Milestone   string
	Seam        string
	Check       string
	Variant     string
	Implemented bool
	Description string
}

var contractCatalog = []Contract{
	{Milestone: "M1", Seam: "bitcoind", Check: "rpc-and-mine", Implemented: true, Description: "regtest RPC reachability, version-compat warnings, and block mining"},
	{Milestone: "M1", Seam: "bitcoind", Check: "zmq-endpoints", Implemented: true, Description: "ZMQ rawblock and rawtx delivery of a freshly mined block"},
	{Milestone: "M1", Seam: "bitcoind<->cln", Check: "sync-and-channel", Implemented: true, Description: "CLN nodes synced past tip with CHANNELD_NORMAL channel"},
	{Milestone: "M1", Seam: "cln<->cln", Check: "bolt11-payment", Implemented: true, Description: "BOLT11 invoice settlement from cln-alice to cln-bob"},
	{Milestone: "M1", Seam: "nostr-relay", Check: "nip11-info", Variant: "strfry", Implemented: true, Description: "relay NIP-11 metadata JSON document"},
	{Milestone: "M1", Seam: "nostr-relay", Check: "nip11-info", Variant: "nostr-rs-relay", Implemented: true, Description: "relay NIP-11 metadata JSON document"},
	{Milestone: "M1", Seam: "nostr-relay", Check: "nip11-info", Variant: "khatru", Implemented: true, Description: "relay NIP-11 metadata JSON document"},
	{Milestone: "M1", Seam: "nostr-relay", Check: "nip01-roundtrip", Variant: "strfry", Implemented: true, Description: "relay NIP-01 EVENT publish and REQ query roundtrip"},
	{Milestone: "M1", Seam: "nostr-relay", Check: "nip01-roundtrip", Variant: "nostr-rs-relay", Implemented: true, Description: "relay NIP-01 EVENT publish and REQ query roundtrip"},
	{Milestone: "M1", Seam: "nostr-relay", Check: "nip01-roundtrip", Variant: "khatru", Implemented: true, Description: "relay NIP-01 EVENT publish and REQ query roundtrip"},
	{Milestone: "M1", Seam: "nostr-relay", Check: "nip42-auth", Variant: "khatru", Implemented: true, Description: "relay NIP-42 AUTH challenge rejection and authenticated roundtrip"},
	{Milestone: "M1", Seam: "ingress", Check: "traefik-relay-route", Variant: "strfry", Implemented: true, Description: "cluster-wide Traefik Ingress routing to ephemeral relay"},
	{Milestone: "M1", Seam: "ingress", Check: "traefik-relay-route", Variant: "nostr-rs-relay", Implemented: true, Description: "cluster-wide Traefik Ingress routing to ephemeral relay"},
	{Milestone: "M1", Seam: "ingress", Check: "traefik-relay-route", Variant: "khatru", Implemented: true, Description: "cluster-wide Traefik Ingress routing to ephemeral relay"},

	{Milestone: "M2", Seam: "observability", Check: "prometheus-scrape", Implemented: true, Description: "Prometheus scrapes Pushgateway target cleanly"},
	{Milestone: "M2", Seam: "observability", Check: "grafana-dashboard", Implemented: true, Description: "Grafana serves every provisioned dashboard and can query contract metrics"},

	{Milestone: "M3", Seam: "lnd", Check: "rpc-and-sync", Implemented: true, Description: "LND regtest sync and authenticated gRPC, refused without a macaroon"},
	{Milestone: "M3", Seam: "cln<->lnd", Check: "cross-impl-payment", Implemented: true, Description: "BOLT11 payments between CLN and LND in both directions, proven by preimage"},
	{Milestone: "M3", Seam: "lnurl<->nostr", Check: "nip57-zap-receipt", Variant: "strfry", Implemented: true, Description: "LNURL-pay invoice paid by CLN, then a valid NIP-57 zap receipt on the relay"},
	{Milestone: "M3", Seam: "lnurl<->nostr", Check: "nip57-zap-receipt", Variant: "nostr-rs-relay", Implemented: true, Description: "LNURL-pay invoice paid by CLN, then a valid NIP-57 zap receipt on the relay"},
	{Milestone: "M3", Seam: "lnurl<->nostr", Check: "nip57-zap-receipt", Variant: "khatru", Implemented: true, Description: "LNURL-pay invoice paid by CLN, then a valid NIP-57 zap receipt on the relay"},
	{Milestone: "M3", Seam: "nwc", Check: "nip47-pay-invoice", Variant: "alby-hub/strfry", Implemented: true, Description: "NIP-47 payments in both directions through a wallet service, with unauthorized payments refused"},
	{Milestone: "M3", Seam: "nwc", Check: "nip47-pay-invoice", Variant: "alby-hub/nostr-rs-relay", Implemented: true, Description: "NIP-47 payments in both directions through a wallet service, with unauthorized payments refused"},
	{Milestone: "M3", Seam: "nwc", Check: "nip47-pay-invoice", Variant: "alby-hub/khatru", Implemented: true, Description: "NIP-47 payments in both directions through a wallet service, with unauthorized payments refused"},

	{Milestone: "M4", Seam: "blossom", Check: "bud02-blob-roundtrip", Implemented: false, Description: "Blossom BUD-01/02 blob upload and fetch with kind:24242 auth"},
	{Milestone: "M4", Seam: "identity", Check: "nip05-lookup", Implemented: false, Description: "HTTPS NIP-05 /.well-known/nostr.json lookup via local CA"},
	{Milestone: "M4", Seam: "signer", Check: "nip46-bunker-sign", Implemented: false, Description: "NIP-46 remote signer event signing roundtrip"},
	{Milestone: "M4", Seam: "staging", Check: "mailpit-smtp-capture", Implemented: false, Description: "Mailpit SMTP capture and HTTP assertion API"},

	{Milestone: "M5", Seam: "indexer", Check: "electrs-utxo-query", Implemented: false, Description: "Electrs address history and UTXO indexing against bitcoind"},
	{Milestone: "M5", Seam: "signet", Check: "bip325-block-cadence", Implemented: false, Description: "custom BIP-325 Signet persistent staging block production"},

	{Milestone: "M6", Seam: "chaos", Check: "bitcoind-reorg-recovery", Implemented: false, Description: "chain reorg injection and client recovery verification"},
	{Milestone: "M6", Seam: "chaos", Check: "lightning-htlc-disruption", Implemented: false, Description: "mid-HTLC peer kill, routing failure, and unilateral close recovery"},
	{Milestone: "M6", Seam: "chaos", Check: "toxiproxy-latency-drop", Implemented: false, Description: "Toxiproxy RPC/ZMQ fault injection and resilience check"},
	{Milestone: "M6", Seam: "chaos", Check: "netpol-partition-heal", Implemented: false, Description: "Kubernetes NetworkPolicy partition and heal verification"},
	{Milestone: "M6", Seam: "chaos", Check: "malicious-relay-defense", Implemented: false, Description: "malicious relay fault modes (drops, malformed JSON, auth storm)"},
	{Milestone: "M6", Seam: "chaos-profile", Check: "steady-state-gate", Implemented: false, Description: "declarative chaos profile pre/during/post steady-state assertion gate"},
	{Milestone: "M6", Seam: "chaos-profile", Check: "seeded-gauntlet-replay", Implemented: false, Description: "deterministic --seed chaos gauntlet generation, replay, and dossier export"},
	{Milestone: "M6", Seam: "chaos-profile", Check: "grafana-fault-annotations", Implemented: false, Description: "automated Grafana timeline annotations marking chaos fault windows"},

	{Milestone: "M7", Seam: "load", Check: "simln-payment-routing", Implemented: false, Description: "SimLN sustained Lightning payment routing load test"},
	{Milestone: "M7", Seam: "load", Check: "k6-nostr-relay-flood", Implemented: false, Description: "xk6-nostr WebSocket/REQ flood benchmark under Prometheus"},
}

// Catalog returns a copy of all planned and implemented area21 verification contracts.
func Catalog() []Contract {
	out := make([]Contract, len(contractCatalog))
	copy(out, contractCatalog)
	return out
}

// MilestoneFor returns the milestone owning seam/check, or "custom" if not in the catalog.
func MilestoneFor(seam, check string) string {
	for _, c := range contractCatalog {
		if c.Seam == seam && c.Check == check {
			return c.Milestone
		}
	}
	return "custom"
}
