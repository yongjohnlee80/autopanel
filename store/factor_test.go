package store

import (
	"context"
	"errors"
	"testing"

	"github.com/yongjohnlee80/autopanel/internal/auth"
	"github.com/yongjohnlee80/autopanel/internal/keyslot"
)

// TestASecondFactorIsOfOneGeneration: each write that follows a look at the
// factor names the generation that was looked at, and writes nothing at all
// when the factor has another by then; each of the three changes raises it; and
// an enrolment takes the seed whose code was verified, or none.
func TestASecondFactorIsOfOneGeneration(t *testing.T) {
	for engine, s := range engines(t) {
		t.Run(engine, func(t *testing.T) {
			ctx, v, us := context.Background(), unlocked(t), s.Users()
			ana := people(t, s, "ana")[0]
			factor, pending := auth.FactorSecrets(ana.ID)
			begin := func(seed string) {
				t.Helper()
				if err := s.PutUserSecret(ctx, v, ana.ID, pending, []byte(seed)); err != nil {
					t.Fatal(err)
				}
			}
			confirm := func(gen int64, by, seed string, codes ...string) (bool, error) {
				var hashes [][]byte
				for _, c := range codes {
					hashes = append(hashes, []byte(c))
				}
				return us.ConfirmTOTP(ctx, v, ana.ID, gen, by, 7, []byte(seed), hashes)
			}
			// is holds the user's factor and its seed to what they should be.
			is := func(when string, on bool, by string, gen int64, seed string) {
				t.Helper()
				u, err := us.UserByID(ctx, ana.ID)
				if err != nil || u.TOTP != on || u.TOTPBy != by || u.TOTPGen != gen {
					t.Fatalf("%s: %+v, %v; want on %v, by %q, generation %d", when, u, err, on, by, gen)
				}
				kept, err := s.Secret(ctx, v, factor)
				if string(kept) != seed || (seed == "") != errors.Is(err, ErrNoSecret) {
					t.Fatalf("%s: the seed is %q, %v; want %q", when, kept, err, seed)
				}
			}
			no := func(what string, ok bool, err error) {
				t.Helper()
				if ok || err != nil {
					t.Fatalf("%s: %v, %v; want that nothing was written", what, ok, err)
				}
			}
			yes := func(what string, ok bool, err error) {
				t.Helper()
				if !ok || err != nil {
					t.Fatalf("%s: %v, %v", what, ok, err)
				}
			}

			ok, err := confirm(0, auth.TOTPTerminal, "one")
			no("confirming with none begun", ok, err)
			ok, err = us.AttestTOTP(ctx, ana.ID, 0)
			no("vouching for none", ok, err)
			is("at first", false, "", 0, "")

			begin("one")
			begin("two") // somewhere else, before the first was confirmed
			ok, err = confirm(0, auth.TOTPTerminal, "one", "a")
			no("confirming an enrolment that another replaced", ok, err)
			is("after it", false, "", 0, "")
			if n := count(t, s, "recovery_code"); n != 0 {
				t.Fatalf("%d recovery codes of an enrolment that was refused", n)
			}
			if _, err := us.ConfirmTOTP(ctx, &keyslot.Vault{}, ana.ID, 0, auth.TOTPApp, 7, []byte("two"), nil); !errors.Is(err, keyslot.ErrLocked) {
				t.Fatalf("confirming with the vault locked: %v", err)
			}
			ok, err = confirm(0, auth.TOTPApp, "two", "a", "b")
			yes("confirming the one that stands", ok, err)
			is("enrolled", true, auth.TOTPApp, 1, "two")
			if _, err := s.Secret(ctx, v, pending); !errors.Is(err, ErrNoSecret) {
				t.Fatalf("the enrolment begun is kept after it was confirmed: %v", err)
			}
			if n := count(t, s, "recovery_code"); n != 2 {
				t.Fatalf("%d recovery codes, want 2", n)
			}
			begin("three")
			ok, err = confirm(1, auth.TOTPTerminal, "three")
			no("enrolling over a factor", ok, err)

			ok, err = us.SpendStep(ctx, ana.ID, 1, 7)
			no("the step that confirmed it", ok, err)
			ok, err = us.SpendStep(ctx, ana.ID, 0, 100)
			no("a step of another generation", ok, err)
			ok, err = us.SpendStep(ctx, ana.ID, 1, 100)
			yes("a step", ok, err)
			ok, err = us.SpendStep(ctx, ana.ID, 1, 100)
			no("the same step", ok, err)

			ok, err = us.AttestTOTP(ctx, ana.ID, 0)
			no("vouching for the one before", ok, err)
			ok, err = us.AttestTOTP(ctx, ana.ID, 1)
			yes("vouching", ok, err)
			is("vouched for", true, auth.TOTPTerminal, 2, "two")
			ok, err = us.SpendStep(ctx, ana.ID, 2, 100)
			no("a step spent before the vouching", ok, err)

			ok, err = us.DropTOTP(ctx, ana.ID, 1)
			no("dropping the one before", ok, err)
			is("still", true, auth.TOTPTerminal, 2, "two")
			ok, err = us.DropTOTP(ctx, ana.ID, 2)
			yes("dropping", ok, err)
			is("dropped", false, "", 3, "")
			if n := count(t, s, "recovery_code"); n != 0 {
				t.Fatalf("%d recovery codes outlived their factor", n)
			}
			if _, err := us.DropTOTP(ctx, 999999, 0); !errors.Is(err, auth.ErrNoUser) {
				t.Fatalf("dropping nobody's: %v", err)
			}

			// What a session signed in with is kept with it.
			sess := auth.Session{UserID: ana.ID, Host: auth.HostAdmin, CreatedAt: 1, SeenAt: 1, TOTPGen: 7, FreshAt: 5, FreshGen: 6}
			sess.IDHash[0], sess.CSRFKey[0] = 1, 1
			if err := s.Sessions().PutSession(ctx, sess, 3, func(auth.Session) bool { return false }); err != nil {
				t.Fatal(err)
			}
			if got, err := s.Sessions().Session(ctx, sess.IDHash); err != nil || got != sess {
				t.Fatalf("the session read back: %+v, %v", got, err)
			}

			// A code is marked on its own session, and only while the session
			// and the user are both of the generation that was verified.
			now, err := us.UserByID(ctx, ana.ID)
			if err != nil {
				t.Fatal(err)
			}
			of := func(n byte, gen int64) [32]byte {
				x := auth.Session{UserID: ana.ID, Host: auth.HostAdmin, CreatedAt: 1, SeenAt: 1, TOTPGen: gen}
				x.IDHash[0], x.CSRFKey[0] = n, n
				if err := s.Sessions().PutSession(ctx, x, 9, func(auth.Session) bool { return false }); err != nil {
					t.Fatal(err)
				}
				return x.IDHash
			}
			fresh := func(h [32]byte, at, gen int64) {
				t.Helper()
				if got, err := s.Sessions().Session(ctx, h); err != nil || got.FreshAt != at || got.FreshGen != gen {
					t.Fatalf("its code was given at %d, of generation %d, %v; want %d and %d", got.FreshAt, got.FreshGen, err, at, gen)
				}
			}
			mark := func(h [32]byte, gen, at int64) (bool, error) { return s.Sessions().MarkFresh(ctx, h, gen, at) }
			mine, other, older, none := of(2, now.TOTPGen), of(3, now.TOTPGen), of(4, now.TOTPGen-1), of(5, 0)
			ok, err = mark(mine, now.TOTPGen, 100)
			yes("marking", ok, err)
			fresh(mine, 100, now.TOTPGen)
			fresh(other, 0, 0)
			ok, err = mark(older, now.TOTPGen, 100)
			no("a session of the factor before", ok, err)
			ok, err = mark(older, now.TOTPGen-1, 100)
			no("the same, by a code of its own factor", ok, err)
			ok, err = mark(none, 0, 100)
			no("a session with no factor", ok, err)
			ok, err = mark([32]byte{9}, now.TOTPGen, 100)
			no("a session that isn't there", ok, err)
			bare, err := us.AddUser(ctx, "bare", auth.RoleOperator, nil, "v", false)
			if err != nil || bare.TOTPGen != 0 {
				t.Fatalf("a user with no factor: %+v, %v", bare, err)
			}
			b := auth.Session{UserID: bare.ID, Host: auth.HostAdmin, CreatedAt: 1, SeenAt: 1}
			b.IDHash[0], b.CSRFKey[0] = 6, 6
			if err := s.Sessions().PutSession(ctx, b, 9, func(auth.Session) bool { return false }); err != nil {
				t.Fatal(err)
			}
			ok, err = mark(b.IDHash, 0, 100)
			no("a session of a user with no factor", ok, err)
			for _, h := range [][32]byte{older, none, b.IDHash} {
				fresh(h, 0, 0)
			}
		})
	}
}
