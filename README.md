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
a21 up
a21 status
a21 down <namespace>
a21 down --force <persistent-namespace>
```

Inside `area21/`, `.mise.toml` automatically scopes `KUBECONFIG` to `~/.config/area21/kubeconfig.yaml`. Outside `area21/`:

```bash
KUBECONFIG=$(a21 kubeconfig) kubectl get ns
```

## Go Harness Usage

```go
env := area21.Start(t, area21.Options{
    Overrides:     map[string]string{"bitcoind": "30.2"},
    KeepOnFailure: true,
})
_ = env.Namespace
```
