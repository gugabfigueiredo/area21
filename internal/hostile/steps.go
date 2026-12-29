package hostile

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
)

// Action is what the relay does with one message.
type Action string

// Sender says which side a message comes from.
type Sender string

// Answer is what the relay tells a client about an event it drops.
type Answer string

const (
	Drop   Action = "drop"
	Delay  Action = "delay"
	Repeat Action = "repeat"
	Change Action = "change"
	HangUp Action = "hang-up"

	FromClient Sender = "client"
	FromRelay  Sender = "relay"

	Accepted Answer = "accepted"
	Refused  Answer = "refused"

	eventMessage = "EVENT"
	mostTurns    = 1_000_000_000
)

var messages = map[Sender][]string{
	FromClient: {eventMessage, "REQ", "CLOSE", "AUTH", "COUNT"},
	FromRelay:  {eventMessage, "OK", "EOSE", "CLOSED", "NOTICE", "AUTH", "COUNT"},
}

// Wait is a time to wait, written like 5s or 2m.
type Wait time.Duration

// UnmarshalText reads a time such as 5s.
func (w *Wait) UnmarshalText(text []byte) error {
	d, err := time.ParseDuration(string(text))
	if err != nil {
		return fmt.Errorf("wait %q is not a time such as 5s or 2m", text)
	}
	*w = Wait(d)
	return nil
}

// MarshalText writes the time as UnmarshalText reads it.
func (w Wait) MarshalText() ([]byte, error) { return []byte(time.Duration(w).String()), nil }

// Step is one thing the relay does to the messages that fit it. The first step that fits a message and still has a turn acts on it.
type Step struct {
	Do      Action `yaml:"do" json:"do"`
	From    Sender `yaml:"from" json:"from"`
	Message string `yaml:"message" json:"message,omitempty"`
	Kind    *int   `yaml:"kind" json:"kind,omitempty"`
	Skip    int    `yaml:"skip" json:"skip,omitempty"`
	Times   int    `yaml:"times" json:"times,omitempty"`
	Wait    Wait   `yaml:"wait" json:"wait,omitempty"`
	Say     Answer `yaml:"say" json:"say,omitempty"`
}

// Steps is everything the relay does; without any it passes on all it gets.
type Steps []Step

// Validate refuses steps that could never act or that ask for something a relay cannot do.
func (s Steps) Validate() error {
	for i, step := range s {
		if err := step.validate(); err != nil {
			return fmt.Errorf("step %d: %w", i+1, err)
		}
		for j, earlier := range s[:i] {
			if earlier.Times == 0 && step.Skip >= earlier.Skip && earlier.covers(step) {
				return fmt.Errorf("step %d can never act: step %d takes every message it fits; give that one times", i+1, j+1)
			}
		}
	}
	return nil
}

func (s Step) validate() error {
	valid, known := messages[s.From]
	switch {
	case !slices.Contains([]Action{Drop, Delay, Repeat, Change, HangUp}, s.Do):
		return fmt.Errorf("do %q is not known (valid: drop, delay, repeat, change, hang-up)", s.Do)
	case !known:
		return fmt.Errorf("from %q must be client or relay", s.From)
	case s.Message != "" && !slices.Contains(valid, s.Message):
		return fmt.Errorf("a %s sends no message %q (valid: %s)", s.From, s.Message, strings.Join(valid, ", "))
	case s.Kind != nil && !s.eventsOnly():
		return fmt.Errorf("only events have a kind, not %s", s.Message)
	case s.Kind != nil && (*s.Kind < 0 || *s.Kind > 65535):
		return fmt.Errorf("kind %d is not from 0 to 65535", *s.Kind)
	case s.Skip < 0 || s.Times < 0:
		return errors.New("skip and times cannot be negative")
	case s.Skip > mostTurns || s.Times > mostTurns:
		return fmt.Errorf("skip and times can be %d at most", mostTurns)
	}
	return s.validateAction()
}

func (s Step) validateAction() error {
	switch {
	case s.Do == Delay && s.Wait <= 0:
		return errors.New("delay needs wait, such as 5s")
	case s.Wait < 0:
		return errors.New("wait cannot be negative")
	case s.Wait > 0 && s.Do != Delay && s.Do != Repeat:
		return fmt.Errorf("wait has no effect on %s", s.Do)
	case (s.Do == Repeat || s.Do == Change) && !s.eventsOnly():
		return fmt.Errorf("%s works on events: set kind, or message: EVENT", s.Do)
	case s.Do == Change && s.From != FromRelay:
		return errors.New("change works on what clients receive: set from: relay")
	case s.Say != "" && s.Say != Accepted && s.Say != Refused:
		return fmt.Errorf("say %q must be accepted or refused", s.Say)
	case s.Say != "" && (s.Do != Drop || s.From != FromClient || !s.eventsOnly()):
		return errors.New("say is for events that are dropped from a client")
	}
	return nil
}

func (s Step) eventsOnly() bool {
	return s.Message == eventMessage || s.Message == "" && s.Kind != nil
}

func (s Step) covers(other Step) bool {
	switch {
	case s.From != other.From:
		return false
	case s.Message == "" && s.Kind == nil:
		return true
	case s.eventsOnly():
		return other.eventsOnly() && (s.Kind == nil || other.Kind != nil && *other.Kind == *s.Kind)
	}
	return s.Message == other.Message
}

func (s Step) fits(from Sender, m message) bool {
	switch {
	case s.From != from:
		return false
	case s.eventsOnly() && m.Type != eventMessage:
		return false
	case s.Message != "" && s.Message != m.Type:
		return false
	}
	return s.Kind == nil || m.Kind != nil && *m.Kind == *s.Kind
}
