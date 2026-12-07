package architecture

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestWebAPIEncodesThroughTheContract: internal/webapi never calls
// webproto.Encode itself. Every observation reply goes through
// EncodeObservation, every session or config reply through
// EncodeSessionReply and every stream reply through EncodeStream or
// EncodeStreamRefusal, which hold the bytes to the contract first.
func TestWebAPIEncodesThroughTheContract(t *testing.T) {
	dir := filepath.Join("..", "webapi")
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	calls := map[string]int{}
	for _, e := range entries {
		if !strings.HasSuffix(e.Name(), ".go") || strings.HasSuffix(e.Name(), "_test.go") {
			continue
		}
		f, err := parser.ParseFile(token.NewFileSet(), filepath.Join(dir, e.Name()), nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		ast.Inspect(f, func(n ast.Node) bool {
			if sel, ok := n.(*ast.SelectorExpr); ok {
				if pkg, ok := sel.X.(*ast.Ident); ok && pkg.Name == "webproto" && strings.HasPrefix(sel.Sel.Name, "Encode") {
					calls[sel.Sel.Name]++
					if sel.Sel.Name == "Encode" {
						t.Errorf("%s calls webproto.Encode directly", e.Name())
					}
				}
			}
			return true
		})
	}
	if calls["EncodeObservation"] == 0 || calls["EncodeSessionReply"] == 0 || calls["EncodeStream"] == 0 || calls["EncodeStreamRefusal"] == 0 {
		t.Fatal("the scan found none of webapi's encoders", calls)
	}
}
