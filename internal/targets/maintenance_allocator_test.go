package targets

import (
	"testing"
	"time"

	"qits.wohlben.eu/qits-integrations-golib/ids"
	"qits.wohlben.eu/qits-system-goservice/internal/apigen"
	"qits.wohlben.eu/qits-system-goservice/internal/store"
)

// MaintenanceAllocatorTest (qits-3705): the allocator and a target in maintenance. It grants
// nothing new of any type, says so in the words a queued lease and the capacity read show, and
// still places a running release lease's growth.

const (
	maProof         = "00000000-0000-0000-0000-00000000000a"
	maLab           = "00000000-0000-0000-0000-00000000000b"
	maInMaintenance = "target ws-proof is in maintenance until 18:00Z"
	maMB            = int64(1024 * 1024)
)

var maT0 = time.Date(2026, 12, 17, 8, 0, 0, 0, time.UTC)

// maTarget is a connected, signed-in target of 4 slots offering 8000 MB of release memory.
func maTarget(id, name string) TargetSlots {
	pool := 8000
	return TargetSlots{ID: id, Name: name, Total: 4, Connected: true, SignedIn: true, Release: ReleasePoolOf(&pool, 0)}
}

func maProofInMaintenance() TargetSlots {
	return maTarget(maProof, "ws-proof").WithMaintenance(maInMaintenance)
}

func maLease(slotType SlotType, pinnedTo string) AllocRequest {
	return AllocRequest{LeaseID: ids.New().String(), Type: slotType, RequestedAt: maT0, PinnedTo: pinnedTo}
}

func maRelease(pinnedTo string, chargeBytes int64, units int) AllocRequest {
	return AllocRequest{LeaseID: ids.New().String(), Type: apigen.SlotTypeRelease.String(), RequestedAt: maT0, PinnedTo: pinnedTo,
		ChargeBytes: chargeBytes, ReleaseUnits: units}
}

func maAllocate(targets []TargetSlots, req AllocRequest) AllocDecision {
	return Allocate(targets, []AllocRequest{req}, nil)[0]
}

func TestMaintenanceATargetInMaintenanceIsNotAvailable(t *testing.T) {
	if !maTarget(maProof, "ws-proof").Available() {
		t.Error("a plain target is available")
	}
	if maProofInMaintenance().Available() {
		t.Error("in maintenance, not available")
	}
	if !maProofInMaintenance().InMaintenance() {
		t.Error("InMaintenance")
	}
	if maProofInMaintenance().WithMaintenance("").InMaintenance() {
		t.Error("WithMaintenance(\"\") clears it")
	}
}

func TestMaintenanceItGrantsNoLeaseOfAnyType(t *testing.T) {
	for _, slotType := range []SlotType{apigen.SlotTypeWorkspace.String(), PoolDesk} {
		d := maAllocate([]TargetSlots{maProofInMaintenance()}, maLease(slotType, ""))
		if d.Granted() {
			t.Errorf("%s granted", slotType)
		}
		if want := "no target has a free " + slotType + " slot; " + maInMaintenance; d.Detail != want {
			t.Errorf("%s detail = %q, want %q", slotType, d.Detail, want)
		}
	}
	release := maAllocate([]TargetSlots{maProofInMaintenance()}, maRelease("", 1000*maMB, 1000))
	if release.Granted() {
		t.Error("release granted")
	}
	if want := NoReleaseTarget + "; " + maInMaintenance; release.Detail != want {
		t.Errorf("release detail = %q, want %q", release.Detail, want)
	}
}

func TestMaintenanceALeasePinnedToItWaitsAndSaysWhy(t *testing.T) {
	ws := maAllocate([]TargetSlots{maProofInMaintenance()}, maLease(apigen.SlotTypeWorkspace.String(), maProof))
	if ws.Granted() || ws.Detail != maInMaintenance {
		t.Errorf("workspace = %+v", ws)
	}
	release := maAllocate([]TargetSlots{maProofInMaintenance()}, maRelease(maProof, 1000*maMB, 1000))
	if release.Detail != maInMaintenance {
		t.Errorf("release = %+v", release)
	}
}

func TestMaintenanceAnUnpinnedLeaseGoesToAnotherTarget(t *testing.T) {
	d := maAllocate([]TargetSlots{maProofInMaintenance(), maTarget(maLab, "lab")}, maLease(apigen.SlotTypeWorkspace.String(), ""))
	if d.TargetID != maLab {
		t.Errorf("decision = %+v, want lab", d)
	}
}

func TestMaintenanceARunningReleaseLeasesGrowthIsStillPlaced(t *testing.T) {
	// A draining window lets running leases finish, and a growth is a running lease's.
	growth := maRelease(maProof, 0, 2000)
	growth.Growth = true
	runs := &releaseRuns{}
	if !runs.order(store.Lease{}, growth).Growth {
		t.Error("kept through the run's order key")
	}
	d := maAllocate([]TargetSlots{maProofInMaintenance()}, growth)
	if d.TargetID != maProof || d.Detail != "" {
		t.Errorf("decision = %+v", d)
	}
}

func TestMaintenanceTheCapacityReadCountsNothingThereAndSaysWhy(t *testing.T) {
	workspaces := Grantable([]TargetSlots{maProofInMaintenance(), maTarget(maLab, "lab")}, nil, apigen.SlotTypeWorkspace.String(), 0, nil)
	if workspaces[0].Grantable != 0 || workspaces[0].Detail == nil || *workspaces[0].Detail != maInMaintenance {
		t.Errorf("proof = %+v", workspaces[0])
	}
	if workspaces[1].Grantable != 4 {
		t.Errorf("lab = %+v", workspaces[1])
	}
	release := Grantable([]TargetSlots{maProofInMaintenance()}, nil, apigen.SlotTypeRelease.String(), 0, nil)
	if release[0].Grantable != 0 || release[0].Detail == nil || *release[0].Detail != maInMaintenance {
		t.Errorf("release = %+v", release[0])
	}
}

func TestMaintenanceIsTheFirstReasonGiven(t *testing.T) {
	// Disconnected and quarantined too: maintenance explains both, so it is what a lease reads.
	away := TargetSlots{ID: maProof, Name: "ws-proof", Total: 4, Connected: false, Quarantined: true, SignedIn: true}.
		WithMaintenance(maInMaintenance)
	if got := slotRefusal(away, PoolDesk, 0); got != maInMaintenance {
		t.Errorf("slotRefusal = %q", got)
	}
	if got := releaseRefusal(away, apigen.SlotTypeRelease.String(), 100, 100*maMB); got != maInMaintenance {
		t.Errorf("releaseRefusal = %q", got)
	}
}
