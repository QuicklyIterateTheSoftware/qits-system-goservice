package protocol

import "testing"

// qits-3983: an inventory lease report carries the memory generation its limit was applied for.
func TestDecodeInventoryReadsTheMemoryLimitGeneration(t *testing.T) {
	inv, err := DecodeInventory(map[string]any{"leases": []any{
		map[string]any{"leaseId": "a", "state": "RUNNING", "memoryLimitBytes": float64(6291456000), "memoryLimitGeneration": float64(3)},
		map[string]any{"leaseId": "b", "state": "RUNNING", "memoryLimitBytes": float64(134217728)},
	}})
	if err != nil {
		t.Fatalf("decode: %v", err)
	}
	a, b := inv.Leases[0], inv.Leases[1]
	if a.MemoryLimitBytes == nil || *a.MemoryLimitBytes != 6291456000 {
		t.Fatalf("a memoryLimitBytes = %v", a.MemoryLimitBytes)
	}
	if a.MemoryLimitGeneration == nil || *a.MemoryLimitGeneration != 3 {
		t.Fatalf("a memoryLimitGeneration = %v, want 3", a.MemoryLimitGeneration)
	}
	if b.MemoryLimitGeneration != nil {
		t.Fatalf("b memoryLimitGeneration = %d, want nil (an older runner)", *b.MemoryLimitGeneration)
	}
}
