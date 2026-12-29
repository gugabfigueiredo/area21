package lab

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/gugabfigueiredo/area21/internal/hostile"
	"github.com/gugabfigueiredo/area21/versions"
)

func TestManager_Add_HostileRelayRefusals(t *testing.T) {
	useTempCache(t)
	strfry := deploymentJSON("a21-demo", "strfry", "strfry", "x:1")
	khatru := deploymentJSON("a21-demo", "khatru", "khatru", "x:1")
	login := strings.Replace(khatru, `"env":[]`, `"env":[{"name":"A21_RELAY_REQUIRE_AUTH","value":"true"}]`, 1)
	for _, tc := range []struct {
		name          string
		opts          AddOptions
		present       string
		expectedError string
	}{
		{name: "lab without a relay - should ask for one", opts: AddOptions{Part: HostileRelay}, present: deploymentList(), expectedError: "invalid relay option: hostile-relay stands in front of a relay, and a21-demo has none; add one first"},
		{name: "several relays - should ask which one", opts: AddOptions{Part: HostileRelay}, present: deploymentList(strfry, khatru), expectedError: "invalid relay option: a21-demo has several relays; say which one hostile-relay hides with --in-front-of (one of khatru, strfry)"},
		{name: "relay that is not there - should list those that are", opts: AddOptions{Part: HostileRelay, InFrontOf: "khatru"}, present: deploymentList(strfry), expectedError: `invalid relay option: a21-demo has no relay called "khatru" (it has: strfry)`},
		{name: "relay with a login - should say that it cannot log in", opts: AddOptions{Part: HostileRelay}, present: deploymentList(login), expectedError: "invalid relay option: hostile-relay cannot log in to khatru, which was added with --require-auth"},
		{name: "relays as for a wallet - should refuse them", opts: AddOptions{Part: HostileRelay, Relays: []string{"strfry"}}, present: deploymentList(strfry), expectedError: "invalid relay option: --relay is for wallets, hostile-relay is not told which relays to use"},
		{name: "steps for another part - should refuse them", opts: AddOptions{Part: "khatru", Steps: []byte("steps: []")}, present: deploymentList(strfry), expectedError: "invalid steps: only hostile-relay and app follow steps, not khatru"},
		{name: "relay to hide for another part - should refuse it", opts: AddOptions{Part: "khatru", InFrontOf: "strfry"}, present: deploymentList(strfry), expectedError: "invalid relay option: --in-front-of is for hostile-relay, not for khatru"},
		{name: "unknown field in the steps - should name it", opts: AddOptions{Part: HostileRelay, Steps: []byte("steps:\n  - do: drop\n    form: client\n")}, present: deploymentList(strfry), expectedError: "invalid steps: yaml: unmarshal errors:\n  line 3: field form not found in type hostile.Step"},
		{name: "step without sense - should say which", opts: AddOptions{Part: HostileRelay, Steps: []byte("steps:\n  - {do: drop, from: client}\n  - {do: delay, from: relay}\n")}, present: deploymentList(strfry), expectedError: "invalid steps: step 2: delay needs wait, such as 5s"},
		{name: "steps file without steps - should not pass for a hostile one", opts: AddOptions{Part: HostileRelay, Steps: []byte("# later\n")}, present: deploymentList(strfry), expectedError: "invalid steps: the file has none; leave it out for a relay that passes everything on"},
		{name: "in front of a relay that already leads to it - should refuse the circle", opts: AddOptions{Part: HostileRelay, Name: "strfry", InFrontOf: "outer"}, present: deploymentList(hostileJSON("front", "strfry"), hostileJSON("outer", "front")), expectedError: "invalid relay option: outer stands in front of strfry already, so the two would only call each other"},
		{name: "two documents - should refuse them", opts: AddOptions{Part: HostileRelay, Steps: []byte("steps: []\n---\nsteps: []\n")}, present: deploymentList(strfry), expectedError: "invalid steps: a steps file holds one document"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			runner := &labRunner{execRunnerStub: execRunnerStub{replies: lightningReplies}, deployments: tc.present}
			output, err := NewManager(runner, Options{Kubeconfig: membersKC}).Add(context.Background(), "a21-demo", tc.opts)
			require.EqualError(t, err, tc.expectedError)
			assert.Equal(t, Env{}, output)
			assert.Empty(t, runner.helm)
		})
	}
}

func TestManager_Add_HostileRelay(t *testing.T) {
	useTempCache(t)
	kc := filepath.Join(t.TempDir(), "kc.yaml")
	require.NoError(t, os.WriteFile(kc, []byte("current-context: k3d-area21\n"), 0o600))
	runner := &hostileAddRunner{
		labRunner: labRunner{execRunnerStub: execRunnerStub{replies: lightningReplies}, deployments: deploymentList(deploymentJSON("a21-demo", "khatru", "khatru", "x:1"), deploymentJSON("a21-demo", "strfry", "strfry", "x:1"), hostileJSON("front", "khatru"))},
		build:     bridgeBuildRunner{image: hostileImageRepo},
	}
	manifest := versions.Manifest{Components: map[string]versions.Component{"coredns": {Repository: "coredns/coredns", Tag: "1"}}}
	output, err := NewManager(runner, Options{Kubeconfig: kc}).Add(context.Background(), "a21-demo", AddOptions{
		Part: HostileRelay, Name: "outer", InFrontOf: "strfry", Steps: []byte("steps: [{do: drop, from: relay, kind: 1}]"), Manifest: manifest, ChartsFS: fstest.MapFS{},
	})
	require.NoError(t, err)
	assert.Equal(t, "outer", output.Parts.String())
	assert.Equal(t, "ws://outer.demo.localhost:21080", output.Endpoints.NostrRelayIngress)
	assert.Equal(t, []string{"uninstall outer", "install outer"}, runner.helm)
	assert.Contains(t, runner.installArgs, "--set-string name=outer --set-string variant=hostile-relay --set-string runID=demo --set-string image.repository=area21/hostile-relay --set-string image.tag=0123456789abcdef")
	assert.Contains(t, runner.installArgs, `outside={"args":null,"data":"","env":{"A21_HOSTILE_STEPS":"[{\"do\":\"drop\",\"from\":\"relay\",\"kind\":1}]","A21_HOSTILE_UPSTREAM":"ws://strfry.example.com:7777"},"health":"","metrics":"","name":"outer","port":7777}`)
}

func TestHostilePart(t *testing.T) {
	kind := 23195
	steps, err := readSteps(Part{Name: HostileRelay}, AddOptions{Steps: []byte("steps:\n  - {do: delay, from: relay, kind: 23195, times: 1, wait: 5s}\n")})
	require.NoError(t, err)
	part, err := hostilePart("strfry", "honest", steps.hostile)
	require.NoError(t, err)
	assert.Equal(t, &OutsidePart{Name: "strfry", Role: RoleRelay, Port: 7777, hostile: true, Env: map[string]string{
		"A21_HOSTILE_UPSTREAM": "ws://honest.example.com:7777",
		"A21_HOSTILE_STEPS":    `[{"do":"delay","from":"relay","kind":23195,"times":1,"wait":"5s"}]`,
	}}, part)

	var read hostile.Steps
	require.NoError(t, json.Unmarshal([]byte(part.Env[hostile.StepsEnv]), &read))
	assert.Equal(t, hostile.Steps{{Do: hostile.Delay, From: hostile.FromRelay, Kind: &kind, Times: 1, Wait: hostile.Wait(5e9)}}, read)
}

func TestMembers_HostileRelayUsesTheOneBehindIt(t *testing.T) {
	present, err := decodeMembers([]byte(deploymentList(hostileJSON("front", "strfry"), deploymentJSON("a21-demo", "strfry", "strfry", "x:1"))))
	require.NoError(t, err)
	strfry, ok := present["a21-demo"].named("strfry")
	require.True(t, ok)
	assert.Equal(t, []string{"front"}, present["a21-demo"].usersOf(strfry))
	assert.Equal(t, []string{"front(hostile-relay)", "strfry"}, present["a21-demo"].labels())
}

func TestNewParts_HostileRelay(t *testing.T) {
	_, err := NewParts("strfry", HostileRelay)
	require.EqualError(t, err, "invalid parts: hostile-relay stands in front of a relay that runs; add it to the running lab")
	_, err = Part{Name: "strfry", Role: RoleRelay}.called(HostileRelay)
	require.EqualError(t, err, `invalid parts: name "hostile-relay" is taken by area21`)
}

func TestManager_PrepareHostileRelay(t *testing.T) {
	useTempCache(t)
	kc := filepath.Join(t.TempDir(), "kc.yaml")
	require.NoError(t, os.WriteFile(kc, []byte("current-context: k3d-area21\n"), 0o600))
	part, err := hostilePart("front", "strfry", nil)
	require.NoError(t, err)
	input := UpOptions{Parts: Parts{{Name: "front", Component: HostileRelay, Role: RoleRelay, Outside: part}}}

	runner := &bridgeBuildRunner{image: "area21/hostile-relay"}
	output, err := NewManager(runner, Options{}).prepareOutsideParts(context.Background(), kc, input)
	require.NoError(t, err)
	assert.True(t, runner.sourceComplete)
	assert.Equal(t, map[string]versions.Component{HostileRelay: {Repository: "area21/hostile-relay", Tag: "0123456789abcdef"}}, output.Manifest.Components)

	_, err = NewManager(&bridgeBuildRunner{err: errors.New("refused")}, Options{}).prepareOutsideParts(context.Background(), kc, input)
	require.EqualError(t, err, "prepare front: the lab itself failed: hostile-relay: build image: refused")
}

func hostileJSON(name, hidden string) string {
	return strings.Replace(deploymentJSON("a21-demo", name, HostileRelay, "x:1"), `"env":[]`, `"env":[{"name":"A21_HOSTILE_UPSTREAM","value":"`+RelayURL(hidden)+`"}]`, 1)
}

type hostileAddRunner struct {
	labRunner
	build bridgeBuildRunner
}

func (r *hostileAddRunner) Run(ctx context.Context, name string, args ...string) ([]byte, error) {
	if name == "env" || name == "docker" || name == "k3d" {
		return r.build.Run(ctx, name, args...)
	}
	return r.labRunner.Run(ctx, name, args...)
}
