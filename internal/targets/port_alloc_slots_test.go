package targets

import (
	"testing"
	"time"

	"qits.wohlben.eu/qits-integrations-golib/ids"
	"qits.wohlben.eu/qits-system-goservice/internal/apigen"
	"qits.wohlben.eu/qits-system-goservice/internal/store"
)

// The slot rule, ported from the Java TargetAllocatorTest, TargetGrantableTest,
// TargetSettingsRefusalTest and SlotsByMemoryTest. CI and AGENT are retired (qits-4010, qits-4213),
// and the CI builder with them: the scenarios run on the workspace slots and the desk pool, the two left.

const allocSixG = 6 * allocGiB

func allocCounts(ws, desk int) map[SlotType]int {
	return map[SlotType]int{apigen.SlotTypeWorkspace.String(): ws, PoolDesk: desk}
}

func allocMax(ws, desk *int) map[SlotType]*int {
	return map[SlotType]*int{apigen.SlotTypeWorkspace.String(): ws, PoolDesk: desk}
}

func allocSlotTarget(id, name string, total int, reservations, used map[SlotType]int, signedIn bool) TargetSlots {
	return TargetSlots{ID: id, Name: name, Total: total, Reservations: reservations, Used: used, Connected: true, SignedIn: signedIn}
}

func allocReq(st SlotType, priority, secondsAfter int) AllocRequest {
	return AllocRequest{LeaseID: ids.New().String(), Type: st, Priority: priority, RequestedAt: allocT0.Add(time.Duration(secondsAfter) * time.Second)}
}

func allocCharged(st SlotType, secondsAfter int, charge int64) AllocRequest {
	r := allocReq(st, 0, secondsAfter)
	r.ChargeBytes = charge
	return r
}

func allocGrantedList(ds []AllocDecision) []bool {
	out := make([]bool, len(ds))
	for i, d := range ds {
		out[i] = d.Granted()
	}
	return out
}

func allocEqualBools(a, b []bool) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func TestAllocTheReservedSlotsStayFreeForTheirTypes(t *testing.T) {
	// T=6, workspace 2 and desk 1 reserved, 4 desks running: 4 + 1 + 2 = 7 > 6, one more desk does not
	// fit; 4 + 1 + 0 = 5, a workspace does, two in fact, and then the target is full.
	worked := allocSlotTarget(allocA, "alpha", 6, allocCounts(2, 1), allocCounts(0, 4), true)
	if SlotsFit(worked, PoolDesk) {
		t.Fatal("a 5th desk would take a reserved workspace slot")
	}
	worked.Used = allocCounts(0, 3)
	if !SlotsFit(worked, PoolDesk) {
		t.Fatal("a 4th desk fits: 3 + 1 + 2 = 6")
	}
	worked.Used = allocCounts(0, 4)
	if !SlotsFit(worked, apigen.SlotTypeWorkspace.String()) {
		t.Fatal("a workspace fits its reservation")
	}
	ds := Allocate([]TargetSlots{worked}, []AllocRequest{allocReq(apigen.SlotTypeWorkspace.String(), 0, 0), allocReq(apigen.SlotTypeWorkspace.String(), 0, 1), allocReq(PoolDesk, 0, 2)}, nil)
	if got := allocGrantedList(ds); !allocEqualBools(got, []bool{true, true, false}) {
		t.Fatalf("granted %v", got)
	}
	if ds[2].Detail != "no target has a free desk slot" {
		t.Fatalf("detail %q", ds[2].Detail)
	}
}

func TestAllocReservationsAboveTheTotalAreIgnored(t *testing.T) {
	shrunk := allocSlotTarget(allocA, "alpha", 4, allocCounts(3, 2), allocCounts(0, 3), true)
	if !ReservationsExceedTotal(4, shrunk.Reservations) || !SlotsFit(shrunk, PoolDesk) {
		t.Fatal("reservations above the total are ignored")
	}
	shrunk.Used = allocCounts(0, 4)
	if SlotsFit(shrunk, PoolDesk) {
		t.Fatal("a full target takes nothing")
	}
	if SlotsFit(allocSlotTarget(allocA, "alpha", 0, nil, nil, true), PoolDesk) {
		t.Fatal("a zero total takes nothing")
	}
	// A maximum still holds when the reservations are ignored.
	one := 1
	shrunk = allocSlotTarget(allocA, "alpha", 4, allocCounts(3, 2), allocCounts(0, 1), true)
	shrunk.Maximums = allocMax(nil, &one)
	if SlotsFit(shrunk, PoolDesk) || !SlotsFit(shrunk, apigen.SlotTypeWorkspace.String()) {
		t.Fatal("the maximum holds without reservations")
	}
}

func TestAllocTheQueueIsPriorityThenAgeAndPlacementTheMostFreeSlotsThenTheName(t *testing.T) {
	one := allocSlotTarget(allocA, "alpha", 1, nil, nil, true)
	old, urgent := allocReq(PoolDesk, 0, 0), allocReq(PoolDesk, 5, 10)
	ds := Allocate([]TargetSlots{one}, []AllocRequest{old, urgent}, nil)
	if ds[0].LeaseID != urgent.LeaseID || !ds[0].Granted() || ds[1].Granted() {
		t.Fatalf("priority first: %+v", ds)
	}
	// Same priority and time: by lease id.
	a := AllocRequest{LeaseID: "a", Type: PoolDesk, RequestedAt: allocT0}
	b := AllocRequest{LeaseID: "b", Type: PoolDesk, RequestedAt: allocT0}
	if got := sortRequests([]AllocRequest{b, a}); got[0].LeaseID != "a" {
		t.Fatalf("ties by lease id: %+v", got)
	}

	busy := allocSlotTarget(allocA, "alpha", 4, nil, allocCounts(0, 3), true)
	idle := allocSlotTarget(allocB, "beta", 4, nil, nil, true)
	if got := Allocate([]TargetSlots{busy, idle}, []AllocRequest{allocReq(PoolDesk, 0, 0)}, nil)[0].TargetID; got != allocB {
		t.Fatalf("most free: %s", got)
	}
	alphaIdle := allocSlotTarget(allocA, "alpha", 4, nil, nil, true)
	if got := Allocate([]TargetSlots{idle, alphaIdle}, []AllocRequest{allocReq(PoolDesk, 0, 0)}, nil)[0].TargetID; got != allocA {
		t.Fatalf("then the name: %s", got)
	}
	// Grants within one pass count at once.
	ds = Allocate([]TargetSlots{allocSlotTarget(allocA, "alpha", 2, nil, nil, true), allocSlotTarget(allocB, "beta", 1, nil, nil, true)},
		[]AllocRequest{allocReq(PoolDesk, 0, 0), allocReq(PoolDesk, 0, 1), allocReq(PoolDesk, 0, 2), allocReq(PoolDesk, 0, 3)}, nil)
	onA := 0
	for _, d := range ds {
		if d.TargetID == allocA {
			onA++
		}
	}
	if allocGranted(ds) != 3 || onA != 2 {
		t.Fatalf("3 granted, 2 on alpha: %+v", ds)
	}
}

func TestAllocPinsAndAvoidance(t *testing.T) {
	full := allocSlotTarget(allocA, "alpha", 1, nil, allocCounts(0, 1), true)
	idle := allocSlotTarget(allocB, "beta", 4, nil, nil, true)
	pinned := AllocRequest{LeaseID: ids.New().String(), Type: apigen.SlotTypeWorkspace.String(), RequestedAt: allocT0, PinnedTo: allocA}
	if d := Allocate([]TargetSlots{full, idle}, []AllocRequest{pinned}, nil)[0]; d.Granted() || d.Detail != "target alpha has no free WORKSPACE slot" {
		t.Fatalf("pinned on its target only: %+v", d)
	}
	pinned.PinnedTo = allocB
	if d := Allocate([]TargetSlots{full, idle}, []AllocRequest{pinned}, nil)[0]; d.TargetID != allocB {
		t.Fatalf("pinned is granted on its target: %+v", d)
	}

	roomy := allocSlotTarget(allocA, "alpha", 8, nil, nil, true)
	tight := allocSlotTarget(allocB, "beta", 2, nil, allocCounts(0, 1), true)
	avoid := func(pin, avoided string) AllocRequest {
		return AllocRequest{LeaseID: ids.New().String(), Type: PoolDesk, RequestedAt: allocT0, PinnedTo: pin, Avoiding: avoided}
	}
	if d := Allocate([]TargetSlots{roomy, tight}, []AllocRequest{avoid("", allocA)}, nil)[0]; d.TargetID != allocB {
		t.Fatalf("an avoided target is passed over: %+v", d)
	}
	quarantined := allocSlotTarget(ids.New().String(), "gamma", 4, nil, nil, true)
	quarantined.Quarantined = true
	fullB := allocSlotTarget(allocB, "beta", 1, nil, allocCounts(0, 1), true)
	if d := Allocate([]TargetSlots{roomy, fullB, quarantined}, []AllocRequest{avoid("", allocA)}, nil)[0]; d.TargetID != allocA {
		t.Fatalf("an avoided target takes it when no other can: %+v", d)
	}
	if d := Allocate([]TargetSlots{roomy, idle}, []AllocRequest{avoid(allocA, allocA)}, nil)[0]; d.TargetID != allocA {
		t.Fatalf("a pin wins over avoidance: %+v", d)
	}
	if d := Allocate([]TargetSlots{full}, []AllocRequest{avoid("", allocA)}, nil)[0]; d.Granted() || d.Detail != "no target has a free desk slot" {
		t.Fatalf("waits as any other: %+v", d)
	}
}

func TestAllocTheSignInGate(t *testing.T) {
	signedOut := allocSlotTarget(allocA, "alpha", 4, nil, nil, false)
	for _, st := range []SlotType{apigen.SlotTypeWorkspace.String(), PoolDesk} {
		d := Allocate([]TargetSlots{signedOut}, []AllocRequest{allocReq(st, 0, 0)}, nil)[0]
		if d.Granted() || d.Detail != "target alpha is not signed in: qits targets sign-in --target alpha" {
			t.Fatalf("%s: %+v", st, d)
		}
	}
	// Prefers a signed-in target.
	signedIn := allocSlotTarget(allocB, "beta", 2, nil, nil, true)
	if got := Allocate([]TargetSlots{allocSlotTarget(allocA, "alpha", 8, nil, nil, false), signedIn}, []AllocRequest{allocReq(apigen.SlotTypeWorkspace.String(), 0, 0)}, nil)[0].TargetID; got != allocB {
		t.Fatalf("signed in first: %s", got)
	}
	// Of two signed-out targets, the better one is named.
	other := allocSlotTarget(allocB, "beta", 8, nil, nil, false)
	if d := Allocate([]TargetSlots{signedOut, other}, []AllocRequest{allocReq(PoolDesk, 0, 0)}, nil)[0]; d.Detail != NotSignedInDetail("beta") {
		t.Fatalf("names the roomiest: %q", d.Detail)
	}
	pinned := AllocRequest{LeaseID: ids.New().String(), Type: PoolDesk, RequestedAt: allocT0, PinnedTo: allocA}
	if d := Allocate([]TargetSlots{signedOut}, []AllocRequest{pinned}, nil)[0]; d.Detail != NotSignedInDetail("alpha") {
		t.Fatalf("pinned: %q", d.Detail)
	}
	// A release lease is never gated by the sign-in.
	signedOut.Release = ReleasePoolOf(ptrInt(8000), 0)
	if d := Allocate([]TargetSlots{signedOut}, []AllocRequest{allocBuild(100)}, nil)[0]; d.TargetID != allocA {
		t.Fatalf("release is not gated: %+v", d)
	}
}

func TestAllocQuarantineAndDisconnection(t *testing.T) {
	q := allocSlotTarget(allocA, "alpha", 4, nil, nil, true)
	q.Quarantined = true
	off := allocSlotTarget(allocA, "alpha", 4, nil, nil, true)
	off.Connected = false
	for _, c := range []struct {
		target TargetSlots
		want   string
	}{{q, "target alpha is quarantined"}, {off, "target alpha is not connected"}} {
		if Allocate([]TargetSlots{c.target}, []AllocRequest{allocReq(PoolDesk, 0, 0)}, nil)[0].Granted() {
			t.Fatalf("%s: granted", c.want)
		}
		pinned := AllocRequest{LeaseID: ids.New().String(), Type: PoolDesk, RequestedAt: allocT0, PinnedTo: allocA}
		if d := Allocate([]TargetSlots{c.target}, []AllocRequest{pinned}, nil)[0]; d.Detail != c.want {
			t.Fatalf("detail %q, want %q", d.Detail, c.want)
		}
	}
	// A blocked lease does not hold back the ones behind it.
	signedOut := allocSlotTarget(allocA, "alpha", 4, nil, nil, false)
	signedOut.Release = ReleasePoolOf(ptrInt(8000), 0)
	ws := allocReq(apigen.SlotTypeWorkspace.String(), 9, 0)
	rel := allocBuild(100)
	ds := Allocate([]TargetSlots{signedOut}, []AllocRequest{ws, rel}, nil)
	if ds[0].Granted() || !ds[1].Granted() {
		t.Fatalf("decisions %+v", ds)
	}
}

func TestAllocMaximums(t *testing.T) {
	two := 2
	proof := func(deskUsed int) TargetSlots {
		tt := allocSlotTarget(allocA, "ws-proof", 8, allocCounts(1, 2), allocCounts(4, deskUsed), true)
		tt.Maximums = allocMax(nil, &two)
		return tt
	}
	queue := func(n int) []AllocRequest {
		var q []AllocRequest
		for i := 0; i < n; i++ {
			q = append(q, allocReq(PoolDesk, 0, i))
		}
		return q
	}
	ds := Allocate([]TargetSlots{proof(0)}, queue(6), nil)
	if got := allocGrantedList(ds); !allocEqualBools(got, []bool{true, true, false, false, false, false}) || ds[2].Detail != "no target has a free desk slot" {
		t.Fatalf("a maximum of two grants two: %v %q", got, ds[2].Detail)
	}
	noMax := proof(0)
	noMax.Maximums = nil
	if n := allocGranted(Allocate([]TargetSlots{noMax}, queue(6), nil)); n != 4 {
		t.Fatalf("without a maximum desks borrow every free slot: %d", n)
	}
	if !SlotsFit(proof(1), PoolDesk) || SlotsFit(proof(2), PoolDesk) {
		t.Fatal("the maximum counts what runs")
	}
	if got := allocGrantedList(Allocate([]TargetSlots{proof(1)}, queue(3), nil)); !allocEqualBools(got, []bool{true, false, false}) {
		t.Fatalf("the maximum counts grants within the pass: %v", got)
	}
	if !SlotsFit(proof(2), apigen.SlotTypeWorkspace.String()) {
		t.Fatal("a type at its maximum holds back no other")
	}
	pinned := AllocRequest{LeaseID: ids.New().String(), Type: PoolDesk, RequestedAt: allocT0, PinnedTo: allocA}
	if d := Allocate([]TargetSlots{proof(2)}, []AllocRequest{pinned}, nil)[0]; d.Detail != "target ws-proof runs its maximum of 2 desk lease(s)" {
		t.Fatalf("pinned at the maximum: %q", d.Detail)
	}
	nine := 9
	generous := allocSlotTarget(allocA, "alpha", 2, nil, nil, true)
	generous.Maximums = allocMax(nil, &nine)
	if n := allocGranted(Allocate([]TargetSlots{generous}, queue(4), nil)); n != 2 {
		t.Fatalf("a maximum above the total is no ceiling: %d", n)
	}
	zero := 0
	if CanEverRun(4, nil, allocMax(nil, &zero), PoolDesk) || !CanEverRun(4, nil, allocMax(nil, &zero), apigen.SlotTypeWorkspace.String()) {
		t.Fatal("a type with maximum zero can never run")
	}
	if CanEverRun(0, nil, nil, PoolDesk) {
		t.Fatal("no slots run nothing")
	}
}

// --- memory (qits-2362) ---

func allocLastAt(charge int64) map[SlotType]int64 {
	return map[SlotType]int64{apigen.SlotTypeWorkspace.String(): charge, PoolDesk: charge}
}

func allocMemTarget(reservations, used map[SlotType]int, capacity *int64, committed int64, last map[SlotType]int64) TargetSlots {
	t := allocSlotTarget(allocA, "ws-proof", 8, reservations, used, true)
	t.Memory = MemoryState{CapacityBytes: capacity, CommittedBytes: committed, LastCharge: last}
	return t
}

func allocBytes(v int64) *int64 { return &v }

func TestAllocMemoryIsOneMoreConjunct(t *testing.T) {
	capacity := Capacity(2*allocGiB, allocBytes(16*allocGiB))
	if capacity == nil || *capacity != 14*allocGiB {
		t.Fatalf("capacity %v", capacity)
	}
	if Capacity(2*allocGiB, nil) != nil || Capacity(2*allocGiB) != nil {
		t.Fatal("no figure, no capacity")
	}
	if c := Capacity(-1, allocBytes(42*allocGiB), allocBytes(62*allocGiB)); *c != 42*allocGiB {
		t.Fatalf("the smallest figure, a negative reserve none: %d", *c)
	}
	if c := Capacity(8*allocGiB, allocBytes(allocGiB)); *c != 0 {
		t.Fatalf("never below zero: %d", *c)
	}

	// The reproduction: desk 2 and workspace 4 at 6g on 14 GiB. The slots alone would take a fifth.
	tt := allocMemTarget(allocCounts(1, 2), allocCounts(4, 2), capacity, 6*allocSixG, allocLastAt(allocSixG))
	if !SlotsFit(tt, apigen.SlotTypeWorkspace.String()) || MemoryFits(tt, apigen.SlotTypeWorkspace.String(), allocSixG) {
		t.Fatal("slots fit, memory does not")
	}
	if d := Allocate([]TargetSlots{tt}, []AllocRequest{allocCharged(apigen.SlotTypeWorkspace.String(), 0, allocSixG)}, nil)[0]; d.Granted() || d.Detail != "no target has memory for a 6g WORKSPACE lease" {
		t.Fatalf("decision %+v", d)
	}
	pinned := allocCharged(apigen.SlotTypeWorkspace.String(), 0, allocSixG)
	pinned.PinnedTo = allocA
	if d := Allocate([]TargetSlots{tt}, []AllocRequest{pinned}, nil)[0]; d.Detail != "target ws-proof has no memory for a 6g WORKSPACE lease" {
		t.Fatalf("pinned: %q", d.Detail)
	}

	// Room: desk 2 running (12 GiB) on 32 GiB, the workspace reservation priced at 6g: 12 + 6 + 6.
	roomy := allocMemTarget(allocCounts(1, 2), allocCounts(0, 2), allocBytes(32*allocGiB), 2*allocSixG, allocLastAt(allocSixG))
	if !MemoryFits(roomy, apigen.SlotTypeWorkspace.String(), allocSixG) || !MemoryFits(roomy, PoolDesk, allocSixG) {
		t.Fatal("room for both")
	}

	// The other type's unused reservation holds its memory: 20 GiB, desk 2 reserved.
	oneWs := allocMemTarget(allocCounts(1, 2), allocCounts(1, 0), allocBytes(20*allocGiB), allocSixG, allocLastAt(allocSixG))
	if !SlotsFit(oneWs, apigen.SlotTypeWorkspace.String()) || MemoryFits(oneWs, apigen.SlotTypeWorkspace.String(), allocSixG) {
		t.Fatal("a second workspace leaves 2 × 6g for the desks: 6 + 12 + 6 > 20")
	}
	if !MemoryFits(oneWs, PoolDesk, allocSixG) {
		t.Fatal("a desk, whose own reservation is not held against it, fits")
	}
	neverDesk := allocMemTarget(allocCounts(1, 2), allocCounts(1, 0), allocBytes(20*allocGiB), allocSixG, map[SlotType]int64{apigen.SlotTypeWorkspace.String(): allocSixG})
	if !MemoryFits(neverDesk, apigen.SlotTypeWorkspace.String(), allocSixG) {
		t.Fatal("a type never granted is priced at nothing")
	}

	// Reservations above the total are ignored, and so is their memory.
	shrunk := allocMemTarget(allocCounts(3, 2), nil, allocBytes(7*allocGiB), 0, allocLastAt(allocSixG))
	shrunk.Total = 4
	if !MemoryFits(shrunk, PoolDesk, allocSixG) || MemoryFits(shrunk, PoolDesk, 8*allocGiB) {
		t.Fatal("ignored reservations hold no memory")
	}

	// No capacity reported is the slot rule alone.
	unknown := allocMemTarget(allocCounts(1, 2), allocCounts(4, 2), nil, 6*allocSixG, allocLastAt(allocSixG))
	if !MemoryFits(unknown, apigen.SlotTypeWorkspace.String(), allocSixG) {
		t.Fatal("unknown memory fits")
	}
	if got := allocGrantedList(Allocate([]TargetSlots{unknown}, []AllocRequest{allocCharged(apigen.SlotTypeWorkspace.String(), 0, allocSixG), allocCharged(apigen.SlotTypeWorkspace.String(), 1, allocSixG)}, nil)); !allocEqualBools(got, []bool{true, true}) {
		t.Fatalf("granted %v", got)
	}

	// A lease without a limit is charged nothing.
	full := allocMemTarget(allocCounts(1, 2), allocCounts(0, 2), allocBytes(2*allocSixG), 2*allocSixG, allocLastAt(allocSixG))
	if !MemoryFits(full, apigen.SlotTypeWorkspace.String(), 0) || MemoryFits(full, apigen.SlotTypeWorkspace.String(), 1) {
		t.Fatal("full to the byte")
	}

	// Memory grants in one pass count at once: 14 GiB, nothing ever granted, three 6g desks.
	empty := allocMemTarget(allocCounts(1, 2), nil, allocBytes(14*allocGiB), 0, nil)
	ds := Allocate([]TargetSlots{empty}, []AllocRequest{allocCharged(PoolDesk, 0, allocSixG), allocCharged(PoolDesk, 1, allocSixG), allocCharged(PoolDesk, 2, allocSixG)}, nil)
	if got := allocGrantedList(ds); !allocEqualBools(got, []bool{true, true, false}) || ds[2].Detail != "no target has memory for a 6g desk lease" {
		t.Fatalf("granted %v %q", got, ds[2].Detail)
	}
	// A grant's charge prices its type's reservation for the rest of the pass.
	wsTwo := allocMemTarget(allocCounts(2, 0), nil, allocBytes(14*allocGiB), 0, nil)
	if got := allocGrantedList(Allocate([]TargetSlots{wsTwo}, []AllocRequest{allocCharged(apigen.SlotTypeWorkspace.String(), 0, allocSixG), allocCharged(PoolDesk, 1, allocSixG)}, nil)); !allocEqualBools(got, []bool{true, false}) {
		t.Fatalf("granted %v", got)
	}
	// A target short of memory leaves the lease to one that has it.
	short := allocSlotTarget(allocA, "alpha", 8, nil, nil, true)
	short.Memory.CapacityBytes = allocBytes(4 * allocGiB)
	has := allocSlotTarget(allocB, "beta", 2, nil, nil, true)
	has.Memory.CapacityBytes = allocBytes(8 * allocGiB)
	if got := Allocate([]TargetSlots{short, has}, []AllocRequest{allocCharged(PoolDesk, 0, allocSixG)}, nil)[0].TargetID; got != allocB {
		t.Fatalf("placed on %s", got)
	}
	// A lease with no limit is sized as "a desk lease".
	if got := sizedLease(PoolDesk, 0); got != "a desk lease" {
		t.Fatalf("sizedLease = %q", got)
	}
}

func TestAllocReservationsTheMemoryCannotMeetAreHonouredInOrder(t *testing.T) {
	// 14 GiB, workspace 1 and desk 2 reserved at 6g: workspace comes first in AllSlotTypes order,
	// so it is honoured 1 (8 GiB left), and desk ⌊8/6⌋ = 1.
	empty := allocMemTarget(allocCounts(1, 2), nil, allocBytes(14*allocGiB), 0, allocLastAt(allocSixG))
	h := HonouredReservations(empty)
	if h[apigen.SlotTypeWorkspace.String()] != 1 || h[PoolDesk] != 1 {
		t.Fatalf("honoured %v", h)
	}
	// 32 GiB honours them all.
	if h := HonouredReservations(allocMemTarget(allocCounts(1, 2), nil, allocBytes(32*allocGiB), 0, allocLastAt(allocSixG))); h[apigen.SlotTypeWorkspace.String()] != 1 || h[PoolDesk] != 2 {
		t.Fatalf("honoured %v", h)
	}
	// Ignored reservations honour nothing; unknown memory honours them as asked.
	shrunk := allocMemTarget(allocCounts(5, 5), nil, allocBytes(14*allocGiB), 0, allocLastAt(allocSixG))
	if h := HonouredReservations(shrunk); h[apigen.SlotTypeWorkspace.String()] != 0 || h[PoolDesk] != 0 {
		t.Fatalf("honoured %v", h)
	}
	if h := HonouredReservations(allocMemTarget(allocCounts(1, 2), nil, nil, 0, allocLastAt(allocSixG))); h[apigen.SlotTypeWorkspace.String()] != 1 || h[PoolDesk] != 2 {
		t.Fatalf("honoured %v", h)
	}
	// One desk running: the workspace's honoured reservation is held first, so a second desk finds
	// 6 + 6 (workspace) + 6 = 18 > 14, while a workspace finds 6 + 0 (desk: 1 honoured, 1 used) + 6.
	oneDesk := allocMemTarget(allocCounts(1, 2), allocCounts(0, 1), allocBytes(14*allocGiB), allocSixG, allocLastAt(allocSixG))
	if MemoryFits(oneDesk, PoolDesk, allocSixG) {
		t.Fatal("a second desk does not fit")
	}
	if !MemoryFits(oneDesk, apigen.SlotTypeWorkspace.String(), allocSixG) {
		t.Fatal("a workspace fits")
	}
}

// --- what the targets could still grant (TargetGrantableTest) ---

func allocGrantableOf(all []TargetGrantable, id string) TargetGrantable {
	for _, g := range all {
		if g.TargetID == id {
			return g
		}
	}
	return TargetGrantable{}
}

func TestAllocWhatTheTargetsCouldStillGrantOfASlotType(t *testing.T) {
	const local, proofID, station = "00000000-0000-0000-0000-000000000001", "00000000-0000-0000-0000-000000000002", "00000000-0000-0000-0000-000000000003"
	three := 3
	proof := func(used map[SlotType]int, maxWs *int) TargetSlots {
		committed := int64(0)
		for _, n := range used {
			committed += int64(n) * allocSixG
		}
		tt := allocSlotTarget(proofID, "ws-proof", 8, allocCounts(3, 2), used, true)
		tt.Maximums = allocMax(maxWs, nil)
		tt.Memory = MemoryState{CapacityBytes: Capacity(2*allocGiB, allocBytes(42*allocGiB)), CommittedBytes: committed, LastCharge: allocLastAt(allocSixG)}
		return tt
	}
	localhost := allocSlotTarget(local, "localhost", 2, allocCounts(0, 2), allocCounts(0, 2), true)
	workstation := allocSlotTarget(station, "workstation", 6, allocCounts(0, 6), nil, true)
	workstation.Connected = false

	all := Grantable([]TargetSlots{localhost, proof(allocCounts(3, 2), &three), workstation}, nil, apigen.SlotTypeWorkspace.String(), allocSixG, nil)
	sum := 0
	for _, g := range all {
		sum += g.Grantable
	}
	p := allocGrantableOf(all, proofID)
	if sum != 0 || p.Held != 3 || p.Detail == nil || *p.Detail != "target ws-proof runs its maximum of 3 WORKSPACE lease(s)" {
		t.Fatalf("the estate grants no workspace: %+v", all)
	}
	if d := allocGrantableOf(all, local).Detail; d == nil || *d != "target localhost has no free WORKSPACE slot" {
		t.Fatalf("localhost %v", d)
	}
	if d := allocGrantableOf(all, station).Detail; d == nil || *d != "target workstation is not connected" {
		t.Fatalf("workstation %v", d)
	}

	// Without a maximum ws-proof is still held by its memory: 40 GiB, 5 × 6g + a 6th = 36 ≤ 40, a 7th not.
	g := Grantable([]TargetSlots{proof(allocCounts(3, 2), nil)}, nil, apigen.SlotTypeWorkspace.String(), allocSixG, nil)[0]
	if g.Grantable != 1 || g.Detail == nil || *g.Detail != "target ws-proof has no memory for a 6g WORKSPACE lease" {
		t.Fatalf("held by memory: %+v %v", g, *g.Detail)
	}
	g = Grantable([]TargetSlots{proof(nil, &three)}, nil, apigen.SlotTypeWorkspace.String(), allocSixG, nil)[0]
	if g.Grantable != 3 || g.Held != 0 || *g.Detail != "target ws-proof runs its maximum of 3 WORKSPACE lease(s)" {
		t.Fatalf("an empty ws-proof: %+v", g)
	}
	// A lease already queued takes its place first; held is what it holds now.
	before := Grantable([]TargetSlots{proof(allocCounts(1, 0), &three)}, nil, apigen.SlotTypeWorkspace.String(), allocSixG, nil)[0]
	queued := allocCharged(apigen.SlotTypeWorkspace.String(), 0, allocSixG)
	after := Grantable([]TargetSlots{proof(allocCounts(1, 0), &three)}, []AllocRequest{queued}, apigen.SlotTypeWorkspace.String(), allocSixG, nil)[0]
	if before.Grantable != 2 || after.Grantable != 1 || after.Held != 1 {
		t.Fatalf("before %+v after %+v", before, after)
	}
	// A signed-out target grants no workspace and says why.
	out := Grantable([]TargetSlots{allocSlotTarget(local, "localhost", 4, nil, nil, false)}, nil, apigen.SlotTypeWorkspace.String(), allocSixG, nil)[0]
	if out.Grantable != 0 || *out.Detail != NotSignedInDetail("localhost") {
		t.Fatalf("signed out %+v", out)
	}
	// A type never run there is priced like the others; never granted anywhere, at nothing.
	fresh := allocSlotTarget(local, "fresh", 4, nil, nil, true)
	fresh.Memory.CapacityBytes = Capacity(2*allocGiB, allocBytes(16*allocGiB))
	g = Grantable([]TargetSlots{fresh}, nil, apigen.SlotTypeWorkspace.String(), allocSixG, nil)[0]
	if g.Grantable != 2 || *g.Detail != "target fresh has no memory for a 6g WORKSPACE lease" {
		t.Fatalf("priced at 6g: %+v", g)
	}
	g = Grantable([]TargetSlots{fresh}, nil, apigen.SlotTypeWorkspace.String(), -1, nil)[0]
	if g.Grantable != 4 || *g.Detail != "target fresh has no free WORKSPACE slot" {
		t.Fatalf("priced at nothing: %+v", g)
	}
	// A target in maintenance grants nothing and says so.
	m := fresh.WithMaintenance("target fresh is in maintenance until cleared")
	g = Grantable([]TargetSlots{m}, nil, PoolDesk, 0, nil)[0]
	if g.Grantable != 0 || *g.Detail != "target fresh is in maintenance until cleared" {
		t.Fatalf("maintenance %+v", g)
	}
	if mr := Grantable([]TargetSlots{m.WithMaintenance("  ")}, nil, PoolDesk, 0, nil)[0]; mr.Grantable != 4 {
		t.Fatalf("blank maintenance is none: %+v", mr)
	}
}

// --- the settings a target's memory refuses (TargetSettingsRefusalTest) ---

func TestAllocSettingsTheMemoryCannotHoldAreRefused(t *testing.T) {
	refusal := func(total int, res map[SlotType]int, max map[SlotType]*int, capacity *int64, last map[SlotType]int64) string {
		return SettingsRefusal(TargetSlots{ID: allocA, Name: "workstation", Total: total, Reservations: res, Maximums: max, Connected: true, SignedIn: true,
			Memory: MemoryState{CapacityBytes: capacity, LastCharge: last}})
	}
	c29 := allocBytes(allocGiBs(29.2))
	six, four, three := 6, 4, 3
	cases := []struct {
		name string
		got  string
		want string
	}{
		{"six reserved desks on 29.2 GiB", refusal(8, allocCounts(0, 6), nil, c29, allocLastAt(allocSixG)),
			"target workstation can honour at most 4 desk reserved lease(s) of 6 GiB (29.2 GiB), not 6 desk"},
		{"four reserved desks fit", refusal(8, allocCounts(0, 4), nil, c29, allocLastAt(allocSixG)), ""},
		{"a desk maximum of six", refusal(8, nil, allocMax(nil, &six), c29, allocLastAt(allocSixG)),
			"target workstation holds at most 4 desk lease(s) of 6 GiB (29.2 GiB), not 6"},
		{"a desk maximum of four", refusal(8, nil, allocMax(nil, &four), c29, allocLastAt(allocSixG)), ""},
		{"a type never granted there", refusal(8, allocCounts(0, 6), allocMax(nil, &six), c29, nil), ""},
		{"an unset maximum", refusal(8, nil, allocMax(nil, nil), c29, allocLastAt(allocSixG)), ""},
		{"reservations above the total", refusal(4, allocCounts(3, 3), nil, c29, allocLastAt(allocSixG)), ""},
		{"an unknown capacity", refusal(8, allocCounts(0, 6), allocMax(&six, &six), nil, allocLastAt(allocSixG)), ""},
		{"two types at one price", refusal(8, allocCounts(3, 3), nil, allocBytes(30*allocGiB), allocLastAt(allocSixG)),
			"target workstation can honour at most 3 WORKSPACE and 2 desk reserved lease(s) of 6 GiB (30 GiB), not 3 WORKSPACE and 3 desk"},
		{"different charges per type", refusal(8, allocCounts(3, 1), nil, allocBytes(20*allocGiB), map[SlotType]int64{apigen.SlotTypeWorkspace.String(): allocSixG, PoolDesk: 4 * allocGiB}),
			"target workstation can honour at most 3 WORKSPACE of 6 GiB and 0 desk of 4 GiB reserved lease(s) (20 GiB), not 3 WORKSPACE and 1 desk"},
		{"a workspace maximum of three", refusal(8, nil, allocMax(&three, nil), allocBytes(14*allocGiB), allocLastAt(allocSixG)),
			"target workstation holds at most 2 WORKSPACE lease(s) of 6 GiB (14 GiB), not 3"},
	}
	for _, c := range cases {
		if c.got != c.want {
			t.Errorf("%s: %q, want %q", c.name, c.got, c.want)
		}
	}
	if joinEnglish(nil) != "" || joinEnglish([]string{"a", "b", "c"}) != "a, b and c" {
		t.Error("joinEnglish")
	}
}

// --- the slots a target's memory holds (SlotsByMemoryTest) ---

func TestAllocSlotsByMemory(t *testing.T) {
	workstation := Capacity(2*allocGiB, nil, allocBytes(allocGiBs(31.2)))
	six := map[SlotType]int64{apigen.SlotTypeWorkspace.String(): allocSixG, PoolDesk: allocSixG}
	if got := SlotsByMemory(workstation, nil, six); got == nil || *got != 4 {
		t.Fatalf("29.2 / 6 = 4: %v", got)
	}
	proof := Capacity(2*allocGiB, allocBytes(42*allocGiB), allocBytes(allocGiBs(62.2)))
	if got := SlotsByMemory(proof, nil, six); got == nil || *got != 6 {
		t.Fatalf("40 / 6 = 6: %v", got)
	}
	if SlotsByMemory(Capacity(2*allocGiB), nil, six) != nil {
		t.Fatal("no memory reported derives nothing")
	}
	if SlotsByMemory(workstation, nil, map[SlotType]int64{}) != nil || SlotsByMemory(workstation, nil, map[SlotType]int64{PoolDesk: 0}) != nil {
		t.Fatal("no price derives nothing")
	}
	prices := map[SlotType]int64{apigen.SlotTypeWorkspace.String(): allocSixG, PoolDesk: 4 * allocGiB}
	zero := 0
	if got := SlotsByMemory(workstation, nil, prices); *got != 7 {
		t.Fatalf("4g desks fit seven: %d", *got)
	}
	if got := SlotsByMemory(workstation, allocMax(nil, &zero), prices); *got != 4 {
		t.Fatalf("a desk that never runs is excluded: %d", *got)
	}
	if got := SlotsByMemory(allocBytes(-1), nil, six); *got != 0 {
		t.Fatalf("a negative capacity holds none: %d", *got)
	}
	if got := SlotsByMemory(allocBytes(1<<62), nil, map[SlotType]int64{PoolDesk: 1}); *got != 1<<31-1 {
		t.Fatalf("capped at MaxInt32: %d", *got)
	}

	i32 := func(v int32) *int32 { return &v }
	effective := []struct {
		setting, byMem, reported *int32
		want                     int
		source                   string
	}{
		{i32(2), i32(3), i32(6), 2, "SETTING"},
		{i32(4), i32(3), i32(6), 3, "MEMORY"},
		{nil, i32(3), i32(6), 3, "MEMORY"},
		{i32(3), i32(3), i32(6), 3, "SETTING"},
		{i32(8), nil, i32(6), 8, "SETTING"},
		{nil, nil, i32(6), 6, "REPORTED"},
		{nil, nil, nil, 0, "REPORTED"},
	}
	for _, e := range effective {
		if got := EffectiveSlots(e.setting, e.byMem, e.reported); got != e.want {
			t.Errorf("EffectiveSlots = %d, want %d", got, e.want)
		}
		if got := slotsSource(store.Target{SlotsSetting: e.setting, SlotsByMemory: e.byMem}); got != e.source {
			t.Errorf("slotsSource = %s, want %s", got, e.source)
		}
	}
}

func TestAllocMemoryStateAndTargetSlotsArePersistentValues(t *testing.T) {
	m := MemoryState{LastCharge: map[SlotType]int64{PoolDesk: 1}}
	next := m.Plus(apigen.SlotTypeWorkspace.String(), -5)
	if next.CommittedBytes != 0 || next.LastCharge[apigen.SlotTypeWorkspace.String()] != 0 || len(m.LastCharge) != 1 {
		t.Fatalf("Plus copies and clamps: %+v / %+v", m, next)
	}
	tt := allocSlotTarget(allocA, "alpha", 4, nil, map[SlotType]int{PoolDesk: 1}, true)
	after := tt.PlusRequest(allocImage(500))
	if tt.Used[apigen.SlotTypeImageBuild.String()] != 0 || after.Used[apigen.SlotTypeImageBuild.String()] != 1 || after.Release.Building != 500 || after.Release.Used != 500 {
		t.Fatalf("PlusRequest of an image build: %+v", after)
	}
	if after.UsedTotal() != 1 {
		t.Fatalf("an image build takes no slot: %d", after.UsedTotal())
	}
	if (AllocRequest{Type: PoolDesk, ChargeBytes: allocGiB}).PoolHold() != 0 {
		t.Fatal("a slot lease holds no pool")
	}
	started := allocT0
	r := AllocRequest{RequestedAt: allocT0.Add(time.Hour), RunStartedAt: &started}
	if !r.OrderedAt().Equal(started) {
		t.Fatal("ordered by its run's start")
	}
	if r.After(RunKeep{Priority: 0, StartedAt: allocT0.Add(-time.Minute)}) != true || r.After(RunKeep{Priority: 0}) {
		t.Fatal("After: an older run is ahead, an unknown start is not")
	}
	if !r.After(RunKeep{Priority: 1}) || (AllocRequest{Priority: 2}).After(RunKeep{Priority: 1}) {
		t.Fatal("After: by priority first")
	}
}

func allocGiBs(g float64) int64 { return int64(g * float64(allocGiB)) }
