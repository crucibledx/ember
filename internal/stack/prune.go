package stack

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
)

// prune removes the directories that other versions of the parts' programs, unpacked by an earlier Ember, left in
// stackDir. Install calls it with the install lock held, so nothing unpacks meanwhile. It leaves them all in place
// while an ember run, or a program that a killed one left, runs the stack: that stack may run from them.
func prune(stackDir string, parts []Part, out io.Writer) error {
	superseded, err := supersededDirs(stackDir, parts)
	if err != nil || len(superseded) == 0 {
		return err
	}
	retired, err := Stack{Dir: stackDir}.retire(superseded)
	if err != nil {
		return err
	}
	if retired == nil {
		_, err := fmt.Fprintf(out, "Kept %s in %s while the local stack runs, perhaps from them; ember down, then "+
			"ember up, removes them.\n", strings.Join(superseded, ", "), stackDir)
		return err
	}
	for _, dir := range retired {
		if err := os.RemoveAll(dir); err != nil {
			return fmt.Errorf("remove %s: %w", dir, err)
		}
	}
	_, err = fmt.Fprintf(out, "Removed %s from %s; this Ember's local stack no longer uses them.\n",
		strings.Join(superseded, ", "), stackDir)
	return err
}

// retire renames the superseded directories to names removeLeftovers deletes, so that one whose removal is cut short
// never passes for an installed version, and returns the new paths. It holds runLock meanwhile, so no ember run
// starts the stack from them, but not while prune removes them: removing a 1.4 GB Grafana takes a while. It returns
// nil, renaming nothing, while an ember run holds runLock or a program that a killed one left still runs.
func (s Stack) retire(superseded []string) ([]string, error) {
	unlock, free, err := s.lockRun()
	if err != nil || !free {
		return nil, err
	}
	defer unlock()
	if left, err := s.recorded(); err != nil || len(left) > 0 {
		return nil, err
	}
	retired := make([]string, 0, len(superseded))
	for _, name := range superseded {
		to := filepath.Join(s.Dir, "."+name+".partial")
		if err := os.Rename(filepath.Join(s.Dir, name), to); err != nil {
			// What is renamed already goes with the next install's leftovers.
			return nil, fmt.Errorf("remove %s: %w", filepath.Join(s.Dir, name), err)
		}
		retired = append(retired, to)
	}
	return retired, nil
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
