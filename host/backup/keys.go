package backup

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
)

// recovery is the name that the recovery key has in the repository, where a key
// has a host's.
const recovery = "recovery"

type key struct {
	ID      string `json:"id"`
	Host    string `json:"hostName"`
	Current bool   `json:"current"`
}

func (r *Restic) keys(ctx context.Context) (out []key, err error) {
	b, err := r.do(ctx, job{args: []string{"key", "list"}, most: quick})
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(b, &out); err != nil {
		return nil, fmt.Errorf("backup: the repository's keys: %w", err)
	}
	return out, nil
}

// NewRecovery has the recovery key open the repository, and then no other
// recovery key. Ended in the middle, both do, until it is called again.
func (r *Restic) NewRecovery(ctx context.Context, secret []byte) error {
	before, err := r.keys(ctx)
	if err != nil {
		return err
	}
	if _, err := r.do(ctx, job{args: []string{"key", "add", "--host", recovery, "--user", "autopanel", "--new-password-file", in + "new"},
		with: map[string][]byte{"new": secret}, most: quick}); err != nil {
		return err
	}
	now, err := r.keys(ctx)
	if err != nil {
		return err
	}
	if !slices.ContainsFunc(now, func(k key) bool {
		return k.Host == recovery && !slices.ContainsFunc(before, func(b key) bool { return b.ID == k.ID })
	}) {
		return errors.New("backup: the new recovery key is not in the repository")
	}
	for _, k := range before {
		if k.Host == recovery && !k.Current {
			if _, err := r.do(ctx, job{args: []string{"key", "remove", k.ID}, most: quick}); err != nil {
				return fmt.Errorf("the recovery key before it still opens the repository: %w", err)
			}
		}
	}
	return nil
}
