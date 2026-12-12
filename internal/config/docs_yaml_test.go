package config

import (
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

var yamlFence = regexp.MustCompile("(?s)```yaml\\n(.*?)```")

// TestDocsYAMLBlocksLoad runs every ```yaml block in README.md and docs/*.md
// that looks like a bulwark config through Load, so documentation cannot drift
// from the strict schema.
//
// Heuristic: a block is a bulwark config when it parses as a YAML mapping and
// EVERY top-level key is a top-level key of the Config struct (e.g. health,
// notifications, api). Blocks with no Config top-level key (compose files with
// "services:", docker-compose fragments, list/other YAML) are skipped. A block
// mixing both kinds of keys is ambiguous and fails the test. Blocks whose
// placeholders are not valid values on purpose can opt out with a
// "# docs-yaml: skip" first line.
func TestDocsYAMLBlocksLoad(t *testing.T) {
	top := map[string]bool{}
	ct := reflect.TypeOf(Config{})
	for i := 0; i < ct.NumField(); i++ {
		if n := yamlName(ct.Field(i)); n != "" {
			top[n] = true
		}
	}
	files := []string{"../../README.md"}
	more, err := filepath.Glob("../../docs/*.md")
	if err != nil {
		t.Fatal(err)
	}
	files = append(files, more...)

	checked := 0
	for _, f := range files {
		raw, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		for i, m := range yamlFence.FindAllStringSubmatch(string(raw), -1) {
			block := m[1]
			if strings.HasPrefix(strings.TrimSpace(block), "# docs-yaml: skip") {
				continue
			}
			var doc map[string]any
			if yaml.Unmarshal([]byte(block), &doc) != nil || len(doc) == 0 {
				continue // not a mapping (or not parseable): not a config
			}
			known, unknown := 0, 0
			for k := range doc {
				if top[k] {
					known++
				} else {
					unknown++
				}
			}
			name := filepath.Base(f) + "#" + fmt.Sprint(i)
			switch {
			case known == 0:
				continue // compose file / unrelated YAML
			case unknown > 0:
				t.Errorf("%s: block mixes bulwark config keys with other top-level keys; split it or mark it '# docs-yaml: skip'", name)
				continue
			}
			p := filepath.Join(t.TempDir(), "bulwark.yaml")
			if err := os.WriteFile(p, []byte(block), 0o600); err != nil {
				t.Fatal(err)
			}
			checked++
			t.Setenv("BULWARK_DOCS_PLACEHOLDER", "x")
			if _, err := Load(p); err != nil {
				t.Errorf("%s: documented config does not load: %v\n%s", name, err, block)
			}
		}
	}
	if checked == 0 {
		t.Fatal("no documented bulwark config blocks found; heuristic is broken")
	}
}
