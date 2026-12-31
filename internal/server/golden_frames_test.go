package server_test

import (
	"go/ast"
	"go/types"
	"slices"
	"strings"
	"testing"

	"qits.wohlben.eu/qits-system-goservice/internal/protocol"
	"qits.wohlben.eu/qits-system-goservice/internal/testkit"
)

// Both ways (qits-4807): every docker and image-build op this service asks a runner for has a golden frame,
// and every op of the golden frames is asked for somewhere. The ops are read from the calls, for
// most are named only there. GC_VOLUMES (qits-5496) and TUNNEL_PAUSE (qits-4989) have golden frames
// and are asked for no more; they leave this test with their frames in qits-system-golib.
func TestBothSidesKnowTheSameOps(t *testing.T) {
	consts := map[string]string{
		"protocol.DockerOpDiskUsage": protocol.DockerOpDiskUsage, "protocol.DockerOpVolumeSizes": protocol.DockerOpVolumeSizes,
		"protocol.DockerOpGCImages":     protocol.DockerOpGCImages,
		"protocol.DockerOpGCBuildCache": protocol.DockerOpGCBuildCache,
		"protocol.DockerOpUseOff":       protocol.DockerOpUseOff,
		"protocol.ImageBuildOpBegin":    protocol.ImageBuildOpBegin, "protocol.ImageBuildOpEnd": protocol.ImageBuildOpEnd,
	}
	asked := map[string][]string{}
	for _, dir := range []string{".", "../targets", "../runner"} {
		testkit.EachNode(t, dir, func(n ast.Node) {
			typ, where, arg := opOf(n)
			if arg == nil {
				return
			}
			op, ok := testkit.StringLit(arg)
			if !ok {
				op, ok = consts[types.ExprString(arg)]
			}
			if !ok {
				t.Errorf("%s: %s names its op as %s, which this test cannot read", dir, where, types.ExprString(arg))
				return
			}
			if !slices.Contains(asked[typ], op) {
				asked[typ] = append(asked[typ], op)
			}
		})
	}
	got := append(testkit.StringConsts(t, "../protocol", "DockerOp"), testkit.StringConsts(t, "../protocol", "ImageBuildOp")...)
	if len(got) != len(consts) {
		t.Errorf("protocol's op constants are %v, and this test knows %d", got, len(consts))
	}
	for _, typ := range []string{protocol.TypeDocker, protocol.TypeImageBuild} {
		want := testkit.GoldenValues(t, func(f map[string]any) []any {
			if f["type"] != typ {
				return nil
			}
			if f["op"] == "GC_VOLUMES" || f["op"] == "TUNNEL_PAUSE" {
				return nil
			}
			return []any{f["op"]}
		})
		slices.Sort(asked[typ])
		if !slices.Equal(asked[typ], want) {
			t.Errorf("%s ops asked for\n%v\nof the golden frames\n%v", typ, asked[typ], want)
		}
	}
}

// opOf is the argument that names the op when n asks a runner for one, nil otherwise.
func opOf(n ast.Node) (typ, where string, arg ast.Expr) {
	switch n := n.(type) {
	case *ast.CallExpr:
		switch fn := types.ExprString(n.Fun); {
		case strings.HasSuffix(fn, ".runTargetDocker"):
			return protocol.TypeDocker, fn, n.Args[3]
		case strings.HasSuffix(fn, ".relayTargetGC"), strings.HasSuffix(fn, "DockerManager().Call"):
			return protocol.TypeDocker, fn, n.Args[2]
		case strings.HasSuffix(fn, ".callImageBuild"):
			return protocol.TypeImageBuild, fn, n.Args[2]
		}
	case *ast.CompositeLit:
		if types.ExprString(n.Type) != "protocol.DockerRequest" {
			return "", "", nil
		}
		for _, el := range n.Elts {
			kv, ok := el.(*ast.KeyValueExpr)
			if !ok || types.ExprString(kv.Key) != "Op" {
				continue
			}
			// The callers above pass theirs on as op.
			if id, ok := kv.Value.(*ast.Ident); !ok || id.Name != "op" {
				return protocol.TypeDocker, "protocol.DockerRequest", kv.Value
			}
		}
	}
	return "", "", nil
}
