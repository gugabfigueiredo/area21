package lab

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
)

const (
	rolloutPollInterval = 3 * time.Second
	imagePullGrace      = 30 * time.Second
	minCrashRestarts    = 2
	minStartupTime      = time.Minute

	crashLoop    = "CrashLoopBackOff"
	cannotCreate = "CreateContainerError"
	noCommand    = "no command specified"
)

var (
	imagePullFailures = []string{"ErrImagePull", "ImagePullBackOff", "InvalidImageName", "ErrImageNeverPull"}
	notYetCreated     = []string{"ContainerCreating", "PodInitializing"}
	registryRefusals  = []string{
		"not found", "manifest unknown", "name unknown", "does not exist", "denied", "unauthorized", "invalid reference", "no match for platform",
	}
)

// partFailure is an error that was seen at the part itself, and not on the way to it.
type partFailure struct{ error }

func (f partFailure) Unwrap() error { return f.error }

type podFailure struct {
	pod       string
	container string
	reason    string
	message   string
	exit      string
}

func (f podFailure) program(release string) string {
	if f.container == "bitcoind" && release != "bitcoind" {
		return "the bitcoind of " + release
	}
	return release
}

func (f podFailure) isImagePull() bool { return slices.Contains(imagePullFailures, f.reason) }

func (f podFailure) isImageRefused() bool {
	message := strings.ToLower(f.message)
	return f.reason == "InvalidImageName" || slices.ContainsFunc(registryRefusals, func(s string) bool { return strings.Contains(message, s) })
}

// WHY: helm --wait only reports a timeout after 3m, so a container that cannot start is detected here instead.
func (m *Manager) installRelease(ctx context.Context, kc, ns, release string, helmArgs []string) error {
	return m.watched(ctx, kc, ns, release, func(ctx context.Context) error {
		_, err := m.runner.Run(ctx, "helm", helmArgs...)
		return err
	})
}

func (m *Manager) watched(ctx context.Context, kc, ns, release string, rollout func(context.Context) error) error {
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)

	done := make(chan struct{})
	watched := make(chan struct{})
	go func() {
		defer close(watched)
		if err := m.watchRollout(ctx, done, kc, ns, release); err != nil {
			cancel(err)
		}
	}()
	err := rollout(ctx)
	close(done)
	<-watched

	if err == nil {
		return nil
	}
	if cause := context.Cause(ctx); cause != nil && !errors.Is(cause, context.Canceled) && !errors.Is(cause, context.DeadlineExceeded) {
		return cause
	}
	if reason := m.neverStarted(ctx, kc, ns, release); reason != "" {
		return fmt.Errorf("%w: %s %s: %w", ErrLabFault, release, reason, err)
	}
	return err
}

func (m *Manager) watchRollout(ctx context.Context, done <-chan struct{}, kc, ns, release string) error {
	var failingSince time.Time
	var refused bool
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-done:
			return nil
		case <-time.After(rolloutPollInterval):
		}
		failure, found := m.findPodFailure(ctx, kc, ns, release)
		if !found {
			failingSince = time.Time{}
			continue
		}
		if failure.reason == crashLoop {
			return partFailure{fmt.Errorf("%s keeps crashing: %s", failure.program(release), m.crashReason(ctx, kc, ns, failure))}
		}
		if failingSince.IsZero() {
			failingSince = time.Now()
		}
		// WHY: the kubelet alternates between the registry's own error and a back-off message without it.
		refused = refused || failure.isImageRefused()
		if time.Since(failingSince) >= imagePullGrace {
			if failure.reason == cannotCreate {
				return fmt.Errorf("%s cannot be started: %s", release, failure.message)
			}
			if failure.reason == "ErrImageNeverPull" {
				return fmt.Errorf("%w: the %s image is gone from its node", ErrLabFault, release)
			}
			if !refused {
				return fmt.Errorf("%w: the registry for the %s image is unavailable (%s)", ErrLabFault, release, failure.reason)
			}
			return fmt.Errorf("%s image cannot be pulled (%s)", release, failure.reason)
		}
	}
}

func (m *Manager) findPodFailure(ctx context.Context, kc, ns, release string) (podFailure, bool) {
	pods, err := m.releasePods(ctx, kc, ns, release)
	if err != nil {
		return podFailure{}, false
	}
	for _, pod := range pods {
		for _, c := range slices.Concat(pod.Status.Init, pod.Status.Main) {
			f := podFailure{pod: pod.Metadata.Name, container: c.Name, reason: c.State.Waiting.Reason, message: c.State.Waiting.Message, exit: c.LastState.Terminated.Message}
			if f.isImagePull() || (f.reason == cannotCreate && strings.Contains(f.message, noCommand)) || (f.reason == crashLoop && c.RestartCount >= minCrashRestarts) {
				return f, true
			}
		}
	}
	return podFailure{}, false
}

func (m *Manager) neverStarted(ctx context.Context, kc, ns, release string) string {
	if ctx.Err() != nil {
		return ""
	}
	pods, err := m.releasePods(ctx, kc, ns, release)
	if err != nil {
		return ""
	}
	if len(pods) == 0 {
		return "got no pod"
	}
	for _, pod := range pods {
		if reason := pod.neverStarted(m.opts.Now()); reason != "" {
			return reason
		}
	}
	return ""
}

func (m *Manager) runsUnready(ctx context.Context, kc, ns, release string) bool {
	pods, err := m.releasePods(ctx, kc, ns, release)
	if err != nil {
		return false
	}
	return slices.ContainsFunc(pods, func(pod releasePod) bool {
		return slices.ContainsFunc(pod.Status.Main, func(c containerStatus) bool { return !c.Ready && !c.State.Running.StartedAt.IsZero() })
	})
}

func (m *Manager) releasePods(ctx context.Context, kc, ns, release string) ([]releasePod, error) {
	out, err := m.runner.Run(ctx, "kubectl", m.kubectlArgs(kc, "get", "pods", "-n", ns, "-l", "app.kubernetes.io/name="+release, "-o", "json")...)
	if err != nil {
		return nil, fmt.Errorf("list %s pods: %w", release, err)
	}
	var list struct {
		Items []releasePod `json:"items"`
	}
	if err := json.Unmarshal(out, &list); err != nil {
		return nil, fmt.Errorf("decode %s pods: %w", release, err)
	}
	return list.Items, nil
}

type podInstance struct {
	pod      string
	restarts int
}

func (m *Manager) runningInstance(ctx context.Context, kc, ns, release string) podInstance {
	pods, err := m.releasePods(ctx, kc, ns, release)
	if err != nil || len(pods) == 0 {
		return podInstance{}
	}
	instance := podInstance{pod: pods[0].Metadata.Name}
	for _, c := range pods[0].Status.Main {
		instance.restarts += c.RestartCount
	}
	return instance
}

type containerStatus struct {
	Name         string `json:"name"`
	Ready        bool   `json:"ready"`
	RestartCount int    `json:"restartCount"`
	State        struct {
		Waiting struct {
			Reason  string `json:"reason"`
			Message string `json:"message"`
		} `json:"waiting"`
		Running struct {
			StartedAt time.Time `json:"startedAt"`
		} `json:"running"`
	} `json:"state"`
	LastState struct {
		Terminated struct {
			Message string `json:"message"`
		} `json:"terminated"`
	} `json:"lastState"`
}

type releasePod struct {
	Metadata struct {
		Name string `json:"name"`
	} `json:"metadata"`
	Status struct {
		Init []containerStatus `json:"initContainerStatuses"`
		Main []containerStatus `json:"containerStatuses"`
	} `json:"status"`
}

func (p releasePod) neverStarted(now time.Time) string {
	if len(p.Status.Main) == 0 {
		return "was never scheduled"
	}
	for _, c := range p.currentContainers() {
		switch {
		case c.RestartCount == 0 && (slices.Contains(notYetCreated, c.State.Waiting.Reason) || slices.Contains(imagePullFailures, c.State.Waiting.Reason)):
			return "never started, its image may still be downloading"
		case !c.Ready && c.RestartCount == 0 && !c.State.Running.StartedAt.IsZero() && now.Sub(c.State.Running.StartedAt) < minStartupTime:
			return "had only just started"
		}
	}
	return ""
}

// WHY: init containers run one at a time, and until the last one is done every other container reports PodInitializing https://kubernetes.io/docs/concepts/workloads/pods/init-containers/
func (p releasePod) currentContainers() []containerStatus {
	for _, c := range p.Status.Init {
		if !c.Ready {
			return []containerStatus{c}
		}
	}
	return p.Status.Main
}

func (m *Manager) crashReason(ctx context.Context, kc, ns string, f podFailure) string {
	out, err := m.runner.Run(ctx, "kubectl", m.kubectlArgs(kc, "logs", "-n", ns, f.pod, "-c", f.container, "--previous", "--tail=20")...)
	if err != nil {
		return cmp.Or(strings.TrimSpace(f.exit), "its log could not be read")
	}
	lines := strings.Split(strings.TrimSpace(string(out)), "\n")
	for _, line := range slices.Backward(lines) {
		if line = strings.TrimSpace(line); line != "" {
			return line
		}
	}
	return cmp.Or(strings.TrimSpace(f.exit), "it logged nothing")
}
