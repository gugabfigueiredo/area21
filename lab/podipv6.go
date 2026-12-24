package lab

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
)

const (
	podIPv6Rule   = "PREROUTING -i cni0 -j DROP"
	podIPv6Script = "/bin/k3d-entrypoint-a21-no-pod-ipv6.sh"

	// WHY: k3d runs every /bin/k3d-entrypoint-*.sh before k3s and gives up on the node when one fails, so this one never does https://github.com/k3d-io/k3d/blob/v5.8.3/pkg/types/fixes/assets/k3d-entrypoint.sh
	keepPodIPv6Out = `#!/bin/sh
ip6tables -w 5 -t raw -C ` + podIPv6Rule + ` 2>/dev/null || ip6tables -w 5 -t raw -I ` + podIPv6Rule + ` || echo "pods can use IPv6"
exit 0
`
	installPodIPv6 = `printf %s "$1" > ` + podIPv6Script + `.new && chmod 755 ` + podIPv6Script + `.new && mv ` + podIPv6Script + `.new ` + podIPv6Script + ` && ` + podIPv6Script + ` && ip6tables -w 5 -t raw -C ` + podIPv6Rule

	ipv6NoRule     = "it has no rule against it"
	ipv6Unfiltered = "it does not filter between its pods"
	ipv6NotKept    = "its rule against it will be gone after a restart"
	ipv6OpenNode   = "a pod reached the node"
	ipv6OpenPod    = "a pod reached another pod"
	ipv6Tried      = "tried"

	// A closed port refuses whoever reaches it, and a dropped packet gets no answer. The pod asks itself first, to prove that the question works.
	tryPodIPv6 = `if ! ip6tables -w 5 -t raw -C ` + podIPv6Rule + ` 2>/dev/null; then echo "` + ipv6NoRule + `"
elif [ ! -x ` + podIPv6Script + ` ]; then echo "` + ipv6NotKept + `"; fi
[ "$(cat /proc/sys/net/bridge/bridge-nf-call-ip6tables 2>/dev/null)" = 1 ] || echo "` + ipv6Unfiltered + `"
own() { sed -n 's,.*inet6 \(fe80[^/ ]*\)/.*,\1,p' | head -n 1; }
asker= self= other=
for id in $(crictl pods -q --state ready); do
  pid=$(crictl inspectp -o go-template --template '{{.info.pid}}' "$id" 2>/dev/null) || continue
  nsenter -t "$pid" -n ip route 2>/dev/null | grep -q '^default via .* dev eth0' && [ "$(readlink "/proc/$pid/ns/net")" != "$(readlink /proc/1/ns/net)" ] || continue
  addr=$(nsenter -t "$pid" -n ip -6 addr show dev eth0 scope link 2>/dev/null | own)
  [ -n "$addr" ] || continue
  if [ -z "$asker" ]; then asker=$pid self=$addr; else other=$addr; break; fi
done
node=$(ip -6 addr show dev cni0 scope link 2>/dev/null | own)
answers() { nsenter -t "$asker" -n wget -T 2 -O /dev/null "http://[$1%eth0]:9/" 2>&1 | grep -q refused; }
[ -n "$asker" ] && [ -n "$node" ] && answers "$self" || exit 0
answers "$node" && echo "` + ipv6OpenNode + `" &
[ -n "$other" ] && answers "$other" && echo "` + ipv6OpenPod + `" &
wait
echo ` + ipv6Tried
)

// ErrPodIPv6Untried means that nobody could try whether pods reach each other over IPv6.
var ErrPodIPv6Untried = errors.New("IPv6 between pods not tried")

// PodIPv6Error lists the nodes whose pods can pass the network rules over IPv6, now or after a restart.
type PodIPv6Error struct {
	Cluster string
	Nodes   []string
}

func (e *PodIPv6Error) Error() string {
	return "parts can get past the network rules over IPv6: " + strings.Join(e.Nodes, "; ")
}

// KeepPodIPv6Out makes every node of a k3d cluster drop the IPv6 traffic of its pods, from now on and after each restart.
// WHY: k3s applies network rules to IPv6 only in a cluster that has IPv6 addresses, but pods have link-local ones anyway https://docs.k3s.io/networking/basic-network-options#dual-stack-ipv4--ipv6-networking
func KeepPodIPv6Out(ctx context.Context, runner CommandRunner, cluster string) error {
	nodes, err := k3dNodes(ctx, runner, cluster, "server", "agent")
	if err != nil {
		return err
	}
	for _, node := range nodes {
		if _, err := runner.Run(ctx, "docker", "exec", node, "sh", "-c", installPodIPv6, "sh", keepPodIPv6Out); err != nil {
			return fmt.Errorf("keep the pods of %s off IPv6: %w", node, err)
		}
	}
	return nil
}

// CheckPodIPv6 lets a pod of every node try its node, and a neighbour if it has one, over IPv6: nobody may answer.
func CheckPodIPv6(ctx context.Context, runner CommandRunner, kubeconfig, kubeContext string) error {
	cluster, err := localClusterName(kubeconfig, kubeContext)
	if err != nil {
		return fmt.Errorf("%w: this is not a local k3d cluster", ErrPodIPv6Untried)
	}
	nodes, err := k3dNodes(ctx, runner, cluster, "server", "agent")
	if err != nil {
		return fmt.Errorf("check IPv6 between pods: %w", err)
	}
	slices.Sort(nodes)
	found, failed := make([][]string, len(nodes)), make([]error, len(nodes))
	var wg sync.WaitGroup
	for i, node := range nodes {
		wg.Go(func() {
			out, err := runner.Run(ctx, "docker", "exec", node, "sh", "-c", tryPodIPv6)
			found[i], failed[i] = strings.Split(strings.TrimSpace(string(out)), "\n"), err
		})
	}
	wg.Wait()
	open := &PodIPv6Error{Cluster: cluster}
	var untried []string
	for i, node := range nodes {
		if failed[i] != nil {
			continue
		}
		tried := slices.Contains(found[i], ipv6Tried)
		problems := slices.DeleteFunc(found[i], func(line string) bool { return line == "" || line == ipv6Tried })
		switch {
		case len(problems) > 0:
			open.Nodes = append(open.Nodes, node+": "+strings.Join(problems, ", "))
		case !tried:
			untried = append(untried, node)
		}
	}
	if len(open.Nodes) > 0 {
		return open
	}
	if err := errors.Join(failed...); err != nil {
		return fmt.Errorf("check IPv6 between pods: %w", err)
	}
	if len(untried) > 0 {
		return fmt.Errorf("%w: it takes a running pod on %s", ErrPodIPv6Untried, strings.Join(untried, ", "))
	}
	return nil
}
