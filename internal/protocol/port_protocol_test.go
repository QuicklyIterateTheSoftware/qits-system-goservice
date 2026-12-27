package protocol

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"qits.wohlben.eu/qits-system-goservice/internal/apigen"
)

// roundTrip encodes a frame and decodes it back the way the socket reads it, so every builder is
// checked against the wire and not only its map.
func roundTrip(t *testing.T, frame map[string]any) Envelope {
	t.Helper()
	raw, err := Encode(frame)
	if err != nil {
		t.Fatalf("encode %v: %v", frame, err)
	}
	env, err := DecodeEnvelope(raw)
	if err != nil {
		t.Fatalf("decode %s: %v", raw, err)
	}
	return env
}

func TestDecodeEnvelopeRefusesMalformedFrames(t *testing.T) {
	for _, c := range []struct {
		name, in, want string
	}{
		{"not json", `{"type":`, "malformed JSON frame"},
		{"an array", `[1,2]`, "malformed JSON frame"},
		{"no type", `{"slots":4}`, "no 'type' field"},
		{"empty type", `{"type":""}`, "no 'type' field"},
		{"non-string type", `{"type":7}`, "no 'type' field"},
	} {
		t.Run(c.name, func(t *testing.T) {
			_, err := DecodeEnvelope([]byte(c.in))
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("DecodeEnvelope(%s) err = %v, want %q", c.in, err, c.want)
			}
		})
	}
	env, err := DecodeEnvelope([]byte(`{"type":"heartbeat","x":1}`))
	if err != nil || env.Type != TypeHeartbeat || env.Raw["x"] != float64(1) {
		t.Fatalf("env = %+v, err = %v", env, err)
	}
}

func TestEncodeRefusesAnUnencodableFrame(t *testing.T) {
	if _, err := Encode(map[string]any{"type": "x", "bad": make(chan int)}); err == nil {
		t.Fatal("Encode carried a channel")
	}
}

func TestDecodeHello(t *testing.T) {
	env := roundTrip(t, map[string]any{
		"type":              TypeHello,
		"runnerVersion":     "2026.1201.1",
		"capabilityVersion": 1,
		"slots":             6,
		"capabilities":      map[string]any{"kvm": true},
		HeldField:           []any{"l1", nil, "l2"},
		"credentialVolume":  "vol-top",
	})
	h := DecodeHello(env.Raw)
	if h.RunnerVersion != "2026.1201.1" || h.CapabilityVersion != 1 || h.Slots != 6 {
		t.Fatalf("hello = %+v", h)
	}
	if h.Capabilities["kvm"] != true {
		t.Fatalf("capabilities = %v", h.Capabilities)
	}
	if !reflect.DeepEqual(h.HeldLeases, []string{"l1", "l2"}) {
		t.Fatalf("held = %v, want the non-null entries", h.HeldLeases)
	}
	if h.CredentialVolume != "vol-top" {
		t.Fatalf("credentialVolume = %q", h.CredentialVolume)
	}

	// An older runner names the credential volume among its capabilities only.
	old := DecodeHello(map[string]any{"type": TypeHello, "capabilities": map[string]any{"credentialVolume": "vol-cap"}})
	if old.CredentialVolume != "vol-cap" {
		t.Fatalf("credentialVolume from capabilities = %q", old.CredentialVolume)
	}
	bare := DecodeHello(map[string]any{"type": TypeHello})
	if bare.Slots != 0 || bare.Capabilities != nil || len(bare.HeldLeases) != 0 || bare.HeldLeases == nil || bare.CredentialVolume != "" {
		t.Fatalf("bare hello = %+v", bare)
	}
}

func TestDecodeInventoryEveryField(t *testing.T) {
	env := roundTrip(t, map[string]any{
		"type": TypeInventory,
		"leases": []any{map[string]any{
			"leaseId": "l1", "state": "EXITED", "specHash": "h1", "exitCode": 137, "detail": "oom",
			"oomKills": 2, "oomEvents": 3, "memoryPeakBytes": 4096, "oomKilled": true,
			"resolvers": []any{"10.0.0.1"}, "resolversStale": false, "memoryLimitBytes": 8192,
			"memoryLimitGeneration": 4, "digest": "sha256:abc",
		}, map[string]any{"leaseId": "l2", "state": "RUNNING", "resolvers": nil}},
		"volumes": []any{"v1"},
		"node": map[string]any{
			"nodeOomKills": 1, "kernelOomKills": 2, "memoryMaxBytes": 3, "memoryTotalBytes": 4,
			"builderMemoryBytes": 5, "builderConcurrentBuilds": 6, "memoryAvailableBytes": 7,
			"swapTotalBytes": 8, "swapFreeBytes": 9, "memoryPressureFullAvg300": 0.5,
			"cpuCount": 16, "cpuLoad1": 1.25,
			"cpuPressureSomeAvg10": 12.5, "ioPressureFullAvg60": 0,
		},
	})
	inv, err := DecodeInventory(env.Raw)
	if err != nil {
		t.Fatalf("decode: %v", err)
	}
	if len(inv.Leases) != 2 || !reflect.DeepEqual(inv.Volumes, []string{"v1"}) {
		t.Fatalf("inventory = %+v", inv)
	}
	a := inv.Leases[0]
	if a.LeaseID != "l1" || a.State != "EXITED" || *a.SpecHash != "h1" || *a.ExitCode != 137 || *a.Detail != "oom" ||
		*a.OomKills != 2 || *a.OomEvents != 3 || *a.MemoryPeakBytes != 4096 || !*a.OomKilled ||
		!a.HasResolvers || !reflect.DeepEqual(a.Resolvers, []string{"10.0.0.1"}) || *a.ResolversStale ||
		*a.MemoryLimitBytes != 8192 || *a.MemoryLimitGeneration != 4 || *a.Digest != "sha256:abc" {
		t.Fatalf("lease a = %+v", a)
	}
	// A null resolvers list is "not reported", not "reported empty".
	if b := inv.Leases[1]; b.HasResolvers || b.SpecHash != nil || b.ExitCode != nil || b.OomKilled != nil {
		t.Fatalf("lease b = %+v", b)
	}
	n := inv.Node
	if n == nil || *n.NodeOomKills != 1 || *n.KernelOomKills != 2 || *n.MemoryMaxBytes != 3 || *n.MemoryTotalBytes != 4 ||
		*n.BuilderMemoryBytes != 5 || *n.BuilderConcurrentBuilds != 6 || *n.MemoryAvailableBytes != 7 ||
		*n.SwapTotalBytes != 8 || *n.SwapFreeBytes != 9 || *n.MemoryPressureFullAvg300 != 0.5 ||
		*n.CPUCount != 16 || *n.CPULoad1 != 1.25 ||
		n.CPUPressureSomeAvg10 == nil || *n.CPUPressureSomeAvg10 != 12.5 ||
		n.IOPressureFullAvg60 == nil || *n.IOPressureFullAvg60 != 0 {
		t.Fatalf("node = %+v", n)
	}

	// An older runner leaves the pressures out, which is "not reported", not zero (qits-4386).
	older, err := DecodeInventory(map[string]any{"leases": []any{}, "node": map[string]any{"cpuLoad1": 1.25}})
	if err != nil || older.Node == nil || older.Node.CPUPressureSomeAvg10 != nil || older.Node.IOPressureFullAvg60 != nil {
		t.Fatalf("older runner's node = %+v, %v", older.Node, err)
	}

	empty, err := DecodeInventory(map[string]any{"leases": []any{}})
	if err != nil || empty.Node != nil || len(empty.Leases) != 0 || empty.Volumes == nil {
		t.Fatalf("empty inventory = %+v, %v", empty, err)
	}
}

func TestDecodeInventoryValidation(t *testing.T) {
	for _, c := range []struct {
		name string
		in   map[string]any
		want string
	}{
		{"no leases", map[string]any{}, "missing leases list"},
		{"leases not a list", map[string]any{"leases": "x"}, "missing leases list"},
		{"entry not an object", map[string]any{"leases": []any{"l1"}}, "not an object"},
		{"entry without id", map[string]any{"leases": []any{map[string]any{"state": "RUNNING"}}}, "missing leaseId or state"},
		{"entry without state", map[string]any{"leases": []any{map[string]any{"leaseId": "l1"}}}, "missing leaseId or state"},
	} {
		t.Run(c.name, func(t *testing.T) {
			if _, err := DecodeInventory(c.in); err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("err = %v, want %q", err, c.want)
			}
		})
	}
}

func TestDecodeNodeUsage(t *testing.T) {
	env := roundTrip(t, map[string]any{
		"type": TypeUsage, "cpuBusyPercent": 42.5, "cpuCount": 16, "memoryTotalBytes": int64(32) << 30,
		"memoryAvailableBytes": 7, "diskTotalBytes": 100, "diskUsedBytes": 40,
	})
	u := DecodeNodeUsage(env.Raw)
	if *u.CPUBusyPercent != 42.5 || *u.CPUCount != 16 || *u.MemoryTotalBytes != int64(32)<<30 ||
		*u.MemoryAvailableBytes != 7 || *u.DiskTotalBytes != 100 || *u.DiskUsedBytes != 40 {
		t.Fatalf("usage = %+v", u)
	}
	if none := DecodeNodeUsage(map[string]any{}); none.CPUBusyPercent != nil || none.CPUCount != nil || none.DiskUsedBytes != nil {
		t.Fatalf("empty usage = %+v", none)
	}
}

func TestDecodeLoginStateNormalisesEachHarness(t *testing.T) {
	for _, c := range []struct{ in, want string }{
		{"PRESENT", "PRESENT"}, {" present ", "PRESENT"}, {"absent", "ABSENT"}, {"", "UNKNOWN"}, {"maybe", "UNKNOWN"},
	} {
		got := DecodeLoginState(map[string]any{"claude": c.in, "kimi": c.in, "agy": c.in})
		if got.Claude != c.want || got.Kimi != c.want || got.Agy != c.want {
			t.Errorf("login %q = %+v, want %s", c.in, got, c.want)
		}
	}
	got := DecodeLoginState(map[string]any{"claude": "PRESENT", "checkedAt": "2026-12-01T00:00:00Z", "volume": "v"})
	if got.Kimi != "UNKNOWN" || got.Agy != "UNKNOWN" || got.CheckedAt != "2026-12-01T00:00:00Z" || got.Volume != "v" {
		t.Fatalf("login = %+v", got)
	}
}

func TestDecodeHealthChecked(t *testing.T) {
	env := roundTrip(t, map[string]any{
		"type": TypeHealthChecked, "requestId": "r1", "ok": false, "detail": "docker down",
		"checks": []any{
			map[string]any{"name": "docker", "ok": false, "detail": "no socket"},
			"garbage",
			map[string]any{"name": "dialback", "ok": true},
		},
	})
	rep := DecodeHealthChecked(env.Raw)
	if rep.RequestID != "r1" || rep.OK || rep.Detail == nil || *rep.Detail != "docker down" {
		t.Fatalf("report = %+v", rep)
	}
	if len(rep.Checks) != 2 || rep.Checks[0].Name != "docker" || rep.Checks[0].OK || *rep.Checks[0].Detail != "no socket" ||
		rep.Checks[1].Name != "dialback" || !rep.Checks[1].OK || rep.Checks[1].Detail != nil {
		t.Fatalf("checks = %+v", rep.Checks)
	}
	// An "ok" the runner spelled as anything but a boolean is not ok.
	if r := DecodeHealthChecked(map[string]any{"ok": "true"}); r.OK || r.Checks == nil {
		t.Fatalf("stringly ok = %+v", r)
	}
}

func TestDecodeSignInProgress(t *testing.T) {
	env := roundTrip(t, map[string]any{
		"type": TypeSignInProgress, "signInId": "s1", "harness": "claude", "state": "awaiting_code",
		"url": "https://claude.ai/x", "userCode": "ABCD", "detail": "d",
	})
	p, err := DecodeSignInProgress(env.Raw)
	if err != nil {
		t.Fatalf("decode: %v", err)
	}
	if p.SignInID != "s1" || p.Harness != "claude" || p.State != "AWAITING_CODE" || *p.URL != "https://claude.ai/x" || *p.UserCode != "ABCD" || *p.Detail != "d" {
		t.Fatalf("progress = %+v", p)
	}
	for _, m := range []map[string]any{{"state": "X"}, {"signInId": "s1"}} {
		if _, err := DecodeSignInProgress(m); err == nil || !strings.Contains(err.Error(), "missing signInId or state") {
			t.Errorf("DecodeSignInProgress(%v) err = %v", m, err)
		}
	}
}

func TestDecodeDockerResult(t *testing.T) {
	env := roundTrip(t, map[string]any{
		"type": TypeDockerResult, "requestId": "r1", "status": "failed", "body": "[]", "truncated": true,
		"exitCode": 1, "stderr": "boom",
	})
	r, err := DecodeDockerResult(env.Raw)
	if err != nil {
		t.Fatalf("decode: %v", err)
	}
	if r.RequestID != "r1" || r.Status != "FAILED" || *r.Body != "[]" || !r.Truncated || *r.ExitCode != 1 || *r.Stderr != "boom" {
		t.Fatalf("result = %+v", r)
	}
	for _, m := range []map[string]any{{"status": "OK"}, {"requestId": "r1"}} {
		if _, err := DecodeDockerResult(m); err == nil || !strings.Contains(err.Error(), "missing requestId or status") {
			t.Errorf("DecodeDockerResult(%v) err = %v", m, err)
		}
	}
}

func TestDecodeExecResult(t *testing.T) {
	env := roundTrip(t, map[string]any{
		"type": TypeExecResult, "requestId": "r1", "status": "ok", "detail": "d", "text": "hi", "offset": 16, "more": true,
		"execs": []any{
			map[string]any{"execId": "e1", "state": "exited", "exitCode": 0, "oomKilled": false, "detail": "done"},
			42,
		},
	})
	r, err := DecodeExecResult(env.Raw)
	if err != nil {
		t.Fatalf("decode: %v", err)
	}
	if r.RequestID != "r1" || r.Status != "OK" || *r.Detail != "d" || *r.Text != "hi" || *r.Offset != 16 || !r.More {
		t.Fatalf("result = %+v", r)
	}
	if len(r.Execs) != 1 || r.Execs[0].ExecID != "e1" || r.Execs[0].State != "EXITED" || *r.Execs[0].ExitCode != 0 || *r.Execs[0].OomKilled || *r.Execs[0].Detail != "done" {
		t.Fatalf("execs = %+v", r.Execs)
	}
	if bare, err := DecodeExecResult(map[string]any{"requestId": "r", "status": "OK"}); err != nil || bare.Execs == nil || len(bare.Execs) != 0 {
		t.Fatalf("bare = %+v, %v", bare, err)
	}
	for _, m := range []map[string]any{{"status": "OK"}, {"requestId": "r1"}} {
		if _, err := DecodeExecResult(m); err == nil || !strings.Contains(err.Error(), "missing requestId or status") {
			t.Errorf("DecodeExecResult(%v) err = %v", m, err)
		}
	}
}

func TestDecodeExecExited(t *testing.T) {
	env := roundTrip(t, map[string]any{
		"type": TypeExecExited, "leaseId": "l1", "execId": "e1", "state": "exited", "exitCode": 137, "oomKilled": true, "detail": "oom",
	})
	e, err := DecodeExecExited(env.Raw)
	if err != nil {
		t.Fatalf("decode: %v", err)
	}
	if e.LeaseID != "l1" || e.Report.ExecID != "e1" || e.Report.State != "EXITED" || *e.Report.ExitCode != 137 || !*e.Report.OomKilled || *e.Report.Detail != "oom" {
		t.Fatalf("exited = %+v", e)
	}
	for _, m := range []map[string]any{
		{"execId": "e", "state": "s"}, {"leaseId": "l", "state": "s"}, {"leaseId": "l", "execId": "e"},
	} {
		if _, err := DecodeExecExited(m); err == nil || !strings.Contains(err.Error(), "missing leaseId, execId or state") {
			t.Errorf("DecodeExecExited(%v) err = %v", m, err)
		}
	}
}

func TestBuildAck(t *testing.T) {
	ack := roundTrip(t, BuildAck(4, []string{"l1"}, map[string]any{"slotImages": map[string]any{"workspace": "img"}}))
	if ack.Type != TypeAck || ack.Raw["capabilityVersion"] != float64(CapabilityVersion) || ack.Raw["slots"] != float64(4) {
		t.Fatalf("ack = %v", ack.Raw)
	}
	if !reflect.DeepEqual(ack.Raw[AdoptedField], []any{"l1"}) {
		t.Fatalf("adopted = %v", ack.Raw[AdoptedField])
	}
	if ack.Raw["slotImages"].(map[string]any)["workspace"] != "img" {
		t.Fatalf("extension lost: %v", ack.Raw)
	}
	// A nil adopted list is left off the wire; an empty one is sent empty.
	if _, has := BuildAck(0, nil, nil)[AdoptedField]; has {
		t.Fatal("nil adopted list was sent")
	}
	if got := roundTrip(t, BuildAck(0, []string{}, nil)).Raw[AdoptedField]; !reflect.DeepEqual(got, []any{}) {
		t.Fatalf("empty adopted = %v", got)
	}
}

func TestOutboundBuilders(t *testing.T) {
	for _, c := range []struct {
		frame map[string]any
		want  map[string]any
	}{
		{BuildHeartbeat(), map[string]any{"type": "heartbeat"}},
		{BuildUpgrade("2026.1", "reg/img:2026.1", "abc"), map[string]any{"type": "upgrade", "version": "2026.1", "image": "reg/img:2026.1", "sha256": "abc"}},
		{BuildRetire("gone", "DELETED"), map[string]any{"type": "retire", "reason": "gone", "kind": "DELETED"}},
		// SUPERSEDED is the runner's default and an empty kind names none: neither is sent.
		{BuildRetire("old", "SUPERSEDED"), map[string]any{"type": "retire", "reason": "old"}},
		{BuildRetire("old", ""), map[string]any{"type": "retire", "reason": "old"}},
		{BuildQuarantined("unhealthy", "2026-12-01T00:00:00Z"), map[string]any{"type": "quarantined", "reason": "unhealthy", "since": "2026-12-01T00:00:00Z"}},
		{BuildReinstated("op"), map[string]any{"type": "reinstated", "by": "op"}},
		{BuildProbeLogin(), map[string]any{"type": "probeLogin"}},
		{BuildHealthCheck("r1"), map[string]any{"type": "healthCheck", "requestId": "r1"}},
		{BuildSignIn("s1", "claude", false), map[string]any{"type": "signIn", "signInId": "s1", "harness": "claude"}},
		{BuildSignIn("s1", "claude", true), map[string]any{"type": "signIn", "signInId": "s1", "harness": "claude", "renew": true}},
		{BuildSignInCode("s1", "123"), map[string]any{"type": "signInCode", "signInId": "s1", "code": "123"}},
		{BuildSignInCancel("s1"), map[string]any{"type": "signInCancel", "signInId": "s1"}},
	} {
		if got := roundTrip(t, c.frame).Raw; !reflect.DeepEqual(got, c.want) {
			t.Errorf("frame = %v, want %v", got, c.want)
		}
	}
}

func TestBuildDockerCarriesEveryArgument(t *testing.T) {
	name, tail, since, timeout := "c1", 50, "10m", 30
	got := roundTrip(t, BuildDocker("r1", "LOGS", &name, &tail, &since, []string{"ps", "-a"}, &timeout)).Raw
	want := map[string]any{
		"type": "docker", "requestId": "r1", "op": "LOGS", "name": "c1", "tail": float64(50), "since": "10m",
		"argv": []any{"ps", "-a"}, "timeoutSeconds": float64(30), "gc": nil,
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("docker = %v, want %v", got, want)
	}
	// A nil argv is null on the wire, never an empty list.
	if raw, _ := Encode(BuildDocker("r2", "PS", nil, nil, nil, nil, nil)); !strings.Contains(string(raw), `"argv":null`) {
		t.Fatalf("nil argv encoded as %s", raw)
	}
}

func TestBuildExec(t *testing.T) {
	execID, workdir, workKey := "e1", "/w", "wk"
	offset := int64(9)
	secret := true
	got := roundTrip(t, BuildExec("r1", "START", "l1", &execID, []string{"sh"}, map[string]string{"A": "b"}, &workdir, &offset, &workKey, &secret, []string{"e1", "e2"}, true)).Raw
	want := map[string]any{
		"type": "exec", "requestId": "r1", "op": "START", "leaseId": "l1", "execId": "e1", "argv": []any{"sh"},
		"env": map[string]any{"A": "b"}, "workdir": "/w", "offset": float64(9), "workVolume": "wk", "secretEnv": true,
		"execIds": []any{"e1", "e2"}, "secretFiles": true,
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("exec = %v\nwant %v", got, want)
	}
	// Defaults: env is an empty object, argv and execIds null, secretFiles absent.
	bare := roundTrip(t, BuildExec("r2", "LIST", "l1", nil, nil, nil, nil, nil, nil, nil, []string{}, false)).Raw
	if !reflect.DeepEqual(bare["env"], map[string]any{}) || bare["argv"] != nil || bare["execIds"] != nil || bare["execId"] != nil {
		t.Fatalf("bare exec = %v", bare)
	}
	if _, has := bare["secretFiles"]; has {
		t.Fatalf("secretFiles sent when false: %v", bare)
	}
}

// EstateFrameTest (Java): a running entry keeps its spec, an ended one carries none, and both
// survive the wire; nil lists go out as empty lists, never null.
func TestBuildEstateSurvivesTheWire(t *testing.T) {
	running := map[string]any{"leaseId": "l1", "desired": "RUNNING", "spec": map[string]any{"env": map[string]any{"QITS_RELEASE_STEP": "script"}}, "specHash": "hash-1"}
	ended := map[string]any{"leaseId": "l2", "desired": "ENDED", "spec": nil, "specHash": nil, "workVolume": "rel-a-rr-1"}
	env := roundTrip(t, BuildEstate([]map[string]any{running, ended}, []string{"p"}, []string{"w"}, []string{"v"}, apigen.HostCleanupNode.String()))
	if env.Type != TypeEstate {
		t.Fatalf("type = %s", env.Type)
	}
	leases := env.Raw["leases"].([]any)
	first, second := leases[0].(map[string]any), leases[1].(map[string]any)
	if first["specHash"] != "hash-1" || first["spec"].(map[string]any)["env"].(map[string]any)["QITS_RELEASE_STEP"] != "script" {
		t.Fatalf("running entry = %v", first)
	}
	if second["spec"] != nil || second["specHash"] != nil || second["workVolume"] != "rel-a-rr-1" || second["desired"] != "ENDED" {
		t.Fatalf("ended entry = %v", second)
	}
	if !reflect.DeepEqual(env.Raw["purges"], []any{"p"}) || !reflect.DeepEqual(env.Raw["warmImages"], []any{"w"}) ||
		!reflect.DeepEqual(env.Raw["workVolumes"], []any{"v"}) || env.Raw["hostCleanup"] != "NODE" {
		t.Fatalf("estate = %v", env.Raw)
	}
	raw, _ := Encode(BuildEstate(nil, nil, nil, nil, ""))
	var m map[string]any
	_ = json.Unmarshal(raw, &m)
	for _, k := range []string{"leases", "purges", "warmImages", "workVolumes"} {
		if !reflect.DeepEqual(m[k], []any{}) {
			t.Errorf("%s = %v, want []", k, m[k])
		}
	}
}

func TestIsSecretKey(t *testing.T) {
	for name, want := range map[string]bool{
		"GITHUB_TOKEN": true, "db_password": true, "PASSWD": true, "AWS_CREDENTIALS": true, "ssh_private_key": true,
		"OPENAI_API_KEY": true, "AUTHORIZATION": true, "MY_SECRET": true, "PATH": false, "HOME": false, "": false,
	} {
		if got := IsSecretKey(name); got != want {
			t.Errorf("IsSecretKey(%q) = %v, want %v", name, got, want)
		}
	}
}

// The decoders read numbers however they reach them: float64 from JSON, int or int64 from a
// frame built in process; any other kind is absent, never a panic.
func TestNumericHelpersAcceptEveryNumberKind(t *testing.T) {
	m := map[string]any{"f": float64(3), "i": 4, "i64": int64(5), "s": "6", "b": true, "n": nil}
	for k, want := range map[string]int{"f": 3, "i": 4, "i64": 5} {
		if p := intPtr(m, k); p == nil || *p != want {
			t.Errorf("intPtr(%s) = %v", k, p)
		}
		if p := int64Ptr(m, k); p == nil || *p != int64(want) {
			t.Errorf("int64Ptr(%s) = %v", k, p)
		}
		if p := float64Ptr(m, k); p == nil || *p != float64(want) {
			t.Errorf("float64Ptr(%s) = %v", k, p)
		}
	}
	for _, k := range []string{"s", "n", "missing"} {
		if intPtr(m, k) != nil || int64Ptr(m, k) != nil || float64Ptr(m, k) != nil {
			t.Errorf("%s read as a number", k)
		}
	}
	if intVal(m, "s") != 0 || intVal(m, "i") != 4 {
		t.Error("intVal")
	}
	if boolPtr(m, "s") != nil || boolPtr(m, "n") != nil || !boolVal(m, "b") {
		t.Error("bool helpers")
	}
	// A non-string scalar is printed rather than dropped.
	if str(m, "i") != "4" || str(m, "n") != "" || *strPtr(m, "f") != "3" || strPtr(m, "n") != nil {
		t.Errorf("str helpers: %q %q", str(m, "i"), *strPtr(m, "f"))
	}
	if got := stringList(map[string]any{"l": []any{1, "a", nil}}, "l"); !reflect.DeepEqual(got, []string{"1", "a"}) {
		t.Errorf("stringList = %v", got)
	}
	if got := stringList(map[string]any{"l": "a"}, "l"); got == nil || len(got) != 0 {
		t.Errorf("stringList of a scalar = %v", got)
	}
}

func TestDecodeImageBuildResult(t *testing.T) {
	for _, bad := range []map[string]any{{}, {"requestId": "r"}, {"status": "OK"}} {
		if _, err := DecodeImageBuildResult(bad); err == nil {
			t.Errorf("%v decodes", bad)
		}
	}
	// A blank address is none.
	r, err := DecodeImageBuildResult(map[string]any{"requestId": "r", "status": "ok", "address": " ", "detail": "why"})
	if err != nil || r.Status != "OK" || r.Address != nil || *r.Detail != "why" {
		t.Errorf("result = %+v, %v", r, err)
	}
}
