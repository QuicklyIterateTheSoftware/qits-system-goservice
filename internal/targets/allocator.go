package targets

import (
	"fmt"
	"math"
	"sort"
	"strings"
	"time"

	"qits.wohlben.eu/qits-system-goservice/internal/apigen"
)

// Pure slot allocator ported directly from SlotAllocator.java.

const (
	NoReleaseTarget = "no target offers release memory"
)

// CPUState is what a target's runner reports of its CPUs (qits-4386). Load is the load average of
// a minute, which counts what waits for a disk too; Use is the mean share of CPU time in use, in
// percent, which does not. A runner that reports no use leaves it nil.
type CPUState struct {
	Cores int
	Load  float64
	Use   *float64
}

var CPUUnknown = CPUState{Cores: 0, Load: -1}

func CPUOf(cores *int, load *float64) CPUState {
	if cores == nil || load == nil || *cores <= 0 || *load < 0 || math.IsNaN(*load) {
		return CPUUnknown
	}
	return CPUState{Cores: *cores, Load: *load}
}

func (c CPUState) WithUse(percent *float64) CPUState {
	c.Use = percent
	return c
}

func (c CPUState) Known() bool { return c.Cores > 0 && c.Load >= 0 }

// Loaded says whether as much runs or waits as there are cores, for a CPU or for a disk.
func (c CPUState) Loaded() bool { return c.Known() && c.Load >= float64(c.Cores) }

// Busy says whether the CPUs themselves are busy: by their use, else, unknown, by the load.
func (c CPUState) Busy() bool {
	if c.Use != nil {
		return *c.Use >= CPUBusyPercent
	}
	return c.Loaded()
}

// IdleTenths orders targets, by the load: one whose disk is behind comes after an idle one, even
// with idle CPUs.
func (c CPUState) IdleTenths() int {
	if !c.Known() {
		return 10
	}
	v := int(math.Floor((float64(c.Cores) - c.Load) * 10.0 / float64(c.Cores)))
	if v < 0 {
		return 0
	}
	if v > 10 {
		return 10
	}
	return v
}

type ReleasePool struct {
	Total    int
	Used     int
	Builder  int
	Building int
	Reserved int
	CPU      CPUState
}

func ReleasePoolOf(total *int, used int) ReleasePool {
	t := 0
	if total != nil && *total > 0 {
		t = *total
	}
	if used < 0 {
		used = 0
	}
	return ReleasePool{Total: t, Used: used, CPU: CPUUnknown}
}

func BuilderMB(builderBytes *int64) int {
	if builderBytes == nil || *builderBytes <= 0 {
		return 0
	}
	v := *builderBytes / MBBytes
	if v > math.MaxInt32 {
		return math.MaxInt32
	}
	return int(v)
}

func PoolHold(units int, limitBytes int64) int {
	var limitMB int64
	if limitBytes > 0 {
		limitMB = (limitBytes + MBBytes - 1) / MBBytes
	}
	u := int64(units)
	if u < 0 {
		u = 0
	}
	if limitMB > u {
		u = limitMB
	}
	if u > math.MaxInt32 {
		return math.MaxInt32
	}
	return int(u)
}

func (p ReleasePool) Offered() bool      { return p.Total > 0 }
func (p ReleasePool) BuilderKnown() bool { return p.Builder > 0 }
func (p ReleasePool) BuilderFree() int   { return maxInt(0, p.Builder-p.Building) }
func (p ReleasePool) Free() int          { return maxInt(0, p.Total-p.Used) }
func (p ReleasePool) Open() int          { return maxInt(0, p.Free()-p.Reserved) }

func (p ReleasePool) BuilderFits(units int) bool {
	return !p.BuilderKnown() || p.Building == 0 || p.Building+units <= p.Builder
}

func (p ReleasePool) Reserving(mb int) ReleasePool {
	if mb < 0 {
		mb = 0
	}
	p.Reserved += mb
	return p
}

func (p ReleasePool) Plus(held, building int) ReleasePool {
	if held > 0 {
		p.Used += held
	}
	if building > 0 {
		p.Building += building
	}
	return p
}

type MemoryState struct {
	CapacityBytes  *int64
	CommittedBytes int64
	LastCharge     map[SlotType]int64
}

func Capacity(reserveBytes int64, figures ...*int64) *int64 {
	var smallest *int64
	for _, f := range figures {
		if f != nil && (smallest == nil || *f < *smallest) {
			cp := *f
			smallest = &cp
		}
	}
	if smallest == nil {
		return nil
	}
	res := reserveBytes
	if res < 0 {
		res = 0
	}
	capBytes := *smallest - res
	if capBytes < 0 {
		capBytes = 0
	}
	return &capBytes
}

func (m MemoryState) Plus(t SlotType, chargeBytes int64) MemoryState {
	if chargeBytes < 0 {
		chargeBytes = 0
	}
	next := make(map[SlotType]int64, len(m.LastCharge)+1)
	for k, v := range m.LastCharge {
		next[k] = v
	}
	next[t] = chargeBytes
	return MemoryState{
		CapacityBytes:  m.CapacityBytes,
		CommittedBytes: m.CommittedBytes + chargeBytes,
		LastCharge:     next,
	}
}

type TargetSlots struct {
	ID           string
	Name         string
	Total        int
	Reservations map[SlotType]int
	Maximums     map[SlotType]*int
	Used         map[SlotType]int
	Connected    bool
	Quarantined  bool
	SignedIn     bool
	Memory       MemoryState
	Release      ReleasePool
	// Maintenance is why the target takes nothing now, as DescribeMaintenance words it; empty while
	// no maintenance window holds it (qits-3705).
	Maintenance string
	// Capabilities are the flags its runner's hello reports true (qits-4171): a lease that
	// requires one is placed only where it is.
	Capabilities map[string]bool
}

func (t TargetSlots) UsedTotal() int {
	sum := 0
	for k, v := range t.Used {
		if CountsSlots(k) {
			sum += v
		}
	}
	return sum
}

func (t TargetSlots) Free() int { return maxInt(0, t.Total-t.UsedTotal()) }

// Available reports whether it may take a lease: connected, not quarantined and in no maintenance
// window (qits-3705).
func (t TargetSlots) Available() bool {
	return t.Connected && !t.Quarantined && t.Maintenance == ""
}

// InMaintenance reports whether a maintenance window holds the target now (qits-3705).
func (t TargetSlots) InMaintenance() bool { return t.Maintenance != "" }

// WithMaintenance is the same target in maintenance (qits-3705): maintenance is why it takes
// nothing, as DescribeMaintenance words it; empty is in none.
func (t TargetSlots) WithMaintenance(maintenance string) TargetSlots {
	if strings.TrimSpace(maintenance) == "" {
		maintenance = ""
	}
	t.Maintenance = maintenance
	return t
}

func (t TargetSlots) PlusSlot(slotType SlotType, chargeBytes int64) TargetSlots {
	nextUsed := make(map[SlotType]int, len(t.Used)+1)
	for k, v := range t.Used {
		nextUsed[k] = v
	}
	nextUsed[slotType]++
	t.Used = nextUsed
	t.Memory = t.Memory.Plus(slotType, chargeBytes)
	return t
}

func (t TargetSlots) PlusRequest(req AllocRequest) TargetSlots {
	if !UsesReleaseMemory(req.Type) {
		return t.PlusSlot(req.Type, req.ChargeBytes)
	}
	nextUsed := make(map[SlotType]int, len(t.Used)+1)
	for k, v := range t.Used {
		nextUsed[k] = v
	}
	nextUsed[req.Type]++
	t.Used = nextUsed
	bld := 0
	if req.Type == apigen.SlotTypeImageBuild.String() {
		bld = req.ReleaseUnits
	}
	t.Release = t.Release.Plus(req.Adds(), bld)
	return t
}

type AllocRequest struct {
	LeaseID      string
	Type         SlotType
	Priority     int
	RequestedAt  time.Time
	PinnedTo     string
	ChargeBytes  int64
	Avoiding     string
	ReleaseUnits int
	Run          string
	RunStartedAt *time.Time
	// Growth marks a placed lease's growth (qits-3601): a running lease's, so a target's draining
	// maintenance window (qits-3705) does not hold it back.
	Growth bool
	// KeptMB is what a growth's own container still holds above its grant (qits-4348): the target's
	// Used counts it, and this request may have it.
	KeptMB int
	// KeptLong says that container kept KeptMB so long that nobody waiting gets it: what goes first
	// to older requests then does not hold this growth back, or the two would wait for each other.
	KeptLong bool
	// Requires are the capabilities its target must report true (qits-4171).
	Requires []string
}

func (r AllocRequest) OrderedAt() time.Time {
	if r.RunStartedAt != nil {
		return *r.RunStartedAt
	}
	return r.RequestedAt
}

func (r AllocRequest) PoolHold() int {
	if !UsesReleaseMemory(r.Type) {
		return 0
	}
	return PoolHold(r.ReleaseUnits, r.ChargeBytes)
}

// Adds is what granting r takes from the pool beyond what its lease holds already.
func (r AllocRequest) Adds() int {
	return maxInt(0, r.PoolHold()-r.KeptMB)
}

func (r AllocRequest) After(run RunKeep) bool {
	if run.Priority != r.Priority {
		return run.Priority > r.Priority
	}
	return r.RunStartedAt != nil && !run.StartedAt.IsZero() && run.StartedAt.Before(*r.RunStartedAt)
}

type RunKeep struct {
	TargetID  string
	Run       string
	StartedAt time.Time
	KeepMB    int
	Priority  int
}

type AllocDecision struct {
	LeaseID  string
	TargetID string
	Detail   string
}

func (d AllocDecision) Granted() bool { return d.TargetID != "" }

type TargetGrantable struct {
	TargetID  string
	Name      string
	Held      int
	Grantable int
	Detail    *string
}

// Allocate executes one deterministic allocation pass over queue.
func Allocate(targets []TargetSlots, queue []AllocRequest, runs []RunKeep) []AllocDecision {
	state, order := stateOf(targets)
	keeps := map[string]map[string]int{}
	return place(state, order, queue, runs, keeps)
}

func stateOf(targets []TargetSlots) (map[string]TargetSlots, []string) {
	m := make(map[string]TargetSlots, len(targets))
	order := make([]string, 0, len(targets))
	for _, t := range targets {
		m[t.ID] = t
		order = append(order, t.ID)
	}
	return m, order
}

func sortRequests(queue []AllocRequest) []AllocRequest {
	ordered := append([]AllocRequest(nil), queue...)
	sort.SliceStable(ordered, func(i, j int) bool {
		a, b := ordered[i], ordered[j]
		if a.Priority != b.Priority {
			return a.Priority > b.Priority
		}
		oa, ob := a.OrderedAt(), b.OrderedAt()
		if !oa.Equal(ob) {
			return oa.Before(ob)
		}
		if !a.RequestedAt.Equal(b.RequestedAt) {
			return a.RequestedAt.Before(b.RequestedAt)
		}
		return a.LeaseID < b.LeaseID
	})
	return ordered
}

func place(state map[string]TargetSlots, order []string, queue []AllocRequest, runs []RunKeep, keeps map[string]map[string]int) []AllocDecision {
	ordered := sortRequests(queue)
	starts := map[string]map[string]RunKeep{}
	for _, rk := range runs {
		if rk.KeepMB > 0 && rk.TargetID != "" && rk.Run != "" {
			if keeps[rk.TargetID] == nil {
				keeps[rk.TargetID] = map[string]int{}
			}
			keeps[rk.TargetID][rk.Run] = rk.KeepMB
			if starts[rk.TargetID] == nil {
				starts[rk.TargetID] = map[string]RunKeep{}
			}
			starts[rk.TargetID][rk.Run] = rk
		}
	}
	decisions := make([]AllocDecision, 0, len(ordered))
	for _, req := range ordered {
		view := lendKept(viewFor(state, req, keeps, starts), req)
		dec := decide(view, order, req)
		if dec.Granted() {
			if t, ok := state[dec.TargetID]; ok {
				state[dec.TargetID] = t.PlusRequest(req)
			}
			if req.Run != "" && keeps[dec.TargetID] != nil {
				if cur, ok := keeps[dec.TargetID][req.Run]; ok {
					keeps[dec.TargetID][req.Run] = maxInt(0, cur-req.Adds())
				}
			}
		} else {
			if waits := waitsOn(view, order, req); waits != "" {
				if t, ok := state[waits]; ok {
					t.Release = t.Release.Reserving(req.Adds())
					state[waits] = t
				}
			}
		}
		decisions = append(decisions, dec)
	}
	return decisions
}

func viewFor(state map[string]TargetSlots, req AllocRequest, keeps map[string]map[string]int, starts map[string]map[string]RunKeep) map[string]TargetSlots {
	if !UsesReleaseMemory(req.Type) || req.Run == "" || len(keeps) == 0 {
		return state
	}
	var view map[string]TargetSlots
	for tid, on := range keeps {
		older := 0
		for runName, mb := range on {
			if runName == req.Run {
				continue
			}
			if other, ok := starts[tid][runName]; ok && req.After(other) {
				older += mb
			}
		}
		target, ok := state[tid]
		if !ok {
			continue
		}
		if older > target.Release.Total {
			older = target.Release.Total
		}
		if older > 0 {
			if view == nil {
				view = make(map[string]TargetSlots, len(state))
				for k, v := range state {
					view[k] = v
				}
			}
			target.Release = target.Release.Reserving(older)
			view[tid] = target
		}
	}
	if view == nil {
		return state
	}
	return view
}

// lendKept is view with the memory req's own container still holds free for req alone (qits-4348).
func lendKept(view map[string]TargetSlots, req AllocRequest) map[string]TargetSlots {
	t, ok := view[req.PinnedTo]
	if !ok || req.KeptMB <= 0 {
		return view
	}
	t.Release.Used = maxInt(0, t.Release.Used-req.KeptMB)
	if req.KeptLong {
		t.Release.Reserved = 0
	}
	out := make(map[string]TargetSlots, len(view))
	for k, v := range view {
		out[k] = v
	}
	out[req.PinnedTo] = t
	return out
}

func waitsOn(view map[string]TargetSlots, order []string, req AllocRequest) string {
	if req.PinnedTo != "" {
		if t, ok := view[req.PinnedTo]; ok && t.Capable(req.Requires) && waitsForPool(t, req) {
			return req.PinnedTo
		}
		return ""
	}
	if req.Run == "" || !UsesReleaseMemory(req.Type) {
		return ""
	}
	var best *TargetSlots
	for _, id := range order {
		t := view[id]
		if t.ID == req.Avoiding || !t.Capable(req.Requires) || !waitsForPool(t, req) {
			continue
		}
		if best == nil || t.Release.Open() > best.Release.Open() {
			cp := t
			best = &cp
		}
	}
	if best == nil {
		return ""
	}
	return best.ID
}

func waitsForPool(t TargetSlots, req AllocRequest) bool {
	if !UsesReleaseMemory(req.Type) || !t.Available() {
		return false
	}
	hold := req.PoolHold()
	return t.Release.Offered() && hold <= t.Release.Total && hold > t.Release.Open()
}

// Grantable computes per-target grantable counts (or MB for release types).
func Grantable(targets []TargetSlots, queue []AllocRequest, slotType SlotType, fallbackCharge int64, runs []RunKeep) []TargetGrantable {
	state, order := stateOf(targets)
	keeps := map[string]map[string]int{}
	place(state, order, queue, runs, keeps)

	if UsesReleaseMemory(slotType) {
		for tid, on := range keeps {
			kept := 0
			for _, mb := range on {
				kept += mb
			}
			if t, ok := state[tid]; ok {
				if kept > t.Release.Total {
					kept = t.Release.Total
				}
				t.Release = t.Release.Reserving(kept)
				state[tid] = t
			}
		}
		out := make([]TargetGrantable, 0, len(targets))
		for _, before := range targets {
			t := state[before.ID]
			stopped := releaseRefusal(t, slotType, 1, 0)
			free := 0
			if stopped == "" {
				free = t.Release.Open()
				if slotType == apigen.SlotTypeImageBuild.String() && t.Release.BuilderKnown() && t.Release.Building > 0 {
					if bf := t.Release.BuilderFree(); bf < free {
						free = bf
					}
					if free == 0 {
						stopped = builderShort(t, 1)
					}
				}
			}
			var detail *string
			if free == 0 && stopped != "" {
				s := stopped
				detail = &s
			}
			out = append(out, TargetGrantable{
				TargetID:  t.ID,
				Name:      t.Name,
				Held:      before.Release.Used,
				Grantable: free,
				Detail:    detail,
			})
		}
		return out
	}

	if fallbackCharge < 0 {
		fallbackCharge = 0
	}
	out := make([]TargetGrantable, 0, len(targets))
	for _, before := range targets {
		t := state[before.ID]
		charge := t.Memory.LastCharge[slotType]
		if charge <= 0 {
			charge = fallbackCharge
		}
		next := t
		count := 0
		stopped := ""
		for guard := maxInt(0, t.Total); guard >= 0; guard-- {
			stopped = slotRefusal(next, slotType, charge)
			if stopped != "" {
				break
			}
			next = next.PlusSlot(slotType, charge)
			count++
		}
		var detail *string
		if stopped != "" {
			s := stopped
			detail = &s
		}
		out = append(out, TargetGrantable{
			TargetID:  t.ID,
			Name:      t.Name,
			Held:      before.Used[slotType],
			Grantable: count,
			Detail:    detail,
		})
	}
	return out
}

func decide(view map[string]TargetSlots, order []string, req AllocRequest) AllocDecision {
	if req.PinnedTo != "" {
		pinned, ok := view[req.PinnedTo]
		if !ok {
			return AllocDecision{LeaseID: req.LeaseID, Detail: "the target it is pinned to is gone"}
		}
		if !pinned.Capable(req.Requires) {
			return AllocDecision{LeaseID: req.LeaseID, Detail: WaitsForPinnedCapabilities(req.Requires, pinned)}
		}
		if why := requestRefusal(pinned, req); why != "" {
			return AllocDecision{LeaseID: req.LeaseID, Detail: why}
		}
		return AllocDecision{LeaseID: req.LeaseID, TargetID: pinned.ID}
	}
	if len(req.Requires) > 0 {
		// qits-4171: only a target that reports every required capability is asked; while no
		// connected one does, the lease waits and says which it waits for.
		capable := make([]string, 0, len(order))
		var connected []TargetSlots
		anyCapable := false
		for _, id := range order {
			t := view[id]
			if t.Connected {
				connected = append(connected, t)
			}
			if t.Capable(req.Requires) {
				capable = append(capable, id)
				anyCapable = anyCapable || t.Connected
			}
		}
		if !anyCapable {
			return AllocDecision{LeaseID: req.LeaseID, Detail: WaitsForCapabilities(req.Requires, connected)}
		}
		order = capable
	}
	if req.Avoiding != "" {
		others := make([]TargetSlots, 0, len(order))
		for _, id := range order {
			if id != req.Avoiding {
				others = append(others, view[id])
			}
		}
		if d := choose(others, req); d.Granted() {
			return d
		}
	}
	all := make([]TargetSlots, 0, len(order))
	for _, id := range order {
		all = append(all, view[id])
	}
	return choose(all, req)
}

func choose(candidates []TargetSlots, req AllocRequest) AllocDecision {
	var d AllocDecision
	if UsesReleaseMemory(req.Type) {
		d = chooseRelease(candidates, req)
	} else {
		d = chooseSlot(candidates, req)
	}
	if d.Granted() {
		return d
	}
	return alsoInMaintenance(d, candidates, req)
}

// alsoInMaintenance is d's detail, followed by each target in maintenance that could otherwise have
// been asked (qits-3705): "no target has a free WORKSPACE slot; target ws-proof is in maintenance
// until 18:00Z". A release ask names only those that offer release memory.
func alsoInMaintenance(d AllocDecision, candidates []TargetSlots, req AllocRequest) AllocDecision {
	var held []string
	for _, t := range candidates {
		if t.InMaintenance() && (!UsesReleaseMemory(req.Type) || t.Release.Offered()) {
			held = append(held, t.Maintenance)
		}
	}
	if len(held) == 0 {
		return d
	}
	return AllocDecision{LeaseID: d.LeaseID, Detail: d.Detail + "; " + strings.Join(held, "; ")}
}

// chooseSlot is the unpinned rule for a lease that takes a slot.
func chooseSlot(candidates []TargetSlots, req AllocRequest) AllocDecision {
	var best *TargetSlots
	var signedOut *TargetSlots
	memoryShort := false
	for _, t := range candidates {
		if !t.Available() || !SlotsFit(t, req.Type) {
			continue
		}
		if !MemoryFits(t, req.Type, req.ChargeBytes) {
			memoryShort = true
			continue
		}
		if NeedsSignIn(req.Type) && !t.SignedIn {
			if signedOut == nil || betterTarget(t, *signedOut) {
				cp := t
				signedOut = &cp
			}
			continue
		}
		if best == nil || betterTarget(t, *best) {
			cp := t
			best = &cp
		}
	}
	if best != nil {
		return AllocDecision{LeaseID: req.LeaseID, TargetID: best.ID}
	}
	if signedOut != nil {
		return AllocDecision{LeaseID: req.LeaseID, Detail: NotSignedInDetail(signedOut.Name)}
	}
	if memoryShort {
		return AllocDecision{LeaseID: req.LeaseID, Detail: "no target has memory for " + sizedLease(req.Type, req.ChargeBytes)}
	}
	return AllocDecision{LeaseID: req.LeaseID, Detail: "no target has a free " + string(req.Type) + " slot"}
}

func chooseRelease(candidates []TargetSlots, req AllocRequest) AllocDecision {
	hold := req.PoolHold()
	var best *TargetSlots
	offered := false
	poolShort := false
	bShort := false
	var cpuShort *TargetSlots
	for _, t := range candidates {
		if !t.Available() || !t.Release.Offered() {
			continue
		}
		offered = true
		if cpuRefusal(t, req.Type, hold) != "" && hold <= t.Release.Open() {
			cp := t
			cpuShort = &cp
			continue
		}
		if hold > t.Release.Open() {
			poolShort = true
			continue
		}
		if req.Type == apigen.SlotTypeImageBuild.String() && !t.Release.BuilderFits(req.ReleaseUnits) {
			bShort = true
			continue
		}
		if best == nil || morePoolFree(t, 0, *best, 0) {
			cp := t
			best = &cp
		}
	}
	if best != nil {
		return AllocDecision{LeaseID: req.LeaseID, TargetID: best.ID}
	}
	var detail string
	switch {
	case !offered:
		detail = NoReleaseTarget
	case cpuShort != nil && !poolShort && !bShort:
		detail = cpuRefusal(*cpuShort, req.Type, hold)
	case poolShort:
		detail = fmt.Sprintf("no target has %d MB of release memory free", hold)
	default:
		detail = fmt.Sprintf("no target's builder has %d MB free for an image build", req.ReleaseUnits)
	}
	return AllocDecision{LeaseID: req.LeaseID, Detail: detail}
}

func morePoolFree(a TargetSlots, aPending int64, b TargetSlots, bPending int64) bool {
	idleA := a.Release.CPU.IdleTenths()
	idleB := b.Release.CPU.IdleTenths()
	if idleA != idleB {
		return idleA > idleB
	}
	freeA := int64(a.Release.Open()) - aPending
	freeB := int64(b.Release.Open()) - bPending
	totalA := int64(maxInt(1, a.Release.Total))
	totalB := int64(maxInt(1, b.Release.Total))
	shareA := freeA * totalB
	shareB := freeB * totalA
	if shareA != shareB {
		return shareA > shareB
	}
	return freeA > freeB || (freeA == freeB && a.Name < b.Name)
}

func VolumeTarget(targets []TargetSlots, pending map[string]int64, provisioned map[string]int, concurrency map[string]int, requires []string) string {
	var best *TargetSlots
	for _, t := range targets {
		if !t.Available() || !t.Release.Offered() || !t.Capable(requires) {
			continue
		}
		if bound, ok := concurrency[t.ID]; ok && provisioned[t.ID] >= bound {
			continue
		}
		if best == nil || morePoolFree(t, pending[t.ID], *best, pending[best.ID]) {
			cp := t
			best = &cp
		}
	}
	if best == nil {
		return ""
	}
	return best.ID
}

func BuildsAtOnce(poolMB int, cores *int, estimateMB, coresPerBuild int) int {
	if poolMB <= 0 {
		return 0
	}
	byMem := poolMB / maxInt(1, estimateMB)
	byCores := math.MaxInt32
	if cores != nil && *cores > 0 && coresPerBuild > 0 {
		byCores = *cores / coresPerBuild
	}
	return maxInt(1, minInt(byMem, byCores))
}

// TakesAnotherRequest says whether a target takes one more release request. A high load holds a new
// one back with idle CPUs too (qits-4386): its checkout and builds would write to the disk that
// is behind.
func TakesAnotherRequest(poolMB int, cpu CPUState, held []int, estimate int, builds *int) bool {
	if builds != nil && *builds > 0 && len(held) >= *builds {
		return false
	}
	if poolMB <= 0 || cpu.Busy() || cpu.Loaded() {
		return false
	}
	sum := int64(maxInt(0, estimate))
	for _, mb := range held {
		sum += int64(maxInt(0, mb))
	}
	return len(held) == 0 || sum <= int64(poolMB)
}

func RequestsTaken(poolMB int, cpu CPUState, held []int, estimate int, builds *int) int {
	more := append([]int(nil), held...)
	taken := 0
	for taken < 1000 && TakesAnotherRequest(poolMB, cpu, more, estimate, builds) {
		more = append(more, maxInt(0, estimate))
		taken++
	}
	return taken
}

func RequestEstimate(peaks []int, idle, fallback, count, percentile int) int {
	if count < 1 {
		count = 1
	}
	known := make([]int, 0, count)
	for _, p := range peaks {
		if p > idle {
			known = append(known, p)
			if len(known) >= count {
				break
			}
		}
	}
	for len(known) < count {
		known = append(known, maxInt(0, fallback))
	}
	sort.Ints(known)
	p := percentile
	if p < 1 {
		p = 1
	}
	if p > 100 {
		p = 100
	}
	rank := int(math.Ceil(float64(p) / 100.0 * float64(len(known))))
	return known[maxInt(0, rank-1)]
}

func requestRefusal(t TargetSlots, req AllocRequest) string {
	if req.Growth && t.InMaintenance() {
		// qits-3705: a growth is a running lease's, which a draining window lets finish.
		t = t.WithMaintenance("")
	}
	if UsesReleaseMemory(req.Type) {
		return releaseRefusal(t, req.Type, req.ReleaseUnits, req.ChargeBytes)
	}
	return slotRefusal(t, req.Type, req.ChargeBytes)
}

func releaseRefusal(t TargetSlots, slotType SlotType, units int, chargeBytes int64) string {
	if t.InMaintenance() {
		return t.Maintenance
	}
	if t.Quarantined {
		return "target " + t.Name + " is quarantined"
	}
	if !t.Connected {
		return "target " + t.Name + " is not connected"
	}
	if !t.Release.Offered() {
		return "target " + t.Name + " offers no release memory"
	}
	hold := PoolHold(units, chargeBytes)
	if hold > t.Release.Total {
		return fmt.Sprintf("target %s offers %d MB of release memory, less than the %d MB this lease holds: it never fits there",
			t.Name, t.Release.Total, hold)
	}
	if why := cpuRefusal(t, slotType, hold); why != "" {
		return why
	}
	if hold > t.Release.Free() {
		return fmt.Sprintf("target %s has %d of %d MB of release memory free, not %d",
			t.Name, t.Release.Free(), t.Release.Total, hold)
	}
	if hold > t.Release.Open() {
		return fmt.Sprintf("target %s has %d of %d MB of release memory free, but %d MB of it go first to what was asked before; this waits for %d",
			t.Name, t.Release.Free(), t.Release.Total, t.Release.Reserved, hold)
	}
	if slotType == apigen.SlotTypeImageBuild.String() && !t.Release.BuilderFits(units) {
		return builderShort(t, units)
	}
	return ""
}

// cpuRefusal is why t's CPUs or load hold back a lease that adds hold MB, "" when they do not
// (qits-4386). Busy CPUs hold back all of them. A high load with idle CPUs, most likely a busy
// disk, holds back an image build only, which would write to that disk.
func cpuRefusal(t TargetSlots, slotType SlotType, hold int) string {
	switch {
	case hold <= 0:
		return ""
	case t.Release.CPU.Busy():
		return cpuBusyDetail(t)
	case slotType == apigen.SlotTypeImageBuild.String() && t.Release.CPU.Loaded():
		return underLoadDetail(t)
	}
	return ""
}

// underLoadDetail says "waits in the queue" on purpose: qits-release counts a wait with these
// words as queue time, as it does one for busy CPUs.
func underLoadDetail(t TargetSlots) string {
	return fmt.Sprintf("target %s is under load, most likely waiting for its disk (load %.1f on %d cores, %.0f%% CPU in use); this waits in the queue until the load is lower",
		t.Name, t.Release.CPU.Load, t.Release.CPU.Cores, *t.Release.CPU.Use)
}

func cpuBusyDetail(t TargetSlots) string {
	if use := t.Release.CPU.Use; use != nil {
		return fmt.Sprintf("target %s's CPUs are busy (%.0f%% in use); this waits for one to be free", t.Name, *use)
	}
	return fmt.Sprintf("target %s's CPUs are busy (load %.1f on %d cores); this waits for one to be free",
		t.Name, t.Release.CPU.Load, t.Release.CPU.Cores)
}

func builderShort(t TargetSlots, units int) string {
	return fmt.Sprintf("target %s's builder has %d of %d MB free for image builds, not %d",
		t.Name, t.Release.BuilderFree(), t.Release.Builder, units)
}

func slotRefusal(t TargetSlots, slotType SlotType, chargeBytes int64) string {
	if UsesReleaseMemory(slotType) {
		return releaseRefusal(t, slotType, 0, chargeBytes)
	}
	if t.InMaintenance() {
		return t.Maintenance
	}
	if t.Quarantined {
		return "target " + t.Name + " is quarantined"
	}
	if !t.Connected {
		return "target " + t.Name + " is not connected"
	}
	if atMaximum(t.Maximums, t.Used, slotType) {
		return fmt.Sprintf("target %s runs its maximum of %d %s lease(s)",
			t.Name, *t.Maximums[slotType], slotType)
	}
	if !SlotsFit(t, slotType) {
		return fmt.Sprintf("target %s has no free %s slot", t.Name, slotType)
	}
	if !MemoryFits(t, slotType, chargeBytes) {
		return fmt.Sprintf("target %s has no memory for %s", t.Name, sizedLease(slotType, chargeBytes))
	}
	if NeedsSignIn(slotType) && !t.SignedIn {
		return NotSignedInDetail(t.Name)
	}
	return ""
}

func NotSignedInDetail(targetName string) string {
	return fmt.Sprintf("target %s is not signed in: qits targets sign-in --target %s", targetName, targetName)
}

func sizedLease(slotType SlotType, chargeBytes int64) string {
	if chargeBytes > 0 {
		return fmt.Sprintf("a %s %s lease", FormatDockerSize(chargeBytes), slotType)
	}
	return fmt.Sprintf("a %s lease", slotType)
}

func SlotsFit(t TargetSlots, slotType SlotType) bool {
	return FitsRaw(t.Total, t.Reservations, t.Maximums, t.Used, slotType)
}

func FitsRaw(total int, reservations map[SlotType]int, maximums map[SlotType]*int, used map[SlotType]int, slotType SlotType) bool {
	if !CountsSlots(slotType) || atMaximum(maximums, used, slotType) {
		return false
	}
	usedTotal := 0
	for _, u := range AllSlotTypes {
		if CountsSlots(u) {
			usedTotal += used[u]
		}
	}
	if usedTotal >= total {
		return false
	}
	if ReservationsExceedTotal(total, reservations) {
		return true
	}
	reserved := 0
	for _, u := range AllSlotTypes {
		if u != slotType && CountsSlots(u) {
			reserved += maxInt(0, reservations[u]-used[u])
		}
	}
	return usedTotal+1+reserved <= total
}

func CanEverRun(total int, reservations map[SlotType]int, maximums map[SlotType]*int, slotType SlotType) bool {
	return FitsRaw(total, reservations, maximums, map[SlotType]int{}, slotType)
}

func ReservationsExceedTotal(total int, reservations map[SlotType]int) bool {
	sum := 0
	for _, u := range AllSlotTypes {
		if CountsSlots(u) {
			sum += reservations[u]
		}
	}
	return sum > total
}

func atMaximum(maximums map[SlotType]*int, used map[SlotType]int, slotType SlotType) bool {
	if maximums == nil {
		return false
	}
	m := maximums[slotType]
	return m != nil && used[slotType] >= *m
}

func MemoryFits(t TargetSlots, slotType SlotType, chargeBytes int64) bool {
	if t.Memory.CapacityBytes == nil {
		return true
	}
	needed := t.Memory.CommittedBytes + maxInt64(0, chargeBytes)
	honoured := HonouredReservations(t)
	for _, u := range AllSlotTypes {
		if u != slotType && CountsSlots(u) {
			unused := maxInt(0, honoured[u]-t.Used[u])
			needed += int64(unused) * t.Memory.LastCharge[u]
		}
	}
	return needed <= *t.Memory.CapacityBytes
}

func HonouredReservations(t TargetSlots) map[SlotType]int {
	honoured := map[SlotType]int{}
	ignored := ReservationsExceedTotal(t.Total, t.Reservations)
	var avail int64
	if t.Memory.CapacityBytes != nil {
		avail = maxInt64(0, *t.Memory.CapacityBytes)
	}
	for _, u := range AllSlotTypes {
		if !CountsSlots(u) {
			continue
		}
		res := t.Reservations[u]
		price := t.Memory.LastCharge[u]
		var h int
		switch {
		case ignored:
			h = 0
		case t.Memory.CapacityBytes == nil || price == 0:
			h = res
		default:
			fit := int(avail / price)
			if fit < res {
				h = fit
			} else {
				h = res
			}
		}
		honoured[u] = h
		avail = maxInt64(0, avail-int64(h)*price)
	}
	return honoured
}

func SettingsRefusal(t TargetSlots) string {
	if t.Memory.CapacityBytes == nil {
		return ""
	}
	capBytes := *t.Memory.CapacityBytes
	for _, st := range AllSlotTypes {
		if !CountsSlots(st) {
			continue
		}
		m := t.Maximums[st]
		price := t.Memory.LastCharge[st]
		if m == nil || price == 0 {
			continue
		}
		limit := maxInt64(0, capBytes) / price
		if int64(*m) > limit {
			return fmt.Sprintf("target %s holds at most %d %s lease(s) of %s %s, not %d",
				t.Name, limit, st, formatGiB(price), formatCapacity(capBytes), *m)
		}
	}
	if ReservationsExceedTotal(t.Total, t.Reservations) {
		return ""
	}
	empty := t
	empty.Used = map[SlotType]int{}
	honoured := HonouredReservations(empty)
	var counted []SlotType
	shortfall := false
	for _, u := range AllSlotTypes {
		if !CountsSlots(u) {
			continue
		}
		if t.Reservations[u] > 0 && t.Memory.LastCharge[u] > 0 {
			counted = append(counted, u)
			if honoured[u] < t.Reservations[u] {
				shortfall = true
			}
		}
	}
	if !shortfall {
		return ""
	}
	distinctPrices := map[int64]struct{}{}
	for _, u := range counted {
		distinctPrices[t.Memory.LastCharge[u]] = struct{}{}
	}
	onePrice := len(distinctPrices) == 1
	var can, asked []string
	for _, u := range counted {
		each := ""
		if !onePrice {
			each = " of " + formatGiB(t.Memory.LastCharge[u])
		}
		can = append(can, fmt.Sprintf("%d %s%s", honoured[u], u, each))
		asked = append(asked, fmt.Sprintf("%d %s", t.Reservations[u], u))
	}
	priceSuffix := ""
	if onePrice {
		priceSuffix = " of " + formatGiB(t.Memory.LastCharge[counted[0]])
	}
	return fmt.Sprintf("target %s can honour at most %s reserved lease(s)%s %s, not %s",
		t.Name, joinEnglish(can), priceSuffix, formatCapacity(capBytes), joinEnglish(asked))
}

func SlotsByMemory(capacityBytes *int64, maximums map[SlotType]*int, prices map[SlotType]int64) *int {
	if capacityBytes == nil {
		return nil
	}
	var most *int
	for _, st := range AllSlotTypes {
		if !CountsSlots(st) {
			continue
		}
		if maximums != nil && maximums[st] != nil && *maximums[st] <= 0 {
			continue
		}
		price := prices[st]
		if price <= 0 {
			continue
		}
		fit := maxInt64(0, *capacityBytes) / price
		if fit > math.MaxInt32 {
			fit = math.MaxInt32
		}
		fits := int(fit)
		if most == nil || fits > *most {
			most = &fits
		}
	}
	return most
}

func EffectiveSlots(setting, byMemory, reported *int32) int {
	if setting != nil {
		v := int(*setting)
		if byMemory != nil && int(*byMemory) < v {
			return int(*byMemory)
		}
		return v
	}
	if byMemory != nil {
		return int(*byMemory)
	}
	if reported != nil {
		return int(*reported)
	}
	return 0
}

func betterTarget(cand, inc TargetSlots) bool {
	if cand.Free() != inc.Free() {
		return cand.Free() > inc.Free()
	}
	return cand.Name < inc.Name
}

func formatGiB(bytes int64) string {
	s := fmt.Sprintf("%.1f", float64(bytes)/GiB)
	s = strings.TrimSuffix(s, ".0")
	return s + " GiB"
}

func formatCapacity(capBytes int64) string {
	return fmt.Sprintf("(%s)", formatGiB(capBytes))
}

func joinEnglish(parts []string) string {
	if len(parts) <= 1 {
		return strings.Join(parts, "")
	}
	return strings.Join(parts[:len(parts)-1], ", ") + " and " + parts[len(parts)-1]
}

func maxInt(a, b int) int {
	if a > b {
		return a
	}
	return b
}

func minInt(a, b int) int {
	if a < b {
		return a
	}
	return b
}

func maxInt64(a, b int64) int64 {
	if a > b {
		return a
	}
	return b
}
