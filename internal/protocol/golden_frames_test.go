package protocol_test

import (
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"
	"testing"

	"qits.wohlben.eu/qits-system-goservice/internal/protocol"
	"qits.wohlben.eu/qits-system-goservice/internal/testkit"
)

// The runners' golden frames against this service's codec (qits-4807): what a runner sends arrives
// whole, what this service sends is what a runner reads, and neither side knows a frame alone. The
// Ack and the Estate, which the targets service fills, are compared in internal/targets.

// notSpoken is the frame types only the runners' shared vocabulary has.
var notSpoken = map[string]string{
	"reserve": "a target runner never asks for work: this service allocates",
	"backlog": "answers no reserve, so nothing sends it",
	"nothing": "answers no reserve, so nothing sends it",
}

// received decodes every frame type a runner sends that carries something.
var received = map[string]func(m map[string]any) (any, error){
	protocol.TypeHello:         func(m map[string]any) (any, error) { return protocol.DecodeHello(m), nil },
	protocol.TypeUpgradeReady:  func(m map[string]any) (any, error) { return protocol.DecodeUpgradeReady(m), nil },
	protocol.TypeInventory:     func(m map[string]any) (any, error) { return protocol.DecodeInventory(m) },
	protocol.TypeUsage:         func(m map[string]any) (any, error) { return protocol.DecodeNodeUsage(m), nil },
	protocol.TypeLoginState:    func(m map[string]any) (any, error) { return protocol.DecodeLoginState(m), nil },
	protocol.TypeHealthChecked: func(m map[string]any) (any, error) { return protocol.DecodeHealthChecked(m), nil },
	protocol.TypeSignInProgress: func(m map[string]any) (any, error) {
		return protocol.DecodeSignInProgress(m)
	},
	protocol.TypeDockerResult: func(m map[string]any) (any, error) { return protocol.DecodeDockerResult(m) },
	protocol.TypeExecResult:   func(m map[string]any) (any, error) { return protocol.DecodeExecResult(m) },
	protocol.TypeImageBuildResult: func(m map[string]any) (any, error) {
		return protocol.DecodeImageBuildResult(m)
	},
	protocol.TypeExecExited: func(m map[string]any) (any, error) {
		e, err := protocol.DecodeExecExited(m)
		// The report's fields are flat on the wire.
		return struct {
			LeaseID string
			protocol.ExecReport
		}{e.LeaseID, e.Report}, err
	},
}

// unread is what a runner sends and this service does not read.
var unread = map[string]string{
	"healthChecked.checks.data": "a check's machine-readable facts; the health view shows its detail, and of nodeMirror's the resets are read",
}

const nodeMirrorRead = "read from the nodeMirror check's data, checked by TestLeaseATargetShowsWhatItsResetWaitsFor"

// derived is the decoded fields that are no member of their own on the wire.
var derived = map[string]string{
	"hello.CredentialVolume":                     "read from the capabilities, checked by TestAHelloGoldenFramesCapabilitiesAreRead",
	"hello.PullsBeforeDrain":                     "read from the capabilities, checked by TestAHelloGoldenFramesCapabilitiesAreRead",
	"inventory.leases.HasResolvers":              "says whether resolvers was there",
	"healthChecked.checks.NodeMirror":            nodeMirrorRead,
	"healthChecked.checks.nodemirror.Resets":     nodeMirrorRead,
	"healthChecked.checks.nodemirror.ResetWaits": nodeMirrorRead,
}

func TestEveryGoldenFrameARunnerSendsArrivesWhole(t *testing.T) {
	filled := map[string]bool{}
	known := map[string]bool{}
	unreadSeen := map[string]bool{}
	for name, golden := range testkit.GoldenFrames(t) {
		typ, _ := golden["type"].(string)
		decode, ok := received[typ]
		if !ok {
			continue
		}
		t.Run(name, func(t *testing.T) {
			got, err := decode(golden)
			if err != nil {
				t.Fatalf("decode: %v", err)
			}
			members := maps.Clone(golden)
			delete(members, "type")
			a := arrival{t: t, filled: filled, unread: unreadSeen}
			a.object(typ, members, reflect.ValueOf(got))
			fieldsOf(typ, reflect.TypeOf(got), known)
		})
	}
	// A field no golden frame ever fills is one the runners do not send under that name.
	for _, field := range slices.Sorted(maps.Keys(known)) {
		if !filled[field] && derived[field] == "" {
			t.Errorf("%s is decoded, and no golden frame carries it", field)
		}
	}
	for path := range unread {
		if !unreadSeen[path] {
			t.Errorf("%s is listed as unread, and no golden frame carries it", path)
		}
	}
}

// arrival checks a decoded frame against its golden one, a member to the field of its name.
type arrival struct {
	t              *testing.T
	filled, unread map[string]bool
}

func (a arrival) object(path string, golden map[string]any, got reflect.Value) {
	a.t.Helper()
	read := map[string]bool{}
	for key, want := range golden {
		field, ok := got.Type().FieldByNameFunc(func(n string) bool { return strings.EqualFold(n, key) })
		if !ok {
			if unread[path+"."+key] == "" {
				a.t.Errorf("%s.%s is not read", path, key)
			}
			a.unread[path+"."+key] = true
			continue
		}
		read[field.Name] = true
		if want != nil {
			a.filled[path+"."+field.Name] = true
		}
		a.value(path+"."+key, want, got.FieldByIndex(field.Index))
	}
	for _, field := range reflect.VisibleFields(got.Type()) {
		if v := got.FieldByIndex(field.Index); !field.Anonymous && !read[field.Name] && !none(v) && derived[path+"."+field.Name] == "" {
			a.t.Errorf("%s.%s = %v, and the frame has none", path, field.Name, v)
		}
	}
}

func (a arrival) value(path string, golden any, got reflect.Value) {
	a.t.Helper()
	if golden == nil {
		if !none(got) {
			a.t.Errorf("%s = %v, want none", path, got)
		}
		return
	}
	if got.Kind() == reflect.Pointer {
		if got.IsNil() {
			a.t.Errorf("%s is lost, want %v", path, golden)
			return
		}
		got = got.Elem()
	}
	same := false
	switch want := golden.(type) {
	case map[string]any:
		if got.Kind() == reflect.Struct {
			a.object(path, want, got)
			return
		}
		same = reflect.DeepEqual(got.Interface(), golden)
	case []any:
		if got.Kind() != reflect.Slice || got.Len() != len(want) {
			break
		}
		for i := range want {
			if el := got.Index(i); el.Kind() == reflect.Struct {
				m, _ := want[i].(map[string]any)
				a.object(path, m, el)
			} else {
				a.value(fmt.Sprintf("%s[%d]", path, i), want[i], el)
			}
		}
		return
	case string:
		same = got.Kind() == reflect.String && got.String() == want
	case bool:
		same = got.Kind() == reflect.Bool && got.Bool() == want
	case float64:
		same = got.CanInt() && float64(got.Int()) == want || got.CanFloat() && got.Float() == want
	}
	if !same {
		a.t.Errorf("%s = %#v, want %#v", path, got, golden)
	}
}

// none reports a field that says its member was not there: nil, empty or zero.
func none(v reflect.Value) bool {
	if v.Kind() == reflect.Slice || v.Kind() == reflect.Map {
		return v.Len() == 0
	}
	return v.IsZero()
}

// fieldsOf adds every field of typ to into, a nested struct's under its member.
func fieldsOf(path string, typ reflect.Type, into map[string]bool) {
	for _, field := range reflect.VisibleFields(typ) {
		if field.Anonymous {
			continue
		}
		into[path+"."+field.Name] = true
		ft := field.Type
		for ft.Kind() == reflect.Pointer || ft.Kind() == reflect.Slice {
			ft = ft.Elem()
		}
		if ft.Kind() == reflect.Struct {
			fieldsOf(path+"."+strings.ToLower(field.Name), ft, into)
		}
	}
}

func TestAHelloGoldenFramesCapabilitiesAreRead(t *testing.T) {
	golden := testkit.GoldenFrames(t)
	for _, name := range []string{"hello", "hello-held-leases", "hello-capabilities-unknown"} {
		caps, _ := golden[name]["capabilities"].(map[string]any)
		pulls, ok := caps["pullsBeforeDrain"].(bool)
		volume, _ := caps["credentialVolume"].(string)
		if h := protocol.DecodeHello(golden[name]); !ok || h.PullsBeforeDrain != pulls || h.CredentialVolume != volume {
			t.Errorf("%s: %+v, want pullsBeforeDrain and credentialVolume of %v", name, h, caps)
		}
	}
}

const (
	goldenRequest = "6f1e2d3c-4b5a-4968-8776-655443322110"
	goldenLease   = "0f3c2b1a-9e8d-4c7b-a6f5-e4d3c2b1a098"
	goldenSignIn  = "0b9c7a3e-5d1f-4e2a-9b8c-7d6e5f4a3b2c"
	goldenRunner  = "registry.qits.example/qits/qits-system-runner:2026.1222.40000"
	goldenLeased  = "qits-system-runner-lease-8273c743-e0bb-4d93-90d4-391aa10d9151-7b0e1c2d"
)

func ptr[T any](v T) *T { return &v }

// sentFrame is one golden frame as this service's builder makes it, and where the two differ.
type sentFrame struct {
	frame   map[string]any
	differs map[string]string
}

// noGC: a runner reads a null member as an absent one.
var noGC = map[string]string{"gc: null, golden absent": "this service writes gc always, null for none"}

func docker(req protocol.DockerRequest) sentFrame {
	f := sentFrame{frame: protocol.BuildDockerRequest(goldenRequest, req)}
	if req.GC == nil {
		f.differs = noGC
	}
	return f
}

var sent = map[string]sentFrame{
	"heartbeat":    {frame: protocol.BuildHeartbeat()},
	"probe-login":  {frame: protocol.BuildProbeLogin()},
	"health-check": {frame: protocol.BuildHealthCheck("4b7f1d2e-0c9a-4e8b-b1a2-c3d4e5f6a7b8")},
	"upgrade":      {frame: protocol.BuildUpgrade("2026.1222.40000", goldenRunner, "sha256:"+strings.Repeat("ab", 32))},
	"upgrade-without-digest": {
		frame:   protocol.BuildUpgrade("2026.1222.40000", goldenRunner, ""),
		differs: map[string]string{`sha256: "", golden null`: "both runners read a blank digest as none"},
	},
	"retire-deleted":    {frame: protocol.BuildRetire("target deleted by an operator", "DELETED")},
	"retire-superseded": {frame: protocol.BuildRetire("superseded by 2026.1222.40000", "SUPERSEDED")},
	"quarantined":       {frame: protocol.BuildQuarantined("health check failed 3 times", "2026-12-22T04:00:00Z")},
	"reinstated":        {frame: protocol.BuildReinstated("admin")},
	"sign-in":           {frame: protocol.BuildSignIn(goldenSignIn, "claude", false)},
	"sign-in-renew":     {frame: protocol.BuildSignIn(goldenSignIn, "claude", true)},
	"sign-in-code":      {frame: protocol.BuildSignInCode(goldenSignIn, "abc-123")},
	"sign-in-cancel":    {frame: protocol.BuildSignInCancel(goldenSignIn)},

	"docker-list-containers":   docker(protocol.DockerRequest{Op: "LIST_CONTAINERS"}),
	"docker-inspect-container": docker(protocol.DockerRequest{Op: "INSPECT_CONTAINER", Name: ptr(goldenLeased)}),
	"docker-logs":              docker(protocol.DockerRequest{Op: "LOGS", Name: ptr(goldenLeased), Tail: ptr(500), Since: ptr("2026-12-22T03:00:00Z")}),
	"docker-log-page":          docker(protocol.DockerRequest{Op: "LOG_PAGE", Name: ptr(goldenLeased), Since: ptr("2026-12-22T03:00:00.123456789Z")}),
	"docker-exec":              docker(protocol.DockerRequest{Op: "EXEC", Name: ptr(goldenLeased), Argv: []string{"cat", "/etc/os-release"}, TimeoutSeconds: ptr(30)}),
	"docker-stop":              docker(protocol.DockerRequest{Op: "STOP", Name: ptr(goldenLeased)}),
	"docker-remove":            docker(protocol.DockerRequest{Op: "REMOVE", Name: ptr(goldenLeased)}),
	"docker-list-volumes":      docker(protocol.DockerRequest{Op: "LIST_VOLUMES"}),
	"docker-inspect-volume":    docker(protocol.DockerRequest{Op: "INSPECT_VOLUME", Name: ptr("qits-system-runner-work-ws-42-7b0e1c2d")}),
	"docker-disk-usage":        docker(protocol.DockerRequest{Op: protocol.DockerOpDiskUsage}),
	"docker-volume-sizes":      docker(protocol.DockerRequest{Op: protocol.DockerOpVolumeSizes}),
	"docker-gc-images": docker(protocol.DockerRequest{Op: protocol.DockerOpGCImages, GC: ptr(
		`{"dryRun":false,"minAge":"PT2H","keep":["registry.qits.example/qits/workspace:2026.1222.33227"],"keepPrefixes":["registry.qits.example/qits/build-images/"]}`)}),
	"docker-gc-volumes": docker(protocol.DockerRequest{Op: protocol.DockerOpGCVolumes, GC: ptr(`{"dryRun":true,"minAge":null}`)}),
	"docker-gc-build-cache": docker(protocol.DockerRequest{Op: protocol.DockerOpGCBuildCache, GC: ptr(
		`{"dryRun":false,"keepStorageBytes":10000000000,"builderKeepStorageBytes":20000000000}`)}),
	"docker-gc-without-request": docker(protocol.DockerRequest{Op: protocol.DockerOpGCVolumes}),

	"exec-start": {frame: protocol.BuildExec(goldenRequest, "START", goldenLease, ptr("e1"), []string{"bash", "-c", "./mvnw -B verify"},
		map[string]string{"QITS_TOKEN": "qits_tok_X", "MAVEN_OPTS": "-Xmx2g"}, ptr("/work/rel-qrels-rr-1"), nil, ptr("rel-qrels-rr-1"), ptr(true), nil, true)},
	"exec-states":   {frame: protocol.BuildExec(goldenRequest, "STATES", goldenLease, nil, nil, nil, nil, nil, nil, nil, []string{"e1", "e2"}, false)},
	"exec-log-page": {frame: protocol.BuildExec(goldenRequest, "LOG_PAGE", goldenLease, ptr("e1"), nil, nil, nil, ptr(int64(4096)), nil, nil, nil, false)},
	"exec-cancel":   {frame: protocol.BuildExec(goldenRequest, "CANCEL", goldenLease, ptr("e1"), nil, nil, nil, nil, nil, nil, nil, false)},

	"image-build-begin": {frame: protocol.BuildImageBuild(goldenRequest, protocol.ImageBuildOpBegin, goldenLease, "image-qits-ci-service", ptr("qits/qits-ci-service"))},
	"image-build-end":   {frame: protocol.BuildImageBuild(goldenRequest, protocol.ImageBuildOpEnd, goldenLease, "image-qits-ci-service", nil)},
}

// notSent is the golden frames of a type this service sends, in a form it does not.
var notSent = map[string]string{
	"health-check-without-request-id": "this service names every health check",
}

func TestEveryFrameThisServiceSendsIsTheGoldenFrame(t *testing.T) {
	golden := testkit.GoldenFrames(t)
	for name, want := range golden {
		typ, _ := want["type"].(string)
		s, ok := sent[name]
		switch {
		case ok:
			t.Run(name, func(t *testing.T) {
				raw, err := protocol.Encode(s.frame)
				if err != nil {
					t.Fatal(err)
				}
				testkit.CheckFrame(t, raw, want, s.differs)
			})
		case typ == protocol.TypeAck, typ == protocol.TypeEstate: // internal/targets
		case received[typ] != nil, notSpoken[typ] != "", notSent[name] != "":
		default:
			t.Errorf("golden frame %s (%s) is neither decoded nor sent here", name, typ)
		}
	}
	for name := range sent {
		if golden[name] == nil {
			t.Errorf("no golden frame %s: the runners know none", name)
		}
	}
}

// Both ways: a frame type of the runners this service has no constant for, and one of its own no
// runner has.
func TestBothSidesKnowTheSameFrameTypes(t *testing.T) {
	want := testkit.GoldenValues(t, func(f map[string]any) []any { return []any{f["type"]} })
	got := testkit.StringConsts(t, ".", "Type")
	for typ, why := range notSpoken {
		if slices.Contains(got, typ) {
			t.Errorf("%s has a constant here, take it off notSpoken (%s)", typ, why)
		}
		got = append(got, typ)
	}
	slices.Sort(got)
	if !slices.Equal(got, want) {
		t.Fatalf("frame types here and in notSpoken\n%v\nof the golden frames\n%v", got, want)
	}
}
