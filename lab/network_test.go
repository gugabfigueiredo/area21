package lab

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/gugabfigueiredo/area21/internal/scan"
	"github.com/gugabfigueiredo/area21/versions"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	nameServerCall    = "kubectl --kubeconfig kc -n a21-demo get deployments,services -l app.kubernetes.io/name=lab-dns -o json"
	nameServerPodCall = "kubectl --kubeconfig kc get pods -n a21-demo -l app.kubernetes.io/name=lab-dns -o json"
	clearNetworkCall  = "helm uninstall lab-dns --ignore-not-found --wait --timeout 2m0s --kubeconfig kc --namespace a21-demo"
	readyNetwork      = `{"items":[{"kind":"Deployment","status":{"readyReplicas":1}},{"kind":"Service","spec":{"clusterIP":"10.43.0.53"}}]}`
	downNetwork       = `{"items":[{"kind":"Deployment","status":{}},{"kind":"Service","spec":{"clusterIP":"10.43.0.53"}}]}`
	noNetwork         = `{"items":[]}`
)

func TestManager_InstallNetwork(t *testing.T) {
	pinned := versions.Manifest{Components: map[string]versions.Component{"coredns": {Repository: "coredns/coredns", Tag: "1"}}}
	tt := []struct {
		name           string
		manifest       versions.Manifest
		helmError      error
		reply          scriptedReply
		expectedOutput string
		expectedError  string
		expectedFault  bool
	}{
		{name: "name server starts - should return its address", manifest: pinned, reply: scriptedReply{out: readyNetwork}, expectedOutput: "10.43.0.53"},
		{name: "image is not pinned - should say so", expectedError: "install the network of the lab: coredns component missing from manifest"},
		{name: "name server does not start - should blame the lab", manifest: pinned, helmError: errors.New("refused"), expectedError: "start the network of the lab: the lab itself failed: lab-dns got no pod: refused", expectedFault: true},
		{name: "it cannot be read - should blame the lab", manifest: pinned, reply: scriptedReply{err: errors.New("refused")}, expectedError: "the lab itself failed: find the name server of a21-demo: refused", expectedFault: true},
		{name: "it is not ready - should not start parts without names", manifest: pinned, reply: scriptedReply{out: downNetwork}, expectedError: "the lab itself failed: the name server of a21-demo does not answer", expectedFault: true},
	}
	for _, tc := range tt {
		t.Run(tc.name, func(t *testing.T) {
			runner := &networkRunnerStub{helmError: tc.helmError, reply: tc.reply}
			output, err := NewManager(runner, Options{}).installNetwork(context.Background(), "kc", "a21-demo", "/charts", tc.manifest)
			if tc.expectedError != "" {
				require.EqualError(t, err, tc.expectedError)
			} else {
				require.NoError(t, err)
			}
			assert.Equal(t, tc.expectedOutput, output)
			assert.Equal(t, tc.expectedFault, errors.Is(err, ErrLabFault))
		})
	}
}

func TestManager_CheckNetwork(t *testing.T) {
	one := members{{name: "strfry"}}
	tt := []struct {
		name           string
		present        members
		reply          scriptedReply
		clearError     error
		expectedOutput string
		expectedCalls  []string
		expectedError  string
	}{
		{name: "name server runs - should return its address", present: one, reply: scriptedReply{out: readyNetwork}, expectedOutput: "10.43.0.53", expectedCalls: []string{nameServerCall}},
		{name: "empty lab - should leave it to be started", reply: scriptedReply{out: noNetwork}, expectedCalls: []string{nameServerCall, clearNetworkCall}},
		{name: "empty lab whose name server never started - should clear it so that it is started again", reply: scriptedReply{out: downNetwork}, expectedCalls: []string{nameServerCall, clearNetworkCall}},
		{name: "the one that never started cannot be cleared - should blame the lab", reply: scriptedReply{out: downNetwork}, clearError: errors.New("refused"), expectedCalls: []string{nameServerCall, clearNetworkCall}, expectedError: "the lab itself failed: clear the network of a21-demo that did not start: refused"},
		{name: "name server of a lab with parts is down - should not add a part without names", present: one, reply: scriptedReply{out: downNetwork}, expectedCalls: []string{nameServerCall}, expectedError: "the lab itself failed: the name server lab-dns of a21-demo is not running, so no part finds another by name; try again once its pod is ready, or take the lab down and create it again"},
		{name: "parts without a name server - should ask for a new lab", present: one, reply: scriptedReply{out: noNetwork}, expectedCalls: []string{nameServerCall}, expectedError: "invalid parts: a21-demo was made by an older a21 and has no name server; take it down and create it again"},
		{name: "cluster does not answer - should say what it was asked", reply: scriptedReply{err: errors.New("refused")}, expectedCalls: []string{nameServerCall}, expectedError: "find the name server of a21-demo: refused"},
		{name: "answer is cut short - should not take it for an empty lab", reply: scriptedReply{out: `{"items":[`}, expectedCalls: []string{nameServerCall}, expectedError: "find the name server of a21-demo: decode: unexpected end of JSON input"},
	}
	for _, tc := range tt {
		t.Run(tc.name, func(t *testing.T) {
			runner := &scriptedRunner{replies: map[string][]scriptedReply{nameServerCall: {tc.reply}, clearNetworkCall: {{err: tc.clearError}}}}
			output, err := NewManager(runner, Options{}).checkNetwork(context.Background(), "kc", "a21-demo", tc.present)
			if tc.expectedError != "" {
				require.EqualError(t, err, tc.expectedError)
			} else {
				require.NoError(t, err)
			}
			assert.Equal(t, tc.expectedOutput, output)
			assert.Equal(t, tc.expectedCalls, runner.calls)
		})
	}
}

func TestManager_NetworkLost(t *testing.T) {
	pod := func(name string) scriptedReply {
		return scriptedReply{out: `{"items":[{"metadata":{"name":"` + name + `"}}]}`}
	}
	before := podInstance{pod: "dns-1"}
	tt := []struct {
		name           string
		before         podInstance
		network        scriptedReply
		pod            scriptedReply
		expectedOutput bool
	}{
		{name: "same pod still ready - should let the parts be judged", before: before, network: scriptedReply{out: readyNetwork}, pod: pod("dns-1")},
		{name: "name server is down - should notice", before: before, network: scriptedReply{out: downNetwork}, pod: pod("dns-1"), expectedOutput: true},
		{name: "another pod took over - should notice", before: before, network: scriptedReply{out: readyNetwork}, pod: pod("dns-2"), expectedOutput: true},
		{name: "cluster does not answer - should not claim it", before: before, network: scriptedReply{err: errors.New("refused")}},
		{name: "pod was not known before - should not claim it", network: scriptedReply{out: downNetwork}},
	}
	for _, tc := range tt {
		t.Run(tc.name, func(t *testing.T) {
			runner := &scriptedRunner{replies: map[string][]scriptedReply{nameServerCall: {tc.network}, nameServerPodCall: {tc.pod}}}
			assert.Equal(t, tc.expectedOutput, NewManager(runner, Options{}).NetworkLost(context.Background(), Env{Kubeconfig: "kc", Namespace: "a21-demo", network: tc.before}))
		})
	}
}

func TestManager_DeployFailure_NameServerDown(t *testing.T) {
	runner := &scriptedRunner{replies: map[string][]scriptedReply{nameServerCall: {{out: downNetwork}}}}
	err := NewManager(runner, Options{}).deployFailure(context.Background(), &deployment{kc: "kc", ns: "a21-demo", network: podInstance{pod: "dns-1"}}, "alby-hub", errors.New("no such host"))
	require.EqualError(t, err, "the lab itself failed: its name server lab-dns stopped or restarted while alby-hub started: no such host")
	var blamed *DeployError
	assert.False(t, errors.As(err, &blamed))
}

func TestSurfaceViews_NameServer(t *testing.T) {
	var pod surfacePod
	require.NoError(t, json.Unmarshal([]byte(`{"metadata":{"name":"lab-dns-58645f7b54-ht7m6","labels":{"app.kubernetes.io/name":"lab-dns"}},"status":{"phase":"Running","podIP":"10.42.0.9","containerStatuses":[{"ready":true}]}}`), &pod))
	views := surfaceViews(nil, []surfacePod{pod})
	require.Len(t, views, 1)
	assert.Equal(t, Surface{Part: "lab-dns", Port: 53, What: "names of the lab (DNS)", Encrypted: "no", Login: "no, by design", OpenedBy: byLab}, views[0].describe(scan.Port{Number: 53, Login: scan.LoginUnknown}))
}

func TestCharts_EveryPartUsesTheNameServer(t *testing.T) {
	expected := `dnsPolicy: None dnsConfig: nameservers: ["10.43.0.53"] searches: ["example.com"]`
	for _, chart := range []string{"bitcoind", "cln", "lnd", "nostr-relay", "zap", "alby-hub"} {
		t.Run(chart+" - should ask the lab's name server alone", func(t *testing.T) {
			output := renderChart(t, chart, "--set-string", "dns.server=10.43.0.53", "--set-string", "dns.domain="+Domain)
			assert.Contains(t, strings.Join(strings.Fields(output), " "), expected)
			assert.NotContains(t, output, "kind: NetworkPolicy")
		})
	}
}

func TestNetworkChart(t *testing.T) {
	output := strings.Join(strings.Fields(renderChart(t, "network", "--namespace", "a21-demo")), " ")
	for name, expected := range map[string]string{
		"part names - should lead to the Services of this lab":            `rewrite name regex ^([a-z0-9-]+)\.example\.com\.$ {1}.a21-demo.svc.cluster.local. answer auto`,
		"other names below the domain - should not exist":                 `template ANY ANY example.com { rcode NXDOMAIN`,
		"every other name - should not exist":                             `.:53 { errors log . "{remote} asked for {type} {name}: {rcode}" template ANY ANY { rcode NXDOMAIN`,
		"the cluster's names - should be asked for this lab alone":        `forward a21-demo.svc.cluster.local /etc/resolv.conf`,
		"way out - should end at the lab for every pod":                   `spec: podSelector: {} policyTypes: [Egress] egress: - to: - podSelector: {} ---`,
		"name server - should reach the names of the cluster and no more": `policyTypes: [Egress] egress: - to: - namespaceSelector: matchLabels: kubernetes.io/metadata.name: kube-system podSelector: matchLabels: k8s-app: kube-dns ports: - port: 53 protocol: UDP - port: 53 protocol: TCP`,
	} {
		t.Run(name, func(t *testing.T) { assert.Contains(t, output, expected) })
	}
	assert.Equal(t, 1, strings.Count(output, "forward "), "the internet - should have no way in")
}

func TestLNDChart_CertificateNames(t *testing.T) {
	output := renderChart(t, "lnd")
	assert.Contains(t, output, "--tlsextradomain=lnd\n")
	assert.Contains(t, output, "--tlsextradomain=lnd.example.com\n")
}

type networkRunnerStub struct {
	Runner
	helmError error
	reply     scriptedReply
}

func (r *networkRunnerStub) Run(_ context.Context, name string, args ...string) ([]byte, error) {
	switch {
	case name == "helm":
		return nil, r.helmError
	case strings.Contains(strings.Join(args, " "), "get deployments,services"):
		return []byte(r.reply.out), r.reply.err
	}
	return []byte("{}"), nil
}
