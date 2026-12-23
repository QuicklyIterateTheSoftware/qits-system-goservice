package targets_test

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"qits.wohlben.eu/qits-system-goservice/internal/config"
	"qits.wohlben.eu/qits-system-goservice/internal/targets"
)

func adhocSpecOf(t *testing.T, text string) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal([]byte(text), &m); err != nil {
		t.Fatalf("%s: %v", text, err)
	}
	return m
}

// refusedSpec asks for the spec at a create and as a new spec, and wants a 400 that shows no secret.
func (r *leaseRig) refusedSpec(id, name string, spec map[string]any) {
	r.t.Helper()
	in := adhocInput("refused")
	in.Spec = spec
	_, created := r.svc.CreateLease(r.ctx, adhocOwner, in)
	_, replaced := r.svc.ReplaceLeaseSpec(r.ctx, id, adhocOwner, spec)
	for at, err := range map[string]error{"create": created, "new spec": replaced} {
		if err == nil {
			r.t.Errorf("%s: %s accepted", at, name)
			continue
		}
		leaseWant(r.t, err, 400, "")
		if strings.Contains(err.Error(), "s3cr3t") {
			r.t.Errorf("%s: %s: the refusal shows a value: %v", at, name, err)
		}
	}
}

// No slot policy stands between the spec and a person's Docker (qits-4754): only this platform's own
// slot images, from its own registry, get there.
func TestAdhocImageIsThisPlatformsOwn(t *testing.T) {
	r := leaseNewRig(t, nil, nil)
	id := r.adhoc("1")
	const reg = "registry.qits.wohlben.eu"
	digest := "@sha256:" + strings.Repeat("a", 64)
	for _, image := range []string{
		"qits/workspace:1", "/qits/workspace:1", "docker.io/qits/workspace:1", "localhost/qits/workspace:1",
		reg + ".evil.example/qits/workspace:1", "evil-" + reg + "/qits/workspace:1", "evil.example/" + reg + "/qits/workspace:1",
		reg + ":5000/qits/workspace:1", reg + "@evil.example/qits/workspace:1", "user@" + reg + "/qits/workspace:1",
		"user:pw@" + reg + "/qits/workspace:1", "https://" + reg + "/qits/workspace:1", "REGISTRY.qits.wohlben.eu/qits/workspace:1",
		"evil.example/qits/workspace" + digest,
		reg + "/qits/workspace-evil:1", reg + "/qits/workspaceevil", reg + "/hub/library/alpine:3", reg + "/qits/other:1",
		reg + "/qits/workspace/../other:1", reg + "/qits/workspace//x:1", reg + "//qits/workspace:1", reg + "/", reg,
		reg + "/qits/workspace:1 --privileged", " " + reg + "/qits/workspace:1", reg + "/qits/workspace:1\n", reg + "/qits/workspace:",
		reg + "/qits/workspace@sha256:abc", reg + "/qits/workspace@md5:" + strings.Repeat("a", 64), reg + "/qits/workspace" + digest + "@evil",
		reg + "/qits/workspace:1:2", reg + "/qits/Workspace:1", "--privileged",
	} {
		r.refusedSpec(id, image, map[string]any{"image": image})
	}
	for i, image := range []string{
		reg + "/qits/workspace:2026.1222.1", reg + "/qits/workspace", reg + "/qits/workspace" + digest,
		reg + "/qits/workspace:1" + digest, reg + "/qits/build-images/maven:1",
	} {
		in := adhocInput("ok-" + string(rune('a'+i)))
		in.Spec = map[string]any{"image": image}
		if _, err := r.svc.CreateLease(r.ctx, adhocOwner, in); err != nil {
			t.Errorf("%s refused: %v", image, err)
		}
	}
	// The other slot types keep their check.
	ws := adhocInput("ws")
	ws.SlotType, ws.Holder = "WORKSPACE", nil
	ws.Spec = map[string]any{"image": adhocImage, "extra": true, "project": "p-1"}
	if _, err := r.svc.CreateLease(r.ctx, adhocOwner, ws); err != nil {
		t.Errorf("a WORKSPACE spec: %v", err)
	}
}

func TestAdhocImageFollowsTheConfiguration(t *testing.T) {
	for name, c := range map[string]struct {
		registry string
		slots    []string
		image    string
		ok       bool
	}{
		"names without a registry": {"reg.example:5000/", []string{"", "qits/workspace"}, "reg.example:5000/qits/workspace:1", true},
		"a directory":              {"reg.example", []string{"qits/"}, "reg.example/qits/any/thing:1", true},
		"another port":             {"reg.example:5000", []string{"qits/"}, "reg.example/qits/workspace:1", false},
		"no registry":              {"", []string{"qits/"}, "reg.example/qits/workspace:1", false},
		"no slot image":            {"reg.example", nil, "reg.example/qits/workspace:1", false},
	} {
		r := leaseNewRig(t, func(cfg *config.Config) {
			cfg.Targets.RunnerRegistry, cfg.Targets.SlotImages = c.registry, c.slots
		}, nil)
		in := adhocInput("1")
		in.Spec = map[string]any{"image": c.image}
		if _, err := r.svc.CreateLease(r.ctx, adhocOwner, in); (err == nil) != c.ok {
			t.Errorf("%s: err = %v, want ok %t", name, err, c.ok)
		}
	}
}

func TestAdhocSpecHasOnlyItsKnownFields(t *testing.T) {
	r := leaseNewRig(t, nil, nil)
	id := r.adhoc("1")
	const image = `"image":"` + adhocImage + `"`
	for _, extra := range []string{
		`"privileged":true`, `"mounts":[{"source":"/","target":"/host"}]`, `"volumes":["/:/host"]`, `"network":"host"`,
		`"capAdd":["ALL"]`, `"devices":["/dev/kmsg"]`, `"entrypoint":["sh"]`, `"requires":["kvm"]`, `"mountPolicy":"STANDARD"`,
		`"Image":"evil"`, `"unknown":null`,
		`"limits":{"privileged":true}`, `"limits":{"Memory":"1g"}`, `"limits":{"ulimits":null}`, `"limits":[]`,
		`"limits":{"memory":5}`, `"limits":{"memory":"lots"}`, `"limits":{"memorySwap":"-2"}`, `"limits":{"pidsLimit":1.5}`,
		`"limits":{"cpus":"two"}`, `"limits":{"cpus":"NaN"}`, `"limits":{"cpus":"-1"}`, `"limits":{"oomScoreAdj":-2000}`,
		`"env":["QITS_TOKEN=s3cr3t"]`, `"env":{"N":7}`, `"env":{"N":{"s3cr3t":1}}`, `"env":{"":"s3cr3t"}`, `"env":{"-v":"s3cr3t"}`,
		`"env":{"A=B":"s3cr3t"}`, `"env":{"A B":"s3cr3t"}`, `"env":{"A":"s3cr3t\u0000"}`, `"env":{"HOME":"/"}`,
		`"user":1000`, `"user":"root"`, `"user":"0:0"`, `"user":"--privileged"`, `"user":"a:b:c"`, `"user":"a b"`,
	} {
		r.refusedSpec(id, extra, adhocSpecOf(t, "{"+image+","+extra+"}"))
	}

	full := `{` + image + `,"env":{"QITS_TOKEN":"t","npm_config_store_dir":"/x","PEM":"a\nb"},"user":"1000",
		"limits":{"memory":"8g","memorySwap":"-1","pidsLimit":4096,"cpus":"2.5","oomScoreAdj":500}}`
	if _, err := r.svc.ReplaceLeaseSpec(r.ctx, id, adhocOwner, adhocSpecOf(t, full)); err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(r.claim(id).Spec)
	if got := adhocSpecOf(t, string(raw)); !reflect.DeepEqual(got, adhocSpecOf(t, full)) {
		t.Errorf("claimed %v", got)
	}
}

// Whatever a row holds, the claim answers the known fields only.
func TestAdhocClaimIsBuiltFromTheKnownFields(t *testing.T) {
	r := leaseNewRig(t, nil, nil)
	id := r.adhoc("1")
	r.exec(`update lease set spec = spec || '{"privileged":true,"mounts":["/"],"limits":{"memory":"1g","devices":["x"]}}'::jsonb where id=$1`, id)
	raw, _ := json.Marshal(r.claim(id).Spec)
	if text := string(raw); strings.Contains(text, "privileged") || strings.Contains(text, "mounts") || strings.Contains(text, "devices") || !strings.Contains(text, "1g") {
		t.Errorf("claimed %s", text)
	}
	bad := r.adhoc("2")
	r.exec(`update lease set spec = '{"image":"i","env":"s3cr3t"}' where id=$1`, bad)
	_, err := r.svc.ClaimLease(r.ctx, bad, adhocHolder, targets.ClaimInput{Claimant: "c", Host: "h"})
	if err == nil || strings.Contains(err.Error(), "s3cr3t") {
		t.Errorf("an unreadable spec: %v", err)
	}
	if l := r.leaseRow(bad); l.State != "QUEUED" {
		t.Errorf("a claim without a spec leaves the lease %s", l.State)
	}
}
