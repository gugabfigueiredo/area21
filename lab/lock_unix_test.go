//go:build unix

package lab

import (
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/assert"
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
