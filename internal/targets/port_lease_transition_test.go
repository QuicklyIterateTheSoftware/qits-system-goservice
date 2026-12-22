package targets

import (
	"encoding/json"
	"slices"
	"testing"
	"time"

	"qits.wohlben.eu/qits-system-goservice/internal/protocol"
	"qits.wohlben.eu/qits-system-goservice/internal/store"
)

// The inventory transitions of one lease, ported from the retired Java LeasesTransitionTest.

var leaseT0 = time.Date(2026, 10, 27, 20, 0, 0, 0, time.UTC)

func leaseRow(state string, detail *string) store.Lease {
	return store.Lease{ID: "00000000-0000-4000-8000-000000000001", State: state, Detail: detail}
}

func leaseStarting(detail *string) *protocol.LeaseReport {
	return &protocol.LeaseReport{LeaseID: "x", State: "STARTING", Detail: detail}
}

func leaseP[T any](v T) *T { return &v }

func TestLeaseTransitionStarting(t *testing.T) {
	pulling := "pulling registry.x/qits/workspace:2026.1027.144757 since 2026-10-27T19:55:49Z"

	// grantedStartingWithADetailMovesAndKeepsTheState
	l := leaseRow("GRANTED", nil)
	if !transitionLease(&l, leaseStarting(&pulling), leaseT0) || l.State != "GRANTED" || *l.Detail != pulling {
		t.Fatalf("granted + starting with a detail = %s %v", l.State, l.Detail)
	}
	// grantedStartingWithTheSameDetailAgainDoesNotMove
	if transitionLease(&l, leaseStarting(leaseP(pulling)), leaseT0) {
		t.Fatal("the same detail again moved")
	}
	// runningStartingDoesNotMoveOrTouchDetail
	run := leaseRow("RUNNING", nil)
	if transitionLease(&run, leaseStarting(leaseP("its container is made and not started yet")), leaseT0) || run.Detail != nil {
		t.Fatal("STARTING on RUNNING moved")
	}
	// qits-4735: a RUNNING lease says that its image is pulled, until its container runs again
	if !transitionLease(&run, leaseStarting(&pulling), leaseT0) || run.State != "RUNNING" || *run.Detail != pulling {
		t.Fatalf("running + pulling = %s %v", run.State, run.Detail)
	}
	if transitionLease(&run, leaseStarting(leaseP(pulling)), leaseT0) {
		t.Fatal("the same pull again moved")
	}
	if !transitionLease(&run, &protocol.LeaseReport{State: "RUNNING"}, leaseT0) || run.State != "RUNNING" || run.Detail != nil || run.StartedAt != nil {
		t.Fatalf("pulled + running = %s %v %v", run.State, run.Detail, run.StartedAt)
	}
	grow := "waits to grow to 320 MB of release memory: target x is busy"
	grows := leaseRow("RUNNING", &grow)
	if transitionLease(&grows, leaseStarting(&pulling), leaseT0) || transitionLease(&grows, &protocol.LeaseReport{State: "RUNNING"}, leaseT0) || *grows.Detail != grow {
		t.Fatalf("a growth that waits = %v", grows.Detail)
	}
	// grantedStartingThenRunningClearsTheDetail
	if !transitionLease(&l, &protocol.LeaseReport{State: "running"}, leaseT0) || l.State != "RUNNING" || l.Detail != nil || !l.StartedAt.Equal(leaseT0) {
		t.Fatalf("granted + running = %s %v", l.State, l.Detail)
	}
	if transitionLease(&l, &protocol.LeaseReport{State: "RUNNING"}, leaseT0) {
		t.Fatal("RUNNING on RUNNING moved")
	}
	// grantedStartingWithABlankDetailIsTreatedAsNull
	blank := leaseRow("GRANTED", nil)
	if transitionLease(&blank, leaseStarting(leaseP("   ")), leaseT0) || blank.Detail != nil {
		t.Fatal("a blank detail moved")
	}
	// grantedStartingWithNoDetailClearsAPreviousOne
	prev := leaseRow("GRANTED", leaseP("pulling the image"))
	if !transitionLease(&prev, leaseStarting(nil), leaseT0) || prev.State != "GRANTED" || prev.Detail != nil {
		t.Fatalf("no detail = %s %v", prev.State, prev.Detail)
	}
}

func TestLeaseTransitionToItsEnd(t *testing.T) {
	cases := []struct {
		name       string
		from       string
		rep        *protocol.LeaseReport
		moved      bool
		to         string
		wantDetail *string
	}{
		{"an ENDING lease no longer reported", "ENDING", nil, true, "ENDED", nil},
		{"a RUNNING lease no longer reported", "RUNNING", nil, false, "RUNNING", nil},
		{"an ENDING lease reported ended", "ENDING", &protocol.LeaseReport{State: "ENDED"}, true, "ENDED", nil},
		{"an ENDING lease still running", "ENDING", &protocol.LeaseReport{State: "RUNNING"}, false, "ENDING", nil},
		{"exited", "RUNNING", &protocol.LeaseReport{State: "EXITED", ExitCode: leaseP(3), Detail: leaseP("boom"), Digest: leaseP("sha256:abc")}, true, "EXITED", leaseP("boom")},
		{"failed with a detail", "GRANTED", &protocol.LeaseReport{State: "FAILED", Detail: leaseP("no image")}, true, "FAILED", leaseP("no image")},
		{"failed without one", "GRANTED", &protocol.LeaseReport{State: "FAILED"}, true, "FAILED", leaseP("the runner could not start it")},
		{"removed with a detail", "RUNNING", &protocol.LeaseReport{State: "ENDED", Detail: leaseP("gone")}, true, "EXITED", leaseP("gone")},
		{"removed without one", "RUNNING", &protocol.LeaseReport{State: "ENDED"}, true, "EXITED", leaseP("the runner removed its container")},
		{"an unknown state", "RUNNING", &protocol.LeaseReport{State: "PAUSED"}, false, "RUNNING", nil},
		{"a report on a queued lease", "QUEUED", &protocol.LeaseReport{State: "RUNNING"}, false, "QUEUED", nil},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			l := leaseRow(c.from, nil)
			if got := transitionLease(&l, c.rep, leaseT0); got != c.moved || l.State != c.to {
				t.Fatalf("moved %v to %s, want %v to %s", got, l.State, c.moved, c.to)
			}
			if (c.wantDetail == nil) != (l.Detail == nil) || (c.wantDetail != nil && *c.wantDetail != *l.Detail) {
				t.Fatalf("detail = %v, want %v", l.Detail, c.wantDetail)
			}
			if c.moved && (l.EndedAt == nil || !l.EndedAt.Equal(leaseT0)) {
				t.Fatalf("ended at = %v", l.EndedAt)
			}
		})
	}
	l := leaseRow("RUNNING", nil)
	transitionLease(&l, &protocol.LeaseReport{State: "EXITED", ExitCode: leaseP(0), Digest: leaseP(" ")}, leaseT0)
	if l.Digest != nil || *l.ExitCode != 0 {
		t.Fatalf("a blank digest was recorded: %v", l.Digest)
	}
	l = leaseRow("RUNNING", nil)
	transitionLease(&l, &protocol.LeaseReport{State: "EXITED", Digest: leaseP("sha256:abc")}, leaseT0)
	if l.Digest == nil || *l.Digest != "sha256:abc" {
		t.Fatalf("digest = %v", l.Digest)
	}
}

func leaseMemory(state string, kills, events, peak *int64, killed *bool) *protocol.LeaseReport {
	return &protocol.LeaseReport{State: state, OomKills: kills, OomEvents: events, MemoryPeakBytes: peak, OomKilled: killed}
}

func TestLeaseMemoryFacts(t *testing.T) {
	// theMemoryFactsAreStoredAndOnlyAKillCounts
	l := leaseRow("RUNNING", nil)
	if applyLeaseMemory(&l, leaseMemory("RUNNING", leaseP(int64(0)), leaseP(int64(0)), leaseP(int64(512)), nil)) {
		t.Fatal("no kill counted as one")
	}
	if *l.OomKills != 0 || *l.OomEvents != 0 || *l.MemoryPeakBytes != 512 || l.OomKilled != nil {
		t.Fatalf("stored = %v %v %v %v", l.OomKills, l.OomEvents, l.MemoryPeakBytes, l.OomKilled)
	}
	// thePeakAndTheCountersNeverMoveDown
	l = leaseRow("RUNNING", nil)
	l.OomKills, l.OomEvents, l.MemoryPeakBytes = leaseP(int64(3)), leaseP(int64(2)), leaseP(int64(4096))
	if applyLeaseMemory(&l, leaseMemory("RUNNING", leaseP(int64(1)), leaseP(int64(0)), leaseP(int64(1024)), nil)) ||
		*l.OomKills != 3 || *l.OomEvents != 2 || *l.MemoryPeakBytes != 4096 {
		t.Fatalf("moved down to %v %v %v", *l.OomKills, *l.OomEvents, *l.MemoryPeakBytes)
	}
	// aReportWithoutTheFactsLeavesThemAsTheyWere
	l.OomKilled = leaseP(true)
	if applyLeaseMemory(&l, &protocol.LeaseReport{State: "RUNNING"}) || applyLeaseMemory(&l, nil) || *l.OomKills != 3 || !*l.OomKilled {
		t.Fatal("a report without facts changed them")
	}
	// aRiseOfTheKillsCountsAFirstOneAboveZeroIncluded
	l = leaseRow("RUNNING", nil)
	if !applyLeaseMemory(&l, leaseMemory("RUNNING", leaseP(int64(1)), leaseP(int64(0)), nil, nil)) ||
		!applyLeaseMemory(&l, leaseMemory("RUNNING", leaseP(int64(2)), leaseP(int64(1)), nil, nil)) ||
		applyLeaseMemory(&l, leaseMemory("RUNNING", leaseP(int64(2)), leaseP(int64(1)), nil, nil)) || *l.OomKills != 2 {
		t.Fatalf("kills = %v", *l.OomKills)
	}
	// anExitedOomKilledReportWithNoCgroupSampleStillCreditsOneKill / aSecondIdenticalOomKilledReport...
	l = leaseRow("RUNNING", nil)
	if !applyLeaseMemory(&l, leaseMemory("EXITED", leaseP(int64(0)), leaseP(int64(0)), nil, leaseP(true))) || *l.OomKills != 1 {
		t.Fatalf("docker's OOMKilled was not credited: %v", l.OomKills)
	}
	// ... and, with no oom event of the lease's own, it reads NODE (qits-4298 regression: the Go
	// port called it LEASE, though docker sets OOMKilled for a node or kernel kill too).
	if scope := OomScope(l); scope == nil || *scope != "NODE" {
		t.Fatalf("docker's OOMKilled with no lease oom event reads %v, want NODE", scope)
	}
	if applyLeaseMemory(&l, leaseMemory("EXITED", leaseP(int64(0)), leaseP(int64(0)), nil, leaseP(true))) || *l.OomKills != 1 {
		t.Fatal("the same OOMKilled was credited twice")
	}
	// anExitedOomKilledReportWithALeaseLimitHitIsCreditedAsALeaseKill
	l = leaseRow("RUNNING", nil)
	if !applyLeaseMemory(&l, leaseMemory("EXITED", leaseP(int64(0)), leaseP(int64(1)), nil, leaseP(true))) || *OomScope(l) != "LEASE" {
		t.Fatalf("a lease-limit kill = %v", OomScope(l))
	}
	// anOomKilledReportNeverLowersAStoredCountAboveOne
	l = leaseRow("RUNNING", nil)
	l.OomKills = leaseP(int64(3))
	if applyLeaseMemory(&l, leaseMemory("EXITED", leaseP(int64(0)), leaseP(int64(0)), nil, leaseP(true))) || *l.OomKills != 3 {
		t.Fatalf("kills = %v", *l.OomKills)
	}
	// oomKilledFalseOrNullNeverCreditsAKillOnItsOwn
	zero := leaseRow("RUNNING", nil)
	if applyLeaseMemory(&zero, leaseMemory("EXITED", leaseP(int64(0)), leaseP(int64(0)), nil, leaseP(false))) || *zero.OomKills != 0 {
		t.Fatal("OOMKilled false credited a kill")
	}
	untouched := leaseRow("RUNNING", nil)
	if applyLeaseMemory(&untouched, leaseMemory("EXITED", nil, nil, nil, nil)) || untouched.OomKills != nil {
		t.Fatal("an empty report credited a kill")
	}
	// anExitCarriesItsLastSampleAndOomKilled
	l = leaseRow("RUNNING", nil)
	exited := &protocol.LeaseReport{State: "EXITED", ExitCode: leaseP(137), OomKills: leaseP(int64(1)), OomEvents: leaseP(int64(1)), MemoryPeakBytes: leaseP(int64(2048)), OomKilled: leaseP(true)}
	if !applyLeaseMemory(&l, exited) || !transitionLease(&l, exited, leaseT0) || l.State != "EXITED" || !*l.OomKilled || *OomScope(l) != "LEASE" {
		t.Fatalf("exit = %s %v", l.State, OomScope(l))
	}
	// theOomScopeIsLeaseOnItsOwnLimitAndNodeOtherwise
	scope := func(kills, events *int64) *string {
		return OomScope(store.Lease{OomKills: kills, OomEvents: events})
	}
	if scope(nil, nil) != nil || scope(leaseP(int64(0)), leaseP(int64(3))) != nil ||
		*scope(leaseP(int64(1)), leaseP(int64(1))) != "LEASE" || *scope(leaseP(int64(1)), leaseP(int64(0))) != "NODE" || *scope(leaseP(int64(2)), nil) != "NODE" {
		t.Fatal("oom scope")
	}
	if highestInt64(nil, nil) != nil || *highestInt64(leaseP(int64(2)), leaseP(int64(1))) != 2 || *highestInt64(nil, leaseP(int64(1))) != 1 {
		t.Fatal("highestInt64")
	}
}

func TestLeaseResolversAndLimits(t *testing.T) {
	// aRunningReportOnARunningLeaseStoresItsResolversWithoutMovingIt
	l := leaseRow("RUNNING", leaseP("kept"))
	rep := &protocol.LeaseReport{State: "RUNNING", Resolvers: []string{"1.1.1.1", "8.8.8.8"}, HasResolvers: true, ResolversStale: leaseP(true)}
	if transitionLease(&l, rep, leaseT0) {
		t.Fatal("RUNNING on RUNNING moved")
	}
	applyLeaseResolvers(&l, rep)
	var got []string
	_ = json.Unmarshal(l.Resolvers, &got)
	if !slices.Equal(got, []string{"1.1.1.1", "8.8.8.8"}) || !l.ResolversStale || *l.Detail != "kept" {
		t.Fatalf("resolvers = %v stale %v", got, l.ResolversStale)
	}
	// aReportWithoutResolversLeavesTheStoredOnesAndEmptyMeansTheNodesOwn
	applyLeaseResolvers(&l, &protocol.LeaseReport{State: "RUNNING"})
	applyLeaseResolvers(&l, nil)
	if string(l.Resolvers) != `["1.1.1.1","8.8.8.8"]` || !l.ResolversStale {
		t.Fatalf("a report without resolvers changed them: %s", l.Resolvers)
	}
	applyLeaseResolvers(&l, &protocol.LeaseReport{State: "RUNNING", Resolvers: []string{}, HasResolvers: true, ResolversStale: leaseP(false)})
	if v := LeaseToView(l); len(v.Resolvers) != 0 || v.ResolversStale {
		t.Fatalf("empty resolvers = %v %v", v.Resolvers, v.ResolversStale)
	}
	// storedResolversThatAreNotAnArrayReadAsNone
	l.Resolvers = []byte(`{}`)
	if v := LeaseToView(l); len(v.Resolvers) != 0 {
		t.Fatalf("an object read as %v", v.Resolvers)
	}

	// The applied memory limit and its generation (qits-3983).
	applyLeaseMemoryLimit(&l, &protocol.LeaseReport{State: "RUNNING"})
	if l.MemoryLimitBytes != nil {
		t.Fatal("a report without a limit set one")
	}
	applyLeaseMemoryLimit(&l, &protocol.LeaseReport{State: "RUNNING", MemoryLimitBytes: leaseP(int64(1 << 30)), MemoryLimitGeneration: leaseP(int64(4))})
	if *l.MemoryLimitBytes != 1<<30 || *l.MemoryLimitGeneration != 4 {
		t.Fatalf("limit = %v gen %v", l.MemoryLimitBytes, l.MemoryLimitGeneration)
	}
}

func TestLeaseTargetSettingsHelpers(t *testing.T) {
	if int32PtrEq(nil, leaseP(int32(1))) || !int32PtrEq(nil, nil) || !int32PtrEq(leaseP(int32(2)), leaseP(int32(2))) || int32PtrEq(leaseP(int32(1)), leaseP(int32(2))) {
		t.Fatal("int32PtrEq")
	}
	if int64PtrEq(leaseP(int64(1)), nil) || !int64PtrEq(nil, nil) {
		t.Fatal("int64PtrEq")
	}
	if floatMoved(nil, nil, 1) || !floatMoved(nil, leaseP(1.0), 1) || floatMoved(leaseP(1.0), leaseP(1.5), 1) || !floatMoved(leaseP(1.0), leaseP(2.0), 1) {
		t.Fatal("floatMoved")
	}
	if int64Moved(nil, nil, 1) || !int64Moved(leaseP(int64(1)), nil, 1) || !int64Moved(leaseP(int64(5)), leaseP(int64(1)), 2) {
		t.Fatal("int64Moved")
	}
	if HostCleanupOf(store.Target{HostCleanup: "NODE"}) != "NODE" || HostCleanupOf(store.Target{}) != "OWN" {
		t.Fatal("HostCleanupOf")
	}
	if ws, dk := reservationsOrZero(nil); ws != 0 || dk != 0 {
		t.Fatal("reservationsOrZero(nil)")
	}
	if err := validateInstallSlots(nil, 3); err != nil {
		t.Fatalf("no slots: %v", err)
	}
}
