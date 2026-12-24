package targets_test

import (
	"fmt"
	"reflect"
	"testing"

	"qits.wohlben.eu/qits-system-goservice/internal/apigen"
	"qits.wohlben.eu/qits-system-goservice/internal/store"
	"qits.wohlben.eu/qits-system-goservice/internal/targets"
)

// The desk pool against the DESK slot type it took the place of (qits-4856): what a target grants is
// the same for every total, reservation, maximum, use and memory. The old rules are frozen here as
// they stood before, with a reserved lease counting as DESK.

const (
	oldWorkspace = "WORKSPACE"
	oldDesk      = "DESK"
)

type oldTarget struct {
	total          int
	res, used      map[string]int
	max            map[string]*int
	capacity       *int64
	committed      int64
	price          map[string]int64
	oldSlotTypes   []string
	reservationSum int
}

func (t oldTarget) atMaximum(st string) bool { return t.max[st] != nil && t.used[st] >= *t.max[st] }

func (t oldTarget) slotsFit(st string) bool {
	if t.atMaximum(st) {
		return false
	}
	usedTotal := t.used[oldWorkspace] + t.used[oldDesk]
	if usedTotal >= t.total {
		return false
	}
	if t.reservationSum > t.total {
		return true
	}
	reserved := 0
	for _, u := range t.oldSlotTypes {
		if u != st {
			reserved += max(0, t.res[u]-t.used[u])
		}
	}
	return usedTotal+1+reserved <= t.total
}

func (t oldTarget) honoured() map[string]int {
	out := map[string]int{}
	var avail int64
	if t.capacity != nil {
		avail = max(0, *t.capacity)
	}
	for _, u := range t.oldSlotTypes {
		h := t.res[u]
		switch {
		case t.reservationSum > t.total:
			h = 0
		case t.capacity == nil || t.price[u] == 0:
		default:
			h = min(h, int(avail/t.price[u]))
		}
		out[u] = h
		avail = max(0, avail-int64(h)*t.price[u])
	}
	return out
}

func (t oldTarget) memoryFits(st string, charge int64) bool {
	if t.capacity == nil {
		return true
	}
	needed, honoured := t.committed+charge, t.honoured()
	for _, u := range t.oldSlotTypes {
		if u != st {
			needed += int64(max(0, honoured[u]-t.used[u])) * t.price[u]
		}
	}
	return needed <= *t.capacity
}

func TestTheDeskPoolGrantsWhatTheDeskTypeDid(t *testing.T) {
	const charge = 6
	n := func(v int) *int { return &v }
	maximums := []*int{nil, n(0), n(1), n(2)}
	memories := []*int64{nil}
	for _, c := range []int64{0, 6, 11, 12, 20} {
		memories = append(memories, &c)
	}
	oldType := map[targets.SlotType]string{apigen.SlotTypeWorkspace.String(): oldWorkspace, targets.PoolDesk: oldDesk}
	cases, granted := 0, 0
	for total := range 5 {
		for resW := range 4 {
			for resD := range 4 {
				for _, maxW := range maximums {
					for _, maxD := range maximums {
						for usedW := range 4 {
							for usedD := range 3 {
								for _, capacity := range memories {
									for _, priceD := range []int64{0, 4, 6} {
										if capacity == nil && priceD != 0 {
											continue // no memory known, so no price is asked
										}
										committed := int64(usedW)*6 + int64(usedD)*priceD
										old := oldTarget{total: total, oldSlotTypes: []string{oldWorkspace, oldDesk}, reservationSum: resW + resD,
											res: map[string]int{oldWorkspace: resW, oldDesk: resD}, used: map[string]int{oldWorkspace: usedW, oldDesk: usedD},
											max: map[string]*int{oldWorkspace: maxW, oldDesk: maxD}, capacity: capacity, committed: committed,
											price: map[string]int64{oldWorkspace: 6, oldDesk: priceD}}
										now := targets.TargetSlots{ID: "t", Name: "t", Total: total, Connected: true, SignedIn: true,
											Reservations: map[targets.SlotType]int{apigen.SlotTypeWorkspace.String(): resW, targets.PoolDesk: resD},
											Maximums:     map[targets.SlotType]*int{apigen.SlotTypeWorkspace.String(): maxW, targets.PoolDesk: maxD},
											Used:         map[targets.SlotType]int{apigen.SlotTypeWorkspace.String(): usedW, targets.PoolDesk: usedD},
											Memory: targets.MemoryState{CapacityBytes: capacity, CommittedBytes: committed,
												LastCharge: map[targets.SlotType]int64{apigen.SlotTypeWorkspace.String(): 6, targets.PoolDesk: priceD}}}
										for _, reserved := range []bool{false, true} {
											st := targets.SlotTypeCounted(store.Lease{SlotType: "WORKSPACE", Reserved: reserved})
											was := oldType[st]
											wantSlots, wantMemory := old.slotsFit(was), old.memoryFits(was, charge)
											got := targets.Allocate([]targets.TargetSlots{now}, []targets.AllocRequest{{LeaseID: "l", Type: st, ChargeBytes: charge}}, nil)[0].Granted()
											if targets.SlotsFit(now, st) != wantSlots || targets.MemoryFits(now, st, charge) != wantMemory || got != (wantSlots && wantMemory) {
												t.Fatalf("total %d, reserved %d+%d, maximums %s+%s, used %d+%d, memory %s, desk price %d, reserved lease %v: granted %v, before slots %v memory %v",
													total, resW, resD, orNone(maxW), orNone(maxD), usedW, usedD, orNone(capacity), priceD, reserved, got, wantSlots, wantMemory)
											}
											cases++
											if got {
												granted++
											}
										}
									}
								}
							}
						}
					}
				}
			}
		}
	}
	if granted == 0 || granted == cases {
		t.Fatalf("%d of %d granted: the table tells nothing apart", granted, cases)
	}
	t.Logf("%d combinations, %d granted", cases, granted)
}

func orNone[T any](p *T) string {
	if p == nil {
		return "none"
	}
	return fmt.Sprint(*p)
}

// The aggregates over stored leases count each lease where the version before did: its queries,
// frozen, beside the ones of now, over plain, reserved and release leases in every state.
func TestStoredLeasesCountWhereTheyDid(t *testing.T) {
	const was = "(case when reserved then 'DESK' else slot_type end)"
	f := newOfflineFleet(t)
	i := 0
	for _, state := range []string{"QUEUED", "GRANTED", "RUNNING", "EXITED", "FAILED", "ENDING", "ENDED"} {
		for _, kind := range []string{"WORKSPACE", "reserved", "RELEASE"} {
			for range i%3 + 1 {
				i++
				slot := kind
				if kind == "reserved" {
					slot = "WORKSPACE"
				}
				id := f.lease(slot, "owner", fmt.Sprint(i), nil, &f.lab, nil, state)
				f.allocExec(`update lease set reserved=$2, granted_at=now() + make_interval(secs => $3), spec=jsonb_build_object('limits', jsonb_build_object('memory', $4::text)) where id=$1`,
					id, kind == "reserved", i, fmt.Sprintf("%dm", 100+i))
			}
		}
	}
	rows := func(sql string) map[string]string {
		t.Helper()
		got, err := f.pool.Query(f.ctx, sql)
		if err != nil {
			t.Fatal(err)
		}
		defer got.Close()
		out := map[string]string{}
		for got.Next() {
			var slot, value string
			if err := got.Scan(&slot, &value); err != nil {
				t.Fatal(err)
			}
			if slot == oldDesk {
				slot = string(targets.PoolDesk)
			}
			out[slot] = value
		}
		if err := got.Err(); err != nil {
			t.Fatal(err)
		}
		return out
	}
	used, err := f.q.UsedCountsByTargetAndSlotType(f.ctx)
	if err != nil {
		t.Fatal(err)
	}
	last, err := f.q.LastGrantedCharges(f.ctx)
	if err != nil {
		t.Fatal(err)
	}
	newest, err := f.q.NewestGrantedChargeBySlotType(f.ctx)
	if err != nil {
		t.Fatal(err)
	}
	usedNow, lastNow, newestNow := map[string]string{}, map[string]string{}, map[string]string{}
	for _, r := range used {
		usedNow[r.SlotType] = fmt.Sprint(r.Cnt)
	}
	for _, r := range last {
		lastNow[r.SlotType] = string(r.Spec)
	}
	for _, r := range newest {
		newestNow[r.SlotType] = string(r.Spec)
	}
	for _, c := range []struct {
		what     string
		now, was map[string]string
	}{
		{"used", usedNow, rows(`select ` + was + `, count(*)::text from lease where target_id is not null and state in ('GRANTED', 'RUNNING', 'ENDING') group by 1`)},
		{"last charges", lastNow, rows(`select distinct on (target_id, ` + was + `) ` + was + `, spec::text from lease where target_id is not null and granted_at is not null order by target_id, ` + was + `, granted_at desc, id desc`)},
		{"newest charges", newestNow, rows(`select distinct on (` + was + `) ` + was + `, spec::text from lease where granted_at is not null and slot_type <> 'ADHOC' order by ` + was + `, granted_at desc, id desc`)},
	} {
		if len(c.now) != 3 || !reflect.DeepEqual(c.now, c.was) {
			t.Errorf("%s: %v, before %v", c.what, c.now, c.was)
		}
	}
}
