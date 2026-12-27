package targets_test

import (
	"slices"
	"testing"
	"time"

	"qits.wohlben.eu/qits-system-goservice/internal/protocol"
	"qits.wohlben.eu/qits-system-goservice/internal/targets"
)

// leaseStates are the states of the TargetLeaseChanged published for leaseID, in order.
func (o *recordingOutbox) leaseStates(leaseID string) []string {
	o.mu.Lock()
	defer o.mu.Unlock()
	var out []string
	for _, e := range o.events {
		if e.name == "TargetLeaseChanged" && e.payload["leaseId"] == leaseID {
			state, _ := e.payload["state"].(string)
			out = append(out, state)
		}
	}
	return out
}

// qits-events hears only how a lease came out. The live stream tells each state before it, each OOM
// kill and each applied limit, on which qits-release and qits-workspaces go on (qits-5566).
func TestOnlyTheOutcomeOfALeaseIsAnEventAndTheLiveStreamTellsAll(t *testing.T) {
	for _, c := range []struct {
		name string
		// out brings the running lease to its first outcome.
		out  func(f *offlineFleet, s *liveStream, id string)
		want []string
	}{
		{"exited", func(f *offlineFleet, s *liveStream, id string) { f.report(id, protocol.LeaseReport{State: "EXITED"}) }, []string{"EXITED", "ENDED"}},
		{"failed", func(f *offlineFleet, s *liveStream, id string) { f.report(id, protocol.LeaseReport{State: "FAILED"}) }, []string{"FAILED", "ENDED"}},
		{"ended by its owner", func(f *offlineFleet, s *liveStream, id string) {
			f.end(id)
			s.until(id, "its ending", inState("ENDING"))
			f.report("", protocol.LeaseReport{}) // its container is gone
		}, []string{"ENDED"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			f := newOfflineFleet(t)
			id := f.lease("RELEASE", admitRelease, "life", nil, nil, nil, "QUEUED")
			f.svc.StartLive(t.Context())
			s := openLive(t, f.svc, targets.LeaseFilter{})
			if len(s.state) != 1 || s.state[0].Row.State != "QUEUED" {
				t.Fatalf("the state = %+v, want the queued lease", s.state)
			}
			s.within = 2 * time.Second // the look for other instances comes only every 5 s

			f.allocPass()
			granted := s.until(id, "its grant", inState("GRANTED"))
			if granted.Row.TargetID == nil {
				t.Fatal("the grant names no target")
			}
			f.lab = *granted.Row.TargetID
			f.report(id, protocol.LeaseReport{State: "RUNNING"})
			s.until(id, "its start", inState("RUNNING"))

			f.resize(id, 3000)
			f.allocPass()
			limit, generation := int64(3000)<<20, f.leaseRow(id).MemoryGeneration
			f.report(id, protocol.LeaseReport{State: "RUNNING", MemoryLimitBytes: &limit, MemoryLimitGeneration: &generation})
			s.until(id, "the applied limit", func(f liveFrame) bool {
				return f.Row.State == "RUNNING" && f.Row.ReleaseMemory != nil && *f.Row.ReleaseMemory == 3000 &&
					f.Row.MemoryLimitBytes != nil && *f.Row.MemoryLimitBytes == limit
			})
			for _, kills := range []int64{1, 3} {
				f.report(id, protocol.LeaseReport{State: "RUNNING", OomKills: &kills, OomEvents: &kills})
				s.until(id, "its OOM kills", func(f liveFrame) bool {
					return f.Row.State == "RUNNING" && f.Row.OomKills != nil && *f.Row.OomKills == kills &&
						f.Row.OomScope != nil && *f.Row.OomScope == "LEASE"
				})
			}
			if got := f.outbox.leaseStates(id); len(got) != 0 {
				t.Fatalf("a lease that did not end yet sent %v", got)
			}

			c.out(f, s, id)
			if c.want[0] != "ENDED" {
				s.until(id, "its outcome", inState(c.want[0]))
				f.end(id)
			}
			s.until(id, "its end", inState("ENDED"))
			f.end(id) // ending it again changes nothing
			if got := f.outbox.leaseStates(id); !slices.Equal(got, c.want) {
				t.Fatalf("the events tell %v, want %v", got, c.want)
			}
		})
	}
}

// report is an inventory of lab that holds leaseID alone, or nothing without one.
func (f *offlineFleet) report(leaseID string, r protocol.LeaseReport) {
	f.t.Helper()
	var inv protocol.Inventory
	if leaseID != "" {
		r.LeaseID = leaseID
		inv.Leases = []protocol.LeaseReport{r}
	}
	f.svc.OnInventory(f.ctx, f.lab, inv)
}

func (f *offlineFleet) end(leaseID string) {
	f.t.Helper()
	if _, err := f.svc.EndLeaseByOwner(f.ctx, leaseID, admitRelease, "done"); err != nil {
		f.t.Fatalf("end: %v", err)
	}
}
