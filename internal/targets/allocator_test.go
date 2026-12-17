package targets_test

import (
	"testing"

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
	maxCI := 2
	t1 := targets.TargetSlots{
		ID:           "t1",
		Name:         "lab",
		Total:        4,
		Connected:    true,
		SignedIn:     true,
		Reservations: map[targets.SlotType]int{targets.SlotCI: 2, targets.SlotWorkspace: 1},
		Maximums:     map[targets.SlotType]*int{targets.SlotCI: &maxCI},
		Used:         map[targets.SlotType]int{targets.SlotCI: 1},
	}

	// 1 CI already used; maxCI=2; reservedWS=1 leaves 3 total for non-WS -> 1 more CI fits.
	if !targets.SlotsFit(t1, targets.SlotCI) {
		t.Fatal("expected CI slot to fit (used 1, max 2, reservedWS 1, total 4)")
	}
	// If 2 CIs are used, maxCI=2 refuses a 3rd CI.
	t1.Used[targets.SlotCI] = 2
	if targets.SlotsFit(t1, targets.SlotCI) {
		t.Fatal("expected 3rd CI slot to be refused by maxCI=2")
	}
	// A WORKSPACE lease fits when signed in and fails when not signed in.
	res := targets.Allocate(
		[]targets.TargetSlots{t1},
		[]targets.AllocRequest{{LeaseID: "l1", Type: targets.SlotWorkspace}},
		nil,
	)
	if len(res) != 1 || !res[0].Granted() || res[0].TargetID != "t1" {
		t.Fatalf("expected WORKSPACE grant on signed-in target, got %+v", res)
	}
	t1.SignedIn = false
	res2 := targets.Allocate(
		[]targets.TargetSlots{t1},
		[]targets.AllocRequest{{LeaseID: "l2", Type: targets.SlotWorkspace}},
		nil,
	)
	if len(res2) != 1 || res2[0].Granted() {
		t.Fatalf("expected WORKSPACE refused on unsigned-in target, got %+v", res2)
	}
}

func TestSlotAllocatorMemoryAndBuilderHeadroom(t *testing.T) {
	gib := int64(1024 * 1024 * 1024)
	memTotal := 32 * gib
	capBytes := targets.Capacity(2*gib, &memTotal) // 30 GiB
	// Available after 8 GiB builder = 22 GiB.
	// With 1 CI lease (6g) + 1 reserved WS (4g) -> free = 22 - 6 - 4 = 12 GiB.
	t1 := targets.TargetSlots{
		ID:           "t1",
		Name:         "mem-box",
		Total:        6,
		Connected:    true,
		SignedIn:     true,
		Reservations: map[targets.SlotType]int{targets.SlotCI: 1, targets.SlotWorkspace: 1},
		Used:         map[targets.SlotType]int{targets.SlotCI: 1},
		Memory: targets.MemoryState{
			CapacityBytes:  capBytes,
			CommittedBytes: 6 * gib,
			LastCharge:     map[targets.SlotType]int64{targets.SlotCI: 6 * gib, targets.SlotWorkspace: 4 * gib},
			BuilderBytes:   8 * gib,
		},
	}
	// Another 6 GiB CI lease fits inside 12 GiB free.
	if !targets.MemoryFits(t1, targets.SlotCI, 6*gib) {
		t.Fatal("expected 6 GiB CI lease to fit inside 12 GiB free memory")
	}
	// A 14 GiB CI lease exceeds 12 GiB free (would eat into WS reservation).
	if targets.MemoryFits(t1, targets.SlotCI, 14*gib) {
		t.Fatal("expected 14 GiB CI lease to be refused by memory + reserved WS")
	}
}
