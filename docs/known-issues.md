# Known issues

Small defects and limits that were found, judged not to block, and left. Read the section of what you are about to change, and remove an entry in the change that settles it. A date says when something was seen; it may have changed since.

## Cluster and nodes

- A second `cluster init` on a cluster that a21 did not make adds the IPv6 rule silently, because the first one wrote the kubeconfig that counts as proof. Marking clusters at creation, for example with a k3d runtime label, would settle it.
- `cluster init` fails completely when a node cannot apply the IPv6 rule, and its error prints the whole script. No unit test notices a wrong interface or a missing "gone after a restart" check.
- A hard kill (`kill -9`, power loss) while `cluster init` fixes addresses leaves a new, empty cluster that cannot start; the next `init` gives advice that fails, and a further one reports success. `cluster destroy --force` clears it.
- `init --name X` adopts a running cluster that someone else made, after which `destroy --force` deletes it. The default name `area21` skips the ownership check. A custom cluster whose kubeconfig is lost can only be removed with k3d.
- After a node is deleted on purpose (`k3d node delete`), its node object and log reader stay in Kubernetes, so `doctor` keeps failing on network rules and names a container that is gone.
- `lab/netrules.go`: a cache folder that cannot be written fails `doctor` on a healthy cluster; waiting for a turn is silent, and its timeout prints the hint about a NotReady node; log readers are looked up before the wait, so one replaced meanwhile gives a false "could not check"; the 30 s limit has no test.

## Network of a lab

- `checkNetwork` in `lab/network.go` accepts a ready lab-dns without looking for the rule `lab-only`. An emptied lab whose rule was deleted by hand gets parts without it, although `status` promises it; `status` warns once a part is there.
- Refused tries are printed by `a21 status <lab>` only. The lab dashboard does not have them: a pushed number would be a snapshot, so it needs a reader on the node.

## Actors

- `internal/hostile`: a visit stays open while the relay behind is frozen and its buffers are full, also when the client is gone, until that relay reads again or ends. A step that can never act only because of several earlier steps together is accepted.
- NIP-47 lets a request carry an `expiration`, after which the wallet ignores it. The simulated app sends none, so a request that a relay holds back can still be paid hours later (Alby Hub ignores those older than 6 hours).
- `lab/members.go` knows parts by the name of their deployment (found by reading, not by running). A relay of your own that is called `app` and was added by an older a21 is read as the simulated app, and a part file with that name is refused; give it another `--name`. `rm` of a relay does not name the app as its user once the wallet is gone, because the app's relays are read from the wallet.

## Starting, adding and blaming parts

- A failed `add` of one part prints the logs of every other part after the reason, which buries it.
- `deployFailure` in `lab/helm.go`: a bitcoind failure during a wallet deploy prints "wait for alby-hub to run: timed out" without the "stopped answering" prefix; LND that crashes and returns during a wallet deploy still gets the wallet blamed; zaps do not probe LND or bitcoind at all.
- Blame in `lab/helm.go`: one lab fault hides the other CLN node's real failure, and a bitcoind upgrade that breaks ZMQ is blamed on LND.
- Blame for image pulls in `lab/rollout.go`: ghcr.io answers 403 for an image that does not exist, which counts as a lab fault, so a mistyped tag of area21's own images publishes nothing.
- Several LND labs started at once can make LND crash-loop with "missing address manager namespace", and `verify` then marks lnd red. Seen with LND 0.18.5 in 4 of 5 tries around 2026-12-23, and in none of 3 when started one after another; not tried again with the newer LND. The first cause is not known. A machine that ran out of memory killed lnd, traefik and pushgateway the same day, which may explain part of it: lab pods have no memory request, so the kernel picks them first. Check the kernel log first.
- `image: alpine:3.21` in a part file cannot be imported ("imported 3 times but its nodes do not all have it").
- A part left half set up by a killed `add` counts as present; `add` says to remove it, `status` does not show it.
- No unit test notices when `a21 up` with a `local:` relay says "deleted" for a lab that was already gone.
- Ctrl-C during namespace creation in `lab.Up` can leak the namespace; it needs an ownership mark before it can be deleted safely.
- The volumes of all parts are created one by one, which takes 3 to 4 s each with local-path.

## Connections from this machine

- `lab/tunnel.go`: when a port-forward dies, one worker can close the outage while another still sees the old port, so one outage is recorded as two adjacent ones. The test "program stops - should end the client and remember the refusal" failed once on 2026-12-24 while a lab ran.
- `lab/tunnel.go`: a bridge that freezes and is then replaced in one `verify` still gets a healthy local relay blamed; comparing the bridge pod's uid before and after the checks would be better than guessing from outages. `reconnect()` records a timeout as a cut, where `watch()` uses `isTimeout`. `withChecks` excuses from the first cut, not from the one that ended the checks' port-forward.
- `lab/portforward.go`: a pod that dies between bootstrap and port-forward is not blamed, nothing is published and an earlier green stays; the exit code is non-zero.

## Open surfaces

- Kubernetes shortens the pod's name of a Deployment whose name is longer than about 47 characters, so `a21 surfaces` says "has no pod" and lists its ports under another name (`podOfDeployment` in `lab/surfaces.go`). area21's own names stop at 40.
- A hand-made pod named `surface-scanner-<anything>` is in the CLI list but not on the panel. Both the panel and `isScanner` should match `surface-scanner-[0-9a-f]{8}`, and the test "pod nobody told area21 about" needs such a pod without the label, because it does not notice when the label check is removed.

## Parts of your own

- The `my-` prefix pushes image or folder names of 38 to 40 characters that start with a digit over the limit (`lab/outside.go`). They are refused with advice to use a part file.
- Some Dockerfiles give a new image id on every build without buildx, so images pile up faster than expected.
- Every build leaves an `a21-part/<name>:<id>` image in Docker and on the nodes, and nothing cleans them up; nor is there a command to remove an outside part's old scorecard rows.

## Wallet, zaps and Lightning

- `charts/alby-hub` and `lab/albyhub.go`: no test holds the readiness pattern (`"running":true` can be weakened unnoticed); the pod stays Ready when LND goes away; the 2 minute limit still prints "timed out after 1m0s".
- `cmd/a21-zap/server.go`: each unpaid request polls LND twice a second for up to 11 minutes, with no limit on their number. Requests that wait for payment live only in memory, so a restart loses them.
- `cmd/a21-zap`: the real reason is not returned when the "+" retry fails, and relays beyond the first 10 are dropped without a log line.
- LND may report synced_to_chain=false in a lab that sits idle for hours without new blocks. Not tested.
- CLN documents `pay` as removed after v27.03. The payment checks use it and have to move to `xpay`.
- `fiatjaf.com/nostr`: its relay client does not replace ours yet. At `v0.0.0-20261221195216-00f0edba90f0` `Publish` can report an error for an event the relay accepted if the relay hangs up after its OK (`relay.go:592-608`), and it and ending a `Subscribe` race. Until that is settled, `publishOnce` in `cmd/a21-zap/server.go` and the exchange in `verify/nwc.go` stay ours.
- `fiatjaf.com/nostr`: at the same version it repairs malformed events while decoding (kind cut to 16 bits, capital or non-hex digits accepted) and hashes control characters unescaped, so relays refuse its ids. Never call its `Sign`, `CheckID`, `VerifySignature`, `GetID` or JSON decoding on real events; `internal/nostrwire` does that work.

## Monitoring and scorecard

- `verify` cannot tell a check that failed because the cluster ran out of memory from a real failure. A restarted traefik or an OOMKilled pod during the run should count as "not judged".
- Loki keeps 7 days with no limit on size, and the volume is not limited either.
- An older build that publishes to a shared scorecard returns the rows it does not know to "planned". Publish only from the newest build.
- When two runs of `verify` publish to one target, the last writer wins, and there is no run id.

## Working on area21

- `a21 doctor` advises `mise install` in the area21 repo when `k3d` or `helm` is missing, which does not help in other folders: mise switches the tools on only inside the clone.
- `go vet` fails on Windows, because `lab/members_test.go` uses `lockPollInterval`, which exists on unix only. The program itself builds.
- The images of the relay and the zap service have a tag that can be reused. Bump it in `versions.yaml` when their source changes, or an old green outlives the change.
- That `a21 relay build` and `a21 zap build` confirm the image on every node was proven live with a throwaway image only, and otherwise by unit tests.
