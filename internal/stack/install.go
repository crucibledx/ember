package stack

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"strings"
)

// retry is what a failed install tells the user to do.
const retry = "run ember up again, or rerun ember setup --endpoint URL to export elsewhere"

// Install makes every part available under stackDir. A part whose directory exists stays as it is. The others are
// announced with the size still to download before anything is fetched, then all downloaded and checked against
// their SHA-256, and only once every one matches unpacked: a mismatch leaves no part unpacked. It holds
// stackDir/.install.lock throughout, so a second install waits for the first (or for ctx) instead of racing it, and
// starts by removing what an interrupted install left. Once every part is there, it removes the directories of other
// versions of them that an earlier Ember unpacked, unless the stack runs.
func Install(ctx context.Context, client *http.Client, stackDir string, parts []Part, out io.Writer) error {
	if err := os.MkdirAll(stackDir, 0o700); err != nil {
		return fmt.Errorf("create %s: %w", stackDir, err)
	}
	unlock, err := lockInstall(ctx, filepath.Join(stackDir, ".install.lock"), out)
	if err != nil {
		return err
	}
	defer unlock()
	downloads := filepath.Join(stackDir, "downloads")
	if err := removeLeftovers(stackDir, downloads); err != nil {
		return err
	}
	if err := installMissing(ctx, client, stackDir, parts, out); err != nil {
		return err
	}
	if err := prune(ctx, stackDir, parts, out); err != nil {
		if ctx.Err() != nil {
			return err
		}
		// The stack is installed; only disk space is lost until the next install tries again.
		if _, printErr := fmt.Fprintf(out, "Could not remove the stack versions this Ember no longer uses (%v); the "+
			"next ember up tries again.\n", strings.ReplaceAll(err.Error(), "\n", "; ")); printErr != nil {
			return fmt.Errorf("print the failed removal: %w", printErr)
		}
	}
	return nil
}

// installMissing downloads, checks and unpacks the parts that are not unpacked yet; see Install.
func installMissing(ctx context.Context, client *http.Client, stackDir string, parts []Part, out io.Writer) error {
	missing, err := missingParts(stackDir, parts)
	if err != nil || len(missing) == 0 {
		return err
	}
	downloads := filepath.Join(stackDir, "downloads")
	if err := os.MkdirAll(downloads, 0o700); err != nil {
		return fmt.Errorf("create %s: %w", downloads, err)
	}
	files := make([]string, len(missing))
	var fetchParts []int
	var size, diskMB int64
	names := make([]string, len(missing))
	for i, p := range missing {
		files[i] = filepath.Join(downloads, path.Base(p.Archive.URL))
		names[i] = p.Title + " " + p.Version
		diskMB += p.DiskMB
		// A download that an interrupted install left is used when it matches.
		if sum, err := fileSHA256(ctx, files[i]); err == nil && sum == p.Archive.SHA256 {
			continue
		} else if ctx.Err() != nil {
			return ctx.Err()
		}
		fetchParts = append(fetchParts, i)
		size += p.Archive.Size
	}
	if _, err := fmt.Fprintf(out, "Installing the local stack (%s) into %s: %s to download, about %s once unpacked.\n",
		strings.Join(names, ", "), stackDir, humanSize(size), humanSize(diskMB*1e6)); err != nil {
		return fmt.Errorf("print the stack's size: %w", err)
	}
	for _, i := range fetchParts {
		if err := fetch(ctx, client, files[i], missing[i].Archive, out); err != nil {
			return err
		}
	}
	for i, p := range missing {
		if err := unpack(ctx, files[i], p, stackDir); err != nil {
			if ctx.Err() != nil {
				return err
			}
			return fmt.Errorf("%w; check the free space in %s (the stack needs about %s) and %s", err, stackDir,
				humanSize(diskMB*1e6), retry)
		}
		if err := os.Remove(files[i]); err != nil {
			return fmt.Errorf("remove the unpacked download: %w", err)
		}
	}
	return nil
}

func missingParts(stackDir string, parts []Part) ([]Part, error) {
	var missing []Part
	for _, p := range parts {
		if _, err := os.Stat(p.Dir(stackDir)); errors.Is(err, fs.ErrNotExist) {
			missing = append(missing, p)
		} else if err != nil {
			return nil, fmt.Errorf("check the local stack: %w", err)
		}
	}
	return missing, nil
}

// removeLeftovers deletes the partial downloads and unpacked directories of an install that was killed before its
// own cleanup ran. Only called with the install lock held, so none of them belongs to a running install.
func removeLeftovers(stackDir, downloads string) error {
	leftovers := []struct {
		dir            string
		prefix, suffix string
	}{{downloads, "", ".part"}, {stackDir, ".", ".partial"}}
	for _, l := range leftovers {
		// ReadDir and name matching, not Glob: the directory itself may hold pattern characters such as [.
		entries, err := os.ReadDir(l.dir)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return fmt.Errorf("find leftovers of an interrupted install: %w", err)
		}
		for _, e := range entries {
			if !strings.HasPrefix(e.Name(), l.prefix) || !strings.HasSuffix(e.Name(), l.suffix) {
				continue
			}
			if err := os.RemoveAll(filepath.Join(l.dir, e.Name())); err != nil {
				return fmt.Errorf("remove a leftover of an interrupted install: %w", err)
			}
		}
	}
	return nil
}

// fetch downloads the archive to file and checks it against its SHA-256.
func fetch(ctx context.Context, client *http.Client, file string, a Archive, out io.Writer) error {
	name := filepath.Base(file)
	if _, err := fmt.Fprintf(out, "  %s (%s) from %s\n", name, humanSize(a.Size), a.URL); err != nil {
		return fmt.Errorf("print the download: %w", err)
	}
	tmp, err := os.CreateTemp(filepath.Dir(file), name+".*.part")
	if err != nil {
		return fmt.Errorf("create a file in %s: %w", filepath.Dir(file), err)
	}
	defer func() { _ = os.Remove(tmp.Name()) }() // gone already once renamed
	sum, err := download(ctx, client, a, tmp)
	if closeErr := tmp.Close(); err == nil && closeErr != nil {
		err = fmt.Errorf("write %s: %w", tmp.Name(), closeErr)
	}
	if err != nil {
		return fmt.Errorf("%w; nothing was unpacked or started. Check your network or proxy and %s", err, retry)
	}
	if sum != a.SHA256 {
		return fmt.Errorf("checksum mismatch for %s from %s: want SHA-256 %s, got %s; nothing was unpacked or started. "+
			"Something between you and the release server changed the file: %s", name, a.URL, a.SHA256, sum, retry)
	}
	if err := os.Rename(tmp.Name(), file); err != nil {
		return fmt.Errorf("keep the download: %w", err)
	}
	return nil
}

// download writes the archive to w and returns its SHA-256. It reads at most one byte more than the pinned size, so
// a wrong or endless answer cannot fill the disk.
func download(ctx context.Context, client *http.Client, a Archive, w io.Writer) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, a.URL, nil)
	if err != nil {
		return "", fmt.Errorf("download %s: %w", a.URL, err)
	}
	resp, err := client.Do(req)
	if err != nil {
		return "", fmt.Errorf("download %s: %w", a.URL, err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("download %s: %s", a.URL, resp.Status)
	}
	hash := sha256.New()
	n, err := io.Copy(io.MultiWriter(w, hash), io.LimitReader(resp.Body, a.Size+1))
	if err != nil {
		return "", fmt.Errorf("download %s: %w", a.URL, err)
	}
	if n > a.Size {
		return "", fmt.Errorf("download %s: larger than the pinned %d bytes", a.URL, a.Size)
	}
	return hex.EncodeToString(hash.Sum(nil)), nil
}

func fileSHA256(ctx context.Context, file string) (string, error) {
	f, err := os.Open(file) //nolint:gosec // a file Install wrote under the stack directory
	if err != nil {
		return "", err
	}
	defer func() { _ = f.Close() }()
	hash := sha256.New()
	if _, err := io.Copy(hash, ctxReader{ctx: ctx, r: f}); err != nil {
		return "", err
	}
	return hex.EncodeToString(hash.Sum(nil)), nil
}

// ctxReader stops reading once ctx is done, so hashing or unpacking a large file ends with ember up.
type ctxReader struct {
	ctx context.Context
	r   io.Reader
}

func (c ctxReader) Read(p []byte) (int, error) {
	if err := c.ctx.Err(); err != nil {
		return 0, err
	}
	return c.r.Read(p)
}

// humanSize writes bytes in decimal megabytes, or gigabytes from 1 GB.
func humanSize(bytes int64) string {
	if bytes >= 1e9 {
		return fmt.Sprintf("%.1f GB", float64(bytes)/1e9)
	}
	return fmt.Sprintf("%d MB", (bytes+5e5)/1e6)
}
