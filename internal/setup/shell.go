package setup

import (
	"fmt"
	"path/filepath"
	"strings"

	"github.com/crucibledx/ember/internal/harness"
)

const shellHeader = "Written by ember setup: harness telemetry settings. Rerun ember setup instead of editing."

// shProfiles are the POSIX shell profiles setup reads for existing exports.
func shProfiles(env harness.Env) []string {
	if env.OS == "windows" {
		return nil
	}
	return []string{
		filepath.Join(env.Home, ".zshrc"),
		filepath.Join(env.Home, ".bashrc"),
		filepath.Join(env.Home, ".bash_profile"),
	}
}

// renderShells writes the EnvShell changes as env.sh, env.fish and env.ps1 and returns the script to source (env.ps1
// on Windows, else env.sh), or "" when no harness needs shell environment.
func (b *builder) renderShells() (string, error) {
	if len(b.shell) == 0 {
		return "", nil
	}
	sh := []string{"# " + shellHeader}
	fish := []string{"# " + shellHeader}
	ps := []string{"# " + shellHeader}
	for _, c := range b.shell {
		if !envKey.MatchString(c.Key) {
			return "", fmt.Errorf("environment variable name %q is not valid", c.Key)
		}
		if c.MergeList {
			sh = append(sh, fmt.Sprintf(`export %[1]s="${%[1]s:+$%[1]s,}"%[2]s`, c.Key, shQuote(c.Value)))
			fish = append(fish, fmt.Sprintf("set -gx %[1]s (string join , $%[1]s %[2]s)", c.Key, fishQuote(c.Value)))
			ps = append(ps, fmt.Sprintf("$env:%[1]s = (@($env:%[1]s, %[2]s) | Where-Object { $_ }) -join ','", c.Key, psQuote(c.Value)))
			continue
		}
		sh = append(sh, fmt.Sprintf("export %s=%s", c.Key, shQuote(c.Value)))
		fish = append(fish, fmt.Sprintf("set -gx %s %s", c.Key, fishQuote(c.Value)))
		ps = append(ps, fmt.Sprintf("$env:%s = %s", c.Key, psQuote(c.Value)))
	}
	for _, file := range []struct {
		name  string
		lines []string
	}{{"env.sh", sh}, {"env.fish", fish}, {"env.ps1", ps}} {
		path := filepath.Join(b.req.EmberHome, file.name)
		if _, err := b.content(path); err != nil {
			return "", err
		}
		b.put(path, []byte(strings.Join(file.lines, "\n")+"\n"), 0o644)
	}
	if b.req.Env.OS == "windows" {
		return filepath.Join(b.req.EmberHome, "env.ps1"), nil
	}
	return filepath.Join(b.req.EmberHome, "env.sh"), nil
}

func shQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

func fishQuote(s string) string {
	return "'" + strings.NewReplacer(`\`, `\\`, "'", `\'`).Replace(s) + "'"
}

func psQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", "''") + "'"
}
