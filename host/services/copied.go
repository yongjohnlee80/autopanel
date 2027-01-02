package services

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/yongjohnlee80/autopanel/core/backup"
	"github.com/yongjohnlee80/autopanel/core/services"
)

// volumesDir is where Podman keeps a user's named volumes, in their home.
const volumesDir = ".local/share/containers/storage/volumes"

// Copied is what of a stack a backup copies: its folder, and each named volume
// of a, by their paths from home, its user's. What is there is not looked at:
// the user may put anything in its place.
//
// A volume that is not there is left out and named, for a service that never
// ran has none yet. But one that the user's systemd has as made since the host
// started is missing, as when the disk it is on is away: that is an error.
func (h *Host) Copied(ctx context.Context, name string, a services.Applied) (home string, folders, leftOut []string, err error) {
	home, folders = h.home(name), []string{"stack"}
	var gone []string
	for _, u := range a.Units {
		if u.Kind != services.KindVolume {
			continue
		}
		v := strings.TrimSuffix(filepath.Base(u.Path), ".volume")
		f := filepath.Join(volumesDir, v, "_data")
		if _, err := os.Lstat(filepath.Join(home, f)); errors.Is(err, fs.ErrNotExist) {
			gone, leftOut = append(gone, services.ServiceUnit(u.Path)), append(leftOut, v)
			continue
		} else if err != nil {
			return "", nil, nil, err
		}
		folders = append(folders, f)
	}
	if len(gone) > 0 {
		made, err := h.Running(ctx, name, gone)
		if err != nil {
			return "", nil, nil, err
		}
		for i, u := range gone {
			if made[u].Active == "active" {
				return "", nil, nil, fmt.Errorf("services: the volume %s was made, and is not in %s: is the disk it is on there?", leftOut[i], filepath.Join(home, volumesDir))
			}
		}
	}
	return home, folders, leftOut, nil
}

// Owner is who a stack's files belong to here.
func (h *Host) Owner(name string) (o backup.Owner, err error) {
	usr, uid, gid, err := stackUser(name)
	if err != nil {
		return o, err
	}
	o.UID, o.GID = uid, gid
	for table, to := range map[string]*backup.Range{h.subuid: &o.SubUID, h.subgid: &o.SubGID} {
		b, err := os.ReadFile(table)
		if err != nil {
			return backup.Owner{}, err
		}
		if to.First, to.Count = subRange(usr, string(b)); to.Count == 0 {
			return backup.Owner{}, fmt.Errorf("services: %s has no range for %s", table, usr)
		}
	}
	return o, nil
}

// VolumePaths are where the named volumes' files are, from their user's home.
func VolumePaths(names []string) (out []string) {
	for _, n := range names {
		out = append(out, filepath.Join(volumesDir, n, "_data"))
	}
	return out
}

// Data are the paths of a stack's data, from its user's home: what its services
// write, in its folder and in its named volumes. One inside another is left to
// it. A stack that writes to its own folder whole has no data apart from its
// definition, and that is an error.
func Data(a services.Applied) ([]string, error) {
	var all []string
	for _, d := range a.Data {
		if !filepath.IsLocal(d) || filepath.Clean(d) == "." {
			return nil, fmt.Errorf("services: a service writes to the stack's whole folder (%q), which holds its definition too", d)
		}
		all = append(all, filepath.Join("stack", d))
	}
	for _, u := range a.Units {
		if u.Kind == services.KindVolume {
			all = append(all, filepath.Join(volumesDir, strings.TrimSuffix(filepath.Base(u.Path), ".volume"), "_data"))
		}
	}
	slices.Sort(all)
	var out []string
	for _, p := range slices.Compact(all) {
		if !slices.ContainsFunc(out, func(o string) bool { return strings.HasPrefix(p, o+"/") }) {
			out = append(out, p)
		}
	}
	return out, nil
}
