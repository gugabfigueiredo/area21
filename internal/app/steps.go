// Package app is an app that pays invoices over Nostr Wallet Connect, for tests of wallets and relays.
package app

import (
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/gugabfigueiredo/area21/internal/wait"
)

// Reaction is what the app does when no answer to a payment comes.
type Reaction string

const (
	GiveUp      Reaction = "give-up"
	Ask         Reaction = "ask"
	SameInvoice Reaction = "same-invoice"

	defaultWithin = wait.Time(30 * time.Second)
	mostInvoices  = 50
	mostSat       = 100_000_000
	longest       = wait.Time(24 * time.Hour)
)

// Step is one or more purchases of the same price. Within is how long the app waits for each answer,
// and Every the least time from the start of one purchase to the start of the next.
type Step struct {
	Pay      int       `yaml:"pay" json:"pay"`
	Times    int       `yaml:"times" json:"times,omitempty"`
	Wait     wait.Time `yaml:"wait" json:"wait,omitempty"`
	Every    wait.Time `yaml:"every" json:"every,omitempty"`
	Within   wait.Time `yaml:"within" json:"within,omitempty"`
	NoAnswer Reaction  `yaml:"no-answer" json:"no-answer,omitempty"`
	Tries    int       `yaml:"tries" json:"tries,omitempty"`
}

// Steps is everything the app buys, in order.
type Steps []Step

type purchase struct {
	Step
	number int
	step   int
}

// Validate reports the first step that cannot be followed.
func (s Steps) Validate() error {
	for i, step := range s {
		if err := step.validate(); err != nil {
			return fmt.Errorf("step %d: %w", i+1, err)
		}
		if step.Times > mostInvoices {
			return fmt.Errorf("step %d: an app can use %d invoices at most", i+1, mostInvoices)
		}
	}
	if needed := len(s.Prices()); needed > mostInvoices {
		return fmt.Errorf("these steps use %d invoices, and an app can use %d at most", needed, mostInvoices)
	}
	return nil
}

func (s Step) validate() error {
	reacts := s.NoAnswer != "" && s.NoAnswer != GiveUp
	switch {
	case s.Pay < 1 || s.Pay > mostSat:
		return fmt.Errorf("pay %d is not from 1 to %d sat", s.Pay, mostSat)
	case s.Times < 0 || s.Tries < 0:
		return errors.New("times and tries cannot be negative")
	case s.Wait < 0 || s.Within < 0 || s.Every < 0:
		return errors.New("wait, every and within cannot be negative")
	case max(s.Wait, s.Within, s.Every) > longest:
		return errors.New("wait, every and within can be 24h at most")
	case s.Every > 0 && s.Times < 2:
		return errors.New("every is the time from one purchase to the next; set times to 2 or more")
	case s.Every > 0 && s.Wait > 0:
		return errors.New("wait and every both say when the next purchase begins; set one of them")
	case s.NoAnswer != "" && !slices.Contains([]Reaction{GiveUp, Ask, SameInvoice}, s.NoAnswer):
		return fmt.Errorf("no-answer %q is not known (valid: give-up, ask, same-invoice)", s.NoAnswer)
	case s.Tries > 0 && !reacts:
		return errors.New("tries says how often to ask, or to pay again; set no-answer too")
	case s.Tries > mostInvoices:
		return fmt.Errorf("tries can be %d at most", mostInvoices)
	}
	return nil
}

// Pauses is the least time that passes before the last purchase begins.
func (s Steps) Pauses() time.Duration {
	var out wait.Time
	for _, step := range s {
		times := wait.Time(max(step.Times, 1))
		out += step.Wait*times + step.Every*(times-1)
	}
	return time.Duration(out)
}

// Prices lists the amount in sat of every invoice the steps need, in the order the app uses them.
func (s Steps) Prices() []int {
	var out []int
	for _, p := range s.purchases() {
		out = append(out, p.Pay)
	}
	return out
}

func (s Steps) purchases() []purchase {
	var out []purchase
	for i, step := range s {
		if step.Within == 0 {
			step.Within = defaultWithin
		}
		for range max(step.Times, 1) {
			out = append(out, purchase{Step: step, number: len(out) + 1, step: i + 1})
		}
	}
	return out
}

func (s Step) reactions() int {
	if s.NoAnswer == "" || s.NoAnswer == GiveUp {
		return 0
	}
	return max(s.Tries, 1)
}
