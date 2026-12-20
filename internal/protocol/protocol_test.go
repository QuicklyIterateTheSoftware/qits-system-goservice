package protocol

import (
	"strings"
	"testing"
)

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

// qits-4262: a docker frame carries gc, the host cleanup request as a JSON string, and null for
// every other op.
func TestBuildDockerCarriesTheGCRequest(t *testing.T) {
	gc := `{"dryRun":true,"minAge":"PT2H","keep":[],"keepPrefixes":[]}`
	f := BuildDockerRequest("r1", DockerRequest{Op: DockerOpGCImages, GC: &gc})
	if f["type"] != TypeDocker || f["op"] != "GC_IMAGES" || f["requestId"] != "r1" {
		t.Fatalf("frame = %v", f)
	}
	if got, ok := f["gc"].(*string); !ok || got == nil || *got != gc {
		t.Fatalf("gc = %#v, want %s", f["gc"], gc)
	}
	raw, err := Encode(f)
	if err != nil {
		t.Fatalf("encode: %v", err)
	}
	if want := `"gc":"{\"dryRun\":true,`; !strings.Contains(string(raw), want) {
		t.Fatalf("encoded frame %s does not carry gc as a string", raw)
	}
	plain := BuildDocker("r2", "LIST_CONTAINERS", nil, nil, nil, nil, nil)
	if v, ok := plain["gc"].(*string); !ok || v != nil {
		t.Fatalf("a plain op's gc = %#v, want null", plain["gc"])
	}
}

// qits-4262: every Estate carries the target's host cleanup scope, anything but NODE as OWN.
func TestBuildEstateCarriesTheHostCleanupScope(t *testing.T) {
	for in, want := range map[string]string{"NODE": "NODE", "OWN": "OWN", "": "OWN", "node": "OWN", "ALL": "OWN"} {
		if got := BuildEstate(nil, nil, nil, nil, in)["hostCleanup"]; got != want {
			t.Errorf("BuildEstate(%q) hostCleanup = %v, want %s", in, got, want)
		}
	}
}
