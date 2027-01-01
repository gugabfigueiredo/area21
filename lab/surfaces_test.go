package lab

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/gugabfigueiredo/area21/internal/scan"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestManager_Surfaces(t *testing.T) {
	useTempCache(t)
	bitcoind := deploymentJSON("a21-demo", "bitcoind", "", "x:1")
	alice := deploymentJSON("a21-demo", "cln-alice", "", "x:1")
	bob := deploymentJSON("a21-demo", "cln-bob", "", "x:1")
	lnd := deploymentJSON("a21-demo", "lnd", "", "x:1")
	zap := deploymentJSON("a21-demo", "zap", "", "x:1")
	strfry := deploymentJSON("a21-demo", "strfry", "strfry", "x:1")
	khatru := deploymentJSON("a21-demo", "khatru", "khatru", "x:1")
	khatruAuth := strings.Replace(khatru, `"env":[]`, `"env":[{"name":"A21_RELAY_REQUIRE_AUTH","value":"true"}]`, 1)
	rustRelay := deploymentJSON("a21-demo", "nostr-rs-relay", "nostr-rs-relay", "x:1")
	mine := deploymentJSON("a21-demo", "mine", "mine", "x:1")
	local := deploymentJSON("a21-demo", "local-relay", "local-relay", "area21/bridge:0123")
	refused := errors.New("refused")
	open := func(ports ...scan.Port) scan.Report { return scan.Report{Open: ports} }
	plain := func(number int, login scan.Login) scan.Port {
		return scan.Port{Number: number, TLS: scan.TLSNo, Login: login}
	}

	tt := []struct {
		name             string
		running          []string
		pods             []string
		podsAfter        []string
		reports          []scan.Report
		phase            string
		fail             string
		expectedOutput   Surfaces
		expectedTargets  []string
		expectedScanning bool
		expectedError    string
	}{
		{
			name: "every shipped Bitcoin and Lightning part - should describe each port", running: []string{bitcoind, alice, bob, lnd, zap, walletJSON("ws://strfry.example.com:7777")},
			pods: []string{podJSON("bitcoind", 0), podJSON("cln-alice", 0), podJSON("cln-bob", 0), podJSON("lnd", 0), podJSON("zap", 0), podJSON("alby-hub", 0)},
			reports: []scan.Report{
				open(plain(8080, scan.LoginAsked)),
				open(plain(18443, scan.LoginAsked), plain(18444, scan.LoginUnknown), plain(28332, scan.LoginUnknown), plain(28333, scan.LoginUnknown)),
				open(plain(7171, scan.LoginAsked), scan.Port{Number: 9736, TLS: scan.TLSYes, Login: scan.LoginUnknown}),
				open(plain(9735, scan.LoginUnknown)),
				open(scan.Port{Number: 8080, TLS: scan.TLSYes, Login: scan.LoginNone}, scan.Port{Number: 10009, TLS: scan.TLSYes, Login: scan.LoginUnknown}),
				open(plain(8080, scan.LoginNone)),
			},
			expectedTargets: []string{"alby-hub [8080]", "bitcoind [18443]", "cln-alice [7171 18443]", "cln-bob [7171 18443]", "lnd [8080 18443]", "zap [8080]"}, expectedScanning: true,
			expectedOutput: Surfaces{
				Scanned: []string{"alby-hub", "bitcoind", "cln-alice", "cln-bob", "lnd", "zap"},
				Open: []Surface{
					{Part: "alby-hub", Port: 8080, What: "wallet control (HTTP)", Encrypted: "no", Login: "yes", OpenedBy: "part"},
					{Part: "bitcoind", Port: 18443, What: "bitcoind control (RPC)", Encrypted: "no", Login: "yes", OpenedBy: "unknown"},
					{Part: "bitcoind", Port: 18444, What: "Bitcoin peers", Encrypted: "only if the peer can, by design", Login: "no, by design", OpenedBy: "part"},
					{Part: "bitcoind", Port: 28332, What: "new blocks (ZMQ)", Encrypted: "no", Login: "no, by design", OpenedBy: "unknown"},
					{Part: "bitcoind", Port: 28333, What: "new transactions (ZMQ)", Encrypted: "no", Login: "no, by design", OpenedBy: "unknown"},
					{Part: "cln-alice", Port: 7171, What: "Core Lightning control (REST)", Encrypted: "no TLS", Login: "yes", OpenedBy: "unknown"},
					{Part: "cln-alice", Port: 9736, What: "Core Lightning control (gRPC)", Encrypted: "yes, TLS", Login: "yes, by design", OpenedBy: "unknown"},
					{Part: "cln-bob", Port: 9735, What: "Lightning peers", Encrypted: "yes, by design", Login: "no, by design", OpenedBy: "part"},
					{Part: "lnd", Port: 8080, What: "LND control (REST)", Encrypted: "yes, TLS", Login: "no", OpenedBy: "lab setting"},
					{Part: "lnd", Port: 10009, What: "LND control (gRPC)", Encrypted: "yes, TLS", Login: "yes, by design", OpenedBy: "lab setting"},
					{Part: "zap", Port: 8080, What: "zap service (HTTP)", Encrypted: "no", Login: "no", OpenedBy: "lab setting"},
				},
			},
		},
		{
			name:            "nodes that traded places - should say that the lab opened the gRPC port of a wallet's cln and what its key may do",
			running:         []string{inPlace(deploymentJSON("a21-demo", "cln-wallet", "", "x:1"), "cln", "wallet-node"), inPlace(deploymentJSON("a21-demo", "lnd-shop", "", "x:1"), "lnd", "shop-node")},
			pods:            []string{podJSON("cln-wallet", 0), podJSON("lnd-shop", 0)},
			reports:         []scan.Report{open(scan.Port{Number: 9736, TLS: scan.TLSYes, Login: scan.LoginUnknown}), open(scan.Port{Number: 10009, TLS: scan.TLSYes, Login: scan.LoginUnknown})},
			expectedTargets: []string{"cln-wallet [7171 18443]", "lnd-shop [8080 18443]"}, expectedScanning: true,
			expectedOutput: Surfaces{Scanned: []string{"cln-wallet", "lnd-shop"}, Open: []Surface{
				{Part: "cln-wallet", Port: 9736, What: "Core Lightning control (gRPC), where the key of a wallet may spend everything", Encrypted: "yes, TLS", Login: "yes, by design", OpenedBy: "lab setting"},
				{Part: "lnd-shop", Port: 10009, What: "LND control (gRPC)", Encrypted: "yes, TLS", Login: "yes, by design", OpenedBy: "lab setting"},
			}},
		},
		{
			name: "relays of every kind - should not guess about a program area21 does not ship", running: []string{strfry, rustRelay, khatruAuth, mine, local},
			pods:            []string{podJSON("strfry", 7777), podJSON("khatru", 7777), podJSON("mine", 9000), podJSON("local-relay", 7777), podJSON("nostr-rs-relay", 8080)},
			reports:         []scan.Report{open(plain(7777, scan.LoginUnknown)), open(plain(7070, scan.LoginUnknown), plain(7777, scan.LoginUnknown)), open(scan.Port{Number: 9000, TLS: scan.TLSUnknown, Login: scan.LoginUnknown}, plain(9001, scan.LoginUnknown)), open(plain(8080, scan.LoginUnknown)), open(plain(7777, scan.LoginUnknown))},
			expectedTargets: []string{"khatru []", "local-relay []", "mine []", "nostr-rs-relay []", "strfry []"}, expectedScanning: true,
			expectedOutput: Surfaces{
				Scanned: []string{"khatru", "local-relay", "mine", "nostr-rs-relay", "strfry"},
				Open: []Surface{
					{Part: "khatru", Port: 7777, What: "Nostr relay, and its metrics without a login", Encrypted: "no", Login: "yes, by its settings", OpenedBy: "part"},
					{Part: "local-relay", Port: 7070, What: "area21's connection to this machine", Encrypted: "no", Login: "yes, by design", OpenedBy: "lab setting"},
					{Part: "local-relay", Port: 7777, What: "Nostr relay", Encrypted: "no TLS", Login: "unknown", OpenedBy: "lab setting"},
					{Part: "mine", Port: 9000, What: "Nostr relay", Encrypted: "unknown", Login: "unknown", OpenedBy: "part"},
					{Part: "mine", Port: 9001, What: "unknown", Encrypted: "no TLS", Login: "unknown", OpenedBy: "unknown"},
					{Part: "nostr-rs-relay", Port: 8080, What: "Nostr relay, and its metrics without a login", Encrypted: "no", Login: "no, by its settings", OpenedBy: "part"},
					{Part: "strfry", Port: 7777, What: "Nostr relay, and its metrics without a login", Encrypted: "no", Login: "no, by its settings", OpenedBy: "lab setting"},
				},
			},
		},
		{
			name: "pod nobody told area21 about - should list it all the same", running: nil,
			pods: []string{strings.Replace(podJSON("my-app", 0), "my-app-6fc48f7475-8655t", "stranger", 1), podJSON(scannerName, 0), strings.Replace(podJSON(scannerName, 0), scannerName+"-6fc48f7475-8655t", "impostor", 1)}, reports: []scan.Report{{}, open(plain(4444, scan.LoginUnknown))},
			expectedTargets: []string{"impostor []", "stranger []"}, expectedScanning: true,
			expectedOutput: Surfaces{Scanned: []string{"impostor", "stranger"}, Open: []Surface{{Part: "stranger", Port: 4444, What: "unknown", Encrypted: "no TLS", Login: "unknown", OpenedBy: "unknown"}}},
		},
		{
			name: "parts that are not all there - should name what nobody could see", running: []string{stoppedJSON(strfry), khatru, mine, alice, bob, strings.Replace(stoppedJSON(strfry), `"name":"strfry"`, `"name":"not-ours"`, 1)},
			pods:            []string{strings.Replace(podJSON("broken", 0), `"Running"`, `"Pending"`, 1), strings.Replace(podJSON("leaving", 0), `"metadata":{`, `"metadata":{"deletionTimestamp":"2026-12-24T12:00:00Z",`, 1), strings.Replace(podJSON("khatru", 7777), `"Running"`, `"Pending"`, 1), strings.Replace(podJSON("mine", 9000), `"True"`, `"False"`, 1), podJSON("cln-alice", 0)},
			reports:         []scan.Report{{Unanswered: 12}, {}},
			expectedTargets: []string{"cln-alice [7171 18443]", "mine []"}, expectedScanning: true,
			expectedOutput: Surfaces{
				Scanned: []string{"cln-alice", "mine"},
				Unseen: []Unseen{
					{Part: "strfry", Reason: "is stopped"}, {Part: "cln-bob", Reason: "has no pod"}, {Part: "not-ours", Reason: "is stopped"},
					{Part: "broken", Reason: "has a pod that is not running"}, {Part: "khatru", Reason: "has a pod that is not running"}, {Part: "leaving", Reason: "has a pod that is not running"},
					{Part: "cln-alice", Reason: "12 ports gave no answer"}, {Part: "mine", Reason: "was not ready, so it may open more"},
				},
			},
		},
		{
			name: "part restarts during the scan - should not count what was seen", running: []string{strfry, khatru},
			pods: []string{podJSON("strfry", 7777), podJSON("khatru", 7777)}, podsAfter: []string{strings.Replace(podJSON("strfry", 7777), `"restartCount":0`, `"restartCount":1`, 1), strings.Replace(podJSON("khatru", 7777), "8655t", "9966z", 1)},
			reports:         []scan.Report{open(plain(7777, scan.LoginUnknown)), open(plain(7777, scan.LoginUnknown))},
			expectedTargets: []string{"khatru []", "strfry []"}, expectedScanning: true,
			expectedOutput: Surfaces{Unseen: []Unseen{{Part: "khatru", Reason: "restarted or was replaced during the scan; run it again"}, {Part: "strfry", Reason: "restarted or was replaced during the scan; run it again"}, {Part: "khatru", Reason: "got a new pod during the scan; run it again"}}},
		},
		{
			name: "two pods of one part - should list each finding once", running: []string{khatru},
			pods:            []string{podJSON("khatru", 7777), strings.Replace(podJSON("khatru", 7777), "8655t", "9966z", 1)},
			reports:         []scan.Report{{Open: []scan.Port{plain(7777, scan.LoginUnknown)}, Unanswered: 3}, {Open: []scan.Port{plain(7777, scan.LoginUnknown), plain(9, scan.LoginUnknown)}, Unanswered: 3}},
			expectedTargets: []string{"khatru []", "khatru []"}, expectedScanning: true,
			expectedOutput: Surfaces{
				Scanned: []string{"khatru"}, Unseen: []Unseen{{Part: "khatru", Reason: "3 ports gave no answer"}},
				Open: []Surface{
					{Part: "khatru", Port: 7777, What: "Nostr relay, and its metrics without a login", Encrypted: "no", Login: "no, by its settings", OpenedBy: "part"},
					{Part: "khatru", Port: 9, What: "unknown", Encrypted: "no TLS", Login: "unknown", OpenedBy: "unknown"},
				},
			},
		},
		{name: "nothing runs - should not start a scanner", running: []string{stoppedJSON(strfry)}, expectedOutput: Surfaces{Unseen: []Unseen{{Part: "strfry", Reason: "is stopped"}}}},
		{name: "scanner cannot be built - should say nothing is known", running: []string{strfry}, pods: []string{podJSON("strfry", 7777)}, fail: "env ", expectedError: "open surfaces are not known: the lab itself failed: scanner: build image: refused"},
		{name: "scanner cannot start - should say nothing is known", running: []string{strfry}, pods: []string{podJSON("strfry", 7777)}, fail: " create ", expectedScanning: true, expectedError: "open surfaces are not known: start the scanner: refused"},
		{name: "scanner fails - should say nothing is known", running: []string{strfry}, pods: []string{podJSON("strfry", 7777)}, phase: "Failed", expectedTargets: []string{"strfry []"}, expectedScanning: true, expectedError: "open surfaces are not known: start the scanner: the scanner failed"},
		{name: "scanner leaves a part out - should say nothing is known", running: []string{strfry}, pods: []string{podJSON("strfry", 7777)}, reports: []scan.Report{}, expectedTargets: []string{"strfry []"}, expectedScanning: true, expectedError: "open surfaces are not known: the scanner reported 0 of 1 parts"},
		{name: "pods cannot be listed - should report it", running: []string{strfry}, fail: " get pods ", expectedError: "list the pods of a21-demo: refused"},
	}
	for _, tc := range tt {
		t.Run(tc.name, func(t *testing.T) {
			kc := filepath.Join(t.TempDir(), "kc.yaml")
			require.NoError(t, os.WriteFile(kc, []byte("current-context: k3d-area21\n"), 0o600))
			runner := &scannerRunner{deployments: deploymentList(tc.running...), pods: tc.pods, podsAfter: tc.podsAfter, reports: tc.reports, phase: tc.phase, fail: tc.fail, err: refused}
			before := time.Now()
			output, err := NewManager(runner, Options{Kubeconfig: kc}).Surfaces(context.Background(), "a21-demo")
			if tc.expectedError != "" {
				require.EqualError(t, err, tc.expectedError)
			} else {
				require.NoError(t, err)
				assert.WithinDuration(t, before, output.ScannedAt, time.Minute)
				output.ScannedAt = time.Time{}
			}
			assert.Equal(t, tc.expectedOutput, output)
			assert.Equal(t, tc.expectedTargets, runner.targets)
			assert.Equal(t, tc.expectedScanning, runner.deleted, "the scanner must be gone afterwards, and only then")
		})
	}
	t.Run("interrupted - should say so and still remove the scanner", func(t *testing.T) {
		kc := filepath.Join(t.TempDir(), "kc.yaml")
		require.NoError(t, os.WriteFile(kc, []byte("current-context: k3d-area21\n"), 0o600))
		ctx, cancel := context.WithCancel(context.Background())
		runner := &scannerRunner{deployments: deploymentList(strfry), pods: []string{podJSON("strfry", 7777)}, phase: "Running", onWatch: cancel}
		output, err := NewManager(runner, Options{Kubeconfig: kc}).Surfaces(ctx, "a21-demo")
		require.EqualError(t, err, "open surfaces are not known: start the scanner: context canceled")
		assert.Equal(t, Surfaces{}, output)
		assert.True(t, runner.deleted)
	})
	t.Run("not a lab - should refuse", func(t *testing.T) {
		_, err := NewManager(&scannerRunner{}, Options{Kubeconfig: membersKC}).Surfaces(context.Background(), ObservabilityNamespace)
		require.EqualError(t, err, "namespace is not managed by area21: a21-observability is the observability stack, not a lab")
	})
}

func podJSON(part string, port int) string {
	return fmt.Sprintf(`{"metadata":{"name":"%s-6fc48f7475-8655t","labels":{"app.kubernetes.io/name":%q}},"spec":{"containers":[{"ports":[{"name":"ws","containerPort":%d}]}]},"status":{"phase":"Running","podIP":"10.0.0.1","conditions":[{"type":"Ready","status":"True"}],"containerStatuses":[{"restartCount":0}]}}`, part, part, port)
}

type scannerRunner struct {
	Runner
	bridgeBuildRunner
	deployments string
	pods        []string
	podsAfter   []string
	reports     []scan.Report
	phase       string
	fail        string
	err         error

	onWatch func()
	created string
	listed  bool
	targets []string
	deleted bool
}

func (r *scannerRunner) Run(ctx context.Context, name string, args ...string) ([]byte, error) {
	call := name + " " + strings.Join(args, " ")
	if r.fail != "" && strings.Contains(call, r.fail) {
		return nil, r.err
	}
	switch {
	case strings.Contains(call, " get namespace "):
		return []byte(demoNamespace), nil
	case strings.Contains(call, " get deployments "):
		return []byte(r.deployments), nil
	case strings.Contains(call, " get pods "):
		pods := r.pods
		if r.listed && r.podsAfter != nil {
			pods = r.podsAfter
		}
		r.listed = true
		return []byte(deploymentList(pods...)), nil
	case strings.Contains(call, " get pod "+scannerName):
		if r.onWatch != nil {
			r.onWatch()
		}
		if r.phase != "" {
			return []byte(r.phase), nil
		}
		return []byte("Succeeded"), nil
	case strings.Contains(call, " logs "+scannerName):
		return json.Marshal(r.reports)
	case strings.Contains(call, " delete pod "+scannerName):
		r.deleted = ctx.Err() == nil && (r.created == "" || strings.Contains(call, " "+r.created+" "))
		return nil, nil
	case name == "docker" && args[0] == "exec":
		return []byte("docker.io/area21/scan:0123456789abcdef"), nil
	}
	return r.bridgeBuildRunner.Run(ctx, name, args...)
}

func (r *scannerRunner) RunInput(_ context.Context, stdin []byte, _ string, args ...string) ([]byte, error) {
	if strings.Contains(" "+strings.Join(args, " ")+" ", cmp.Or(r.fail, "\x00")) {
		return nil, r.err
	}
	var pod struct {
		Metadata struct {
			Name string `json:"name"`
		} `json:"metadata"`
		Spec struct {
			ActiveDeadlineSeconds int `json:"activeDeadlineSeconds"`
			Containers            []struct {
				Env []struct {
					Value string `json:"value"`
				} `json:"env"`
			} `json:"containers"`
		} `json:"spec"`
	}
	if err := json.Unmarshal(stdin, &pod); err != nil {
		return nil, err
	}
	if pod.Spec.ActiveDeadlineSeconds == 0 {
		return nil, errors.New("a forgotten scanner would run forever")
	}
	r.created = pod.Metadata.Name
	var targets []scan.Target
	if err := json.Unmarshal([]byte(pod.Spec.Containers[0].Env[0].Value), &targets); err != nil {
		return nil, err
	}
	for _, target := range targets {
		ports := slices.Sorted(maps.Keys(target.Questions))
		r.targets = append(r.targets, fmt.Sprint(target.Name, " ", ports))
	}
	return nil, nil
}
