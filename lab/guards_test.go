package lab

import (
	"context"
	"errors"
	"math"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestManager_NamespaceGuards(t *testing.T) {
	kc := "/tmp/area21-kc.yaml"
	unmanagedGet := "kubectl --kubeconfig /tmp/area21-kc.yaml get namespace a21-foreign -o json --ignore-not-found=true"

	t.Run("mine against kube-system - should refuse before calling kubectl", func(t *testing.T) {
		r := &runnerStub{}
		mgr := NewManager(r, Options{Kubeconfig: kc})
		h, err := mgr.Mine(context.Background(), "kube-system", 1)
		assert.Equal(t, 0, h)
		require.EqualError(t, err, `namespace is not managed by area21: "kube-system" must match a21-<run-id>`)
		assert.Empty(t, r.RunCalledWith)
	})

	t.Run("mine against unlabelled a21 namespace - should refuse", func(t *testing.T) {
		r := &runnerStub{
			outputs: map[string][]byte{
				unmanagedGet: []byte(`{"metadata":{"name":"a21-foreign","labels":{}}}`),
			},
		}
		mgr := NewManager(r, Options{Kubeconfig: kc})
		h, err := mgr.Mine(context.Background(), "a21-foreign", 1)
		assert.Equal(t, 0, h)
		require.EqualError(t, err, "namespace is not managed by area21: a21-foreign lacks label app.kubernetes.io/managed-by=area21")
		assert.Equal(t, []string{unmanagedGet}, r.RunCalledWith)
	})

	t.Run("fund with +Inf or NaN amount - should reject non-finite amounts", func(t *testing.T) {
		r := &runnerStub{}
		mgr := NewManager(r, Options{Kubeconfig: kc})
		for _, amt := range []float64{math.Inf(1), math.NaN(), 0, -1} {
			txid, err := mgr.Fund(context.Background(), "a21-demo1", "bcrt1qtest", amt)
			assert.Empty(t, txid)
			require.Error(t, err)
		}
		assert.Empty(t, r.RunCalledWith)
	})

	t.Run("diagnostics against kube-system - should refuse before calling kubectl", func(t *testing.T) {
		r := &runnerStub{}
		mgr := NewManager(r, Options{Kubeconfig: kc})
		out, err := mgr.Diagnostics(context.Background(), "kube-system")
		assert.Empty(t, out)
		require.EqualError(t, err, `namespace is not managed by area21: "kube-system" must match a21-<run-id>`)
		assert.Empty(t, r.RunCalledWith)
	})

	t.Run("diagnostics against missing a21 namespace - should return not found error", func(t *testing.T) {
		r := &runnerStub{outputs: map[string][]byte{}}
		mgr := NewManager(r, Options{Kubeconfig: kc})
		out, err := mgr.Diagnostics(context.Background(), "a21-missing")
		assert.Empty(t, out)
		require.True(t, errors.Is(err, ErrNamespaceNotFound))
	})
}
