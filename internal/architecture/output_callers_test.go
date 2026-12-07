package architecture

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// TestEveryManagedRunUsesOutputOpen pins the non-test callers of
// output.Open: the supervised run paths whose output the terminal mirror
// taps. A new caller is a run the mirror would miss, or show, unreviewed.
func TestEveryManagedRunUsesOutputOpen(t *testing.T) {
	root := filepath.Join("..", "..")
	const pkg = "forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/output"
	var callers []string
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if name := d.Name(); p != root && (strings.HasPrefix(name, ".") || name == "node_modules" || name == "testdata" || name == "vendor") {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(p, ".go") || strings.HasSuffix(p, "_test.go") {
			return nil
		}
		f, err := parser.ParseFile(token.NewFileSet(), p, nil, 0)
		if err != nil {
			return err
		}
		name := ""
		for _, imp := range f.Imports {
			if v, _ := strconv.Unquote(imp.Path.Value); v == pkg {
				name = path.Base(v)
				if imp.Name != nil {
					name = imp.Name.Name
				}
			}
		}
		if name == "" {
			return nil
		}
		rel, _ := filepath.Rel(root, p)
		ast.Inspect(f, func(n ast.Node) bool {
			if sel, ok := n.(*ast.SelectorExpr); ok && sel.Sel.Name == "Open" {
				if x, ok := sel.X.(*ast.Ident); ok && x.Name == name {
					callers = append(callers, filepath.ToSlash(rel))
				}
			}
			return true
		})
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	slices.Sort(callers)
	want := []string{"internal/stageexec/runner.go", "internal/workspaceprep/capture.go"}
	if !slices.Equal(callers, want) {
		t.Fatalf("output.Open callers %v, want %v", callers, want)
	}
}
