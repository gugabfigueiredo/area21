package lab

import (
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
)

var imagePullFailures = []string{"ErrImagePull", "ImagePullBackOff", "InvalidImageName"}

type podFailure struct {
	pod       string
	container string
	reason    string
}

func (f podFailure) isImagePull() bool { return slices.Contains(imagePullFailures, f.reason) }

// WHY: helm --wait only reports a timeout after 3m, so a container that cannot start is detected here instead.
func (m *Manager) installRelease(ctx context.Context, kc, ns, release string, helmArgs []string) error {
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
	_, err := m.runner.Run(ctx, "helm", helmArgs...)
	close(done)
	<-watched

	if err == nil {
		return nil
	}
	if cause := context.Cause(ctx); cause != nil && !errors.Is(cause, context.Canceled) && !errors.Is(cause, context.DeadlineExceeded) {
		return cause
	}
	return err
}

func (m *Manager) watchRollout(ctx context.Context, done <-chan struct{}, kc, ns, release string) error {
	var pullFailingSince time.Time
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
			pullFailingSince = time.Time{}
			continue
		}
		if !failure.isImagePull() {
			return fmt.Errorf("%s keeps crashing: %s", release, m.lastLogLine(ctx, kc, ns, failure))
		}
		if pullFailingSince.IsZero() {
			pullFailingSince = time.Now()
		}
		if time.Since(pullFailingSince) >= imagePullGrace {
			return fmt.Errorf("%s image cannot be pulled (%s)", release, failure.reason)
		}
	}
}

func (m *Manager) findPodFailure(ctx context.Context, kc, ns, release string) (podFailure, bool) {
	out, err := m.runner.Run(ctx, "kubectl", m.kubectlArgs(kc, "get", "pods", "-n", ns, "-l", "app.kubernetes.io/name="+release, "-o", "json")...)
	if err != nil {
		return podFailure{}, false
	}
	return parsePodFailure(out)
}

func parsePodFailure(raw []byte) (podFailure, bool) {
	type containerStatus struct {
		Name         string `json:"name"`
		RestartCount int    `json:"restartCount"`
		State        struct {
			Waiting struct {
				Reason string `json:"reason"`
			} `json:"waiting"`
		} `json:"state"`
	}
	var list struct {
		Items []struct {
			Metadata struct {
				Name string `json:"name"`
			} `json:"metadata"`
			Status struct {
				Init []containerStatus `json:"initContainerStatuses"`
				Main []containerStatus `json:"containerStatuses"`
			} `json:"status"`
		} `json:"items"`
	}
	if err := json.Unmarshal(raw, &list); err != nil {
		return podFailure{}, false
	}
	for _, pod := range list.Items {
		for _, c := range slices.Concat(pod.Status.Init, pod.Status.Main) {
			f := podFailure{pod: pod.Metadata.Name, container: c.Name, reason: c.State.Waiting.Reason}
			if f.isImagePull() || (f.reason == "CrashLoopBackOff" && c.RestartCount >= minCrashRestarts) {
				return f, true
			}
		}
	}
	return podFailure{}, false
}

func (m *Manager) lastLogLine(ctx context.Context, kc, ns string, f podFailure) string {
	out, err := m.runner.Run(ctx, "kubectl", m.kubectlArgs(kc, "logs", "-n", ns, f.pod, "-c", f.container, "--previous", "--tail=20")...)
	if err != nil {
		return "its log could not be read"
	}
	lines := strings.Split(strings.TrimSpace(string(out)), "\n")
	for _, line := range slices.Backward(lines) {
		if line = strings.TrimSpace(line); line != "" {
			return line
		}
	}
	return "it logged nothing"
}
