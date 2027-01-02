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

// AddRecovery has another recovery key open the repository, and answers what the
// repository calls it. Those before it still do.
func (r *Restic) AddRecovery(ctx context.Context, secret []byte) (id string, err error) {
	before, err := r.keys(ctx)
	if err != nil {
		return "", err
	}
	if _, err := r.do(ctx, job{args: []string{"key", "add", "--host", recovery, "--user", "autopanel", "--new-password-file", in + "new"},
		with: map[string][]byte{"new": secret}, most: quick}); err != nil {
		return "", err
	}
	now, err := r.keys(ctx)
	if err != nil {
		return "", err
	}
	for _, k := range now {
		if k.Host == recovery && !slices.ContainsFunc(before, func(b key) bool { return b.ID == k.ID }) {
			return k.ID, nil
		}
	}
	return "", errors.New("backup: the new recovery key is not in the repository")
}

// OnlyRecovery removes every recovery key but the one of that id.
func (r *Restic) OnlyRecovery(ctx context.Context, id string) error {
	all, err := r.keys(ctx)
	if err != nil {
		return err
	}
	if !slices.ContainsFunc(all, func(k key) bool { return k.ID == id && k.Host == recovery }) {
		return errors.New("backup: the recovery key is not in the repository: make another")
	}
	for _, k := range all {
		if k.Host == recovery && k.ID != id && !k.Current {
			if _, err := r.do(ctx, job{args: []string{"key", "remove", k.ID}, most: quick}); err != nil {
				return fmt.Errorf("a recovery key from before still opens the repository: %w", err)
			}
		}
	}
	return nil
}
