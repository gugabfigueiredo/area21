package lab

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/gugabfigueiredo/area21/internal/lights"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"
)

func TestParseTestCases(t *testing.T) {
	const (
		lab      = "parts: {chain: bitcoind, shop-node: cln, wallet-node: lnd, relay: strfry, wallet: alby-hub}\nfor: 1m\n"
		named    = "cases:\n  - name: a - should b\n"
		twoPays  = "    app: [{pay: 21, times: 2}]\n"
		expected = "    expected: {paid: 2, believed-paid: 1, worst-light: danger}\n"
		inCase   = `invalid test file: case 1 ("a - should b"): `
	)
	outcome := Outcome{Paid: 2, BelievedPaid: 1, WorstLight: lights.Danger}
	appSteps := AddOptions{Part: "app", Steps: []byte("steps:\n    - pay: 21\n      times: 2\n")}
	type parsed struct {
		Name     string
		Add      []AddOptions
		App      AddOptions
		For      time.Duration
		Expected Outcome
		Planned  []plannedStep
		Buys     int
	}
	for _, tc := range []struct {
		name           string
		input          string
		expectedOutput []parsed
		expectedError  string
	}{
		{name: "only an app - should count what it buys", input: lab + named + twoPays + expected, expectedOutput: []parsed{{Name: "a - should b", App: appSteps, For: time.Minute, Expected: outcome, Buys: 2}}},
		{
			name:  "two cases that share steps - should give each its own parts",
			input: lab + named + "    app: &steps [{pay: 21, times: 2}]\n" + expected + "  - name: c - should d\n    add: [{part: hostile-relay, name: bad, in-front-of: relay, steps: [{do: drop, from: relay, times: 1}, {do: delay, wait: 5s, from: relay}]}]\n    app: *steps\n" + expected,
			expectedOutput: []parsed{
				{Name: "a - should b", App: appSteps, For: time.Minute, Expected: outcome, Buys: 2},
				{
					Name: "c - should d", App: appSteps, For: time.Minute, Expected: outcome, Buys: 2, Planned: []plannedStep{{"bad", 1, "drop"}, {"bad", 2, "delay"}},
					Add: []AddOptions{{Part: "hostile-relay", Name: "bad", InFrontOf: "strfry", Steps: []byte("steps:\n    - do: drop\n      from: relay\n      times: 1\n    - do: delay\n      from: relay\n      wait: 5s\n")}},
				},
			},
		},
		{name: "empty file - should ask for the time", expectedError: "invalid test file: for says how long to watch each case after its app starts, up to 30m0s, such as 60s"},
		{name: "too long - should refuse it", input: "for: 31m\n", expectedError: "invalid test file: for says how long to watch each case after its app starts, up to 30m0s, such as 60s"},
		{name: "no cases - should refuse it", input: lab, expectedError: "invalid test file: cases is empty; there is nothing to test"},
		{name: "unknown field - should refuse it", input: "asks: x\n", expectedError: "invalid test file: yaml: unmarshal errors:\n  line 1: field asks not found in type lab.testFile"},
		{name: "two documents - should refuse them", input: lab + named + twoPays + expected + "---\nfor: 1m\n", expectedError: "invalid test file: only one YAML document fits in a file; put every case under cases"},
		{name: "unknown part - should refuse it", input: "parts: {relay: nope}\nfor: 1m\n" + named, expectedError: "invalid test file: parts: " + parsePartsError("nope")},
		{name: "relay on this machine among the parts - should refuse it", input: "parts: {relay: \"local:7777\"}\nfor: 1m\n" + named, expectedError: "invalid test file: parts: a relay on this machine cannot be part of a test yet"},
		{name: "described relay with a misspelt field - should say in which line", input: "parts:\n  relay:\n    image: x\n    prot: 1\nfor: 1m\n" + named, expectedError: `invalid test file: parts: invalid part in the relay slot: line 4: there is no field "prot" (valid: name, role, image, build, local, port, health, metrics, args, env, data)`},
		{name: "described relay with a wrong value - should say in which line", input: "parts:\n  relay:\n    image: x\n    port: y\nfor: 1m\n" + named, expectedError: "invalid test file: parts: invalid part in the relay slot: yaml: unmarshal errors:\n  line 4: cannot unmarshal !!str `y` into int"},
		{name: "description that holds itself - should refuse it", input: "parts: {relay: &a {image: x, env: *a}}\nfor: 1m\n" + named, expectedError: "invalid test file: yaml: anchor 'a' value contains itself"},
		{name: "description that merges a number - should refuse it", input: "parts: {relay: {image: x, <<: 5}}\nfor: 1m\n" + named, expectedError: "invalid test file: yaml: map merge requires map or sequence of maps as the value"},
		{name: "description of a folder that is not there - should say so", input: "parts: {relay: {build: /nope/relay}}\nfor: 1m\n" + named, expectedError: "invalid test file: parts: invalid part in the relay slot: invalid part: folder to build: stat /nope/relay: no such file or directory"},
		{name: "described relay on this machine - should refuse it", input: "parts: {relay: {local: \"7777\"}}\nfor: 1m\n" + named, expectedError: "invalid test file: parts: a relay on this machine cannot be part of a test yet"},
		{name: "list of parts - should show the form", input: "parts: [strfry]\nfor: 1m\n" + named, expectedError: "invalid test file: parts names a part for each job, such as {chain: bitcoind, shop-node: cln, wallet-node: lnd, relay: strfry}"},
		{name: "slot that does not exist - should list those that do", input: "parts: {cln: cln}\nfor: 1m\n" + named, expectedError: `invalid test file: parts: invalid parts: there is no slot "cln" (valid: chain, shop-node, wallet-node, relay, zap, wallet, shop, app)`},
		{name: "part in the slot of another job - should name its own", input: "parts: {shop-node: zap}\nfor: 1m\n" + named, expectedError: "invalid test file: parts: invalid parts: zap fills the zap slot, not shop-node"},
		{name: "hidden relay called by its software - should ask for the slot", input: lab + named + "    add: [{part: hostile-relay, in-front-of: strfry}]\n", expectedError: inCase + "add hostile-relay: invalid relay option: write relay instead of strfry, so that the case still holds with another relay in that slot"},
		{name: "relay of a wallet called by its software - should ask for the slot", input: lab + named + "    add: [{part: alby-hub, relays: [strfry]}]\n", expectedError: inCase + "add alby-hub: invalid relay option: write relay instead of strfry, so that the case still holds with another relay in that slot"},
		{name: "added relay with the name of the slot - should ask for another", input: lab + named + "    add: [{part: khatru, name: relay}]\n", expectedError: inCase + "add khatru: invalid parts: relay stands for the relay the lab starts with; give this part another name"},
		{name: "added image with the name of the slot - should ask for another", input: lab + named + "    add: [{part: \"image:me/relay:1\"}]\n", expectedError: inCase + "add image:me/relay:1: invalid parts: relay stands for the relay the lab starts with; give this part another name"},
		{name: "case without a name - should show the form", input: lab + "cases: [{app: [{pay: 1}]}]\n", expectedError: `invalid test file: case 1 (""): name has the form "<scenario> - should <expectation>"`},
		{name: "name without a scenario - should show the form", input: lab + "cases: [{name: \" - should b\"}]\n", expectedError: `invalid test file: case 1 (" - should b"): name has the form "<scenario> - should <expectation>"`},
		{name: "name without an expectation - should show the form", input: lab + "cases: [{name: a - should }]\n", expectedError: `invalid test file: case 1 ("a - should"): name has the form "<scenario> - should <expectation>"`},
		{name: "same name twice - should refuse it", input: lab + named + twoPays + expected + "  - name: a - should b\n" + twoPays + expected, expectedError: `invalid test file: case 2 ("a - should b"): another case has this name`},
		{name: "app among the added parts - should point to its place", input: lab + named + "    add: [{part: app, steps: [{pay: 1}]}]\n", expectedError: inCase + "add app: the app under test has a place of its own in the case: app; give another app a name"},
		{name: "relay on this machine added - should refuse it", input: lab + named + "    add: [{part: \"local:7777\"}]\n", expectedError: inCase + "add local:7777: a relay on this machine cannot be part of a test yet"},
		{name: "relay that is not there - should name those that are", input: lab + named + "    add: [{part: hostile-relay, in-front-of: strfri}]\n", expectedError: inCase + `add hostile-relay: invalid relay option: the lab of this case has no relay called "strfri" (it has: strfry)`},
		{name: "same relay twice - should refuse it", input: lab + named + "    add: [{part: hostile-relay, in-front-of: relay}, {part: hostile-relay, in-front-of: relay}]\n", expectedError: inCase + "add hostile-relay: invalid parts: hostile-relay is already in the lab of this case; choose another name with --name, or remove it first if an interrupted command left it half set up"},
		{name: "app without steps - should ask for them", input: lab + named, expectedError: inCase + "app: invalid steps: app does only what its steps say; give it a file with at least one, such as `steps: [{pay: 21}]`"},
		{name: "app without a wallet - should say what is missing", input: "parts: {chain: bitcoind, shop-node: cln, wallet-node: lnd, relay: strfry}\nfor: 1m\n" + named + twoPays, expectedError: inCase + "app: invalid parts: app needs alby-hub, which the lab of this case does not have; add it first"},
		{name: "wrong step - should say which", input: lab + named + "    app: [{pay: 0}]\n", expectedError: inCase + "app: invalid steps: step 1: pay 0 is not from 1 to 100000000 sat"},
		{name: "app at a pace that outlasts the run - should refuse it", input: lab + named + "    app: [{pay: 1, every: 30s, times: 3}]\n", expectedError: inCase + "app: its steps wait 1m0s before they are through, and for ends after 1m0s"},
		{name: "app waits as long as the run - should refuse it", input: lab + named + "    app: [{pay: 1, wait: 30s, times: 2}]\n", expectedError: inCase + "app: its steps wait 1m0s before they are through, and for ends after 1m0s"},
		{name: "nothing expected - should ask for all of it", input: lab + named + twoPays, expectedError: inCase + "expected: it needs paid, believed-paid and worst-light, such as {paid: 1, believed-paid: 1, worst-light: none}"},
		{name: "belief left out - should ask for all of it", input: lab + named + twoPays + "    expected: {paid: 0, worst-light: none}\n", expectedError: inCase + "expected: it needs paid, believed-paid and worst-light, such as {paid: 1, believed-paid: 1, worst-light: none}"},
		{name: "more paid than the app buys - should refuse it", input: lab + named + twoPays + "    expected: {paid: 3, believed-paid: 2, worst-light: danger}\n", expectedError: inCase + "expected: paid and believed-paid count purchases, and the steps of the app make 2"},
		{name: "belief below zero - should refuse it", input: lab + named + twoPays + "    expected: {paid: 1, believed-paid: -1, worst-light: danger}\n", expectedError: inCase + "expected: paid and believed-paid count purchases, and the steps of the app make 2"},
		{name: "harm as the worst light - should refuse it, because then no light counts", input: lab + named + twoPays + "    expected: {paid: 1, believed-paid: 1, worst-light: harm}\n", expectedError: inCase + `expected: worst-light "harm" is not known (valid: none, watch, danger)`},
		{name: "app is to be wrong without a danger - should refuse what cannot hold", input: lab + named + twoPays + "    expected: {paid: 1, believed-paid: 0, worst-light: watch}\n", expectedError: inCase + "expected: an app that is wrong about a payment is a danger, so worst-light has to be danger when paid and believed-paid differ"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cases, err := ParseTestCases([]byte(tc.input))
			if tc.expectedError != "" {
				require.EqualError(t, err, tc.expectedError)
			} else {
				require.NoError(t, err)
			}
			var output []parsed
			for _, one := range cases {
				output = append(output, parsed{Name: one.Name, Add: one.Add, App: one.App, For: one.For, Expected: one.Expected, Planned: one.planned, Buys: one.buys})
			}
			assert.Equal(t, tc.expectedOutput, output)
		})
	}
}

func TestSlots_Described(t *testing.T) {
	folder := t.TempDir()
	t.Chdir(filepath.Dir(folder))
	shared := "x: &env {LEVEL: debug, COUNT: 5, ON: true}\n"
	for _, tc := range []struct {
		name, input    string
		expectedOutput OutsidePart
	}{
		{name: "image alone - should be named after it", input: "{image: \"me/My_relay:1\"}", expectedOutput: OutsidePart{Name: "my-relay", Role: RoleRelay, Image: "me/My_relay:1"}},
		{name: "folder alone - should be named after it", input: "{build: " + folder + "}", expectedOutput: OutsidePart{Name: defaultPartName(filepath.Base(folder)), Role: RoleRelay, Build: folder}},
		{
			name: "every field, in JSON - should keep them", input: `{"name":"mine","role":"relay","image":"x","port":1,"health":"/h","metrics":"/m","args":["-v"],"env":{"A":"b"},"data":"/d"}`,
			expectedOutput: OutsidePart{Name: "mine", Role: RoleRelay, Image: "x", Port: 1, Health: "/h", Metrics: "/m", Args: []string{"-v"}, Env: map[string]string{"A": "b"}, Data: "/d"},
		},
		{name: "folder by a relative path - should count from here", input: "{build: ./" + filepath.Base(folder) + "}", expectedOutput: OutsidePart{Name: defaultPartName(filepath.Base(folder)), Role: RoleRelay, Build: folder}},
		{name: "empty role - should take that of the slot", input: "{image: x, role: \"\"}", expectedOutput: OutsidePart{Name: "x", Role: RoleRelay, Image: "x"}},
		{name: "settings merged from an anchor - should read them", input: "{image: x, env: {<<: *env, LEVEL: info}}", expectedOutput: OutsidePart{Name: "x", Role: RoleRelay, Image: "x", Env: map[string]string{"LEVEL": "info", "COUNT": "5", "ON": "true"}}},
		{name: "fields merged into the description - should read them", input: "{image: x, <<: {port: 5}}", expectedOutput: OutsidePart{Name: "x", Role: RoleRelay, Image: "x", Port: 5}},
		{name: "settings from an anchor - should read them", input: "{image: x, env: *env}", expectedOutput: OutsidePart{Name: "x", Role: RoleRelay, Image: "x", Env: map[string]string{"LEVEL": "debug", "COUNT": "5", "ON": "true"}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var file struct {
				X     yaml.Node
				Parts slots
			}
			require.NoError(t, yaml.Unmarshal([]byte(shared+"parts: {relay: "+tc.input+"}\n"), &file))
			output, err := file.Parts.parts()
			require.NoError(t, err)
			assert.Equal(t, Parts{{Name: tc.expectedOutput.Name, Role: RoleRelay, Outside: &tc.expectedOutput}}, output)
		})
	}
}

func parsePartsError(name string) string {
	_, err := ParseParts(name)
	return err.Error()
}

func TestParseTestCases_Shipped(t *testing.T) {
	files, err := filepath.Glob("../testcases/*.yaml")
	require.NoError(t, err)
	require.NotEmpty(t, files)
	for _, file := range files {
		t.Run(filepath.Base(file), func(t *testing.T) {
			raw, err := os.ReadFile(file)
			require.NoError(t, err)
			_, err = ParseTestCases(raw)
			require.NoError(t, err)
		})
	}
}
