package backup

import (
	"compress/bzip2"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"time"
)

// Version is the restic that AutoPanel runs, and no other: one that is found
// on the host is not used.
const Version = "0.20.0"

// Program is where it is kept, beside AutoPanel's release.
const Program = "/usr/local/lib/autopanel/restic-" + Version

// sums are the published files' SHA-256, by the machine's kind: the release's
// own SHA256SUMS.
var sums = map[string]string{
	"amd64": "0ccd9fa7885074a24603b051e01bf9bd8b5e45d6a1791e9d9887e9e9372107f7",
	"arm64": "1188daded239bccb5952a01d2ad33e77a0d3dc34f9d9fc1e7fdda618d44938ef",
}

const (
	mostPacked = 64 << 20 // no published file is half of it
	mostPlain  = 128 << 20
)

// ErrNotRestic is a file that is not the one AutoPanel knows.
var ErrNotRestic = errors.New("backup: this is not restic " + Version + " as it was published")

// Fetch gets restic for this kind of machine and keeps it at dst.
func Fetch(ctx context.Context, client *http.Client, arch, dst string) error {
	name := "restic_" + Version + "_linux_" + arch + ".bz2"
	return fetch(ctx, client, "https://github.com/restic/restic/releases/download/v"+Version+"/"+name, sums[arch], dst)
}

func fetch(ctx context.Context, client *http.Client, from, sum, dst string) error {
	if sum == "" {
		return errors.New("backup: there is no restic for this kind of machine")
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Minute)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, from, nil)
	if err != nil {
		return err
	}
	res, err := client.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return fmt.Errorf("backup: %s answers %s", req.URL.Host, res.Status)
	}
	return keep(res.Body, sum, dst)
}

// Take keeps the published file that somebody brought, for a host with no way
// out: it is held to the same sum.
func Take(file, arch, dst string) error {
	f, err := os.Open(file)
	if err != nil {
		return err
	}
	defer f.Close()
	if sums[arch] == "" {
		return errors.New("backup: there is no restic for this kind of machine")
	}
	return keep(f, sums[arch], dst)
}

// keep writes the packed file beside dst, and unpacks it only once its sum is
// known to be right. dst is there whole or not at all.
func keep(from io.Reader, sum, dst string) (err error) {
	dir := filepath.Dir(dst)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	packed, err := os.CreateTemp(dir, ".restic-*")
	if err != nil {
		return err
	}
	defer os.Remove(packed.Name())
	defer packed.Close()
	h := sha256.New()
	if n, err := io.Copy(io.MultiWriter(packed, h), io.LimitReader(from, mostPacked+1)); err != nil {
		return err
	} else if n > mostPacked || hex.EncodeToString(h.Sum(nil)) != sum {
		return ErrNotRestic
	}
	if _, err := packed.Seek(0, io.SeekStart); err != nil {
		return err
	}
	out, err := os.CreateTemp(dir, ".restic-*")
	if err != nil {
		return err
	}
	defer os.Remove(out.Name()) // gone by then, when all went well
	defer out.Close()
	if n, err := io.Copy(out, io.LimitReader(bzip2.NewReader(packed), mostPlain+1)); err != nil {
		return err
	} else if n > mostPlain {
		return ErrNotRestic
	}
	if err := errors.Join(out.Chmod(0o755), out.Sync(), out.Close()); err != nil {
		return err
	}
	return os.Rename(out.Name(), dst)
}
