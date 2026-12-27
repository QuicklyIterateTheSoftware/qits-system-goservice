package targets_test

import (
	"bufio"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"qits.wohlben.eu/qits-integrations-golib/live"
	"qits.wohlben.eu/qits-system-goservice/internal/protocol"
	"qits.wohlben.eu/qits-system-goservice/internal/targets"
)

type liveFrame struct {
	Kind string
	ID   string
	Gone bool
	Row  struct {
		OwnerApp, State  string
		ExitCode         *int
		Detail           *string
		OomKills         *int64
		OomScope         *string
		TargetID         *string
		ReleaseMemory    *int
		MemoryLimitBytes *int64
	}
}

// liveStream is an open stream of svc's leases in scope, read up to its ready.
type liveStream struct {
	t      *testing.T
	frames chan liveFrame
	state  []liveFrame
	within time.Duration // how long until waits
	close  func()
}

func openLive(t *testing.T, svc *targets.Service, scope targets.LeaseFilter) *liveStream {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := svc.ServeLiveLeases(w, r, scope, time.Time{}); err != nil {
			http.Error(w, err.Error(), http.StatusServiceUnavailable)
		}
	}))
	t.Cleanup(srv.Close)
	ctx, cancel := context.WithCancel(t.Context())
	t.Cleanup(cancel)
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, srv.URL, nil)
	res, err := http.DefaultClient.Do(req)
	if err != nil || res.StatusCode != http.StatusOK {
		t.Fatalf("the stream = %v, %v", res, err)
	}
	s := &liveStream{t: t, frames: make(chan liveFrame, 1000), within: 10 * time.Second, close: cancel}
	go func() {
		defer close(s.frames)
		defer res.Body.Close()
		lines := bufio.NewScanner(res.Body)
		lines.Buffer(nil, 1<<20)
		for lines.Scan() {
			if data, ok := strings.CutPrefix(lines.Text(), "data:"); ok {
				var f liveFrame
				_ = json.Unmarshal([]byte(data), &f)
				s.frames <- f
			}
		}
	}()
	for f := s.next(); f.Kind != "ready"; f = s.next() {
		s.state = append(s.state, f)
	}
	return s
}

func (s *liveStream) next() liveFrame {
	s.t.Helper()
	select {
	case f, open := <-s.frames:
		if !open {
			s.t.Fatal("the stream ended")
		}
		return f
	case <-time.After(10 * time.Second):
		s.t.Fatal("no frame came")
	}
	panic("unreachable")
}

// until reads to the first frame of lease id for which ok holds.
func (s *liveStream) until(id, what string, ok func(liveFrame) bool) liveFrame {
	s.t.Helper()
	deadline := time.After(s.within)
	for {
		select {
		case f, open := <-s.frames:
			if !open {
				s.t.Fatalf("the stream ended before %s", what)
			}
			if f.ID == id && ok(f) {
				return f
			}
		case <-deadline:
			s.t.Fatalf("never told: %s", what)
		}
	}
}

func inState(state string) func(liveFrame) bool {
	return func(f liveFrame) bool { return !f.Gone && f.Row.State == state }
}

func TestEachChangeOfALeaseIsToldLive(t *testing.T) {
	f := newOfflineFleet(t)
	f.svc.StartLive(t.Context())
	id := runningReleaseAt6000(f, "live")
	s := openLive(t, f.svc, targets.LeaseFilter{})
	if len(s.state) != 1 || s.state[0].ID != id || s.state[0].Row.State != "RUNNING" {
		t.Fatalf("the state = %+v, want the running lease", s.state)
	}
	s.within = 2 * time.Second // the look for other instances comes only every 5 s
	report := func(r protocol.LeaseReport) {
		r.LeaseID = id
		f.svc.OnInventory(f.ctx, f.lab, protocol.Inventory{Leases: []protocol.LeaseReport{r}})
	}

	mb := 3000
	if _, err := f.svc.ResizeLease(f.ctx, id, admitRelease, &mb); err != nil {
		t.Fatal(err)
	}
	s.until(id, "its new memory", func(f liveFrame) bool { return f.Row.ReleaseMemory != nil && *f.Row.ReleaseMemory == mb })
	generation, limit := f.leaseRow(id).MemoryGeneration, int64(mb)<<20
	report(protocol.LeaseReport{State: "RUNNING", MemoryLimitBytes: &limit, MemoryLimitGeneration: &generation})
	s.until(id, "the applied limit", func(f liveFrame) bool { return f.Row.MemoryLimitBytes != nil && *f.Row.MemoryLimitBytes == limit })
	kills, exit := int64(2), 137
	report(protocol.LeaseReport{State: "RUNNING", OomKills: &kills})
	s.until(id, "its OOM kills", func(f liveFrame) bool { return f.Row.OomKills != nil && *f.Row.OomKills == kills })
	report(protocol.LeaseReport{State: "EXITED", ExitCode: &exit, OomKills: &kills})
	if f := s.until(id, "its exit", inState("EXITED")); f.Row.ExitCode == nil || *f.Row.ExitCode != exit {
		t.Fatalf("the exit = %+v, want code %d", f.Row, exit)
	}
	if _, err := f.svc.EndLeaseByOwner(f.ctx, id, admitRelease, "done"); err != nil {
		t.Fatal(err)
	}
	report(protocol.LeaseReport{State: "GONE"})
	f.svc.OnInventory(f.ctx, f.lab, protocol.Inventory{})
	if last := s.until(id, "its end", inState("ENDED")); last.Row.ExitCode == nil || *last.Row.ExitCode != exit {
		t.Fatalf("the last state = %+v, want ENDED with code %d", last.Row, exit)
	}
	for timeout := time.After(time.Second); ; {
		select {
		case f := <-s.frames:
			if f.ID == id {
				t.Fatalf("after its end came %+v", f)
			}
		case <-timeout:
			return
		}
	}
}

func TestNothingIsReadWhenNobodyListens(t *testing.T) {
	f := newOfflineFleet(t)
	f.svc.StartLive(t.Context())
	id := runningReleaseAt6000(f, "quiet")
	f.svc.OnInventory(f.ctx, f.lab, protocol.Inventory{Leases: []protocol.LeaseReport{{LeaseID: id, State: "RUNNING"}}})
	time.Sleep(200 * time.Millisecond)
	if n := f.svc.LiveReads(); n != 0 {
		t.Fatalf("%d reads for nobody", n)
	}
	s := openLive(t, f.svc, targets.LeaseFilter{})
	f.svc.OnInventory(f.ctx, f.lab, protocol.Inventory{Leases: []protocol.LeaseReport{{LeaseID: id, State: "EXITED"}}})
	s.until(id, "its exit", inState("EXITED"))
	s.close()
	leaseEventually(t, "no more reads after the last listener left", func() bool {
		before := f.svc.LiveReads()
		f.svc.OnInventory(f.ctx, f.lab, protocol.Inventory{})
		time.Sleep(200 * time.Millisecond)
		return f.svc.LiveReads() == before
	})
}

// Two instances run during a deployment. What the other one writes is found by the look.
func TestWhatAnotherInstanceChangesIsToldToo(t *testing.T) {
	f := newOfflineFleet(t)
	f.svc.StartLive(t.Context())
	id := runningReleaseAt6000(f, "other")
	s := openLive(t, f.svc, targets.LeaseFilter{})
	exec := func(sql string) {
		t.Helper()
		if _, err := f.pool.Exec(f.ctx, sql, id); err != nil {
			t.Fatal(err)
		}
	}
	exec(`update lease set state = 'ENDED', exit_code = 3, ended_at = now() where id = $1`)
	if last := s.until(id, "its end", inState("ENDED")); last.Row.ExitCode == nil || *last.Row.ExitCode != 3 {
		t.Fatalf("the last state = %+v, want code 3", last.Row)
	}
	// One that this instance never saw: made and ended by the other between two looks.
	exec(`insert into lease (id, slot_type, owner_app, owner_ref, state, spec, requested_at, ended_at, release_memory)
		select '00000000-0000-4000-8000-00000000aaaa', slot_type, owner_app, 'short', 'ENDED', spec, now(), now(), 0 from lease where id = $1`)
	s.until("00000000-0000-4000-8000-00000000aaaa", "the short one's end", inState("ENDED"))
}

// The stream of one owner carries nothing of another, not at first, not as a change and not as an
// end. A lease that leaves the asked target is gone for that stream alone.
func TestALiveStreamKeepsToItsScope(t *testing.T) {
	f := newOfflineFleet(t)
	f.svc.StartLive(t.Context())
	id := runningReleaseAt6000(f, "scoped")
	release, other, lab, slot := admitRelease, "qits-workspaces-goservice", strings.ToUpper(f.lab), "WORKSPACE"
	own := openLive(t, f.svc, targets.LeaseFilter{OwnerApp: &release})
	foreign := openLive(t, f.svc, targets.LeaseFilter{OwnerApp: &other})
	foreignSlot := openLive(t, f.svc, targets.LeaseFilter{SlotType: &slot})
	onLab := openLive(t, f.svc, targets.LeaseFilter{TargetID: &lab})
	if len(own.state) != 1 || len(onLab.state) != 1 || len(foreign.state) != 0 || len(foreignSlot.state) != 0 {
		t.Fatalf("the states: own %d, on the target %d, another's %d, another slot %d", len(own.state), len(onLab.state), len(foreign.state), len(foreignSlot.state))
	}
	if _, err := f.pool.Exec(f.ctx, `update lease set target_id = null, state = 'QUEUED' where id = $1`, id); err != nil {
		t.Fatal(err)
	}
	onLab.until(id, "that it left the target", func(f liveFrame) bool { return f.Gone })
	own.until(id, "that it is queued", inState("QUEUED"))
	if _, err := f.svc.EndLeaseByOwner(f.ctx, id, release, ""); err != nil {
		t.Fatal(err)
	}
	own.until(id, "its end", inState("ENDED"))
	time.Sleep(300 * time.Millisecond)
	for name, s := range map[string]*liveStream{"another owner's": foreign, "another slot's": foreignSlot, "the target's": onLab} {
		if n := len(s.frames); n != 0 {
			t.Errorf("%s stream got %d frames, the first %+v", name, n, <-s.frames)
		}
	}
}

func TestLiveStreamsEndWithTheService(t *testing.T) {
	f := newOfflineFleet(t)
	refused := func() error {
		return f.svc.ServeLiveLeases(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/", nil), targets.LeaseFilter{}, time.Time{})
	}
	if err := refused(); err != live.ErrClosed {
		t.Fatalf("before the start = %v", err)
	}
	ctx, stop := context.WithCancel(t.Context())
	f.svc.StartLive(ctx)
	s := openLive(t, f.svc, targets.LeaseFilter{})
	stop()
	select {
	case _, open := <-s.frames:
		if open {
			t.Fatal("a frame instead of the end")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("the stream holds the shutdown up")
	}
	if err := refused(); err != live.ErrClosed {
		t.Fatalf("after the stop = %v", err)
	}
}
