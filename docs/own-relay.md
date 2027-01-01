# Testing your own relay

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
