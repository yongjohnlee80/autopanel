package drive

import (
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

// MaxName is the longest name, in bytes: what WebDAV and every file system
// take.
const MaxName = 255

// ValidName reports whether name may be a node's: 1 to 255 bytes of UTF-8,
// with no slash and no control character, and not "." or "..".
func ValidName(name string) bool {
	if name == "" || len(name) > MaxName || name == "." || name == ".." || !utf8.ValidString(name) {
		return false
	}
	for _, r := range name {
		if r == '/' || unicode.IsControl(r) {
			return false
		}
	}
	return true
}

// Fold is name as names are compared: two names with one fold are one name
// in a folder. It is Unicode's simple case folding, a rune at a time, and
// nothing more: two names that differ in how an accent is composed are two
// names.
func Fold(name string) string {
	var b strings.Builder
	b.Grow(len(name))
	for _, r := range name {
		b.WriteRune(foldRune(r))
	}
	return b.String()
}

// foldRune is the smallest rune that differs from r only by case.
func foldRune(r rune) rune {
	least := r
	for f := unicode.SimpleFold(r); f != r; f = unicode.SimpleFold(f) {
		if f < least {
			least = f
		}
	}
	return least
}

// Numbered is name with the number n, as a file is kept when its name was
// taken while it was uploading: before the last extension ("report (2).pdf",
// "archive.tar (2).gz"), and at the end of a name with no extension or with
// nothing before its one dot ("notes (2)", ".bashrc (2)").
//
// Decision: docs/decisions/drive.md#a-name-that-was-taken
func Numbered(name string, n int) string {
	tag := " (" + strconv.Itoa(n) + ")"
	i := strings.LastIndexByte(name, '.')
	if i <= 0 {
		return name + tag
	}
	return name[:i] + tag + name[i:]
}

// LastNumber is the highest number Numbered is tried with.
const LastNumber = 9

// FreeName is the name a new file is kept under when name may be taken: name
// itself when it is free, else the first of its numbered forms that is free
// and no longer than a name may be. ok is false when none is.
func FreeName(name string, taken func(fold string) bool) (free string, ok bool) {
	if !taken(Fold(name)) {
		return name, true
	}
	for n := 2; n <= LastNumber; n++ {
		if c := Numbered(name, n); len(c) <= MaxName && !taken(Fold(c)) {
			return c, true
		}
	}
	return "", false
}
