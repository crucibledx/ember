package setup

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
)

// content returns a file's planned content, reading it on first use.
func (b *builder) content(path string) ([]byte, error) {
	if edit, ok := b.edits[path]; ok {
		return edit.After, nil
	}
	data, err := b.files.ReadFile(path)
	existed := err == nil
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, fmt.Errorf("read %s: %w", path, err)
	}
	var perm fs.FileMode
	if existed {
		if perm, err = b.files.Perm(path); err != nil {
			return nil, fmt.Errorf("stat %s: %w", path, err)
		}
	}
	b.edits[path] = &Edit{Path: path, Before: data, After: data, Existed: existed, BeforePerm: perm, Perm: perm}
	b.order = append(b.order, path)
	return data, nil
}

// original returns a file's content before the plan changed it.
func (b *builder) original(path string) ([]byte, error) {
	if _, err := b.content(path); err != nil {
		return nil, err
	}
	return b.edits[path].Before, nil
}

// put sets a file's planned content; content must have been called for path. perm is the mode of a new file. An
// existing file keeps its mode, except that a private perm (no group or other bits) removes those bits from it.
func (b *builder) put(path string, data []byte, perm fs.FileMode) {
	edit := b.edits[path]
	edit.After = data
	switch {
	case !edit.Existed:
		edit.Perm = perm
	case perm&0o077 == 0:
		edit.Perm = edit.BeforePerm &^ 0o077
	}
}

func (b *builder) exists(path string) bool {
	_, err := b.files.ReadDir(path)
	return err == nil
}

func (b *builder) changed() []Edit {
	var edits []Edit
	for _, path := range b.order {
		edit := b.edits[path]
		unchanged := edit.Existed && bytes.Equal(edit.Before, edit.After) && edit.Perm == edit.BeforePerm
		if unchanged || !edit.Existed && edit.After == nil {
			continue
		}
		edits = append(edits, *edit)
	}
	return edits
}
