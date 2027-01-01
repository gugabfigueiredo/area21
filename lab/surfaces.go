package lab

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/gugabfigueiredo/area21/internal/bridge"
	"github.com/gugabfigueiredo/area21/internal/scan"
)

const (
	scannerImageRepo  = "area21/scan"
	scannerName       = "surface-scanner"
	scannerStartLimit = time.Minute
	scannerCheckEvery = 500 * time.Millisecond

	unknownSurface = "unknown"
	byPart         = "part"
	byLab          = "lab setting"
)

// ErrScanFailed reports that nobody could look at the open ports of a lab.
var ErrScanFailed = errors.New("open surfaces are not known")

// Surface is one TCP port of a part that accepts connections from anyone in the lab.
// Encrypted and Login start with yes, no or unknown; "by design" marks what is known about the part and was not tried.
type Surface struct {
	Part      string
	Port      int
	What      string
	Encrypted string
	Login     string
	OpenedBy  string
}

// Unseen is a part whose open ports are not, or not all, known.
type Unseen struct {
	Part   string
	Reason string
}

// Surfaces is what an outsider without any key finds open in a lab. It covers TCP only.
type Surfaces struct {
	Open      []Surface
	Unseen    []Unseen
	Scanned   []string
	ScannedAt time.Time
}

// Surfaces tries every TCP port of every part from a pod of its own in the lab.
func (m *Manager) Surfaces(ctx context.Context, namespace string) (Surfaces, error) {
	kc, ns, err := m.labTarget(namespace)
	if err != nil {
		return Surfaces{}, err
	}
	if err := m.requireManagedNamespace(ctx, kc, ns); err != nil {
		return Surfaces{}, err
	}
	deployments, err := m.deploymentsOf(ctx, kc, ns)
	if err != nil {
		return Surfaces{}, err
	}
	pods, err := m.surfacePods(ctx, kc, ns)
	if err != nil {
		return Surfaces{}, err
	}

	found := Surfaces{Unseen: unseenParts(deployments, pods), ScannedAt: time.Now()}
	views := surfaceViews(deployments, pods)
	if len(views) == 0 {
		return found, nil
	}
	reports, err := m.scan(ctx, kc, ns, views)
	if err != nil {
		return Surfaces{}, fmt.Errorf("%w: %w", ErrScanFailed, err)
	}
	after, err := m.surfacePods(ctx, kc, ns)
	if err != nil {
		return Surfaces{}, err
	}
	for i, view := range views {
		// WHY: an address goes to another pod once its own is gone, so a report counts only when the same pod held it all the time https://kubernetes.io/docs/concepts/workloads/pods/pod-lifecycle/#pod-lifetime
		if !slices.ContainsFunc(after, view.pod.same) {
			found.miss(view.target.Name, "restarted or was replaced during the scan; run it again")
			continue
		}
		found.add(view, reports[i])
	}
	for _, pod := range after {
		if !slices.ContainsFunc(pods, func(p surfacePod) bool { return p.Metadata.Name == pod.Metadata.Name }) {
			found.miss(pod.part(), "got a new pod during the scan; run it again")
		}
	}
	return found, nil
}

func (s *Surfaces) miss(part, reason string) {
	if unseen := (Unseen{Part: part, Reason: reason}); !slices.Contains(s.Unseen, unseen) {
		s.Unseen = append(s.Unseen, unseen)
	}
}

func (s *Surfaces) add(view surfaceView, report scan.Report) {
	if !slices.Contains(s.Scanned, view.target.Name) {
		s.Scanned = append(s.Scanned, view.target.Name)
	}
	for _, port := range report.Open {
		if surface := view.describe(port); !slices.Contains(s.Open, surface) {
			s.Open = append(s.Open, surface)
		}
	}
	if report.Unanswered > 0 {
		s.miss(view.target.Name, fmt.Sprintf("%d ports gave no answer", report.Unanswered))
	}
	if !view.pod.ready() {
		s.miss(view.target.Name, "was not ready, so it may open more")
	}
}

type surfacePod struct {
	Metadata struct {
		Name      string            `json:"name"`
		UID       string            `json:"uid"`
		Labels    map[string]string `json:"labels"`
		DeletedAt string            `json:"deletionTimestamp"`
	} `json:"metadata"`
	Spec struct {
		Node       string `json:"nodeName"`
		Containers []struct {
			Ports []struct {
				Name   string `json:"name"`
				Number int    `json:"containerPort"`
			} `json:"ports"`
		} `json:"containers"`
	} `json:"spec"`
	Status struct {
		Phase      string `json:"phase"`
		IP         string `json:"podIP"`
		Conditions []struct {
			Type   string `json:"type"`
			Status string `json:"status"`
		} `json:"conditions"`
		Containers []containerStatus `json:"containerStatuses"`
	} `json:"status"`
}

// WHY: the dashboard joins on the part, so this follows the rule in prometheus-config.yaml, which has only the pod's name to go by https://prometheus.io/docs/prometheus/latest/configuration/configuration/#metric_relabel_configs
var podOfDeployment = regexp.MustCompile(`^(.+)-[bcdfghjklmnpqrstvwxz2456789]{6,10}-[bcdfghjklmnpqrstvwxz2456789]{5}$`)

func (p surfacePod) part() string {
	if match := podOfDeployment.FindStringSubmatch(p.Metadata.Name); match != nil {
		return match[1]
	}
	return p.Metadata.Name
}

func (p surfacePod) isScanner() bool {
	return p.Metadata.Labels[nameLabel] == scannerName && strings.HasPrefix(p.Metadata.Name, scannerName+"-")
}

func (p surfacePod) running() bool {
	return p.Status.Phase == "Running" && p.Status.IP != "" && p.Metadata.DeletedAt == ""
}

func (p surfacePod) restarts() int {
	total := 0
	for _, c := range p.Status.Containers {
		total += c.RestartCount
	}
	return total
}

func (p surfacePod) since() time.Time {
	var last time.Time
	for _, c := range p.Status.Containers {
		if c.State.Running.StartedAt.After(last) {
			last = c.State.Running.StartedAt
		}
	}
	return last
}

func (p surfacePod) same(other surfacePod) bool {
	return other.running() && other.Metadata.Name == p.Metadata.Name && other.Status.IP == p.Status.IP && other.restarts() == p.restarts()
}

func (p surfacePod) ready() bool {
	for _, c := range p.Status.Conditions {
		if c.Type == "Ready" {
			return c.Status == "True"
		}
	}
	return false
}

func (p surfacePod) port(name string) int {
	for _, c := range p.Spec.Containers {
		for _, port := range c.Ports {
			if port.Name == name {
				return port.Number
			}
		}
	}
	return 0
}

func (m *Manager) surfacePods(ctx context.Context, kc, ns string) ([]surfacePod, error) {
	out, err := m.runner.Run(ctx, "kubectl", m.kubectlArgs(kc, "-n", ns, "get", "pods", "-o", "json")...)
	if err != nil {
		return nil, fmt.Errorf("list the pods of %s: %w", ns, err)
	}
	var list struct {
		Items []surfacePod `json:"items"`
	}
	if err := json.Unmarshal(out, &list); err != nil {
		return nil, fmt.Errorf("decode the pods of %s: %w", ns, err)
	}
	pods := slices.DeleteFunc(list.Items, func(p surfacePod) bool { return p.isScanner() })
	slices.SortFunc(pods, func(a, b surfacePod) int { return strings.Compare(a.part(), b.part()) })
	return pods, nil
}

func unseenParts(deployments []k8sDeployment, pods []surfacePod) []Unseen {
	var found Surfaces
	for _, d := range deployments {
		if slices.ContainsFunc(pods, func(p surfacePod) bool { return p.part() == d.Metadata.Name }) {
			continue
		}
		reason := "has no pod"
		if d.isStopped() {
			reason = "is stopped"
		}
		found.miss(d.Metadata.Name, reason)
	}
	for _, pod := range pods {
		if !pod.running() {
			found.miss(pod.part(), "has a pod that is not running")
		}
	}
	return found.Unseen
}

type portFacts struct {
	what      string
	encrypted string
	login     string
	openedBy  string
	question  *scan.Question
}

type surfaceView struct {
	target scan.Target
	facts  map[int]portFacts
	pod    surfacePod
}

func surfaceViews(deployments []k8sDeployment, pods []surfacePod) []surfaceView {
	var views []surfaceView
	for _, pod := range pods {
		if !pod.running() {
			continue
		}
		view := surfaceView{
			target: scan.Target{Name: pod.part(), Address: pod.Status.IP, Questions: map[int]scan.Question{}},
			facts:  map[int]portFacts{},
			pod:    pod,
		}
		for _, d := range deployments {
			if part, ok := d.member(); ok && d.Metadata.Name == pod.part() {
				view.facts = knownPorts(part, pod)
			}
		}
		if pod.part() == labDNS {
			view.facts = map[int]portFacts{53: {what: "names of the lab (DNS)", encrypted: "no", login: "no, by design", openedBy: byLab}}
		}
		for port, facts := range view.facts {
			if facts.question != nil {
				view.target.Questions[port] = *facts.question
			}
		}
		views = append(views, view)
	}
	return views
}

func (v surfaceView) describe(port scan.Port) Surface {
	facts, known := v.facts[port.Number]
	if !known {
		facts = portFacts{what: unknownSurface, openedBy: unknownSurface}
	}
	out := Surface{Part: v.target.Name, Port: port.Number, What: facts.what, OpenedBy: facts.openedBy, Login: string(port.Login)}
	switch port.TLS {
	case scan.TLSYes:
		out.Encrypted = "yes, TLS"
	case scan.TLSNo:
		out.Encrypted = cmp.Or(facts.encrypted, "no TLS")
	default:
		out.Encrypted = cmp.Or(facts.encrypted, unknownSurface)
	}
	if port.Login == scan.LoginUnknown {
		out.Login = cmp.Or(facts.login, unknownSurface)
	}
	return out
}

func knownPorts(part member, pod surfacePod) map[int]portFacts {
	switch part.role {
	case RoleChain:
		return bitcoindPorts()
	case RoleShopNode, RoleWalletNode:
		if part.component == clnNode {
			return withBitcoind(clnPorts(part.role))
		}
		return withBitcoind(map[int]portFacts{
			9735:  lightningPeers(),
			8080:  {what: "LND control (REST)", openedBy: byLab, question: &scan.Question{Method: "GET", Path: "/v1/getinfo", Refusal: "macaroon"}},
			10009: {what: "LND control (gRPC)", login: "yes, by design", openedBy: byLab},
		})
	case RoleRelay:
		return relayPorts(part, pod)
	case RoleZap:
		return map[int]portFacts{8080: {what: "zap service (HTTP)", encrypted: "no", openedBy: byLab, question: &scan.Question{Method: "GET", Path: "/.well-known/lnurlp/alice"}}}
	case RoleWallet:
		return map[int]portFacts{8080: {what: "wallet control (HTTP)", encrypted: "no", openedBy: byPart, question: &scan.Question{Method: "GET", Path: "/api/apps"}}}
	}
	return nil
}

func clnPorts(role Role) map[int]portFacts {
	grpc := portFacts{what: "Core Lightning control (gRPC)", login: "yes, by design", openedBy: unknownSurface}
	if role == RoleWalletNode {
		grpc.what, grpc.openedBy = "Core Lightning control (gRPC), where the key of a wallet may spend everything", byLab
	}
	return map[int]portFacts{
		9735: lightningPeers(),
		7171: {what: "Core Lightning control (REST)", openedBy: unknownSurface, question: &scan.Question{Method: "POST", Path: "/v1/getinfo"}},
		9736: grpc,
	}
}

// WHY: bitcoind opens its control ports to this machine alone unless it is told otherwise, so who opened them here is not known https://github.com/bitcoin/bitcoin/blob/v32.1/doc/JSON-RPC-interface.md#security
func bitcoindPorts() map[int]portFacts {
	return map[int]portFacts{
		18443: {what: "bitcoind control (RPC)", encrypted: "no", openedBy: unknownSurface, question: &scan.Question{Method: "POST", Path: "/", Body: `{"method":"getblockcount"}`}},
		// WHY: bitcoind encrypts between peers that both can, without proving who they are https://github.com/bitcoin/bips/blob/master/bip-0324.mediawiki
		18444: {what: "Bitcoin peers", encrypted: "only if the peer can, by design", login: "no, by design", openedBy: byPart},
		28332: {what: "new blocks (ZMQ)", encrypted: "no", login: "no, by design", openedBy: unknownSurface},
		28333: {what: "new transactions (ZMQ)", encrypted: "no", login: "no, by design", openedBy: unknownSurface},
	}
}

func withBitcoind(ports map[int]portFacts) map[int]portFacts {
	maps.Copy(ports, bitcoindPorts())
	return ports
}

// WHY: Lightning peers encrypt with their own protocol and know each other by key https://github.com/lightning/bolts/blob/master/08-transport.md
func lightningPeers() portFacts {
	return portFacts{what: "Lightning peers", encrypted: "yes, by design", login: "no, by design", openedBy: byPart}
}

func relayPorts(part member, pod surfacePod) map[int]portFacts {
	relay := portFacts{what: "Nostr relay, and its metrics without a login", encrypted: "no", login: "no, by its settings", openedBy: byPart}
	switch {
	case part.local:
		relay.what, relay.login, relay.encrypted, relay.openedBy = "Nostr relay", unknownSurface, "", byLab
	case !slices.Contains(relayVariants, RelayVariant(part.component)):
		relay.what, relay.login, relay.encrypted = "Nostr relay", unknownSurface, ""
	case part.requireAuth:
		relay.login = "yes, by its settings"
	case part.component == string(RelayStrfry):
		relay.openedBy = byLab
	}
	ports := map[int]portFacts{pod.port("ws"): relay}
	if part.local {
		ports[bridge.TunnelPort] = portFacts{what: "area21's connection to this machine", encrypted: "no", login: "yes, by design", openedBy: byLab}
	}
	return ports
}

func (m *Manager) scan(ctx context.Context, kc, ns string, views []surfaceView) ([]scan.Report, error) {
	cluster, err := localClusterName(kc, m.opts.Context)
	if err != nil {
		return nil, err
	}
	image, err := m.ownImage(ctx, cluster, "scanner", scannerImageRepo, scan.WriteSource)
	if err != nil {
		return nil, err
	}
	targets := make([]scan.Target, len(views))
	for i, view := range views {
		targets[i] = view.target
	}
	id, err := randomRunID()
	if err != nil {
		return nil, fmt.Errorf("name the scanner: %w", err)
	}
	pod := scannerName + "-" + id
	limit := scannerStartLimit + time.Duration(len(targets))*(scan.TargetLimit+scan.DescribeLimit)
	manifest, err := scannerPod(pod, image.Image(), targets, limit)
	if err != nil {
		return nil, err
	}
	defer func() {
		cleanCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
		defer cancel()
		_, _ = m.runner.Run(cleanCtx, "kubectl", m.kubectlArgs(kc, "-n", ns, "delete", "pod", pod, "--ignore-not-found=true", "--wait=false")...)
	}()
	if _, err := m.runner.RunInput(ctx, manifest, "kubectl", m.kubectlArgs(kc, "-n", ns, "create", "-f", "-")...); err != nil {
		return nil, fmt.Errorf("start the scanner: %w", err)
	}
	if err := m.awaitScanner(ctx, kc, ns, pod, limit); err != nil {
		return nil, err
	}
	out, err := m.runner.Run(ctx, "kubectl", m.kubectlArgs(kc, "-n", ns, "logs", pod)...)
	if err != nil {
		return nil, fmt.Errorf("read the scanner: %w", err)
	}
	return decodeReports(out, targets)
}

func (m *Manager) awaitScanner(ctx context.Context, kc, ns, pod string, limit time.Duration) error {
	if err := m.awaitPhase(ctx, kc, ns, pod, scannerStartLimit, "Running", "Succeeded"); err != nil {
		return fmt.Errorf("start the scanner: %w", err)
	}
	return m.awaitPhase(ctx, kc, ns, pod, limit, "Succeeded")
}

func (m *Manager) awaitPhase(ctx context.Context, kc, ns, pod string, limit time.Duration, wanted ...string) error {
	err := pollUntil(ctx, limit, scannerCheckEvery, func(pollCtx context.Context) (bool, error) {
		out, err := m.runner.Run(pollCtx, "kubectl", m.kubectlArgs(kc, "-n", ns, "get", "pod", pod, "-o", "jsonpath={.status.phase}")...)
		if err != nil {
			return false, fmt.Errorf("watch the scanner: %w", err)
		}
		phase := strings.TrimSpace(string(out))
		if phase == "Failed" {
			return false, errors.New("the scanner failed")
		}
		return slices.Contains(wanted, phase), nil
	})
	if ctx.Err() != nil {
		return ctx.Err()
	}
	return err
}

func decodeReports(raw []byte, targets []scan.Target) ([]scan.Report, error) {
	var reports []scan.Report
	if err := json.Unmarshal(raw, &reports); err != nil {
		return nil, fmt.Errorf("decode the scanner's report: %w", err)
	}
	if len(reports) != len(targets) {
		return nil, fmt.Errorf("the scanner reported %d of %d parts", len(reports), len(targets))
	}
	return reports, nil
}

func scannerPod(name, image string, targets []scan.Target, limit time.Duration) ([]byte, error) {
	input, err := json.Marshal(targets)
	if err != nil {
		return nil, fmt.Errorf("encode the scanner's targets: %w", err)
	}
	labels := map[string]string{nameLabel: scannerName, ManagedByLabel: ManagedByValue}
	return json.Marshal(map[string]any{
		"apiVersion": "v1",
		"kind":       "Pod",
		"metadata":   map[string]any{"name": name, "labels": labels},
		"spec": map[string]any{
			"restartPolicy":                "Never",
			"enableServiceLinks":           false,
			"automountServiceAccountToken": false,
			"activeDeadlineSeconds":        int(limit.Seconds()),
			"containers": []map[string]any{{
				"name":            "scanner",
				"image":           image,
				"imagePullPolicy": "Never",
				"env":             []map[string]string{{"name": scan.TargetsEnv, "value": string(input)}},
			}},
		},
	})
}
