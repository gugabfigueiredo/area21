package lab

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
)

const startTimeout = "3m"

// ErrPartStopped reports a part that has to run before the change can work.
var ErrPartStopped = errors.New("part is stopped")

// Stopped reports a part that no longer runs and the running parts that use it.
// Forgets is true when the part has no volume and comes back empty.
type Stopped struct {
	Part    string
	UsedBy  []string
	Forgets bool
}

// Stop ends one part of a running lab and leaves its address, settings and volume for Start.
func (m *Manager) Stop(ctx context.Context, namespace, name string) (Stopped, error) {
	var out Stopped
	err := m.withPart(ctx, namespace, name, func(kc, ns string, present members, part member) error {
		if err := checkStoppable(part); err != nil {
			return err
		}
		releases, _ := partReleases(part.role, part.name)
		if err := m.scale(ctx, kc, ns, releases, 0); err != nil {
			return changeFailure(ctx, "stop", part.name, err)
		}
		if err := m.waitPodsGone(ctx, kc, ns, releases); err != nil {
			return changeFailure(ctx, "stop", part.name, err)
		}
		out = Stopped{Part: part.name, Forgets: !part.keepsData && part.component != HostileRelay && part.component != WaitingShop}
		for _, user := range present.usersOf(part) {
			if m, ok := present.named(user); ok && !m.stopped {
				out.UsedBy = append(out.UsedBy, user)
			}
		}
		return nil
	})
	return out, err
}

// Start brings a stopped part back at the same address and returns when it is ready.
func (m *Manager) Start(ctx context.Context, namespace, name string) error {
	return m.withPart(ctx, namespace, name, func(kc, ns string, present members, part member) error {
		needs := needsOf(part)
		if missing := missingRoles(present, Part{Role: part.role, Needs: needs}); len(missing) > 0 {
			return fmt.Errorf("%w: %s needs %s, which %s does not have", ErrInvalidParts, part.name, strings.Join(missing, " and "), ns)
		}
		if err := checkUsed(ns, present, part); err != nil {
			return err
		}
		if err := checkRunning(ns, present, "start "+part.name, sharedNeeds(Part{Role: part.role, Needs: needs})); err != nil {
			return err
		}
		releases, _ := partReleases(part.role, part.name)
		if err := m.scale(ctx, kc, ns, releases, 1); err != nil {
			return changeFailure(ctx, "start", part.name, err)
		}
		for _, release := range releases {
			if err := m.watched(ctx, kc, ns, release, func(ctx context.Context) error {
				_, err := m.runner.Run(ctx, "kubectl", m.kubectlArgs(kc, "-n", ns, "wait", "--for=jsonpath={.status.readyReplicas}=1", "deployment/"+release, "--timeout="+startTimeout)...)
				// WHY: kubectl wait has no exit code of its own for a condition that did not come true in time https://kubernetes.io/docs/reference/kubectl/generated/kubectl_wait/
				if err != nil && strings.Contains(err.Error(), "timed out waiting for the condition") {
					return partFailure{err}
				}
				return err
			}); err != nil {
				return changeFailure(ctx, "start", part.name, err)
			}
		}
		return nil
	})
}

func changeFailure(ctx context.Context, action, name string, err error) error {
	if ctx.Err() != nil {
		return fmt.Errorf("%s %s: interrupted, so it may be half done; `a21 status` shows the state, and running it again finishes it: %w", action, name, ctx.Err())
	}
	return fmt.Errorf("%s %s: %w", action, name, err)
}

func checkStoppable(part member) error {
	if part.local {
		return fmt.Errorf("%w: %s runs on this machine, so stop and start your own program; the lab keeps its address", ErrPartHeld, part.name)
	}
	if part.scratchData {
		return fmt.Errorf("%w: %s was added by an older a21 without a volume, so stopping it would lose its data; remove it and add it again", ErrInvalidParts, part.name)
	}
	return nil
}

// checkUsed refuses to start a wallet or zap service whose own node is gone or stopped.
func checkUsed(ns string, present members, part member) error {
	if part.uses == "" || part.role == RoleApp {
		return nil
	}
	used, ok := present.named(part.uses)
	switch {
	case !ok:
		return fmt.Errorf("%w: %s needs %s, which %s does not have", ErrInvalidParts, part.name, part.uses, ns)
	case used.stopped:
		return fmt.Errorf("%w: cannot start %s while %s in %s is stopped; start it first", ErrPartStopped, part.name, used.name, ns)
	}
	return nil
}

// sharedNeeds leaves out the role of which a part uses one that it names itself.
func sharedNeeds(p Part) []Role {
	used, one := usedRole(p)
	return slices.DeleteFunc(slices.Clone(p.Needs), func(r Role) bool { return one && r == used })
}

// WHY: relays are left out, because a wallet or a zap service without its relay is a state worth testing (NIP-47, NIP-57), and so are an app without its wallet and a Lightning node whose own bitcoind hears of no new blocks https://github.com/lightning/bolts/blob/master/05-onchain.md
func needsOf(part member) []Role {
	if part.role == RoleApp {
		return nil
	}
	for _, spec := range partSpecs() {
		if spec.Role == part.role && spec.component() == part.component {
			return slices.DeleteFunc(slices.Clone(spec.Needs), func(r Role) bool { return r == RoleRelay || r == RoleChain })
		}
	}
	return nil
}

func channelPeers(role Role) []Role {
	switch role {
	case RoleShopNode:
		return []Role{RoleWalletNode}
	case RoleWalletNode:
		return []Role{RoleShopNode}
	}
	return nil
}

func missingRoles(present members, part Part) []string {
	var out []string
	for _, need := range part.Needs {
		if _, ok := present.filling(need); !ok {
			out = append(out, part.describeNeed(need))
		}
	}
	return out
}

func checkRunning(ns string, present members, action string, needs []Role) error {
	var stopped []string
	for _, need := range needs {
		for _, m := range present.all(need) {
			if m.stopped && need != RoleRelay {
				stopped = append(stopped, m.name)
			}
		}
	}
	if len(stopped) > 0 {
		return fmt.Errorf("%w: cannot %s while %s in %s is stopped; start it first", ErrPartStopped, action, strings.Join(stopped, " and "), ns)
	}
	return nil
}

func (m *Manager) requireBitcoind(ctx context.Context, kc, ns, action string) error {
	present, err := m.labMembers(ctx, kc, ns)
	if err != nil {
		return err
	}
	return checkRunning(ns, present, action, []Role{RoleChain})
}

func (m *Manager) scale(ctx context.Context, kc, ns string, releases []string, replicas int) error {
	args := append([]string{"-n", ns, "scale", "deployment"}, releases...)
	_, err := m.runner.Run(ctx, "kubectl", m.kubectlArgs(kc, append(args, fmt.Sprintf("--replicas=%d", replicas))...)...)
	return err
}
