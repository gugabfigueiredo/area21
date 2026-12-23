//go:build unix

package lab

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"syscall"
	"time"
)

const lockPollInterval = 200 * time.Millisecond

func lockImports(ctx context.Context, cluster string) (func(), error) {
	return takeLock(ctx, "import-"+cluster, func() {})
}

func takeLock(ctx context.Context, name string, waiting func()) (func(), error) {
	cache, err := os.UserCacheDir()
	if err != nil {
		cache = os.TempDir()
	}
	dir := filepath.Join(cache, "area21")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, fmt.Errorf("create cache folder: %w", err)
	}
	path := filepath.Join(dir, name+".lock")
	told := false
	for {
		file, err := tryLock(path)
		if err != nil {
			return nil, fmt.Errorf("take the %s lock: %w", name, err)
		}
		if file != nil {
			return func() {
				_ = os.Remove(path)
				_ = file.Close()
			}, nil
		}
		if !told {
			waiting()
			told = true
		}
		select {
		case <-ctx.Done():
			return nil, fmt.Errorf("wait for the %s lock: %w", name, ctx.Err())
		case <-time.After(lockPollInterval):
		}
	}
}

func tryLock(path string) (*os.File, error) {
	file, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	err = syscall.Flock(int(file.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
	if errors.Is(err, syscall.EWOULDBLOCK) || errors.Is(err, syscall.EINTR) {
		_ = file.Close()
		return nil, nil
	}
	if err != nil {
		_ = file.Close()
		return nil, err
	}
	held, heldErr := file.Stat()
	named, namedErr := os.Stat(path)
	if heldErr != nil || namedErr != nil || !os.SameFile(held, named) {
		_ = file.Close()
		return nil, nil
	}
	return file, nil
}
