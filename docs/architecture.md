# area21 Architecture

`area21` is a Kubernetes-native, ephemeral end-to-end testlab and staging harness for Bitcoin, Lightning, and Nostr applications. Its CLI is `a21`, and its Go root package (`github.com/gugabfigueiredo/area21`) exposes the same lifecycle directly to `go test`.

Active milestone tracking lives in the local `area21` task plan (`plan.sh show --task area21`); this document covers stable contracts and design invariants only.

## Design Invariants

1. **Cluster-agnostic Kubernetes + Helm with strict kubeconfig isolation.** Modules are packaged as Helm charts deployed into isolated namespaces via standard `kubectl`/`helm`. `area21` reads only `$A21_KUBECONFIG` (defaulting to `${XDG_CONFIG_HOME:-~/.config}/area21/kubeconfig.yaml` on both Linux and macOS), refuses empty paths, directories, multi-file `:` lists, and any path (including symlinks) resolving to `~/.kube/config`, verifies exact single-cluster YAML ownership before overwriting or removing a kubeconfig, and scrubs inherited `KUBECONFIG`, `HELM_KUBE*`, and `HELM_NAMESPACE` from every subprocess.
2. **Ephemeral namespaces by default, atomic creation, guarded teardown.** Every run atomically creates a labelled namespace (`a21-<run-id>`, `app.kubernetes.io/managed-by=area21`) via JSON `kubectl create -f -` backed by disk `emptyDir` storage. `Down` verifies the `managed-by` label on the cluster before deleting and refuses persistent namespaces (`area21.dev/ephemeral=false`) without `--force`.
3. **Single pinned version manifest.** `versions.yaml` is the sole source of truth for both cluster (`cluster.k3sImage`) and component images (strict OCI tag validation; floating tags such as `latest`/`main`/`edge` rejected). Upgrade-compatibility verification overrides one component at a time in memory (`--override component=tag`) without mutating `versions.yaml`. Custom images (`khatru`, Go commanders, `xk6-nostr`) are published as versioned OCI images (`ghcr.io/gugabfigueiredo/area21-*`) so local `k3d` and remote K8s behave identically.
4. **One core, two frontends.** `cmd/a21` and the root `area21` Go package share `versions`, `doctor`, and `lab` so CI, manual staging, and `go test` cannot drift. Subprocess runners always separate `stdout` from `stderr` so warnings never corrupt YAML/JSON output.

## Networking & Host Access Contract

- **Cluster-wide Ingress for HTTP/HTTPS/WS:** `clusters/k3d.yaml.tmpl` keeps k3s's built-in Traefik so one cluster-wide Ingress controller routes per-run hostnames across parallel ephemeral namespaces without `svclb` hostPort deadlocks.
- **Managed local port-forwards for raw TCP:** `lab.Env` exposes ephemeral `127.0.0.1:<port>` forwards (torn down on `t.Cleanup`) for non-HTTP protocols (`bitcoind` RPC/ZMQ, CLN, LND gRPC, SMTP, Postgres, Redis).
- **Local TLS CA:** HTTPS endpoints (LUD-16, NIP-05, WSS, Blossom) use a shared local CA exposed via `env.HTTPClient()` / `env.TLSConfig()` for zero-setup Go/CI trust (with optional host CA import for browsers). Because RFC 6125 wildcards match only one label, per-run TLS uses either single-label `<svc>-<run-id>.localhost` under `*.localhost` or a per-run `*.<run-id>.localhost` leaf cert.

## Component & Runtime Constraints

- **`bitcoind` (`bitcoin/bitcoin`):** non-root UID `101` (`securityContext.fsGroup: 101`), descriptor-wallet-only initialization (v28–v30+ safe), `-txindex=1`, and ZMQ (`28332` rawblock / `28333` rawtx) enabled from day 1 for LND and `electrs`.
- **Core Lightning (`cln`):** initContainer waits for `bitcoind` height ≥ 101 before starting (avoids `offers` height-0 assert); uses `--developer --dev-bitcoind-poll=1 --dev-fast-gossip`, `--clnrest-host=0.0.0.0`, and `--grpc-port=9736` (with exported mTLS certs) for M6 SimLN.
- **`strfry` (LMDB):** always disk-backed `emptyDir` (never `tmpfs` / `medium: Memory`) with `dbParams.mapsize` capped in bytes (e.g., `1073741824` = 1 GiB) to prevent sparse-file eviction.
- **`nostr-rs-relay`:** upstream `scsibug/nostr-rs-relay:0.9.0` is `linux/amd64`-only; ARM64 hosts/CI should use `strfry`, `khatru`, or a multi-arch mirror.
- **Adversarial & Chaos:** default stack uses Toxiproxy + Kubernetes `NetworkPolicy` + pod deletion + in-cluster Go commander `Job` pods (strictly namespace-scoped, zero privileged DaemonSet). Chaos Mesh is opt-in and requires `chaosDaemon.socketPath=/run/k3s/containerd/containerd.sock` on `k3d`/`k3s`.
