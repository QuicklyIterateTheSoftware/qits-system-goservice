package targets_test

import (
	"testing"

	"qits.wohlben.eu/qits-system-goservice/internal/targets"
)

// Reserved WORKSPACE leases (qits-4851): they take the slots a target keeps apart from its other
// workspaces, which are its DESK reservation until the DESK slot type goes (qits-4856).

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

func TestADeskAndAReservedWorkspaceShareTheReservation(t *testing.T) {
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
	_, err := f.svc.CreateLease(f.ctx, "qits-projects", targets.CreateLeaseInput{
		SlotType: "DESK", OwnerRef: "desk", WorkKey: ptrStr("desk-1"), Reserved: true,
		Spec: map[string]any{"image": "registry.qits.wohlben.eu/qits/workspace:2026.1", "project": "p-1"},
	})
	if err == nil {
		t.Fatal("a DESK lease asked for reserved capacity and was taken")
	}
}
