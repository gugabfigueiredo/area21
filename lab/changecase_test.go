package lab

import (
	"os"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestSwap_Refusals(t *testing.T) {
	for _, tc := range []struct {
		name, input, expectedError string
	}{
		{name: "no part - should show the form", input: "relay=", expectedError: "invalid change: --swap relay=: it has the form <slot>=<part>, such as relay=khatru"},
		{name: "no slot - should show the form", input: "=khatru", expectedError: "invalid change: --swap =khatru: it has the form <slot>=<part>, such as relay=khatru"},
		{name: "app - should say that there is one", input: "app=mine", expectedError: "invalid change: --swap app=mine: no other app can fill this slot yet"},
		{name: "part of another slot - should name its own", input: "relay=lnd", expectedError: "invalid change: --swap relay=lnd: invalid parts: lnd fills the wallet-node slot, not relay"},
		{name: "unknown part - should list the parts", input: "relay=nope", expectedError: "invalid change: --swap relay=nope: " + parsePartsError("nope")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			output, err := Swap(tc.input)
			require.EqualError(t, err, tc.expectedError)
			assert.Equal(t, Change{}, output)
		})
	}
}

func TestSet_Refusals(t *testing.T) {
	for _, tc := range []struct {
		name, input, expectedError string
	}{
		{name: "no value - should show the form", input: "app.1.pay", expectedError: "invalid change: --set app.1.pay: it has the form <path>=<value>, such as app.1.pay=100"},
		{name: "gap in the path - should show the form", input: "app..pay=1", expectedError: "invalid change: --set app..pay=1: it has the form <path>=<value>, such as app.1.pay=100"},
		{name: "empty value - should point to null", input: "app.1.pay=", expectedError: "invalid change: --set app.1.pay=: the value is missing; null removes what is there"},
		{name: "two values - should refuse them", input: "app.1.pay=1\n---\n2", expectedError: "invalid change: --set app.1.pay=1\n---\n2: the value is more than one YAML document"},
		{name: "value that is no YAML - should say why", input: "app={", expectedError: "invalid change: --set app={: yaml: line 1: did not find expected node content"},
		{name: "value that holds itself - should refuse it", input: "app=&a [*a]", expectedError: "invalid change: --set app=&a [*a]: yaml: anchor 'a' value contains itself"},
		{name: "fraction - should refuse it", input: "app.1.pay=1.5", expectedError: "invalid change: --set app.1.pay=1.5: line 1: 1.5 is not a plain whole number, such as 21; put it in quotes if it is text"},
		{name: "number in eights inside a step - should refuse it", input: "app.2={pay: 010}", expectedError: "invalid change: --set app.2={pay: 010}: line 1: 010 is not a plain whole number, such as 21; put it in quotes if it is text"},
		{name: "only the start of a document - should ask for the value", input: "app.1.pay=---", expectedError: "invalid change: --set app.1.pay=---: the value is missing; null removes what is there"},
		{name: "merge as a path - should refuse it", input: "app.1.<<={pay: 5}", expectedError: "invalid change: --set app.1.<<={pay: 5}: << merges values while a file is read; set each value by its own path"},
		{name: "part of the lab - should point to swap", input: "parts.relay=khatru", expectedError: "invalid change: --set parts.relay=khatru: use --swap <slot>=<part> for the parts a lab starts with"},
		{name: "path from the top of the file - should point to case", input: "cases.1.name=x", expectedError: "invalid change: --set cases.1.name=x: a path starts inside a case, such as app.1.pay; choose the case with --case"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			output, err := Set(tc.input)
			require.EqualError(t, err, tc.expectedError)
			assert.Equal(t, Change{}, output)
		})
	}
}

func readChange(t *testing.T, raw string) Change {
	t.Helper()
	read := Set
	if raw[0] == '!' {
		read, raw = Swap, raw[1:]
	}
	change, err := read(raw)
	require.NoError(t, err)
	return change
}

func TestChangeTestCases(t *testing.T) {
	const (
		head     = "parts: {chain: bitcoind, shop-node: cln, wallet-node: lnd, relay: strfry}\nfor: 30s\ncases:\n"
		khatru   = "parts: {chain: bitcoind, shop-node: cln, wallet-node: lnd, relay: khatru}\nfor: 30s\ncases:\n"
		first    = "  - name: a - should b\n    add: [{part: alby-hub}]\n"
		expected = "    expected: {paid: 1, believed-paid: 1, worst-light: none}\n"
		buys     = "    app: [{pay: 21, wait: 1s}]\n"
		second   = "  - name: c - should d\n    add: [{part: hostile-relay, name: bad, in-front-of: relay, steps: [{do: drop, from: relay}]}, {part: alby-hub, relays: [bad]}]\n"
		one      = head + first + buys + expected
	)
	for _, tc := range []struct {
		name            string
		input           string
		inputNames      []string
		inputChanges    []string
		expectedOutput  string
		expectedChanged [][]string
		expectedError   string
	}{
		{name: "nothing to change - should keep the file", input: one, inputNames: []string{"a - should b"}, expectedOutput: one, expectedChanged: [][]string{nil}},
		{name: "one of two cases - should leave the other out", input: one + second + buys + expected, inputNames: []string{"c - should d"}, expectedOutput: head + second + buys + expected, expectedChanged: [][]string{nil}},
		{name: "another relay - should be hidden and used under the name of the slot", input: head + second + buys + expected, inputNames: []string{"c - should d"}, inputChanges: []string{"!relay=khatru"}, expectedOutput: khatru + second + buys + expected, expectedChanged: [][]string{{"relay: strfry -> khatru"}}},
		{name: "same relay - should say that nothing changed", input: one, inputNames: []string{"a - should b"}, inputChanges: []string{"!relay=strfry"}, expectedOutput: one, expectedChanged: [][]string{{"relay: strfry as before"}}},
		{name: "same relay in other letters, with spaces - should say that nothing changed", input: one, inputNames: []string{"a - should b"}, inputChanges: []string{"! relay = STRFRY "}, expectedOutput: one, expectedChanged: [][]string{{"relay: strfry as before"}}},
		{name: "file with the relay in other letters - should say that nothing changed", input: "parts: {chain: bitcoind, shop-node: cln, wallet-node: lnd, relay: STRFRY}\nfor: 30s\ncases:\n" + first + buys + expected, inputNames: []string{"a - should b"}, inputChanges: []string{"!relay=strfry"}, expectedOutput: one, expectedChanged: [][]string{{"relay: strfry as before"}}},
		{name: "wallet in other letters - should say that nothing changed", input: head + "  - name: a - should b\n    add: [{part: Alby-Hub}]\n" + buys + expected, inputNames: []string{"a - should b"}, inputChanges: []string{"!wallet=ALBY-HUB"}, expectedOutput: one, expectedChanged: [][]string{{"wallet: alby-hub as before"}}},
		{name: "name with one more space - should not call it the same", input: one, inputNames: []string{"a - should b"}, inputChanges: []string{"name=a - should  b"}, expectedOutput: head + "  - name: a - should  b\n    add: [{part: alby-hub}]\n" + buys + expected, expectedChanged: [][]string{{"name: a - should b -> a - should  b"}}},
		{name: "name in base64 - should find the case", input: head + "  - name: !!binary YSAtIHNob3VsZCBi\n    add: [{part: alby-hub}]\n" + buys + expected, inputNames: []string{"a - should b"}, inputChanges: []string{"app.1.pay=5"}, expectedOutput: head + "  - name: !!binary YSAtIHNob3VsZCBi\n    add: [{part: alby-hub}]\n    app: [{pay: 5, wait: 1s}]\n" + expected, expectedChanged: [][]string{{"app.1.pay: 21 -> 5"}}},
		{
			name: "one value for two cases, changed again - should tell what each case had", input: one + second + buys + expected, inputNames: []string{"a - should b", "c - should d"},
			inputChanges: []string{"app.1={pay: 5}", "app.1.pay=6", "app.2={pay: 7}", "app.2.pay=8", "app.1.no-answer=ask", "app.2=null"}, expectedOutput: head + first + "    app: [{pay: 6, no-answer: ask}]\n" + expected + second + "    app: [{pay: 6, no-answer: ask}]\n" + expected,
			expectedChanged: [][]string{
				{"app.1: {pay: 21, wait: 1s} -> {pay: 5}", "app.1.pay: 5 -> 6", "app.2: not set -> {pay: 7}", "app.2.pay: 7 -> 8", "app.1.no-answer: not set -> ask", "app.2: {pay: 8} -> removed"},
				{"app.1: {pay: 21, wait: 1s} -> {pay: 5}", "app.1.pay: 5 -> 6", "app.2: not set -> {pay: 7}", "app.2.pay: 7 -> 8", "app.1.no-answer: not set -> ask", "app.2: {pay: 8} -> removed"},
			},
		},
		{
			name: "new list for two cases, changed again - should keep the lists apart", input: one + second + buys + expected, inputNames: []string{"a - should b", "c - should d"},
			inputChanges: []string{"add.alby-hub.relays=[relay]", "add.alby-hub.relays.1=relay"}, expectedOutput: head + "  - name: a - should b\n    add: [{part: alby-hub, relays: [relay]}]\n" + buys + expected + "  - name: c - should d\n    add: [{part: hostile-relay, name: bad, in-front-of: relay, steps: [{do: drop, from: relay}]}, {part: alby-hub, relays: [relay]}]\n" + buys + expected,
			expectedChanged: [][]string{{"add.alby-hub.relays: not set -> [relay]", "add.alby-hub.relays.1: relay as before"}, {"add.alby-hub.relays: [bad] -> [relay]", "add.alby-hub.relays.1: relay as before"}},
		},
		{
			name: "step added as a new key for two cases - should keep the values apart", input: one + second + buys + expected, inputNames: []string{"a - should b", "c - should d"},
			inputChanges: []string{"app=null", "app=[{pay: 5}]", "app.1.pay=6"}, expectedOutput: head + first + expected + "    app: [{pay: 6}]\n" + second + expected + "    app: [{pay: 6}]\n",
			expectedChanged: [][]string{{"app: [{pay: 21, wait: 1s}] -> removed", "app: not set -> [{pay: 5}]", "app.1.pay: 5 -> 6"}, {"app: [{pay: 21, wait: 1s}] -> removed", "app: not set -> [{pay: 5}]", "app.1.pay: 5 -> 6"}},
		},
		{
			name: "value that repeats itself by an anchor - should change one place only", input: one, inputNames: []string{"a - should b"},
			inputChanges: []string{"app=[&s {pay: 5}, *s]", "app.1.pay=6"}, expectedOutput: head + first + "    app: [{pay: 6}, {pay: 5}]\n" + expected,
			expectedChanged: [][]string{{"app: [{pay: 21, wait: 1s}] -> [{pay: 5}, {pay: 5}]", "app.1.pay: 5 -> 6"}},
		},
		{name: "wallet that joins later - should be swapped where it joins", input: one, inputNames: []string{"a - should b"}, inputChanges: []string{"!wallet=alby-hub"}, expectedOutput: one, expectedChanged: [][]string{{"wallet: alby-hub as before"}}},
		{
			name: "every kind of change - should make them in their order", input: one, inputNames: []string{"a - should b"},
			inputChanges:    []string{"for=1m", "app.1.pay=5", "app.1.within=2s", "app.1.wait=null", "app.2={pay: 7, times: 2}", "app.1=null", "expected.paid=2", "expected.believed-paid=2", "name=x - should y"},
			expectedOutput:  "parts: {chain: bitcoind, shop-node: cln, wallet-node: lnd, relay: strfry}\nfor: 1m\ncases:\n  - name: x - should y\n    add: [{part: alby-hub}]\n    app: [{pay: 7, times: 2}]\n    expected: {paid: 2, believed-paid: 2, worst-light: none}\n",
			expectedChanged: [][]string{{"for: 30s -> 1m", "app.1.pay: 21 -> 5", "app.1.within: not set -> 2s", "app.1.wait: 1s -> removed", "app.2: not set -> {pay: 7, times: 2}", "app.1: {pay: 5, within: 2s} -> removed", "expected.paid: 1 -> 2", "expected.believed-paid: 1 -> 2", "name: a - should b -> x - should y"}},
		},
		{
			name: "added parts by name, by part and by number - should find each", input: head + second + buys + expected, inputNames: []string{"c - should d"},
			inputChanges:    []string{"add.bad.steps.1.times=2", "add.alby-hub.relays.2=relay", "add.1.steps.1.from=client"},
			expectedOutput:  head + "  - name: c - should d\n    add: [{part: hostile-relay, name: bad, in-front-of: relay, steps: [{do: drop, from: client, times: 2}]}, {part: alby-hub, relays: [bad, relay]}]\n" + buys + expected,
			expectedChanged: [][]string{{"add.bad.steps.1.times: not set -> 2", "add.alby-hub.relays.2: not set -> relay", "add.1.steps.1.from: relay -> client"}},
		},
		{
			name: "steps shared by an anchor - should tell the old value of each case", input: head + first + "    app: &steps [{pay: 21, wait: 1s}]\n" + expected + second + "    app: *steps\n" + expected, inputNames: []string{"a - should b", "c - should d"},
			inputChanges: []string{"app.1.pay=5"}, expectedOutput: head + first + "    app: [{pay: 5, wait: 1s}]\n" + expected + second + "    app: [{pay: 5, wait: 1s}]\n" + expected,
			expectedChanged: [][]string{{"app.1.pay: 21 -> 5"}, {"app.1.pay: 21 -> 5"}},
		},
		{
			name: "step merged from another in the same case - should change only the one named", input: head + first + "    app: [&s {pay: 21, wait: 1s}, {<<: *s, pay: 22}]\n" + expected, inputNames: []string{"a - should b"},
			inputChanges: []string{"app.1.wait=2s"}, expectedOutput: head + first + "    app: [{pay: 21, wait: 2s}, {pay: 22, wait: 1s}]\n" + expected,
			expectedChanged: [][]string{{"app.1.wait: 1s -> 2s"}},
		},
		{name: "file that cannot run - should say so first", input: "for: 1h\n", inputChanges: []string{"for=1m"}, expectedError: "invalid test file: for says how long to watch each case after its app starts, up to 30m0s, such as 60s"},
		{name: "relay that only joins later - should not take it for the slot", input: "parts: {chain: bitcoind, shop-node: cln, wallet-node: lnd}\nfor: 30s\ncases:\n  - name: a - should b\n    add: [{part: strfry}, {part: alby-hub}]\n" + buys + expected, inputNames: []string{"a - should b"}, inputChanges: []string{"!relay=khatru"}, expectedError: `invalid change: --swap relay=khatru: case "a - should b" has no part in the relay slot to swap`},
		{name: "slot that no case fills - should name the case", input: one, inputNames: []string{"a - should b"}, inputChanges: []string{"!zap=zap"}, expectedError: `invalid change: --swap zap=zap: case "a - should b" has no part in the zap slot to swap`},
		{name: "step that is not there - should say how many are", input: one, inputNames: []string{"a - should b"}, inputChanges: []string{"app.3={pay: 1}"}, expectedError: `invalid change: --set app.3={pay: 1}: case "a - should b": app has no 3 (it has 1, counted from 1)`},
		{name: "step 0 - should say that they count from 1", input: one, inputNames: []string{"a - should b"}, inputChanges: []string{"app.0.pay=1"}, expectedError: `invalid change: --set app.0.pay=1: case "a - should b": app has no 0 (it has 1, counted from 1)`},
		{name: "nothing to remove - should list what is there", input: one, inputNames: []string{"a - should b"}, inputChanges: []string{"app.1.tries=null"}, expectedError: `invalid change: --set app.1.tries=null: case "a - should b": app.1 has no tries (it has: pay, wait)`},
		{name: "path through a value - should say where it ends", input: one, inputNames: []string{"a - should b"}, inputChanges: []string{"app.1.pay.x=1"}, expectedError: `invalid change: --set app.1.pay.x=1: case "a - should b": app.1.pay is a single value, so there is no x in it`},
		{name: "path that starts nowhere - should list what a case has", input: one, inputNames: []string{"a - should b"}, inputChanges: []string{"nope.x=1"}, expectedError: `invalid change: --set nope.x=1: case "a - should b": it has no nope (it has: name, add, app, expected)`},
		{name: "key that no step has - should name all changes", input: one, inputNames: []string{"a - should b"}, inputChanges: []string{"!relay=khatru", "app.1.payy=1"}, expectedError: "invalid change: with --swap relay=khatru --set app.1.payy=1: invalid test file: case 1 (\"a - should b\"): app: invalid steps: yaml: unmarshal errors:\n  line 3: field payy not found in type app.Step"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var changes []Change
			for _, raw := range tc.inputChanges {
				changes = append(changes, readChange(t, raw))
			}
			output, err := ChangeTestCases([]byte(tc.input), tc.inputNames, changes)
			if tc.expectedError != "" {
				require.EqualError(t, err, tc.expectedError)
			} else {
				require.NoError(t, err)
			}
			assert.Equal(t, tc.expectedOutput, string(output.YAML))
			var changed [][]string
			for _, one := range output.Cases {
				changed = append(changed, one.Changed)
			}
			assert.Equal(t, tc.expectedChanged, changed)
		})
	}
}

func TestChangeTestCases_Shipped(t *testing.T) {
	raw, err := os.ReadFile("../testcases/payments.yaml")
	require.NoError(t, err)
	cases, err := ParseTestCases(raw)
	require.NoError(t, err)
	var names []string
	for _, one := range cases {
		names = append(names, one.Name)
	}
	for _, tc := range []struct {
		name  string
		input string
	}{
		{name: "nothing changed - should hold the same cases"},
		{name: "relay swapped - should fit every case", input: "khatru"},
		{name: "relay of the user swapped in - should fit every case", input: "image:me/relay:1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.input == "" {
				output, err := ChangeTestCases(raw, names, nil)
				require.NoError(t, err)
				assert.Equal(t, cases, output.Cases)
				return
			}
			output, err := ChangeTestCases(raw, names, []Change{readChange(t, "!relay="+tc.input)})
			require.NoError(t, err)
			assert.Len(t, output.Cases, len(cases))
		})
	}
}
