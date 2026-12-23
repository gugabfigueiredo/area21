# area21 (`a21`)

Kubernetes-native, ephemeral testlab and staging harness for Bitcoin, Lightning, and Nostr applications.

See [docs/architecture.md](docs/architecture.md) for design invariants, kubeconfig isolation, networking, and runtime constraints.

## Prerequisites

Install pinned tools via [mise](https://mise.jdx.dev):

```bash
mise install
```

Install `a21` into `$GOBIN` and create the isolated local `k3d` cluster once (never touches `~/.kube/config`, works from any directory):

```bash
go install ./cmd/a21
a21 cluster init
```

## CLI Usage

```bash
a21 doctor
a21 doctor --remote --kubeconfig /path/to/remote.yaml
a21 kubeconfig
a21 versions
a21 versions --override bitcoind=30.2

# Ephemeral stack lifecycle
a21 up --profile core
a21 up --profile core --relay nostr-rs-relay
a21 up --profile core --override bitcoind=29.0
a21 up --parts bitcoind,strfry  # your own list instead of a profile; refused when a part lacks something it needs
a21 status
a21 mine <namespace> 6
a21 fund <namespace> <bech32-addr> 1.5
a21 logs <namespace>
a21 down <namespace>
a21 down --force <persistent-namespace>

# Automated cross-seam upgrade verification (spins up, runs contracts, tears down)
a21 verify --profile core
a21 verify --profile core --override bitcoind=29.0
a21 verify --profile nostr --relay nostr-rs-relay
a21 verify --parts bitcoind,khatru
a21 verify --profile lightning
a21 verify --profile lightning --override lnd=v0.19.3-beta

# Build and import the zap service, then prove a NIP-57 zap end to end (one scorecard row per relay)
a21 zap build
a21 verify --profile zaps
a21 verify --profile zaps --relay khatru

# Prove Nostr Wallet Connect (NIP-47) end to end (one scorecard row per wallet and relay)
a21 verify --profile nwc
a21 verify --profile nwc --wallet alby-hub --relay khatru

# Build and import the programmable NIP-42 relay locally, then verify NIP-42 AUTH
a21 relay build
a21 verify --profile nostr --relay khatru --require-auth

# Cluster-wide Prometheus + Pushgateway + Grafana OSS roadmap scorecard
a21 obs up
a21 obs status
a21 obs seed
a21 obs verify
a21 obs down --force  # deletes the scorecard and its history
a21 cluster destroy --force  # deletes the cluster with the scorecard and every lab
# Open http://grafana.localhost:21080 and http://prometheus.localhost:21080
```

Inside `area21/`, `.mise.toml` automatically scopes `KUBECONFIG` to `~/.config/area21/kubeconfig.yaml`. Outside `area21/`:

```bash
KUBECONFIG=$(a21 kubeconfig) kubectl get ns
```

## Go Harness Usage

```go
env := area21.Start(t, area21.Options{
    Profile:       lab.ProfileCore,
    Relay:         lab.RelayStrfry,
    Overrides:     map[string]string{"bitcoind": "29.0"},
    KeepOnFailure: true,
})
_ = env.Endpoints.BitcoindRPC
_ = env.Endpoints.CLNAliceREST
_ = env.Endpoints.NostrRelayWS
```
