# Working with a lab

How to start labs, change their parts and look inside. Setup is in the [README](../README.md#setup).

## Commands

```bash
# worth running after a reboot: it also checks that network rules hold, over IPv6 too, and names the repair if they do not
a21 doctor
a21 doctor --remote --kubeconfig /path/to/remote.yaml
a21 kubeconfig
a21 versions
a21 versions --override bitcoind=32.2rc1

# Start, change and delete a lab
a21 up --profile core
a21 up --profile core --relay nostr-rs-relay
a21 up --profile core --override bitcoind=32.2rc1
a21 up --parts bitcoind,strfry  # your own list instead of a profile; refused when a part lacks something it needs
a21 up --run-id demo            # an empty lab
a21 add demo bitcoind           # add one part at a time; also your own relay, see own-relay.md
a21 add demo strfry
a21 add demo strfry --name strfry-2       # another relay, at ws://strfry-2.example.com:7777
a21 add demo alby-hub --relay strfry,strfry-2   # a wallet is told its relays (needs a node)
a21 add demo hostile-relay --in-front-of strfry --steps steps.yaml   # a relay that works against its users
a21 add demo waiting-shop --hold 20s   # a shop that takes the money later; needs shop-node=lnd
a21 rm demo strfry              # remove one part and its data; the rest keeps running
a21 stop demo lnd               # switch one part off; its address and data stay
a21 start demo lnd              # and on again; returns when it is ready
a21 status                      # which parts each lab has, and whether its name server is down
a21 status demo                 # how each part is doing, and how often the network refused it
a21 mine <namespace> 6
a21 fund <namespace> <bech32-addr> 1.5
a21 surfaces <lab>              # what an outsider finds open: every TCP port of every part
a21 logs <namespace>
a21 down <namespace>
a21 down --force <persistent-namespace>

# Start a lab, check that its parts work together, delete it; also with another version of a part
a21 verify --profile core
a21 verify --profile core --override bitcoind=32.2rc1
a21 verify --profile nostr --relay nostr-rs-relay
a21 verify --parts bitcoind,khatru
a21 verify --profile lightning
a21 verify --profile lightning --override lnd=v0.21.8-beta   # an older version works the same way

# Check a zap from start to end (NIP-57)
a21 verify --profile zaps
a21 verify --profile zaps --relay khatru

# Check Nostr Wallet Connect from start to end (NIP-47)
a21 verify --profile nwc
a21 verify --profile nwc --wallet alby-hub --relay khatru

# Check that the khatru relay demands a login (NIP-42)
a21 verify --profile nostr --relay khatru --require-auth

# Grafana, with the scorecard, the state of each lab and its logs
a21 obs up
a21 obs status
a21 obs seed
a21 obs verify
a21 obs down --force  # deletes the scorecard and its history
a21 cluster destroy --force  # deletes the cluster with the scorecard and every lab
# Open http://grafana.localhost:21080 and http://prometheus.localhost:21080
```

## Parts and their addresses

A lab can hold any number of relays, nodes behind wallets, wallets and apps, each under a name of its own ([Neighbours](#neighbours)), and one of every other part. Each relay has its own address: `ws://<name>.example.com:7777` inside the lab and `ws://<name>.<run-id>.localhost:21080` from this machine. `up` starts at most one relay, `add` brings the others. A wallet gets its relays when you add it and keeps that list; with one relay in the lab you can leave `--relay` out. The zap service needs no list, because each payer names the relays for the receipt. To put another relay behind an address that is in use, remove the old one and give its name to the new one: `a21 add demo khatru --name strfry`. It starts empty. area21 does not repair what the parts make of that: Alby Hub, for one, announces itself only when it starts, so apps on the new relay cannot find it. Removing `bitcoind` or `lnd` leaves the parts that use it running without it. They cannot use a new one, so `add` refuses until you remove them. The same goes for a Core Lightning node behind a wallet. A relay added with `local:` stays in the lab until you press Ctrl-C.

## LND and Core Lightning trade places

Two nodes have a job in a lab: the shop's, which is paid, and the one behind the wallet, which pays. Without more words `cln` is the shop and `lnd` is behind the wallet. Name the job to choose otherwise, in `--parts` and in `add`:

```bash
a21 up --run-id demo --parts bitcoind,shop-node=lnd,wallet-node=cln,strfry
a21 add demo alby-hub
```

They answer as `lnd-shop` and `cln-wallet`, and those are their names for `stop`, `start` and `rm`. The same software can take both jobs. Core Lightning as the shop is a pair, `cln-alice` and `cln-bob`, and `cln-alice` sells; behind a wallet it is one node.

- **A wallet on Core Lightning can spend everything on that node**, on-chain coins too. Core Lightning documents no way to limit the key a wallet gets for its gRPC port, while on LND the wallet gets a macaroon that leaves those coins alone. `a21 surfaces` says so beside the port, which the lab opens because the wallet is another machine.
- The zap service works with LND only.
- `a21 verify` checks the nodes in their default jobs and refuses the others; `a21 test` takes every mix.
- `up`, and `env.Endpoints` and `env.Credentials` of the Go package, tell about the nodes in their default jobs only. Reach the others with `kubectl`.
- When Alby Hub 1.24.11 restarts while a payment hangs, it can say `failed` from then on, while the node goes on paying: after 6 of 10 restarts on LND, and after all 10 on Core Lightning. After the others it said `pending`, as it should. It corrected itself each time when it was running as the shop took the money. When it restarted about then, it mostly still said `failed` or `pending` 5 s later; whether it learns of the payment after that is not known. `testcases/outages.yaml` shows it.

Core Lightning gives the times of a payment in whole seconds and does not list every failed try, so `a21 watch` knows less than with LND in these cases:

- The app asks to pay an invoice again within about a second of the wallet's no. If the order of the payment and the no cannot be told, the wallet is trusted.
- A payment takes between 4 and 5 seconds. It may be reported as late, which a payment is from 5 seconds on; the light then says "up to".
- A retry follows a failed try within about a second and its answer is lost. It counts as failed only when the node has as many failed tries as the app made requests. Otherwise a `DANGER` may come on for a purchase that did fail.
- The node finds no way to the shop. Core Lightning then refuses and keeps no record of the try. If the answer is lost as well, `a21` cannot know that the payment failed, and the same `DANGER` may come on.
- A payment is made within a second of the start of the watch. With `--purchases` it may not be counted, and when nobody seems to have asked for it, `a21` may not say so.

## The network of a lab

Every lab is a small internet of its own. A part answers at `<name>.example.com`, and at the short name as well; any other name does not exist, as on the internet. No part can open a connection to the internet, except by address in the first second after it starts. Parts have no IPv6 between them: the nodes drop it, because the rules of the lab would not cover it. A cluster made by an older `a21` lacks this until you run `a21 cluster init` again, which interrupts nothing; `a21 doctor` tells. `lab-dns` answers the names. It is equipment of the lab and not a part, so `status` gives its state apart from the parts, and `stop` and `rm` do not take it. Its log on the dashboard shows which address in the lab asked for which name and whether it exists, so you see when a program looks for something outside. A `local:` relay is the exception: it runs on this machine, outside the lab, and keeps its own names and connections. Labs made by an older `a21` have none of this: `add` asks you to create them again.

## Stopping and starting a part

`stop` and `start` show what the other parts make of an outage; area21 does not restart or repair them for it. Each Lightning node has a `bitcoind` of its own, so while the `bitcoind` part is stopped CLN and LND keep running, start again if you ask, and hear of no new blocks. After `start` they can need about a minute to hear of them again, because Bitcoin Core tries a lost peer once a minute. A payment or channel made while `bitcoind` was stopped can stay unconfirmed for good: see [A transaction no block takes](#a-transaction-no-block-takes). Every part with data has a volume that lasts until `rm` or `down`, so the data also survives a pod that Kubernetes replaces. khatru, the zap service and a relay of your own without `data:` keep everything in memory and come back empty. `start` returns when that part is ready; the others may need some seconds more to reconnect, as Alby Hub does after LND returns. It refuses while something the part needs is stopped, except for a relay and, for CLN and LND, `bitcoind`. A `local:` relay you stop and start yourself.

## Watching a lab in Grafana

After `a21 obs up`, `http://grafana.localhost:21080/d/area21-lab` shows every part of a lab, your own included: whether it is up, down, stopped or just started, its restarts, processor and memory use, and image. A lab stays readable there for 7 days after `down`: pick a time when it ran, and a day or less at a time, because over several days a short lab falls between two points. The same page holds the logs of every part, from its first line to its last, also of a part that ended at once: choose parts, or search for text. It shows the newest 1,000 lines that fit your choice. It needs nothing from the parts themselves; a program that writes to a file of its own instead of its output shows nothing there. Grafana, Prometheus, Loki and the Pushgateway ask for no login, and whoever opens Grafana is its admin. They answer on this machine only, to every user and program on it. Logs can hold secrets, so use no real keys in a lab. For a `local:` relay it shows the connection to your program, not the program or its logs.

## Using kubectl

Inside `area21/`, `.mise.toml` automatically scopes `KUBECONFIG` to `~/.config/area21/kubeconfig.yaml`. Outside `area21/`:

```bash
KUBECONFIG=$(a21 kubeconfig) kubectl get ns
```

## Neighbours

The real network is open: your app runs among many others. `--name` puts another node, wallet or app in the lab:

```bash
a21 add demo lnd --name lnd-2                            # or wallet-node=cln --name cln-2
a21 add demo alby-hub --name hub-2 --node lnd-2          # which node it pays from
a21 add demo app --name app-2 --wallet hub-2 --steps buy.yaml
a21 add demo app --name app-3 --wallet alby-hub --steps buy.yaml   # shares the first wallet
a21 watch demo --app app-3                               # judge this one; the others are aside
```

With one node or wallet to choose from, `--node` and `--wallet` can be left out. The zap service takes `--node` too. Each app gets a connection of its own from its wallet, also when two share one, and each may spend 10,000 sat through it. An app that is removed and added again under the same name gets its old connection back, with what is left on it. `rm` and `stop` touch only the part you name and say which ones used it. All nodes behind wallets have a channel with the shop of every app: `cln-alice`, or `lnd-shop`.

What is still missing beside a real network: only one shop, and nobody yet who comes uninvited. Everybody in the lab was given what they use.

## A Transaction No Block Takes

The `bitcoind` part is the only miner of a lab. Outside there are many, so one that misses a transaction does not matter. Here a payment or a channel stays unconfirmed when that one miner never hears of it, however many blocks you mine, while the `bitcoind` of every Lightning node holds the transaction. Bitcoin Core announces a transaction to the peers it has at that moment and does not repeat it to one that comes back. It happens in two cases:

- The transaction was made while `bitcoind` was stopped, or before it had its peers back, about a minute after `start`.
- `bitcoind` started again and its newest block is more than 24 hours old, as after a night and a reboot. It then ignores every transaction until it has a new block, so run `a21 mine a21-demo 1` before you send anything.

area21 does not repair it. Mine one block and wait about a minute, so that the miner has its peers back and accepts transactions. Then hand the transaction to the node's own `bitcoind` again, which announces it again; here for LND, and with `deploy/cln-alice` for CLN:

```bash
kubectl --kubeconfig ~/.config/area21/kubeconfig.yaml -n a21-demo exec deploy/lnd -c bitcoind -- sh -c \
  'bitcoin-cli -datadir=/bitcoin -regtest sendrawtransaction $(bitcoin-cli -datadir=/bitcoin -regtest getrawtransaction <txid>)'
```

Some seconds later the miner has it, and the next block you mine takes it. Restarting the node instead is not enough, neither for LND nor for CLN: its `bitcoind` still holds the transaction, so nothing is announced again.
