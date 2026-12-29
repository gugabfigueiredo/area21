package hostile

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestSteps_Validate(t *testing.T) {
	kind, tooHigh := 23195, 65536
	for _, tc := range []struct {
		name          string
		step          Step
		expectedError string
	}{
		{name: "drop with an answer - should accept it", step: Step{Do: Drop, From: FromClient, Kind: &kind, Say: Accepted}},
		{name: "drop of everything - should accept it", step: Step{Do: Drop, From: FromRelay}},
		{name: "delay - should accept it", step: Step{Do: Delay, From: FromRelay, Message: "EOSE", Wait: Wait(time.Second)}},
		{name: "repeat without wait - should accept it", step: Step{Do: Repeat, From: FromClient, Message: "EVENT"}},
		{name: "change - should accept it", step: Step{Do: Change, From: FromRelay, Kind: &kind}},
		{name: "hang up - should accept it", step: Step{Do: HangUp, From: FromClient, Message: "REQ", Skip: 1, Times: 2}},
		{name: "no action - should refuse it", step: Step{From: FromClient}, expectedError: `step 1: do "" is not known (valid: drop, delay, repeat, change, hang-up)`},
		{name: "no sender - should refuse it", step: Step{Do: Drop}, expectedError: `step 1: from "" must be client or relay`},
		{name: "message the sender never sends - should refuse it", step: Step{Do: Drop, From: FromClient, Message: "EOSE"}, expectedError: `step 1: a client sends no message "EOSE" (valid: EVENT, REQ, CLOSE, AUTH, COUNT)`},
		{name: "kind on another message - should refuse it", step: Step{Do: Drop, From: FromClient, Message: "REQ", Kind: &kind}, expectedError: "step 1: only events have a kind, not REQ"},
		{name: "kind over 16 bits - should refuse it", step: Step{Do: Drop, From: FromClient, Kind: &tooHigh}, expectedError: "step 1: kind 65536 is not from 0 to 65535"},
		{name: "negative times - should refuse it", step: Step{Do: Drop, From: FromClient, Times: -1}, expectedError: "step 1: skip and times cannot be negative"},
		{name: "delay without wait - should refuse it", step: Step{Do: Delay, From: FromClient}, expectedError: "step 1: delay needs wait, such as 5s"},
		{name: "negative wait - should refuse it", step: Step{Do: Repeat, From: FromClient, Kind: &kind, Wait: -1}, expectedError: "step 1: wait cannot be negative"},
		{name: "wait on a drop - should refuse it", step: Step{Do: Drop, From: FromClient, Wait: 1}, expectedError: "step 1: wait has no effect on drop"},
		{name: "repeat of any message - should refuse it", step: Step{Do: Repeat, From: FromRelay}, expectedError: "step 1: repeat works on events: set kind, or message: EVENT"},
		{name: "change of what a client sends - should refuse it", step: Step{Do: Change, From: FromClient, Kind: &kind}, expectedError: "step 1: change works on what clients receive: set from: relay"},
		{name: "unknown answer - should refuse it", step: Step{Do: Drop, From: FromClient, Kind: &kind, Say: "maybe"}, expectedError: `step 1: say "maybe" must be accepted or refused`},
		{name: "answer to a relay - should refuse it", step: Step{Do: Drop, From: FromRelay, Kind: &kind, Say: Accepted}, expectedError: "step 1: say is for events that are dropped from a client"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := Steps{tc.step}.Validate()
			if tc.expectedError != "" {
				require.EqualError(t, err, tc.expectedError)
				return
			}
			assert.NoError(t, err)
		})
	}
}

func TestSteps_Validate_NeverActs(t *testing.T) {
	one, two := 1, 2
	never := "step 2 can never act: step 1 takes every message it fits; give that one times"
	for _, tc := range []struct {
		name          string
		input         Steps
		expectedError string
	}{
		{name: "everything taken before - should refuse", input: Steps{{Do: Drop, From: FromRelay}, {Do: Change, From: FromRelay, Kind: &one}}, expectedError: never},
		{name: "every event taken before - should refuse", input: Steps{{Do: Drop, From: FromRelay, Message: "EVENT"}, {Do: Change, From: FromRelay, Kind: &one}}, expectedError: never},
		{name: "same kind taken before - should refuse", input: Steps{{Do: Drop, From: FromRelay, Kind: &one}, {Do: Change, From: FromRelay, Kind: &one}}, expectedError: never},
		{name: "same message taken before - should refuse", input: Steps{{Do: Drop, From: FromRelay, Message: "EOSE"}, {Do: HangUp, From: FromRelay, Message: "EOSE"}}, expectedError: never},
		{name: "first leaves two and the second skips two - should refuse", input: Steps{{Do: Drop, From: FromRelay, Kind: &one, Skip: 2}, {Do: Change, From: FromRelay, Kind: &one, Skip: 2}}, expectedError: never},
		{name: "first leaves two and the second skips one - should accept", input: Steps{{Do: Drop, From: FromRelay, Kind: &one, Skip: 2}, {Do: Change, From: FromRelay, Kind: &one, Skip: 1}}},
		{name: "first acts once - should accept", input: Steps{{Do: Drop, From: FromRelay, Times: 1}, {Do: Change, From: FromRelay, Kind: &one}}},
		{name: "other kind - should accept", input: Steps{{Do: Drop, From: FromRelay, Kind: &two}, {Do: Change, From: FromRelay, Kind: &one}}},
		{name: "other sender - should accept", input: Steps{{Do: Drop, From: FromClient}, {Do: Change, From: FromRelay, Kind: &one}}},
		{name: "kind first and then every event - should accept", input: Steps{{Do: Drop, From: FromRelay, Kind: &one}, {Do: Repeat, From: FromRelay, Message: "EVENT"}}},
		{name: "more turns than can be counted - should refuse", input: Steps{{Do: Drop, From: FromRelay, Skip: 1 << 40}}, expectedError: "step 1: skip and times can be 1000000000 at most"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := tc.input.Validate()
			if tc.expectedError != "" {
				require.EqualError(t, err, tc.expectedError)
				return
			}
			assert.NoError(t, err)
		})
	}
}

func TestWait_UnmarshalText(t *testing.T) {
	var output Wait
	require.NoError(t, output.UnmarshalText([]byte("5s")))
	assert.Equal(t, Wait(5*time.Second), output)
	require.EqualError(t, output.UnmarshalText([]byte("soon")), `wait "soon" is not a time such as 5s or 2m`)
}
