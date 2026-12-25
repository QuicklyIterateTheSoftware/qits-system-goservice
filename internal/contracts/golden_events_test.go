package contracts_test

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"sync"
	"testing"
	"time"

	"qits.wohlben.eu/qits-integrations-golib/contracts"

	"qits.wohlben.eu/qits-system-goservice/internal/config"
	"qits.wohlben.eu/qits-system-goservice/internal/protocol"
	"qits.wohlben.eu/qits-system-goservice/internal/targets"
	"qits.wohlben.eu/qits-system-goservice/internal/testkit"
)

// The events' names, as the listeners of other services subscribe to them.
const (
	evLeaseChanged       = "TargetLeaseChanged"
	evLoginChanged       = "TargetLoginChanged"
	evConnectionChanged  = "TargetConnectionChanged"
	evOomKilled          = "TargetOomKilled"
	evMaintenanceStarted = "TargetMaintenanceStarted"
	evMaintenanceEnded   = "TargetMaintenanceEnded"
	evUsageChanged       = "TargetUsageChanged"
)

// eventWait bounds the wait for an event published from a runner socket's goroutine.
const eventWait = 10 * time.Second

// eventRecorder is the service's outbox: it keeps each event whole, until Take.
type eventRecorder struct {
	mu      sync.Mutex
	events  []contracts.PublishedEvent
	arrived chan struct{}
}

func newEventRecorder() *eventRecorder {
	return &eventRecorder{arrived: make(chan struct{}, 1)}
}

func (r *eventRecorder) Publish(_ context.Context, name string, payload any) error {
	r.mu.Lock()
	r.events = append(r.events, contracts.PublishedEvent{Name: name, Payload: payload})
	r.mu.Unlock()
	select {
	case r.arrived <- struct{}{}:
	default:
	}
	return nil
}

// Take returns the events published since the last Take, and forgets them.
func (r *eventRecorder) Take() []contracts.PublishedEvent {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := r.events
	r.events = nil
	return out
}

func (r *eventRecorder) names() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]string, 0, len(r.events))
	for _, e := range r.events {
		out = append(out, e.Name)
	}
	return out
}

// await waits until every one of names is published, and leaves the events for Take. One that never
// comes is an error: a scenario that published nothing would record nothing, and pass.
func (r *eventRecorder) await(ctx context.Context, names ...string) error {
	ctx, cancel := context.WithTimeout(ctx, eventWait)
	defer cancel()
	for {
		got := r.names()
		missing := slices.DeleteFunc(slices.Clone(names), func(n string) bool { return slices.Contains(got, n) })
		if len(missing) == 0 {
			return nil
		}
		select {
		case <-r.arrived:
		case <-ctx.Done():
			return fmt.Errorf("%v not published, only %v: %w", missing, got, ctx.Err())
		}
	}
}

// goldenEvents is how the recorded events are replayed, by TestGoldenEvents and for a consumer's
// message pact by TestConsumerPacts. It takes env's outbox.
//
// It stops the allocation passes a request asks for. They run off the request's thread, and what
// they publish of a queued lease would fall into the request's recording or beside it.
func goldenEvents(t *testing.T, env *testkit.Env, ps *providerStates) contracts.GoldenOptions {
	t.Helper()
	env.Targets.Close()
	bus := newEventRecorder()
	env.Targets.Events().SetOutbox(bus)
	bearer := "Bearer " + env.Idp.MintSub(t, "an-operator", "qits:admin")
	return contracts.GoldenOptions{
		BaseURL:              env.URL,
		AnswersHeldElsewhere: true, // TestGoldenMasters holds them
		State: func(st *testing.T, state string) contracts.GoldenState {
			params := ps.setUp(st, state)
			st.Cleanup(ps.dropRunner)
			if state == "a target reporting its usage" {
				// Published after the usage the state waits for can be read.
				if err := bus.await(st.Context(), evUsageChanged); err != nil {
					st.Fatal(err)
				}
			}
			out := make(map[string]any, len(params))
			for k, v := range params {
				out[k] = v
			}
			return contracts.GoldenState{Params: out,
				Tokens: []string{config.PinnedSystemRunnerVersion, config.PinnedMirrorNodeImageVersion}}
		},
		Prepare: func(r *http.Request) {
			r.Header.Set("Authorization", bearer)
			r.Header.Set("Accept", "application/json, text/plain")
		},
		PublishedEvents: bus.Take,
		Scenarios:       eventScenarios(t, env, ps, bus),
	}
}

// TestGoldenEvents records and replays what every recorded request publishes, and the scenarios.
func TestGoldenEvents(t *testing.T) {
	env := testkit.Start(t)
	ps := &providerStates{t: t, env: env}
	contracts.CheckGoldenMasters(t, goldenEvents(t, env, ps))
}

// eventScenarios publish what no request does, or what the recorded requests' events lack of what
// the listeners read. Each sets its state up, clears the bus, and then publishes.
func eventScenarios(t *testing.T, env *testkit.Env, ps *providerStates, bus *eventRecorder) []contracts.EventScenario {
	const (
		declared = "a declared target"
		// Its pin is runnerVersion whatever version the service pins.
		pinned        = "a target pinned to its own runner image"
		runnerVersion = "2026.1023.1"
		olderVersion  = "2026.1022.1"
	)
	operator := targets.Operator{Actor: "an-operator", Roles: "qits:admin"}

	// publishes is a scenario: setUp first, whose events are dropped, then run, which has to
	// publish events.
	publishes := func(name string, events []string, state string, setUp func(context.Context) error, run func(context.Context) error) contracts.EventScenario {
		return contracts.EventScenario{Name: name, Run: func(ctx context.Context) error {
			// Not the test of an earlier state: that one is over.
			ps.setUp(t, state)
			if setUp != nil {
				if err := setUp(ctx); err != nil {
					return err
				}
			}
			bus.Take()
			if err := run(ctx); err != nil {
				return err
			}
			return bus.await(ctx, events...)
		}}
	}
	connect := func(version string) func(context.Context) error {
		return func(ctx context.Context) error {
			env.Idp.GrantBearer(gmRunnerBearer, gmRunnerClient, "qits:target-runner")
			ps.runner = env.DialRunner(t, gmRunnerBearer)
			if err := ps.runner.HelloVersion(version, 6, "qits-system-runner-dot-claude-00000000", true); err != nil {
				return err
			}
			return bus.await(ctx, evConnectionChanged)
		}
	}
	setSQL := func(sql string, args ...any) func(context.Context) error {
		return func(context.Context) error {
			ps.execSQL(sql, args...)
			return nil
		}
	}

	// inventory is a runner's report of a node whose OOM killer killed kills processes, all in the
	// workspace lease.
	inventory := func(kills int64, state string) protocol.Inventory {
		limit := int64(4) << 30
		rep := protocol.LeaseReport{LeaseID: gmLeaseID, State: state, OomKills: &kills, OomEvents: &kills, MemoryLimitBytes: &limit}
		if state == "EXITED" {
			code, killed, detail := 137, true, "its container was killed"
			rep.ExitCode, rep.OomKilled, rep.Detail = &code, &killed, &detail
		}
		return protocol.Inventory{Leases: []protocol.LeaseReport{rep}, Volumes: []string{gmLeaseVolume},
			Node: &protocol.NodeFacts{NodeOomKills: &kills, KernelOomKills: &kills}}
	}
	// aWorkspaceOfAProject is a running workspace lease of a project whose runner reported no OOM
	// kill yet.
	aWorkspaceOfAProject := func(ctx context.Context) error {
		ps.seedRunningLease(gmLeaseID, tenantWorkspaces.slotType, tenantWorkspaces.app, tenantWorkspaces.ownerRef,
			tenantWorkspaces.workKey, tenantWorkspaces.image, "1000")
		ps.execSQL(`update lease set project_id=$2 where id=$1`, gmLeaseID, gmProjectID)
		env.Targets.OnInventory(ctx, gmTargetID, inventory(0, "RUNNING"))
		return nil
	}

	// saturdayNight is inside the scheduled window below.
	saturdayNight := time.Date(2026, 1, 3, 22, 0, 0, 0, time.UTC)

	return []contracts.EventScenario{
		publishes("runner-connected", []string{evConnectionChanged}, pinned, nil, connect(runnerVersion)),
		// An older runner that drains while it pulls: the only event with upgradingTo.
		publishes("runner-upgrading", []string{evConnectionChanged}, pinned, nil, connect(olderVersion)),
		publishes("runner-disconnected", []string{evConnectionChanged}, pinned, connect(runnerVersion),
			func(context.Context) error {
				ps.closeRunner()
				return nil
			}),
		publishes("login-lost", []string{evLoginChanged}, declared, nil, func(ctx context.Context) error {
			env.Targets.OnLoginState(ctx, gmTargetID, protocol.LoginState{
				Claude: "ABSENT", Kimi: "ABSENT", Agy: "UNKNOWN", CheckedAt: "2026-01-01T00:00:00Z"})
			return nil
		}),
		publishes("lease-oom-killed", []string{evLeaseChanged, evOomKilled}, declared, aWorkspaceOfAProject,
			func(ctx context.Context) error {
				env.Targets.OnInventory(ctx, gmTargetID, inventory(1, "RUNNING"))
				return nil
			}),
		publishes("usage-reported", []string{evUsageChanged}, declared, nil, func(ctx context.Context) error {
			cpu, cores := 42.5, 16
			memTotal, memAvailable, diskTotal, diskUsed := int64(32)<<30, int64(20)<<30, int64(512)<<30, int64(200)<<30
			env.Targets.OnUsage(ctx, gmTargetID, protocol.NodeUsage{CPUBusyPercent: &cpu, CPUCount: &cores,
				MemoryTotalBytes: &memTotal, MemoryAvailableBytes: &memAvailable, DiskTotalBytes: &diskTotal, DiskUsedBytes: &diskUsed})
			return nil
		}),
		// Every field a workspace lease's TargetLeaseChanged can have.
		publishes("lease-exited", []string{evLeaseChanged}, declared, aWorkspaceOfAProject,
			func(ctx context.Context) error {
				inv := inventory(1, "EXITED")
				inv.Node = nil // only the lease's event; lease-oom-killed has the target's
				env.Targets.OnInventory(ctx, gmTargetID, inv)
				return nil
			}),
		publishes("maintenance-started", []string{evMaintenanceStarted}, declared, nil, func(ctx context.Context) error {
			until, reason := gmT0.Add(time.Hour), "kernel upgrade"
			_, err := env.Targets.SetMaintenance(ctx, gmTargetID, nil, &until, &reason, nil, operator, gmT0)
			return err
		}),
		// The one with a scheduleId.
		publishes("scheduled-maintenance-started", []string{evMaintenanceStarted}, declared,
			setSQL(`insert into target_maintenance_schedule
					(id, target_id, days, start_time, end_time, zone, reason, created_by, created_at)
				values ($1, $2, '6', '22:00', '06:00', 'Europe/Berlin', 'nightly backups', 'an-operator', $3)`,
				gmMaintenanceScheduleID, gmTargetID, gmT0),
			func(ctx context.Context) error {
				env.Targets.MaintenanceTick(ctx, saturdayNight)
				return nil
			}),
		publishes("maintenance-cleared", []string{evMaintenanceEnded}, declared,
			setSQL(`update target set maintenance_starts_at=$2, maintenance_leases='DRAIN', maintenance_set_by='an-operator',
					maintenance_set_at=$2, maintenance_announced_at=$2 where id=$1`, gmTargetID, gmT0),
			func(ctx context.Context) error {
				_, err := env.Targets.ClearMaintenance(ctx, gmTargetID, operator, gmT0.Add(time.Hour))
				return err
			}),
		// By time, so nobody ended it.
		publishes("maintenance-expired", []string{evMaintenanceEnded}, declared,
			setSQL(`update target set maintenance_starts_at=$2, maintenance_reason='kernel upgrade', maintenance_leases='DRAIN',
					maintenance_set_by='an-operator', maintenance_set_at=$2, maintenance_announced_at=$2, maintenance_until=$3
				where id=$1`, gmTargetID, gmT0, gmT0.Add(time.Hour)),
			func(ctx context.Context) error {
				env.Targets.MaintenanceTick(ctx, gmT0.Add(2*time.Hour))
				return nil
			}),
	}
}
