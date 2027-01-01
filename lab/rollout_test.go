package lab

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/fstest"
	"testing/synctest"
	"time"

	"github.com/gugabfigueiredo/area21/versions"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestManager_InstallRelease(t *testing.T) {
	tt := []struct {
		name          string
		pods          string
		laterPods     string
		logs          string
		helmTimesOut  time.Duration
		expectedAfter time.Duration
		expectedError error
		expectedBlame bool
	}{
		{
			name:          "container crash-loops - should stop waiting and report its last log line",
			expectedAfter: 3 * time.Second,
			pods:          `{"items":[{"metadata":{"name":"lnd-1"},"status":{"containerStatuses":[{"name":"lnd","restartCount":2,"state":{"waiting":{"reason":"CrashLoopBackOff"}}}]}}]}`,
			logs:          "starting\neither bitcoin.active or litecoin.active must be set\n\n",
			expectedError: errors.New("lnd keeps crashing: either bitcoin.active or litecoin.active must be set"),
			expectedBlame: true,
		},
		{
			name:          "command does not exist - should report why it never ran",
			expectedAfter: 3 * time.Second,
			pods:          `{"items":[{"metadata":{"name":"lnd-1"},"status":{"containerStatuses":[{"name":"lnd","restartCount":2,"state":{"waiting":{"reason":"CrashLoopBackOff"}},"lastState":{"terminated":{"message":"exec: \"--verbose\": executable file not found in $PATH"}}}]}}]}`,
			expectedError: errors.New(`lnd keeps crashing: exec: "--verbose": executable file not found in $PATH`),
			expectedBlame: true,
		},
		{
			name:          "image has no command - should say so after the grace period",
			expectedAfter: 33 * time.Second,
			pods:          `{"items":[{"metadata":{"name":"lnd-1"},"status":{"containerStatuses":[{"name":"lnd","state":{"waiting":{"reason":"CreateContainerError","message":"no command specified"}}}]}}]}`,
			expectedError: errors.New("lnd cannot be started: no command specified"),
		},
		{
			name:          "container cannot be created for another reason - should keep waiting for helm",
			pods:          `{"items":[{"metadata":{"name":"lnd-1"},"status":{"containerStatuses":[{"name":"lnd","state":{"waiting":{"reason":"CreateContainerError","message":"context deadline exceeded"}}}]}}]}`,
			helmTimesOut:  3 * time.Minute,
			expectedAfter: 3 * time.Minute,
			expectedError: errors.New("timed out"),
		},
		{
			name:          "imported image is gone from the node - should blame the lab",
			expectedAfter: 33 * time.Second,
			pods:          `{"items":[{"metadata":{"name":"lnd-1"},"status":{"containerStatuses":[{"name":"lnd","state":{"waiting":{"reason":"ErrImageNeverPull","message":"Container image is not present with pull policy of Never"}}}]}}]}`,
			expectedError: errors.New("the lab itself failed: the lnd image is gone from its node"),
		},
		{
			name:          "image tag does not exist - should blame the image after the grace period",
			pods:          `{"items":[{"metadata":{"name":"lnd-1"},"status":{"containerStatuses":[{"name":"lnd","state":{"waiting":{"reason":"ErrImagePull","message":"manifest unknown"}}}]}}]}`,
			expectedAfter: 33 * time.Second,
			expectedError: errors.New("lnd image cannot be pulled (ErrImagePull)"),
		},
		{
			name:          "registry answers with a server error - should blame the lab",
			pods:          `{"items":[{"metadata":{"name":"lnd-1"},"status":{"containerStatuses":[{"name":"lnd","state":{"waiting":{"reason":"ErrImagePull","message":"unexpected status from HEAD request: 503 Service Unavailable"}}}]}}]}`,
			expectedAfter: 33 * time.Second,
			expectedError: errors.New("the lab itself failed: the registry for the lnd image is unavailable (ErrImagePull)"),
		},
		{
			name:          "registry limits the pull rate - should blame the lab",
			pods:          `{"items":[{"metadata":{"name":"lnd-1"},"status":{"containerStatuses":[{"name":"lnd","state":{"waiting":{"reason":"ErrImagePull","message":"429 Too Many Requests - toomanyrequests: You have reached your unauthenticated pull rate limit"}}}]}}]}`,
			expectedAfter: 33 * time.Second,
			expectedError: errors.New("the lab itself failed: the registry for the lnd image is unavailable (ErrImagePull)"),
		},
		{
			name:          "registry refuses once and then only backs off - should still blame the image",
			pods:          `{"items":[{"metadata":{"name":"lnd-1"},"status":{"containerStatuses":[{"name":"lnd","state":{"waiting":{"reason":"ErrImagePull","message":"manifest unknown"}}}]}}]}`,
			laterPods:     `{"items":[{"metadata":{"name":"lnd-1"},"status":{"containerStatuses":[{"name":"lnd","state":{"waiting":{"reason":"ImagePullBackOff","message":"Back-off pulling image"}}}]}}]}`,
			expectedAfter: 33 * time.Second,
			expectedError: errors.New("lnd image cannot be pulled (ImagePullBackOff)"),
		},
		{
			name:          "registry cannot be reached - should blame the lab",
			pods:          `{"items":[{"metadata":{"name":"lnd-1"},"status":{"containerStatuses":[{"name":"lnd","state":{"waiting":{"reason":"ErrImagePull","message":"dial tcp: lookup registry-1.docker.io: no such host"}}}]}}]}`,
			expectedAfter: 33 * time.Second,
			expectedError: errors.New("the lab itself failed: the registry for the lnd image is unavailable (ErrImagePull)"),
		},
		{
			name: "helm finishes - should succeed",
		},
	}

	for _, tc := range tt {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				start := time.Now()
				runner := &rolloutRunnerStub{pods: tc.pods, laterPods: tc.laterPods, logs: tc.logs, timesOut: tc.helmTimesOut}
				err := NewManager(runner, Options{}).installRelease(context.Background(), "/tmp/kc.yaml", "a21-demo", "lnd", []string{"upgrade"})
				if tc.expectedError != nil {
					require.EqualError(t, err, tc.expectedError.Error())
				} else {
					require.NoError(t, err)
				}
				assert.Equal(t, tc.expectedBlame, errors.As(err, new(partFailure)))
				assert.Equal(t, tc.expectedAfter, time.Since(start))
			})
		})
	}
}

func TestManager_InstallRelease_Interrupted(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	err := NewManager(&rolloutRunnerStub{pods: "{}"}, Options{}).installRelease(ctx, "/tmp/kc.yaml", "a21-demo", "lnd", nil)
	require.EqualError(t, err, "signal: killed")
}

func TestManager_FindPodFailure(t *testing.T) {
	tt := []struct {
		name           string
		pods           string
		expectedOutput podFailure
		expectedFound  bool
	}{
		{
			name: "first crash - should allow a restart",
			pods: `{"items":[{"metadata":{"name":"p"},"status":{"containerStatuses":[{"name":"c","restartCount":1,"state":{"waiting":{"reason":"CrashLoopBackOff"}}}]}}]}`,
		},
		{
			name: "container is still being created - should not be a failure",
			pods: `{"items":[{"metadata":{"name":"p"},"status":{"containerStatuses":[{"name":"c","state":{"waiting":{"reason":"ContainerCreating"}}}]}}]}`,
		},
		{
			name:           "init image is missing - should report the init container",
			pods:           `{"items":[{"metadata":{"name":"p"},"status":{"initContainerStatuses":[{"name":"wait","state":{"waiting":{"reason":"ImagePullBackOff"}}}]}}]}`,
			expectedOutput: podFailure{pod: "p", container: "wait", reason: "ImagePullBackOff"},
			expectedFound:  true,
		},
		{name: "output is not JSON - should not be a failure", pods: "oops"},
	}

	for _, tc := range tt {
		t.Run(tc.name, func(t *testing.T) {
			output, found := NewManager(&rolloutRunnerStub{pods: tc.pods}, Options{}).findPodFailure(context.Background(), "/tmp/kc.yaml", "a21-demo", "lnd")
			assert.Equal(t, tc.expectedOutput, output)
			assert.Equal(t, tc.expectedFound, found)
		})
	}
}

func TestManager_InstallRelease_Timeout(t *testing.T) {
	now := time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)
	tt := []struct {
		name          string
		pods          string
		expectedError error
	}{
		{
			name:          "image is still downloading - should blame the lab",
			pods:          `{"items":[{"status":{"containerStatuses":[{"state":{"waiting":{"reason":"ContainerCreating"}}}]}}]}`,
			expectedError: errors.New("the lab itself failed: lnd never started, its image may still be downloading: timed out"),
		},
		{
			name:          "init is done and the main image is downloading - should blame the lab",
			pods:          `{"items":[{"status":{"initContainerStatuses":[{"ready":true}],"containerStatuses":[{"state":{"waiting":{"reason":"PodInitializing"}}}]}}]}`,
			expectedError: errors.New("the lab itself failed: lnd never started, its image may still be downloading: timed out"),
		},
		{
			name:          "init image is downloading - should blame the lab",
			pods:          `{"items":[{"status":{"initContainerStatuses":[{"state":{"waiting":{"reason":"PodInitializing"}}}],"containerStatuses":[{"state":{"waiting":{"reason":"PodInitializing"}}}]}}]}`,
			expectedError: errors.New("the lab itself failed: lnd never started, its image may still be downloading: timed out"),
		},
		{
			name:          "second init image is downloading - should blame the lab",
			pods:          `{"items":[{"status":{"initContainerStatuses":[{"ready":true},{"state":{"waiting":{"reason":"PodInitializing"}}}],"containerStatuses":[{"state":{"waiting":{"reason":"PodInitializing"}}}]}}]}`,
			expectedError: errors.New("the lab itself failed: lnd never started, its image may still be downloading: timed out"),
		},
		{
			name:          "image pull failed moments before the timeout - should blame the lab",
			pods:          `{"items":[{"status":{"containerStatuses":[{"state":{"waiting":{"reason":"ErrImagePull"}}}]}}]}`,
			expectedError: errors.New("the lab itself failed: lnd never started, its image may still be downloading: timed out"),
		},
		{
			name:          "container restarted and now cannot pull its image - should blame the component",
			pods:          `{"items":[{"status":{"containerStatuses":[{"restartCount":1,"state":{"waiting":{"reason":"ErrImagePull"}}}]}}]}`,
			expectedError: errors.New("timed out"),
		},
		{
			name:          "first of two init containers never finishes - should blame the component",
			pods:          `{"items":[{"status":{"initContainerStatuses":[{"state":{"running":{"startedAt":"2026-12-23T11:57:00Z"}}},{"state":{"waiting":{"reason":"PodInitializing"}}}],"containerStatuses":[{"state":{"waiting":{"reason":"PodInitializing"}}}]}}]}`,
			expectedError: errors.New("timed out"),
		},
		{
			name:          "init container keeps failing - should blame the component",
			pods:          `{"items":[{"status":{"initContainerStatuses":[{"restartCount":1,"state":{"waiting":{"reason":"CrashLoopBackOff"}}}],"containerStatuses":[{"state":{"waiting":{"reason":"PodInitializing"}}}]}}]}`,
			expectedError: errors.New("timed out"),
		},
		{
			name:          "pod cannot be scheduled - should blame the lab",
			pods:          `{"items":[{"status":{}}]}`,
			expectedError: errors.New("the lab itself failed: lnd was never scheduled: timed out"),
		},
		{
			name:          "no pod was created - should blame the lab",
			pods:          `{"items":[]}`,
			expectedError: errors.New("the lab itself failed: lnd got no pod: timed out"),
		},
		{
			name:          "container started moments before the timeout - should blame the lab",
			pods:          `{"items":[{"status":{"containerStatuses":[{"state":{"running":{"startedAt":"2026-12-23T11:59:30Z"}}}]}}]}`,
			expectedError: errors.New("the lab itself failed: lnd had only just started: timed out"),
		},
		{
			name:          "container ran for minutes without becoming ready - should blame the component",
			pods:          `{"items":[{"status":{"containerStatuses":[{"state":{"running":{"startedAt":"2026-12-23T11:57:30Z"}}}]}}]}`,
			expectedError: errors.New("timed out"),
		},
		{
			name:          "container crashed and just restarted - should blame the component",
			pods:          `{"items":[{"status":{"containerStatuses":[{"restartCount":1,"state":{"running":{"startedAt":"2026-12-23T11:59:59Z"}}}]}}]}`,
			expectedError: errors.New("timed out"),
		},
		{
			name:          "init container never finishes - should blame the component",
			pods:          `{"items":[{"status":{"initContainerStatuses":[{"state":{"running":{"startedAt":"2026-12-23T11:57:00Z"}}}],"containerStatuses":[{"state":{"waiting":{"reason":"PodInitializing"}}}]}}]}`,
			expectedError: errors.New("timed out"),
		},
	}

	for _, tc := range tt {
		t.Run(tc.name, func(t *testing.T) {
			runner := &rolloutRunnerStub{pods: tc.pods, helmErr: errors.New("timed out")}
			err := NewManager(runner, Options{Now: func() time.Time { return now }}).installRelease(context.Background(), "/tmp/kc.yaml", "a21-demo", "lnd", nil)
			require.EqualError(t, err, tc.expectedError.Error())
		})
	}
}

func TestManager_CLNReplies(t *testing.T) {
	tt := []struct {
		name          string
		call          func(*Manager) (string, error)
		expectedError error
	}{
		{
			name:          "newaddr without a bech32 address - should fail",
			call:          func(m *Manager) (string, error) { return m.clnNewAddr(context.Background(), "", "ns", "cln-alice") },
			expectedError: errors.New("cln-alice newaddr returned no bech32 address"),
		},
		{
			name:          "getinfo without an id - should fail",
			call:          func(m *Manager) (string, error) { return m.clnPubKey(context.Background(), "", "ns", "cln-alice") },
			expectedError: errors.New("cln-alice getinfo returned no id"),
		},
		{
			name:          "createrune without a rune - should fail",
			call:          func(m *Manager) (string, error) { return m.clnRune(context.Background(), "", "ns", "cln-alice") },
			expectedError: errors.New("cln-alice createrune returned no rune"),
		},
	}

	for _, tc := range tt {
		t.Run(tc.name, func(t *testing.T) {
			output, err := tc.call(NewManager(&rolloutRunnerStub{pods: "{}"}, Options{}))
			require.EqualError(t, err, tc.expectedError.Error())
			assert.Empty(t, output)
		})
	}
}

func TestManager_DeployFailure(t *testing.T) {
	cause := errors.New("timed out")
	tt := []struct {
		name              string
		component         string
		cause             error
		failOn            string
		before            podInstance
		cancelled         bool
		expectedComponent string
		expectedError     error
	}{
		{name: "cln fails while bitcoind answers - should blame cln", component: "cln", cause: cause, before: podInstance{pod: "btc-1"}, expectedComponent: "cln", expectedError: errors.New("timed out")},
		{name: "cln fails because bitcoind died - should blame bitcoind", component: "cln", cause: cause, failOn: "getblockcount", expectedComponent: "bitcoind", expectedError: errors.New("timed out")},
		{name: "bitcoind restarted and answers again - should blame bitcoind", component: "cln", cause: cause, before: podInstance{pod: "btc-0"}, expectedComponent: "bitcoind", expectedError: errors.New("timed out")},
		{name: "bitcoind pod cannot be read but bitcoind answers - should blame cln", component: "cln", cause: cause, before: podInstance{pod: "btc-1"}, failOn: "pods", expectedComponent: "cln", expectedError: errors.New("timed out")},
		{name: "wallet fails on its own - should blame the wallet", component: "alby-hub", cause: cause, expectedComponent: "alby-hub", expectedError: errors.New("timed out")},
		{name: "wallet fails because bitcoind died - should blame bitcoind", component: "alby-hub", cause: cause, failOn: "getblockcount", expectedComponent: "bitcoind", expectedError: errors.New("timed out")},
		{name: "wallet fails because lnd died - should blame lnd", component: "alby-hub", cause: cause, failOn: "getinfo", expectedComponent: "lnd", expectedError: errors.New("lnd stopped answering: timed out")},
		{name: "relay fails while bitcoind is down - should blame the relay", component: "strfry", cause: cause, failOn: "getblockcount", expectedComponent: "strfry", expectedError: errors.New("timed out")},
		{name: "cluster does not answer - should blame the lab", component: "cln", cause: cause, failOn: "namespace", expectedError: errors.New("the lab itself failed: the cluster does not answer: timed out")},
		{name: "lab fault during the install - should keep blaming the lab", component: "cln", cause: ErrLabFault, expectedError: errors.New("the lab itself failed")},
		{name: "run is interrupted - should not probe the cluster", component: "cln", cause: cause, cancelled: true, expectedComponent: "cln", expectedError: errors.New("timed out")},
	}

	for _, tc := range tt {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			if tc.cancelled {
				cancel()
			}
			runner := &probeRunnerStub{failOn: tc.failOn, pods: `{"items":[{"metadata":{"name":"btc-1"}}]}`}
			err := NewManager(runner, Options{}).deployFailure(ctx, &deployment{kc: "/tmp/kc.yaml", ns: "a21-demo", uses: "lnd", present: members{{name: "lnd", component: lndNode, role: RoleWalletNode}}, bitcoind: tc.before}, tc.component, tc.cause)
			require.EqualError(t, err, tc.expectedError.Error())
			var output string
			var deployErr *DeployError
			if errors.As(err, &deployErr) {
				output = deployErr.Component
			}
			assert.Equal(t, tc.expectedComponent, output)
		})
	}
}

func TestAnswers_Hangs(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		start := time.Now()
		assert.False(t, answers(context.Background(), func(ctx context.Context) error {
			<-ctx.Done()
			return ctx.Err()
		}))
		assert.Equal(t, 20*time.Second, time.Since(start))
	})
}

func TestManager_DeployCore_Blame(t *testing.T) {
	tt := []struct {
		name          string
		failOn        string
		restarts      bool
		expectedBlame string
	}{
		{name: "cln-alice chart does not install - should blame cln", failOn: "cln-alice", expectedBlame: "cln"},
		{name: "cln gives no address - should blame cln", failOn: "newaddr", expectedBlame: "cln"},
		{name: "bitcoind refuses to fund cln - should blame bitcoind", failOn: "sendtoaddress", expectedBlame: "bitcoind"},
		{name: "bitcoind restarts while cln starts - should blame bitcoind", failOn: "newaddr", restarts: true, expectedBlame: "bitcoind"},
	}
	manifest := versions.Manifest{Components: map[string]versions.Component{"coredns": {Repository: "coredns/coredns", Tag: "1"}, "bitcoind": {Repository: "b", Tag: "1"}, "cln": {Repository: "c", Tag: "1"}}}

	for _, tc := range tt {
		t.Run(tc.name, func(t *testing.T) {
			runner := &probeRunnerStub{failOn: tc.failOn, pods: `{"items":[{"metadata":{"name":"btc-1"},"status":{"containerStatuses":[{"ready":true}]}}]}`}
			runner.onFail = func() {
				if tc.restarts {
					runner.pods = `{"items":[{"metadata":{"name":"btc-1"},"status":{"containerStatuses":[{"ready":true,"restartCount":1}]}}]}`
				}
			}
			output, err := deployAll(NewManager(runner, Options{}), context.Background(), "/tmp/kc.yaml", "a21-demo", "demo",
				UpOptions{Parts: mustParts("bitcoind", "cln", "strfry"), Relay: RelayStrfry, Manifest: manifest, ChartsFS: fstest.MapFS{}})
			var deployErr *DeployError
			require.ErrorAs(t, err, &deployErr)
			assert.Equal(t, tc.expectedBlame, deployErr.Component)
			assert.Equal(t, Credentials{}, output)
		})
	}
}

func TestManager_BitcoinCLI_Blame(t *testing.T) {
	tt := []struct {
		name          string
		err           error
		expectedBlame bool
	}{
		{name: "wallet is not loaded - should be a bitcoind failure", err: errors.New("error code: -18"), expectedBlame: true},
		{name: "address from a node is invalid - should not be a bitcoind failure", err: errors.New("error code: -5")},
	}

	for _, tc := range tt {
		t.Run(tc.name, func(t *testing.T) {
			_, err := NewManager(&probeRunnerStub{failOn: "sendtoaddress", failErr: tc.err}, Options{}).bitcoinCLI(context.Background(), "", "ns", "sendtoaddress", "x", "10")
			require.EqualError(t, err, tc.err.Error())
			assert.Equal(t, tc.expectedBlame, errors.Is(err, errBitcoindCommand))
		})
	}
}

func TestManager_Up_CleansUp(t *testing.T) {
	deleted := "kubectl --kubeconfig /tmp/kc.yaml delete namespace a21-demo --ignore-not-found=true --wait=false"
	tt := []struct {
		name            string
		keep            bool
		cancelled       bool
		expectedDeleted bool
	}{
		{name: "deploy fails - should delete the namespace", expectedDeleted: true},
		{name: "run is interrupted - should still delete the namespace", cancelled: true, expectedDeleted: true},
		{name: "deploy fails and keep-on-failure is set - should keep the namespace", keep: true},
	}

	for _, tc := range tt {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			runner := &probeRunnerStub{failOn: "helm", onFail: func() {
				if tc.cancelled {
					cancel()
				}
			}}
			manifest := versions.Manifest{Components: map[string]versions.Component{"coredns": {Repository: "coredns/coredns", Tag: "1"}, "strfry": {Repository: "dockurr/strfry", Tag: "1.0.4"}}}
			_, err := NewManager(runner, Options{Kubeconfig: "/tmp/kc.yaml"}).Up(ctx, UpOptions{
				RunID: "demo", Profile: ProfileNostr, KeepOnFailure: tc.keep, Manifest: manifest, ChartsFS: fstest.MapFS{},
			})
			require.ErrorContains(t, err, "helm install strfry: refused")
			assert.Equal(t, tc.expectedDeleted, slices.Contains(runner.calls, deleted))
		})
	}
}

type probeRunnerStub struct {
	mu      sync.Mutex
	failOn  string
	failErr error
	onFail  func()
	pods    string
	calls   []string
}

func (r *probeRunnerStub) Run(ctx context.Context, name string, args ...string) ([]byte, error) {
	return r.RunInput(ctx, nil, name, args...)
}

func (r *probeRunnerStub) RunInput(ctx context.Context, _ []byte, name string, args ...string) ([]byte, error) {
	if out, ok := networkReply(name, args); ok {
		return out, nil
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.calls = append(r.calls, name+" "+strings.Join(args, " "))
	if r.failOn != "" && (name == r.failOn || slices.Contains(args, r.failOn)) {
		if r.onFail != nil {
			r.onFail()
		}
		if r.failErr != nil {
			return nil, r.failErr
		}
		return nil, errors.New("refused")
	}
	switch {
	case slices.Contains(args, "lncli") && slices.Contains(args, "getinfo"):
		return []byte(`{"identity_pubkey":"02lnd"}`), nil
	case slices.Contains(args, "pods") && r.pods != "":
		return []byte(r.pods), nil
	case strings.HasSuffix(args[len(args)-1], "/.cookie"):
		return []byte("__cookie__:secret"), nil
	case slices.Contains(args, "newaddr"):
		return []byte(`{"bech32":"bcrt1qcln"}`), nil
	default:
		return []byte("119"), nil
	}
}

type rolloutRunnerStub struct {
	Runner
	pods      string
	laterPods string
	logs      string
	helmErr   error
	timesOut  time.Duration
	reads     int
}

func (r *rolloutRunnerStub) Run(ctx context.Context, name string, args ...string) ([]byte, error) {
	switch {
	case name == "helm" && r.helmErr != nil:
		return nil, r.helmErr
	case name == "helm" && r.pods == "":
		return nil, nil
	case name == "helm" && r.timesOut > 0:
		time.Sleep(r.timesOut)
		return nil, errors.New("timed out")
	case name == "helm":
		<-ctx.Done()
		return nil, errors.New("signal: killed")
	case strings.Contains(strings.Join(args, " "), " logs "):
		return []byte(r.logs), nil
	default:
		r.reads++
		if r.reads > 1 && r.laterPods != "" {
			return []byte(r.laterPods), nil
		}
		return []byte(r.pods), nil
	}
}
