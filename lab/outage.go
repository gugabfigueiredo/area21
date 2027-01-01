package lab

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/gugabfigueiredo/area21/internal/lights"
	"github.com/gugabfigueiredo/area21/internal/wait"
)

// PlannedOutage is a part that is stopped while a case runs. At counts from when the app runs, and For from there until a21 starts the part again.
type PlannedOutage struct {
	Part string
	At   time.Duration
	For  time.Duration
}

type outageFile struct {
	At   wait.Time `yaml:"at"`
	Stop string    `yaml:"stop"`
	For  wait.Time `yaml:"for"`
}

// change is one end of an outage.
type change struct {
	outage int
	part   string
	at     time.Duration
	starts bool
}

// changesOf puts both ends of every outage in order. At the same moment a part comes back before another goes.
func changesOf(outages []PlannedOutage) []change {
	var out []change
	for i, one := range outages {
		out = append(out, change{outage: i, part: one.Part, at: one.At}, change{outage: i, part: one.Part, at: one.At + one.For, starts: true})
	}
	slices.SortStableFunc(out, func(a, b change) int {
		first := 0
		if a.starts != b.starts {
			first = 1
			if a.starts {
				first = -1
			}
		}
		return cmp.Or(cmp.Compare(a.at, b.at), first)
	})
	return out
}

// planOutages refuses outages that cannot happen as written, or that a21 could not judge.
func (tc *TestCase) planOutages(plan []outageFile) error {
	for i, one := range plan {
		outage := PlannedOutage{At: time.Duration(one.At), For: time.Duration(one.For)}
		var err error
		if outage.Part, err = tc.partToStop(one.Stop); err != nil {
			return fmt.Errorf("%d: %w", i+1, err)
		}
		switch {
		case outage.At < 0 || outage.For <= 0:
			return fmt.Errorf("%d: it has the form {at: 5s, stop: wallet, for: 3s}, and for is how long %s stays away", i+1, outage.Part)
		case outage.At+outage.For >= tc.For:
			return fmt.Errorf("%d: %s is started again after %s, and the case ends after %s", i+1, outage.Part, outage.At+outage.For, tc.For)
		}
		tc.During = append(tc.During, outage)
	}
	away := map[string]bool{}
	for _, next := range changesOf(tc.During) {
		if !next.starts && away[next.part] {
			return fmt.Errorf("%d: %s is stopped already after %s", next.outage+1, next.part, next.at)
		}
		away[next.part] = !next.starts
	}
	return nil
}

// partToStop finds a part by its name, or by its job when one part alone does it.
func (tc *TestCase) partToStop(raw string) (string, error) {
	name := strings.TrimSpace(raw)
	if name == "" {
		return "", errors.New("stop names the part to stop, or its job, such as wallet")
	}
	part, found := tc.present.named(name)
	if !found {
		doing := tc.present.all(Role(name))
		if len(doing) > 1 {
			return "", fmt.Errorf("%w: several parts do the job %s; name one of %s", ErrInvalidParts, name, strings.Join(doing.names(), ", "))
		}
		if len(doing) == 0 {
			return "", fmt.Errorf("%w: the case has no part %q (it has: %s)", ErrPartNotFound, name, describeMembers(tc.present))
		}
		part = doing[0]
	}
	switch part.role {
	case RoleRelay, RoleShopNode, RoleWalletNode:
		return "", fmt.Errorf("%w: a21 learns from %s what happens in the lab, so it could not judge a case in which that is away", ErrInvalidParts, part.name)
	}
	if part.name == AppPart {
		return "", fmt.Errorf("%w: the app under test cannot be stopped, because its log would not show what it did before", ErrInvalidParts)
	}
	return part.name, nil
}

// outageSeen is what came of an outage. From is when a21 began to stop the part, gone when that was done,
// and to when it was ready again, or zero. Failed says why it did not start, and alone that it was not touched any more after that.
type outageSeen struct {
	from, gone, to time.Time
	failed         error
	alone          bool
}

// runOutages stops and starts parts, one after another, and ends early when ctx does. That is no error, but leaves an outage without its end.
// Neither is a part that was told to start and does not get ready, because that can be what the case is there to find; it is left alone from then on.
func runOutages(ctx context.Context, b bench, namespace string, outages []PlannedOutage, notice func(string)) ([]outageSeen, error) {
	began, seen, lost := time.Now(), make([]outageSeen, len(outages)), map[string]bool{}
	for _, next := range changesOf(outages) {
		select {
		case <-ctx.Done():
			return seen, nil
		case <-time.After(time.Until(began.Add(next.at))):
		}
		now := &seen[next.outage]
		if lost[next.part] {
			now.alone = true
			continue
		}
		if next.starts {
			notice("starting " + next.part + " again")
			err := b.Start(ctx, namespace, next.part)
			var broken partFailure
			switch {
			case ctx.Err() != nil:
				return seen, nil
			case errors.Is(err, ErrLabFault), err != nil && !errors.As(err, &broken):
				return seen, err
			case err != nil:
				notice(fmt.Sprintf("%s does not run again: %s", next.part, firstLine(err.Error())))
				now.failed, lost[next.part] = err, true
			default:
				now.to = time.Now()
			}
			continue
		}
		notice("stopping " + next.part)
		now.from = time.Now()
		stopped, err := b.Stop(ctx, namespace, next.part)
		switch {
		case ctx.Err() != nil:
			return seen, nil
		case err != nil:
			return seen, err
		case stopped.Forgets:
			notice(next.part + " keeps its data in memory only, so it comes back without it")
		}
		now.gone = time.Now()
	}
	return seen, nil
}

// outageDoubts lists the outages that did not hit the app as planned.
func (tc TestCase) outageDoubts(seen observation) []string {
	var out []string
	for i, plan := range tc.During {
		var got outageSeen
		if i < len(seen.outages) {
			got = seen.outages[i]
		}
		switch {
		case got.alone:
		case got.from.IsZero():
			out = append(out, fmt.Sprintf("%s was never stopped after %s, so the trouble it stands for did not happen", plan.Part, plan.At))
		case got.failed != nil:
			out = append(out, fmt.Sprintf("%s did not run again after it was stopped, and was left alone from then on: %s", plan.Part, firstLine(got.failed.Error())))
		case got.to.IsZero():
			out = append(out, fmt.Sprintf("%s did not run again before the end; watch longer with for", plan.Part))
		case seen.unread == nil:
			if doubt := tc.missed(plan, got, seen); doubt != "" {
				out = append(out, doubt)
			}
		}
	}
	return out
}

// missed says why an outage may not have mattered to the app. With a shop that holds payments, one of the app has to hang when the part goes.
func (tc TestCase) missed(plan PlannedOutage, got outageSeen, seen observation) string {
	bought := seen.progress.Purchases
	if slices.ContainsFunc(tc.present, func(m member) bool { return m.role == RoleShop }) {
		hangs := slices.ContainsFunc(seen.summary.Payments, func(p lights.Payment) bool {
			return p.Hangs(got.from) && p.Hangs(got.gone) && slices.ContainsFunc(bought, func(one Purchase) bool { return one.Invoice == p.Hash })
		})
		if !hangs {
			return fmt.Sprintf("no payment of the app was under way while %s was stopped after %s", plan.Part, plan.At)
		}
		return ""
	}
	if !slices.ContainsFunc(bought, func(p Purchase) bool { return p.Asked.Before(got.to) && (p.Over.IsZero() || p.Over.After(got.from)) }) {
		return fmt.Sprintf("the app was not in the middle of a purchase while %s was away, so the outage may not have mattered to it", plan.Part)
	}
	if first := slices.IndexFunc(bought, func(p Purchase) bool { return p.Number == 1 }); first >= 0 && plan.At > tc.pause && bought[first].Asked.After(got.from) {
		return fmt.Sprintf("%s was stopped before the app asked for its first payment, and the case plans it the other way round; stop it later with at", plan.Part)
	}
	return ""
}
