package backup

import (
	"regexp"
	"testing"
)

func TestARecoveryKeyCanBeTyped(t *testing.T) {
	a, b := NewKey(), NewKey()
	if !regexp.MustCompile(`^([0-9a-hjkmnp-tv-z]{4}-){12}[0-9a-hjkmnp-tv-z]{4}$`).MatchString(a) || a == b {
		t.Errorf("%d letters, or twice the same", len(a))
	}
	if last := LastGroup(a); last != LastGroup(a[len(a)-4:]) || last != LastGroup(" "+a[len(a)-4:]+"\n") || last == LastGroup(a[:4]+"x") {
		t.Error("its last group does not show that one has it")
	}
}
