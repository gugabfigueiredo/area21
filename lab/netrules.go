package lab

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"
)

const (
	logReaderPort  = "12345"
	serverLabel    = "node-role.kubernetes.io/control-plane"
	rulesTurnLimit = 30 * time.Second
)

// ErrRulesUnchecked means the cluster offers nothing to test its network rules on.
var ErrRulesUnchecked = errors.New("network rules not checked")

// ErrNodeNotAsked means a node has no running log reader, so nobody knows whether it applies the rules.
var ErrNodeNotAsked = errors.New("no running log reader on")

// CommandRunner executes a command and returns its stdout.
type CommandRunner interface {
	Run(ctx context.Context, name string, args ...string) ([]byte, error)
}

// BrokenRulesError lists the routes between nodes that stayed open against a network rule.
type BrokenRulesError struct {
	Routes []string
	Nodes  []string
}

func (e *BrokenRulesError) Error() string {
	return "network rules do not hold, open against a rule: " + strings.Join(e.Routes, ", ")
}

// Repair names the command that makes the nodes apply their rules again, servers first because agents need them to start.
func (e *BrokenRulesError) Repair() string {
	return "docker restart " + strings.Join(e.Nodes, " ")
}

type logReader struct {
	node string
	ip   string
}

type route struct {
	from, to logReader
	err      error
}

// CheckNetworkRules asks the log reader of every node from every node: only its own node may get an answer.
func CheckNetworkRules(ctx context.Context, runner CommandRunner, kubeconfig, kubeContext string) error {
	cluster, err := localClusterName(kubeconfig, kubeContext)
	if err != nil {
		return fmt.Errorf("%w: this is not a local k3d cluster", ErrRulesUnchecked)
	}
	nodes, readers, err := ruledLogReaders(ctx, runner, kubeconfig, kubeContext)
	if err != nil {
		return err
	}
	// WHY: Linux sends one refusal per second to the same asker, so checks at the same time would miss theirs https://www.kernel.org/doc/html/latest/networking/ip-sysctl.html
	turnCtx, cancel := context.WithTimeout(ctx, rulesTurnLimit)
	defer cancel()
	unlock, err := takeLock(turnCtx, "rules-"+cluster, func() {})
	if err != nil {
		return fmt.Errorf("check network rules: %w", err)
	}
	defer unlock()
	broken := &BrokenRulesError{Nodes: nodes}
	var unclear error
	for _, r := range askRoutes(ctx, runner, readers) {
		if r.from != r.to && r.err == nil {
			broken.Routes = append(broken.Routes, r.from.node+" -> "+r.to.node)
		}
		unclear = cmp.Or(unclear, r.unclear())
	}
	if len(broken.Routes) > 0 {
		return broken
	}
	if unclear != nil {
		return unclear
	}
	if silent := nodesWithoutReader(nodes, readers); len(silent) > 0 {
		return fmt.Errorf("%w: %w %s", ErrRulesUnchecked, ErrNodeNotAsked, strings.Join(silent, ", "))
	}
	return nil
}

func (r route) unclear() error {
	switch {
	case r.err == nil:
		return nil
	case r.from == r.to:
		return fmt.Errorf("check network rules: %s got no answer from its own log reader: %w", r.from.node, r.err)
	case !strings.Contains(r.err.Error(), "Connection refused"):
		return fmt.Errorf("check network rules: %s was neither answered nor refused by %s: %w", r.from.node, r.to.node, r.err)
	}
	return nil
}

func nodesWithoutReader(nodes []string, readers []logReader) []string {
	var silent []string
	for _, node := range nodes {
		if !slices.ContainsFunc(readers, func(r logReader) bool { return r.node == node }) {
			silent = append(silent, node)
		}
	}
	return silent
}

func askRoutes(ctx context.Context, runner CommandRunner, readers []logReader) []route {
	routes := make([]route, 0, len(readers)*len(readers))
	for _, from := range readers {
		for _, to := range readers {
			routes = append(routes, route{from: from, to: to})
		}
	}
	var wg sync.WaitGroup
	for i := range routes {
		wg.Go(func() {
			url := "http://" + routes[i].to.ip + ":" + logReaderPort + "/-/ready"
			_, routes[i].err = runner.Run(ctx, "docker", "exec", routes[i].from.node, "wget", "-T", "3", "-q", "-O", "/dev/null", url)
		})
	}
	wg.Wait()
	return routes
}

func ruledLogReaders(ctx context.Context, runner CommandRunner, kubeconfig, kubeContext string) ([]string, []logReader, error) {
	args := []string{"--kubeconfig", kubeconfig}
	if kubeContext != "" {
		args = append(args, "--context", kubeContext)
	}
	out, err := runner.Run(ctx, "kubectl", append(args, "get", "nodes,networkpolicies,pods", "-n", ObservabilityNamespace, "-o", "json")...)
	if err != nil {
		return nil, nil, fmt.Errorf("check network rules: %w", err)
	}
	if len(bytes.TrimSpace(out)) == 0 {
		return nil, nil, fmt.Errorf("%w: the monitoring is not installed", ErrRulesUnchecked)
	}
	var list struct {
		Items []ruleItem `json:"items"`
	}
	if err := json.Unmarshal(out, &list); err != nil {
		return nil, nil, fmt.Errorf("check network rules: decode pods: %w", err)
	}
	ruled := false
	var servers, agents []string
	var readers []logReader
	for _, item := range list.Items {
		switch {
		case item.isServer():
			servers = append(servers, item.Metadata.Name)
		case item.Kind == "Node":
			agents = append(agents, item.Metadata.Name)
		case item.Kind == "NetworkPolicy":
			ruled = true
		case item.runningLogReader():
			readers = append(readers, logReader{node: item.Spec.NodeName, ip: item.Status.PodIP})
		}
	}
	nodes := slices.Concat(servers, agents)
	switch {
	case len(list.Items) == len(nodes):
		return nil, nil, fmt.Errorf("%w: the monitoring is not installed", ErrRulesUnchecked)
	case !ruled:
		return nil, nil, fmt.Errorf("%w: the monitoring has no rule yet, run `a21 obs up`", ErrRulesUnchecked)
	case len(nodes) < 2:
		return nil, nil, fmt.Errorf("%w: it takes two nodes, found %d", ErrRulesUnchecked, len(nodes))
	}
	return nodes, readers, nil
}

type ruleItem struct {
	Kind     string `json:"kind"`
	Metadata struct {
		Name              string            `json:"name"`
		Labels            map[string]string `json:"labels"`
		DeletionTimestamp string            `json:"deletionTimestamp"`
	} `json:"metadata"`
	Spec struct {
		NodeName string `json:"nodeName"`
	} `json:"spec"`
	Status struct {
		Phase string `json:"phase"`
		PodIP string `json:"podIP"`
	} `json:"status"`
}

func (i ruleItem) isServer() bool {
	_, labelled := i.Metadata.Labels[serverLabel]
	return i.Kind == "Node" && labelled
}

func (i ruleItem) runningLogReader() bool {
	return i.Kind == "Pod" && i.Metadata.Labels["app.kubernetes.io/name"] == "alloy" &&
		i.Metadata.DeletionTimestamp == "" && i.Status.Phase == "Running" && i.Status.PodIP != ""
}
