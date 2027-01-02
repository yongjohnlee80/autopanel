package backup

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
)

// packed is "restic\n" by bzip2.
const packed = "QlpoOTFBWSZTWQYSAfoAAAJBgAAQCiAcACAAMQwAxMInNLvF3JFOFCQBhIB+gA=="

// TestResticIsTheOneThatIsKnown: what is fetched or brought is unpacked only
// when its sum is right, and is there whole or not at all.
func TestResticIsTheOneThatIsKnown(t *testing.T) {
	ctx := context.Background()
	body, err := base64.StdEncoding.DecodeString(packed)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(body)
	right := hex.EncodeToString(sum[:])
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/restic" {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write(body)
	}))
	defer s.Close()
	dst := filepath.Join(t.TempDir(), "lib", "restic")
	for what, c := range map[string][2]string{"another sum": {"/restic", sums["arm64"]}, "no such file": {"/none", right}, "another machine": {"/restic", ""}} {
		if err := fetch(ctx, s.Client(), s.URL+c[0], c[1], dst); err == nil {
			t.Errorf("%s is taken", what)
		}
	}
	if left, _ := filepath.Glob(filepath.Join(filepath.Dir(dst), "*")); len(left) != 0 {
		t.Errorf("left behind: %q", left)
	}
	if err := fetch(ctx, s.Client(), s.URL+"/restic", right, dst); err != nil {
		t.Fatal(err)
	}
	if b, err := os.ReadFile(dst); err != nil || string(b) != "restic\n" {
		t.Errorf("%q, %v", b, err)
	}
	if st, err := os.Stat(dst); err != nil || st.Mode().Perm() != 0o755 {
		t.Errorf("its mode: %v, %v", st.Mode(), err)
	}
	if left, _ := filepath.Glob(filepath.Join(filepath.Dir(dst), ".restic-*")); len(left) != 0 {
		t.Errorf("left behind: %q", left)
	}

	brought := filepath.Join(t.TempDir(), "restic.bz2")
	if err := os.WriteFile(brought, body, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := Take(brought, "amd64", dst); !errors.Is(err, ErrNotRestic) {
		t.Errorf("another file that was brought: %v", err)
	}
	if err := Take(brought, "riscv64", dst); err == nil {
		t.Error("a machine there is none for")
	}
	if err := Take(brought+"x", "amd64", dst); err == nil {
		t.Error("a file that is not there")
	}
}
