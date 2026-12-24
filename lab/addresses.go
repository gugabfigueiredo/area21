package lab

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
)

type nodeAddress struct {
	node string
	ip   string
}

// FixNodeAddresses gives every container of a new k3d cluster the address it already has for good.
func FixNodeAddresses(ctx context.Context, runner CommandRunner, cluster string) error {
	// WHY: a container keeps its address over a restart only if it was connected with --ip, and k3d does that for the server alone https://docs.docker.com/reference/cli/docker/network/connect/
	network := "k3d-" + cluster
	addresses, err := nodeAddresses(ctx, runner, cluster, network)
	if err != nil {
		return err
	}
	if _, err := runner.Run(ctx, "k3d", "cluster", "stop", cluster); err != nil {
		return fmt.Errorf("stop k3d cluster %s: %w", cluster, err)
	}
	for _, a := range addresses {
		if _, err := runner.Run(ctx, "docker", "network", "disconnect", network, a.node); err != nil {
			return fmt.Errorf("fix address of %s: %w", a.node, err)
		}
		if _, err := runner.Run(ctx, "docker", "network", "connect", "--ip", a.ip, network, a.node); err != nil {
			return fmt.Errorf("fix address of %s: %w", a.node, err)
		}
	}
	if _, err := runner.Run(ctx, "k3d", "cluster", "start", cluster); err != nil {
		return fmt.Errorf("start k3d cluster %s: %w", cluster, err)
	}
	return nil
}

func nodeAddresses(ctx context.Context, runner CommandRunner, cluster, network string) ([]nodeAddress, error) {
	nodes, err := k3dNodes(ctx, runner, cluster, "server", "agent", "loadbalancer")
	if err != nil {
		return nil, err
	}
	addresses := make([]nodeAddress, 0, len(nodes))
	for _, node := range nodes {
		out, err := runner.Run(ctx, "docker", "inspect", "--format", `{{(index .NetworkSettings.Networks "`+network+`").IPAddress}}`, node)
		if err != nil {
			return nil, fmt.Errorf("read address of %s: %w", node, err)
		}
		ip := strings.TrimSpace(string(out))
		if ip == "" {
			return nil, fmt.Errorf("read address of %s: it has none in %s", node, network)
		}
		addresses = append(addresses, nodeAddress{node: node, ip: ip})
	}
	return addresses, nil
}

func k3dNodes(ctx context.Context, runner CommandRunner, cluster string, roles ...string) ([]string, error) {
	out, err := runner.Run(ctx, "k3d", "node", "list", "-o", "json")
	if err != nil {
		return nil, fmt.Errorf("list nodes of %s: %w", cluster, err)
	}
	var all []struct {
		Name   string            `json:"name"`
		Role   string            `json:"role"`
		Labels map[string]string `json:"runtimeLabels"`
	}
	if err := json.Unmarshal(out, &all); err != nil {
		return nil, fmt.Errorf("decode nodes of %s: %w", cluster, err)
	}
	var nodes []string
	for _, node := range all {
		if node.Labels["k3d.cluster"] == cluster && slices.Contains(roles, node.Role) {
			nodes = append(nodes, node.Name)
		}
	}
	if len(nodes) == 0 {
		return nil, fmt.Errorf("k3d cluster %s has no nodes on this machine", cluster)
	}
	return nodes, nil
}
