package sessions

import (
	"os"
)

// gitFiles is the receiver's tree.GitMetadata: it reads a run's .git, HEAD and config straight from disk, so a cwd
// outside any repository costs a few failed stats and a missing git binary costs nothing. It remembers every answer
// for one forest build, since many runs share a cwd; the next build reads again and sees a branch switch.
type gitFiles struct {
	files map[string]gitFile
	dirs  map[string]bool
}

type gitFile struct {
	data []byte
	err  error
}

func newGitFiles() *gitFiles {
	return &gitFiles{files: map[string]gitFile{}, dirs: map[string]bool{}}
}

func (g *gitFiles) ReadFile(name string) ([]byte, error) {
	if f, ok := g.files[name]; ok {
		return f.data, f.err
	}
	data, err := os.ReadFile(name)
	g.files[name] = gitFile{data: data, err: err}
	return data, err
}

func (g *gitFiles) IsDir(name string) bool {
	if dir, ok := g.dirs[name]; ok {
		return dir
	}
	info, err := os.Stat(name)
	g.dirs[name] = err == nil && info.IsDir()
	return g.dirs[name]
}
