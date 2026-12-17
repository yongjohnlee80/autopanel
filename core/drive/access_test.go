package drive_test

import (
	"testing"

	"github.com/yongjohnlee80/autopanel/core/drive"
)

// The members of the access table's tests.
const (
	owner  = int64(1)
	reader = int64(2) // holds a read share
	writer = int64(3) // holds a write share
	other  = int64(4) // a member with no share
	nobody = int64(0) // not signed in, disabled, or a token
)

func folder(id, parent int64) drive.Node {
	return drive.Node{ID: id, Owner: owner, Parent: parent, Kind: drive.KindFolder, Name: "f"}
}

func file(id, parent int64) drive.Node {
	return drive.Node{ID: id, Owner: owner, Parent: parent, Kind: drive.KindFile, Name: "x"}
}

// The tree of the tests, in the owner's drive:
//
//	10 private/           no share
//	  11 private/x
//	20 team/              shared: reader to read, writer to change
//	  21 team/x
//	  22 team/sub/
//	    23 team/sub/x
//	30 solo               a file shared itself: reader to read, writer to change
//	40 both/              shared with reader to read ...
//	  41 both/in/         ... and with reader to change: the wider right wins under it
//	    42 both/in/x
//	50 bin/               in the trash, shared with reader and writer
//	  51 bin/x
var (
	teamShares = map[int64]map[int64]bool{reader: {20: false}, writer: {20: true}}
	soloShares = map[int64]map[int64]bool{reader: {30: false}, writer: {30: true}}
	bothShares = map[int64]map[int64]bool{reader: {40: false, 41: true}}
	binShares  = map[int64]map[int64]bool{reader: {50: false}, writer: {50: true}}
)

func place(who int64, shares map[int64]map[int64]bool, chain ...drive.Node) drive.Place {
	p := drive.Place{Owner: owner, Chain: chain}
	if who != owner {
		p.Shared = shares[who]
	}
	return p
}

// TestTheAccessTable: every principal against every action, on a node, under
// a shared folder, on the node that was shared itself, where two shares
// meet, at the root and in the trash.
func TestTheAccessTable(t *testing.T) {
	binned := folder(50, 0)
	binned.Trashed = 99
	places := []struct {
		name   string
		shares map[int64]map[int64]bool
		chain  []drive.Node
		// what each of reader and writer may do there, by action; the owner
		// may do everything, the others nothing
		reader, writer string
	}{
		{"the root", nil, nil, "", ""},
		{"a private folder", nil, []drive.Node{folder(10, 0)}, "", ""},
		{"a file in a private folder", nil, []drive.Node{folder(10, 0), file(11, 10)}, "", ""},
		{"the shared folder itself", teamShares, []drive.Node{folder(20, 0)}, "read", "read add"},
		{"a file under the shared folder", teamShares, []drive.Node{folder(20, 0), file(21, 20)}, "read", "read add rename move"},
		{"a folder under the shared folder", teamShares, []drive.Node{folder(20, 0), folder(22, 20)}, "read", "read add rename move"},
		{"a file two folders under it", teamShares, []drive.Node{folder(20, 0), folder(22, 20), file(23, 22)}, "read", "read add rename move"},
		{"a file shared itself", soloShares, []drive.Node{file(30, 0)}, "read", "read add"},
		{"a folder shared to read", bothShares, []drive.Node{folder(40, 0)}, "read", ""},
		{"a folder under it shared to change", bothShares, []drive.Node{folder(40, 0), folder(41, 40)}, "read add", ""},
		{"a file where both shares reach", bothShares, []drive.Node{folder(40, 0), folder(41, 40), file(42, 41)}, "read add rename move", ""},
		{"a shared folder in the trash", binShares, []drive.Node{binned}, "", ""},
		{"a file under a folder in the trash", binShares, []drive.Node{binned, file(51, 50)}, "", ""},
	}
	acts := []string{drive.ActRead, drive.ActAdd, drive.ActRename, drive.ActMove, drive.ActOwn, "no such act", ""}
	allowed := func(list, act string) bool {
		for _, a := range []string{drive.ActRead, drive.ActAdd, drive.ActRename, drive.ActMove, drive.ActOwn} {
			if a == act && contains(list, a) {
				return true
			}
		}
		return false
	}
	for _, p := range places {
		for _, act := range acts {
			for who, want := range map[int64]bool{
				owner:  allowed("read add rename move own", act),
				reader: allowed(p.reader, act),
				writer: allowed(p.writer, act),
				other:  false,
				nobody: false,
			} {
				if got := drive.May(who, act, place(who, p.shares, p.chain...)); got != want {
					t.Errorf("%s: May(member %d, %q) = %v, want %v", p.name, who, act, got, want)
				}
			}
		}
	}
	// A place in no one's drive is nobody's.
	if drive.May(owner, drive.ActRead, drive.Place{}) {
		t.Error("a place with no owner was read")
	}
}

func contains(list, word string) bool {
	for _, w := range splitWords(list) {
		if w == word {
			return true
		}
	}
	return false
}

func splitWords(s string) []string {
	var out []string
	word := ""
	for _, r := range s + " " {
		if r == ' ' {
			if word != "" {
				out = append(out, word)
			}
			word = ""
			continue
		}
		word += string(r)
	}
	return out
}

// TestWhereANodeMayMove: its owner anywhere in the drive; a writer only
// within a folder they were given to change, never out of it and never the
// folder itself; a reader nowhere; nobody into another member's drive.
func TestWhereANodeMayMove(t *testing.T) {
	root := func(who int64) drive.Place { return place(who, nil) }
	team := func(who int64) drive.Place { return place(who, teamShares, folder(20, 0)) }
	sub := func(who int64) drive.Place { return place(who, teamShares, folder(20, 0), folder(22, 20)) }
	inTeam := func(who int64) drive.Place { return place(who, teamShares, folder(20, 0), file(21, 20)) }
	inSub := func(who int64) drive.Place {
		return place(who, teamShares, folder(20, 0), folder(22, 20), file(23, 22))
	}
	private := func(who int64) drive.Place { return place(who, nil, folder(10, 0)) }
	// a second folder shared with the writer to change, beside the first
	twoShares := map[int64]map[int64]bool{writer: {20: true, 60: true}}
	second := func(who int64) drive.Place { return place(who, twoShares, folder(60, 0)) }
	inTeamTwo := func(who int64) drive.Place { return place(who, twoShares, folder(20, 0), file(21, 20)) }
	elsewhere := drive.Place{Owner: other, Chain: []drive.Node{{ID: 70, Owner: other, Kind: drive.KindFolder}}}
	// the same folder of another member's, shared with the owner to change:
	// they may add a file there, and still move none of their own into it
	shared := elsewhere
	shared.Shared = map[int64]bool{70: true}
	if !drive.May(owner, drive.ActAdd, shared) { // the control: only its being another drive refuses the move
		t.Fatal("a writer may not add to the folder shared with them")
	}

	for _, c := range []struct {
		name     string
		who      int64
		from, to drive.Place
		want     bool
	}{
		{"the owner, into a folder", owner, inTeam(owner), private(owner), true},
		{"the owner, to the root", owner, inSub(owner), root(owner), true},
		{"the owner, a shared folder itself", owner, team(owner), private(owner), true},
		{"the owner, into another member's drive", owner, inTeam(owner), elsewhere, false},
		{"the owner, into a folder another member shared with them", owner, inTeam(owner), shared, false},
		{"a writer, deeper within the folder given", writer, inTeam(writer), sub(writer), true},
		{"a writer, up within the folder given", writer, inSub(writer), team(writer), true},
		{"a writer, out to the root", writer, inTeam(writer), root(writer), false},
		{"a writer, out to a private folder", writer, inTeam(writer), private(writer), false},
		{"a writer, into another folder they were given", writer, inTeamTwo(writer), second(writer), false},
		{"a writer, the folder given itself", writer, team(writer), sub(writer), false},
		{"a reader, within the folder", reader, inTeam(reader), sub(reader), false},
		{"another member", other, inTeam(other), sub(other), false},
		{"nobody", nobody, inTeam(nobody), sub(nobody), false},
	} {
		if got := drive.MayMove(c.who, c.from, c.to); got != c.want {
			t.Errorf("%s: MayMove = %v, want %v", c.name, got, c.want)
		}
	}
}
