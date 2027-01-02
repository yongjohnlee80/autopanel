package app

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/yongjohnlee80/autopanel/core/backup"
	coredrive "github.com/yongjohnlee80/autopanel/core/drive"
	hostbackup "github.com/yongjohnlee80/autopanel/host/backup"
	"github.com/yongjohnlee80/autopanel/internal/keyslot"
	"github.com/yongjohnlee80/autopanel/store"
)

// typist answers each question by its words, and keeps what was said.
type typist struct {
	t       *testing.T
	answers map[string][]string // by a part of the question, in turn
	said    strings.Builder
}

func (a *typist) Say(f string, args ...any) { fmt.Fprintf(&a.said, f+"\n", args...) }
func (a *typist) Ask(q string) (string, error) {
	for part, rest := range a.answers {
		if strings.Contains(q, part) && len(rest) > 0 {
			a.answers[part] = rest[1:]
			if rest[0] == "the key's" {
				s := a.said.String()
				i := strings.Index(s, "    ") // the key's line is the one set in
				return strings.TrimSpace(strings.SplitN(s[i:], "\n", 2)[0])[60:], nil
			}
			return rest[0], nil
		}
	}
	return "", errNoAnswer
}
func (a *typist) Hidden(q string) (string, error) {
	if !strings.Contains(q, "not shown") {
		a.t.Errorf("%q is hidden, and doesn't say so", q)
	}
	return a.Ask(q)
}

// aRepo is a place as restic finds it.
type aRepo struct {
	there bool
	err   error
	key   string // the recovery key
	calls int
}

func (r *aRepo) Make(context.Context) (bool, error) {
	r.calls++
	if r.err != nil {
		return false, r.err
	}
	made := !r.there
	r.there = true
	return made, nil
}
func (r *aRepo) NewRecovery(_ context.Context, s []byte) error { r.key = string(s); return nil }

func newSetUp(t *testing.T, answers map[string][]string) (backupSetUp, *typist, *aRepo) {
	t.Helper()
	ctx := context.Background()
	st, err := store.Open(ctx, store.Config{Path: filepath.Join(t.TempDir(), "autopanel.db")})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	vault := &keyslot.Vault{}
	mk, err := keyslot.NewMasterKey()
	if err == nil {
		err = vault.Unlock(mk)
	}
	if err != nil {
		t.Fatal(err)
	}
	a, r := &typist{t: t, answers: answers}, &aRepo{}
	return backupSetUp{set: backupSettings{st: st, vault: vault}, ask: a, now: func() time.Time { return time.Unix(50, 0) },
		fetch: func(context.Context) error { return nil }, repo: func(hostbackup.Place) repository { return r },
		drive: func(context.Context) (coredrive.Bucket, bool, error) {
			return coredrive.Bucket{Endpoint: "https://S3.example.com:443", Name: "files"}, true, nil
		}}, a, r
}

// TestBackupsAreSetAtATerminal: a place once somebody can open it, its
// credential sealed, and nothing of either secret kept where it can be read.
func TestBackupsAreSetAtATerminal(t *testing.T) {
	ctx := context.Background()
	s, a, r := newSetUp(t, map[string][]string{"1 or 2": {"x", "1", "1", "1"}, "Its address": {"http://s3.example.com", "https://s3.example.com", "https://s3.example.com/"},
		"bucket's name": {"copies", "files", "copies"}, "A folder in it": {"", "", "host-a"}, "region": {"", "", "eu-1"}, "key's id": {"AK", "AK", "AK"}, "The secret": {"sec", "sec", "sec"},
		"last four": {"nope", "the key's"}})
	if err := s.run(ctx); err != nil {
		t.Fatalf("%v\n%s", err, &a.said)
	}
	if got, err := s.set.Place(ctx); err != nil || got != "s3:https://s3.example.com/copies/host-a" {
		t.Errorf("the place: %q, %v", got, err)
	}
	if said := a.said.String(); !strings.Contains(said, "https:// and its host") || !strings.Contains(said, "the drive keeps its files") || !strings.Contains(said, "not its last four") || strings.Contains(said, "sec\n") {
		t.Errorf("it said\n%s", said)
	}
	key, remote, err := s.set.secrets(ctx)
	if err != nil || remote != (hostbackup.Remote{KeyID: "AK", Secret: "sec"}) || len(key) != 64 || string(key) == r.key {
		t.Errorf("%d letters, %+v, %v", len(key), remote, err)
	}
	rec, err := s.set.Recovery(ctx)
	if err != nil || rec.Confirmed != 50 || rec.Last != backup.LastGroup(r.key) || s.set.Able(ctx) != nil {
		t.Errorf("%+v, %v, %v", rec, err, s.set.Able(ctx))
	}

	if taken, err := s.set.holds(ctx, coredrive.Bucket{Endpoint: "https://s3.example.com", Name: "copies"}); err != nil || !taken {
		t.Errorf("the drive may use the backups' bucket: %v, %v", taken, err)
	}
	if taken, err := s.set.holds(ctx, coredrive.Bucket{Endpoint: "https://s3.example.com", Name: "files"}); err != nil || taken {
		t.Errorf("the drive may not use its own: %v, %v", taken, err)
	}

	// Once more, to the same place: its copies stay, and the keys with them.
	before := r.key
	a.answers = map[string][]string{"1 or 2": {"1"}, "Its address": {"https://s3.example.com"}, "bucket's name": {"copies"}, "A folder in it": {"host-a"}, "region": {""}, "key's id": {"AK2"}, "The secret": {"new"}}
	a.said.Reset()
	if err := s.run(ctx); err != nil {
		t.Fatal(err)
	}
	again, remote, err := s.set.secrets(ctx)
	if err != nil || string(again) != string(key) || remote.Secret != "new" || r.key != before || !strings.Contains(a.said.String(), "already. They stay") {
		t.Errorf("set again: %+v, %v\n%s", remote, err, &a.said)
	}
}

// TestNoPlaceIsSetThatCannotBeUsed, nor one that nobody can open later.
func TestNoPlaceIsSetThatCannotBeUsed(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	mine, open, file := filepath.Join(dir, "mine"), filepath.Join(dir, "open"), filepath.Join(dir, "file")
	if err := errors.Join(os.Mkdir(mine, 0o700), os.Mkdir(open, 0o700), os.Chmod(open, 0o777), os.WriteFile(file, nil, 0o600)); err != nil {
		t.Fatal(err)
	}
	s, a, _ := newSetUp(t, map[string][]string{"1 or 2": {"2", "2", "2", "2", "2"}, "The folder": {"backups", dir + "/none", open, file, mine}, "last four": {"a", "b", "c"}})
	if err := s.run(ctx); err != nil {
		t.Fatalf("%v\n%s", err, &a.said)
	}
	for _, w := range []string{"an absolute path", "is not there", "can be written by others", "is no folder", "It is not confirmed"} {
		if !strings.Contains(a.said.String(), w) {
			t.Errorf("it did not say %q:\n%s", w, &a.said)
		}
	}
	if got, _ := s.set.Place(ctx); got != mine {
		t.Errorf("the place is %q", got)
	}
	if r, _ := s.set.Recovery(ctx); r.Confirmed != 0 || r.Made != 50 {
		t.Errorf("a key that nobody showed: %+v", r)
	}

	for what, spoil := range map[string]func(*backupSetUp, *aRepo){
		"another's copies":   func(_ *backupSetUp, r *aRepo) { r.err = hostbackup.ErrKey },
		"no answer from it":  func(_ *backupSetUp, r *aRepo) { r.err = errors.New("no") },
		"no restic":          func(s *backupSetUp, _ *aRepo) { s.fetch = func(context.Context) error { return errors.New("no") } },
		"a terminal's end":   func(s *backupSetUp, _ *aRepo) { s.ask = &typist{t: t} },
		"a vault that locks": func(s *backupSetUp, _ *aRepo) { s.set.vault = &keyslot.Vault{} },
	} {
		s, _, r := newSetUp(t, map[string][]string{"1 or 2": {"2"}, "The folder": {mine}})
		spoil(&s, r)
		if err := s.run(ctx); err == nil {
			t.Errorf("%s: it is set", what)
		}
		if got, _ := s.set.Place(ctx); got != "" || !errors.Is(s.set.Able(ctx), backup.ErrNoPlace) {
			t.Errorf("%s: the place is %q", what, got)
		}
	}
	for _, args := range [][]string{{"--backups"}, {"--backups", "set", "x"}, {"--backups", "set", "--restic"}} {
		if code := backups(args, &strings.Builder{}); code != 2 {
			t.Errorf("%q: %d", args, code)
		}
	}
}
