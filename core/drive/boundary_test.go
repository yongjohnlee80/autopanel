package drive

import (
	"go/parser"
	"go/token"
	"io/fs"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// The drive's rules name no bucket (docs/decisions/drive.md#where-contents-are-kept):
// they reach one only through storage.Store, and the protocol a bucket
// speaks is spoken in one package. These tests fail when something reaches
// past that.

// TestTheRulesImportNoSDK: neither the rules nor the format, the storage's
// interface, its suite or the storage in memory depend, even indirectly, on
// an SDK or on a bucket's client.
func TestTheRulesImportNoSDK(t *testing.T) {
	for _, pkg := range []string{".", "./format", "./storage", "./storage/memory", "./storage/conformance"} {
		out, err := exec.Command("go", "list", "-deps", pkg).CombinedOutput()
		if err != nil {
			t.Fatalf("go list -deps %s: %v\n%s", pkg, err, out)
		}
		for _, dep := range strings.Fields(string(out)) {
			if strings.Contains(dep, "/autopanel/sdk/") || strings.HasPrefix(dep, "github.com/aws/") {
				t.Errorf("%s depends on %s", pkg, dep)
			}
		}
	}
}

// TestOnePackageSpeaksToABucket: the bucket's client is imported by the
// storage's S3 implementation and by no other file of the repository.
func TestOnePackageSpeaksToABucket(t *testing.T) {
	root := filepath.Join("..", "..")
	home := filepath.Join("sdk", "s3")
	inside := 0
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if name := d.Name(); name == ".git" || name == "node_modules" || name == "testdata" {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") {
			return nil
		}
		file, err := parser.ParseFile(token.NewFileSet(), path, nil, parser.ImportsOnly)
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		for _, imp := range file.Imports {
			name, err := strconv.Unquote(imp.Path.Value)
			if err != nil || !strings.HasPrefix(name, "github.com/aws/") {
				continue
			}
			if filepath.Dir(rel) != home {
				t.Errorf("%s imports %s", rel, name)
				continue
			}
			inside++
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	// The control: the scan saw the one package that does.
	if inside == 0 {
		t.Errorf("no file of %s imports the bucket's client: the scan looked in the wrong place", home)
	}
}
