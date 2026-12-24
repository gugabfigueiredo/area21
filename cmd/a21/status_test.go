package main

import (
	"bytes"
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/gugabfigueiredo/area21/lab"
)

func TestPrintLabState(t *testing.T) {
	tt := []struct {
		name           string
		input          lab.LabState
		expectedOutput string
	}{
		{
			name: "parts in every state - should tell none, a minimum and unknown apart",
			input: lab.LabState{Namespace: "a21-demo", NameServer: "stopped", Limited: true, Parts: []lab.PartState{
				{Name: "bitcoind", State: "stopped", Uncounted: "no running pod"},
				{Name: "khatru", State: "running"},
				{Name: "local-relay", State: "running", Refused: 1, OutsideLab: true},
				{Name: "strfry", State: "running", Refused: 6},
			}},
			expectedOutput: `a21-demo: name server stopped
PART                 STATE      REFUSED
bitcoind             stopped    unknown: no running pod
khatru               running    0
local-relay          running    at least 1  (its bridge only: the relay runs on your machine, outside the network of the lab)
strfry               running    at least 6
REFUSED counts what the network turned away since the pod started, or since its node did:
  counted      tries to leave the lab, to reach a stopped part or a port that is not there, and UDP answers to a program that hung up
  not counted  what got through (by address in the first second, and over IPv6 on the same node), multicast, most of many tries at once,
               and names that do not exist, which are in the log of lab-dns
`,
		},
		{
			name:           "new lab without parts - should not warn about parts that can leave",
			input:          lab.LabState{Namespace: "a21-demo", NameServer: "missing"},
			expectedOutput: "a21-demo: empty; the first `a21 add` starts its name server and its network rule\n",
		},
		{
			name:  "lab without the rule - should warn and show no count",
			input: lab.LabState{Namespace: "a21-old", NameServer: "missing", Parts: []lab.PartState{{Name: "strfry", State: "running", Uncounted: "not limited"}}},
			expectedOutput: `a21-old: name server missing
NOTHING KEEPS THESE PARTS IN THE LAB: its network rule is missing, so they can reach the internet and tries to leave are not counted. It was deleted, or an older a21 made the lab; take the lab down and create it again.
PART                 STATE      REFUSED
strfry               running    unknown: not limited
`,
		},
	}
	for _, tc := range tt {
		t.Run(tc.name, func(t *testing.T) {
			var output bytes.Buffer
			printLabState(&output, tc.input)
			assert.Equal(t, tc.expectedOutput, output.String())
		})
	}
}

func TestNamesNote(t *testing.T) {
	assert.Equal(t, " name-server=down", namesNote(lab.NamespaceInfo{NameServer: lab.NameServerDown}))
	assert.Equal(t, " name-server=missing (made by an older a21: nothing keeps its parts in the lab)", namesNote(lab.NamespaceInfo{NameServer: lab.NameServerMissing}))
	assert.Empty(t, namesNote(lab.NamespaceInfo{}))
}
