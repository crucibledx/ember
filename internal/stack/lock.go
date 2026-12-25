package stack

import (
	"context"
	"fmt"
	"io"
	"os"
	"time"
)

// lockInstall takes an OS lock on the file at path, waiting as long as ctx allows for another install to finish; it
// says so once when it has to wait. The OS releases the lock when the returned func closes the file or the holder
// exits, so a killed install never leaves it held.
func lockInstall(ctx context.Context, path string, out io.Writer) (func(), error) {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600) //nolint:gosec // under the stack directory
	if err != nil {
		return nil, fmt.Errorf("open %s: %w", path, err)
	}
	unlock := func() { _ = f.Close() }
	retry := time.NewTicker(100 * time.Millisecond)
	defer retry.Stop()
	for waited := false; ; waited = true {
		locked, err := tryLock(f)
		switch {
		case locked:
			return unlock, nil
		case err != nil:
			unlock()
			return nil, fmt.Errorf("lock %s: %w", path, err)
		case !waited:
			if _, err := fmt.Fprintln(out, "Waiting for another ember up that is installing the local stack."); err != nil {
				unlock()
				return nil, fmt.Errorf("print the wait: %w", err)
			}
		}
		select {
		case <-ctx.Done():
			unlock()
			return nil, ctx.Err()
		case <-retry.C:
		}
	}
}
