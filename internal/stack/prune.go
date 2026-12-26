package stack

import (
	"context"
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
	retired := false
	if len(superseded) > 0 {
		kept, err := Stack{Dir: stackDir}.retire(superseded)
		if err != nil {
			return err
		}
		if kept {
			if _, err := fmt.Fprintf(out, "Kept %s in %s while the local stack runs, perhaps from them; ember down, "+
				"then ember up, removes them.\n", strings.Join(superseded, ", "), stackDir); err != nil {
				return fmt.Errorf("print the kept versions: %w", err)
			}
		}
		retired = !kept
	}
	if err := removeRetired(ctx, stackDir); err != nil || !retired {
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
	if err != nil || !free {
		return !free, err
	}
	defer unlock()
	left, err := s.recorded()
	if err != nil || len(left) > 0 {
		return len(left) > 0, err
	}
	for _, name := range superseded {
		from, to := filepath.Join(s.Dir, name), filepath.Join(s.Dir, "."+name+retiredSuffix)
		if err := os.Rename(from, to); err != nil {
			return false, fmt.Errorf("rename %s to %s: %w", from, to, err)
		}
	}
	return false, nil
}

// removeRetired removes the retired directories in stackDir. Removing a 1.4 GB Grafana takes a while, so it stops
// between directories once ctx is done.
func removeRetired(ctx context.Context, stackDir string) error {
	entries, err := os.ReadDir(stackDir)
	if err != nil {
		return fmt.Errorf("find superseded versions of the local stack: %w", err)
	}
	for _, e := range entries {
		if !strings.HasPrefix(e.Name(), ".") || !strings.HasSuffix(e.Name(), retiredSuffix) {
			continue
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := os.RemoveAll(filepath.Join(stackDir, e.Name())); err != nil {
			return fmt.Errorf("remove %s: %w", filepath.Join(stackDir, e.Name()), err)
		}
	}
	return nil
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
