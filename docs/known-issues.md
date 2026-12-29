# Known issues

Small defects and limits that were found, judged not to block, and left. Read the section of what you are about to change. The words are those of the day they were found, and names like W2, P1 or pv-w2c-1 are steps of the work at that time, so an entry whose moment has passed still holds until somebody settles it. Remove an entry in the change that does.

## Cluster and nodes

- When `cluster init` is touched next (reviewer P2, does not affect `area21`): a second `init` on a cluster that a21 did not make adds the IPv6 rule silently, because the first one wrote the kubeconfig that counts as proof. Mark clusters at creation, for example with a k3d runtime label, and check that. Also P3: `init` fails completely when a node cannot apply the rule, its error prints the whole script, and no unit test notices a wrong interface or a missing "gone after a restart" check.
- When `cluster init` is next touched: a hard kill (`kill -9`, power loss) while it fixes addresses leaves a new, empty cluster that cannot start; the next `init` gives advice that fails, and a further one reports success. `cluster destroy --force` clears it. Found by the reviewer of pv-w2c-1, 2026-12-24.
- When `a21 cluster init` or `destroy` is next touched: `init --name X` adopts a running cluster someone else made, after which `destroy --force` deletes it; the default name `area21` skips the ownership check; a custom cluster whose kubeconfig is lost can only be removed with k3d (zap review, P2).
- When a lab cluster loses a node on purpose (`k3d node delete`, W2.5 or M6): its node object and log reader stay in Kubernetes, so `doctor` keeps failing on network rules and names a container that is gone. Found by the reviewer, 2026-12-24.
- When `lab/netrules.go` is next touched (reviewer of pv-w2c-3, 2026-12-24, all small): a cache folder that cannot be written fails `doctor` on a healthy cluster; waiting for a turn is silent and its timeout prints the hint about a NotReady node; log readers are looked up before the wait, so one replaced meanwhile gives a false "could not check"; the 30 s limit has no test.

## Network of a lab

- When `lab/network.go` is touched next: `checkNetwork` accepts a ready lab-dns without looking for the rule `lab-only`, so an emptied lab whose rule was deleted by hand gets parts without it, although `status` promises it (`status` warns once a part is there). Let it require the rule too. Reviewer P3, 2026-12-24.
- When a lab dashboard panel for refused tries is wanted: `a21 status <lab>` prints them, the dashboard does not have them; a pushed number would be a snapshot, so it needs a reader on the node.

## Actors

- When `internal/hostile` is touched next (reviewer of pv-w25a-2, 2026-12-29): a visit stays open while the relay behind is frozen and its buffers are full, also when the client is gone, until that relay reads again or ends. A step that is dead only because of several earlier steps together is accepted.
- When the app has to imitate a careful one: NIP-47 lets a request carry an `expiration`, after which the wallet ignores it. The app sends none, so a request that a relay holds back can still be paid hours later (Alby Hub ignores those older than 6 hours).

- When `lab/members.go` is touched next (reviewer of pv-w25b-1, 2026-12-29, by reading): parts are known by the name of their deployment, so a relay of your own that is called `app` and was added by an older a21 is read as the simulated app, and a part file with that name is refused; give it another `--name`. And `rm` of a relay does not name the app as its user once the wallet is gone, because the app's relays are read from the wallet.

## Starting, adding and blaming parts

- When `add` or `up` is touched next: a failed `add` of one part prints the logs of every other part after the reason, which buries it (seen 2026-12-24, `add` of a relay that dies, in a lab with lnd).
- When `deployFailure` in `lab/helm.go` is next touched: a bitcoind failure during a wallet deploy prints "wait for alby-hub to run: timed out" with no "stopped answering" prefix (review P2).
- When `deployFailure` in `lab/helm.go` is next touched: LND that crashes and returns during a wallet deploy still gets the wallet blamed; zaps do not probe LND or bitcoind at all.
- When blame in `lab/helm.go` is next touched: one lab fault hides the other CLN node's real failure, and a bitcoind upgrade that breaks ZMQ is blamed on LND (accepted as P2).
- When image pull blame (`lab/rollout.go`) is next touched: ghcr.io answers 403 for an image that does not exist, which counts as a lab fault, so a mistyped tag of our own images publishes nothing.
- When P1 (a) is committed: several LND labs started at once make LND crash-loop with "missing address manager namespace" and `verify` marks lnd red (2 of 2 on P1 (a), 2 of 3 on 60aef2c, 0 of 3 one after another). Not caused by P1; first cause unknown. It can turn the scorecard red wrongly, so use the bug-fix skill before W2.
- When the LND crash loop is investigated: check the kernel log first. A machine that ran out of memory killed lnd, traefik and pushgateway on 2026-12-23, which made `verify` fail its ingress check. That may explain part of the crash loops; not proven. Lab pods have no memory request, so the kernel picks them first; memory requests in the charts would change that.
- When P1 (a) is committed: `image: alpine:3.21` in a part file cannot be imported ("imported 3 times but its nodes do not all have it"), also on 60aef2c.
- When P1 (c) adds `stop` and `start`: a part left half set up by a killed `add` counts as present; `add` says to remove it, `status` does not show it.
- When P1 (b) touches `holdLocal`: no unit test pins "removed" against "nothing changed"; the reviewer saw both print correctly live.
- When `lab.Up` is next touched: Ctrl-C during namespace creation can leak the namespace; needs an ownership mark before it can be deleted safely (second review, P2).
- When lab start time bothers someone, or CI runs many `verify` runs: create the volumes of all parts at once instead of one by one (local-path takes 3 to 4 s each).

## Connections from this machine

- When `lab/tunnel.go` is touched: TestTunnel "port-forward dies" fails about 2% of runs under `-race`, on `main` too (4 of 180), and was seen once without `-race`. One worker closes the outage while another still sees the old port, so one outage is recorded as two adjacent ones. Another case of it, "program stops - should end the client and remember the refusal", failed once on 2026-12-24 while a lab ran.
- When `lab/tunnel.go` is next touched (review of W1 step c, P2): a bridge that freezes and is then replaced in one `verify` still gets a healthy local relay blamed; compare the bridge pod's uid before and after the checks instead of guessing from outages. `reconnect()` records a timeout as a cut; use `isTimeout` as `watch()` does. `withChecks` excuses from the first cut, not from the one that ended the checks' port-forward.
- When port-forwarding (`lab/portforward.go`) is next touched: a pod that dies between bootstrap and port-forward is not blamed, nothing is published and an earlier green stays; exit code is non-zero (second review, P2).

## Open surfaces

- When a Deployment made with kubectl has a name longer than about 47 characters: Kubernetes shortens the pod's name, so `a21 surfaces` says "has no pod" and lists its ports under another name (`lab/surfaces.go`, `podOfDeployment`). area21's own names stop at 40.
- When `lab/surfaces.go` or the open surfaces panel is touched again: a hand-made pod named `surface-scanner-<anything>` is in the CLI list but not on the panel. Match `surface-scanner-[0-9a-f]{8}` in the panel and in `isScanner`, and add such a pod without the label to the "pod nobody told area21 about" test (removing the label check survives today).

## Parts of your own

- When outside part names are touched again: the `my-` prefix pushes digit-first image or folder names of 38 to 40 characters over the limit (`lab/outside.go:216`). Refused with advice to use a part file; accepted as is by the reviewer.
- When outside images pile up faster than expected: some Dockerfiles give a new image id on every build without buildx (review of step b, P2).
- When outside parts have been used for a while: every build leaves an `a21-part/<name>:<id>` image in Docker and on the nodes, and nothing cleans them up; nor is there a command to remove an outside part's old scorecard rows.

## Wallet, zaps and Lightning

- When `charts/alby-hub` or `lab/albyhub.go` is next touched: test the readiness pattern (`"running":true` can be weakened unnoticed); the pod stays Ready when LND goes away; the 2 minute limit still prints "timed out after 1m0s".
- When the zap service faces many unpaid requests (M7 load): each one polls LND twice a second for up to 11 minutes, with no limit (`cmd/a21-zap/server.go`, zap review, P2).
- When `cmd/a21-zap` next changes: return the real reason when the "+" retry fails, and log when relays beyond the first 10 are dropped (zap review, P2).
- When zaps must survive a restart of the zap service: requests awaiting payment live only in memory (`cmd/a21-zap/server.go`).
- When a persistent lab sits idle for hours: LND may report synced_to_chain=false without new blocks (M3 review, from memory, untested).
- When CLN v27.03 or later is tried: `pay` is documented as removed after it; move the payment checks to `xpay` (M3 review).
- When `fiatjaf.com/nostr` (chosen by the user 2026-12-23 to replace the archived `go-nostr`) is next bumped: test whether its relay client can replace ours. At `v0.0.0-20261221195216-00f0edba90f0` `Publish` can report an error for an event the relay accepted if the relay hangs up after its OK (`relay.go:592-608`), and it and ending a `Subscribe` race. Until then `publishOnce` in `cmd/a21-zap/server.go` and the exchange in `verify/nwc.go` stay ours.
- When `fiatjaf.com/nostr` is next bumped: test whether `internal/nostrwire` can go. At the same version the library repairs malformed events while decoding (kind cut to 16 bits, capital or non-hex digits accepted) and hashes control characters unescaped, so relays refuse its ids. Until then never call its `Sign`, `CheckID`, `VerifySignature`, `GetID` or JSON decoding on real events.

## Monitoring and scorecard

- When W2 starts: `verify` cannot tell a check that failed because the cluster ran out of memory from a real failure; a restarted traefik or an OOMKilled pod during the run should count as "not judged".
- When labs run for days or print a lot: Loki keeps 7 days with no limit on size, and the volume is not limited either.
- When `charts/observability/templates/prometheus.yaml` scrape config is next edited: add a checksum annotation; today a config change does not restart the Prometheus pod.
- When the shared scorecard is used from more than one branch: an M2 build returns the M3 rows to planned; publish only from the newest branch.
- When two verifies may publish to one target (CI, M7): last writer wins and there is no run id (M2 review, P2).

## Working on area21

- When the tests should run on Windows: `lab/members_test.go` uses `lockPollInterval`, which exists on unix only, so `go vet` fails there; the program itself builds.
- When `a21` is reinstalled: use `GOBIN=~/go/bin go install ./cmd/a21`; mise points GOBIN at its own folder, so a plain install leaves the old build first on PATH. README does not say so.
- When the relay or zap source next changes after `658272a`: bump its tag from `0.2.0` first, or an old green outlives the change (mutable tag).
- When the relay or zap source next changes: run `a21 relay build` and `a21 zap build` live once; since W1 step c they confirm the image on every node, proven with a throwaway image and unit tests only.
