package harness_test

import "io/fs"

// readDirErrorFS fails ReadDir on one path.
type readDirErrorFS struct {
	fs.FS
	path string
}

func (f readDirErrorFS) ReadDir(name string) ([]fs.DirEntry, error) {
	if name == f.path {
		return nil, fs.ErrPermission
	}
	return fs.ReadDir(f.FS, name)
}

// openErrorFS fails Open on one path.
type openErrorFS struct {
	fs.FS
	path string
}

func (f openErrorFS) Open(name string) (fs.File, error) {
	if name == f.path {
		return nil, fs.ErrPermission
	}
	return f.FS.Open(name)
}
