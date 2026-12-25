package doctor

import (
	"fmt"
	"slices"
	"strings"

	"github.com/crucibledx/ember/internal/setup"
)

const environmentPrefix = "environment variable "

// readSettings leaves out of base what managed settings decide, then reads which base settings are not in place and
// which project or managed settings win over them.
func (h *harnessDoctor) readSettings() error {
	var err error
	if h.base, h.managed, err = setup.Unmanaged(h.files, h.base); err != nil {
		return err
	}
	if h.mismatches, err = setup.Check(h.req.EmberHome, h.req.Env, h.files, h.base); err != nil {
		return err
	}
	overrides, err := setup.Overrides(h.req.Env, h.files, h.base)
	h.project = slices.DeleteFunc(overrides, func(m setup.Mismatch) bool {
		return !slices.Contains(m.Change.Overrides, m.Where) && !managedBy(m)
	})
	return err
}

// managedBy reports whether a setting that wins over setup's is in a file an organization manages.
func managedBy(m setup.Mismatch) bool {
	return slices.Contains(m.Change.Managed, m.Where)
}

// askManager is the fix for a managed setting that wins over setup's.
func askManager(m setup.Mismatch) string {
	return fmt.Sprintf("ask whoever manages %s to set %s to %q or remove it", m.Where, m.Change.Key, m.Change.Value)
}

// differs fails on settings that are not setup's. A value read from the environment, which the harness reads ahead of
// the file setup writes, is not something setup can replace, so its fix is to unset it.
func (h *harnessDoctor) differs() Check {
	var unset []string
	others := false
	for _, m := range h.mismatches {
		if name, ok := strings.CutPrefix(m.Where, environmentPrefix); ok {
			unset = append(unset, name)
		} else {
			others = true
		}
	}
	var fixes []string
	if len(unset) > 0 {
		fixes = append(fixes, "unset "+strings.Join(slices.Compact(unset), ", ")+" in the shell that starts "+h.name+", then restart it")
	}
	if others {
		fixes = append(fixes, "rerun ember setup (with --force to replace a value another tool wrote)")
	}
	parts := append([]string{describe(h.mismatches)}, h.overruling()...)
	return h.check("setup", Fail, "settings differ from setup: "+strings.Join(parts, "; "), strings.Join(fixes, "; "))
}

// overruled warns about the settings that win over setup's: the harness still writes the session files the tree is
// built from.
func (h *harnessDoctor) overruled() Check {
	var fixes []string
	for _, m := range h.managed {
		fixes = append(fixes, "ask whoever manages "+m.File+" to point it at Ember")
	}
	project := false
	for _, m := range h.project {
		if managedBy(m) {
			fixes = append(fixes, askManager(m))
		} else {
			project = true
		}
	}
	if project {
		fixes = append(fixes, "remove those keys from the project settings named, or start "+h.name+" in another directory")
	}
	return h.check("setup", Warn, "setup is applied, but settings it does not write win over it: "+strings.Join(h.overruling(), "; "),
		strings.Join(slices.Compact(fixes), "; "))
}

// overruling describes the managed and project settings that win over setup's.
func (h *harnessDoctor) overruling() []string {
	var parts []string
	for _, m := range h.managed {
		parts = append(parts, fmt.Sprintf("%s in %s is %q, so it sends those signals there", m.Key, m.File, shownValue(m.Current)))
	}
	if len(h.project) > 0 {
		parts = append(parts, describe(h.project))
	}
	return parts
}

// contentFix turns content capture off: in Ember's config, or, for a managed setting, by whoever manages it.
func contentFix(mismatches []setup.Mismatch) string {
	var fixes []string
	for _, m := range mismatches {
		if managedBy(m) {
			fixes = append(fixes, askManager(m))
		} else if !slices.Contains(fixes, contentOff) {
			fixes = append([]string{contentOff}, fixes...)
		}
	}
	return strings.Join(fixes, "; ")
}

const contentOff = "set privacy.content: false in config.yaml and rerun ember setup"
