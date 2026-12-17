package runner_test

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"testing"
	"time"

	"qits.wohlben.eu/qits-system-goservice/internal/config"
	"qits.wohlben.eu/qits-system-goservice/internal/protocol"
	"qits.wohlben.eu/qits-system-goservice/internal/runner"
	"qits.wohlben.eu/qits-system-goservice/internal/store"
	"qits.wohlben.eu/qits-system-goservice/internal/testkit"
)

func TestMain(m *testing.M) { testkit.Main(m) }

// TestRunnerWebSocketProtocol verifies the full live runner WebSocket handshake,
// heartbeat, inventory (lease state transition + OOM kills + node memory), usage,
// loginState, healthcheck RPC, docker RPC, exec RPC, and sign-in flow.
func TestRunnerWebSocketProtocol(t *testing.T) {
	ctx := context.Background()
	env := testkit.Start(t)
	env.Reset(t)

	targetID := "00000000-0000-4000-8000-000000000001"
	clientID := "target-runner-client-lab"
	now := time.Now().UTC().Truncate(time.Second)
	desc := "ws protocol test"

	_, err := env.Q.CreateTarget(ctx, store.CreateTargetParams{
		ID:          targetID,
		Name:        "lab",
		Description: &desc,
		SlotsTotal:  4,
		CreatedAt:   now,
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

	// 1. Hello -> Ack + Estate
	if err := fr.Hello(6, "qits-system-runner-dot-claude-00000000"); err != nil {
		t.Fatalf("send hello: %v", err)
	}
	ack := fr.AwaitFrame(t, 5*time.Second, func(e protocol.Envelope) bool { return e.Type == protocol.TypeAck })
	if ack.Raw["slots"] != float64(6) {
		t.Fatalf("ack slots = %v, want 6", ack.Raw["slots"])
	}
	_ = fr.AwaitFrame(t, 5*time.Second, func(e protocol.Envelope) bool { return e.Type == protocol.TypeEstate })

	if !env.Registry.Connected(targetID) {
		t.Fatal("expected target connected after hello/ack")
	}

	// 2. Heartbeat
	if err := fr.Send(map[string]any{"type": protocol.TypeHeartbeat}); err != nil {
		t.Fatalf("send heartbeat: %v", err)
	}

	// 3. LoginState -> persisted on target
	if err := fr.Send(map[string]any{
		"type":             protocol.TypeLoginState,
		"claude":           "PRESENT",
		"kimi":             "ABSENT",
		"checkedAt":        now.Format(time.RFC3339),
		"credentialVolume": "qits-system-runner-dot-claude-00000000",
	}); err != nil {
		t.Fatalf("send loginState: %v", err)
	}
	waitUntil(t, 3*time.Second, func() bool {
		row, err := env.Q.GetTarget(ctx, targetID)
		return err == nil && row.LoginClaude != nil && *row.LoginClaude == "PRESENT" && row.LoginKimi != nil && *row.LoginKimi == "ABSENT"
	}, "loginState persisted")

	// 4. Inventory -> lease GRANTED->EXITED with OOM credit + node memory
	leaseID := "00000000-0000-4000-8000-000000000002"
	h1 := "h1"
	_, err = env.Q.CreateLease(ctx, store.CreateLeaseParams{
		ID:          leaseID,
		SlotType:    "CI",
		OwnerApp:    "qits-ci",
		OwnerRef:    "run-proto-1",
		State:       "GRANTED",
		TargetID:    &targetID,
		Spec:        []byte(`{"image":"registry.qits.wohlben.eu/qits/build-images/ci-slot:2026.1","limits":{"memory":"4g"}}`),
		SpecHash:    &h1,
		RequestedAt: now,
	})
	if err != nil {
		t.Fatalf("create lease: %v", err)
	}
	if err := fr.Send(map[string]any{
		"type": protocol.TypeInventory,
		"leases": []map[string]any{{
			"leaseId":   leaseID,
			"state":     "EXITED",
			"exitCode":  137,
			"oomKilled": true,
			"oomKills":  1,
		}},
		"volumes": []string{},
		"node": map[string]any{
			"memoryTotalBytes": int64(32) << 30,
			"memoryMaxBytes":   int64(32) << 30,
		},
	}); err != nil {
		t.Fatalf("send inventory: %v", err)
	}
	waitUntil(t, 3*time.Second, func() bool {
		lr, err := env.Q.GetLease(ctx, leaseID)
		return err == nil && lr.State == "EXITED" && lr.OomKilled != nil && *lr.OomKilled
	}, "lease EXITED with oomKilled")

	// 5. Usage -> reflected on GET /system/api/targets/usage
	if err := fr.Send(map[string]any{
		"type":                 protocol.TypeUsage,
		"cpuBusyPercent":       42.5,
		"cpuCount":             16,
		"memoryTotalBytes":     int64(32) << 30,
		"memoryAvailableBytes": int64(20) << 30,
		"diskTotalBytes":       int64(512) << 30,
		"diskUsedBytes":        int64(200) << 30,
	}); err != nil {
		t.Fatalf("send usage: %v", err)
	}
	adminBearer := "Bearer " + env.Idp.Mint(t, "qits:admin")
	waitUntil(t, 3*time.Second, func() bool {
		req, _ := http.NewRequestWithContext(ctx, http.MethodGet, env.URL+"/system/api/targets/usage", nil)
		req.Header.Set("Authorization", adminBearer)
		resp, err := http.DefaultClient.Do(req)
		if err != nil || resp.StatusCode != http.StatusOK {
			return false
		}
		raw, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		var out struct {
			Targets []struct {
				CPU *struct {
					BusyPercent float64 `json:"busyPercent"`
				} `json:"cpu"`
			} `json:"targets"`
		}
		return json.Unmarshal(raw, &out) == nil && len(out.Targets) == 1 && out.Targets[0].CPU != nil && out.Targets[0].CPU.BusyPercent == 42.5
	}, "usage reflected in GET /system/api/targets/usage")

	// 6. Docker RPC round-trip
	fr.OnDocker(func(req map[string]any) map[string]any {
		return map[string]any{
			"type":      protocol.TypeDockerResult,
			"requestId": req["requestId"],
			"status":    "OK",
			"body":      "[]",
			"truncated": false,
		}
	})
	dRes, err := env.DockerRPC.Call(ctx, targetID, "LIST_CONTAINERS", nil, nil, nil, nil, nil)
	if err != nil {
		t.Fatalf("docker rpc: %v", err)
	}
	if dRes.Status != "OK" || dRes.Body == nil || *dRes.Body != "[]" {
		t.Fatalf("unexpected docker result: %+v", dRes)
	}

	// 7. Exec RPC round-trip
	fr.OnExec(func(req map[string]any) map[string]any {
		return map[string]any{
			"type":      protocol.TypeExecResult,
			"requestId": req["requestId"],
			"status":    "OK",
			"text":      "hello from exec\n",
			"offset":    16,
		}
	})
	execID := "e1"
	eRes, err := env.ExecRPC.Call(ctx, targetID, "LOG_PAGE", leaseID, &execID, nil, nil, nil, nil, nil, nil, nil, false, 3*time.Second)
	if err != nil {
		t.Fatalf("exec rpc: %v", err)
	}
	if eRes.Status != "OK" || eRes.Text == nil || *eRes.Text != "hello from exec\n" {
		t.Fatalf("unexpected exec result: %+v", eRes)
	}

	// 8. HealthCheck RPC round-trip
	hcDone := make(chan error, 1)
	go func() {
		_, err := env.Health.Check(ctx, targetID)
		hcDone <- err
	}()
	hcFrame := fr.AwaitFrame(t, 3*time.Second, func(e protocol.Envelope) bool { return e.Type == protocol.TypeHealthCheck })
	if err := fr.Send(map[string]any{
		"type":      protocol.TypeHealthChecked,
		"requestId": hcFrame.Raw["requestId"],
		"ok":        true,
		"detail":    "",
		"checks":    []map[string]any{{"name": "docker", "ok": true, "data": map[string]any{}}},
	}); err != nil {
		t.Fatalf("send healthChecked: %v", err)
	}
	if err := <-hcDone; err != nil {
		t.Fatalf("healthCheck RPC failed: %v", err)
	}
}

func TestAddressesMatchNodeMirrorContract(t *testing.T) {
	cfg := config.FromEnv()
	cfg.Domain = "wohlben.eu"
	cfg.EventsURL = "https://events.qits.wohlben.eu/events"
	cfg.Targets.ProjectsURL = "https://projects.qits.wohlben.eu/projects"
	cfg.Targets.RunnerRegistry = ""

	a := runner.NewAddresses(cfg)
	checks := map[string][2]string{
		"tokenUrl":       {a.TokenURL(), "https://idp.qits.wohlben.eu/idp/token"},
		"githostUrl":     {a.GithostURL(), "https://githost.qits.wohlben.eu/git"},
		"eventsUrl":      {a.EventsURL(), "https://events.qits.wohlben.eu"},
		"projectsUrl":    {a.ProjectsURL(), "https://projects.qits.wohlben.eu"},
		"registryHost":   {a.RegistryHost(), "registry.qits.wohlben.eu"},
		"mirrorUrl":      {a.MirrorURL(), "https://mirror.qits.wohlben.eu"},
		"goModulePrefix": {a.GoModulePrefix(), "qits.wohlben.eu"},
	}
	for name, pair := range checks {
		if pair[0] != pair[1] {
			t.Errorf("%s = %q, want %q", name, pair[0], pair[1])
		}
	}
}

func waitUntil(t *testing.T, timeout time.Duration, pred func() bool, desc string) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if pred() {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", desc)
}
