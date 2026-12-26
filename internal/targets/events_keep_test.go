package targets

import (
	"go/ast"
	"go/parser"
	"go/token"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// Every Name constant of this package declares how long it is kept, and every
// outbox publish names one of them (qits-5391).
func TestEveryNameDeclaresAKeep(t *testing.T) {
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	declared, published := 0, 0
	for _, file := range files {
		if strings.HasSuffix(file, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(token.NewFileSet(), file, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		ast.Inspect(f, func(n ast.Node) bool {
			switch n := n.(type) {
			case *ast.ValueSpec:
				for i, id := range n.Names {
					if !strings.HasPrefix(id.Name, "Name") || i >= len(n.Values) {
						continue
					}
					if lit, ok := n.Values[i].(*ast.BasicLit); ok {
						name, _ := strconv.Unquote(lit.Value)
						declared++
						if ev, err := eventFor(name, nil); err != nil || !ev.Keep.Declared() {
							t.Errorf("%s declares no keep", name)
						}
					}
				}
			case *ast.CallExpr:
				if sel, ok := n.Fun.(*ast.SelectorExpr); ok && sel.Sel.Name == "Publish" && len(n.Args) == 3 {
					published++
					if id, ok := n.Args[1].(*ast.Ident); !ok || !strings.HasPrefix(id.Name, "Name") {
						t.Errorf("%s: a publish that names no Name constant", file)
					}
				}
			}
			return true
		})
	}
	if declared == 0 || declared != len(keeps) || published == 0 {
		t.Errorf("%d names declared, %d keep, %d publishes", declared, len(keeps), published)
	}
	if _, err := eventFor("Unheard", nil); err == nil {
		t.Error("an unknown name was published")
	}
}
