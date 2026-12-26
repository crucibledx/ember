package cli

import (
	"errors"
	"io"

	"github.com/crucibledx/ember/internal/setup"
)

func runUndo(out io.Writer, sys System, emberHome string, edited setup.Edited) error {
	result, err := setup.Undo(sys.Files, emberHome, edited)
	p := printer{w: out}
	if errors.Is(err, setup.ErrNothingToUndo) {
		p.line("Nothing to undo.")
		return p.err
	}
	if err != nil {
		return err
	}
	p.line("Restored %d files from %s:", len(result.Restored), result.Backup)
	for _, r := range result.Restored {
		if r.Copy != "" {
			p.line("  %s (removed; its content is kept in %s)", r.Path, r.Copy)
		} else {
			p.line("  %s", r.Path)
		}
	}
	if len(result.Kept) > 0 {
		p.line("Kept as they are, edited since setup; what setup wrote in them stays, remove it by hand:")
		printLeft(&p, result.Kept, "setup created it; delete it by hand when you no longer need it")
	}
	if len(result.Refused) == 0 {
		return p.err
	}
	p.line("Not restored, edited since setup:")
	printLeft(&p, result.Refused, "setup created it; delete it by hand")
	refused := errors.New("undo refused files edited since setup: restore them by hand and run ember setup --undo " +
		"again, run ember setup --undo --keep-edited to keep them as they are and go on to older setups, or run " +
		"ember setup --undo --force to replace them with their pre-setup copies")
	return &exitError{code: 2, err: errors.Join(refused, p.err)}
}

// printLeft lists files undo left alone with their pre-setup copies; created describes one setup created.
func printLeft(p *printer, left []setup.Refusal, created string) {
	for _, r := range left {
		if r.Backup == "" {
			p.line("  %s (%s)", r.Path, created)
		} else {
			p.line("  %s (pre-setup copy: %s)", r.Path, r.Backup)
		}
	}
}
