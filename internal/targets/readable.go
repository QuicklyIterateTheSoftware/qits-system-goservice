package targets

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"qits.wohlben.eu/qits-system-golib/protocol"

	"qits.wohlben.eu/qits-system-goservice/internal/syserr"
)

// requireReadable refuses (400, naming the field) a lease whose spec or image build no runner can
// read (qits-4809): such an entry makes a runner refuse its target's whole estate, every other
// lease with it. The measure is the runners' own decoder, over the entry as EstateOf sends it.
func requireReadable(st SlotType, spec, imageBuild []byte) error {
	entry := map[string]any{"leaseId": "new", "slotType": st, "desired": "RUNNING", "specHash": "new",
		"spec": json.RawMessage(spec)}
	if len(imageBuild) > 0 {
		entry["imageBuild"] = json.RawMessage(imageBuild)
	}
	frame, err := json.Marshal(map[string]any{"type": protocol.TypeEstate, "leases": []any{entry}})
	if err == nil {
		_, err = protocol.Decode(frame)
	}
	if err == nil {
		return nil
	}
	why := err.Error()
	var refused *protocol.DecodeError
	if errors.As(err, &refused) {
		why = strings.TrimPrefix(why, fmt.Sprintf("malformed runner '%s' message: ", refused.Type))
	}
	return syserr.BadRequest("No runner can read this lease: " + why)
}
