package cli

import (
	"context"
	"path/filepath"
	"slices"
	"strings"
)

const powerShellProfile = "Microsoft.PowerShell_profile.ps1"

// powerShellProfiles returns the profile file of each PowerShell edition present: the path its own $PROFILE names,
// which follows a Documents folder moved by OneDrive, else the edition's default path. Windows PowerShell ships with
// Windows; PowerShell 7 (pwsh) counts when it is on PATH or its profile folder exists.
func (s System) powerShellProfiles(ctx context.Context, home string) []string {
	type edition struct {
		program, fallback string
		always            bool
	}
	editions := []edition{{program: "pwsh", fallback: filepath.Join(home, ".config", "powershell", powerShellProfile)}}
	if s.OS == "windows" {
		editions = []edition{
			{program: "powershell", fallback: filepath.Join(home, "Documents", "WindowsPowerShell", powerShellProfile), always: true},
			{program: "pwsh", fallback: filepath.Join(home, "Documents", "PowerShell", powerShellProfile)},
		}
	}
	var profiles []string
	for _, e := range editions {
		path := ""
		if _, err := s.LookPath(e.program); err == nil {
			out, err := s.Command(ctx, e.program, "-NoProfile", "-NonInteractive", "-Command", "$PROFILE.CurrentUserCurrentHost")
			if path = strings.TrimSpace(out); err != nil || !filepath.IsAbs(path) {
				path = e.fallback
			}
		} else if _, err := s.Files.ReadDir(filepath.Dir(e.fallback)); e.always || err == nil {
			path = e.fallback
		}
		if path != "" && !slices.Contains(profiles, path) {
			profiles = append(profiles, path)
		}
	}
	return profiles
}
