package drive_test

import (
	"bytes"
	"testing"
	"time"

	"github.com/yongjohnlee80/autopanel/core/drive"
	"github.com/yongjohnlee80/autopanel/internal/auth"
)

// read asks for a file as a member, in that member's session.
func (r *rig) read(as string, file, content int64) (drive.Source, error) {
	return r.d.Read(r.ctx, r.who(as), drive.Credential{Session: r.session(as)}, file, content)
}

// TestWhoMayReadAFile: the owner and whoever it is shared with, by itself or
// by a folder above it; everyone else is told what they would be told of a
// file that is not there, an administrator too.
func TestWhoMayReadAFile(t *testing.T) {
	each(t, drive.DefaultLimits(), func(t *testing.T, r *rig) {
		folder := r.mkdir("ann", 0, "papers")
		f := r.put("ann", folder, "report.pdf", 70)
		r.share("ann", folder, "bob", "read")
		r.share("ann", f.ID, "cat", "write")
		r.who("dan")
		r.admin("adm")
		for _, as := range []string{"ann", "bob", "cat"} {
			got, err := r.read(as, f.ID, 0)
			if err != nil {
				t.Fatalf("%s: %v", as, err)
			}
			c, ok := r.content(got.Content)
			if !ok || c.State != drive.Whole || got.File != f.ID || got.Name != "report.pdf" || got.Size != 70 || got.Object != c.Object || got.Object == "" ||
				got.Chunk != c.Chunk || got.Format != drive.Format || got.KeyGen != 1 || !bytes.Equal(got.Key, key(7)) {
				t.Errorf("%s is told %+v of the content %+v", as, got, c)
			}
		}
		for _, as := range []string{"dan", "adm"} {
			_, hidden := r.read(as, f.ID, 0)
			_, none := r.read(as, 1<<40, 0)
			r.is(hidden, drive.ErrNotFound)
			if hidden.Error() != none.Error() {
				t.Errorf("%s: a hidden file %q, none %q", as, hidden, none)
			}
		}
		_, err := r.read("ann", folder, 0)
		r.is(err, drive.ErrNotFound) // a folder has no bytes
	})
}

// TestADownloadIsAskedAgain: the question that is asked while the bytes move
// is refused once the right, the member, the session or the content is gone.
// Before each, the same question is answered.
func TestADownloadIsAskedAgain(t *testing.T) {
	for name, c := range map[string]struct {
		change func(r *rig, folder, file int64)
		want   error
	}{
		"the share ended": {func(r *rig, folder, _ int64) { r.share("ann", folder, "bob", "none") }, drive.ErrNotFound},
		"the content replaced": {func(r *rig, folder, _ int64) {
			r.must2(r.commit(r.sent("ann", drive.Upload{Folder: folder, Name: "f", Replace: true, Size: 9})))
		}, drive.ErrNotFound},
		"in the trash":           {func(r *rig, _, file int64) { r.must(r.d.Trash(r.ctx, r.who("ann"), file)) }, drive.ErrNotFound},
		"moved out of the reach": {func(r *rig, _, file int64) { r.must2(r.d.Move(r.ctx, r.who("ann"), file, 0)) }, drive.ErrNotFound},
		"the member disabled":    {func(r *rig, _, _ int64) { r.disable("bob", true) }, drive.ErrNotMember},
		"signed out":             {func(r *rig, _, _ int64) { r.signOut("bob") }, drive.ErrNotMember},
	} {
		t.Run(name, func(t *testing.T) {
			each(t, drive.DefaultLimits(), func(t *testing.T, r *rig) {
				folder := r.mkdir("ann", 0, "shared")
				f := r.put("ann", folder, "f", 5)
				r.share("ann", folder, "bob", "read")
				who, session := r.who("bob"), r.session("bob")
				first, err := r.d.Read(r.ctx, who, drive.Credential{Session: session}, f.ID, 0)
				r.must(err)
				if _, err := r.d.Read(r.ctx, who, drive.Credential{Session: session}, f.ID, first.Content); err != nil {
					t.Fatalf("asked again with nothing changed: %v", err)
				}
				c.change(r, folder, f.ID)
				_, err = r.d.Read(r.ctx, who, drive.Credential{Session: session}, f.ID, first.Content)
				r.is(err, c.want)
			})
		})
	}
}

// TestAReadNeedsALiveSession: the session is the member's own, of the
// application host, and not over.
func TestAReadNeedsALiveSession(t *testing.T) {
	each(t, drive.DefaultLimits(), func(t *testing.T, r *rig) {
		f := r.put("ann", 0, "f", 5)
		who, session := r.who("ann"), r.session("ann")
		r.must2(r.d.Read(r.ctx, who, drive.Credential{Session: session}, f.ID, 0))
		for name, s := range map[string][]byte{"none": nil, "unknown": hashOf("no such cookie"), "another member's": r.session("bob"),
			"the admin host's": r.sessionOn("ann", "an admin cookie", auth.HostAdmin)} {
			if _, err := r.d.Read(r.ctx, who, drive.Credential{Session: s}, f.ID, 0); err == nil {
				t.Errorf("a session that is %s reads", name)
			}
		}
		r.pass(31 * time.Minute)
		_, err := r.d.Read(r.ctx, who, drive.Credential{Session: session}, f.ID, 0)
		r.is(err, drive.ErrNotMember)
	})
}

// TestTheOwnerOfATrashedFileIsToldSo: and nobody else is.
func TestTheOwnerOfATrashedFileIsToldSo(t *testing.T) {
	each(t, drive.DefaultLimits(), func(t *testing.T, r *rig) {
		f := r.put("ann", 0, "f", 5)
		r.share("ann", f.ID, "bob", "read")
		r.must(r.d.Trash(r.ctx, r.who("ann"), f.ID))
		_, err := r.read("ann", f.ID, 0)
		r.is(err, drive.ErrTrashed)
		_, err = r.read("bob", f.ID, 0)
		r.is(err, drive.ErrNotFound)
	})
}
