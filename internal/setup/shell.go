package setup

import (
	"fmt"
	"path/filepath"
	"strings"

	"github.com/crucibledx/ember/internal/harness"
)

const shellHeader = "Written by ember setup: harness telemetry settings. Rerun ember setup instead of editing."

// shProfiles are the POSIX shell profiles setup reads for existing exports and, with --profile, edits.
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

// renderShells writes the EnvShell changes as env.sh, env.fish and env.ps1 and returns the env.sh path, or "" when
// no harness needs shell environment.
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
	return filepath.Join(b.req.EmberHome, "env.sh"), nil
}

// profile adds one line sourcing EMBER_HOME/env.* to each shell's profile: ~/.zshrc, and ~/.bashrc and
// ~/.bash_profile if present; fish's conf.d when fish is configured; PowerShell's profile on Windows, or elsewhere
// when PowerShell is configured.
func (b *builder) profile() error {
	home, emberHome := b.req.Env.Home, b.req.EmberHome
	envSh := shQuote(filepath.Join(emberHome, "env.sh"))
	for i, path := range shProfiles(b.req.Env) {
		if _, err := b.content(path); err != nil {
			return err
		}
		if i > 0 && !b.edits[path].Existed {
			continue
		}
		b.appendLine(path, fmt.Sprintf("[ -f %[1]s ] && . %[1]s # ember setup", envSh))
	}
	if b.req.Env.OS != "windows" && b.exists(filepath.Join(home, ".config", "fish")) {
		path := filepath.Join(home, ".config", "fish", "conf.d", "ember.fish")
		if _, err := b.content(path); err != nil {
			return err
		}
		envFish := fishQuote(filepath.Join(emberHome, "env.fish"))
		b.put(path, []byte(fmt.Sprintf("test -f %[1]s; and source %[1]s\n", envFish)), 0o644)
	}
	ps := filepath.Join(home, ".config", "powershell", "Microsoft.PowerShell_profile.ps1")
	if b.req.Env.OS == "windows" {
		ps = filepath.Join(home, "Documents", "PowerShell", "Microsoft.PowerShell_profile.ps1")
	}
	if b.req.Env.OS == "windows" || b.exists(filepath.Dir(ps)) {
		if _, err := b.content(ps); err != nil {
			return err
		}
		envPs := psQuote(filepath.Join(emberHome, "env.ps1"))
		b.appendLine(ps, fmt.Sprintf("if (Test-Path %[1]s) { . %[1]s } # ember setup", envPs))
	}
	return nil
}

// appendLine adds line to a file already loaded with content, unless the file has it.
func (b *builder) appendLine(path, line string) {
	data := string(b.edits[path].After)
	for _, existing := range strings.Split(data, "\n") {
		if strings.TrimSpace(existing) == line {
			return
		}
	}
	if data != "" && !strings.HasSuffix(data, "\n") {
		data += "\n"
	}
	b.put(path, []byte(data+line+"\n"), 0o644)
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
