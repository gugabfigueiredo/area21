# Measurements

What was tried or measured while area21 was built, and is not said in [architecture.md](architecture.md). Each holds for the versions and the machine of its day.

| Date | What | Result |
|---|---|---|
| 2026-12-23 | A pod calling a program on this machine directly, `ufw` active | times out, for a program on 127.0.0.1 and on 0.0.0.0 |
| 2026-12-23 | The same through the bridge | 200 of 200 requests, 20 at once |
| 2026-12-23 | One volume per part | 3 to 4 s each, so a lab of four parts starts in 44 s instead of 27 s |
| 2026-12-23 | `stop bitcoind` while CLN still used that part (before each node had its own) | CLN exits after about a minute and returns by itself; LND rides it out |
| 2026-12-23 | A relay's address moves to another relay | Alby Hub keeps its open connection; it announces itself (kind 13194) only at start, so a new relay behind an old address stays silent |
| 2026-12-23 | Alby Hub on two relays, one removed | payments go on over the other |
| 2026-12-23 | Any kind of kill, on the lab dashboard | shown within about 5 s |
| 2026-12-23 | Metrics that parts publish themselves | nostr-rs-relay has 48 series on `7777/metrics`; what strfry serves there is a web page |
| 2026-12-24 | Restarting agents before servers to repair network rules, three nodes | a node stayed dead in 2 of 22 tries; servers first did not |
| 2026-12-24 | Fixing node addresses with k3d's own `subnet` setting | fixes the server alone and can keep it from starting |
| 2026-12-24 | Scan of 65535 ports of one part | about 1 s |
| 2026-12-24 | One more `bitcoind` on an almost empty chain | about 45 MB of memory |
| 2026-12-24 | A `bitcoind` started before its peer | 57 s to sync, 9 s when the peer was already up |
| 2026-12-24 | A new part's name in the lab's name server | answers after 0.14 s |
| 2026-12-24 | Packet counter of a pod's REJECT rule | 6 for 3 tries, and back to 0 when any pod comes or goes |
| 2026-12-29 | Alby Hub v1.24.11, the relay loses its answer to a payment | cln-alice has the money; the app hears nothing for 30 s |
| 2026-12-29 | The same, the relay changes the answer | cln-alice has the money; the check refuses the answer by its signature |
| 2026-12-29 | The same, every request reaches it twice | one answer and one payment each |
| 2026-12-29 | Alby Hub v1.24.11, the first answer to each payment lost, the simulated app gives up (a lab without earlier payments, whose stored answers would use up the steps' turns) | the app does not know; cln-alice was paid once |
| 2026-12-29 | The same, the app asks with `lookup_invoice` | the app knows it is paid, with the preimage |
| 2026-12-29 | The same, the app sends the same invoice again | the wallet refuses with `INTERNAL: this invoice has already been paid`, so the app believes it is not paid, although it is |
| 2026-12-29 | The same, the app buys again with a new invoice (a reaction that was removed the same day) | the app believes it paid once; cln-alice was paid twice |
| 2026-12-29 | A client sends 20 events to strfry and leaves at once | between 2 and 17 of 20 arrive; through the hostile relay, which waits for each `OK`, 20 of 20 |
| 2026-12-29 | The hostile relay holds a payment request back for 15 s, the simulated app is killed after 4 s | cln-alice has the money; the app, started again, does not know |
| 2026-12-31 | Every part stopped and started once, with Bitcoin Core 32.1, LND 0.22.0, CLN 26.12.1, strfry 1.1.4 and Alby Hub 1.24.11 | all came back; LND follows the chain again |
| 2026-12-31 | Only the `bitcoind` in LND's pod restarts, LND 0.22.0 | LND works again after 281 s |
| 2026-12-31 | The disk of this machine more than 85% full | the nodes delete every image no pod uses, also the relay and zap images of area21, which no registry gives them back; khatru and the zap service then fail with "the registry is unavailable" until `a21 relay build` and `a21 zap build`, or `k3d image import` of a copy Docker still has |
| 2026-12-31 | LND sends coins while the miner (`bitcoind` part) is stopped; the miner returns, then LND 0.22.0 is stopped and started | twice of two tries the miner never hears of it: LND logs "already broadcasted", because its own `bitcoind` still holds the transaction. By its source, 0.18.5 sent it again |
| 2026-12-31 | `GET /metrics` on the port of strfry 1.1.4 | its metrics, without a login; 1.0.4 answered with a web page |
