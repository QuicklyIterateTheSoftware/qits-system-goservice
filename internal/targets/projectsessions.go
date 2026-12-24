package targets

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"strconv"

	"qits.wohlben.eu/qits-system-goservice/internal/apigen"
	"qits.wohlben.eu/qits-system-goservice/internal/protocol"
	"qits.wohlben.eu/qits-system-goservice/internal/store"
	"qits.wohlben.eu/qits-system-goservice/internal/syserr"
)

// A project's own session files (qits-4739): a WORKSPACE lease names its project in
// spec.project, and the runner gives its container that project's session volume. A runner that
// does not report projectSessions ignores the field and shows the container every project's files,
// so such a lease goes only to a runner that does.
//
// A new spec without a project is refused, because its container would see every project's files.
// A lease stored without one, from before the refusal, keeps working: it is listed, sent to its
// runner, refreshed and ended as before.

// SpecProject is the lease.spec member that names the lease's project.
const SpecProject = "project"

// reProjectID is what a project id may be: it becomes part of a docker volume's name. The runners'
// decoder has the same rule, and refuses the whole estate for a bad one.
var reProjectID = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,63}$`)

// takesProject reports whether a lease of type st names a project: the type whose containers run
// agents, and so have session files.
func takesProject(st SlotType) bool { return st == apigen.SlotTypeWorkspace.String() }

// validateSpecProject refuses (400) a WORKSPACE spec without a project (PROJECT_REQUIRED), a
// spec.project on a lease that has no session files, and one that is no project id. An ADHOC
// lease's spec has its own closed list of keys (adhocSpec). It reads only specs that come in: a
// stored lease without a project is never held to it.
func validateSpecProject(spec map[string]any, st SlotType) error {
	if !OnTarget(st) {
		return nil
	}
	v := spec[SpecProject]
	if v == nil {
		if takesProject(st) {
			return syserr.BadRequestCode(syserr.ProjectRequired,
				fmt.Sprintf("A %s lease needs spec.project, the id of its project: without it the container would see every project's session files", st))
		}
		return nil
	}
	if !takesProject(st) {
		return syserr.BadRequest(fmt.Sprintf("Only a WORKSPACE lease takes spec.project, not a %s one", st))
	}
	id, ok := v.(string)
	if !ok {
		return syserr.BadRequest("spec.project is a project id, as text")
	}
	if !reProjectID.MatchString(id) {
		return syserr.BadRequest("spec.project is a letter or digit, then up to 63 letters, digits, '_' or '-', not " + strconv.Quote(id))
	}
	return nil
}

// ProjectOf is the project a stored lease spec names; "" for none.
func ProjectOf(specBytes []byte) string {
	if len(specBytes) == 0 {
		return ""
	}
	var m map[string]any
	if err := json.Unmarshal(specBytes, &m); err != nil {
		return ""
	}
	id, _ := m[SpecProject].(string)
	return id
}

// needsProjectSessions reports whether l may run only on a runner that reports projectSessions.
func needsProjectSessions(l store.Lease) bool {
	return takesProject(l.SlotType) && ProjectOf(l.Spec) != ""
}

// SupportsProjectSessions checks whether target capabilities report projectSessions=true.
func SupportsProjectSessions(capsBytes []byte) bool {
	return protocol.ProjectSessions(CapabilitiesOf(capsBytes))
}

// neededCapabilities is what l's target must report true: what its owner asked for (requires), and
// projectSessions when its spec names a project. The second is not stored in requires: it follows
// from the spec, and a lease from before the refusal may name no project.
func neededCapabilities(l store.Lease) []string {
	requires := RequiresOf(l.Spec)
	if !needsProjectSessions(l) {
		return requires
	}
	return append(append([]string(nil), requires...), protocol.CapabilityProjectSessions)
}

// requireProjectSessionsWhereKnown refuses (409) a lease with a project whose target is known and
// does not report projectSessions. A lease with no known target waits in the queue for one.
func (s *Service) requireProjectSessionsWhereKnown(ctx context.Context, q *store.Queries, st SlotType, specBytes []byte, ownerApp string, workKey, pinTargetID, placedOn *string) error {
	if !takesProject(st) || ProjectOf(specBytes) == "" {
		return nil
	}
	t, known := knownTarget(ctx, q, ownerApp, workKey, pinTargetID, placedOn)
	if !known || SupportsProjectSessions(t.Capabilities) {
		return nil
	}
	return syserr.Conflict(syserr.ProjectSessionsUnsupported,
		fmt.Sprintf("A lease with spec.project requires projectSessions, which target %s's runner does not support", t.Name))
}
