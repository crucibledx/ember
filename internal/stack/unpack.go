package stack

import (
	"archive/tar"
	"archive/zip"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"strings"
)

// unpack extracts the archive into a temporary directory next to the part's and renames it into place, so a part's
// directory exists only once it is complete and holds its program. Entries are written through os.Root and may only
// be directories and regular files.
func unpack(ctx context.Context, file string, p Part, stackDir string) error {
	tmp, err := os.MkdirTemp(stackDir, "."+p.Name+"-*.partial")
	if err != nil {
		return fmt.Errorf("unpack %s: %w", p.Title, err)
	}
	defer func() { _ = os.RemoveAll(tmp) }() // gone already once renamed
	err = extract(ctx, file, p.Archive, tmp)
	if err == nil {
		err = ctx.Err() // a cancelled unpack is not committed, even after its last entry
	}
	if err != nil {
		return fmt.Errorf("unpack %s from %s: %w", p.Title, filepath.Base(file), err)
	}
	if err := os.Rename(tmp, p.Dir(stackDir)); err != nil {
		return fmt.Errorf("unpack %s: %w", p.Title, err)
	}
	return nil
}

// extract writes the archive's entries under dir and checks that its program is there. The root is closed before
// unpack renames dir.
func extract(ctx context.Context, file string, a Archive, dir string) (err error) {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer func() {
		if closeErr := root.Close(); err == nil && closeErr != nil {
			err = closeErr
		}
	}()
	w := entryWriter{ctx: ctx, root: root, strip: a.Strip}
	if strings.HasSuffix(a.URL, ".zip") {
		err = w.zip(file)
	} else {
		err = w.tarGz(file)
	}
	if err != nil {
		return err
	}
	info, err := root.Stat(filepath.FromSlash(a.Exe))
	if err != nil || !info.Mode().IsRegular() || runtime.GOOS != "windows" && info.Mode().Perm()&0o111 == 0 {
		return fmt.Errorf("the archive holds no program %s", a.Exe)
	}
	return nil
}

type entryWriter struct {
	ctx   context.Context // the call to unpack
	root  *os.Root
	strip string
}

func (w entryWriter) tarGz(file string) error {
	f, err := os.Open(file) //nolint:gosec // a verified download under the stack directory
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	gz, err := gzip.NewReader(ctxReader{ctx: w.ctx, r: f})
	if err != nil {
		return err
	}
	tr := tar.NewReader(gz)
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
		switch hdr.Typeflag {
		case tar.TypeDir:
			err = w.dir(hdr.Name)
		case tar.TypeReg:
			err = w.file(hdr.Name, fs.FileMode(hdr.Mode), tr)
		case tar.TypeXGlobalHeader:
		default:
			err = fmt.Errorf("%s is a link or special file, which the stack's archives do not have", hdr.Name)
		}
		if err != nil {
			return err
		}
	}
}

func (w entryWriter) zip(file string) error {
	zr, err := zip.OpenReader(file)
	if err != nil {
		return err
	}
	defer func() { _ = zr.Close() }()
	for _, f := range zr.File {
		if err := w.ctx.Err(); err != nil {
			return err
		}
		mode := f.Mode()
		switch {
		case mode.IsDir():
			err = w.dir(f.Name)
		case mode.IsRegular():
			err = w.zipFile(f)
		default:
			err = fmt.Errorf("%s is a link or special file, which the stack's archives do not have", f.Name)
		}
		if err != nil {
			return err
		}
	}
	return nil
}

func (w entryWriter) zipFile(f *zip.File) error {
	r, err := f.Open()
	if err != nil {
		return err
	}
	defer func() { _ = r.Close() }()
	return w.file(f.Name, f.Mode(), r)
}

// name maps an archive entry to its path under the root: Strip dropped, slash-separated, and never leaving the root.
// The Strip directory itself maps to "".
func (w entryWriter) name(entry string) (string, error) {
	name := strings.TrimSuffix(entry, "/")
	if w.strip != "" {
		if name == w.strip {
			return "", nil
		}
		rest, ok := strings.CutPrefix(name, w.strip+"/")
		if !ok {
			return "", fmt.Errorf("%s is outside %s/, where every entry should be", entry, w.strip)
		}
		name = rest
	}
	if !filepath.IsLocal(filepath.FromSlash(name)) || path.Clean(name) != name {
		return "", fmt.Errorf("%s is not a plain relative path", entry)
	}
	return filepath.FromSlash(name), nil
}

func (w entryWriter) dir(entry string) error {
	name, err := w.name(entry)
	if err != nil || name == "" {
		return err
	}
	return w.root.MkdirAll(name, 0o755)
}

func (w entryWriter) file(entry string, mode fs.FileMode, r io.Reader) error {
	name, err := w.name(entry)
	if err != nil {
		return err
	}
	if name == "" {
		return fmt.Errorf("%s is a file where the archive's directory should be", entry)
	}
	if dir := filepath.Dir(name); dir != "." {
		if err := w.root.MkdirAll(dir, 0o755); err != nil {
			return err
		}
	}
	perm := fs.FileMode(0o644)
	if mode&0o111 != 0 {
		perm = 0o755
	}
	out, err := w.root.OpenFile(name, os.O_CREATE|os.O_EXCL|os.O_WRONLY, perm)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, ctxReader{ctx: w.ctx, r: r}); err != nil {
		_ = out.Close()
		return fmt.Errorf("write %s: %w", name, err)
	}
	return out.Close()
}
