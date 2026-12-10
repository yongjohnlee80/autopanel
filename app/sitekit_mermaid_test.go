package app

import (
	"strings"
	"testing"

	"github.com/yongjohnlee80/autodoc/core/export"
)

// TestTheStartScriptIsTheKitsOwn: the second of the kit's scripts is the
// start this repository holds, by its own integrity, and not the one
// AutoDoc's export ships for pages that allow inline styles. It starts
// Mermaid in strict security and never on load, and it keeps a diagram's
// layout and paint inside the diagram's box.
func TestTheStartScriptIsTheKitsOwn(t *testing.T) {
	scripts := kitScriptFiles()
	if len(scripts) != 2 || scripts[1].Path != "/_kit/mermaid-start.js" {
		t.Fatalf("the kit's scripts: %+v", KitScripts())
	}
	start := scripts[1]
	if start.body != mermaidStart || start.Integrity != sri(mermaidStart) {
		t.Fatalf("the start as served is not the embedded one: %s", start.Integrity)
	}
	if mermaidStart == export.MermaidStart() {
		t.Fatal("the start is AutoDoc's: on a site's page its styles are refused, and its diagrams are drawn black")
	}
	for _, must := range []string{
		`securityLevel: "strict"`,
		`startOnLoad: false`,
		`pre.style.contain = "layout paint"`,
		`drawn.then(restore, restore)`,
	} {
		if !strings.Contains(mermaidStart, must) {
			t.Errorf("the start no longer holds %q", must)
		}
	}
	// It writes no style the page's policy refuses: no style element made, no
	// style attribute set, no markup with either.
	for _, never := range []string{`createElement("style")`, `setAttribute("style"`, `<style`, `eval(`, `new Function`} {
		if strings.Contains(mermaidStart, never) {
			t.Errorf("the start holds %q", never)
		}
	}
}
