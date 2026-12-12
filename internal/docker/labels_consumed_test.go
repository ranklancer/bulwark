package docker

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

// labelShape matches a complete bulwark.* label key (not a bare prefix and
// not a file name such as "bulwark.yaml").
var labelShape = regexp.MustCompile(`^bulwark\.[a-z][a-z0-9-]*(\.[a-z][a-z0-9-]*)+$`)

// TestParseLabels_AcceptsEveryLabelUsedInCode walks every non-test Go file in
// the repo and asserts that each "bulwark.<a>.<b>" string literal (a label some
// consumer reads) is accepted by ParseLabels, so a consumer can never again be
// shipped with a label that the strict parser reports as unknown.
func TestParseLabels_AcceptsEveryLabelUsedInCode(t *testing.T) {
	root := filepath.Join("..", "..")
	found := map[string]string{}
	fset := token.NewFileSet()
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if n := d.Name(); n == ".git" || n == "vendor" || n == "node_modules" {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		src, rerr := os.ReadFile(path)
		if rerr != nil {
			return rerr
		}
		f, perr := parser.ParseFile(fset, path, src, 0)
		if perr != nil {
			return perr
		}
		ast.Inspect(f, func(n ast.Node) bool {
			bl, ok := n.(*ast.BasicLit)
			if !ok || bl.Kind != token.STRING {
				return true
			}
			s, uerr := strconv.Unquote(bl.Value)
			if uerr == nil && labelShape.MatchString(s) {
				found[s] = path
			}
			return true
		})
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(found) < 6 {
		t.Fatalf("scan found only %d labels (%v); walker is broken", len(found), found)
	}
	for label, file := range found {
		if p := ParseLabels(map[string]string{label: "x"}); hasUnknown(p.Problems, label) {
			t.Errorf("label %q used in %s is rejected as unknown by ParseLabels: %v", label, file, p.Problems)
		}
	}
}

func hasUnknown(problems []string, label string) bool {
	for _, p := range problems {
		if strings.Contains(p, label) && strings.Contains(p, "not a recognized label") {
			return true
		}
	}
	return false
}

// A health timeout label outside 1s..1h is a Problem (it would stall the
// sequential scan loop or be meaningless).
func TestParseLabels_HealthTimeoutBounds(t *testing.T) {
	for v, ok := range map[string]bool{"300s": true, "1s": true, "1h": true, "500ms": false, "61m": false, "100h": false, "0s": false, "soon": false} {
		o := ParseLabels(map[string]string{"bulwark.health.timeout": v})
		if (len(o.Problems) == 0) != ok {
			t.Errorf("timeout %q: problems=%v, want ok=%v", v, o.Problems, ok)
		}
	}
}
