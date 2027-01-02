package services

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/yongjohnlee80/autopanel/core/backup"
	"github.com/yongjohnlee80/autopanel/core/services"
)

// volumesDir is where Podman keeps a user's named volumes, in their home.
const volumesDir = ".local/share/containers/storage/volumes"

// Copied is what of a stack a backup copies: its folder, and each named volume
// of a, by their paths from home, its user's. A volume that Podman has not made
// yet, for the service that has it never ran, is left out. What is there is not
// looked at: the user may put anything in its place.
func (h *Host) Copied(name string, a services.Applied) (home string, folders []string, err error) {
	home, folders = h.home(name), []string{"stack"}
	for _, u := range a.Units {
		if u.Kind != services.KindVolume {
			continue
		}
		f := filepath.Join(volumesDir, strings.TrimSuffix(filepath.Base(u.Path), ".volume"), "_data")
		if _, err := os.Lstat(filepath.Join(home, f)); errors.Is(err, fs.ErrNotExist) {
			continue
		} else if err != nil {
			return "", nil, err
		}
		folders = append(folders, f)
	}
	return home, folders, nil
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
