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

// Install makes every part available under stackDir. A part whose directory exists stays as it is. The others are
// announced with their download size before anything is fetched, then all downloaded and checked against their
// SHA-256, and only once every one matches unpacked: a mismatch leaves no part unpacked.
func Install(ctx context.Context, client *http.Client, stackDir string, parts []Part, out io.Writer) error {
	var missing []Part
	for _, p := range parts {
		if _, err := os.Stat(p.Dir(stackDir)); errors.Is(err, fs.ErrNotExist) {
			missing = append(missing, p)
		} else if err != nil {
			return fmt.Errorf("check the local stack: %w", err)
		}
	}
	if len(missing) == 0 {
		return nil
	}
	var size, diskMB int64
	names := make([]string, len(missing))
	for i, p := range missing {
		size += p.Archive.Size
		diskMB += p.DiskMB
		names[i] = p.Title + " " + p.Version
	}
	if _, err := fmt.Fprintf(out, "Downloading the local stack (%s) into %s: %s, about %s once unpacked.\n",
		strings.Join(names, ", "), stackDir, humanSize(size), humanSize(diskMB*1e6)); err != nil {
		return err
	}
	downloads := filepath.Join(stackDir, "downloads")
	if err := os.MkdirAll(downloads, 0o700); err != nil {
		return fmt.Errorf("create %s: %w", downloads, err)
	}
	files := make([]string, len(missing))
	for i, p := range missing {
		file, err := fetch(ctx, client, downloads, p.Archive, out)
		if err != nil {
			return err
		}
		files[i] = file
	}
	for i, p := range missing {
		if err := unpack(files[i], p, stackDir); err != nil {
			return err
		}
		if err := os.Remove(files[i]); err != nil {
			return fmt.Errorf("remove the unpacked download: %w", err)
		}
	}
	return nil
}

// fetch returns the path of the archive in downloads, checked against its SHA-256. A download that an earlier,
// interrupted install left there is used when it matches.
func fetch(ctx context.Context, client *http.Client, downloads string, a Archive, out io.Writer) (string, error) {
	name := path.Base(a.URL)
	file := filepath.Join(downloads, name)
	if sum, err := fileSHA256(file); err == nil && sum == a.SHA256 {
		return file, nil
	}
	if _, err := fmt.Fprintf(out, "  %s (%s) from %s\n", name, humanSize(a.Size), a.URL); err != nil {
		return "", err
	}
	tmp, err := os.CreateTemp(downloads, name+".*.part")
	if err != nil {
		return "", fmt.Errorf("create a file in %s: %w", downloads, err)
	}
	defer func() { _ = os.Remove(tmp.Name()) }() // gone already once renamed
	sum, err := download(ctx, client, a, tmp)
	if closeErr := tmp.Close(); err == nil && closeErr != nil {
		err = fmt.Errorf("write %s: %w", tmp.Name(), closeErr)
	}
	if err != nil {
		return "", err
	}
	if sum != a.SHA256 {
		return "", fmt.Errorf("checksum mismatch for %s from %s: want SHA-256 %s, got %s; nothing was unpacked or started",
			name, a.URL, a.SHA256, sum)
	}
	if err := os.Rename(tmp.Name(), file); err != nil {
		return "", fmt.Errorf("keep the download: %w", err)
	}
	return file, nil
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
		return "", fmt.Errorf("download %s: larger than the pinned %d bytes; nothing was unpacked or started", a.URL, a.Size)
	}
	return hex.EncodeToString(hash.Sum(nil)), nil
}

func fileSHA256(file string) (string, error) {
	f, err := os.Open(file) //nolint:gosec // a file Install wrote under the stack directory
	if err != nil {
		return "", err
	}
	defer func() { _ = f.Close() }()
	hash := sha256.New()
	if _, err := io.Copy(hash, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(hash.Sum(nil)), nil
}

// humanSize writes bytes in decimal megabytes, or gigabytes from 1 GB.
func humanSize(bytes int64) string {
	if bytes >= 1e9 {
		return fmt.Sprintf("%.1f GB", float64(bytes)/1e9)
	}
	return fmt.Sprintf("%d MB", (bytes+5e5)/1e6)
}
