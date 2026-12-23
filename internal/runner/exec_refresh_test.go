package runner_test

import (
	"context"
	"encoding/json"
	"sync"
	"testing"
	"time"

	"qits.wohlben.eu/qits-system-goservice/internal/protocol"
	"qits.wohlben.eu/qits-system-goservice/internal/store"
	"qits.wohlben.eu/qits-system-goservice/internal/testkit"
)

type capturedEvent struct {
	Name    string
	Payload map[string]any
}

type recordingOutbox struct {
	mu     sync.Mutex
	events []capturedEvent
}

func (o *recordingOutbox) Publish(_ context.Context, name string, payload any) error {
	raw, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		return err
	}
	o.mu.Lock()
	o.events = append(o.events, capturedEvent{Name: name, Payload: m})
	o.mu.Unlock()
	return nil
}

func (o *recordingOutbox) countExecChanged(execID, state string) int {
	o.mu.Lock()
	defer o.mu.Unlock()
	n := 0
	for _, ev := range o.events {
		if ev.Name == "TargetExecChanged" && ev.Payload["execId"] == execID && ev.Payload["state"] == state {
			n++
		}
	}
	return n
}

// TestExecStatesRefreshReconcilesMissedExit verifies that RUNNING lease_exec rows whose
// unsolicited exec-exited push frame was missed (e.g. across a qits-system-go restart)
// are reconciled via the runner STATES RPC on ListLeaseExecs and GetLeaseExecView.
func TestExecStatesRefreshReconcilesMissedExit(t *testing.T) {
	ctx := context.Background()
	env := testkit.Start(t)
	env.Reset(t)

	outbox := &recordingOutbox{}
	env.Targets.Events().SetOutbox(outbox)
	t.Cleanup(func() { env.Targets.Events().SetOutbox(nil) })

	targetID := "00000000-0000-4000-8000-000000000101"
	clientID := "target-runner-exec-refresh"
	leaseID := "00000000-0000-4000-8000-000000000102"
	now := time.Now().UTC().Truncate(time.Second)

	_, err := env.Q.CreateTarget(ctx, store.CreateTargetParams{
		ID:         targetID,
		Name:       "exec-refresh-lab",
		SlotsTotal: 4,
		CreatedAt:  now,
	})
	if err != nil {
		t.Fatalf("create target: %v", err)
	}
	if _, err := env.Q.UpdateTargetRegistered(ctx, store.UpdateTargetRegisteredParams{
		ID:           targetID,
		ClientID:     &clientID,
		RegisteredAt: &now,
	}); err != nil {
		t.Fatalf("update registered: %v", err)
	}

	runnerBearer := "Bearer " + env.Idp.MintSub(t, clientID, "qits:target-runner")
	fr := env.DialRunner(t, runnerBearer)
	if err := fr.Hello(4, ""); err != nil {
		t.Fatalf("send hello: %v", err)
	}
	_ = fr.AwaitFrame(t, 5*time.Second, func(e protocol.Envelope) bool { return e.Type == protocol.TypeAck })
	_ = fr.AwaitFrame(t, 5*time.Second, func(e protocol.Envelope) bool { return e.Type == protocol.TypeEstate })

	wk := "rel-qits-rr-4040"
	h := "h1"
	relMem := int32(2048)
	_, err = env.Q.CreateLease(ctx, store.CreateLeaseParams{
		ID:            leaseID,
		SlotType:      "RELEASE",
		OwnerApp:      "qits-release",
		OwnerRef:      "rr-4040-1",
		WorkKey:       &wk,
		State:         "RUNNING",
		TargetID:      &targetID,
		Spec:          []byte(`{"image":"registry.qits.wohlben.eu/qits/build-images:2026.1","limits":{"memory":"2048m"}}`),
		SpecHash:      &h,
		RequestedAt:   now,
		ReleaseMemory: &relMem,
	})
	if err != nil {
		t.Fatalf("create lease: %v", err)
	}
	if _, err := env.Pool.Exec(ctx, `update lease set granted_at = $2, started_at = $2 where id = $1`, leaseID, now); err != nil {
		t.Fatalf("mark lease started: %v", err)
	}

	seedRunningExec := func(execID string) {
		t.Helper()
		_, err := env.Q.CreateLeaseExec(ctx, store.CreateLeaseExecParams{
			ID:        execID,
			LeaseID:   leaseID,
			WorkKey:   &wk,
			Argv:      []byte(`["sh","-c","true"]`),
			EnvKeys:   []byte(`[]`),
			SecretEnv: false,
			State:     "RUNNING",
			CreatedAt: now,
		})
		if err != nil {
			t.Fatalf("create lease exec %s: %v", execID, err)
		}
		if _, err := env.Q.UpdateLeaseExec(ctx, store.UpdateLeaseExecParams{
			ID:        execID,
			State:     "RUNNING",
			StartedAt: &now,
		}); err != nil {
			t.Fatalf("mark lease exec %s started: %v", execID, err)
		}
	}

	// 1. ListLeaseExecs settles a RUNNING exec reported EXITED(0) by STATES.
	execListID := "00000000-0000-4000-8000-000000000111"
	seedRunningExec(execListID)

	var gotOp string
	var gotIDs []any
	fr.OnExec(func(req map[string]any) map[string]any {
		gotOp, _ = req["op"].(string)
		gotIDs, _ = req["execIds"].([]any)
		return map[string]any{
			"type":      protocol.TypeExecResult,
			"requestId": req["requestId"],
			"status":    "OK",
			"execs": []map[string]any{{
				"execId":    execListID,
				"state":     "EXITED",
				"exitCode":  0,
				"oomKilled": false,
			}},
		}
	})

	views, err := env.Targets.ListLeaseExecs(ctx, leaseID, nil)
	if err != nil {
		t.Fatalf("ListLeaseExecs: %v", err)
	}
	if gotOp != "STATES" {
		t.Fatalf("runner op = %q, want STATES", gotOp)
	}
	if len(gotIDs) != 1 || gotIDs[0] != execListID {
		t.Fatalf("runner execIds = %v, want [%s]", gotIDs, execListID)
	}
	if len(views) != 1 || views[0].State.String() != "EXITED" || views[0].ExitCode == nil || *views[0].ExitCode != 0 || views[0].EndedAt == nil {
		t.Fatalf("ListLeaseExecs view = %+v, want EXITED with exitCode=0 and endedAt set", views)
	}
	if views[0].StartedAt == nil {
		t.Fatalf("ListLeaseExecs cleared startedAt: %+v", views[0])
	}
	if n := outbox.countExecChanged(execListID, "EXITED"); n != 1 {
		t.Fatalf("TargetExecChanged EXITED count for %s = %d, want 1", execListID, n)
	}

	// 2. GetLeaseExecView settles a RUNNING exec reported EXITED(0) by STATES.
	execGetID := "00000000-0000-4000-8000-000000000112"
	seedRunningExec(execGetID)

	fr.OnExec(func(req map[string]any) map[string]any {
		return map[string]any{
			"type":      protocol.TypeExecResult,
			"requestId": req["requestId"],
			"status":    "OK",
			"execs": []map[string]any{{
				"execId":    execGetID,
				"state":     "EXITED",
				"exitCode":  0,
				"oomKilled": false,
			}},
		}
	})

	view, err := env.Targets.GetLeaseExecView(ctx, leaseID, execGetID)
	if err != nil {
		t.Fatalf("GetLeaseExecView: %v", err)
	}
	if view.State.String() != "EXITED" || view.ExitCode == nil || *view.ExitCode != 0 || view.EndedAt == nil {
		t.Fatalf("GetLeaseExecView = %+v, want EXITED with exitCode=0 and endedAt set", view)
	}
	if n := outbox.countExecChanged(execGetID, "EXITED"); n != 1 {
		t.Fatalf("TargetExecChanged EXITED count for %s = %d, want 1", execGetID, n)
	}

	// 3. A runner error answer changes nothing.
	execErrID := "00000000-0000-4000-8000-000000000113"
	seedRunningExec(execErrID)

	fr.OnExec(func(req map[string]any) map[string]any {
		return map[string]any{
			"type":      protocol.TypeExecResult,
			"requestId": req["requestId"],
			"status":    "ERROR",
			"detail":    "docker busy",
		}
	})

	view, err = env.Targets.GetLeaseExecView(ctx, leaseID, execErrID)
	if err != nil {
		t.Fatalf("GetLeaseExecView (runner error): %v", err)
	}
	if view.State.String() != "RUNNING" {
		t.Fatalf("expected RUNNING on runner ERROR, got %+v", view)
	}

	// 4. An exec omitted from runner STATES is settled FAILED with missing detail.
	fr.OnExec(func(req map[string]any) map[string]any {
		return map[string]any{
			"type":      protocol.TypeExecResult,
			"requestId": req["requestId"],
			"status":    "OK",
			"execs":     []any{},
		}
	})

	view, err = env.Targets.GetLeaseExecView(ctx, leaseID, execErrID)
	if err != nil {
		t.Fatalf("GetLeaseExecView (missing from runner): %v", err)
	}
	wantMissing := "its runner no longer has it: its container was recreated, or it never started"
	if view.State.String() != "FAILED" || view.Detail == nil || *view.Detail != wantMissing || view.EndedAt == nil {
		t.Fatalf("expected FAILED with %q, got %+v", wantMissing, view)
	}
	if n := outbox.countExecChanged(execErrID, "FAILED"); n != 1 {
		t.Fatalf("TargetExecChanged FAILED count for %s = %d, want 1", execErrID, n)
	}

	// 5. A RUNNING exec on a lease that is no longer RUNNING is settled FAILED with "its lease is <STATE>".
	execStoppedLeaseID := "00000000-0000-4000-8000-000000000114"
	seedRunningExec(execStoppedLeaseID)
	if _, err := env.Pool.Exec(ctx, `update lease set state = 'EXITED', ended_at = $2 where id = $1`, leaseID, now); err != nil {
		t.Fatalf("mark lease EXITED: %v", err)
	}

	view, err = env.Targets.GetLeaseExecView(ctx, leaseID, execStoppedLeaseID)
	if err != nil {
		t.Fatalf("GetLeaseExecView (stopped lease): %v", err)
	}
	if view.State.String() != "FAILED" || view.Detail == nil || *view.Detail != "its lease is EXITED" || view.EndedAt == nil {
		t.Fatalf("expected FAILED with 'its lease is EXITED', got %+v", view)
	}
	if n := outbox.countExecChanged(execStoppedLeaseID, "FAILED"); n != 1 {
		t.Fatalf("TargetExecChanged FAILED count for %s = %d, want 1", execStoppedLeaseID, n)
	}
}
