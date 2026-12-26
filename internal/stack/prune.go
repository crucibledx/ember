package stack

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
)

// retiredSuffix ends the name a superseded version's directory is renamed to before it is removed, so that one whose
// removal is cut short never passes for an installed version, and the next install removes it.
const retiredSuffix = ".retired"

// prune removes the directories that other versions of the parts' programs, unpacked by an earlier Ember, left in
// stackDir, and what an earlier prune could not finish removing. Install calls it with the install lock held, so
// nothing unpacks meanwhile. It keeps the superseded versions while an ember run, or a program that a killed one left,
// runs the stack: that stack may run from them.
func prune(ctx context.Context, stackDir string, parts []Part, out io.Writer) error {
	superseded, err := supersededDirs(stackDir, parts)
	if err != nil {
		return err
	}
	var kept bool
	var retireErr error
	if len(superseded) > 0 {
		kept, retireErr = Stack{Dir: stackDir}.retire(superseded)
		if kept {
			if _, err := fmt.Fprintf(out, "Kept %s in %s while the local stack runs, perhaps from them; ember down, "+
				"then ember up, removes them.\n", strings.Join(superseded, ", "), stackDir); err != nil {
				return fmt.Errorf("print the kept versions: %w", err)
			}
		}
	}
	// Also after a failed rename: what retire renamed before it, or an earlier prune left, goes all the same.
	if err := errors.Join(retireErr, removeRetired(ctx, stackDir)); err != nil || kept || len(superseded) == 0 {
		return err
	}
	if _, err := fmt.Fprintf(out, "Removed %s from %s; this Ember's local stack no longer uses them.\n",
		strings.Join(superseded, ", "), stackDir); err != nil {
		return fmt.Errorf("print the removed versions: %w", err)
	}
	return nil
}

// retire renames the superseded directories to their retired names. It holds runLock meanwhile, so no ember run starts
// the stack from them; an ember run that starts, or an ember down that reaps, in those few milliseconds takes the
// stack for running elsewhere. It renames nothing and returns kept while an ember run holds runLock or a program that a
// killed one left still runs.
func (s Stack) retire(superseded []string) (kept bool, err error) {
	unlock, free, err := s.lockRun()
	if err != nil {
		return false, err
	}
	if !free {
		return true, nil
	}
	defer unlock()
	left, err := s.recorded()
	if err != nil || len(left) > 0 {
		return len(left) > 0, err
	}
	var errs []error
	for _, name := range superseded {
		from, to := filepath.Join(s.Dir, name), filepath.Join(s.Dir, "."+name+retiredSuffix)
		if err := os.Rename(from, to); err != nil {
			errs = append(errs, fmt.Errorf("rename %s to %s: %w", from, to, err))
		}
	}
	return false, errors.Join(errs...)
}

// removeRetired removes the retired directories in stackDir, each it can: one that fails does not keep the others.
// Removing a 1.4 GB Grafana takes a while, so it stops between directories once ctx is done.
func removeRetired(ctx context.Context, stackDir string) error {
	entries, err := os.ReadDir(stackDir)
	if err != nil {
		return fmt.Errorf("find superseded versions of the local stack: %w", err)
	}
	var errs []error
	for _, e := range entries {
		if !strings.HasPrefix(e.Name(), ".") || !strings.HasSuffix(e.Name(), retiredSuffix) {
			continue
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := os.RemoveAll(filepath.Join(stackDir, e.Name())); err != nil {
			errs = append(errs, fmt.Errorf("remove %s: %w", filepath.Join(stackDir, e.Name()), err))
		}
	}
	return errors.Join(errs...)
}

// supersededDirs returns the directories in stackDir named like a part's directory, <name>-<version>, with another
// version. A version starts with a digit, so that a directory of another program whose name begins with a part's
// name and a dash is not taken for a version of it.
func supersededDirs(stackDir string, parts []Part) ([]string, error) {
	entries, err := os.ReadDir(stackDir)
	if err != nil {
		return nil, fmt.Errorf("find superseded versions of the local stack: %w", err)
	}
	var superseded []string
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		for _, p := range parts {
			version, ok := strings.CutPrefix(e.Name(), p.Name+"-")
			if ok && version != p.Version && version != "" && version[0] >= '0' && version[0] <= '9' {
				superseded = append(superseded, e.Name())
				break
			}
		}
	}
	return superseded, nil
}
