# area21 (`a21`)

A throwaway test network for Bitcoin, Lightning and Nostr software, on your own machine.

`a21` starts real programs (Bitcoin Core, LND, Core Lightning, Nostr relays, a wallet service) in a network of their own on a local Kubernetes cluster. You can break things on purpose, watch every part, and delete a lab with one command.

> **Beta, in open development.** Commands, test files, results and the Go package change without notice, and old files may stop working. There is no release yet, only `main`.

**Never use a real seed, a real key or a wallet that holds money.** A passed test means that the app did what was expected, once, in this lab. It does not prove that the app is safe with real money.

## What works

- A private Bitcoin chain (regtest) with Bitcoin Core, LND, Core Lightning, Nostr relays, zaps and Alby Hub over Nostr Wallet Connect.
- LND and Core Lightning on either side of a payment.
- Adding, removing, stopping and starting parts while the lab runs, with several nodes, wallets and apps side by side.
- Testing your own relay, from an image, a folder or a program on your machine.
- A relay that loses, delays, repeats or changes messages, and a simulated app that pays.
- Warning lights and test cases for payments.
- State, logs and test results in Grafana.
- Checking another version of a part before you upgrade.

It has been run on one Linux x86-64 computer only. Small defects are listed in [known issues](docs/known-issues.md).

## Roadmap

No dates, and the order can change. `M4` to `M7` are the names of these stages on the scorecard in Grafana; `M1` to `M3` are done.

**Next**

1. A busier network: other wallets and apps with traffic of their own, and strangers who connect uninvited.
2. Your own app in a test case, in place of the simulated one, and a relay that runs on your machine.
3. Test cases beyond payments: forged or old messages, recovery after an outage, one honest relay beside a hostile one, and what a relay's operator can learn.

**Then**

- Ready-made tests for a relay, a Nostr client and a wallet.
- The same test on several versions of a part, compared side by side.

**Later**

- HTTPS and WSS, Blossom, NIP-05 names, remote signers (NIP-46), and stand-ins for mail, databases and web APIs (`M4`).
- An Electrum server, a block explorer and a private signet (`M5`).
- Chain reorganisations, fee spikes, slow and split networks, payments cut off half way, hostile users and hostile Lightning nodes, in runs that can be repeated exactly (`M6`). The hostile relay already exists; its check on the scorecard does not.
- Load tests, and labs on a remote cluster (`M7`).
- Other machines: ARM and macOS.

## Setup

You need Docker, [mise](https://mise.jdx.dev) and a clone of this repository. In the clone, install the pinned tools (`go`, `helm`, `k3d`, `kubectl`) and switch them on in this shell:

```bash
mise trust && mise install
export PATH=~/go/bin:$PATH      # a21 goes here; before mise, which restores PATH when you leave the clone
eval "$(mise activate bash)"    # or zsh; put both lines in your shell's startup file to keep them
```

Install `a21` and create its own local `k3d` cluster, once. It never touches `~/.kube/config`:

```bash
GOBIN=~/go/bin go install ./cmd/a21
a21 cluster init
a21 doctor
```

mise switches these tools on only inside the clone. To use `a21` in other folders, have `helm`, `k3d` and `kubectl` on your PATH there too.

The images of the `khatru` relay and of the zap service are not published. Build them in the clone before a lab uses them, once for each cluster, and again if a lab says that the registry is unavailable (nodes delete unused images when the disk is almost full):

```bash
a21 relay build    # for --relay khatru
a21 zap build      # for --profile zaps
```

## First steps

```bash
a21 obs up                               # Grafana, at http://grafana.localhost:21080
a21 verify --profile core                # start a lab, check that its parts work together, delete it
a21 up --profile core --run-id demo      # start a lab that stays
a21 status demo                          # how each part is doing
a21 down a21-demo                        # delete it
a21 test testcases/payments.yaml         # test cases for payments, each in a lab of its own
a21 test testcases/outages.yaml          # a wallet that restarts while a payment hangs
```

When you are done with area21, this deletes the cluster, every lab and all results:

```bash
a21 cluster destroy --force
```

## Documentation

- [Working with a lab](docs/labs.md): the commands for a lab, the network, several wallets and apps, Grafana
- [Testing payments](docs/testing.md): the hostile relay, the shop that waits, the simulated app, warning lights, test cases
- [Testing your own relay](docs/own-relay.md)
- [Architecture](docs/architecture.md): how it is built, and the rules it keeps
- [Known issues](docs/known-issues.md) and [measurements](docs/measurements.md)

## Use from Go tests

```go
env := area21.Start(t, area21.Options{
    Profile:       lab.ProfileCore,
    Relay:         lab.RelayStrfry,
    Overrides:     map[string]string{"bitcoind": "29.0"},
    KeepOnFailure: true,
})
_ = env.Endpoints.BitcoindRPC // log in with env.Credentials.BitcoindRPCUser and BitcoindRPCPass; they change when bitcoind restarts
_ = env.Endpoints.CLNAliceREST
_ = env.Endpoints.NostrRelayWS
```

`Relay: "build:./my-relay"` and `Parts: []string{"bitcoind", "./my-relay.yaml"}` work here too.

## Feedback

The most useful report is a test case that gives the wrong verdict. Send the test file and the output of the run, without secrets.

## License

[MIT](LICENSE). The programs that the lab starts, such as Bitcoin Core, LND, strfry and Grafana, are downloaded as images and keep their own licenses.
