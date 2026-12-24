package targets

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"qits.wohlben.eu/qits-system-goservice/internal/apigen"
	"qits.wohlben.eu/qits-system-goservice/internal/peers"
	"qits.wohlben.eu/qits-system-goservice/internal/store"
)

// The domain events qits-system publishes (targets/events/*.java): each carries what its Java
// record carried, publishing never fails its caller, and a failed publish is logged.

type allocEvent struct {
	name    string
	payload map[string]any
}

type allocOutbox struct {
	mu     sync.Mutex
	events []allocEvent
	fail   error
}

func (o *allocOutbox) Publish(_ context.Context, name string, payload any) error {
	if o.fail != nil {
		return o.fail
	}
	raw, _ := json.Marshal(payload)
	var m map[string]any
	_ = json.Unmarshal(raw, &m)
	o.mu.Lock()
	o.events = append(o.events, allocEvent{name: name, payload: m})
	o.mu.Unlock()
	return nil
}

func (o *allocOutbox) named(name string) []map[string]any {
	o.mu.Lock()
	defer o.mu.Unlock()
	var out []map[string]any
	for _, e := range o.events {
		if e.name == name {
			out = append(out, e.payload)
		}
	}
	return out
}

func allocLogged() (*slog.Logger, *bytes.Buffer) {
	var buf bytes.Buffer
	return slog.New(slog.NewTextHandler(&buf, nil)), &buf
}

func allocStrp(s string) *string { return &s }

// allocProjects is a projects client whose GET /projects lists the given id -> slug pairs.
func allocProjects(t *testing.T, slugs map[string]string) *peers.ProjectsClient {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var entries []map[string]any
		for id, slug := range slugs {
			entries = append(entries, map[string]any{"project": map[string]any{"id": id, "slug": slug}})
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"entries": entries})
	}))
	t.Cleanup(srv.Close)
	return peers.NewProjectsClient(srv.URL, nil, srv.Client(), slog.Default())
}

func TestAllocANilOrUnwiredEventsPublishNothing(t *testing.T) {
	ctx := context.Background()
	var nilEvents *Events
	nilEvents.SetOutbox(&allocOutbox{})
	nilEvents.LeaseChanged(ctx, store.Lease{}, nil)
	nilEvents.LoginChanged(ctx, store.Target{})
	nilEvents.ConnectionChanged(ctx, "t", "n", true, apigen.TargetConnectionStateConnected, nil, nil)
	nilEvents.TargetDeleted(ctx, "t", "n")
	nilEvents.OomKilled(ctx, store.Target{}, 1, nil, nil)
	nilEvents.ExecChanged(ctx, store.Lease{}, store.LeaseExec{})
	nilEvents.UsageChanged(ctx, "t", "n", nil, nil, nil, nil, nil, nil, time.Time{})
	nilEvents.MaintenanceStarted(ctx, "t", "n", MaintenanceStatus{})
	nilEvents.MaintenanceEnded(ctx, "t", "n", nil, time.Time{}, "")

	unwired := NewEvents(nil, nil, nil)
	unwired.LeaseChanged(ctx, store.Lease{ID: "l"}, nil)
	unwired.OomKilled(ctx, store.Target{}, 1, nil, nil)
	if (EventstreamOutbox{}).Publish(ctx, "X", nil) != nil {
		t.Fatal("an outbox without a bus publishes nothing and does not fail")
	}

	o := &allocOutbox{}
	e := NewEvents(nil, nil, slog.Default())
	e.SetOutbox(o)
	e.OomKilled(ctx, store.Target{ID: "t"}, 0, nil, nil)
	if len(o.events) != 0 {
		t.Fatal("no delta, no TargetOomKilled")
	}
}

func TestAllocEveryEventCarriesWhatItsJavaRecordCarried(t *testing.T) {
	ctx := context.Background()
	o := &allocOutbox{}
	projects := allocProjects(t, map[string]string{"p-1": "qits"})
	e := NewEvents(o, projects, slog.Default())
	checked := time.Date(2026, 12, 17, 8, 0, 0, 0, time.UTC)

	e.LoginChanged(ctx, store.Target{ID: "t1", Name: "lab", LoginCheckedAt: &checked, LoginClaude: allocStrp("PRESENT")})
	e.LoginChanged(ctx, store.Target{ID: "t2", Name: "box"})
	logins := o.named("TargetLoginChanged")
	if len(logins) != 2 || logins[0]["claude"] != "PRESENT" || logins[0]["kimi"] != "UNKNOWN" || logins[0]["checkedAt"] != "2026-12-17T08:00:00Z" {
		t.Fatalf("login %v", logins)
	}
	if logins[1]["claude"] != "UNKNOWN" || logins[1]["checkedAt"] != nil {
		t.Fatalf("an unchecked login %v", logins[1])
	}

	e.ConnectionChanged(ctx, "t1", "lab", false, apigen.TargetConnectionStateUpgrading, allocStrp("2026.2"), allocStrp("2026.1"))
	if c := o.named("TargetConnectionChanged"); len(c) != 1 || c[0]["connectionState"] != apigen.TargetConnectionStateUpgrading.String() || c[0]["upgradingTo"] != "2026.2" || c[0]["connected"] != false {
		t.Fatalf("connection %v", c)
	}

	e.TargetDeleted(ctx, "t1", "lab")
	if d := o.named("TargetDeleted"); len(d) != 1 || d[0]["targetName"] != "lab" {
		t.Fatalf("deleted %v", d)
	}

	kills := int64(3)
	e.OomKilled(ctx, store.Target{ID: "t1", Name: "lab", NodeOomKills: &kills}, 2, []string{"p-1", "p-unknown"}, nil)
	oom := o.named("TargetOomKilled")
	if len(oom) != 1 || oom[0]["delta"] != float64(2) || oom[0]["nodeOomKills"] != float64(3) {
		t.Fatalf("oom %v", oom)
	}
	if p := oom[0]["projectIds"].([]any); len(p) != 2 || p[0] != "qits" || p[1] != "p-unknown" {
		t.Fatalf("projects resolved to slugs where known: %v", p)
	}
	if l := oom[0]["leaseIds"].([]any); len(l) != 0 {
		t.Fatalf("lease ids default to empty: %v", l)
	}

	wk := "rel-qits-rr-1"
	exit := int32(1)
	e.ExecChanged(ctx, store.Lease{ID: "l1", OwnerApp: "qits-release", OwnerRef: "r", WorkKey: &wk}, store.LeaseExec{ID: "x1", State: "FAILED", ExitCode: &exit})
	own := "own-key"
	e.ExecChanged(ctx, store.Lease{ID: "l1", WorkKey: &wk}, store.LeaseExec{ID: "x2", WorkKey: &own, State: "RUNNING"})
	ex := o.named("TargetExecChanged")
	if len(ex) != 2 || ex[0]["workKey"] != wk || ex[0]["exitCode"] != float64(1) || ex[1]["workKey"] != own {
		t.Fatalf("exec %v", ex)
	}

	busy, cores := 12.5, 8
	used, total := int64(1), int64(2)
	e.UsageChanged(ctx, "t1", "lab", &busy, &cores, &used, &total, nil, nil, checked)
	if u := o.named("TargetUsageChanged"); len(u) != 1 || u[0]["cpuBusyPercent"] != 12.5 || u[0]["diskUsedBytes"] != nil {
		t.Fatalf("usage %v", u)
	}

	until := checked.Add(time.Hour)
	e.MaintenanceStarted(ctx, "t1", "lab", MaintenanceStatus{Active: true, Kind: apigen.TargetMaintenanceKindAdHoc, Reason: "kernel", StartedAt: &checked, Until: &until, StartedBy: "ops", Leases: apigen.TargetMaintenanceLeasesDrain.String()})
	ms := o.named("TargetMaintenanceStarted")
	if len(ms) != 1 || ms[0]["kind"] != "AD_HOC" || ms[0]["reason"] != "kernel" || ms[0]["until"] != "2026-12-17T09:00:00Z" || ms[0]["scheduleId"] != nil {
		t.Fatalf("maintenance started %v", ms)
	}
	e.MaintenanceEnded(ctx, "t1", "lab", &checked, until, "")
	me := o.named("TargetMaintenanceEnded")
	if len(me) != 1 || me[0]["endedBy"] != nil || me[0]["startedAt"] != "2026-12-17T08:00:00Z" {
		t.Fatalf("maintenance ended %v", me)
	}
}

func TestAllocALeaseChangePublishesItsProjectAndOomScope(t *testing.T) {
	ctx := context.Background()
	o := &allocOutbox{}
	e := NewEvents(o, allocProjects(t, map[string]string{"p-1": "qits"}), slog.Default())
	one, zero := int64(1), int64(0)
	yes := true
	cases := []struct {
		lease   store.Lease
		project any
		scope   any
	}{
		{store.Lease{ID: "a", ProjectID: allocStrp("p-1"), State: "RUNNING", OomKills: &one, OomEvents: &one}, "qits", "LEASE"},
		{store.Lease{ID: "b", ProjectID: allocStrp("p-gone"), State: "RUNNING", OomKills: &one, OomKilled: &yes}, nil, "NODE"}, // docker's flag alone, no own oom events: NODE
		{store.Lease{ID: "c", SlotType: "WORKSPACE", OwnerApp: "qits-projects", OwnerRef: "qits", State: "RUNNING", OomKills: &one}, nil, "NODE"},
		{store.Lease{ID: "d", SlotType: "WORKSPACE", OwnerApp: "qits-workspaces", OwnerRef: "x", State: "RUNNING", OomKills: &zero}, nil, nil},
	}
	for _, c := range cases {
		e.LeaseChanged(ctx, c.lease, allocStrp("lab"))
	}
	got := o.named("TargetLeaseChanged")
	if len(got) != len(cases) {
		t.Fatalf("published %d", len(got))
	}
	for i, c := range cases {
		if got[i]["projectId"] != c.project || got[i]["oomScope"] != c.scope || got[i]["targetName"] != "lab" {
			t.Errorf("%s: %v", c.lease.ID, got[i])
		}
	}
}

func TestAllocALeaseViewIsPublishedOnceAndAFailedPublishIsRetried(t *testing.T) {
	ctx := context.Background()
	log, buf := allocLogged()
	o := &allocOutbox{fail: errors.New("bus down")}
	e := NewEvents(o, nil, log)
	l := store.Lease{ID: "l1", State: "RUNNING"}
	e.LeaseChanged(ctx, l, nil)
	if !strings.Contains(buf.String(), "failed to publish TargetLeaseChanged") {
		t.Fatalf("a failed publish is logged: %s", buf.String())
	}
	o.fail = nil
	e.LeaseChanged(ctx, l, nil)
	e.LeaseChanged(ctx, l, nil)
	if n := len(o.named("TargetLeaseChanged")); n != 1 {
		t.Fatalf("the failed view is published again, once: %d", n)
	}
	// An end state is forgotten after its publish, so the same end is published again.
	l.State = "ENDED"
	e.LeaseChanged(ctx, l, nil)
	e.LeaseChanged(ctx, l, nil)
	if n := len(o.named("TargetLeaseChanged")); n != 3 {
		t.Fatalf("an ended lease is not remembered: %d", n)
	}
	// Past the bound the record starts again empty.
	e.leaseMu.Lock()
	e.leaseSent = nil
	e.leaseMu.Unlock()
	l.State = "RUNNING"
	e.LeaseChanged(ctx, l, nil)
	e.leaseMu.Lock()
	for i := 0; i < leaseSentLimit; i++ {
		e.leaseSent[string(rune(i))+"-x"] = "v"
	}
	e.leaseMu.Unlock()
	e.LeaseChanged(ctx, l, nil)
	if n := len(o.named("TargetLeaseChanged")); n != 5 {
		t.Fatalf("a full record starts again: %d", n)
	}
}

func TestAllocAFailedPublishOfEveryOtherEventIsLoggedNotRaised(t *testing.T) {
	ctx := context.Background()
	log, buf := allocLogged()
	e := NewEvents(&allocOutbox{fail: errors.New("bus down")}, nil, log)
	e.LoginChanged(ctx, store.Target{ID: "t"})
	e.ConnectionChanged(ctx, "t", "n", true, apigen.TargetConnectionStateConnected, nil, nil)
	e.TargetDeleted(ctx, "t", "n")
	e.OomKilled(ctx, store.Target{ID: "t"}, 1, nil, []string{"l"})
	e.ExecChanged(ctx, store.Lease{}, store.LeaseExec{ID: "x"})
	e.UsageChanged(ctx, "t", "n", nil, nil, nil, nil, nil, nil, time.Now())
	e.MaintenanceStarted(ctx, "t", "n", MaintenanceStatus{})
	e.MaintenanceEnded(ctx, "t", "n", nil, time.Now(), "ops")
	for _, name := range []string{"TargetLoginChanged", "TargetConnectionChanged", "TargetDeleted", "TargetOomKilled", "TargetExecChanged", "TargetUsageChanged", "TargetMaintenanceStarted", "TargetMaintenanceEnded"} {
		if !strings.Contains(buf.String(), "failed to publish "+name) {
			t.Errorf("%s: not logged", name)
		}
	}
}
