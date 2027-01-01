package app

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestSteps_Validate(t *testing.T) {
	for _, tc := range []struct {
		name          string
		input         Steps
		expectedError string
	}{
		{name: "every reaction - should accept them", input: Steps{{Pay: 1}, {Pay: 21, NoAnswer: GiveUp}, {Pay: 21, NoAnswer: Ask, Tries: 3}, {Pay: 21, NoAnswer: SameInvoice}}},
		{name: "as many invoices as allowed - should accept them", input: Steps{{Pay: 21, Times: 50, NoAnswer: SameInvoice, Tries: 4}}},
		{name: "one invoice too many - should refuse", input: Steps{{Pay: 21, Times: 50}, {Pay: 1}}, expectedError: "these steps use 51 invoices, and an app can use 50 at most"},
		{name: "absurd number of times - should refuse before counting", input: Steps{{Pay: 21, Times: 1 << 40}}, expectedError: "step 1: an app can use 50 invoices at most"},
		{name: "no amount - should refuse", input: Steps{{Pay: 1}, {}}, expectedError: "step 2: pay 0 is not from 1 to 100000000 sat"},
		{name: "amount too large - should refuse", input: Steps{{Pay: 100_000_001}}, expectedError: "step 1: pay 100000001 is not from 1 to 100000000 sat"},
		{name: "negative times - should refuse", input: Steps{{Pay: 1, Times: -1}}, expectedError: "step 1: times and tries cannot be negative"},
		{name: "negative tries - should refuse", input: Steps{{Pay: 1, NoAnswer: Ask, Tries: -1}}, expectedError: "step 1: times and tries cannot be negative"},
		{name: "negative wait - should refuse", input: Steps{{Pay: 1, Wait: -1}}, expectedError: "step 1: wait, every and within cannot be negative"},
		{name: "negative within - should refuse", input: Steps{{Pay: 1, Within: -1}}, expectedError: "step 1: wait, every and within cannot be negative"},
		{name: "purchases at a pace - should accept them", input: Steps{{Pay: 1, Times: 2, Every: 1}}},
		{name: "negative pace - should refuse", input: Steps{{Pay: 1, Times: 2, Every: -1}}, expectedError: "step 1: wait, every and within cannot be negative"},
		{name: "longest times - should accept them", input: Steps{{Pay: 1, Wait: longest, Within: longest}, {Pay: 1, Times: 2, Every: longest}}},
		{name: "wait too long - should refuse", input: Steps{{Pay: 1, Wait: longest + 1}}, expectedError: "step 1: wait, every and within can be 24h at most"},
		{name: "pace too slow - should refuse", input: Steps{{Pay: 1, Times: 2, Every: longest + 1}}, expectedError: "step 1: wait, every and within can be 24h at most"},
		{name: "within too long - should refuse", input: Steps{{Pay: 1, Within: longest + 1}}, expectedError: "step 1: wait, every and within can be 24h at most"},
		{name: "pace of one purchase - should refuse", input: Steps{{Pay: 1, Every: 1}}, expectedError: "step 1: every is the time from one purchase to the next; set times to 2 or more"},
		{name: "pace and a wait - should refuse", input: Steps{{Pay: 1, Times: 2, Every: 1, Wait: 1}}, expectedError: "step 1: wait and every both say when the next purchase begins; set one of them"},
		{name: "buying again - should refuse, because no app of the lab makes that mistake", input: Steps{{Pay: 1, NoAnswer: "new-invoice"}}, expectedError: `step 1: no-answer "new-invoice" is not known (valid: give-up, ask, same-invoice)`},
		{name: "unknown reaction - should list the valid ones", input: Steps{{Pay: 1, NoAnswer: "panic"}}, expectedError: `step 1: no-answer "panic" is not known (valid: give-up, ask, same-invoice)`},
		{name: "tries without a reaction - should refuse", input: Steps{{Pay: 1, Tries: 2}}, expectedError: "step 1: tries says how often to ask, or to pay again; set no-answer too"},
		{name: "tries when giving up - should refuse", input: Steps{{Pay: 1, NoAnswer: GiveUp, Tries: 2}}, expectedError: "step 1: tries says how often to ask, or to pay again; set no-answer too"},
		{name: "too many tries - should refuse", input: Steps{{Pay: 1, NoAnswer: Ask, Tries: 51}}, expectedError: "step 1: tries can be 50 at most"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := tc.input.Validate()
			if tc.expectedError != "" {
				require.EqualError(t, err, tc.expectedError)
				return
			}
			require.NoError(t, err)
		})
	}
}

func TestSteps_Purchases(t *testing.T) {
	asks := Step{Pay: 5, Within: defaultWithin, NoAnswer: Ask, Tries: 3}
	buys := Step{Pay: 7, Times: 2, Within: 1e9, NoAnswer: SameInvoice}
	input := Steps{{Pay: 5, NoAnswer: Ask, Tries: 3}, buys}
	assert.Equal(t, []purchase{
		{Step: asks, number: 1, step: 1},
		{Step: buys, number: 2, step: 2},
		{Step: buys, number: 3, step: 2},
	}, input.purchases())
	assert.Equal(t, []int{5, 7, 7}, input.Prices())
	assert.Equal(t, 30*time.Second, time.Duration(defaultWithin))
}

func TestSteps_Pauses(t *testing.T) {
	steps := Steps{{Pay: 1, Wait: 2}, {Pay: 1, Times: 3, Wait: 5}, {Pay: 1, Times: 4, Every: 100}}
	assert.Equal(t, time.Duration(317), steps.Pauses())
}
