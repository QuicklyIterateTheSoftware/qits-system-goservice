package targets_test

import (
	"testing"

	"qits.wohlben.eu/qits-system-goservice/internal/apigen"
	"qits.wohlben.eu/qits-system-goservice/internal/targets"
)

func TestParseDockerSize(t *testing.T) {
	cases := []struct {
		in   string
		want int64
		ok   bool
	}{
		{"2g", 2 * 1024 * 1024 * 1024, true},
		{"512m", 512 * 1024 * 1024, true},
		{"128M", 128 * 1024 * 1024, true},
		{"4096", 4096, true},
		{"1k", 1024, true},
		{"bad", 0, false},
		{"", 0, false},
	}
	for _, tc := range cases {
		got, ok := targets.ParseDockerSize(tc.in)
		if ok != tc.ok || got != tc.want {
			t.Errorf("ParseDockerSize(%q) = (%d, %v), want (%d, %v)", tc.in, got, ok, tc.want, tc.ok)
		}
	}
}

func TestSlotAllocatorReservationsAndMaximums(t *testing.T) {
	maxDesk := 2
	t1 := targets.TargetSlots{
		ID:           "t1",
		Name:         "lab",
		Total:        4,
		Connected:    true,
		SignedIn:     true,
		Reservations: map[targets.SlotType]int{targets.PoolDesk: 2, apigen.SlotTypeWorkspace.String(): 1},
		Maximums:     map[targets.SlotType]*int{targets.PoolDesk: &maxDesk},
		Used:         map[targets.SlotType]int{targets.PoolDesk: 1},
	}

	// 1 DESK already used; maxDesk=2; reservedWS=1 leaves 3 total for non-WS -> 1 more DESK fits.
	if !targets.SlotsFit(t1, targets.PoolDesk) {
		t.Fatal("expected DESK slot to fit (used 1, max 2, reservedWS 1, total 4)")
	}
	// If 2 DESKs are used, maxDesk=2 refuses a 3rd DESK.
	t1.Used[targets.PoolDesk] = 2
	if targets.SlotsFit(t1, targets.PoolDesk) {
		t.Fatal("expected 3rd DESK slot to be refused by maxDesk=2")
	}
	// A WORKSPACE lease fits when signed in and fails when not signed in.
	res := targets.Allocate(
		[]targets.TargetSlots{t1},
		[]targets.AllocRequest{{LeaseID: "l1", Type: apigen.SlotTypeWorkspace.String()}},
		nil,
	)
	if len(res) != 1 || !res[0].Granted() || res[0].TargetID != "t1" {
		t.Fatalf("expected WORKSPACE grant on signed-in target, got %+v", res)
	}
	t1.SignedIn = false
	res2 := targets.Allocate(
		[]targets.TargetSlots{t1},
		[]targets.AllocRequest{{LeaseID: "l2", Type: apigen.SlotTypeWorkspace.String()}},
		nil,
	)
	if len(res2) != 1 || res2[0].Granted() {
		t.Fatalf("expected WORKSPACE refused on unsigned-in target, got %+v", res2)
	}
}

func TestSlotAllocatorMemoryHonoursReservations(t *testing.T) {
	gib := int64(1024 * 1024 * 1024)
	memTotal := 32 * gib
	capBytes := targets.Capacity(2*gib, &memTotal) // 30 GiB
	// With 1 DESK lease (6g) used + 1 reserved WS (4g) -> free = 30 - 6 - 4 = 20 GiB.
	// No builder is charged any more (qits-4010): the CI slot type, which carried it, is gone.
	t1 := targets.TargetSlots{
		ID:           "t1",
		Name:         "mem-box",
		Total:        6,
		Connected:    true,
		SignedIn:     true,
		Reservations: map[targets.SlotType]int{targets.PoolDesk: 1, apigen.SlotTypeWorkspace.String(): 1},
		Used:         map[targets.SlotType]int{targets.PoolDesk: 1},
		Memory: targets.MemoryState{
			CapacityBytes:  capBytes,
			CommittedBytes: 6 * gib,
			LastCharge:     map[targets.SlotType]int64{targets.PoolDesk: 6 * gib, apigen.SlotTypeWorkspace.String(): 4 * gib},
		},
	}
	if !targets.MemoryFits(t1, targets.PoolDesk, 20*gib) {
		t.Fatal("expected a 20 GiB DESK lease to fit inside 20 GiB free memory")
	}
	if targets.MemoryFits(t1, targets.PoolDesk, 21*gib) {
		t.Fatal("expected a 21 GiB DESK lease to be refused by memory + reserved WS")
	}
}

func TestSlotsByMemoryChargesNoBuilder(t *testing.T) {
	gib := int64(1024 * 1024 * 1024)
	capBytes := int64(29.2 * float64(gib))
	got := targets.SlotsByMemory(&capBytes, nil, map[targets.SlotType]int64{apigen.SlotTypeWorkspace.String(): 6 * gib})
	if got == nil || *got != 4 {
		t.Fatalf("SlotsByMemory = %v, want 4", got)
	}
}

func TestParseSlotTypeRefusesCIAndAgent(t *testing.T) {
	if _, ok := targets.ParseSlotType("CI"); ok {
		t.Fatal("CI is no slot type any more (qits-4010)")
	}
	if _, ok := targets.ParseSlotType("ci"); ok {
		t.Fatal("ci is no slot type any more (qits-4010)")
	}
	if _, ok := targets.ParseSlotType("AGENT"); ok {
		t.Fatal("AGENT is no slot type any more (qits-4213)")
	}
	if _, ok := targets.ParseSlotType("agent"); ok {
		t.Fatal("agent is no slot type any more (qits-4213)")
	}
}
