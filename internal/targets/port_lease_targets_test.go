package targets_test

import (
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"qits.wohlben.eu/qits-system-goservice/internal/apigen"
	"qits.wohlben.eu/qits-system-goservice/internal/protocol"
	"qits.wohlben.eu/qits-system-goservice/internal/syserr"
	"qits.wohlben.eu/qits-system-goservice/internal/targets"
)

// The target doors of the retired Java TargetDoorsTest / ReleaseLeasesTest, driven through the
// service: declaring, patching, rotating, registering, quarantining and deleting a target.

const leaseGiB = int64(1024 * 1024 * 1024)

func TestLeaseCreateTargetRefusesWhatItCannotDeclare(t *testing.T) {
	r := leaseNewRig(t, nil, nil)
	long := strings.Repeat("x", targets.DescriptionMax+1)
	cases := []struct {
		name string
		in   targets.CreateTargetInput
	}{
		{"an upper-case name", targets.CreateTargetInput{Name: "Lab"}},
		{"a description too long", targets.CreateTargetInput{Name: "lab", Description: &long}},
		{"a negative reservation", targets.CreateTargetInput{Name: "lab", Reservations: &targets.ReservationsInput{Workspace: leasePtr(-1)}}},
		{"too many slots", targets.CreateTargetInput{Name: "lab", Slots: leasePtr(targets.SlotsMax + 1)}},
		{"slots below the reservations", targets.CreateTargetInput{Name: "lab", Slots: leasePtr(1), Reservations: &targets.ReservationsInput{Workspace: leasePtr(1), Desk: leasePtr(1)}}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			_, err := r.svc.CreateTarget(r.ctx, c.in)
			leaseWant(t, err, 400, "")
		})
	}
	if rows, _ := r.svc.ListTargets(r.ctx); len(rows) != 0 {
		t.Fatalf("a refused declare stored %d targets", len(rows))
	}
}

func TestLeaseCreateTargetDeclaresItQuarantinedWithAnInstallLine(t *testing.T) {
	r := leaseNewRig(t, nil, nil)
	desc := "the lab"
	reg, err := r.svc.CreateTarget(r.ctx, targets.CreateTargetInput{
		Name: "lab", Description: &desc, Slots: leasePtr(6),
		Reservations: &targets.ReservationsInput{Workspace: leasePtr(2), Desk: leasePtr(1)},
	})
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	if reg.Target.Name != "lab" || !reg.Target.Quarantined || reg.Target.QuarantineReason == nil ||
		*reg.Target.QuarantineReason != targets.AwaitingFirstHealthCheck || reg.Target.Registered {
		t.Fatalf("declared target = %+v", reg.Target)
	}
	if reg.RegistrationToken == "" || !strings.Contains(reg.InstallLine, "~suite-") {
		t.Fatalf("registration = %q, line %q", reg.RegistrationToken, reg.InstallLine)
	}
	row := r.targetRow(reg.Target.ID)
	if row.OnboardingTokenID == nil || row.RegistrationTokenSubject == nil || row.ReservedWorkspace != 2 || row.ReservedDesk != 1 ||
		row.SlotsSetting == nil || *row.SlotsSetting != 6 {
		t.Fatalf("stored target = %+v", row)
	}

	// The name is taken now.
	_, err = r.svc.CreateTarget(r.ctx, targets.CreateTargetInput{Name: "lab"})
	leaseWant(t, err, 409, syserr.TargetNameTaken)

	// Listed and read alike.
	list, err := r.svc.ListTargets(r.ctx)
	if err != nil || len(list) != 1 || list[0].ID != reg.Target.ID {
		t.Fatalf("list = %+v, %v", list, err)
	}
	one, err := r.svc.GetTargetView(r.ctx, reg.Target.ID)
	if err != nil || one.Description == nil || *one.Description != desc {
		t.Fatalf("get = %+v, %v", one, err)
	}
	_, err = r.svc.GetTargetView(r.ctx, "not-a-uuid")
	leaseWant(t, err, 404, "")
	_, err = r.svc.GetTargetView(r.ctx, "00000000-0000-4000-8000-000000000999")
	leaseWant(t, err, 404, "")
}

func TestLeaseCreateTargetWithoutOnboardingKeepsTheTargetAndAnswers503(t *testing.T) {
	r := leaseNewRig(t, nil, nil)
	r.onb.SetDown(true)
	_, err := r.svc.CreateTarget(r.ctx, targets.CreateTargetInput{Name: "lab"})
	leaseWant(t, err, 503, syserr.OnboardingUnavailable)
	list, _ := r.svc.ListTargets(r.ctx)
	if len(list) != 1 {
		t.Fatalf("targets after a failed mint = %d, want the declared one", len(list))
	}

	// Rotation gives a line once qits-onboarding is back.
	r.onb.SetDown(false)
	rot, err := r.svc.RotateRegistrationToken(r.ctx, list[0].ID, nil)
	if err != nil || rot.InstallLine == "" {
		t.Fatalf("rotate = %+v, %v", rot, err)
	}

	// Without qits-onboarding configured at all, it is 503 too.
	r.svc.SetOnboarding(nil)
	_, err = r.svc.CreateTarget(r.ctx, targets.CreateTargetInput{Name: "lab-2"})
	leaseWant(t, err, 503, syserr.OnboardingUnavailable)
}

func TestLeaseRotateRegisterAndCheckARegistrationToken(t *testing.T) {
	r := leaseNewRig(t, nil, nil)
	reg, err := r.svc.CreateTarget(r.ctx, targets.CreateTargetInput{Name: "lab"})
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	id := reg.Target.ID
	first := r.targetRow(id)

	_, err = r.svc.RotateRegistrationToken(r.ctx, id, leasePtr(-1))
	leaseWant(t, err, 400, "")
	_, err = r.svc.RotateRegistrationToken(r.ctx, "nope", nil)
	leaseWant(t, err, 404, "")

	rot, err := r.svc.RotateRegistrationToken(r.ctx, id, leasePtr(3))
	if err != nil {
		t.Fatalf("rotate: %v", err)
	}
	if rot.RegistrationToken == reg.RegistrationToken || rot.Target.Slots.Setting == nil || *rot.Target.Slots.Setting != 3 {
		t.Fatalf("rotated = %+v", rot)
	}
	second := r.targetRow(id)
	if *second.RegistrationTokenSubject == *first.RegistrationTokenSubject || *second.OnboardingTokenID == *first.OnboardingTokenID {
		t.Fatal("rotation kept the previous tokens")
	}
	if !slices.Contains(r.onb.Revoked(), *first.OnboardingTokenID) {
		t.Fatalf("the previous line's onboarding token was not revoked: %v", r.onb.Revoked())
	}

	// The check answers only the target's current token.
	if _, err := r.svc.CheckRegistrationToken(r.ctx, id, *first.RegistrationTokenSubject); err == nil {
		t.Fatal("the spent subject still checks")
	}
	chk, err := r.svc.CheckRegistrationToken(r.ctx, id, *second.RegistrationTokenSubject)
	if err != nil || chk.TargetName != "lab" {
		t.Fatalf("check = %+v, %v", chk, err)
	}
	_, err = r.svc.CheckRegistrationToken(r.ctx, "nope", "x")
	leaseWant(t, err, 404, "")

	// Register with a foreign subject is refused; with its own it gets a runner client.
	_, err = r.svc.RegisterTarget(r.ctx, id, "someone-else", nil)
	leaseWant(t, err, 403, "")
	_, err = r.svc.RegisterTarget(r.ctx, "nope", "x", nil)
	leaseWant(t, err, 404, "")
	done, err := r.svc.RegisterTarget(r.ctx, id, *second.RegistrationTokenSubject, map[string]any{"docker": true})
	if err != nil {
		t.Fatalf("register: %v", err)
	}
	if done.ClientID == "" || done.Secret == "" || done.Audience != "qits-platform" ||
		!strings.HasPrefix(done.SocketURL, "wss://") || !strings.HasSuffix(done.SocketURL, protocol.SocketPath) {
		t.Fatalf("registered = %+v", done)
	}
	row := r.targetRow(id)
	if row.ClientID == nil || *row.ClientID != done.ClientID || row.RegisteredAt == nil || row.QuarantinedAt == nil {
		t.Fatalf("registered row = %+v", row)
	}

	// Registered and the token spent: a second registration is refused until a rotation.
	r.exec("update target set registration_token_subject=null where id=$1", id)
	_, err = r.svc.RegisterTarget(r.ctx, id, *second.RegistrationTokenSubject, nil)
	leaseWant(t, err, 409, syserr.AlreadyRegistered)

	// A rotation lets it re-register; the old runner client is decommissioned.
	rot2, err := r.svc.RotateRegistrationToken(r.ctx, id, nil)
	if err != nil {
		t.Fatalf("rotate again: %v", err)
	}
	third := r.targetRow(id)
	again, err := r.svc.RegisterTarget(r.ctx, id, *third.RegistrationTokenSubject, nil)
	if err != nil || again.ClientID == done.ClientID {
		t.Fatalf("re-register = %+v, %v", again, err)
	}
	if !slices.Contains(r.idp.Requests, "DELETE /idp/api/clients/"+done.ClientID) {
		t.Fatalf("the replaced client was not decommissioned: %v", r.idp.Requests)
	}
	_ = rot2
}

func TestLeaseRotationWithOnboardingDownKeepsTheTarget(t *testing.T) {
	r := leaseNewRig(t, nil, nil)
	reg, err := r.svc.CreateTarget(r.ctx, targets.CreateTargetInput{Name: "lab"})
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	before := r.targetRow(reg.Target.ID)
	r.onb.SetDown(true)
	_, err = r.svc.RotateRegistrationToken(r.ctx, reg.Target.ID, nil)
	leaseWant(t, err, 503, syserr.OnboardingUnavailable)
	after := r.targetRow(reg.Target.ID)
	if *after.RegistrationTokenSubject != *before.RegistrationTokenSubject {
		t.Fatal("a failed rotation moved the registration token")
	}
}

// aTargetOfferingReleaseMemoryKeepsItsGitAndArtifactsMirrors (ReleaseLeasesTest).
func TestLeaseATargetOfferingReleaseMemoryKeepsItsGitAndArtifactsMirrors(t *testing.T) {
	r := leaseNewRig(t, nil, nil)
	id := r.target("lab", 0)
	r.exec("update target set memory_total_bytes=$2 where id=$1", id, 16*leaseGiB)

	_, err := r.svc.PatchTarget(r.ctx, id, targets.PatchTargetInput{ReleaseMemory: leasePtr(8000), HasReleaseMemory: true, ArtifactsMirror: leasePtr(false)})
	leaseWant(t, err, 409, syserr.ReleaseNeedsMirrors)
	if r.targetRow(id).MaxReleaseMemory != nil {
		t.Fatal("a refused patch changed the release memory")
	}

	v, err := r.svc.PatchTarget(r.ctx, id, targets.PatchTargetInput{ReleaseMemory: leasePtr(8000), HasReleaseMemory: true})
	if err != nil {
		t.Fatalf("offer: %v", err)
	}
	if v.ReleaseMemory == nil || v.ReleaseMemory.Total != 8000 || !v.GitMirror || !v.ArtifactsMirror {
		t.Fatalf("offered = %+v", v)
	}
	row := r.targetRow(id)
	if row.NodeMirrorClientID == nil || row.NodeMirrorClientSecret == nil {
		t.Fatal("the mirrors were turned on without their client")
	}
	for _, off := range []targets.PatchTargetInput{{GitMirror: leasePtr(false)}, {ArtifactsMirror: leasePtr(false)}} {
		_, err := r.svc.PatchTarget(r.ctx, id, off)
		leaseWant(t, err, 409, syserr.ReleaseNeedsMirrors)
	}
	if v, err := r.svc.PatchTarget(r.ctx, id, targets.PatchTargetInput{ReleaseMemory: leasePtr(9000), HasReleaseMemory: true}); err != nil || !v.GitMirror {
		t.Fatalf("raise = %+v, %v", v, err)
	}
	if _, err := r.svc.PatchTarget(r.ctx, id, targets.PatchTargetInput{Description: leasePtr("the lab"), HasDescription: true}); err != nil {
		t.Fatalf("describe: %v", err)
	}
	if v, err := r.svc.PatchTarget(r.ctx, id, targets.PatchTargetInput{HasReleaseMemory: true}); err != nil || v.ReleaseMemory != nil {
		t.Fatalf("withdraw = %+v, %v", v.ReleaseMemory, err)
	}
	client := *r.targetRow(id).NodeMirrorClientID
	v, err = r.svc.PatchTarget(r.ctx, id, targets.PatchTargetInput{GitMirror: leasePtr(false), ArtifactsMirror: leasePtr(false)})
	if err != nil || v.GitMirror || v.ArtifactsMirror {
		t.Fatalf("mirrors off = %+v, %v", v, err)
	}
	if row := r.targetRow(id); row.NodeMirrorClientID != nil {
		t.Fatal("the mirror client stays with every mirror off")
	}
	if !slices.Contains(r.idp.Requests, "DELETE /idp/api/clients/"+client) {
		t.Fatal("the mirror client was not decommissioned")
	}

	// The image mirror alone commissions a client too, and an Ack tells a connected runner.
	s := r.connect(id)
	s.clear()
	v, err = r.svc.PatchTarget(r.ctx, id, targets.PatchTargetInput{ImageMirror: leasePtr(true)})
	if err != nil || !v.ImageMirror {
		t.Fatalf("image mirror = %+v, %v", v, err)
	}
	ack := s.last(protocol.TypeAck)
	nm, _ := ack["nodeMirror"].(map[string]any)
	if nm == nil || nm["images"] != true || nm["clientId"] == nil {
		t.Fatalf("the Ack after the image mirror = %v", ack)
	}
}

// aTargetOffersReleaseMemoryByThePatchAndNeverMoreThanItsMemory (ReleaseLeasesTest).
func TestLeaseATargetOffersReleaseMemoryNeverMoreThanItsMemory(t *testing.T) {
	r := leaseNewRig(t, nil, nil)
	id := r.target("lab", 0)
	r.exec("update target set memory_total_bytes=$2 where id=$1", id, 16*leaseGiB)
	// 16 GiB less the 2g reserve is 14336 MB.
	_, err := r.svc.PatchTarget(r.ctx, id, targets.PatchTargetInput{ReleaseMemory: leasePtr(14337), HasReleaseMemory: true})
	leaseWant(t, err, 400, syserr.ReleaseMemoryExceedsMemory)
	v, err := r.svc.PatchTarget(r.ctx, id, targets.PatchTargetInput{ReleaseMemory: leasePtr(8000), HasReleaseMemory: true})
	if err != nil {
		t.Fatalf("offer: %v", err)
	}
	want := targets.TargetReleaseMemoryView{Total: 8000, Used: 0, Free: 8000, RequestsAtOnce: 2, Provisioned: 0, RequestsFree: 2}
	if v.ReleaseMemory == nil || *v.ReleaseMemory != want {
		t.Fatalf("release memory = %+v, want %+v", v.ReleaseMemory, want)
	}
}

func TestLeasePatchTargetRefusesWhatItCannotSet(t *testing.T) {
	r := leaseNewRig(t, nil, nil)
	id := r.target("lab", 0)
	long := strings.Repeat("x", targets.DescriptionMax+1)
	cases := []struct {
		name   string
		in     targets.PatchTargetInput
		status int
		code   string
	}{
		{"a long description", targets.PatchTargetInput{Description: &long, HasDescription: true}, 400, ""},
		{"a negative reserve", targets.PatchTargetInput{NodeMemoryReserveBytes: leasePtr(int64(-1)), HasNodeMemoryReserve: true}, 400, ""},
		{"a reservation above the maximum", targets.PatchTargetInput{Reservations: &targets.ReservationsInput{Desk: leasePtr(targets.SlotsMax + 1)}}, 400, ""},
		{"a maximum above the maximum", targets.PatchTargetInput{Maximums: map[targets.SlotType]*int{targets.PoolDesk: leasePtr(-2)}, HasMaximums: true}, 400, ""},
		{"too many slots", targets.PatchTargetInput{Slots: leasePtr(targets.SlotsMax + 1), HasSlots: true}, 400, ""},
		{"an unknown host cleanup", targets.PatchTargetInput{HostCleanup: leasePtr("ALL")}, 400, ""},
		{"reservations above the total", targets.PatchTargetInput{Reservations: &targets.ReservationsInput{Workspace: leasePtr(3), Desk: leasePtr(3)}}, 409, syserr.ReservationsExceedTotal},
		{"a maximum below its reservation", targets.PatchTargetInput{
			Reservations: &targets.ReservationsInput{Workspace: leasePtr(2)},
			Maximums:     map[targets.SlotType]*int{apigen.SlotTypeWorkspace.String(): leasePtr(1)}, HasMaximums: true,
		}, 409, syserr.MaximumBelowReservation},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			_, err := r.svc.PatchTarget(r.ctx, id, c.in)
			leaseWant(t, err, c.status, c.code)
		})
	}
	_, err := r.svc.PatchTarget(r.ctx, "00000000-0000-4000-8000-000000000999", targets.PatchTargetInput{})
	leaseWant(t, err, 404, "")
}

// A renamed target is the same target (qits-4999): its id, its runner's connection, its lease and
// its settings stay, and gauges and events carry the new name.
func TestRenamedTargetKeepsAllThatHangsOnItsID(t *testing.T) {
	r := leaseNewRig(t, nil, nil)
	id := r.target("localhost", 0)
	r.connect(id)
	lease := r.lease("WORKSPACE", "qits-workspaces", "ws-1", nil, &id, "RUNNING")
	total, used := int64(100), int64(40)
	usage := protocol.NodeUsage{DiskTotalBytes: &total, DiskUsedBytes: &used}
	r.svc.RecordUsage(r.ctx, id, usage)
	before := r.targetRow(id)
	events := len(r.outbox.named("TargetLoginChanged"))

	v, err := r.svc.PatchTarget(r.ctx, id, targets.PatchTargetInput{Name: leasePtr("ubuntu-16gb-fsn1-1"), Description: leasePtr("the host"), HasDescription: true})
	if err != nil {
		t.Fatalf("rename: %v", err)
	}
	if v.ID != id || v.Name != "ubuntu-16gb-fsn1-1" || v.Description == nil || *v.Description != "the host" || !v.Connected {
		t.Fatalf("renamed = %+v", v)
	}
	after := r.targetRow(id)
	before.Name, before.Description = after.Name, after.Description
	if !reflect.DeepEqual(before, after) {
		t.Fatalf("more than the name changed:\n%+v\n%+v", before, after)
	}
	if l := r.leaseRow(lease); l.State != "RUNNING" || l.TargetID == nil || *l.TargetID != id {
		t.Fatalf("lease = %+v", l)
	}
	if got := r.svc.StorageReadings(time.Now()); len(got) != 1 || got[0].TargetName != "ubuntu-16gb-fsn1-1" {
		t.Fatalf("the gauges name %+v", got)
	}
	renames := r.outbox.named("TargetRenamed")
	if len(renames) != 1 || renames[0].payload["targetId"] != id || renames[0].payload["targetName"] != "ubuntu-16gb-fsn1-1" ||
		renames[0].payload["previousName"] != "localhost" {
		t.Fatalf("renames = %v", renames)
	}
	evs := r.outbox.named("TargetLoginChanged")
	if len(evs) != events+1 || evs[events].payload["targetName"] != "ubuntu-16gb-fsn1-1" || evs[events].payload["targetId"] != id {
		t.Fatalf("events = %v", evs)
	}

	// The name it has is no rename, and the old name is free again.
	if _, err := r.svc.PatchTarget(r.ctx, id, targets.PatchTargetInput{Name: leasePtr("ubuntu-16gb-fsn1-1")}); err != nil {
		t.Fatalf("the same name: %v", err)
	}
	if n := len(r.outbox.named("TargetLoginChanged")) + len(r.outbox.named("TargetRenamed")); n != events+2 {
		t.Fatalf("the same name was published: %d", n)
	}
	if _, err := r.svc.PatchTarget(r.ctx, r.target("edge", 0), targets.PatchTargetInput{Name: leasePtr("localhost")}); err != nil {
		t.Fatalf("the old name: %v", err)
	}
	_, err = r.svc.PatchTarget(r.ctx, id, targets.PatchTargetInput{Name: leasePtr("localhost")})
	leaseWant(t, err, 409, syserr.TargetNameTaken)
}

// The create and the rename refuse the same names, and a refused rename changes nothing.
func TestCreateAndRenameRefuseTheSameNames(t *testing.T) {
	r := leaseNewRig(t, nil, nil)
	id := r.target("lab", 0)
	r.target("edge", 0)
	for _, c := range []struct {
		name   string
		status int
		code   string
	}{
		{"", 400, ""}, {"Lab", 400, ""}, {"1lab", 400, ""}, {"a.b", 400, ""}, {"a_b", 400, ""}, {"lab-", 400, ""}, {"lab\n", 400, ""}, {strings.Repeat("a", 64), 400, ""},
		{"capacity", 400, ""}, {"usage", 400, ""}, {"warm-images", 400, ""},
		{"a1a25641-1c9d-764b-89ef-c5cfb830e3f9", 400, ""}, {"a1a256411c9d764b89efc5cfb830e3f9", 400, ""},
		{"edge", 409, syserr.TargetNameTaken},
	} {
		_, err := r.svc.CreateTarget(r.ctx, targets.CreateTargetInput{Name: c.name})
		leaseWant(t, err, c.status, c.code)
		_, err = r.svc.PatchTarget(r.ctx, id, targets.PatchTargetInput{Name: &c.name, Description: leasePtr("moved"), HasDescription: true})
		leaseWant(t, err, c.status, c.code)
	}
	if row := r.targetRow(id); row.Name != "lab" || row.Description != nil {
		t.Fatalf("a refused rename stored %+v", row)
	}
	_, err := r.svc.PatchTarget(r.ctx, "00000000-0000-4000-8000-000000000999", targets.PatchTargetInput{Name: leasePtr("new")})
	leaseWant(t, err, 404, "")
}

// A target named before names were DNS labels keeps its name, whatever is patched, until it is given
// another one; the longest label is a name.
func TestOlderTargetNamesKeepWorking(t *testing.T) {
	r := leaseNewRig(t, nil, nil)
	for _, old := range []string{"lab-", strings.Repeat("a", 64)} {
		id := r.target(old, 0)
		if !targets.IsTargetName(old) {
			t.Fatalf("%s is not looked up", old)
		}
		v, err := r.svc.PatchTarget(r.ctx, id, targets.PatchTargetInput{Name: &old, Description: leasePtr("kept"), HasDescription: true})
		if err != nil || v.Name != old || v.Description == nil {
			t.Fatalf("%s = %+v, %v", old, v, err)
		}
	}
	longest := strings.Repeat("b", 63)
	if v, err := r.svc.PatchTarget(r.ctx, r.target("old-", 0), targets.PatchTargetInput{Name: &longest}); err != nil || v.Name != longest {
		t.Fatalf("63 characters: %v", err)
	}
}

func TestLeasePatchTargetSetsItsSettingsAndTellsItsRunner(t *testing.T) {
	r := leaseNewRig(t, nil, nil)
	id := r.target("lab", 0)
	s := r.connect(id)
	s.clear()
	v, err := r.svc.PatchTarget(r.ctx, id, targets.PatchTargetInput{
		Reservations: &targets.ReservationsInput{Workspace: leasePtr(1), Desk: leasePtr(1)},
		Maximums:     map[targets.SlotType]*int{apigen.SlotTypeWorkspace.String(): leasePtr(3), targets.PoolDesk: leasePtr(2)}, HasMaximums: true,
		NodeMemoryReserveBytes: leasePtr(int64(1 << 30)), HasNodeMemoryReserve: true,
		Slots: leasePtr(6), HasSlots: true,
		HostCleanup: leasePtr(" node "),
	})
	if err != nil {
		t.Fatalf("patch: %v", err)
	}
	if v.HostCleanup.String() != apigen.HostCleanupNode.String() || v.SlotsTotal != 6 || v.Memory.NodeMemoryReserveBytes != 1<<30 {
		t.Fatalf("patched = %+v", v)
	}
	row := r.targetRow(id)
	if row.ReservedWorkspace != 1 || row.ReservedDesk != 1 || row.MaxWorkspace == nil || *row.MaxWorkspace != 3 || row.MaxDesk == nil || *row.MaxDesk != 2 {
		t.Fatalf("stored = %+v", row)
	}
	if s.last(protocol.TypeAck) == nil || s.last(protocol.TypeEstate)["hostCleanup"] != apigen.HostCleanupNode.String() {
		t.Fatalf("the runner was not told: acks %d, estate %v", len(s.typed(protocol.TypeAck)), s.last(protocol.TypeEstate))
	}

	// Clearing the description and the maximums.
	v, err = r.svc.PatchTarget(r.ctx, id, targets.PatchTargetInput{
		Description: leasePtr("  "), HasDescription: true,
		Maximums: map[targets.SlotType]*int{apigen.SlotTypeWorkspace.String(): nil, targets.PoolDesk: nil}, HasMaximums: true,
	})
	if err != nil || v.Description != nil {
		t.Fatalf("clear = %+v, %v", v.Description, err)
	}
	if row := r.targetRow(id); row.MaxWorkspace != nil || row.MaxDesk != nil {
		t.Fatal("the maximums were not cleared")
	}

	for _, raw := range []string{"own", "NODE", " Own "} {
		if got, ok := targets.ParseHostCleanup(raw); !ok || got != strings.ToUpper(strings.TrimSpace(raw)) {
			t.Fatalf("ParseHostCleanup(%q) = %q, %v", raw, got, ok)
		}
	}
	if _, ok := targets.ParseHostCleanup("all"); ok {
		t.Fatal("ParseHostCleanup took all")
	}
}

func TestLeaseResetNodeMirrorBumpsItsGeneration(t *testing.T) {
	r := leaseNewRig(t, nil, nil)
	id := r.target("lab", 0)
	s := r.connect(id)
	_, err := r.svc.ResetNodeMirror(r.ctx, id, "maven")
	leaseWant(t, err, 400, syserr.UnknownMirror)
	_, err = r.svc.ResetNodeMirror(r.ctx, "00000000-0000-4000-8000-000000000999", "git")
	leaseWant(t, err, 404, "")
	for i, m := range []string{"git", "artifacts", "images", "git"} {
		v, err := r.svc.ResetNodeMirror(r.ctx, id, m)
		if err != nil {
			t.Fatalf("reset %s: %v", m, err)
		}
		if i == 3 && v.MirrorResets["git"].Generation != 2 {
			t.Fatalf("git resets = %+v", v.MirrorResets)
		}
	}
	resets, _ := s.last(protocol.TypeAck)["nodeMirrorResets"].(map[string]any)
	if resets == nil || resets["git"] != int64(2) || resets["artifacts"] != int64(1) || resets["images"] != int64(1) {
		t.Fatalf("the Ack's resets = %v", resets)
	}
}

// qits-5511: a target says what its reset waits for, in the runner's words, and that it is done.
func TestLeaseATargetShowsWhatItsResetWaitsFor(t *testing.T) {
	r := leaseNewRig(t, nil, nil)
	id := r.target("lab", 0)
	s := r.connect(id)
	asked := func() int { return len(s.typed(protocol.TypeHealthCheck)) }
	before := asked()
	r.svc.ResetTick(r.ctx)
	if asked() != before {
		t.Fatal("no reset was asked for")
	}
	if _, err := r.svc.ResetNodeMirror(r.ctx, id, "git"); err != nil {
		t.Fatal(err)
	}
	r.svc.ResetTick(r.ctx)
	if asked() != before+1 {
		t.Fatal("the runner was not asked how far the reset is")
	}

	says := func(git float64, waits map[string]any) targets.TargetMirrorResetView {
		t.Helper()
		data := map[string]any{"resets": map[string]any{"git": git, "artifacts": 0.0, "images": 0.0}}
		if waits != nil {
			data["resetWaits"] = map[string]any{"git": waits}
		}
		r.svc.OnHealthChecked(r.ctx, id, protocol.DecodeHealthChecked(map[string]any{"ok": true, "checks": []any{
			map[string]any{"name": "docker", "ok": true, "data": map[string]any{"resets": "of something else"}},
			map[string]any{"name": "nodeMirror", "ok": true, "data": data}}}))
		v, err := r.svc.GetTargetView(r.ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		return v.MirrorResets["git"]
	}
	const why = "it waits for the end of workspace lease l9 in ws9, which mounts it and is not interrupted"
	got := says(0, map[string]any{"generation": 1.0, "since": "2026-12-27T12:00:00Z", "waits": why})
	if got.Waits != why || got.Applied == nil || *got.Applied != 0 {
		t.Fatalf("the waiting reset = %+v", got)
	}
	r.svc.ResetTick(r.ctx)
	if asked() != before+2 {
		t.Fatal("a reset that waits is asked after again")
	}
	if got = says(1, nil); got.Waits != "" || got.Applied == nil || *got.Applied != 1 {
		t.Fatalf("the reset that is done = %+v", got)
	}
	r.svc.ResetTick(r.ctx)
	if asked() != before+2 {
		t.Fatal("a reset that is done is not asked after")
	}
}

func TestLeaseRecalculateTargetsBySizeAfterTheirMemory(t *testing.T) {
	r := leaseNewRig(t, nil, nil)
	id := r.target("lab", 0)
	other := r.target("lab-2", 0)
	_, err := r.svc.RecalculateTarget(r.ctx, "00000000-0000-4000-8000-000000000999")
	leaseWant(t, err, 404, "")
	s := r.connect(id)
	// A slots setting written behind the service's back is applied by a recalculation, and the
	// runner is told its new total.
	r.exec("update target set slots_setting=2 where id=$1", id)
	s.clear()
	v, err := r.svc.RecalculateTarget(r.ctx, id)
	if err != nil {
		t.Fatalf("recalculate: %v", err)
	}
	if v.SlotsTotal != 2 || v.Slots.Source.String() == "" {
		t.Fatalf("recalculated = %d %+v", v.SlotsTotal, v.Slots)
	}
	if ack := s.last(protocol.TypeAck); ack == nil || ack["slots"] != 2 {
		t.Fatalf("the Ack after a recalculation = %v", ack)
	}
	r.exec("update target set slots_setting=3 where id=$1", other)
	r.svc.RecalculateAllTargets(r.ctx)
	if r.targetRow(other).SlotsTotal != 3 {
		t.Fatal("the recalculation of every target left one as it was")
	}
}

func TestLeaseDeleteTargetRefusesWhileItHoldsLeasesThenDecommissionsIt(t *testing.T) {
	r := leaseNewRig(t, nil, nil)
	reg, err := r.svc.CreateTarget(r.ctx, targets.CreateTargetInput{Name: "lab"})
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	id := reg.Target.ID
	row := r.targetRow(id)
	done, err := r.svc.RegisterTarget(r.ctx, id, *row.RegistrationTokenSubject, nil)
	if err != nil {
		t.Fatalf("register: %v", err)
	}
	if _, err := r.svc.PatchTarget(r.ctx, id, targets.PatchTargetInput{GitMirror: leasePtr(true)}); err != nil {
		t.Fatalf("mirror: %v", err)
	}
	mirror := *r.targetRow(id).NodeMirrorClientID
	live := r.lease("WORKSPACE", "qits-workspaces", "ws-1", nil, &id, "RUNNING")

	err = r.svc.DeleteTarget(r.ctx, id)
	leaseWant(t, err, 409, syserr.TargetBusy)

	r.exec("update lease set state='ENDED', ended_at=now() where id=$1", live)
	if err := r.svc.DeleteTarget(r.ctx, id); err != nil {
		t.Fatalf("delete: %v", err)
	}
	if _, err := r.svc.GetTargetView(r.ctx, id); err == nil {
		t.Fatal("the deleted target is still read")
	}
	for _, want := range []string{"DELETE /idp/api/clients/" + done.ClientID, "DELETE /idp/api/clients/" + mirror} {
		if !slices.Contains(r.idp.Requests, want) {
			t.Fatalf("%s was not sent: %v", want, r.idp.Requests)
		}
	}
	if !slices.Contains(r.onb.Revoked(), *row.OnboardingTokenID) {
		t.Fatal("the install line's onboarding token was not revoked")
	}
	if evs := r.outbox.named("TargetDeleted"); len(evs) != 1 || evs[0].payload["targetId"] != id {
		t.Fatalf("TargetDeleted events = %+v", evs)
	}
	leaseWant(t, r.svc.DeleteTarget(r.ctx, id), 404, "")
}

func TestLeaseQuarantineAndGreenlightTellTheRunner(t *testing.T) {
	r := leaseNewRig(t, nil, nil)
	id := r.target("lab", 0)
	s := r.connect(id)
	_, err := r.svc.QuarantineTarget(r.ctx, id, "  ")
	leaseWant(t, err, 400, "")
	_, err = r.svc.QuarantineTarget(r.ctx, "00000000-0000-4000-8000-000000000999", "why")
	leaseWant(t, err, 404, "")

	s.clear()
	v, err := r.svc.QuarantineTarget(r.ctx, id, " disk failing ")
	if err != nil || !v.Quarantined || *v.QuarantineReason != "disk failing" {
		t.Fatalf("quarantine = %+v, %v", v, err)
	}
	if q := s.last(protocol.TypeQuarantined); q == nil || q["reason"] != "disk failing" {
		t.Fatalf("quarantined frame = %v", q)
	}
	if ack := s.last(protocol.TypeAck); ack == nil || ack["slots"] != 0 {
		t.Fatalf("the Ack of a quarantined target = %v, want 0 slots", ack)
	}
	// A second quarantine renames the reason only and tells the runner nothing.
	s.clear()
	if v, err := r.svc.QuarantineTarget(r.ctx, id, "still failing"); err != nil || *v.QuarantineReason != "still failing" {
		t.Fatalf("re-quarantine = %+v, %v", v, err)
	}
	if len(s.typed(protocol.TypeQuarantined)) != 0 {
		t.Fatal("a second quarantine was announced again")
	}

	v, err = r.svc.GreenlightTarget(r.ctx, id, "an-operator")
	if err != nil || v.Quarantined {
		t.Fatalf("greenlight = %+v, %v", v, err)
	}
	if re := s.last(protocol.TypeReinstated); re == nil || re["by"] != "an-operator" {
		t.Fatalf("reinstated frame = %v", re)
	}
	_, err = r.svc.GreenlightTarget(r.ctx, "00000000-0000-4000-8000-000000000999", "x")
	leaseWant(t, err, 404, "")
}

func TestLeaseHealthChecksAndLoginProbesNeedAConnectedRunner(t *testing.T) {
	r := leaseNewRig(t, nil, nil)
	id := r.target("lab", 0)

	h, err := r.svc.GetTargetHealth(r.ctx, id)
	if err != nil || h["ok"] != false {
		t.Fatalf("health before a check = %v, %v", h, err)
	}
	_, err = r.svc.GetTargetHealth(r.ctx, "x")
	leaseWant(t, err, 404, "")

	_, err = r.svc.TriggerHealthCheck(r.ctx, id)
	leaseWant(t, err, 409, syserr.TargetUnavailable)
	leaseWant(t, r.svc.ProbeLogin(r.ctx, id), 409, syserr.TargetUnavailable)
	_, err = r.svc.TriggerHealthCheck(r.ctx, "x")
	leaseWant(t, err, 404, "")
	leaseWant(t, r.svc.ProbeLogin(r.ctx, "x"), 404, "")

	s := r.connect(id)
	req, err := r.svc.TriggerHealthCheck(r.ctx, id)
	if err != nil || req.RequestID == "" {
		t.Fatalf("trigger = %+v, %v", req, err)
	}
	if hc := s.last(protocol.TypeHealthCheck); hc == nil || hc["requestId"] != req.RequestID {
		t.Fatalf("health check frame = %v", hc)
	}
	if err := r.svc.ProbeLogin(r.ctx, id); err != nil || s.last(protocol.TypeProbeLogin) == nil {
		t.Fatalf("probe login: %v", err)
	}
	r.svc.HealthTick(r.ctx)
	if n := len(s.typed(protocol.TypeHealthCheck)); n != 2 {
		t.Fatalf("health checks after the tick = %d, want 2", n)
	}

	// A report is stored as the runner sent it.
	r.svc.OnHealthChecked(r.ctx, id, protocol.HealthReport{OK: true, Checks: []protocol.HealthCheckItem{{Name: "docker", OK: true}}})
	h, _ = r.svc.GetTargetHealth(r.ctx, id)
	if h["ok"] != true || len(h["checks"].([]any)) != 1 {
		t.Fatalf("health after a report = %v", h)
	}
	r.exec("update target set health='\"not an object\"' where id=$1", id)
	if h, _ := r.svc.GetTargetHealth(r.ctx, id); h["ok"] != false {
		t.Fatalf("unreadable health = %v", h)
	}
}

// A failed check quarantines with its detail, a passing one greenlights (TargetHealthStartsTest).
func TestLeaseAHealthReportQuarantinesAndGreenlights(t *testing.T) {
	r := leaseNewRig(t, nil, nil)
	id := r.target("lab", 0)
	s := r.connect(id)
	r.svc.OnHealthChecked(r.ctx, id, protocol.HealthReport{OK: false, Detail: leasePtr("dial-back failed")})
	row := r.targetRow(id)
	if row.QuarantinedAt == nil || *row.QuarantineReason != "dial-back failed" {
		t.Fatalf("after a failed check = %v %v", row.QuarantinedAt, row.QuarantineReason)
	}
	if len(s.typed(protocol.TypeQuarantined)) != 1 {
		t.Fatal("the runner was not told of its quarantine")
	}
	r.svc.OnHealthChecked(r.ctx, id, protocol.HealthReport{OK: false})
	if len(s.typed(protocol.TypeQuarantined)) != 1 {
		t.Fatal("a quarantined target's next failure was announced again")
	}
	r.svc.OnHealthChecked(r.ctx, id, protocol.HealthReport{OK: true})
	if row := r.targetRow(id); row.QuarantinedAt != nil {
		t.Fatal("a passing check left the target quarantined")
	}
	if re := s.last(protocol.TypeReinstated); re == nil || re["by"] != "health-check" {
		t.Fatalf("reinstated = %v", re)
	}
	r.svc.OnHealthChecked(r.ctx, id, protocol.HealthReport{OK: false})
	if row := r.targetRow(id); *row.QuarantineReason != "health check failed" {
		t.Fatalf("reason without a detail = %v", *row.QuarantineReason)
	}
	// An unknown target is ignored.
	r.svc.OnHealthChecked(r.ctx, "00000000-0000-4000-8000-000000000999", protocol.HealthReport{OK: true})
}

func TestLeaseUsageIsReadPerTargetAndPublishedNever(t *testing.T) {
	r := leaseNewRig(t, nil, nil)
	lab := r.target("lab", 8000)
	idle := r.target("idle", 0)
	r.connect(lab)
	r.outbox.reset()
	r.svc.OnUsage(r.ctx, lab, protocol.NodeUsage{
		CPUBusyPercent: leasePtr(12.5), CPUCount: leasePtr(8),
		MemoryTotalBytes: leasePtr(16 * leaseGiB), MemoryAvailableBytes: leasePtr(4 * leaseGiB),
		DiskTotalBytes: leasePtr(100 * leaseGiB), DiskUsedBytes: leasePtr(40 * leaseGiB),
	})
	// Every figure moved, and memory is unknown now.
	r.svc.RecordUsage(r.ctx, lab, protocol.NodeUsage{CPUBusyPercent: leasePtr(20.0), CPUCount: leasePtr(8),
		DiskTotalBytes: leasePtr(100 * leaseGiB), DiskUsedBytes: leasePtr(90 * leaseGiB)})
	r.outbox.mu.Lock()
	sent := len(r.outbox.events)
	r.outbox.mu.Unlock()
	if sent != 0 {
		t.Fatalf("%d events for measurements, want none", sent)
	}

	wk := "rel-rr-1"
	if _, _, err := r.svc.HoldWorkVolume(r.ctx, leaseRelease, wk, &lab, false, nil); err != nil {
		t.Fatalf("hold: %v", err)
	}
	r.lease("RELEASE", leaseRelease, "rel-rr-1-step", &wk, &lab, "RUNNING")
	r.lease("RELEASE", leaseRelease, "rel-rr-1-next", &wk, nil, "QUEUED")
	r.lease("WORKSPACE", "qits-workspaces", "ws-1", nil, nil, "QUEUED")
	pinned := r.lease("WORKSPACE", "qits-workspaces", "ws-2", nil, nil, "QUEUED")
	r.exec("update lease set pin_target_id=$2 where id=$1", pinned, idle)

	u, err := r.svc.TargetsUsage(r.ctx)
	if err != nil {
		t.Fatalf("usage: %v", err)
	}
	if len(u.Targets) != 2 || u.Targets[0].Name != "idle" || u.UnplacedQueued != 1 {
		t.Fatalf("usage = %+v", u)
	}
	l := u.Targets[1]
	if !l.Online || l.Leases.Running != 1 || l.Leases.Queued != 1 || l.Cpu.Cores == nil || *l.Cpu.Cores != 8 || l.SampledAt == nil || l.Memory.UsedBytes != nil {
		t.Fatalf("lab's usage = %+v", l)
	}
	if u.Targets[0].Online || u.Targets[0].Leases.Queued != 1 || u.Targets[0].SampledAt != nil {
		t.Fatalf("idle's usage = %+v", u.Targets[0])
	}

	r.svc.ResetInMemory()
	if u, _ := r.svc.TargetsUsage(r.ctx); u.Targets[1].SampledAt != nil {
		t.Fatal("a reset kept the usage samples")
	}
}

func TestLeaseServiceHandsOutItsParts(t *testing.T) {
	r := leaseNewRig(t, nil, nil)
	if r.svc.Registry() != r.reg || r.svc.Queries() == nil || r.svc.Events() == nil ||
		r.svc.HealthManager() == nil || r.svc.DockerManager() == nil || r.svc.SignInManager() == nil ||
		r.svc.InstallScript() == nil || r.svc.Addresses() == nil || r.svc.Pins() == nil || r.svc.LoginIssues() != nil {
		t.Fatal("the service does not hand out the parts it was built with")
	}
	if _, err := r.svc.ListWarmImages(r.ctx); err != nil {
		t.Fatalf("warm images: %v", err)
	}
	id := r.target("lab", 0)
	if id2, ok, err := r.svc.FindTargetIDByClientID(r.ctx, "target-runner-client-lab"); err != nil || !ok || id2 != id {
		t.Fatalf("find by client = %s %v %v", id2, ok, err)
	}
	if _, ok, err := r.svc.FindTargetIDByClientID(r.ctx, "nobody"); err != nil || ok {
		t.Fatalf("find an unknown client = %v %v", ok, err)
	}
}

// The gauges name a target as a person knows it: from its first report on, and after a rename.
func TestTheGaugesNameTheTarget(t *testing.T) {
	r := leaseNewRig(t, nil, nil)
	lab := r.target("lab", 0)
	named := func(want string) {
		t.Helper()
		r.svc.RecordUsage(r.ctx, lab, protocol.NodeUsage{DiskTotalBytes: leasePtr(100 * leaseGiB), DiskUsedBytes: leasePtr(40 * leaseGiB)})
		if got := r.svc.StorageReadings(time.Now()); len(got) != 1 || got[0].TargetName != want || got[0].TargetID != lab {
			t.Errorf("readings = %+v, want %s", got, want)
		}
	}
	named("lab")
	if _, err := r.svc.PatchTarget(r.ctx, lab, targets.PatchTargetInput{Name: leasePtr("workshop")}); err != nil {
		t.Fatalf("rename: %v", err)
	}
	named("workshop")
	r.svc.ResetInMemory() // as after a restart
	named("workshop")
}
