package lab

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"

	"github.com/gugabfigueiredo/area21/versions"
)

const (
	// Domain is the domain of every name in a lab: the part strfry answers at strfry.example.com.
	// WHY: example.com is reserved, so no name of a lab can belong to somebody https://www.rfc-editor.org/rfc/rfc2606
	Domain = "example.com"

	labDNS          = "lab-dns"
	nameServerImage = "coredns"
)

// labCharts is where the charts of a deployment lie, and the name server its parts are told to use.
type labCharts struct {
	root string
	dns  string
}

func (m *Manager) partArgs(kc, ns, release string, charts labCharts, chart string, extra ...string) []string {
	return m.helmArgs(kc, ns, release, filepath.Join(charts.root, "charts", chart), append([]string{"--set-string", "dns.server=" + charts.dns, "--set-string", "dns.domain=" + Domain}, extra...)...)
}

type labNetwork struct {
	server string
	ready  bool
	found  bool
}

func (m *Manager) readNetwork(ctx context.Context, kc, ns string) (labNetwork, error) {
	out, err := m.runner.Run(ctx, "kubectl", m.kubectlArgs(kc, "-n", ns, "get", "deployments,services", "-l", nameLabel+"="+labDNS, "-o", "json")...)
	if err != nil {
		return labNetwork{}, fmt.Errorf("find the name server of %s: %w", ns, err)
	}
	var list struct {
		Items []struct {
			Kind string `json:"kind"`
			Spec struct {
				ClusterIP string `json:"clusterIP"`
			} `json:"spec"`
			Status struct {
				ReadyReplicas int `json:"readyReplicas"`
			} `json:"status"`
		} `json:"items"`
	}
	if err := json.Unmarshal(out, &list); err != nil {
		return labNetwork{}, fmt.Errorf("find the name server of %s: decode: %w", ns, err)
	}
	network := labNetwork{found: len(list.Items) > 0}
	for _, item := range list.Items {
		switch item.Kind {
		case "Service":
			network.server = item.Spec.ClusterIP
		case "Deployment":
			network.ready = item.Status.ReadyReplicas > 0
		}
	}
	return network, nil
}

func (m *Manager) installNetwork(ctx context.Context, kc, ns, chartRoot string, manifest versions.Manifest) (string, error) {
	comp, ok := manifest.Components[nameServerImage]
	if !ok {
		return "", errors.New("install the network of the lab: coredns component missing from manifest")
	}
	args := m.helmArgs(kc, ns, labDNS, filepath.Join(chartRoot, "charts", "network"),
		"--set-string", "name="+labDNS,
		"--set-string", "domain="+Domain,
		"--set-string", "image.repository="+comp.Repository,
		"--set-string", "image.tag="+comp.Tag,
		"--set-string", "image.digest="+comp.Digest,
	)
	if err := m.installRelease(ctx, kc, ns, labDNS, args); err != nil {
		if errors.Is(err, ErrLabFault) {
			return "", fmt.Errorf("start the network of the lab: %w", err)
		}
		return "", fmt.Errorf("%w: start the network of the lab: %w", ErrLabFault, err)
	}
	network, err := m.readNetwork(ctx, kc, ns)
	if err != nil {
		return "", fmt.Errorf("%w: %w", ErrLabFault, err)
	}
	if !network.ready || network.server == "" {
		return "", fmt.Errorf("%w: the name server of %s does not answer", ErrLabFault, ns)
	}
	return network.server, nil
}

// checkNetwork returns the address of the lab's name server, or none when the first part of an empty lab has to start it.
func (m *Manager) checkNetwork(ctx context.Context, kc, ns string, present members) (string, error) {
	network, err := m.readNetwork(ctx, kc, ns)
	switch {
	case err != nil:
		return "", err
	case network.ready && network.server != "":
		return network.server, nil
	case len(present) == 0:
		return "", m.clearNetwork(ctx, kc, ns)
	case !network.found:
		return "", fmt.Errorf("%w: %s was made by an older a21 and has no name server; take it down and create it again", ErrInvalidParts, ns)
	}
	return "", fmt.Errorf("%w: the name server %s of %s is not running, so no part finds another by name; try again once its pod is ready, or take the lab down and create it again", ErrLabFault, labDNS, ns)
}

func (m *Manager) clearNetwork(ctx context.Context, kc, ns string) error {
	if _, err := m.runner.Run(ctx, "helm", m.helmTarget(kc, ns, "uninstall", labDNS, "--ignore-not-found", "--wait", "--timeout", removeTimeout.String())...); err != nil {
		return fmt.Errorf("%w: clear the network of %s that did not start: %w", ErrLabFault, ns, err)
	}
	return nil
}

func (m *Manager) networkLost(ctx context.Context, kc, ns string, before podInstance) bool {
	if before.pod == "" {
		return false
	}
	var network labNetwork
	var now podInstance
	readable := answers(ctx, func(ctx context.Context) (err error) {
		if network, err = m.readNetwork(ctx, kc, ns); err != nil {
			return err
		}
		now = m.runningInstance(ctx, kc, ns, labDNS)
		return ctx.Err()
	})
	return readable && (!network.ready || now.pod != "" && now != before)
}

// NetworkLost says whether the name server of env stopped or restarted since env was made, so that a failed check says nothing about a part.
func (m *Manager) NetworkLost(ctx context.Context, env Env) bool {
	return m.networkLost(ctx, env.Kubeconfig, env.Namespace, env.network)
}
