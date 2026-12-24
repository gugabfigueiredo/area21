//go:build unix

package lab

import (
	"context"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestTryLock_FileRemovedByEarlierHolder(t *testing.T) {
	path := filepath.Join(t.TempDir(), "demo.lock")
	var holders, mostAtOnce, taken atomic.Int32
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			for taken.Load() < 2000 {
				file, err := tryLock(path)
				assert.NoError(t, err)
				if file == nil {
					continue
				}
				taken.Add(1)
				if now := holders.Add(1); now > mostAtOnce.Load() {
					mostAtOnce.Store(now)
				}
				_, _ = os.Stat(path)
				holders.Add(-1)
				_ = os.Remove(path)
				_ = file.Close()
			}
		})
	}
	wg.Wait()
	assert.Equal(t, int32(1), mostAtOnce.Load(), "a lock on a removed file must not count")
}

func TestCheckNetworkRules_WhileAnotherAsks(t *testing.T) {
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	t.Setenv("HOME", t.TempDir())
	kc := filepath.Join(t.TempDir(), "kc.yaml")
	require.NoError(t, os.WriteFile(kc, []byte("current-context: k3d-area21\n"), 0o600))
	get := "kubectl --kubeconfig " + kc + " get nodes,networkpolicies,pods -n a21-observability -o json"
	runner := &answersStub{outputs: map[string]string{get: `{"items":[{"kind":"NetworkPolicy"},{"kind":"Node","metadata":{"name":"n0"}},{"kind":"Node","metadata":{"name":"n1"}},
		{"kind":"Pod","metadata":{"labels":{"app.kubernetes.io/name":"alloy"}},"spec":{"nodeName":"n0"},"status":{"phase":"Running","podIP":"10.0.0.1"}}]}`}}
	unlock, err := takeLock(context.Background(), "rules-area21", func() {})
	require.NoError(t, err)
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	require.EqualError(t, CheckNetworkRules(ctx, runner, kc, ""), "check network rules: wait for the rules-area21 lock: context deadline exceeded")
	assert.Equal(t, []string{get}, runner.calls)

	unlock()
	for range 2 {
		require.EqualError(t, CheckNetworkRules(context.Background(), runner, kc, ""), "network rules not checked: no running log reader on n1")
	}
}
