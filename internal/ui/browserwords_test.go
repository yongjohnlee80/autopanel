package ui

import (
	"bytes"
	"encoding/json"
	"encoding/xml"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
)

// TestTheBrowsersWordsForTheChecks: the admin host's pages say each of the
// host's checks as the panel does, in every language. Their words are a file
// made from the panel's catalogs; this test makes it again and compares.
// AUTOPANEL_WRITE_CHECKS=1 writes it.
func TestTheBrowsersWordsForTheChecks(t *testing.T) {
	str := func(s string) string {
		var b bytes.Buffer
		e := json.NewEncoder(&b)
		e.SetEscapeHTML(false)
		if err := e.Encode(s); err != nil {
			t.Fatal(err)
		}
		return strings.TrimSpace(b.String())
	}
	out := "// The words of the host's checks, from the panel's own catalogs (internal/ui/qml/i18n). Made by\n" +
		"// AUTOPANEL_WRITE_CHECKS=1 go test ./internal/ui -run TestTheBrowsersWordsForTheChecks, which holds the two alike.\n" +
		"export default {\n"
	for _, l := range [][2]string{{"en", "en"}, {"es", "es"}, {"ko", "ko_KR"}, {"ja", "ja_JP"}, {"pt-BR", "pt_BR"}, {"zh-CN", "zh_CN"}} {
		raw, err := qmlFiles.ReadFile("qml/i18n/autopanel_" + l[1] + ".xml")
		if err != nil {
			t.Fatal(err)
		}
		words := map[string]string{}
		for d := xml.NewDecoder(bytes.NewReader(raw)); ; {
			tok, err := d.Token()
			if err != nil {
				break
			}
			start, ok := tok.(xml.StartElement)
			if !ok || start.Name.Local != "message" {
				continue
			}
			var m struct {
				ID          string `xml:"id,attr"`
				Translation string `xml:"translation"`
			}
			if err := d.DecodeElement(&m, &start); err != nil {
				t.Fatal(err)
			}
			for from, to := range map[string]string{"autopanel.value.check.": "check.", "autopanel.notice.check.": "advice."} {
				if id, is := strings.CutPrefix(m.ID, from); is && id != "alert" && id != "notice" {
					words[to+id] = strings.ReplaceAll(m.Translation, "%1", "{detail}")
				}
			}
		}
		if len(words) < 60 {
			t.Fatalf("%s: %d words of checks were read", l[1], len(words))
		}
		keys := make([]string, 0, len(words))
		for k := range words {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		out += "  " + str(l[0]) + ": {\n"
		for _, k := range keys {
			out += "    " + str(k) + ": " + str(words[k]) + ",\n"
		}
		out += "  },\n"
	}
	out += "};\n"
	path := filepath.Join("..", "..", "apps", "src", "admin", "words", "checks.js")
	if os.Getenv("AUTOPANEL_WRITE_CHECKS") != "" {
		if err := os.WriteFile(path, []byte(out), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	have, err := os.ReadFile(path)
	if err != nil || string(have) != out {
		t.Fatalf("%s is not the panel's words (%v): make it again, as its head says", path, err)
	}
}
