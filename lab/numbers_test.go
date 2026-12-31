package lab

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestNumbers(t *testing.T) {
	const (
		before = "parts: {chain: bitcoind, shop-node: cln, wallet-node: lnd, relay: strfry}\nfor: 30s\ncases:\n  - name: a - should b\n    add: [{part: alby-hub}]\n    app: [{pay: "
		after  = "}]\n    expected: {paid: 1, believed-paid: 1, worst-light: none}\n"
		refuse = " is not a plain whole number, such as 21; put it in quotes if it is text"
	)
	app, err := findPart(AppPart)
	require.NoError(t, err)
	for _, tc := range []struct {
		name, input, expectedError string
	}{
		{name: "whole number - should take it", input: "21"},
		{name: "fraction - should refuse it", input: "1.5", expectedError: "1.5" + refuse},
		{name: "fraction of nothing - should refuse it", input: "1.0", expectedError: "1.0" + refuse},
		{name: "power of ten - should refuse it", input: "1e3", expectedError: "1e3" + refuse},
		{name: "number in eights - should refuse it", input: "010", expectedError: "010" + refuse},
		{name: "number in sixteens - should refuse it", input: "0x10", expectedError: "0x10" + refuse},
		{name: "underscore - should refuse it", input: "1_000", expectedError: "1_000" + refuse},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, inCase := ParseTestCases([]byte(before + tc.input + after))
			_, inSteps := readSteps(app, AddOptions{Steps: []byte("steps: [{pay: " + tc.input + "}]\n")})
			if tc.expectedError == "" {
				require.NoError(t, inCase)
				require.NoError(t, inSteps)
				return
			}
			assert.EqualError(t, inCase, "invalid test file: line 6: "+tc.expectedError)
			assert.EqualError(t, inSteps, "invalid steps: line 1: "+tc.expectedError)
		})
	}
}
