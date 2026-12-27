package targets

import (
	"context"
	"slices"
	"strings"
	"testing"

	"qits.wohlben.eu/qits-system-goservice/internal/apigen"
	"qits.wohlben.eu/qits-system-goservice/internal/store"
)

// allowedEvents is every event this service may send on qits-events, and why it is an outcome
// (qits-5566): something came out so, and another service or a person acts on it. qits-events keeps
// each one for days and passes it to every page and every waiting agent.
//
// Before you add a name: what only shows progress, a measurement or a setting is no event. A change
// of a lease is on the live stream already (live.go), and all else is read where it is shown.
var allowedEvents = map[string]string{
	NameTargetLeaseChanged: "What ran on a lease is over (EXITED, FAILED) or its lease is given back (ENDED): " +
		"its owner takes the result or starts again, and waits end on it.",
	NameTargetLoginChanged: "A target lost or got a sign-in, or its sign-ins have a new name: agents " +
		"are placed elsewhere, or there again.",
	NameTargetConnectionChanged: "A target went away, came back or began its upgrade: the desk is told of a " +
		"node that stays away, and not of one that upgrades.",
	NameTargetDeleted:            "A target is gone for good: whoever keeps something of it drops it.",
	NameTargetRenamed:            "A target has another name: whoever keeps the name takes the new one.",
	NameTargetOomKilled:          "The kernel killed processes on a target: the desk is told, as work was lost.",
	NameTargetMaintenanceStarted: "A target takes no new work until its maintenance ends: its absence is no outage.",
	NameTargetMaintenanceEnded:   "A target takes work again.",
}

// allowedLeaseStates are the states of a lease that are an outcome of it.
var allowedLeaseStates = []string{"EXITED", "FAILED", "ENDED"}

// keeps holds every name that can be sent (TestEveryNameDeclaresAKeep).
func TestWhatMayGoOnQitsEvents(t *testing.T) {
	for name := range keeps {
		if strings.TrimSpace(allowedEvents[name]) == "" {
			t.Errorf("%s can be sent, and allowedEvents does not say why it is an outcome: read there what is an event", name)
		}
	}
	for name := range allowedEvents {
		if _, ok := keeps[name]; !ok {
			t.Errorf("%s is allowed and is no event of this service", name)
		}
	}
}

func TestOnlyAnOutcomeOfALeaseIsSent(t *testing.T) {
	kills, limit, mb := int64(1), int64(1)<<30, int32(1024)
	for _, state := range []apigen.ListLeasesState{
		apigen.ListLeasesStateQueued, apigen.ListLeasesStateGranted, apigen.ListLeasesStateRunning, apigen.ListLeasesStateExited,
		apigen.ListLeasesStateFailed, apigen.ListLeasesStateEnding, apigen.ListLeasesStateEnded,
	} {
		o := &allocOutbox{}
		NewEvents(o, nil, nil).LeaseChanged(context.Background(), store.Lease{ID: "l", State: state.String(),
			OomKills: &kills, MemoryLimitBytes: &limit, ReleaseMemory: &mb}, nil)
		if sent := len(o.named(NameTargetLeaseChanged)) == 1; sent != slices.Contains(allowedLeaseStates, state.String()) {
			t.Errorf("a lease that is %s: sent %v", state, sent)
		}
	}
}
