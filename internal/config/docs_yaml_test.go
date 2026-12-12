package config

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

var yamlFence = regexp.MustCompile("(?s)```ya?ml\\n(.*?)```")

// TestDocsYAMLBlocksLoad runs every ```yaml block in README.md and docs/**/*.md (```yaml and ```yml)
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
	err := filepath.WalkDir("../../docs", func(p string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() && strings.HasSuffix(p, ".md") {
			files = append(files, p)
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}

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
			name := filepath.Base(f) + "#" + fmt.Sprint(i)
			if err := yaml.Unmarshal([]byte(block), &doc); err != nil {
				// Unparseable: only acceptable when it is clearly not a
				// bulwark config (no bulwark top-level key at line start).
				for k := range top {
					if regexp.MustCompile("(?m)^" + regexp.QuoteMeta(k) + ":").MatchString(block) {
						t.Errorf("%s: block has bulwark key %q but is not valid YAML: %v", name, k, err)
						break
					}
				}
				continue
			}
			if len(doc) == 0 {
				continue // not a mapping: not a config
			}
			known, unknown := 0, 0
			for k := range doc {
				if top[k] {
					known++
				} else {
					unknown++
				}
			}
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
