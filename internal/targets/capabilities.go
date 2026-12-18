package targets

import (
	"encoding/json"
	"fmt"
	"slices"
	"sort"
	"strings"

	"qits.wohlben.eu/qits-system-goservice/internal/syserr"
)

// Lease requirements on target capabilities (qits-2407, qits-4171): a lease names the
// capabilities its target must report true in its runner's hello, and is placed only on such a
// target. The pattern is release isolation's (qits-3510), for any flag in KnownCapabilities.

// KnownCapabilities is the closed set a lease's requires may name; qits-system-golib's
// leases.Capabilities holds the same set.
var KnownCapabilities = []string{"kvm"}

// SpecRequires is the lease.spec member that holds a lease's requires.
const SpecRequires = "requires"

// ValidateRequires refuses a value outside KnownCapabilities, or one named twice (400
// UNKNOWN_CAPABILITY), and answers the requirement sorted; nil for none.
func ValidateRequires(requires []string) ([]string, error) {
	if len(requires) == 0 {
		return nil, nil
	}
	seen := make(map[string]bool, len(requires))
	for _, c := range requires {
		if !slices.Contains(KnownCapabilities, c) {
			return nil, syserr.BadRequestCode(syserr.UnknownCapability,
				fmt.Sprintf("requires names an unknown capability %q (known: %s)", c, strings.Join(KnownCapabilities, ", ")))
		}
		if seen[c] {
			return nil, syserr.BadRequestCode(syserr.UnknownCapability,
				fmt.Sprintf("requires names capability %q twice (known: %s)", c, strings.Join(KnownCapabilities, ", ")))
		}
		seen[c] = true
	}
	out := append([]string(nil), requires...)
	sort.Strings(out)
	return out, nil
}

// withRequires is spec with its requires member set to requires, or without it for none.
func withRequires(spec map[string]any, requires []string) map[string]any {
	cp := make(map[string]any, len(spec)+1)
	for k, v := range spec {
		if k != SpecRequires {
			cp[k] = v
		}
	}
	if len(requires) > 0 {
		list := make([]any, 0, len(requires))
		for _, c := range requires {
			list = append(list, c)
		}
		cp[SpecRequires] = list
	}
	return cp
}

// RequiresOf reads a stored lease spec's requires; nil for none.
func RequiresOf(specBytes []byte) []string {
	if len(specBytes) == 0 {
		return nil
	}
	var m struct {
		Requires []string `json:"requires"`
	}
	if err := json.Unmarshal(specBytes, &m); err != nil {
		return nil
	}
	return m.Requires
}

// CapabilitiesOf reads a target's stored hello capabilities; nil when no hello reported any.
func CapabilitiesOf(capsBytes []byte) map[string]any {
	if len(capsBytes) == 0 {
		return nil
	}
	var m map[string]any
	if err := json.Unmarshal(capsBytes, &m); err != nil || len(m) == 0 {
		return nil
	}
	return m
}

// capabilityFlags is the capabilities a target reports true.
func capabilityFlags(capsBytes []byte) map[string]bool {
	out := map[string]bool{}
	for k, v := range CapabilitiesOf(capsBytes) {
		if b, ok := v.(bool); ok && b {
			out[k] = true
		}
	}
	return out
}

// missingCapability is the first of requires that the target whose stored capabilities are
// capsBytes does not report true, when its hello is known; "" when it has them all or reported
// nothing yet.
func missingCapability(capsBytes []byte, requires []string) string {
	if len(requires) == 0 || CapabilitiesOf(capsBytes) == nil {
		return ""
	}
	flags := capabilityFlags(capsBytes)
	for _, c := range requires {
		if !flags[c] {
			return c
		}
	}
	return ""
}

// Capable reports whether the target reports every one of requires true.
func (t TargetSlots) Capable(requires []string) bool {
	for _, c := range requires {
		if !t.Capabilities[c] {
			return false
		}
	}
	return true
}

// WaitsForCapabilities is why a lease that requires requires stays queued while no connected
// target reports them: "waits for a target with kvm (connected: workstation=no, ws-proof=no)".
func WaitsForCapabilities(requires []string, connected []TargetSlots) string {
	names := make([]string, 0, len(connected))
	for _, t := range connected {
		yes := "no"
		if t.Capable(requires) {
			yes = "yes"
		}
		names = append(names, t.Name+"="+yes)
	}
	sort.Strings(names)
	list := "none"
	if len(names) > 0 {
		list = strings.Join(names, ", ")
	}
	return fmt.Sprintf("waits for a target with %s (connected: %s)", strings.Join(requires, ", "), list)
}

// WaitsForPinnedCapabilities is why a lease pinned to a target that lacks requires (by
// pinTargetId or by the target its work volume sits on) stays queued.
func WaitsForPinnedCapabilities(requires []string, pinned TargetSlots) string {
	return fmt.Sprintf("waits for a target with %s (pinned to: %s=no)", strings.Join(requires, ", "), pinned.Name)
}
