package targets

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"qits.wohlben.eu/qits-system-goservice/internal/apigen"
	"qits.wohlben.eu/qits-system-goservice/internal/syserr"
)

// Slot types, lease states, docker sizes and lease specs, ported from the Java LeaseSpecsTest and
// DockerSizes cases of TargetAllocatorTest.

func TestAllocSlotTypesAndLeaseStatesParseAsJava(t *testing.T) {
	for _, s := range []string{" workspace ", "Release", "image_build"} {
		if _, ok := ParseSlotType(s); !ok {
			t.Errorf("ParseSlotType(%q) refused", s)
		}
	}
	for _, s := range []string{"CI", "AGENT", "DESK", "desk", ""} {
		if _, ok := ParseSlotType(s); ok {
			t.Errorf("ParseSlotType(%q) accepted", s)
		}
	}
	occupying := map[string]bool{apigen.ListLeasesStateGranted.String(): true, apigen.ListLeasesStateRunning.String(): true, apigen.ListLeasesStateEnding.String(): true}
	for _, s := range []string{"queued", "GRANTED", "running", "EXITED", "failed", "ENDING", "ended"} {
		st, ok := ParseLeaseState(s)
		if !ok {
			t.Fatalf("ParseLeaseState(%q) refused", s)
		}
		if Occupying(st) != occupying[st] {
			t.Errorf("%s occupying = %v", st, Occupying(st))
		}
	}
	if _, ok := ParseLeaseState("LOST"); ok {
		t.Error("an unknown state is refused")
	}
	if !NeedsSignIn(apigen.SlotTypeWorkspace.String()) || !NeedsSignIn(PoolDesk) || NeedsSignIn(apigen.SlotTypeRelease.String()) || NeedsSignIn(apigen.SlotTypeImageBuild.String()) {
		t.Error("only workspace and desk need a sign-in")
	}
}

func TestAllocDockerSizesAreBinaryUnits(t *testing.T) {
	parse := []struct {
		in   string
		want int64
		ok   bool
	}{
		{"1t", 1 << 40, true},
		{"1.5g", 3 << 29, true},
		{"10b", 10, true},
		{"10mb", 10 << 20, true},
		{" 2 G ", 2 << 30, true},
		{"-1g", 0, false},
		{"1x", 0, false},
	}
	for _, c := range parse {
		if got, ok := ParseDockerSize(c.in); got != c.want || ok != c.ok {
			t.Errorf("ParseDockerSize(%q) = %d, %v", c.in, got, ok)
		}
	}
	format := map[int64]string{0: "0b", -1: "0b", 6 << 30: "6g", 512 << 20: "512m", 128 << 10: "128k", 1500: "1500b"}
	for in, want := range format {
		if got := FormatDockerSize(in); got != want {
			t.Errorf("FormatDockerSize(%d) = %q, want %q", in, got, want)
		}
	}
	charges := map[string]int64{
		``:              0,
		`not json`:      0,
		`{"image":"x"}`: 0,
		`{"image":"x","limits":{"memorySwap":"8g"}}`: 0,
		`{"limits":{"memory":"lots"}}`:               0,
		`{"limits":{"memory":"6g"}}`:                 6 << 30,
	}
	for in, want := range charges {
		if got := ChargeOfSpec([]byte(in)); got != want {
			t.Errorf("ChargeOfSpec(%s) = %d, want %d", in, got, want)
		}
	}
}

func allocSpec(t *testing.T, text string) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal([]byte(text), &m); err != nil {
		t.Fatalf("spec %s: %v", text, err)
	}
	return m
}

func allocWantBadRequest(t *testing.T, err error, contains string) {
	t.Helper()
	se, ok := err.(*syserr.Error)
	if !ok || se.Status != http.StatusBadRequest || !strings.Contains(se.Message, contains) {
		t.Fatalf("error %v, want 400 containing %q", err, contains)
	}
}

func TestAllocASpecIsCheckedBeforeItIsHashed(t *testing.T) {
	images := []string{"registry.qits.example.eu/qits/workspace", "registry.qits.example.eu/qits/release", "qits/project-agent", ""}
	ok := []string{
		`{"image":"registry.qits.example.eu/qits/workspace:2026.1","project":"p-1"}`,
		`{"image":"registry.qits.example.eu/qits/workspace@sha256:abc","project":"p-1"}`,
		// A registry host is stripped before the repository is compared.
		`{"image":"localhost/qits/project-agent:1","project":"p-1"}`,
		`{"image":"registry.example:5000/qits/project-agent:1","project":"p-1"}`,
	}
	for _, text := range ok {
		if _, _, _, err := ValidateSpec(allocSpec(t, text), apigen.SlotTypeWorkspace.String(), images); err != nil {
			t.Errorf("%s: %v", text, err)
		}
	}
	_, _, _, err := ValidateSpec(nil, apigen.SlotTypeWorkspace.String(), images)
	allocWantBadRequest(t, err, "A lease needs a spec object")
	_, _, _, err = ValidateSpec(allocSpec(t, `{"image":"  "}`), apigen.SlotTypeWorkspace.String(), images)
	allocWantBadRequest(t, err, "spec.image is required")
	_, _, _, err = ValidateSpec(allocSpec(t, `{"image":"docker.io/library/alpine:3"}`), apigen.SlotTypeWorkspace.String(), images)
	allocWantBadRequest(t, err, "not an allowed slot image")
	_, _, _, err = ValidateSpec(allocSpec(t, `{"image":"qits/workspace:1","limits":{"memory":"lots"}}`), apigen.SlotTypeWorkspace.String(), nil)
	allocWantBadRequest(t, err, "spec.limits.memory is not a valid docker size: lots")
	_, _, _, err = ValidateSpec(allocSpec(t, `{"image":"qits/workspace:1","env":{"QITS_RELEASE_IMAGE_BUILDER":"docker"}}`), apigen.SlotTypeRelease.String(), nil)
	allocWantBadRequest(t, err, "QITS_RELEASE_IMAGE_BUILDER")
	_, _, _, err = ValidateSpec(allocSpec(t, `{"image":"qits/workspace:1","env":{"QITS_RELEASE_IMAGE_BUILDER":"rootless-buildkit"}}`), apigen.SlotTypeWorkspace.String(), nil)
	allocWantBadRequest(t, err, "QITS_RELEASE_IMAGE_BUILDER")
	if _, _, _, err := ValidateSpec(allocSpec(t, `{"image":"qits/workspace:1","env":{"QITS_RELEASE_IMAGE_BUILDER":"rootless-buildkit"}}`), apigen.SlotTypeRelease.String(), nil); err != nil {
		t.Fatalf("the rootless builder on a RELEASE lease: %v", err)
	}
	_, _, _, err = ValidateSpec(map[string]any{"image": "qits/workspace:1", "project": "p-1", "x": func() {}}, apigen.SlotTypeWorkspace.String(), nil)
	allocWantBadRequest(t, err, "could not be encoded")
}

func TestAllocTheHashIsTheCanonicalForm(t *testing.T) {
	hash := func(text string) string {
		_, _, h, err := ValidateSpec(allocSpec(t, text), apigen.SlotTypeRelease.String(), nil)
		if err != nil {
			t.Fatalf("%s: %v", text, err)
		}
		return h
	}
	if hash(`{"image":"a:1","a":1,"b":{"d":2,"c":3}}`) != hash(`{"b":{"c":3,"d":2},"a":1,"image":"a:1"}`) {
		t.Fatal("key order changes the hash")
	}
	if hash(`{"image":"a:1","a":1}`) == hash(`{"image":"a:1","a":2}`) {
		t.Fatal("a value does not change the hash")
	}
	if SpecHash([]byte(`{}`)) != "44136fa355b3678a1146ad16f7e8649e94fb4fc21fe77e8310c060f61caaff8a" {
		t.Fatal("SpecHash is the sha-256 of the canonical form")
	}
}

func TestAllocAReleaseRequestLeaseTakesAMountPolicy(t *testing.T) {
	release := func(policy string) string {
		s := `{"image":"registry.qits.example.eu/qits/release:1","env":{"QITS_TOKEN":"t"},"user":"1000"`
		if policy != "" {
			s += `,"mountPolicy":` + policy
		}
		return s + "}"
	}
	_, canon, withPolicy, err := ValidateSpec(allocSpec(t, release(`"GIT_READ_ONLY"`)), apigen.SlotTypeRelease.String(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if MountPolicyOf(canon) != "GIT_READ_ONLY" {
		t.Fatalf("mount policy of %s", canon)
	}
	_, canonWithout, without, _ := ValidateSpec(allocSpec(t, release("")), apigen.SlotTypeRelease.String(), nil)
	if withPolicy == without || MountPolicyOf(canonWithout) != "" {
		t.Fatal("a policy is part of the hash")
	}
	if _, _, _, err := ValidateSpec(allocSpec(t, release("null")), apigen.SlotTypeRelease.String(), nil); err != nil {
		t.Fatalf("an explicit null is no policy: %v", err)
	}
	if err := requireReadable(apigen.SlotTypeRelease.String(), canon, nil); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{`"STANDARD"`, `"ISOLATED"`, `"git_read_only"`, `"RW"`, `""`, `true`, `{}`} {
		allocWantBadRequest(t, requireReadable(apigen.SlotTypeRelease.String(), []byte(release(bad)), nil), "unknown spec.mountPolicy")
	}
	if MountPolicyOf(nil) != "" || MountPolicyOf([]byte("[")) != "" {
		t.Fatal("no spec, no policy")
	}
}

func TestAllocARedactedSpecKeepsEveryEnvKeyAndNoEnvValue(t *testing.T) {
	text := `{"image":"registry.qits.example.eu/qits/workspace:1","user":"1000:1000","limits":{"memory":"4g"},"env":{"QITS_TOKEN":"qits_tok_secret","PORT":8080}}`
	r := RedactSpec([]byte(text))
	env := r["env"].(map[string]any)
	if len(env) != 2 || env["QITS_TOKEN"] != "<redacted>" || env["PORT"] != "<redacted>" {
		t.Fatalf("env %v", env)
	}
	if r["user"] != "1000:1000" || r["image"] != "registry.qits.example.eu/qits/workspace:1" {
		t.Fatalf("the rest is kept: %v", r)
	}
	raw, _ := json.Marshal(r)
	if strings.Contains(string(raw), "qits_tok_secret") {
		t.Fatal("the secret leaked")
	}
	if RedactSpec(nil) != nil || RedactSpec([]byte("nope")) != nil {
		t.Fatal("no spec redacts to nothing")
	}
	if bare := RedactSpec([]byte(`{"image":"a:1","env":null}`)); bare["env"] != nil || bare["image"] != "a:1" {
		t.Fatalf("a spec without env redacts to itself: %v", bare)
	}
}

func TestAllocTheOwnerIsTheClientIDWithoutItsEnvironment(t *testing.T) {
	cases := []struct{ subject, env, want string }{
		{"dev-qits-ci", "dev", "qits-ci"},
		{"prod-qits-workspaces", "prod", "qits-workspaces"},
		{"qits-projects", "dev", "qits-projects"},
		{"dev-qits-agents", "dev", "qits-agents"},
		{"dev-", "dev", ""},
		{" ", "dev", ""},
		{"staging-qits-release", "", "qits-release"},
		{"test-other", "", "test-other"},
	}
	for _, c := range cases {
		if got := ResolveOwnerApp(c.subject, c.env); got != c.want {
			t.Errorf("ResolveOwnerApp(%q, %q) = %q, want %q", c.subject, c.env, got, c.want)
		}
	}
}

func TestAllocSecretEnvKeysAreKnownByTheirSegments(t *testing.T) {
	secret := []string{"QITS_TOKEN", "db-password", "aws.secret", "GH_APIKEY", "API_KEY", "private-key", "X_AUTH_HEADER", "BASIC_AUTH", "creds_credentials", "Authorization"}
	plain := []string{"PORT", "KEY", "MONKEY", "AUTHOR", "", "___", "HEADER", "KEY_ID"}
	for _, k := range secret {
		if !isSecretEnvKey(k) {
			t.Errorf("%q is a secret", k)
		}
	}
	for _, k := range plain {
		if isSecretEnvKey(k) {
			t.Errorf("%q is no secret", k)
		}
	}
	if !hasSecretEnvKey(map[string]string{"PORT": "1", "TOKEN": "x"}) || hasSecretEnvKey(map[string]string{"PORT": "1"}) {
		t.Error("hasSecretEnvKey")
	}
	if got := SortedKeys(map[string]int{"b": 1, "a": 2, "c": 3}); strings.Join(got, ",") != "a,b,c" {
		t.Errorf("SortedKeys = %v", got)
	}
}

func TestAllocTheSmallHelpers(t *testing.T) {
	if strOrEmpty(nil) != "" || int32OrZero(nil) != 0 || *parseInt32(7) != 7 || !*ptrBool(true) || *ptrInt32(3) != 3 {
		t.Fatal("helpers")
	}
	if strOrNil("") != nil || *strOrNil("x") != "x" || utcPtr(nil) != nil {
		t.Fatal("strOrNil / utcPtr")
	}
	if !SupportsReleaseIsolation([]byte(`{"releaseIsolation":true}`)) || SupportsReleaseIsolation(nil) || SupportsReleaseIsolation([]byte("{")) {
		t.Fatal("SupportsReleaseIsolation")
	}
	if RequiresOf(nil) != nil || RequiresOf([]byte("[")) != nil || strings.Join(RequiresOf([]byte(`{"requires":["kvm"]}`)), ",") != "kvm" {
		t.Fatal("RequiresOf")
	}
	if CapabilitiesOf([]byte("{")) != nil || CapabilitiesOf([]byte("{}")) != nil {
		t.Fatal("CapabilitiesOf")
	}
	if missingCapability([]byte(`{"kvm":true}`), []string{"kvm"}) != "" || missingCapability(nil, []string{"kvm"}) != "" || missingCapability([]byte(`{"kvm":false}`), []string{"kvm"}) != "kvm" {
		t.Fatal("missingCapability")
	}
	got := WaitsForCapabilities([]string{"kvm"}, []TargetSlots{{Name: "b", Capabilities: map[string]bool{"kvm": true}}, {Name: "a"}})
	if got != "waits for a target with kvm (connected: a=no, b=yes)" {
		t.Fatalf("WaitsForCapabilities = %q", got)
	}
}

// TestAllocASpecMayNotSetWhatTheSlotPolicyOwnsNorRunAsRoot is the regression of the port dropping
// the Java LeaseSpecs.requireShape refusals: the runner's SlotPolicy fails such a lease after it was
// granted a slot, so the door refuses it.
func TestAllocASpecMayNotSetWhatTheSlotPolicyOwnsNorRunAsRoot(t *testing.T) {
	for _, key := range []string{"HOME", "CLAUDE_CONFIG_DIR", "BUILDKIT_HOST"} {
		_, _, _, err := ValidateSpec(allocSpec(t, `{"image":"qits/workspace:1","env":{"`+key+`":"/x"}}`), apigen.SlotTypeWorkspace.String(), nil)
		se, ok := err.(*syserr.Error)
		if !ok || se.Status != http.StatusBadRequest || se.Code != "ENV_KEY_NOT_ALLOWED" || se.Message != "spec.env."+key+" is set by the slot's policy, not by a lease" {
			t.Errorf("%s: %v", key, err)
		}
	}
	// Keys the policy does not own, even close ones, are the lease's.
	if _, _, _, err := ValidateSpec(allocSpec(t, `{"image":"qits/workspace:1","env":{"HOME_DIR":"/x","home":"/y","QITS_TOKEN":"t"},"project":"p-1"}`), apigen.SlotTypeWorkspace.String(), nil); err != nil {
		t.Errorf("other keys: %v", err)
	}
	for _, user := range []string{`"0"`, `"0:0"`, `"000"`, `"0:1000"`, `"root"`, `"root:wheel"`, `" ROOT "`, `"Root:0"`, `0`} {
		_, _, _, err := ValidateSpec(allocSpec(t, `{"image":"qits/workspace:1","user":`+user+`,"project":"p-1"}`), apigen.SlotTypeWorkspace.String(), nil)
		se, ok := err.(*syserr.Error)
		if !ok || se.Status != http.StatusBadRequest || !strings.HasPrefix(se.Message, "A slot never runs as root (spec.user ") {
			t.Errorf("user %s: %v", user, err)
		}
	}
	for _, user := range []string{`"1000"`, `"1000:0"`, `"10"`, `"rooty"`, `1000`, `""`, `null`} {
		if _, _, _, err := ValidateSpec(allocSpec(t, `{"image":"qits/workspace:1","user":`+user+`,"project":"p-1"}`), apigen.SlotTypeWorkspace.String(), nil); err != nil {
			t.Errorf("user %s: %v", user, err)
		}
	}
	if u, ok := specUser(json.Number("00")); !ok || !RootUser(u) {
		t.Error("a json.Number user")
	}
	if _, ok := specUser(true); ok {
		t.Error("a bool is no user")
	}
}
