package testkit

import (
	"encoding/json"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"maps"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"

	"qits.wohlben.eu/qits-system-golib/protocol/goldenframes"
)

// GoldenFrames is every frame the target runners' codecs are tested against, by name (qits-4807):
// qits-system-golib's golden frames, which the Go runner's codec writes byte for byte.
func GoldenFrames(t testing.TB) map[string]map[string]any {
	t.Helper()
	out := map[string]map[string]any{}
	for _, name := range goldenframes.Names() {
		raw, err := goldenframes.Frame(name)
		if err != nil {
			t.Fatalf("golden frame %s: %v", name, err)
		}
		out[name] = wireMap(t, raw)
	}
	if len(out) == 0 {
		t.Fatal("no golden frames")
	}
	return out
}

// GoldenValues is the distinct strings pick finds in the golden frames, sorted.
func GoldenValues(t testing.TB, pick func(frame map[string]any) []any) []string {
	t.Helper()
	set := map[string]bool{}
	for _, f := range GoldenFrames(t) {
		for _, v := range pick(f) {
			if s, ok := v.(string); ok {
				set[s] = true
			}
		}
	}
	return slices.Sorted(maps.Keys(set))
}

// CheckFrame compares raw, a frame this service encoded, with the golden frame as JSON: names,
// types, and absent, null and empty apart. differs is every line in which the two may differ, with
// its reason; a line that no longer occurs fails too, so the list stays true.
func CheckFrame(t testing.TB, raw []byte, golden map[string]any, differs map[string]string) {
	t.Helper()
	found := diffJSON("", wireMap(t, raw), golden)
	for _, line := range found {
		if _, ok := differs[line]; !ok {
			t.Errorf("not the golden frame: %s", line)
		}
	}
	for line, why := range differs {
		if !slices.Contains(found, line) {
			t.Errorf("a listed difference is gone, take it off the list: %s (%s)", line, why)
		}
	}
}

func wireMap(t testing.TB, raw []byte) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatalf("frame %s: %v", raw, err)
	}
	return m
}

// absent is a member that is not there, which is not a null one.
type absent struct{}

func diffJSON(path string, got, golden any) []string {
	gm, gok := got.(map[string]any)
	wm, wok := golden.(map[string]any)
	if gok && wok {
		keys := map[string]bool{}
		for k := range gm {
			keys[k] = true
		}
		for k := range wm {
			keys[k] = true
		}
		var out []string
		for _, k := range slices.Sorted(maps.Keys(keys)) {
			out = append(out, diffJSON(strings.TrimPrefix(path+"."+k, "."), member(gm, k), member(wm, k))...)
		}
		return out
	}
	gl, gok := got.([]any)
	wl, wok := golden.([]any)
	if gok && wok && len(gl) == len(wl) {
		var out []string
		for i := range gl {
			out = append(out, diffJSON(fmt.Sprintf("%s[%d]", path, i), gl[i], wl[i])...)
		}
		return out
	}
	if reflect.DeepEqual(got, golden) {
		return nil
	}
	return []string{path + ": " + wireText(got) + ", golden " + wireText(golden)}
}

func member(m map[string]any, k string) any {
	if v, ok := m[k]; ok {
		return v
	}
	return absent{}
}

func wireText(v any) string {
	if _, ok := v.(absent); ok {
		return "absent"
	}
	raw, _ := json.Marshal(v)
	return string(raw)
}

// StringConsts is the values of dir's string constants whose names start with prefix, sorted. It
// reads the source, so a constant added without its golden frame cannot be forgotten in a list.
func StringConsts(t testing.TB, dir, prefix string) []string {
	t.Helper()
	var out []string
	EachNode(t, dir, func(n ast.Node) {
		spec, ok := n.(*ast.ValueSpec)
		if !ok || len(spec.Names) != 1 || len(spec.Values) != 1 || !strings.HasPrefix(spec.Names[0].Name, prefix) {
			return
		}
		if s, ok := StringLit(spec.Values[0]); ok {
			out = append(out, s)
		}
	})
	slices.Sort(out)
	return out
}

// EachNode walks dir's Go source, its tests left out.
func EachNode(t testing.TB, dir string, visit func(ast.Node)) {
	t.Helper()
	files, err := filepath.Glob(filepath.Join(dir, "*.go"))
	if err != nil || len(files) == 0 {
		t.Fatalf("no Go source in %s: %v", dir, err)
	}
	for _, name := range files {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		file, err := parser.ParseFile(token.NewFileSet(), name, nil, 0)
		if err != nil {
			t.Fatalf("parse %s: %v", name, err)
		}
		ast.Inspect(file, func(n ast.Node) bool { visit(n); return true })
	}
}

// StringLit is e's value when it is a string literal.
func StringLit(e ast.Expr) (string, bool) {
	lit, ok := e.(*ast.BasicLit)
	if !ok || lit.Kind != token.STRING {
		return "", false
	}
	s, err := strconv.Unquote(lit.Value)
	return s, err == nil
}
