package targets_test

import (
	"strings"
	"testing"

	"qits.wohlben.eu/qits-system-goservice/internal/targets"
)

// Reserved WORKSPACE leases (qits-4851): they take the slots a target keeps apart from its other
// workspaces, its desk pool, which the retired DESK slot type (qits-4856) left them.

const reservedOwner = "qits-workspaces-goservice"

func (f *offlineFleet) workspace(ref string, reserved bool) string {
	f.t.Helper()
	v, err := f.svc.CreateLease(f.ctx, reservedOwner, targets.CreateLeaseInput{
		SlotType: "WORKSPACE", OwnerRef: ref, WorkKey: ptrStr("ws-" + ref), PinTargetID: &f.lab, Reserved: reserved,
		Spec: map[string]any{"image": "registry.qits.wohlben.eu/qits/workspace:2026.1", "project": "p-1"},
	})
	if err != nil {
		f.t.Fatalf("create workspace lease %s: %v", ref, err)
	}
	if (v.Reserved != nil && *v.Reserved) != reserved || v.SlotType.String() != "WORKSPACE" {
		f.t.Fatalf("lease %s reads reserved %v, slot type %s", ref, v.Reserved, v.SlotType)
	}
	return v.ID
}

// reservedFleet is a fleet whose lab has 2 slots, 1 of them reserved, and is signed in.
func reservedFleet(t *testing.T) *offlineFleet {
	t.Helper()
	f := newOfflineFleet(t)
	f.allocExec(`update target set slots_total=2, slots_reported=2, reserved_desk=1, login_claude='PRESENT', capabilities='{"projectSessions":true}' where id=$1`, f.lab)
	return f
}

func TestOnlyAReservedWorkspaceTakesTheReservedSlot(t *testing.T) {
	f := reservedFleet(t)
	first, second := f.workspace("1", false), f.workspace("2", false)
	f.pass()
	if a, b := f.leaseRow(first).State, f.leaseRow(second).State; a != "GRANTED" || b != "QUEUED" {
		t.Fatalf("two plain workspaces read %s and %s: one slot is reserved", a, b)
	}
	// Asked for last, granted at once: the plain one before it in the queue still waits.
	reserved := f.workspace("3", true)
	f.pass()
	if got := f.leaseRow(reserved).State; got != "GRANTED" {
		t.Fatalf("the reserved workspace reads %s: %s", got, f.detail(reserved))
	}
	if got := f.leaseRow(second).State; got != "QUEUED" {
		t.Fatalf("the second plain workspace reads %s on a full target", got)
	}
}

func TestAStoredDeskLeaseCountsOnTheDeskPool(t *testing.T) {
	f := reservedFleet(t)
	f.lease("DESK", "qits-projects", "desk", ptrStr("desk-1"), &f.lab, nil, "RUNNING")
	// The desk holds the reserved slot, so a plain workspace may have the other one.
	plain := f.workspace("1", false)
	f.pass()
	if got := f.leaseRow(plain).State; got != "GRANTED" {
		t.Fatalf("the plain workspace reads %s: %s", got, f.detail(plain))
	}
	for _, c := range []struct {
		slot targets.SlotType
		held int
	}{{targets.SlotWorkspace, 1}, {targets.SlotDesk, 1}} {
		v, err := f.svc.Capacity(f.ctx, c.slot)
		if err != nil || int(v.Held) != c.held {
			t.Fatalf("%s holds %d (%v), want %d", c.slot, v.Held, err, c.held)
		}
	}
}

func TestOnlyAWorkspaceLeaseIsReserved(t *testing.T) {
	f := newOfflineFleet(t)
	mb := 100
	_, err := f.svc.CreateLease(f.ctx, "qits-release", targets.CreateLeaseInput{
		SlotType: "RELEASE", OwnerRef: "c", WorkKey: ptrStr("rel-c"), Reserved: true, ReleaseMemory: &mb,
		Spec: map[string]any{"image": "registry.qits.wohlben.eu/qits/build-images/maven:2026.1"},
	})
	if err == nil || !strings.Contains(err.Error(), "Only a WORKSPACE lease asks for reserved capacity") {
		t.Fatalf("a RELEASE lease asked for reserved capacity: %v", err)
	}
}

func TestANewDeskLeaseIsRefused(t *testing.T) {
	f := newOfflineFleet(t)
	for _, reserved := range []bool{false, true} {
		_, err := f.svc.CreateLease(f.ctx, "qits-projects", targets.CreateLeaseInput{
			SlotType: "DESK", OwnerRef: "desk", WorkKey: ptrStr("desk-1"), Reserved: reserved,
			Spec: map[string]any{"image": "registry.qits.wohlben.eu/qits/workspace:2026.1", "project": "p-1"},
		})
		if err == nil || !strings.Contains(err.Error(), "The DESK slot type is retired") {
			t.Fatalf("reserved %v: %v", reserved, err)
		}
	}
}

// The figures of ubuntu-16gb-fsn1-1, where the desk lives: one slot in total, reserved, no
// maximums, and the desk's lease granted by the version before. No other target takes the desk.
func TestTheDeskKeepsTheOnlySlotOfItsTarget(t *testing.T) {
	f := newOfflineFleet(t)
	f.allocExec(`update target set slots_total=1, slots_reported=2, reserved_desk=1, login_claude='PRESENT', capabilities='{"projectSessions":true}' where id=$1`, f.lab)

	plain := f.workspace("1", false)
	f.pass()
	if l := f.leaseRow(plain); l.State != "QUEUED" {
		t.Fatalf("a plain workspace on the free reserved slot reads %s", l.State)
	}
	// As the version before stored it: a WORKSPACE row with reserved set, granted and running.
	held := f.lease("WORKSPACE", reservedOwner, "1000178", ptrStr("ws-1000178"), &f.lab, nil, "RUNNING")
	f.allocExec("update lease set reserved=true where id=$1", held)
	counts := func(what string, workspace, desk int32) {
		t.Helper()
		v, err := f.svc.GetTargetView(f.ctx, f.lab)
		if err != nil || v.Used.Workspace == nil || v.Used.Desk == nil || *v.Used.Workspace != workspace || *v.Used.Desk != desk ||
			v.SlotsTotal != 1 || *v.Reservations.Desk != 1 {
			t.Fatalf("%s: %+v %v", what, v, err)
		}
	}
	counts("the held lease", 0, 1)
	second := f.workspace("2", true)
	f.pass()
	if a, b, c := f.leaseRow(held).State, f.leaseRow(plain).State, f.leaseRow(second).State; a != "RUNNING" || b != "QUEUED" || c != "QUEUED" {
		t.Fatalf("held %s, plain %s, second reserved %s", a, b, c)
	}
	// The desk's lease ends: the next reserved one takes the slot, past the older plain one.
	f.allocExec("update lease set state='ENDED', ended_at=now() where id=$1", held)
	f.pass()
	if b, c := f.leaseRow(plain).State, f.leaseRow(second).State; b != "QUEUED" || c != "GRANTED" {
		t.Fatalf("plain %s, second reserved %s", b, c)
	}
	counts("the next lease", 0, 1)
}
