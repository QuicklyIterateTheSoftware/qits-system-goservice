package contracts_test

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// reGMWholeUUID is the regex a consumer's pact holds a frozen id path to.
var reGMWholeUUID = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

// TestGoldenMastersFreezeOnlyIDs: a path in an operation's frozen ids holds a UUID in every
// element of the recording, or the strings list it too. Else the consumers' pacts hold the path to
// a UUID regex the service does not keep to (qits-4069: a lease's ownerRef is a workspace's number
// or a run key as often as an id, and the CLI's pact refused "17").
func TestGoldenMastersFreezeOnlyIDs(t *testing.T) {
	gmDir := filepath.Join("..", "..", "golden-masters")
	raw, err := os.ReadFile(filepath.Join(gmDir, "index.json"))
	if err != nil {
		t.Fatalf("read golden-masters/index.json: %v", err)
	}
	var idx gmIndex
	if err := json.Unmarshal(raw, &idx); err != nil {
		t.Fatalf("parse golden-masters/index.json: %v", err)
	}
	for _, problem := range frozenIDsThatAreNot(t, idx, gmDir) {
		t.Error(problem)
	}
}

// TestFrozenIDsThatAreNotFindsAStringID: the check above names an id path whose recording holds a
// value that is no UUID, and is quiet once the strings list the path.
func TestFrozenIDsThatAreNotFindsAStringID(t *testing.T) {
	dir := t.TempDir()
	body := `[{"id":"00000000-0000-4000-8000-000000000003","ownerRef":"00000000-0000-4000-8000-000000000004"},
	          {"id":"00000000-0000-4000-8000-000000000005","ownerRef":"17"},
	          {"id":"00000000-0000-4000-8000-000000000006","ownerRef":null}]`
	if err := os.WriteFile(filepath.Join(dir, "listLeases.json"), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	file := "listLeases.json"
	idx := gmIndex{States: []gmState{{Name: "a connected target with leases", Operations: []gmOperation{{
		OperationID: "listLeases", File: &file,
		Frozen: gmFrozen{IDs: []string{"$[*].id", "$[*].ownerRef"}},
	}}}}}

	got := frozenIDsThatAreNot(t, idx, dir)
	want := []string{`a connected target with leases listLeases: $[*].ownerRef is a frozen id, but holds "17": list it in strings too`}
	if !slices.Equal(got, want) {
		t.Errorf("problems = %q, want %q", got, want)
	}

	idx.States[0].Operations[0].Frozen.Strings = []string{"$[*].ownerRef"}
	if got := frozenIDsThatAreNot(t, idx, dir); len(got) != 0 {
		t.Errorf("with ownerRef in strings, problems = %q, want none", got)
	}
}

// frozenIDsThatAreNot names each frozen id path, not listed in strings, whose recorded answer holds
// a value other than a UUID or null.
func frozenIDsThatAreNot(t *testing.T, idx gmIndex, dir string) []string {
	t.Helper()
	var problems []string
	for _, state := range idx.States {
		for _, op := range state.Operations {
			if op.File == nil || len(op.Frozen.IDs) == 0 {
				continue
			}
			raw, err := os.ReadFile(filepath.Join(dir, *op.File))
			if err != nil {
				t.Fatalf("read %s: %v", *op.File, err)
			}
			var body any
			if err := json.Unmarshal(raw, &body); err != nil {
				t.Fatalf("%s is not JSON: %v", *op.File, err)
			}
			for _, path := range op.Frozen.IDs {
				if slices.Contains(op.Frozen.Strings, path) {
					continue
				}
				for _, v := range valuesAt(t, body, path) {
					if s, ok := v.(string); v == nil || ok && reGMWholeUUID.MatchString(s) {
						continue
					}
					problems = append(problems, fmt.Sprintf("%s %s: %s is a frozen id, but holds %s: list it in strings too",
						state.Name, op.OperationID, path, mustJSON(v)))
					break
				}
			}
		}
	}
	return problems
}

var reGMPathStep = regexp.MustCompile(`\[\*\]|[^.\[\]]+`)

// valuesAt reads every value at a frozen path ($[*].ownerRef, $.targets[*].id) of body.
func valuesAt(t *testing.T, body any, path string) []any {
	t.Helper()
	if !strings.HasPrefix(path, "$") {
		t.Fatalf("frozen path %q does not start at $", path)
	}
	nodes := []any{body}
	for _, step := range reGMPathStep.FindAllString(path[1:], -1) {
		var next []any
		for _, n := range nodes {
			switch x := n.(type) {
			case []any:
				if step == "[*]" {
					next = append(next, x...)
				}
			case map[string]any:
				if v, ok := x[step]; ok && step != "[*]" {
					next = append(next, v)
				}
			}
		}
		nodes = next
	}
	return nodes
}

func mustJSON(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
}
