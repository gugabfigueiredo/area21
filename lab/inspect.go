package lab

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync"
)

// WHY: the count lives in the network of the pod, which its sandbox holds from start to end, so it outlasts a crash of the part https://kubernetes.io/docs/concepts/workloads/pods/#pod-networking
const readRefusals = `id=$(crictl pods -q --latest --label "io.kubernetes.pod.uid=$1") && pid=$(crictl inspectp -o go-template --template '{{.info.pid}}' "$id") && cat "/proc/$pid/net/snmp"`

// PartState is how one pod of a lab is doing. Uncounted says why Refused is not known, and is empty when it is.
type PartState struct {
	Name       string
	State      string
	Refused    int
	Uncounted  string
	OutsideLab bool
}

// LabState is one lab with its name server and its parts. Without Limited no rule keeps the parts in the lab.
type LabState struct {
	Namespace  string
	NameServer string
	Limited    bool
	Parts      []PartState
}

const (
	stateRunning  = "running"
	stateNotReady = "not ready"
	stateStopped  = "stopped"
	stateNoPod    = "no pod"
	stateMissing  = "missing"

	labRule = "lab-only"
)

// Inspect says how every part of one lab is doing and how many of its connection tries were refused by the network.
func (m *Manager) Inspect(ctx context.Context, namespace string) (LabState, error) {
	kc, ns, err := m.labTarget(namespace)
	if err != nil {
		return LabState{}, err
	}
	if err := m.requireManagedNamespace(ctx, kc, ns); err != nil {
		return LabState{}, err
	}
	deployments, err := m.deploymentsOf(ctx, kc, ns)
	if err != nil {
		return LabState{}, err
	}
	pods, err := m.surfacePods(ctx, kc, ns)
	if err != nil {
		return LabState{}, err
	}
	limited, err := m.isLimited(ctx, kc, ns)
	if err != nil {
		return LabState{}, err
	}
	_, clusterErr := localClusterName(kc, m.opts.Context)

	state := LabState{Namespace: ns, NameServer: stateMissing, Limited: limited, Parts: make([]PartState, len(deployments))}
	var wg sync.WaitGroup
	for i, d := range deployments {
		pod, found := podOf(d, pods)
		part := &state.Parts[i]
		*part = PartState{Name: d.Metadata.Name, State: d.state(pod, found)}
		if known, ok := d.member(); ok {
			part.OutsideLab = known.local
		}
		switch {
		case d.isStopped() || !found || !pod.running():
			part.Uncounted = "no running pod"
		case !limited:
			part.Uncounted = "not limited"
		case clusterErr != nil:
			part.Uncounted = "not a local k3d cluster"
		default:
			wg.Go(func() {
				count, err := m.refusals(ctx, pod)
				if err != nil {
					part.Uncounted = err.Error()
					return
				}
				part.Refused = count
			})
		}
	}
	wg.Wait()
	state.Parts = slices.DeleteFunc(state.Parts, func(part PartState) bool {
		if part.Name != labDNS {
			return false
		}
		state.NameServer = part.State
		return true
	})
	slices.SortFunc(state.Parts, func(a, b PartState) int { return strings.Compare(a.Name, b.Name) })
	return state, ctx.Err()
}

func (m *Manager) isLimited(ctx context.Context, kc, ns string) (bool, error) {
	out, err := m.runner.Run(ctx, "kubectl", m.kubectlArgs(kc, "-n", ns, "get", "networkpolicies", labRule, "--ignore-not-found=true", "-o", "name")...)
	if err != nil {
		return false, fmt.Errorf("read the network rule of %s: %w", ns, err)
	}
	return strings.TrimSpace(string(out)) != "", nil
}

func podOf(d k8sDeployment, pods []surfacePod) (surfacePod, bool) {
	var last surfacePod
	found := false
	for _, pod := range pods {
		if pod.part() != d.Metadata.Name || pod.Metadata.DeletedAt != "" {
			continue
		}
		if pod.running() && pod.ready() {
			return pod, true
		}
		last, found = pod, true
	}
	return last, found
}

func (d k8sDeployment) isStopped() bool { return d.Spec.Replicas != nil && *d.Spec.Replicas == 0 }

func (d k8sDeployment) state(pod surfacePod, found bool) string {
	switch {
	case d.isStopped():
		return stateStopped
	case !found:
		return stateNoPod
	case pod.running() && pod.ready():
		return stateRunning
	}
	return stateNotReady
}

func (m *Manager) refusals(ctx context.Context, pod surfacePod) (int, error) {
	out, err := m.runner.Run(ctx, "docker", "exec", pod.Spec.Node, "sh", "-c", readRefusals, "sh", pod.Metadata.UID)
	if err != nil {
		return 0, fmt.Errorf("node %s did not answer; `a21 doctor` checks docker and the cluster", pod.Spec.Node)
	}
	return parseRefusals(string(out))
}

// WHY: the kernel names the columns of a protocol in one line and gives their values in the next https://docs.kernel.org/networking/snmp_counter.html
func parseRefusals(snmp string) (int, error) {
	var names []string
	for line := range strings.Lines(snmp) {
		fields := strings.Fields(line)
		if len(fields) == 0 || fields[0] != "Icmp:" {
			continue
		}
		if names == nil {
			names = fields
			continue
		}
		i := slices.Index(names, "InDestUnreachs")
		if i < 0 || i >= len(fields) {
			break
		}
		return strconv.Atoi(fields[i])
	}
	return 0, errors.New("the node gave no count of refusals")
}
