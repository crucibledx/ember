package setup

import (
	"errors"
	"fmt"
	"io/fs"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/crucibledx/ember/internal/harness"
)

const (
	shellHeader   = "Written by ember setup: harness telemetry settings. Rerun ember setup instead of editing."
	psProfileName = "Microsoft.PowerShell_profile.ps1"
)

var psAssignment = regexp.MustCompile(`(?i)^\s*\$env:([A-Za-z_][A-Za-z0-9_]*)\s*=\s*(.*)$`)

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

// psProfiles are the default PowerShell profiles of PowerShell 7 and, on Windows, Windows PowerShell.
func psProfiles(env harness.Env) []string {
	if env.OS == "windows" {
		docs := filepath.Join(env.Home, "Documents")
		return []string{filepath.Join(docs, "PowerShell", psProfileName), filepath.Join(docs, "WindowsPowerShell", psProfileName)}
	}
	return []string{filepath.Join(env.Home, ".config", "powershell", psProfileName)}
}

// fishProfiles are fish's config.fish and conf.d/*.fish.
func (b *builder) fishProfiles() ([]string, error) {
	if b.req.Env.OS == "windows" {
		return nil, nil
	}
	dir := filepath.Join(b.req.Env.Home, ".config", "fish")
	paths := []string{filepath.Join(dir, "config.fish")}
	names, err := b.files.ReadDir(filepath.Join(dir, "conf.d"))
	if errors.Is(err, fs.ErrNotExist) {
		return paths, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", filepath.Join(dir, "conf.d"), err)
	}
	slices.Sort(names)
	for _, name := range names {
		if strings.HasSuffix(name, ".fish") {
			paths = append(paths, filepath.Join(dir, "conf.d", name))
		}
	}
	return paths, nil
}

// profileValues finds each shell profile that exports key and the value it sets: POSIX profiles' KEY=value, fish's
// set -x KEY value and PowerShell's $env:KEY = value.
func (b *builder) profileValues(key string) ([]found, error) {
	type profile struct {
		path  string
		value func([]byte, string) (string, bool)
	}
	var profiles []profile
	for _, path := range shProfiles(b.req.Env) {
		profiles = append(profiles, profile{path, envValue})
	}
	fish, err := b.fishProfiles()
	if err != nil {
		return nil, err
	}
	for _, path := range fish {
		profiles = append(profiles, profile{path, fishValue})
	}
	for _, path := range psProfiles(b.req.Env) {
		profiles = append(profiles, profile{path, psValue})
	}
	for _, path := range b.req.PowerShellProfiles {
		if !slices.ContainsFunc(profiles, func(p profile) bool { return p.path == path }) {
			profiles = append(profiles, profile{path, psValue})
		}
	}
	var values []found
	for _, p := range profiles {
		data, err := b.content(p.path)
		if err != nil {
			return nil, err
		}
		text, _ := decodeText(data)
		if value, ok := p.value([]byte(text), key); ok && value != "" {
			values = append(values, found{value, p.path})
		}
	}
	return values, nil
}

// fishValue returns the last value fish's set exports for key, as in set -gx KEY value.
func fishValue(data []byte, key string) (string, bool) {
	value, found := "", false
	for _, line := range strings.Split(string(data), "\n") {
		fields := strings.Fields(line)
		if len(fields) < 3 || fields[0] != "set" {
			continue
		}
		i, export := 1, false
		for ; i < len(fields) && strings.HasPrefix(fields[i], "-"); i++ {
			flag := fields[i]
			export = export || flag == "--export" || !strings.HasPrefix(flag, "--") && strings.Contains(flag, "x")
		}
		if export && i+1 < len(fields) && fields[i] == key {
			value, found = unquote(strings.Join(fields[i+1:], " ")), true
		}
	}
	return value, found
}

// psValue returns the last value PowerShell assigns to $env:KEY; PowerShell matches both names in any case.
func psValue(data []byte, key string) (string, bool) {
	value, found := "", false
	for _, line := range strings.Split(string(data), "\n") {
		if m := psAssignment.FindStringSubmatch(strings.TrimSuffix(line, "\r")); m != nil && strings.EqualFold(m[1], key) {
			value, found = unquote(m[2]), true
		}
	}
	return value, found
}

// SourceLine is the command that loads an env script setup wrote, quoted for the shell the script is for.
func SourceLine(script string) string {
	switch filepath.Ext(script) {
	case ".ps1":
		return ". " + psQuote(script)
	case ".fish":
		return "source " + fishQuote(script)
	}
	return ". " + shQuote(script)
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

// profile adds one line sourcing EMBER_HOME/env.* to each shell's profile: ~/.zshrc, and ~/.bashrc and
// ~/.bash_profile if present; fish's conf.d when fish is configured; each of Request.PowerShellProfiles.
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
		b.appendLine(path, fmt.Sprintf("test -f %[1]s; and source %[1]s # ember setup", envFish))
	}
	envPs := psQuote(filepath.Join(emberHome, "env.ps1"))
	for _, ps := range b.req.PowerShellProfiles {
		if _, err := b.content(ps); err != nil {
			return err
		}
		b.appendLine(ps, fmt.Sprintf("if (Test-Path -LiteralPath %[1]s) { . %[1]s } # ember setup", envPs))
	}
	return nil
}

// appendLine adds line to a file already loaded with content, unless the file has it, keeping the file's encoding.
func (b *builder) appendLine(path, line string) {
	data, encode := decodeText(b.edits[path].After)
	for _, existing := range strings.Split(data, "\n") {
		if strings.TrimSpace(existing) == line {
			return
		}
	}
	newline := "\n"
	if strings.Contains(data, "\r\n") {
		newline = "\r\n"
	}
	if data != "" && !strings.HasSuffix(data, "\n") {
		data += newline
	}
	b.put(path, encode(data+line+newline), 0o644)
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
