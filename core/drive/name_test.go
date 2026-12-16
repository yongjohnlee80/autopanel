package drive_test

import (
	"strings"
	"testing"

	"github.com/yongjohnlee80/autopanel/core/drive"
)

// TestWhatMayBeAName: 1 to 255 bytes of UTF-8, no slash, no control
// character, not . or ..
func TestWhatMayBeAName(t *testing.T) {
	for name, want := range map[string]bool{
		"report.pdf": true, "a": true, ".bashrc": true, "...": true, "a b": true, "ün ï cödé": true, `back\slash`: true,
		strings.Repeat("a", 255): true, strings.Repeat("a", 256): false, strings.Repeat("é", 127): true, strings.Repeat("é", 128): false,
		"": false, ".": false, "..": false, "a/b": false, "/": false, "a\x00b": false, "a\nb": false, "a\tb": false, "a\x7fb": false,
		"a\u0085b": false, "bad\xffutf8": false,
	} {
		if got := drive.ValidName(name); got != want {
			t.Errorf("ValidName(%q) = %v, want %v", name, got, want)
		}
	}
}

// TestNamesAreComparedFolded: two names that differ only by case are one
// name, whatever the script; names that differ otherwise are two.
func TestNamesAreComparedFolded(t *testing.T) {
	same := [][2]string{{"Report.PDF", "report.pdf"}, {"ÉTÉ", "été"}, {"ΣΊΣΥΦΟΣ", "σίσυφοσ"}, {"K", "K"}, {"straße", "STRAßE"}}
	for _, p := range same {
		if drive.Fold(p[0]) != drive.Fold(p[1]) {
			t.Errorf("%q and %q fold apart", p[0], p[1])
		}
	}
	apart := [][2]string{{"report.pdf", "report.pdg"}, {"é", "é"}, {"a b", "ab"}, {"straße", "strasse"}}
	for _, p := range apart {
		if drive.Fold(p[0]) == drive.Fold(p[1]) {
			t.Errorf("%q and %q fold together", p[0], p[1])
		}
	}
	if f := drive.Fold("MiXed"); drive.Fold(f) != f {
		t.Errorf("folding twice changes %q", f)
	}
}

// TestWhereTheNumberGoes: before the last extension, and at the end of a
// name with no extension or with nothing before its one dot.
func TestWhereTheNumberGoes(t *testing.T) {
	for name, want := range map[string]string{
		"report.pdf": "report (2).pdf", "archive.tar.gz": "archive.tar (2).gz", "notes": "notes (2)", ".bashrc": ".bashrc (2)",
		"a.": "a (2).", "..x.txt": "..x (2).txt", "report (2).pdf": "report (2) (2).pdf",
	} {
		if got := drive.Numbered(name, 2); got != want {
			t.Errorf("Numbered(%q, 2) = %q, want %q", name, got, want)
		}
	}
	if got := drive.Numbered("report.pdf", 9); got != "report (9).pdf" {
		t.Errorf("Numbered(report.pdf, 9) = %q", got)
	}
}

// TestTheNextFreeName: the name itself when free; else its first numbered
// form that is free, compared folded, up to (9); none when all are taken or
// the numbered name would be longer than a name may be.
func TestTheNextFreeName(t *testing.T) {
	taken := func(names ...string) func(string) bool {
		set := map[string]bool{}
		for _, n := range names {
			set[drive.Fold(n)] = true
		}
		return func(fold string) bool { return set[fold] }
	}
	for _, c := range []struct {
		name  string
		taken []string
		want  string
		ok    bool
	}{
		{"report.pdf", nil, "report.pdf", true},
		{"report.pdf", []string{"REPORT.PDF"}, "report (2).pdf", true},
		{"report.pdf", []string{"report.pdf", "Report (2).PDF"}, "report (3).pdf", true},
		{"report.pdf", []string{"report.pdf", "report (2).pdf", "report (3).pdf", "report (4).pdf", "report (5).pdf", "report (6).pdf", "report (7).pdf", "report (8).pdf"}, "report (9).pdf", true},
		{"report.pdf", []string{"report.pdf", "report (2).pdf", "report (3).pdf", "report (4).pdf", "report (5).pdf", "report (6).pdf", "report (7).pdf", "report (8).pdf", "report (9).pdf"}, "", false},
		{strings.Repeat("a", 255), []string{strings.Repeat("a", 255)}, "", false},
		{strings.Repeat("a", 251), []string{strings.Repeat("a", 251)}, strings.Repeat("a", 251) + " (2)", true},
		{strings.Repeat("a", 252), []string{strings.Repeat("a", 252)}, "", false},
	} {
		got, ok := drive.FreeName(c.name, taken(c.taken...))
		if got != c.want || ok != c.ok {
			t.Errorf("FreeName(%.20q, %d taken) = %.20q, %v; want %.20q, %v", c.name, len(c.taken), got, ok, c.want, c.ok)
		}
	}
}
