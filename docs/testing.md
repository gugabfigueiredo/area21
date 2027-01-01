# Testing payments

How to put trouble into a lab, watch for the first sign of harm, and write test cases.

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
a21 add demo app --steps buy.yaml      # needs a shop and a wallet in the lab
kubectl --kubeconfig ~/.config/area21/kubeconfig.yaml -n a21-demo logs deploy/app
```

```yaml
# buy.yaml
steps:
  - pay: 21                  # sat, for one invoice of the shop
    times: 3                 # purchases like this one, one after another; default 1
    wait: 5s                 # before each of them; default 0s
    # every: 1m              # instead of wait, with times: from the start of one of them to the start of the next, at least
    within: 10s              # how long each try may take, reaching a relay included; default 30s
    no-answer: same-invoice  # what it does then; default give-up
    tries: 2                 # how often it does that; default 1
```

| `no-answer` | What the app does |
|---|---|
| `give-up` | nothing more |
| `ask` | asks the wallet with `lookup_invoice` |
| `same-invoice` | asks the wallet to pay the same invoice again, which no wallet should pay twice |

Its log says what it `sent`, what it `received` and what it did with that, and what it `believes` about each invoice: `paid`, `not paid` or `unknown`. It believes `paid` only with the preimage, and it takes every refusal of a payment for `not paid`, because Nostr Wallet Connect has no error for "maybe". When it asks, it takes `NOT_FOUND` for `not paid` too, but goes on asking while it has tries, because the payment request may still be on its way. What it believes can be wrong, which is the point. The truth is with the shop, `cln-alice` unless you chose [LND](labs.md#lnd-and-core-lightning-trade-places):

```bash
kubectl --kubeconfig ~/.config/area21/kubeconfig.yaml -n a21-demo exec -c lightningd deploy/cln-alice -- lightning-cli --network=regtest listinvoices
kubectl --kubeconfig ~/.config/area21/kubeconfig.yaml -n a21-demo exec -c lnd deploy/lnd-shop -- lncli --network=regtest listinvoices   # with LND as the shop
```

It has a connection of its own to the wallet, which may spend 10,000 sat in total, and uses the relays named in it. It remembers what it did over `stop` and `start`: a request that was waiting for its answer counts as not answered, and nothing done is done again. To run other steps, remove it and add it again. All its invoices, 50 at most, are made when it is added.

## A Shop That Takes The Money Later

`waiting-shop` sells for the shop's node. It accepts a payment, holds it for a while and only then takes the money, as an escrow does. Until it does, the payment hangs, and a wallet can say neither yes nor no:

```bash
a21 up --parts bitcoind,shop-node=lnd,lnd,strfry,alby-hub --run-id demo
a21 add demo waiting-shop --hold 20s   # from 1s to 1h
a21 add demo app --steps buy.yaml
```

Apps that are added after it get their invoices from it; an app that was there before keeps those it has. It needs LND as the shop's node, because Core Lightning has no such invoices of its own. The time counts from when LND accepted the last part of a payment. It holds the invoice key of LND, which cannot pay, and it leaves alone the invoices it did not make. It goes on after `stop` and `start`. While it is stopped nobody takes the money. Removed, it takes its secrets along, also when you add it again: what hangs then hangs until LND returns it, which takes more blocks than a lab makes by itself, and an app that still has invoices of it has to be added again too. Its log says when it holds a payment and when it took the money.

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

Not possible yet: an app of your own in the place of the simulated one, and a relay that runs on this machine (`local:`).

A passed test does not prove that an app is safe with real money.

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

`add` also takes neighbours, with `name`, `node` and `wallet` as in [Neighbours](labs.md#neighbours); an app there needs a name and its `steps`. A case judges only the app under `app:`. A neighbour that shares a hostile relay with the app can use up a step with `times`; then the case is inconclusive, so give the neighbour another relay or the step more turns. On a relay that the app does not use, a step may meet anybody: such a case asks whether the app notices the trouble of others. When the lab has several wallets, `wallet:` beside `app:` names the one it uses; `testcases/payments.yaml` ends with such a case. In Grafana the lights about neighbours are in the list of a run, and not in the counts by colour, except the few that came on before `a21` could tell; a run says how many those were.

`during` stops a part while the case runs and starts it again, one or more times:

```yaml
    during:
      - {at: 5s, stop: wallet, for: 3s}  # at: after the app was started; for: until a21 starts it again
```

`stop` takes the name of a part, or its job when one part alone does it, so that the case still holds with another part there. Relays and Lightning nodes cannot be stopped in a case yet, because `a21` learns from them what happened, and neither can the app under test. A part needs some seconds to stop and to get ready, so it is away longer than `for`. With `waiting-shop` in the lab, a restart counts only when a payment of the app was under way until the part was gone, by what the nodes say; otherwise the case is inconclusive. So a wallet that finishes its payments before it stops needs a longer `hold`, or nothing hangs across the restart. A part that is not ready 3 minutes after its start counts as broken, on a slow machine too. Without `waiting-shop`, `a21` can only tell whether the app was in the middle of a purchase.

Outages run by the clock and not by what the app does, so give the app a pace with `every` when there are several: without it, a purchase that ends early moves all later ones. `testcases/outages.yaml` uses this: the app buys six times, and during each payment the wallet restarts while `waiting-shop` holds the money. Six times, because such a fault can depend on a race inside the wallet, and one good run would prove little. The shop takes the money 15 s after it arrived, and a wallet has to know of it 30 s after the app asked. The app begins a purchase every 45 s, so each restart falls into its payment whatever the wallet said about the one before. The case before it is the same without the restarts, so the two together tell whether they make the difference. `--use wallet-node=cln` runs both with the wallet on Core Lightning.

A name has the form `<scenario> - should <expectation>`. `paid` counts the purchases whose money reached the shop, `believed-paid` those that the app takes for paid, and `worst-light` is the worst [light](#warning-lights) that may come on: `none`, `watch` or `danger`. Above, `danger` is right even for a good app: the shop is paid while the app does not know yet, which would mislead a poor one.

| A case ends as | When | Exit code |
|---|---|---|
| `PASSED` | all is as expected | 0 |
| `FAILED` | a light was worse, a count differs, or the app was wrong about a purchase it should have been right about | 3 |
| `INCONCLUSIVE` | the run may not show what happened: a step of the hostile relay never acted, or only on others than the app, the app did not get through its purchases, a payment may still go through, the app was started again, a part that was stopped did not run again, or was away while no payment of the app could be hurt by it, or a21 could not see everything | 4 |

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
a21 test testcases/payments.yaml --use shop-node=lnd --use wallet-node=cln  # the two nodes trade places
a21 test testcases/payments.yaml --case honest --set app.1.pay=100         # another value
a21 test testcases/payments.yaml --use relay=khatru --print > khatru.yaml  # save it as a test file, run nothing
```

- `--use <slot>=<part>` takes the slots `chain`, `shop-node`, `wallet-node`, `relay` and `wallet`, and `zap` in a file that has one. `shop-node` and `wallet-node` take `lnd` or `cln`. `relay` takes `strfry`, `nostr-rs-relay`, `khatru`, or [your own](own-relay.md) as `image:`, `build:`, a part file or a description.
- A description holds the fields of a part file, in YAML or JSON: `--use 'relay={"image": "me/my-relay:dev", "port": 7777, "env": {"LOG_LEVEL": "debug"}}'`. `role` and `name` can be left out. `parts:` in a test file takes the same. It is for your own parts, not for settings of the ones area21 ships.
- `--set <path>=<value>` starts inside a case and counts from 1: `app.1.pay=100`, `expected.paid=0`. Added parts also go by name: `add.hostile-relay.steps.1.times=2`. The value is YAML or JSON, so `app.2='{pay: 5}'` adds a second step to a case with one, and `null` removes what is there. Numbers are whole and plain, here as in a test file: `1.5` and `010` are refused. `for=60s` changes the time of the whole file.
- Both can be repeated and are applied in the order given, to every case that `--case` picks. A change that fits nothing, or makes a case that cannot run, is refused before a lab starts.
- What was changed is printed with each case and again with its verdict. What a case expects stays the same unless you change that too.
- `--override <component>=<tag>` is something else: another version of the same part. A test file does not hold versions, so `--print` refuses it.

In a test file, `relay` always means the relay in that slot, so a case does not name the software there. That is what lets you put another one there. A relative path to a folder or part file counts from where you run `a21`, not from the test file; a `build:` inside a part file counts from that file.
