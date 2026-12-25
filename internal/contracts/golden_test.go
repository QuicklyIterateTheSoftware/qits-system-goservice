package contracts_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"sort"
	"strings"
	"testing"

	"qits.wohlben.eu/qits-system-goservice/internal/config"
	"qits.wohlben.eu/qits-system-goservice/internal/testkit"
)

type gmIndex struct {
	States []gmState `json:"states"`
}

type gmState struct {
	Name       string            `json:"name"`
	Slug       string            `json:"slug"`
	Params     map[string]string `json:"params"`
	Operations []gmOperation     `json:"operations"`
}

type gmOperation struct {
	OperationID string            `json:"operationId"`
	Method      string            `json:"method"`
	Path        string            `json:"path"`
	Query       map[string]any    `json:"query"`
	Headers     map[string]string `json:"headers"`
	Body        json.RawMessage   `json:"body"`
	Status      int               `json:"status"`
	File        *string           `json:"file"`
	Frozen      gmFrozen          `json:"frozen"`
}

// gmFrozen names the answer paths the recording froze. The consumers' pacts read it: an id path is
// held to a UUID regex, unless strings lists it too, and then to a string.
type gmFrozen struct {
	IDs      []string `json:"ids"`
	Instants []string `json:"instants"`
	Strings  []string `json:"strings"`
}

// orderedObj preserves JSON object member order so UUIDs and unique tokens are
// numbered in the exact wire order Jackson walks them in Java's Freezer.
type orderedObj struct {
	keys []string
	vals map[string]any
}

func parseOrderedJSON(raw []byte) (any, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	return decodeOrderedValue(dec)
}

func decodeOrderedValue(dec *json.Decoder) (any, error) {
	tok, err := dec.Token()
	if err != nil {
		return nil, err
	}
	switch d := tok.(type) {
	case json.Delim:
		switch d {
		case '{':
			obj := &orderedObj{vals: map[string]any{}}
			for dec.More() {
				kt, err := dec.Token()
				if err != nil {
					return nil, err
				}
				k := kt.(string)
				v, err := decodeOrderedValue(dec)
				if err != nil {
					return nil, err
				}
				obj.keys = append(obj.keys, k)
				obj.vals[k] = v
			}
			_, err := dec.Token() // '}'
			return obj, err
		case '[':
			var arr []any
			for dec.More() {
				v, err := decodeOrderedValue(dec)
				if err != nil {
					return nil, err
				}
				arr = append(arr, v)
			}
			_, err := dec.Token() // ']'
			if arr == nil {
				arr = []any{}
			}
			return arr, err
		}
	}
	return tok, nil
}

func toPlainJSON(v any) any {
	switch x := v.(type) {
	case *orderedObj:
		m := make(map[string]any, len(x.vals))
		for k, val := range x.vals {
			m[k] = toPlainJSON(val)
		}
		return m
	case []any:
		out := make([]any, len(x))
		for i, e := range x {
			out[i] = toPlainJSON(e)
		}
		return out
	default:
		return v
	}
}

var (
	reGMTemplateParam = regexp.MustCompile(`\{([A-Za-z0-9_]+)\}`)
	reGMUUID          = regexp.MustCompile(`[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}`)
	reGMInstant       = regexp.MustCompile(`\d{4}-\d{2}-\d{2}T\d{2}:\d{2}(:\d{2}(\.\d+)?)?(Z|[+-]\d{2}:\d{2})`)
)

// javaFreezer mirrors qits-system-service's Freezer.java exactly:
// freezes UUIDs (seeded first with fixedIds, then params, then wire JSON order),
// freezes uniqueTokens (like PinnedSystemRunnerVersion -> frozen-token-1),
// and freezes ISO-8601 instants to 2026-01-01T00:00:00Z.
type javaFreezer struct {
	ids        map[string]string
	tokenOrder []string
	tokens     map[string]string
}

func newJavaFreezer() *javaFreezer {
	return &javaFreezer{
		ids:    map[string]string{},
		tokens: map[string]string{},
	}
}

func frozenID(n int) string {
	return fmt.Sprintf("00000000-0000-4000-8000-%012x", n)
}

func (f *javaFreezer) seedIDs(vals ...string) {
	for _, v := range vals {
		f.freezeIDs(v)
	}
}

// addUniqueTokens numbers the tokens as they are given, not as an answer meets them: a token that
// comes to be answered earlier renumbers no other.
func (f *javaFreezer) addUniqueTokens(vals ...string) {
	for _, tok := range vals {
		if tok == "" {
			continue
		}
		if _, exists := f.tokens[tok]; !exists {
			f.tokens[tok] = fmt.Sprintf("frozen-token-%d", len(f.tokenOrder)+1)
			f.tokenOrder = append(f.tokenOrder, tok)
		}
	}
}

func (f *javaFreezer) freezeIDs(s string) string {
	return reGMUUID.ReplaceAllStringFunc(s, func(id string) string {
		low := strings.ToLower(id)
		if v, ok := f.ids[low]; ok {
			return v
		}
		v := frozenID(len(f.ids) + 1)
		f.ids[low] = v
		return v
	})
}

func (f *javaFreezer) freezeTokens(s string) string {
	if len(f.tokenOrder) == 0 {
		return s
	}
	var out strings.Builder
	from := 0
	for {
		earliest := ""
		at := len(s) + 1
		for _, tok := range f.tokenOrder {
			i := strings.Index(s[from:], tok)
			if i >= 0 && from+i < at {
				at = from + i
				earliest = tok
			}
		}
		if earliest == "" {
			out.WriteString(s[from:])
			return out.String()
		}
		out.WriteString(s[from:at])
		out.WriteString(f.tokens[earliest])
		from = at + len(earliest)
	}
}

func (f *javaFreezer) freezeParam(s string) string {
	return f.freezeTokens(f.freezeIDs(s))
}

func (f *javaFreezer) freezeText(s string) string {
	if s != "" && reGMInstant.FindString(s) == s {
		return "2026-01-01T00:00:00Z"
	}
	r := f.freezeTokens(f.freezeIDs(s))
	return reGMInstant.ReplaceAllString(r, "2026-01-01T00:00:00Z")
}

func (f *javaFreezer) freezeValue(v any) any {
	switch x := v.(type) {
	case string:
		return f.freezeText(x)
	case []any:
		out := make([]any, len(x))
		for i, e := range x {
			out[i] = f.freezeValue(e)
		}
		return out
	case *orderedObj:
		out := make(map[string]any, len(x.keys))
		for _, k := range x.keys {
			out[f.freezeTokens(k)] = f.freezeValue(x.vals[k])
		}
		return out
	default:
		return v
	}
}

var unfrozenSwarmStates = map[string]bool{
	"a single-node swarm":                    true,
	"a swarm running no services":            true,
	"a swarm listing no nodes":               true,
	"a swarm holding no configs":             true,
	"a swarm holding no secrets":             true,
	"a swarm service with no tasks":          true,
	"no such swarm service":                  true,
	"a swarm node running no tasks":          true,
	"no such swarm node":                     true,
	"a node listing no networks":             true,
	"a swarm config holding no data":         true,
	"a swarm config holding binary data":     true,
	"no such swarm config":                   true,
	"a node running no containers":           true,
	"a node holding no volumes":              true,
	"a swarm node holding no images":         true,
	"a swarm node this service cannot reach": true,
}

// freezeOrdered is freezeValue in the answer's order of members, as a file holds it.
func (f *javaFreezer) freezeOrdered(v any) any {
	switch x := v.(type) {
	case []any:
		out := make([]any, len(x))
		for i, e := range x {
			out[i] = f.freezeOrdered(e)
		}
		return out
	case *orderedObj:
		out := &orderedObj{vals: map[string]any{}}
		for _, k := range x.keys {
			key := f.freezeTokens(k)
			out.keys = append(out.keys, key)
			out.vals[key] = f.freezeOrdered(x.vals[k])
		}
		return out
	default:
		return f.freezeValue(v)
	}
}

func (o *orderedObj) MarshalJSON() ([]byte, error) {
	var out bytes.Buffer
	out.WriteByte('{')
	for i, k := range o.keys {
		if i > 0 {
			out.WriteByte(',')
		}
		key, err := plainJSON(k)
		if err != nil {
			return nil, err
		}
		value, err := plainJSON(o.vals[k])
		if err != nil {
			return nil, err
		}
		out.Write(key)
		out.WriteByte(':')
		out.Write(value)
	}
	out.WriteByte('}')
	return out.Bytes(), nil
}

// plainJSON is v with <, > and & as they are.
func plainJSON(v any) ([]byte, error) {
	var out bytes.Buffer
	enc := json.NewEncoder(&out)
	enc.SetEscapeHTML(false)
	err := enc.Encode(v)
	return bytes.TrimSpace(out.Bytes()), err
}

// writeGolden writes the file of an answer, unless the file says the same already.
func writeGolden(t *testing.T, path string, v any) {
	t.Helper()
	raw, err := plainJSON(v)
	if err != nil {
		t.Fatalf("encode %s: %v", path, err)
	}
	var got, want any
	old, _ := os.ReadFile(path)
	if json.Unmarshal(raw, &got) == nil && json.Unmarshal(old, &want) == nil && reflect.DeepEqual(got, want) {
		return
	}
	var out bytes.Buffer
	if err := json.Indent(&out, raw, "", "  "); err != nil {
		t.Fatalf("indent %s: %v", path, err)
	}
	out.WriteByte('\n')
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, out.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
}

// setUp empties the service and brings it into one state of the golden masters.
func (p *providerStates) setUp(t *testing.T, state string) map[string]string {
	t.Helper()
	setup, ok := p.handlers()[state]
	if !ok {
		t.Fatalf("no provider state %q", state)
	}
	p.t = t
	p.dropRunner()
	p.env.Reset(t)
	p.forgetLeaseViews()
	p.env.Projects.Add(gmProjectID, gmProjectSlug)
	return setup()
}

// TestGoldenMasters replays every provider state and every recorded interaction
// in golden-masters/index.json against qits-system-goservice, asserting exact
// frozen JSON equality against the unchanged Java golden masters.
func TestGoldenMasters(t *testing.T) {
	env := testkit.Start(t)
	operatorBearer := "Bearer " + env.Idp.MintSub(t, "an-operator", "qits:admin")
	ps := &providerStates{t: t, env: env}
	handlers := ps.handlers()

	gmDir := filepath.Join("..", "..", "golden-masters")
	rawIdx, err := os.ReadFile(filepath.Join(gmDir, "index.json"))
	if err != nil {
		t.Fatalf("read golden-masters/index.json: %v", err)
	}
	var idx gmIndex
	if err := json.Unmarshal(rawIdx, &idx); err != nil {
		t.Fatalf("parse golden-masters/index.json: %v", err)
	}

	replayed := 0
	for _, gs := range idx.States {
		if _, ok := handlers[gs.Name]; !ok {
			t.Errorf("missing provider state handler for %q", gs.Name)
			continue
		}
		for _, op := range gs.Operations {
			replayed++
			op := op
			gs := gs
			t.Run(gs.Slug+"/"+op.OperationID, func(t *testing.T) {
				params := ps.setUp(t, gs.Name)
				t.Cleanup(func() { ps.closeRunner() })

				expand := func(str string) string {
					return reGMTemplateParam.ReplaceAllStringFunc(str, func(m string) string {
						key := m[1 : len(m)-1]
						v, exists := params[key]
						if !exists {
							t.Fatalf("%s references {%s} not returned by state %q", str, key, gs.Name)
						}
						return v
					})
				}

				fr := newJavaFreezer()
				if !unfrozenSwarmStates[gs.Name] {
					fr.seedIDs(gmTargetID, gmLeaseID)
					fr.addUniqueTokens(config.PinnedSystemRunnerVersion, config.PinnedMirrorNodeImageVersion)
					keys := make([]string, 0, len(params))
					for k := range params {
						keys = append(keys, k)
					}
					sort.Strings(keys)
					frozenParams := make(map[string]string, len(params))
					for _, k := range keys {
						frozenParams[k] = fr.freezeParam(params[k])
					}
					if !reflect.DeepEqual(frozenParams, gs.Params) {
						t.Errorf("state %q params frozen = %v, want %v", gs.Name, frozenParams, gs.Params)
					}
				}

				targetURL := env.URL + expand(op.Path)
				if len(op.Query) > 0 {
					q := url.Values{}
					for k, rawV := range op.Query {
						switch tv := rawV.(type) {
						case string:
							q.Add(k, expand(tv))
						case []any:
							for _, e := range tv {
								q.Add(k, expand(fmt.Sprint(e)))
							}
						}
					}
					targetURL += "?" + q.Encode()
				}

				var bodyReader io.Reader
				contentType := ""
				if len(op.Body) > 0 && string(op.Body) != "null" {
					expanded := reGMTemplateParam.ReplaceAllStringFunc(string(op.Body), func(m string) string {
						key := m[1 : len(m)-1]
						if v, exists := params[key]; exists {
							return v
						}
						return m
					})
					bodyReader = strings.NewReader(expanded)
					contentType = "application/json"
				}

				req, err := http.NewRequestWithContext(t.Context(), op.Method, targetURL, bodyReader)
				if err != nil {
					t.Fatalf("new request: %v", err)
				}
				req.Header.Set("Accept", "application/json, text/plain")
				if contentType != "" {
					req.Header.Set("Content-Type", contentType)
				}
				hasAuth := false
				for k, v := range op.Headers {
					if strings.EqualFold(k, "Authorization") {
						hasAuth = true
					}
					req.Header.Set(k, expand(v))
				}
				if !hasAuth {
					req.Header.Set("Authorization", operatorBearer)
				}

				resp, err := http.DefaultClient.Do(req)
				if err != nil {
					t.Fatalf("do %s %s: %v", op.Method, op.Path, err)
				}
				gotRaw, err := io.ReadAll(resp.Body)
				_ = resp.Body.Close()
				if err != nil {
					t.Fatalf("read body: %v", err)
				}

				if resp.StatusCode != op.Status {
					t.Fatalf("%s %s in %q: status = %d, want %d; body = %s",
						op.Method, op.Path, gs.Name, resp.StatusCode, op.Status, string(gotRaw))
				}

				if op.File == nil || *op.File == "" {
					return
				}

				var gotVal any
				ct := resp.Header.Get("Content-Type")
				if len(gotRaw) == 0 {
					gotVal = nil
				} else if strings.HasPrefix(ct, "text/") {
					gotVal = string(gotRaw)
				} else {
					if gotVal, err = parseOrderedJSON(gotRaw); err != nil {
						t.Fatalf("unmarshal response JSON: %v (raw: %s)", err, string(gotRaw))
					}
				}
				var gotFrozen any
				if unfrozenSwarmStates[gs.Name] {
					gotFrozen = toPlainJSON(gotVal)
				} else {
					gotFrozen = fr.freezeValue(gotVal)
				}

				if os.Getenv("QITS_GOLDEN_UPDATE") == "true" {
					if !unfrozenSwarmStates[gs.Name] {
						gotVal = fr.freezeOrdered(gotVal)
					}
					writeGolden(t, filepath.Join(gmDir, filepath.FromSlash(*op.File)), gotVal)
				}

				wantRaw, err := os.ReadFile(filepath.Join(gmDir, filepath.FromSlash(*op.File)))
				if err != nil {
					t.Fatalf("read golden file %s: %v", *op.File, err)
				}
				var wantVal any
				if err := json.Unmarshal(wantRaw, &wantVal); err != nil {
					t.Fatalf("unmarshal golden file %s: %v", *op.File, err)
				}

				if !reflect.DeepEqual(wantVal, gotFrozen) {
					wantPretty, _ := json.MarshalIndent(wantVal, "", "  ")
					gotPretty, _ := json.MarshalIndent(gotFrozen, "", "  ")
					t.Errorf("golden-masters/%s mismatch:\n--- want ---\n%s\n--- got ---\n%s",
						*op.File, string(wantPretty), string(gotPretty))
				}
			})
		}
	}
	if replayed == 0 {
		t.Fatal("replayed 0 golden master interactions")
	}
	t.Logf("replayed %d golden master interactions across %d states", replayed, len(idx.States))
}
