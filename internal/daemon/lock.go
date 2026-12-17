package daemon

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"time"
)

// lifecycleWait is how long up or down waits for the lifecycle lock: long enough for the other one to wait out its
// own Ember for wait and then kill it.
func lifecycleWait(wait time.Duration) time.Duration {
	return 2*wait + DefaultTimeout
}

// lockLifecycle takes the lifecycle lock, an OS lock on the file at path that up and down hold from reading the pid
// file to their last change of it, so neither removes a pid file the other has just written. The file stays; the OS
// releases the lock when the returned func closes it or the holder exits.
func lockLifecycle(ctx context.Context, path, command string, wait time.Duration) (func(), error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, fmt.Errorf("create %s: %w", filepath.Dir(path), err)
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, fmt.Errorf("open %s: %w", path, err)
	}
	unlock := func() { _ = f.Close() } // closing releases the lock
	deadline := time.Now().Add(wait)
	retry := time.NewTicker(50 * time.Millisecond)
	defer retry.Stop()
	for {
		locked, err := tryLock(f)
		switch {
		case locked:
			return unlock, nil
		case err != nil:
			unlock()
			return nil, fmt.Errorf("lock %s: %w", path, err)
		case time.Now().After(deadline):
			unlock()
			return nil, fmt.Errorf("another ember up or down still holds %s after %s; run ember %s again once it "+
				"finishes", path, wait, command)
		}
		select {
		case <-ctx.Done():
			unlock()
			return nil, ctx.Err()
		case <-retry.C:
		}
	}
}
