package targets

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"qits.wohlben.eu/qits-integrations-golib/ids"
	"qits.wohlben.eu/qits-system-goservice/internal/apigen"
)

// Ported from the Java ReleaseAllocatorTest (qits-3371 and after): the RELEASE rule hands out
// release memory by the MB, not slots; image builds share a builder; runs keep what their next
// step needs; CPUs and learned peaks bound what a node takes.

const (
	allocGiB  = int64(1024 * 1024 * 1024)
	allocMB   = int64(1024 * 1024)
	allocIdle = 128
	allocA    = "00000000-0000-0000-0000-00000000000a"
	allocB    = "00000000-0000-0000-0000-00000000000b"
	allocWS   = "00000000-0000-0000-0000-000000000001"
	allocLap  = "00000000-0000-0000-0000-000000000002"
	allocPrf  = "00000000-0000-0000-0000-000000000003"
)

var (
	allocT0      = time.Date(2026, 12, 7, 8, 0, 0, 0, time.UTC)
	allocCounter int
)

func allocNext() time.Time {
	allocCounter++
	return allocT0.Add(time.Duration(allocCounter) * time.Second)
}

// allocRelTarget is a connected target of slots slots offering pool MB of release memory, poolUsed held.
func allocRelTarget(id, name string, slots, pool, poolUsed int) TargetSlots {
	return TargetSlots{ID: id, Name: name, Total: slots, Connected: true, Release: ReleasePoolOf(&pool, poolUsed)}
}

func allocBuild(mb int) AllocRequest {
	return AllocRequest{LeaseID: ids.New().String(), Type: apigen.SlotTypeRelease.String(), RequestedAt: allocNext(), ChargeBytes: int64(mb) * allocMB, ReleaseUnits: mb}
}

func allocCheckout(chargeBytes int64) AllocRequest {
	return AllocRequest{LeaseID: ids.New().String(), Type: apigen.SlotTypeRelease.String(), RequestedAt: allocNext(), ChargeBytes: chargeBytes}
}

func allocImage(mb int) AllocRequest {
	return AllocRequest{LeaseID: ids.New().String(), Type: apigen.SlotTypeImageBuild.String(), RequestedAt: allocNext(), ChargeBytes: allocMB, ReleaseUnits: mb}
}

func allocPreparer(target string) AllocRequest {
	return AllocRequest{LeaseID: ids.New().String(), Type: apigen.SlotTypeRelease.String(), Priority: 10, RequestedAt: allocT0, PinnedTo: target, ChargeBytes: 6144 * allocMB}
}

// allocGrowth is a growth of a lease placed on target: it holds held and asks to hold wanted.
func allocGrowth(lease, target string, held, wanted int, asked time.Time) AllocRequest {
	return AllocRequest{LeaseID: lease, Type: apigen.SlotTypeRelease.String(), RequestedAt: asked, PinnedTo: target, ReleaseUnits: maxInt(0, wanted-held)}
}

func allocForRun(r AllocRequest, run string, started time.Time, priority int) AllocRequest {
	r.Run = run
	r.RunStartedAt = &started
	r.Priority = priority
	return r
}

func allocWithBuilder(id, name string, pool, used, building int) TargetSlots {
	t := allocRelTarget(id, name, 4, pool, used)
	t.Release.Builder = 8192
	t.Release.Building = building
	return t
}

func allocGranted(ds []AllocDecision) int {
	n := 0
	for _, d := range ds {
		if d.Granted() {
			n++
		}
	}
	return n
}

func allocByLease(ds []AllocDecision) map[string]AllocDecision {
	m := map[string]AllocDecision{}
	for _, d := range ds {
		m[d.LeaseID] = d
	}
	return m
}

func TestAllocAFourGigabyteLeaseOnAnEightGigabyteTargetLeavesRoomForFourThousandMore(t *testing.T) {
	eight := allocRelTarget(allocA, "alpha", 4, 8000, 0)
	if got := allocGranted(Allocate([]TargetSlots{eight}, []AllocRequest{allocBuild(4000)}, nil)); got != 1 {
		t.Fatalf("granted %d, want 1", got)
	}
	after := eight.PlusRequest(allocBuild(4000))
	if after.Release.Free() != 4000 {
		t.Fatalf("free %d, want 4000", after.Release.Free())
	}
	if why := requestRefusal(after, allocBuild(4000)); why != "" {
		t.Fatalf("4000 more fit: %q", why)
	}
	if why := requestRefusal(after, allocBuild(4001)); !strings.Contains(why, "has 4000 of 8000 MB of release memory free") {
		t.Fatalf("refusal %q", why)
	}
}

func TestAllocAnyNumberOfLeasesFitWhileTheirMemoryFits(t *testing.T) {
	// One slot, already taken by a desk: RELEASE takes none, so 8 leases of 1000 MB fit and a 9th waits.
	one := allocRelTarget(allocA, "alpha", 1, 8000, 0)
	one.Used = map[SlotType]int{PoolDesk: 1}
	var queue []AllocRequest
	for i := 0; i < 9; i++ {
		queue = append(queue, allocBuild(1000))
	}
	ds := Allocate([]TargetSlots{one}, queue, nil)
	if allocGranted(ds) != 8 || ds[8].Detail != "no target has 1000 MB of release memory free" {
		t.Fatalf("decisions %+v", ds)
	}

	queue = nil
	for i := 0; i < 40; i++ {
		queue = append(queue, allocBuild(100))
	}
	queue = append(queue, allocBuild(4000), allocBuild(1))
	ds = Allocate([]TargetSlots{allocRelTarget(allocA, "alpha", 2, 8000, 0)}, queue, nil)
	if allocGranted(ds) != 41 || ds[41].Granted() {
		t.Fatalf("forty of 100 and one of 4000 fit, the 42nd waits: %d granted", allocGranted(ds))
	}
}

func TestAllocReleaseLeasesTakeNoSlotAndTheSlotRuleNeverGrantsOne(t *testing.T) {
	busy := allocRelTarget(allocA, "alpha", 2, 8000, 5000)
	busy.Used = map[SlotType]int{apigen.SlotTypeRelease.String(): 5}
	if busy.UsedTotal() != 0 || busy.Free() != 2 {
		t.Fatalf("used %d free %d", busy.UsedTotal(), busy.Free())
	}
	if SlotsFit(busy, apigen.SlotTypeRelease.String()) || SlotsFit(busy, apigen.SlotTypeImageBuild.String()) {
		t.Fatal("the slot rule grants no release lease")
	}
	if CanEverRun(4, nil, nil, apigen.SlotTypeRelease.String()) {
		t.Fatal("RELEASE never runs by slots")
	}
	if !CanEverRun(4, nil, nil, PoolDesk) {
		t.Fatal("a DESK runs on 4 free slots")
	}
}

func TestAllocATargetWithoutReleaseMemoryOrAvailabilityTakesNoReleaseLease(t *testing.T) {
	none := Allocate([]TargetSlots{allocRelTarget(allocA, "alpha", 4, 0, 0)}, []AllocRequest{allocBuild(1), allocCheckout(0)}, nil)
	for _, d := range none {
		if d.Detail != NoReleaseTarget {
			t.Fatalf("detail %q, want %q", d.Detail, NoReleaseTarget)
		}
	}
	quarantined := allocRelTarget(allocA, "alpha", 4, 8000, 0)
	quarantined.Quarantined = true
	gone := allocRelTarget(allocB, "beta", 4, 8000, 0)
	gone.Connected = false
	if d := Allocate([]TargetSlots{quarantined, gone}, []AllocRequest{allocBuild(1)}, nil)[0]; d.Detail != NoReleaseTarget {
		t.Fatalf("detail %q", d.Detail)
	}
	if why := requestRefusal(quarantined, allocBuild(1)); why != "target alpha is quarantined" {
		t.Fatalf("refusal %q", why)
	}
	if why := requestRefusal(gone, allocBuild(1)); why != "target beta is not connected" {
		t.Fatalf("refusal %q", why)
	}
	if why := requestRefusal(allocRelTarget(allocA, "alpha", 4, 0, 0), allocBuild(1)); why != "target alpha offers no release memory" {
		t.Fatalf("refusal %q", why)
	}
}

func TestAllocAReleaseLeaseGoesWhereTheMostReleaseMemoryIsFree(t *testing.T) {
	alpha := allocRelTarget(allocA, "alpha", 4, 8000, 6000)
	beta := allocRelTarget(allocB, "beta", 1, 4000, 0)
	if got := Allocate([]TargetSlots{alpha, beta}, []AllocRequest{allocBuild(1000)}, nil)[0].TargetID; got != allocB {
		t.Fatalf("placed on %s, want beta", got)
	}
	if got := VolumeTarget([]TargetSlots{alpha, beta}, nil, nil, nil, nil); got != allocB {
		t.Fatalf("volume on %s, want beta", got)
	}
}

func TestAllocAPinnedReleaseLeaseWaitsOnItsVolumesTargetOnly(t *testing.T) {
	alpha := allocRelTarget(allocA, "alpha", 4, 8000, 6000)
	beta := allocRelTarget(allocB, "beta", 4, 8000, 0)
	pinned := AllocRequest{LeaseID: ids.New().String(), Type: apigen.SlotTypeRelease.String(), RequestedAt: allocT0, PinnedTo: allocA, ChargeBytes: 4000 * allocMB, ReleaseUnits: 4000}
	d := Allocate([]TargetSlots{alpha, beta}, []AllocRequest{pinned}, nil)[0]
	if d.Granted() || d.Detail != "target alpha has 2000 of 8000 MB of release memory free, not 4000" {
		t.Fatalf("decision %+v", d)
	}
	gone := Allocate([]TargetSlots{beta}, []AllocRequest{pinned}, nil)[0]
	if gone.Granted() || gone.Detail != "the target it is pinned to is gone" {
		t.Fatalf("pinned to a gone target: %+v", gone)
	}
}

func TestAllocTheReleasePoolIsItsOwnAndNeverChargedToTheMemoryBesideIt(t *testing.T) {
	cap6 := 6 * allocGiB
	full := allocRelTarget(allocA, "alpha", 4, 8000, 0)
	full.Memory = MemoryState{CapacityBytes: &cap6, CommittedBytes: 6 * allocGiB}
	if why := requestRefusal(full, allocBuild(8000)); why != "" {
		t.Fatalf("the pool is its own: %q", why)
	}
	if after := full.PlusRequest(allocBuild(8000)); after.Memory.CommittedBytes != 6*allocGiB {
		t.Fatalf("committed %d: the 8000 MB are not in the memory", after.Memory.CommittedBytes)
	}

	// qits-3950: a 0 MB lease holds its 1g limit of the pool, and none of the memory beside it.
	poolFull := allocRelTarget(allocA, "alpha", 4, 8000, 8000)
	if why := requestRefusal(poolFull, allocCheckout(allocGiB)); why != "target alpha has 0 of 8000 MB of release memory free, not 1024" {
		t.Fatalf("refusal %q", why)
	}
	if why := requestRefusal(full, allocCheckout(allocGiB)); why != "" {
		t.Fatalf("the memory beside is not asked: %q", why)
	}
	after := full.PlusRequest(allocCheckout(allocGiB))
	if after.Release.Used != 1024 || after.Memory.CommittedBytes != 6*allocGiB {
		t.Fatalf("after a checkout: used %d committed %d", after.Release.Used, after.Memory.CommittedBytes)
	}
}

func TestAllocALeaseHoldsTheLargerOfItsMegabytesAndItsLimit(t *testing.T) {
	cases := []struct {
		units int
		limit int64
		want  int
	}{
		{0, allocGiB, 1024},
		{0, 6144 * allocMB, 6144},
		{3000, 3000 * allocMB, 3000},
		{4000, allocGiB, 4000},
		{0, 1, 1},
		{0, 0, 0},
		{-5, 0, 0},
		{0, 1 << 62, 1<<31 - 1},
	}
	for _, c := range cases {
		if got := PoolHold(c.units, c.limit); got != c.want {
			t.Errorf("PoolHold(%d, %d) = %d, want %d", c.units, c.limit, got, c.want)
		}
	}
	var sixG int64 = 6 * allocGiB
	if BuilderMB(nil) != 0 || BuilderMB(&sixG) != 6144 {
		t.Errorf("BuilderMB: %d %d", BuilderMB(nil), BuilderMB(&sixG))
	}
	huge := int64(1) << 62
	if BuilderMB(&huge) != 1<<31-1 {
		t.Errorf("BuilderMB caps at MaxInt32")
	}
	if p := ReleasePoolOf(nil, -3); p.Total != 0 || p.Used != 0 || p.CPU.Known() {
		t.Errorf("ReleasePoolOf(nil, -3) = %+v", p)
	}
	if p := (ReleasePool{}).Reserving(-1); p.Reserved != 0 {
		t.Errorf("a negative reserve holds nothing: %+v", p)
	}
}

func TestAllocALeaseThatHoldsMoreThanThePoolOffersSaysItNeverFits(t *testing.T) {
	laptop := allocRelTarget(allocA, "qits-laptop", 0, 6000, 0)
	want := "target qits-laptop offers 6000 MB of release memory, less than the 6144 MB this lease holds: it never fits there"
	if why := requestRefusal(laptop, allocPreparer(allocA)); why != want {
		t.Fatalf("refusal %q", why)
	}
}

// allocIncidentTargets are the three release targets of 2026-12-15: 24000, 6000 and 12000 MB.
func allocIncidentTargets() []TargetSlots {
	c22, c4, c14 := 22*allocGiB, 4*allocGiB, 14*allocGiB
	ws := allocRelTarget(allocWS, "workstation", 3, 24000, 0)
	ws.Memory.CapacityBytes = &c22
	lap := allocRelTarget(allocLap, "qits-laptop", 0, 6000, 0)
	lap.Memory.CapacityBytes = &c4
	prf := allocRelTarget(allocPrf, "ws-proof", 5, 12000, 0)
	prf.Memory.CapacityBytes = &c14
	return []TargetSlots{ws, lap, prf}
}

func TestAllocRequestContainersSpreadByWhatThePoolsReallyHaveFree(t *testing.T) {
	wsPrep, lapPrep, prfPrep := allocPreparer(allocWS), allocPreparer(allocLap), allocPreparer(allocPrf)
	queue := []AllocRequest{wsPrep, lapPrep, prfPrep}
	for i := 0; i < 22; i++ {
		queue = append(queue, allocCheckout(allocGiB))
	}
	ds := allocByLease(Allocate(allocIncidentTargets(), queue, nil))
	if !ds[wsPrep.LeaseID].Granted() || !ds[prfPrep.LeaseID].Granted() {
		t.Fatalf("the workstation's and ws-proof's preparers run: %+v %+v", ds[wsPrep.LeaseID], ds[prfPrep.LeaseID])
	}
	if want := "target qits-laptop offers 6000 MB of release memory, less than the 6144 MB this lease holds: it never fits there"; ds[lapPrep.LeaseID].Detail != want {
		t.Fatalf("laptop preparer: %q", ds[lapPrep.LeaseID].Detail)
	}
	containers := map[string]int{}
	for _, c := range queue[3:] {
		d := ds[c.LeaseID]
		if !d.Granted() {
			t.Fatalf("every container fits somewhere: %s", d.Detail)
		}
		containers[d.TargetID]++
	}
	if containers[allocLap] == 0 || containers[allocPrf] == 0 || containers[allocWS] >= 22 {
		t.Fatalf("containers not spread: %v", containers)
	}
	wsFree := float64(24000-6144-containers[allocWS]*1024) / 24000
	lapFree := float64(6000-containers[allocLap]*1024) / 6000
	prfFree := float64(12000-6144-containers[allocPrf]*1024) / 12000
	most := max(wsFree, lapFree, prfFree)
	least := min(wsFree, lapFree, prfFree)
	if most-least > 1024.0/6000 {
		t.Fatalf("free shares %v/%v/%v", wsFree, lapFree, prfFree)
	}
}

func TestAllocRequestVolumesSpreadByWhatThePoolsReallyHaveFree(t *testing.T) {
	ws := allocRelTarget(allocWS, "workstation", 3, 24000, 6144+17*1024)
	lap := allocRelTarget(allocLap, "qits-laptop", 0, 6000, 0)
	prf := allocRelTarget(allocPrf, "ws-proof", 5, 12000, 6144)
	if got := VolumeTarget([]TargetSlots{ws, lap, prf}, nil, nil, nil, nil); got != allocLap {
		t.Fatalf("volume on %s, want the laptop", got)
	}
	two := []TargetSlots{allocRelTarget(allocA, "alpha", 4, 8000, 0), allocRelTarget(allocB, "beta", 4, 8000, 0)}
	if got := VolumeTarget(two, map[string]int64{allocA: 1024}, nil, nil, nil); got != allocB {
		t.Fatalf("pending ranks lower: %s", got)
	}
	if got := VolumeTarget(two, map[string]int64{}, nil, nil, nil); got != allocA {
		t.Fatalf("a tie goes by the name: %s", got)
	}
	// A target bounded at what it holds takes no more.
	if got := VolumeTarget(two, nil, map[string]int{allocA: 2}, map[string]int{allocA: 2}, nil); got != allocB {
		t.Fatalf("a bounded target is skipped: %s", got)
	}
	if got := VolumeTarget([]TargetSlots{allocRelTarget(allocA, "alpha", 4, 0, 0)}, nil, nil, nil, nil); got != "" {
		t.Fatalf("no target offers release memory: %q", got)
	}
}

func TestAllocASixGigabytePreparerIsGrantedWhenThePoolHasRoomForIt(t *testing.T) {
	c22 := 22 * allocGiB
	room := allocRelTarget(allocWS, "workstation", 3, 24000, 10*1024)
	room.Memory = MemoryState{CapacityBytes: &c22, CommittedBytes: c22}
	if why := requestRefusal(room, allocPreparer(allocWS)); why != "" {
		t.Fatalf("the memory beside is full but the pool has room: %q", why)
	}
	full := allocRelTarget(allocWS, "workstation", 3, 24000, 20*1024)
	if why := requestRefusal(full, allocPreparer(allocWS)); why != "target workstation has 3520 of 24000 MB of release memory free, not 6144" {
		t.Fatalf("refusal %q", why)
	}
}

func TestAllocAZeroMegabyteLeaseNeverTakesMemoryOutsideThePool(t *testing.T) {
	next := allocIncidentTargets()[0].PlusRequest(allocPreparer(allocWS))
	for i := 0; i < 17; i++ {
		c := allocCheckout(allocGiB)
		if why := requestRefusal(next, c); why != "" {
			t.Fatalf("container %d: %q", i, why)
		}
		next = next.PlusRequest(c)
	}
	if next.Memory.CommittedBytes != 0 || next.Release.Used != 6144+17*1024 {
		t.Fatalf("committed %d used %d", next.Memory.CommittedBytes, next.Release.Used)
	}
	if why := requestRefusal(next, allocCheckout(allocGiB)); why != "target workstation has 448 of 24000 MB of release memory free, not 1024" {
		t.Fatalf("refusal %q", why)
	}
	if !MemoryFits(next, apigen.SlotTypeWorkspace.String(), 6*allocGiB) {
		t.Fatal("a WORKSPACE lease still has the whole of the memory beside the pool")
	}
}

func TestAllocTheCapacityReadCountsReleaseInMegabytes(t *testing.T) {
	alpha := allocRelTarget(allocA, "alpha", 4, 8000, 0)
	g := Grantable([]TargetSlots{alpha}, []AllocRequest{allocCheckout(allocGiB), allocCheckout(allocGiB)}, apigen.SlotTypeRelease.String(), 0, nil)
	if g[0].Grantable != 8000-2048 {
		t.Fatalf("two queued containers hold 2048: %+v", g[0])
	}

	alpha = allocRelTarget(allocA, "alpha", 4, 8000, 4000)
	beta := allocRelTarget(allocB, "beta", 4, 0, 0)
	g = Grantable([]TargetSlots{alpha, beta}, []AllocRequest{allocBuild(1000)}, apigen.SlotTypeRelease.String(), 0, nil)
	if g[0].Held != 4000 || g[0].Grantable != 3000 || g[0].Detail != nil {
		t.Fatalf("alpha %+v", g[0])
	}
	if g[1].Grantable != 0 || g[1].Detail == nil || *g[1].Detail != "target beta offers no release memory" {
		t.Fatalf("beta %+v", g[1])
	}
}

func TestAllocTheSlotsTotalByMemoryIsNeverPricedByARelease(t *testing.T) {
	c14 := 14 * allocGiB
	prices := map[SlotType]int64{apigen.SlotTypeRelease.String(): 100 * allocMB}
	if got := SlotsByMemory(&c14, nil, prices); got != nil {
		t.Fatalf("priced by a release: %d", *got)
	}
	prices[apigen.SlotTypeWorkspace.String()] = 6 * allocGiB
	if got := SlotsByMemory(&c14, nil, prices); got == nil || *got != 2 {
		t.Fatalf("SlotsByMemory = %v, want 2", got)
	}
}

// --- image builds and the shared builder (qits-3886) ---

func TestAllocImageBuildsQueueForTheBuilderThoughThePoolHasRoom(t *testing.T) {
	var queue []AllocRequest
	for i := 0; i < 6; i++ {
		queue = append(queue, allocImage(4000))
	}
	ds := Allocate([]TargetSlots{allocWithBuilder(allocA, "workstation", 24000, 0, 0)}, queue, nil)
	if allocGranted(ds) != 2 || ds[2].Detail != "no target's builder has 4000 MB free for an image build" {
		t.Fatalf("8000 of 8192 MB, not the pool's six: %+v", ds)
	}
}

func TestAllocTheBuilderHoldsOnlyImageBuilds(t *testing.T) {
	busy := allocWithBuilder(allocA, "alpha", 24000, 6000, 6000)
	if why := requestRefusal(busy, allocImage(6000)); why != "target alpha's builder has 2192 of 8192 MB free for image builds, not 6000" {
		t.Fatalf("refusal %q", why)
	}
	if why := requestRefusal(allocWithBuilder(allocA, "alpha", 24000, 0, 0), allocImage(6000)); why != "" {
		t.Fatalf("an idle builder: %q", why)
	}
	if why := requestRefusal(allocWithBuilder(allocA, "alpha", 24000, 8000, 8000), allocBuild(4000)); why != "" {
		t.Fatalf("a RELEASE lease is not a build: %q", why)
	}
	older := allocRelTarget(allocA, "alpha", 4, 24000, 8000)
	older.Release.Building = 8000
	if why := requestRefusal(older, allocImage(4000)); why != "" {
		t.Fatalf("an older runner reports no builder: %q", why)
	}
	// An image build larger than the builder runs alone rather than waiting for ever.
	if why := requestRefusal(allocWithBuilder(allocA, "alpha", 24000, 0, 0), allocImage(10000)); why != "" {
		t.Fatalf("alone: %q", why)
	}
	if why := requestRefusal(allocWithBuilder(allocA, "alpha", 24000, 1000, 1000), allocImage(10000)); !strings.Contains(why, "builder has 7192 of 8192 MB free") {
		t.Fatalf("refusal %q", why)
	}
	g := Grantable([]TargetSlots{allocWithBuilder(allocA, "alpha", 24000, 4000, 4000)}, nil, apigen.SlotTypeImageBuild.String(), 0, nil)
	if g[0].Grantable != 4192 {
		t.Fatalf("bound by the builder: %+v", g[0])
	}
	g = Grantable([]TargetSlots{allocWithBuilder(allocA, "alpha", 24000, 8192, 8192)}, nil, apigen.SlotTypeImageBuild.String(), 0, nil)
	if g[0].Grantable != 0 || g[0].Detail == nil || *g[0].Detail != "target alpha's builder has 0 of 8192 MB free for image builds, not 1" {
		t.Fatalf("a full builder grants none and says why: %+v", g[0])
	}
}

func allocBudget(pool int) TargetSlots {
	t := allocRelTarget(allocA, "workstation", 4, pool, 0)
	t.Release.Builder = pool
	return t
}

func allocGrantedOf(pool, count, mb int) int {
	var queue []AllocRequest
	for i := 0; i < count; i++ {
		queue = append(queue, allocImage(mb))
	}
	return allocGranted(Allocate([]TargetSlots{allocBudget(pool)}, queue, nil))
}

func TestAllocTheBuilderFollowsTheReleaseMemory(t *testing.T) {
	cases := []struct{ pool, count, mb, want int }{
		{40000, 8, 6000, 6},
		{13000, 4, 6000, 2},
		{6000, 4, 6000, 1},
		{20000, 8, 6000, 3},
	}
	for _, c := range cases {
		if got := allocGrantedOf(c.pool, c.count, c.mb); got != c.want {
			t.Errorf("%d MB, %d × %d MB: %d granted, want %d", c.pool, c.count, c.mb, got, c.want)
		}
	}
	// The runner's gate admits max(1, B / 8 GiB) builds; BuilderFits admits as many.
	for _, pool := range []int{6000, 8192, 13000, 20000, 40000, 47000} {
		gate := maxInt(1, pool/8192)
		p := ReleasePool{Total: pool * 4, Builder: pool, CPU: CPUUnknown}
		admitted := 0
		for p.BuilderFits(8192) && admitted < 100 {
			p = p.Plus(8192, 8192)
			admitted++
		}
		if admitted != gate {
			t.Errorf("%d MB: %d admitted, the gate %d", pool, admitted, gate)
		}
	}
}

// --- one budget, run in turn (qits-3950) ---

func TestAllocABigAskIsNeverPassedByASmallOneOnItsTarget(t *testing.T) {
	big := ids.New().String()
	queue := []AllocRequest{allocGrowth(big, allocA, allocIdle, 6000, allocT0)}
	for i := 1; i <= 5; i++ {
		queue = append(queue, allocGrowth(ids.New().String(), allocA, allocIdle, 1000, allocT0.Add(time.Duration(i)*time.Second)))
	}
	busy := allocRelTarget(allocA, "alpha", 4, 10000, 6000+7*allocIdle)
	waiting := Allocate([]TargetSlots{busy}, queue, nil)
	if allocGranted(waiting) != 0 {
		t.Fatalf("nothing passes the big one: %+v", waiting)
	}
	want := "target alpha has 3104 of 10000 MB of release memory free, but 5872 MB of it go first to what was asked before; this waits for 872"
	if waiting[1].Detail != want {
		t.Fatalf("detail %q", waiting[1].Detail)
	}
	after := Allocate([]TargetSlots{allocRelTarget(allocA, "alpha", 4, 10000, 7*allocIdle)}, queue, nil)
	if !after[0].Granted() || allocGranted(after) != 4 {
		t.Fatalf("the big one first, then three small ones: %+v", after)
	}
}

func TestAllocAnAskThatNeverFitsHoldsNothingBack(t *testing.T) {
	huge := AllocRequest{LeaseID: ids.New().String(), Type: apigen.SlotTypeRelease.String(), RequestedAt: allocT0, PinnedTo: allocLap, ChargeBytes: 14000 * allocMB, ReleaseUnits: 14000}
	step := allocGrowth(ids.New().String(), allocLap, allocIdle, 6000, allocT0.Add(time.Second))
	prep := allocGrowth(ids.New().String(), allocLap, allocIdle, 1000, allocT0.Add(2*time.Second))
	ds := Allocate([]TargetSlots{allocRelTarget(allocLap, "qits-laptop", 0, 13000, 2*allocIdle)}, []AllocRequest{huge, step, prep}, nil)
	if want := "target qits-laptop offers 13000 MB of release memory, less than the 14000 MB this lease holds: it never fits there"; ds[0].Detail != want {
		t.Fatalf("detail %q", ds[0].Detail)
	}
	if !ds[1].Granted() || !ds[2].Granted() {
		t.Fatalf("the step and the checkout run: %+v", ds)
	}

	// An ask on another target is not held back.
	other := Allocate([]TargetSlots{allocRelTarget(allocA, "alpha", 4, 8000, 7000), allocRelTarget(allocB, "beta", 4, 8000, 0)},
		[]AllocRequest{allocGrowth(ids.New().String(), allocA, 1000, 8000, allocT0), allocGrowth(ids.New().String(), allocB, 0, 1000, allocT0.Add(time.Second))}, nil)
	if other[0].Granted() || !other[1].Granted() {
		t.Fatalf("beta's pool is its own: %+v", other)
	}
}

func TestAllocAWaitingImageBuildOfAnOlderRunTakesTheNextFreeMemoryOnAnyTarget(t *testing.T) {
	mk := func(mb int, asked, started int, run string) AllocRequest {
		r := AllocRequest{LeaseID: ids.New().String(), Type: apigen.SlotTypeImageBuild.String(), RequestedAt: allocT0.Add(time.Duration(asked) * time.Second), ChargeBytes: int64(mb) * allocMB, ReleaseUnits: mb}
		return allocForRun(r, run, allocT0.Add(time.Duration(started)*time.Second), 0)
	}
	two := mk(6000, 10, 2, "rr-2")
	one := mk(6000, 11, 1, "rr-1")
	three := mk(3000, 12, 3, "rr-3")
	first := Allocate([]TargetSlots{allocRelTarget(allocA, "alpha", 3, 8000, 6000), allocRelTarget(allocB, "beta", 3, 8000, 5000)}, []AllocRequest{two, three, one}, nil)
	if first[0].LeaseID != one.LeaseID || first[1].LeaseID != two.LeaseID || first[2].LeaseID != three.LeaseID || allocGranted(first) != 0 {
		t.Fatalf("ordered by run start, none granted: %+v", first)
	}
	next := Allocate([]TargetSlots{allocRelTarget(allocA, "alpha", 3, 8000, 6000), allocRelTarget(allocB, "beta", 3, 8000, 0)}, []AllocRequest{two, three, one}, nil)
	if next[0].TargetID != allocB || next[1].Granted() || next[2].Granted() {
		t.Fatalf("run 1 takes beta, 3 does not pass 2: %+v", next)
	}
}

func allocGrow(lease, run string, started, priority, asked int) AllocRequest {
	g := allocGrowth(lease, allocA, allocIdle, 6000, allocT0.Add(time.Duration(100+asked)*time.Second))
	return allocForRun(g, run, allocT0.Add(time.Duration(started)*time.Second), priority)
}

func TestAllocABlockingRequestGoesNextAndTheRunningOneIsNotStopped(t *testing.T) {
	two, blocking := ids.New().String(), ids.New().String()
	queue := []AllocRequest{allocGrow(two, "rr-2", 2, 0, 1), allocGrow(blocking, "rr-4", 4, 5, 2)}
	keep := func(run string, started, mb, prio int) RunKeep {
		return RunKeep{TargetID: allocA, Run: run, StartedAt: allocT0.Add(time.Duration(started) * time.Second), KeepMB: mb, Priority: prio}
	}
	whileOneRuns := []RunKeep{keep("rr-1", 1, 0, 0), keep("rr-2", 2, 3872, 0), keep("rr-3", 3, 3872, 0), keep("rr-4", 4, 3872, 5)}
	running := Allocate([]TargetSlots{allocRelTarget(allocA, "alpha", 3, 10000, 6000+3*allocIdle)}, queue, whileOneRuns)
	if running[0].LeaseID != blocking || allocGranted(running) != 0 {
		t.Fatalf("BLOCKING waits first in line, nothing granted: %+v", running)
	}
	between := []RunKeep{keep("rr-1", 1, 5872, 0), keep("rr-2", 2, 3872, 0), keep("rr-3", 3, 3872, 0), keep("rr-4", 4, 3872, 5)}
	next := Allocate([]TargetSlots{allocRelTarget(allocA, "alpha", 3, 10000, 4*allocIdle)}, queue, between)
	if next[0].TargetID != allocA || next[1].Granted() {
		t.Fatalf("BLOCKING goes next, 2 does not pass it: %+v", next)
	}
}

func TestAllocAPriorityChangeReRanksWhatWaits(t *testing.T) {
	one, two := ids.New().String(), ids.New().String()
	idle := []TargetSlots{allocRelTarget(allocA, "alpha", 3, 10000, 2*allocIdle)}
	before := Allocate(idle, []AllocRequest{allocGrow(one, "rr-1", 1, 2, 1), allocGrow(two, "rr-2", 2, 3, 2)}, nil)
	if before[0].LeaseID != two || !before[0].Granted() || before[1].Granted() {
		t.Fatalf("HIGH first: %+v", before)
	}
	after := Allocate(idle, []AllocRequest{allocGrow(one, "rr-1", 1, 5, 1), allocGrow(two, "rr-2", 2, 3, 2)}, nil)
	if after[0].LeaseID != one || !after[0].Granted() || after[1].Granted() {
		t.Fatalf("BLOCKING first: %+v", after)
	}
}

func TestAllocWhatRunsKeepNeverExceedsWhatATargetOffers(t *testing.T) {
	laptop := allocRelTarget(allocA, "qits-laptop", 0, 13000, 1512)
	proof := allocRelTarget(allocB, "ws-proof", 0, 20000, 448)
	var keeps []RunKeep
	for i, mb := range []int{5120, 5120, 4372, 4372, 3808} {
		keeps = append(keeps, RunKeep{TargetID: allocA, Run: fmt.Sprintf("qits-release/rel-rr-%d", i), StartedAt: allocT0.Add(time.Duration(i) * time.Second), KeepMB: mb})
	}
	room := Grantable([]TargetSlots{laptop, proof}, nil, apigen.SlotTypeRelease.String(), 0, keeps)
	if room[0].Grantable != 0 || room[1].Grantable != 20000-448 {
		t.Fatalf("the laptop's runs keep it: %+v", room)
	}
	free := Grantable([]TargetSlots{laptop, proof}, nil, apigen.SlotTypeRelease.String(), 0, nil)
	if free[0].Grantable != 13000-1512 {
		t.Fatalf("without keeps: %+v", free)
	}
	waits := allocForRun(allocGrowth(ids.New().String(), allocA, 128, 5248, allocT0.Add(time.Minute)), "qits-release/rel-rr-9", allocT0.Add(time.Minute), 0)
	behind := Grantable([]TargetSlots{laptop, proof}, []AllocRequest{waits}, apigen.SlotTypeRelease.String(), 0, keeps)
	if behind[0].Grantable != 0 {
		t.Fatalf("a waiting growth is held back: %+v", behind[0])
	}
}

// --- learned sizing and the CPUs (qits-3958) ---

var (
	allocIdle24 = CPUState{Cores: 24, Load: 3.5}
	allocBusy24 = CPUState{Cores: 24, Load: 24}
)

func allocNode(id, name string, pool, used int, cpu CPUState) TargetSlots {
	t := allocRelTarget(id, name, 4, pool, used)
	t.Release.Builder = pool
	t.Release.CPU = cpu
	return t
}

func allocBuilds(node TargetSlots, n, mb int) int {
	var queue []AllocRequest
	for i := 0; i < n; i++ {
		queue = append(queue, allocBuild(mb))
	}
	return allocGranted(Allocate([]TargetSlots{node}, queue, nil))
}

func TestAllocCPUsAndLearnedPeaksBoundWhatANodeTakes(t *testing.T) {
	ws := allocNode(allocA, "workstation", 20000, 0, allocIdle24)
	if allocBuilds(ws, 20, 6000) != 3 || allocBuilds(ws, 20, 1536) != 13 {
		t.Fatalf("declared 3, learned 13: %d %d", allocBuilds(ws, 20, 6000), allocBuilds(ws, 20, 1536))
	}
	busy := allocNode(allocA, "workstation", 20000, 0, allocBusy24)
	d := Allocate([]TargetSlots{busy}, []AllocRequest{allocBuild(1536)}, nil)[0]
	if d.Granted() || !strings.Contains(d.Detail, "CPUs are busy (load 24.0 on 24 cores)") {
		t.Fatalf("busy: %+v", d)
	}
	if !strings.Contains(requestRefusal(busy, allocBuild(1536)), "CPUs are busy") || allocBuilds(busy, 20, 1536) != 0 {
		t.Fatal("a busy node takes nothing that adds memory")
	}
	if why := releaseRefusal(busy, apigen.SlotTypeRelease.String(), 0, 0); why != "" {
		t.Fatalf("an idle container still goes there: %q", why)
	}
	// Unknown CPUs never hold work back.
	cores := 24
	if CPUOf(nil, nil).Busy() || CPUOf(&cores, nil).Known() || CPUUnknown.IdleTenths() != 10 {
		t.Fatal("unknown CPUs")
	}
	nan := 0.0 / func() float64 { return 0 }()
	if CPUOf(&cores, &nan).Known() {
		t.Fatal("a NaN load is unknown")
	}
	over := -2.0
	if (CPUState{Cores: 2, Load: 5}).IdleTenths() != 0 || (CPUState{Cores: 2, Load: over}).IdleTenths() != 10 {
		t.Fatal("idle tenths are bounded")
	}
	if allocBuilds(allocNode(allocA, "older-runner", 20000, 0, CPUUnknown), 20, 1536) != 13 {
		t.Fatal("an older runner")
	}
	// The least busy node with memory room takes the work.
	loaded := allocNode(allocA, "alpha", 20000, 0, CPUState{Cores: 24, Load: 20})
	idle := allocNode(allocB, "beta", 10000, 0, CPUState{Cores: 24, Load: 2})
	if got := Allocate([]TargetSlots{loaded, idle}, []AllocRequest{allocBuild(2000)}, nil)[0].TargetID; got != allocB {
		t.Fatalf("least busy: %s", got)
	}
	full := allocNode(allocB, "beta", 10000, 9000, CPUState{Cores: 24, Load: 2})
	if got := Allocate([]TargetSlots{loaded, full}, []AllocRequest{allocBuild(2000)}, nil)[0].TargetID; got != allocA {
		t.Fatalf("busier with room: %s", got)
	}
	// A busy node is passed over for one whose CPUs are free.
	if d = Allocate([]TargetSlots{busy, full}, []AllocRequest{allocBuild(500)}, nil)[0]; d.TargetID != allocB {
		t.Fatalf("decision %+v", d)
	}
	d = Allocate([]TargetSlots{busy}, []AllocRequest{allocBuild(500)}, nil)[0]
	if d.Detail != cpuBusyDetail(busy) {
		t.Fatalf("a busy node alone says so: %q", d.Detail)
	}
}

func TestAllocTheLiveCaseAdmitsTheThreeQueuedImageBuildsOnceStepsHoldWhatTheyLearned(t *testing.T) {
	declared := allocRelTarget(allocA, "workstation", 4, 20000, 18000)
	declared.Release.Builder, declared.Release.Building, declared.Release.CPU = 20000, 6000, allocIdle24
	if n := allocGranted(Allocate([]TargetSlots{declared}, []AllocRequest{allocImage(4000), allocImage(6000), allocImage(6000)}, nil)); n != 0 {
		t.Fatalf("declared: %d granted", n)
	}
	learned := allocRelTarget(allocA, "workstation", 4, 20000, 832+2496+1344)
	learned.Release.Builder, learned.Release.Building, learned.Release.CPU = 20000, 1344, allocIdle24
	if n := allocGranted(Allocate([]TargetSlots{learned}, []AllocRequest{allocImage(1344), allocImage(1344), allocImage(1344)}, nil)); n != 3 {
		t.Fatalf("learned: %d granted", n)
	}
}

func TestAllocRequestsTakenAndTakesAnotherRequest(t *testing.T) {
	laptop := CPUState{Cores: 12, Load: 0.5}
	three, six, one := 3, 6, 1
	cases := []struct {
		pool  int
		cpu   CPUState
		held  []int
		est   int
		build *int
		want  int
	}{
		{13000, laptop, nil, 4000, &three, 3},
		{13000, laptop, []int{4000, 4000}, 4000, &three, 1},
		{13000, laptop, []int{12000, 500}, 4000, &three, 0},
		{32000, allocIdle24, []int{1000, 1000}, 1000, &six, 4},
		{8000, allocIdle24, nil, 4000, &six, 2},
		{32000, allocBusy24, nil, 1000, &six, 0},
		{0, allocIdle24, nil, 1000, &six, 0},
		{2000, allocIdle24, nil, 6000, &three, 1},
	}
	for _, c := range cases {
		if got := RequestsTaken(c.pool, c.cpu, c.held, c.est, c.build); got != c.want {
			t.Errorf("RequestsTaken(%d, %v, %v, %d) = %d, want %d", c.pool, c.cpu, c.held, c.est, got, c.want)
		}
	}
	ten := make([]int, 10)
	for i := range ten {
		ten[i] = 1536
	}
	if !TakesAnotherRequest(20000, allocIdle24, ten, 1536, nil) {
		t.Error("11 × 1536 fit")
	}
	ten = append(ten, 1536, 1536, 1536)
	if TakesAnotherRequest(20000, allocIdle24, ten, 1536, nil) {
		t.Error("14 × 1536 do not")
	}
	if !TakesAnotherRequest(13000, laptop, nil, 1000, &one) || TakesAnotherRequest(13000, laptop, []int{1000}, 1000, &one) {
		t.Error("a builder of one build is given one request")
	}
	if TakesAnotherRequest(8000, allocIdle24, []int{6000}, 6000, &three) {
		t.Error("memory lowers it")
	}
	if !TakesAnotherRequest(32000, allocIdle24, []int{1000, 1000, 1000}, 1000, nil) {
		t.Error("an unknown width does not bound it")
	}
}

func TestAllocARequestIsSizedByAHighPercentileOfTheNewestEndedRequests(t *testing.T) {
	var twenty []int
	for i := 1; i <= 20; i++ {
		twenty = append(twenty, i*100)
	}
	withOld := append(append([]int(nil), twenty...), 60000)
	heavy := []int{12000}
	for i := 20; i >= 2; i-- {
		heavy = append(heavy, i*100)
	}
	cases := []struct {
		name                       string
		peaks                      []int
		idle, fallback, count, pct int
		want                       int
	}{
		{"no history", nil, 128, 4000, 20, 75, 4000},
		{"idle peaks are no history", []int{128, 100, 0}, 128, 4000, 20, 75, 4000},
		{"a few ended", []int{1000, 1500, 2000}, 128, 4000, 20, 75, 4000},
		{"20 ended", twenty, 50, 4000, 20, 75, 1500},
		{"an old heavy one aged out", withOld, 50, 4000, 20, 75, 1500},
		{"one heavy one moves one rank", heavy, 50, 4000, 20, 75, 1600},
		{"p1", twenty, 50, 4000, 20, 1, 100},
		{"p100", twenty, 50, 4000, 20, 100, 2000},
		{"p0 is p1", twenty, 50, 4000, 20, 0, 100},
		{"p200 is p100", twenty, 50, 4000, 20, 200, 2000},
		{"count 0 is 1", []int{900}, 50, 4000, 0, 75, 900},
		{"idle at 128", []int{128, 0}, 128, 4000, 4, 75, 4000},
		{"median of three", []int{900, 1500, 6000, 128}, 128, 4000, 3, 50, 1500},
	}
	for _, c := range cases {
		if got := RequestEstimate(c.peaks, c.idle, c.fallback, c.count, c.pct); got != c.want {
			t.Errorf("%s: RequestEstimate = %d, want %d", c.name, got, c.want)
		}
	}
}

func TestAllocANodeBuildsAsManyRequestsAtOnceAsItsMemoryAndCoresHold(t *testing.T) {
	today := []int{1792, 4000, 6000, 4000, 6000, 6000, 4000, 6000, 6000, 4000, 6000, 4000, 6000, 6000, 6000, 4000, 6000, 6000, 4000, 4000}
	est := RequestEstimate(today, 128, 4000, 20, 75)
	twelve := 12
	if est != 6000 || BuildsAtOnce(13000, &twelve, est, 4) != 2 {
		t.Fatalf("today: estimate %d, builds %d", est, BuildsAtOnce(13000, &twelve, est, 4))
	}
	learned := []int{1792, 2400, 3100, 2900, 3800, 1400, 4100, 2200, 3300, 2600, 4300, 1800, 3500, 2900, 3000, 2500, 3900, 4200, 2700, 3600}
	if got := BuildsAtOnce(13000, &twelve, RequestEstimate(learned, 128, 4000, 20, 75), 4); got != 3 {
		t.Fatalf("learned: %d", got)
	}
	est = RequestEstimate([]int{3200, 3500, 3900, 128}, 128, 4000, 3, 50)
	if est != 3500 {
		t.Fatalf("estimate %d", est)
	}
	c := func(n int) *int { return &n }
	cases := []struct {
		pool  int
		cores *int
		est   int
		per   int
		want  int
	}{
		{13000, c(12), est, 4, 3},
		{20000, c(12), est, 4, 3},
		{32000, c(24), est, 4, 6},
		{32000, c(1), est, 4, 1},
		{2000, c(12), est, 4, 1},
		{0, c(12), est, 4, 0},
		{32000, nil, est, 4, 9},
		{32000, c(24), est, 0, 9},
		{13000, nil, 0, 4, 13000},
	}
	for _, k := range cases {
		if got := BuildsAtOnce(k.pool, k.cores, k.est, k.per); got != k.want {
			t.Errorf("BuildsAtOnce(%d, %v, %d, %d) = %d, want %d", k.pool, k.cores, k.est, k.per, got, k.want)
		}
	}
	for _, pool := range []int{1000, 4000, 13000, 20000, 32000, 100000} {
		for _, cores := range []int{1, 4, 12, 24, 128} {
			for _, each := range []int{1000, 3500, 6000, 9000} {
				cc := cores
				b := BuildsAtOnce(pool, &cc, each, 4)
				if b < 1 || (b != 1 && b*each > pool) || (b != 1 && b > cores/4) {
					t.Errorf("BuildsAtOnce(%d, %d, %d) = %d", pool, cores, each, b)
				}
			}
		}
	}
}
