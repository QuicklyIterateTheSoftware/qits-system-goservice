package targets_test

import (
	"encoding/json"
	"maps"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"qits.wohlben.eu/qits-system-goservice/internal/config"
	"qits.wohlben.eu/qits-system-goservice/internal/protocol"
	"qits.wohlben.eu/qits-system-goservice/internal/store"
	"qits.wohlben.eu/qits-system-goservice/internal/targets"
	"qits.wohlben.eu/qits-system-goservice/internal/testkit"
)

// The Ack and the Estate against the runners' golden frames (qits-4807), each as the service fills
// it from its rows. The other frames are compared in internal/protocol.

// goldenDomain gives the addresses the golden frames name: registry.qits.example and its siblings.
func goldenDomain(c *config.Config) {
	c.Domain = "example"
	c.Targets.RunnerRegistry = "registry.qits.example"
	c.Targets.SlotImages = []string{"registry.qits.example/qits/workspace", "registry.qits.example/qits/build-images"}
	c.Targets.MirrorNodeImage, c.Targets.MirrorNodeImageVersion = "qits/qits-mirror-node", "2026.1222.33227"
	c.Targets.ReleaseCheckoutMemory = "2000m"
	c.Targets.ProbeImageFallback = ""
}

const goldenProbe = "registry.qits.example/qits/workspace:2026.1222.33227"

func goldenWarmImage(r *leaseRig, image string) {
	r.t.Helper()
	if _, err := r.q.UpsertWarmImage(r.ctx, store.UpsertWarmImageParams{
		SlotType: "WORKSPACE", PackageName: "qits/workspace", Version: "2026.1222.33227", Image: image, UpdatedAt: time.Now().UTC(),
	}); err != nil {
		r.t.Fatalf("warm image: %v", err)
	}
}

// goldenEncoded is frame as the socket writes it.
func goldenEncoded(t *testing.T, frame map[string]any) []byte {
	t.Helper()
	if frame == nil {
		t.Fatal("no such frame was sent")
	}
	raw, err := protocol.Encode(frame)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func TestTheAckIsTheGoldenFrame(t *testing.T) {
	const (
		held      = "8273c743-e0bb-4d93-90d4-391aa10d9151"
		mirrors   = "this service names three registries of its own; a runner reads any map, and its values without a scheme"
		mirrorURL = "this estate's image mirror is the registry host"
		resets    = "a generation of 0 is no reset, as an absent one"
		noImage   = "a runner reads a missing probe image as none"
		blank     = "a runner reads a blank prefix as no image pinned"
	)
	cases := map[string]struct {
		mod     func(*config.Config)
		target  string // set clause of the target's row
		probe   string
		held    []string
		differs map[string]string
	}{
		"ack": {
			target: "git_mirror=true, artifacts_mirror=true, image_mirror=true, max_release_memory=8000, " +
				"node_mirror_git_reset_generation=3, node_mirror_artifacts_reset_generation=1, node_mirror_images_reset_generation=2",
			probe: goldenProbe, held: []string{held, "5ca0e7e9-7dd8-4128-bbdd-58aa40d9b397"},
			differs: map[string]string{
				`registryMirrors.docker.io: "registry.qits.example/hub", golden "https://mirror.example/docker"`:   mirrors,
				`registryMirrors.ghcr.io: absent, golden "https://mirror.example/ghcr"`:                            mirrors,
				`registryMirrors.quay.io: "registry.qits.example/quay", golden absent`:                             mirrors,
				`registryMirrors.registry.access.redhat.com: "registry.qits.example/redhat", golden absent`:        mirrors,
				`nodeMirror.mirrorUrl: "https://registry.qits.example", golden "https://mirror.qits.example"`:      mirrorURL,
				`nodeMirror.imageMirrorUrl: "https://registry.qits.example", golden "https://mirror.qits.example"`: mirrorURL,
			},
		},
		"ack-first-connection": {
			target: "git_mirror=true, node_mirror_git_reset_generation=1", probe: goldenProbe,
			differs: map[string]string{
				`registryMirrors.docker.io: "registry.qits.example/hub", golden absent`:                     mirrors,
				`registryMirrors.quay.io: "registry.qits.example/quay", golden absent`:                      mirrors,
				`registryMirrors.registry.access.redhat.com: "registry.qits.example/redhat", golden absent`: mirrors,
				"nodeMirrorResets.artifacts: 0, golden absent":                                              resets,
				"nodeMirrorResets.images: 0, golden absent":                                                 resets,
			},
		},
		"ack-draining": {
			target: "quarantined_at=now(), quarantine_reason='disk'", held: []string{held},
			differs: map[string]string{
				"probeImage: absent, golden null": noImage,
				`registryMirrors: {"docker.io":"registry.qits.example/hub","quay.io":"registry.qits.example/quay","registry.access.redhat.com":"registry.qits.example/redhat"}, golden null`: mirrors,
				`slotImages.release: "registry.qits.example/qits/build-images", golden absent`:                                                                                               "this service always names the release images",
			},
		},
		"ack-before-host-names-images": {
			mod:    func(c *config.Config) { c.Domain, c.Targets.RunnerRegistry = "", "" },
			target: "slots_total=2, max_desk=null",
			differs: map[string]string{
				"probeImage: absent, golden null":          noImage,
				"registryMirrors: {}, golden null":         "this service names an empty map while it knows no registry",
				`slotImages.workspace: "", golden null`:    blank,
				`slotImages.release: "", golden absent`:    blank,
				`nodeMirror: {"git":false}, golden absent`: "this service says the mirror is off, which an absent one means too",
			},
		},
	}
	for name, golden := range testkit.GoldenFrames(t) {
		if golden["type"] != protocol.TypeAck {
			continue
		}
		c, ok := cases[name]
		if !ok {
			t.Errorf("golden frame %s is not compared", name)
			continue
		}
		delete(cases, name)
		t.Run(name, func(t *testing.T) {
			r := leaseNewRig(t, func(cfg *config.Config) {
				goldenDomain(cfg)
				if c.mod != nil {
					c.mod(cfg)
				}
			}, nil)
			id := r.target("lab", 0)
			r.exec("update target set node_mirror_client_id='node-mirror-7b0e1c2d', node_mirror_client_secret='s3cr3t', "+c.target+" where id=$1", id)
			if c.probe != "" {
				goldenWarmImage(r, c.probe)
			}
			if name == "ack" {
				lease := r.lease("DESK", "qits-projects", "desk-7", nil, &id, "RUNNING")
				r.exec("update lease set id=$2 where id=$1", lease, held)
			}
			slots, _ := golden["slots"].(float64)
			if slots == 0 {
				slots = 4
			}
			s := r.connectWith(id, protocol.Hello{RunnerVersion: leasePin, CapabilityVersion: 1, Slots: int(slots), HeldLeases: c.held})
			ack := s.last(protocol.TypeAck)
			// The runners before 2026.1224.115801 read slotImages.desk, so this service sends it until
			// the DESK type is gone here too. The golden frames do not hold it any more (qits-4856).
			images := ack["slotImages"].(map[string]any)
			if desk, ok := images["desk"]; !ok || desk != images["workspace"] {
				t.Errorf("slotImages.desk is %v, want the workspace's %v", desk, images["workspace"])
			}
			delete(images, "desk")
			delete(golden["slotImages"].(map[string]any), "desk")
			testkit.CheckFrame(t, goldenEncoded(t, ack), golden, c.differs)
		})
	}
	for name := range cases {
		t.Errorf("no golden frame %s: the runners know none", name)
	}
}

func TestTheEstateIsTheGoldenFrame(t *testing.T) {
	const (
		buildMemory = "an image build runs with its spec's memory, which nothing changes while it runs"
		preparer    = "a preparer's memory grows with its offer, so this service always names it"
		project     = "a project's id is a uuid here"
	)
	differs := map[string]map[string]string{
		"estate-empty": {`hostCleanup: "OWN", golden absent`: "this service always names the scope; absent is an older one's"},
		"estate-lease-ended": {
			`leases[0].spec: {"image":"registry.qits.example/qits/workspace:1"}, golden null`: "an ended lease keeps its spec, which no runner uses",
			`leases[0].specHash: "sha256:ended", golden null`:                                 "an ended lease keeps its spec, which no runner uses",
		},
		"estate-lease-image-build": {`leases[0].memory: absent, golden "2000m"`: buildMemory},
		"estate-lease-image-build-git": {
			`leases[0].imageBuild.outputDir: absent, golden "out"`:                                  "the door refuses an outputDir on a build from git, for no volume holds it",
			`leases[0].memory: absent, golden "2000m"`:                                              buildMemory,
			"leases[0].memoryGeneration: absent, golden 7":                                          buildMemory,
			`leases[0].repository.projectId: "11111111-1111-4111-8111-111111111111", golden "qits"`: project,
		},
		"estate-lease-release": {
			`leases[0].repository.projectId: "11111111-1111-4111-8111-111111111111", golden "qits"`: project,
		},
		"estate-lease-release-preparer": {
			`leases[0].memory: "1024m", golden absent`:     preparer,
			"leases[0].memoryGeneration: 0, golden absent": preparer,
		},
	}
	r := leaseNewRig(t, goldenDomain, nil)
	for name, golden := range testkit.GoldenFrames(t) {
		if golden["type"] != protocol.TypeEstate {
			continue
		}
		t.Run(name, func(t *testing.T) {
			r.t = t
			r.exec("delete from lease")
			r.exec("delete from work_volume")
			r.exec("delete from warm_image")
			id := r.target("lab-"+name, 0)
			if golden["hostCleanup"] == "NODE" {
				r.exec("update target set host_cleanup='NODE' where id=$1", id)
			}
			for _, l := range golden["leases"].([]any) {
				goldenLease(r, id, l.(map[string]any))
			}
			for _, key := range golden["workVolumes"].([]any) {
				goldenVolume(r, id, key.(string), "held-"+key.(string))
			}
			for _, volume := range golden["purges"].([]any) {
				goldenVolume(r, id, "purge-"+volume.(string), volume.(string))
				r.exec("update work_volume set purge_requested_at=now() where volume_name=$1", volume)
			}
			for _, image := range golden["warmImages"].([]any) {
				goldenWarmImage(r, image.(string))
			}
			frame, err := r.svc.EstateOf(r.ctx, id)
			if err != nil {
				t.Fatal(err)
			}
			testkit.CheckFrame(t, goldenEncoded(t, frame), golden, differs[name])
		})
		delete(differs, name)
	}
	for name := range differs {
		t.Errorf("no golden frame %s: the runners know none", name)
	}
}

func goldenVolume(r *leaseRig, target, key, volume string) {
	r.t.Helper()
	if _, err := r.q.CreateWorkVolume(r.ctx, store.CreateWorkVolumeParams{
		OwnerApp: leaseRelease, WorkKey: key, TargetID: target, VolumeName: volume, CreatedAt: time.Now().UTC(),
	}); err != nil {
		r.t.Fatalf("volume %s: %v", key, err)
	}
}

// goldenLease asks for the lease golden entry l describes and places it on target. The service
// itself writes the spec's memory and requires, so they are asked for the way an owner asks.
func goldenLease(r *leaseRig, target string, l map[string]any) {
	r.t.Helper()
	text := func(k string) *string {
		if s, ok := l[k].(string); ok {
			return &s
		}
		return nil
	}
	number := func(k string) int64 { n, _ := l[k].(float64); return int64(n) }
	slot, id := *text("slotType"), *text("leaseId")
	spec, _ := l["spec"].(map[string]any)
	hash := text("specHash")
	if spec == nil {
		spec, hash = map[string]any{"image": "registry.qits.example/qits/workspace:1"}, leasePtr("sha256:ended")
	}
	if l["role"] != nil {
		// The service makes a preparer itself, never at an owner's ask.
		raw, _ := json.Marshal(spec)
		if _, err := r.q.CreateLease(r.ctx, store.CreateLeaseParams{
			ID: id, SlotType: slot, OwnerApp: leaseRelease, OwnerRef: id, TargetID: &target, State: "RUNNING",
			Spec: raw, SpecHash: hash, RequestedAt: time.Now().UTC(), ReleaseMemory: leasePtr(int32(1024)), Role: text("role"),
		}); err != nil {
			r.t.Fatalf("preparer: %v", err)
		}
	} else {
		// A DESK lease is asked for by nobody any more (qits-4856): one from before is stored as one.
		asked := slot
		if slot == "DESK" {
			asked = "WORKSPACE"
		}
		in := targets.CreateLeaseInput{SlotType: asked, OwnerRef: id, WorkKey: text("workVolume"), Spec: maps.Clone(spec)}
		if slot == "RELEASE" || slot == "IMAGE_BUILD" {
			mb, err := strconv.Atoi(strings.TrimSuffix(*text("memory"), "m"))
			if err != nil {
				r.t.Fatal(err)
			}
			in.ReleaseMemory = &mb
			if in.WorkKey == nil {
				in.WorkKey = leasePtr("rel-qrels-rr-1") // a build from git has a work key and no volume
			}
			limits := maps.Clone(spec["limits"].(map[string]any))
			limits["memory"] = nil
			in.Spec["limits"] = limits
		}
		// A frame without a project is a lease from before PROJECT_REQUIRED: asked for with one, and
		// stored without.
		old := (slot == "WORKSPACE" || slot == "DESK") && spec[targets.SpecProject] == nil
		if old {
			in.Spec[targets.SpecProject] = "p-1"
		}
		delete(in.Spec, targets.SpecRequires)
		requires, _ := spec[targets.SpecRequires].([]any)
		for _, c := range requires {
			in.Requires = append(in.Requires, c.(string))
		}
		if a, ok := l["adopt"].(map[string]any); ok {
			in.Adopt = map[string]string{"container": a["container"].(string), "volume": a["volume"].(string)}
		}
		if repo, ok := l["repository"].(map[string]any); ok {
			in.ProjectID = leasePtr("11111111-1111-4111-8111-111111111111")
			in.Repository = &targets.RepositoryInput{ProjectID: *in.ProjectID, Name: repo["name"].(string)}
		}
		if build, ok := l["imageBuild"].(map[string]any); ok {
			in.ImageBuild = maps.Clone(build)
			if in.Repository != nil {
				delete(in.ImageBuild, "outputDir") // the door refuses it on a build from git
			}
		}
		v, err := r.svc.CreateLease(r.ctx, leaseRelease, in)
		if err != nil {
			r.t.Fatalf("create lease: %v", err)
		}
		r.exec("update lease set id=$2, target_id=$3, spec_hash=$4, spec = case when $5 then spec - 'project' else spec end, slot_type=$6 where id=$1",
			v.ID, id, target, *hash, old, slot)
	}
	state := "RUNNING"
	if l["desired"] == "ENDED" {
		state = "ENDING"
	}
	r.exec("update lease set state=$2, generation=$3, memory_generation=$4 where id=$1", id, state, number("generation"), number("memoryGeneration"))
}

// Both ways: the slot types, and the closed sets a lease's spec takes.
func TestBothSidesKnowTheSameSlotTypesAndSpecValues(t *testing.T) {
	entries := func(pick func(l, spec map[string]any) []any) []string {
		return testkit.GoldenValues(t, func(f map[string]any) []any {
			var out []any
			leases, _ := f["leases"].([]any)
			for _, l := range leases {
				if entry, ok := l.(map[string]any); ok && f["type"] == protocol.TypeEstate {
					spec, _ := entry["spec"].(map[string]any)
					out = append(out, pick(entry, spec)...)
				}
			}
			return out
		})
	}

	slots := entries(func(l, _ map[string]any) []any { return []any{l["slotType"]} })
	// An ADHOC lease runs on a person's machine: no estate ever names one (qits-4754).
	slots = append(slots, string(targets.SlotAdhoc))
	// The retired DESK type is still read from stored leases; the golden frames drop it (qits-4856).
	if !slices.Contains(slots, string(targets.SlotDesk)) {
		slots = append(slots, string(targets.SlotDesk))
	}
	slices.Sort(slots)
	if got := testkit.StringConsts(t, ".", "Slot"); !slices.Equal(got, slots) {
		t.Errorf("slot types here %v, of the golden frames and ADHOC %v", got, slots)
	}

	requires := entries(func(_, spec map[string]any) []any { list, _ := spec["requires"].([]any); return list })
	if !slices.Equal(targets.KnownCapabilities, requires) {
		t.Errorf("requires here %v, of the golden frames %v", targets.KnownCapabilities, requires)
	}
}

// What the service itself looks up in a Hello's capabilities is there under that name.
func TestTheServiceReadsAGoldenHellosCapabilities(t *testing.T) {
	golden := testkit.GoldenFrames(t)["hello"]
	r := leaseNewRig(t, goldenDomain, nil)
	id := r.target("lab", 0)
	r.connectWith(id, protocol.DecodeHello(golden))
	row, err := r.q.GetTarget(r.ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	view, err := r.svc.GetTargetView(r.ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	caps := golden["capabilities"].(map[string]any)
	if !targets.SupportsReleaseIsolation(row.Capabilities) || caps["releaseIsolation"] != true {
		t.Errorf("releaseIsolation of %s", row.Capabilities)
	}
	// Golden frames older than qits-4739 do not have it, and then it reads false.
	if want, _ := caps[protocol.CapabilityProjectSessions].(bool); targets.SupportsProjectSessions(row.Capabilities) != want {
		t.Errorf("projectSessions of %s, want %t", row.Capabilities, want)
	}
	if view.Hostname == nil || *view.Hostname != caps["hostname"] || view.EngineID == nil || *view.EngineID != caps["engineId"] {
		t.Errorf("hostname %v, engineId %v, want those of %v", view.Hostname, view.EngineID, caps)
	}
	for _, c := range targets.KnownCapabilities {
		if _, ok := caps[c].(bool); !ok {
			t.Errorf("no runner reports %s, so nothing that requires it is ever placed", c)
		}
	}
}
