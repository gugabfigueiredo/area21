# area21 (`a21`)

Kubernetes-native, ephemeral testlab for Bitcoin, Lightning, and Nostr applications.

> **Beta, in open development.** Nothing here is final: commands, test files, the Go package and the results format change without notice and without a way to move old files over. There is no release yet, only `main`.

See [docs/architecture.md](docs/architecture.md) for design invariants, kubeconfig isolation, networking, and runtime constraints.

## Status

What works today, each part run in a live lab:

- a private Bitcoin chain (regtest) with Bitcoin Core, LND, Core Lightning, Nostr relays, zaps and Alby Hub over Nostr Wallet Connect
- adding, removing, stopping and starting parts while the lab runs, and several nodes, wallets and apps side by side
- a relay that works against its users, and a simulated app that pays
- warning lights and test cases for payments, with the results in Grafana

What is missing:

- your own app in a test case: a test file can only name the simulated app, and no relay that runs on your machine
- test cases for anything but payments
- Core Lightning behind the wallet, and LND as the shop
- HTTPS and WSS inside the lab
- other machines: it has been run on one Linux x86-64 computer only

Small defects that were found and left are in [docs/known-issues.md](docs/known-issues.md).

**What a passed test means.** The app did what the case expects, once, in this lab. It does not prove that the app is safe with real money. Use the lab with its own test coins and with keys made for it, never with a real seed, a real key or a wallet that holds money.

Reports of a case that gives the wrong verdict are the most useful thing to send, with the test file and the output of the run.

## Prerequisites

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

## CLI Usage

```bash
# worth running after a reboot: it also checks that network rules hold, over IPv6 too, and names the repair if they do not
a21 doctor
a21 doctor --remote --kubeconfig /path/to/remote.yaml
a21 kubeconfig
a21 versions
a21 versions --override bitcoind=32.2rc1

# Ephemeral stack lifecycle
a21 up --profile core
a21 up --profile core --relay nostr-rs-relay
a21 up --profile core --override bitcoind=32.2rc1
a21 up --parts bitcoind,strfry  # your own list instead of a profile; refused when a part lacks something it needs
a21 up --run-id demo            # an empty lab
a21 add demo bitcoind           # add one part at a time; also your own, as in --relay below
a21 add demo strfry
a21 add demo strfry --name strfry-2       # another relay, at ws://strfry-2.example.com:7777
a21 add demo alby-hub --relay strfry,strfry-2   # a wallet is told its relays (needs lnd)
a21 add demo hostile-relay --in-front-of strfry --steps steps.yaml   # a relay that works against its users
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

# Automated cross-seam upgrade verification (spins up, runs contracts, tears down)
a21 verify --profile core
a21 verify --profile core --override bitcoind=32.2rc1
a21 verify --profile nostr --relay nostr-rs-relay
a21 verify --parts bitcoind,khatru
a21 verify --profile lightning
a21 verify --profile lightning --override lnd=v0.21.8-beta   # an older version works the same way

# Prove a NIP-57 zap end to end (one scorecard row per relay)
a21 verify --profile zaps
a21 verify --profile zaps --relay khatru

# Prove Nostr Wallet Connect (NIP-47) end to end (one scorecard row per wallet and relay)
a21 verify --profile nwc
a21 verify --profile nwc --wallet alby-hub --relay khatru

# Verify NIP-42 AUTH on our programmable relay
a21 verify --profile nostr --relay khatru --require-auth

# Cluster-wide Prometheus + Pushgateway + Loki + Grafana OSS: scorecard, lab state and logs
a21 obs up
a21 obs status
a21 obs seed
a21 obs verify
a21 obs down --force  # deletes the scorecard and its history
a21 cluster destroy --force  # deletes the cluster with the scorecard and every lab
# Open http://grafana.localhost:21080 and http://prometheus.localhost:21080
```

A lab can hold any number of relays, nodes behind wallets (`lnd`), wallets and apps, each under a name of its own ([Neighbours](#neighbours)), and one of every other part. Each relay has its own address: `ws://<name>.example.com:7777` inside the lab and `ws://<name>.<run-id>.localhost:21080` from this machine. `up` starts at most one relay, `add` brings the others. A wallet gets its relays when you add it and keeps that list; with one relay in the lab you can leave `--relay` out. The zap service needs no list, because each payer names the relays for the receipt. To put another relay behind an address that is in use, remove the old one and give its name to the new one: `a21 add demo khatru --name strfry`. It starts empty. area21 does not repair what the parts make of that: Alby Hub, for one, announces itself only when it starts, so apps on the new relay cannot find it. Removing `bitcoind` or `lnd` leaves the parts that use it running without it. They cannot use a new one, so `add` refuses until you remove them. A relay added with `local:` stays in the lab until you press Ctrl-C.

Every lab is a small internet of its own. A part answers at `<name>.example.com`, and at the short name as well; any other name does not exist, as on the internet. No part can open a connection to the internet, except by address in the first second after it starts. Parts have no IPv6 between them: the nodes drop it, because the rules of the lab would not cover it. A cluster made by an older `a21` lacks this until you run `a21 cluster init` again, which interrupts nothing; `a21 doctor` tells. `lab-dns` answers the names. It is equipment of the lab and not a part, so `status` gives its state apart from the parts, and `stop` and `rm` do not take it. Its log on the dashboard shows which address in the lab asked for which name and whether it exists, so you see when a program looks for something outside. A `local:` relay is the exception: it runs on this machine, outside the lab, and keeps its own names and connections. Labs made by an older `a21` have none of this: `add` asks you to create them again.

`stop` and `start` show what the other parts make of an outage; area21 does not restart or repair them for it. Each Lightning node has a `bitcoind` of its own, so while the `bitcoind` part is stopped CLN and LND keep running, start again if you ask, and hear of no new blocks. After `start` they can need about a minute to hear of them again, because Bitcoin Core tries a lost peer once a minute. A payment or channel made while `bitcoind` was stopped can stay unconfirmed for good: see [A transaction no block takes](#a-transaction-no-block-takes). Every part with data has a volume that lasts until `rm` or `down`, so the data also survives a pod that Kubernetes replaces. khatru, the zap service and a relay of your own without `data:` keep everything in memory and come back empty. `start` returns when that part is ready; the others may need some seconds more to reconnect, as Alby Hub does after LND returns. It refuses while something the part needs is stopped, except for a relay and, for CLN and LND, `bitcoind`. A `local:` relay you stop and start yourself.

After `a21 obs up`, `http://grafana.localhost:21080/d/area21-lab` shows every part of a lab, your own included: whether it is up, down, stopped or just started, its restarts, processor and memory use, and image. A lab stays readable there for 7 days after `down`: pick a time when it ran, and a day or less at a time, because over several days a short lab falls between two points. The same page holds the logs of every part, from its first line to its last, also of a part that ended at once: choose parts, or search for text. It shows the newest 1,000 lines that fit your choice. It needs nothing from the parts themselves; a program that writes to a file of its own instead of its output shows nothing there. Logs can hold secrets, so use no real keys in a lab. For a `local:` relay it shows the connection to your program, not the program or its logs.

Inside `area21/`, `.mise.toml` automatically scopes `KUBECONFIG` to `~/.config/area21/kubeconfig.yaml`. Outside `area21/`:

```bash
KUBECONFIG=$(a21 kubeconfig) kubectl get ns
```

## A Relay That Works Against Its Users

`hostile-relay` stands in front of a relay of the lab and looks like any other relay to whoever uses it. Tell a wallet or a client to use it, and see how it copes:

```bash
a21 add demo hostile-relay --in-front-of strfry --steps lose-answers.yaml
a21 add demo alby-hub --relay hostile-relay
```

```yaml
# lose-answers.yaml: the wallet pays, and the app never hears of it
steps:
  - do: drop        # drop, delay, repeat, change or hang-up
    from: relay     # relay: on its way to a client; client: sent by one
    kind: 23195     # only events of this kind; or message: REQ, EOSE, ...; neither: everything
    skip: 2         # leave the first two alone
    times: 1        # act once; without it, always
```

`delay` and `repeat` take `wait: 5s`; later messages that are not delayed overtake it, which is how to put them out of order, while messages with the same delay keep theirs. An event dropped from a client can be answered with `say: accepted` or `say: refused`; without `say` the client hears nothing. `change` replaces one letter of the content on its way to a client and keeps the signature, so a client that checks it notices. The first step that fits a message and still has a turn acts on it. A step counts, for `skip` and `times`, only messages that no earlier step acted on. Turns are counted over all connections and start again when the part does. Relays hand stored events to everybody who connects, old answers of a wallet too, and those use up turns: for steps that count, use a lab without earlier payments, or leave out `times`. A step that could never act is refused. Without `--steps` it passes everything on, and it never loses a message by itself: when it cannot deliver one, it ends the connection.

It holds no key, so it cannot read encrypted content or sign for anybody, like the operator of a real relay. Its log, on the lab dashboard, has one line per message with what such an operator sees: address, kind, author, receiver, size and which event it answers, and what it did with it; a delayed message has one line when it is held back and one when it goes on. It cannot stand in front of a relay that asks for a login, because a login names the relay it is meant for. The first `add` builds its image and needs the internet for that.

## An App That Pays

`app` plays an app that pays through a wallet, such as a shop's checkout. It is a stand-in until a real app takes its place, and makes no mistake of its own: it never buys again when it does not know whether it paid. Its steps say what it buys, and what it does when the wallet does not answer:

```bash
a21 add demo app --steps buy.yaml      # needs cln and a wallet in the lab
kubectl --kubeconfig ~/.config/area21/kubeconfig.yaml -n a21-demo logs deploy/app
```

```yaml
# buy.yaml
steps:
  - pay: 21                  # sat, for one invoice of cln-alice
    times: 3                 # purchases like this one, one after another; default 1
    wait: 5s                 # before each of them; default 0s
    within: 10s              # how long each try may take, reaching a relay included; default 30s
    no-answer: same-invoice  # what it does then; default give-up
    tries: 2                 # how often it does that; default 1
```

| `no-answer` | What the app does |
|---|---|
| `give-up` | nothing more |
| `ask` | asks the wallet with `lookup_invoice` |
| `same-invoice` | asks the wallet to pay the same invoice again, which no wallet should pay twice |

Its log says what it `sent`, what it `received` and what it did with that, and what it `believes` about each invoice: `paid`, `not paid` or `unknown`. It believes `paid` only with the preimage, and it takes every refusal of a payment for `not paid`, because Nostr Wallet Connect has no error for "maybe". When it asks, it takes `NOT_FOUND` for `not paid` too, but goes on asking while it has tries, because the payment request may still be on its way. What it believes can be wrong, which is the point. The truth is with cln-alice:

```bash
kubectl --kubeconfig ~/.config/area21/kubeconfig.yaml -n a21-demo exec -c lightningd deploy/cln-alice -- lightning-cli --network=regtest listinvoices
```

It has a connection of its own to the wallet, which may spend 10,000 sat in total, and uses the relays named in it. It remembers what it did over `stop` and `start`: a request that was waiting for its answer counts as not answered, and nothing done is done again. To run other steps, remove it and add it again. All its invoices, 50 at most, are made when it is added.

## Neighbours

The real network is open: your app runs among many others. `--name` puts another node, wallet or app in the lab:

```bash
a21 add demo lnd --name lnd-2
a21 add demo alby-hub --name hub-2 --node lnd-2          # which node it pays from
a21 add demo app --name app-2 --wallet hub-2 --steps buy.yaml
a21 add demo app --name app-3 --wallet alby-hub --steps buy.yaml   # shares the first wallet
a21 watch demo --app app-3                               # judge this one; the others are aside
```

With one node or wallet to choose from, `--node` and `--wallet` can be left out. The zap service takes `--node` too. Each app gets a connection of its own from its wallet, also when two share one, and each may spend 10,000 sat through it. An app that is removed and added again under the same name gets its old connection back, with what is left on it. `rm` and `stop` touch only the part you name and say which ones used it. All nodes behind wallets have a channel with `cln-alice`, the shop of every app.

What is still missing beside a real network: only one shop, and nobody yet who comes uninvited. Everybody in the lab was given what they use.

## Warning Lights

`a21 watch` runs beside a lab and warns at the first sign that a payment goes wrong, before an app that guesses does harm. Start it before the app does anything: what went wrong earlier is not shown.

```bash
a21 watch demo                          # until Ctrl-C, or --for 2m
a21 watch demo --purchases 3            # you will buy three times: a fourth paid invoice is harm
a21 watch demo --app app-2              # judge one app among several
```

With `--app`, lights about others are still printed, but marked `(aside, not about the app under test)`, and neither the counts at the end nor `--purchases` include them. A light is aside only when `a21` is sure: it is about the message of another app, or about a part that this app has never used. Before `a21` knows the connection of the app, that is only sure for the messages of apps it knows; what else comes on by then is printed without the mark, and the end tells how many of those turned out to be about others. What was the app's once stays its own, also after `rm`. `--purchases` counts from the moment `a21` knows the connection of the app, and then includes what it bought before. Without `--app` everything counts, for all apps together.

```
04:56:25  DANGER  the wallet told the app "NOT_FOUND ..." while a request that may pay it is still on its way
          who:   the app with the connection "app" of alby-hub, invoice 6ba8e943, 31 sat
          shows: hostile-relay still holds back request dc51947a
          next:  an app that takes this for "not paid" pays again with a new invoice
```

| Light | Means | Comes on when |
|---|---|---|
| `WATCH` | something is missing or odd | a request has no answer after 5 s; a relay lost, held back, repeated or changed a message; a part went away |
| `DANGER` | an app that guesses now guesses wrong | the invoice is paid and the app was not told, or was told no, or it was paid more than 5 s after the app asked; the wallet said yes and nobody was paid; the app asks to pay a second invoice of the same price while the first is paid or can still be paid |
| `HARM` | it happened | more invoices are paid than `--purchases`; a wallet paid on a request that was changed on the way |
| `BLIND` | a21 cannot see something | a relay, a log or a node cannot be read, an app uses a connection that the lab did not hand out, or it pays with a method that a21 does not judge (`multi_pay_invoice`, `pay_keysend`): no light there proves nothing |

It takes nothing from the app, so it works the same for a real one, and it cannot know what an app shows its user. "Not told" means that no answer reached the app over a relay it had asked; whether the app was still listening is not visible, and neither is a notification that the wallet sent beside its answer. It only reads: it is one more subscriber on each honest relay, and it asks the nodes once a second.

## Test Cases

`a21 test` runs a table of test cases. Each case gets a lab of its own: `a21` starts the parts, watches, lets the app act, compares the end with what the case expects, and deletes the lab.

```bash
a21 test testcases/payments.yaml                        # every case, one after another
a21 test testcases/payments.yaml --case "answer is lost"   # the cases with this text in their name
```

```yaml
parts:                                   # what the lab of every case starts with: a part for each job
  chain: bitcoind
  shop-node: cln                         # the node of the shop, which is paid
  wallet-node: lnd                       # the node behind the wallet, which pays
  relay: strfry
for: 30s                                 # how long to watch once the app runs

cases:
  - name: wallet's answer is lost - should learn that it was paid
    add:                                 # added one by one, in this order
      - part: hostile-relay
        in-front-of: relay               # the relay above, whichever it is
        steps:                           # as in a steps file
          - {do: drop, from: relay, kind: 23195, times: 1}
      - part: alby-hub
        relays: [hostile-relay]
    app:                                 # its steps; it starts last, when a21 is watching
      - {pay: 21, wait: 3s, within: 10s, no-answer: ask}
    expected: {paid: 1, believed-paid: 1, worst-light: danger}
```

`add` also takes neighbours, with `name`, `node` and `wallet` as in [Neighbours](#neighbours); an app there needs a name and its `steps`. A case judges only the app under `app:`. A neighbour that shares a hostile relay with the app can use up a step with `times`; then the case is inconclusive, so give the neighbour another relay or the step more turns. On a relay that the app does not use, a step may meet anybody: such a case asks whether the app notices the trouble of others. When the lab has several wallets, `wallet:` beside `app:` names the one it uses; `testcases/payments.yaml` ends with such a case. In Grafana the lights about neighbours are in the list of a run, and not in the counts by colour, except the few that came on before `a21` could tell; a run says how many those were.

A name has the form `<scenario> - should <expectation>`. `paid` counts the purchases whose money reached the shop, `believed-paid` those that the app takes for paid, and `worst-light` is the worst [light](#warning-lights) that may come on: `none`, `watch` or `danger`. Above, `danger` is right even for a good app: the shop is paid while the app does not know yet, which would mislead a poor one.

| A case ends as | When | Exit code |
|---|---|---|
| `PASSED` | all is as expected | 0 |
| `FAILED` | a light was worse, a count differs, or the app was wrong about a purchase it should have been right about | 3 |
| `INCONCLUSIVE` | the run may not show what happened: a step of the hostile relay never acted, or only on others than the app, the app did not get through its purchases, a payment may still go through, the app was started again, or a21 could not see everything | 4 |

With several cases, one that failed decides the exit code, then one that is inconclusive. 1 means that `a21` could not run a case, and it stops there; 2 that the command is wrong, also when a change does not fit. A part that is not ready for a moment, for example because this machine is overloaded, lights `WATCH` and so fails a case with `worst-light: none`; the light names the part. `--keep` leaves the lab running, for one case. The app can spend 10,000 sat in all; beyond that its wallet refuses.

### Results in Grafana

After `a21 obs up`, every run is also kept for Grafana. `a21` prints the address of the run when it ends.

- **All tests**, `http://grafana.localhost:21080/d/area21-tests`: every test with its latest verdict, the failed ones first; the last 20 times you ran `a21 test`, with the verdict of each test; and every run. A test that you change with `--use` or `--set` gets a row of its own. A new test shows up after its first run.
- **One test run**, `/d/area21-run`: what was expected beside what was seen, why it did not pass, the warning lights in the timeline of the parts, and what the parts wrote. For another one, go through All tests, or press `Pick another run`, choose it at the top and click it.

Results and lights stay for 30 days, the state and logs of the parts for 7. What you give to `--use` and `--set` is kept as well, so put no real secrets there. Grafana only shows: `a21` gives the verdict, and works the same without it. If something could not be kept, `a21` says so for that run; `--no-metrics` keeps nothing. The lights of `a21 watch` go to the page of its lab, `/d/area21-lab`.

### Changing a Case

Pick a case and change it from the command line. The file stays as it is.

```bash
a21 test testcases/payments.yaml --use relay=khatru                        # another part in a slot
a21 test testcases/payments.yaml --case honest --set app.1.pay=100         # another value
a21 test testcases/payments.yaml --use relay=khatru --print > khatru.yaml  # save it as a test file, run nothing
```

- `--use <slot>=<part>` takes the slots `chain`, `shop-node`, `wallet-node`, `relay` and `wallet`, and `zap` in a file that has one. So far only `relay` has more than one part to choose from: `strfry`, `nostr-rs-relay`, `khatru`, or [your own](#testing-your-own-relay) as `image:`, `build:`, a part file or a description.
- A description holds the fields of a part file, in YAML or JSON: `--use 'relay={"image": "me/my-relay:dev", "port": 7777, "env": {"LOG_LEVEL": "debug"}}'`. `role` and `name` can be left out. `parts:` in a test file takes the same. It is for your own parts, not for settings of the ones area21 ships.
- `--set <path>=<value>` starts inside a case and counts from 1: `app.1.pay=100`, `expected.paid=0`. Added parts also go by name: `add.hostile-relay.steps.1.times=2`. The value is YAML or JSON, so `app.2='{pay: 5}'` adds a second step to a case with one, and `null` removes what is there. Numbers are whole and plain, here as in a test file: `1.5` and `010` are refused. `for=60s` changes the time of the whole file.
- Both can be repeated and are applied in the order given, to every case that `--case` picks. A change that fits nothing, or makes a case that cannot run, is refused before a lab starts.
- What was changed is printed with each case and again with its verdict. What a case expects stays the same unless you change that too.
- `--override <component>=<tag>` is something else: another version of the same part. A test file does not hold versions, so `--print` refuses it.

In a test file, `relay` always means the relay in that slot, so a case does not name the software there. That is what lets you put another one there. A relative path to a folder or part file counts from where you run `a21`, not from the test file; a `build:` inside a part file counts from that file.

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

## Testing Your Own Relay

`--relay` also takes a relay area21 does not ship, on `up` and `verify`, with any profile that has a relay. It needs Docker and the local k3d cluster.

```bash
a21 verify --profile nostr --relay image:me/my-relay:dev   # from this machine, or pulled when it is not here
a21 verify --profile nostr --relay build:./my-relay        # a folder with a Dockerfile
a21 verify --profile nostr --relay local:7777              # already running on this machine
a21 verify --profile zaps --relay ./my-relay.yaml          # a part file
a21 verify --parts bitcoind,./my-relay.yaml                # also as one of your own list of parts
```

`image:` and `build:` work when the image exposes exactly one port. The relay is named after the image or folder, with `my-` in front when that name belongs to a shipped part or starts with a digit. Otherwise describe the relay in a part file:

```yaml
name: my-relay         # also its name on the scorecard
role: relay            # the only role your own part can fill so far
build: ./my-relay      # next to this file; or image: me/my-relay:dev, or local: "7777"
port: 7777             # default: the one port the image exposes
health: /healthz       # default: ready once the port answers
metrics: /metrics      # scraped by Prometheus when set
args: ["--verbose"]    # replaces CMD; ENTRYPOINT stays
env: { LOG_LEVEL: debug }
data: /var/lib/relay   # an empty folder for each lab; hides what the image has there
```

A `local` relay needs no container: start it yourself, on any address `a21` can reach. The lab reaches it through `a21`, so `up` stays in the foreground and Ctrl-C takes that lab down; restarting your relay in between is fine. It takes only `health` and `metrics` from the fields after `port`, and it is not the way to measure load, because every byte passes through a port-forward; one client that stops reading a heavy stream can hold up the others for up to half a minute. Every `local:<port>` is called `local-relay` on the scorecard, so give each relay its own name in a part file when you test more than one.

Results go to the scorecard under the relay's own name as target, never under `baseline`. `--require-auth` checks that your relay demands a login; switching that on is up to its own settings. Each build stays in Docker and on the nodes as `a21-part/<name>:<id>`.

Small defects that are known and left are in [docs/known-issues.md](docs/known-issues.md), and what was measured in [docs/measurements.md](docs/measurements.md).

## Go Harness Usage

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

## License

[MIT](LICENSE). The programs that the lab starts, such as Bitcoin Core, LND, strfry and Grafana, are downloaded as images and keep their own licenses.
