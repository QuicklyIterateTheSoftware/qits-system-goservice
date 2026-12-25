package contracts_test

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"qits.wohlben.eu/qits-system-goservice/internal/apigen"
	"qits.wohlben.eu/qits-system-goservice/internal/protocol"
	"qits.wohlben.eu/qits-system-goservice/internal/store"
	"qits.wohlben.eu/qits-system-goservice/internal/targets"
	"qits.wohlben.eu/qits-system-goservice/internal/terminal"
	"qits.wohlben.eu/qits-system-goservice/internal/testkit"
)

const (
	gmNodeID          = "iwbwrdui2z0n62kqcjfo1erwh"
	gmServiceID       = "dev-qits-artifacts"
	gmUnknownNodeID   = "no-such-node"
	gmIdleServiceID   = "dev-qits-idle"
	gmUnknownSvcID    = "no-such-service"
	gmConfigID        = "qits-edge-vhosts"
	gmEmptyConfigID   = "qits-empty-config"
	gmBinaryConfigID  = "qits-binary-config"
	gmUnknownConfigID = "no-such-config"
	gmContainerID     = "dev-qits-ci.1.k4g0nn1ld7o272jl7fciatg6m"

	gmTargetID = "00000000-0000-4000-8000-000000000001"
	gmLeaseID  = "00000000-0000-4000-8000-000000000002"
	// gmDeskLeaseID is the desk's: a WORKSPACE lease with reserved set (qits-4851).
	gmDeskLeaseID        = "00000000-0000-4000-8000-000000000003"
	gmWorkspaceLeaseID   = "00000000-0000-4000-8000-000000000004"
	gmQueuedReleaseID    = "00000000-0000-4000-8000-000000000005"
	gmExecID             = "00000000-0000-4000-8000-000000000006"
	gmEarlierExecID      = "00000000-0000-4000-8000-000000000007"
	gmProjectID          = "00000000-0000-4000-8000-000000000010"
	gmProjectSlug        = "qits"
	gmSizingLeaseID      = "00000000-0000-4000-8000-0000000000c1"
	gmPinnedTargetID     = "00000000-0000-4000-8000-0000000000d1"
	gmServicePinTargetID = "00000000-0000-4000-8000-0000000000d2"

	gmLeaseContainer         = "qits-system-runner-lease-" + gmLeaseID + "-00000000"
	gmLeaseVolume            = "qits-system-runner-work-ws-17-00000000"
	gmLeaseContainerDockerID = "3f9c1a7e5b2d4c6e8a0f1b3d5c7e9a1b2c4d6e8f0a1b3c5d7e9f1a2b4c6d8e0f"
	gmClaudeSignInURL        = "https://claude.com/cai/oauth/authorize?code=true&client_id=contract&state=contract"

	gmRunnerClient        = "target-runner-client-lab"
	gmRunnerBearer        = "Bearer qits_tok_contract-target-runner"
	gmRegBearer           = "Bearer qits_tok_contract-registration"
	gmRegSubject          = "contract-registration-subject"
	gmCIBearer            = "Bearer qits_tok_contract-qits-ci"
	gmNetworkAccessBearer = "Bearer qits_tok_contract-qits-network-access"
	gmWorkspacesBearer    = "Bearer qits_tok_contract-qits-workspaces"
	gmReleaseBearer       = "Bearer qits_tok_contract-qits-release"

	gmWorkspaceImage = "registry.qits.wohlben.eu/qits/workspace:2026.1"
	gmReleaseImage   = "registry.qits.wohlben.eu/qits/build-images/maven:2026.1"
	gmWarmVersion    = "2026.1"

	gmExecKey        = "verify-1"
	gmEarlierExecKey = "verify-0"
	gmExecLog        = "[INFO] Building qits-system-service\nlogin with ***\n"
	gmStepLog        = "2026-01-01T00:00:00.000000001Z [INFO] Building qits-system-service\n2026-01-01T00:01:30.000000000Z Killed\n"

	gmReleasePool        = 8000
	gmCommandReleasePool = 16000
	gmReleaseLeaseMB     = 4000
	gmQueuedReleaseMB    = 6000
	gmOwnMemReserveBytes = int64(9) << 30
)

var gmT0 = time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)

type gmTenant struct {
	app      string
	client   string
	bearer   string
	slotType string
	image    string
	ownerRef string
	workKey  string
}

var (
	tenantWorkspaces = gmTenant{"qits-workspaces-goservice", "dev-qits-workspaces-goservice", gmWorkspacesBearer, "WORKSPACE", gmWorkspaceImage, "17", "ws-17"}
	tenantReleases   = gmTenant{"qits-release", "dev-qits-release", gmReleaseBearer, "RELEASE", gmReleaseImage, "rr-1-build", "rel-rr-1"}
)

type providerStates struct {
	t      *testing.T
	env    *testkit.Env
	runner *testkit.FakeRunner
	tx     pgx.Tx // set while inTx runs; execSQL writes through it
}

func (p *providerStates) closeRunner() {
	if p.runner != nil {
		p.runner.Close()
		p.runner = nil
	}
}

// dropRunner closes the runner without a TargetConnectionChanged. The service publishes a closed
// runner's from the socket's goroutine, some time later: into the next state's events. A session the
// registry forgot is not announced.
func (p *providerStates) dropRunner() {
	p.env.Registry.ResetInMemory()
	p.closeRunner()
}

// forgetLeaseViews lets the next change of every seeded lease publish. The service publishes no
// lease view twice in a row (qits-4152), and the states seed the same leases again and again, so what
// one state publishes would depend on the states before it. The view of an ended lease is forgotten.
func (p *providerStates) forgetLeaseViews() {
	for _, id := range []string{gmLeaseID, gmDeskLeaseID, gmWorkspaceLeaseID, gmQueuedReleaseID, gmSizingLeaseID} {
		p.env.Targets.Events().LeaseChanged(context.Background(),
			store.Lease{ID: id, State: apigen.ListLeasesStateEnded.String()}, nil)
	}
}

func (p *providerStates) handlers() map[string]func() map[string]string {
	return map[string]func() map[string]string{
		"a single-node swarm": func() map[string]string {
			return map[string]string{
				"nodeId":      gmNodeID,
				"serviceId":   gmServiceID,
				"configId":    gmConfigID,
				"containerId": gmContainerID,
			}
		},
		"a swarm running no services":            func() map[string]string { p.marker("no-services"); return map[string]string{} },
		"a swarm listing no nodes":               func() map[string]string { p.marker("no-nodes"); return map[string]string{} },
		"a swarm holding no configs":             func() map[string]string { p.marker("no-configs"); return map[string]string{} },
		"a swarm holding no secrets":             func() map[string]string { p.marker("no-secrets"); return map[string]string{} },
		"a swarm service with no tasks":          func() map[string]string { return map[string]string{"serviceId": gmIdleServiceID} },
		"no such swarm service":                  func() map[string]string { return map[string]string{"serviceId": gmUnknownSvcID} },
		"a swarm node running no tasks":          func() map[string]string { p.marker("no-node-tasks"); return map[string]string{"nodeId": gmNodeID} },
		"no such swarm node":                     func() map[string]string { return map[string]string{"nodeId": gmUnknownNodeID} },
		"a node running no containers":           func() map[string]string { p.marker("no-containers"); return map[string]string{} },
		"a node listing no networks":             func() map[string]string { p.marker("no-networks"); return map[string]string{} },
		"a node holding no volumes":              func() map[string]string { p.marker("no-volumes"); return map[string]string{} },
		"a swarm node holding no images":         func() map[string]string { p.marker("no-images"); return map[string]string{} },
		"a swarm node this service cannot reach": func() map[string]string { return map[string]string{} },
		"a swarm config holding no data":         func() map[string]string { return map[string]string{"configId": gmEmptyConfigID} },
		"a swarm config holding binary data":     func() map[string]string { return map[string]string{"configId": gmBinaryConfigID} },
		"no such swarm config":                   func() map[string]string { return map[string]string{"configId": gmUnknownConfigID} },

		"no target": func() map[string]string {
			p.env.Idp.GrantBearer(gmCIBearer, "dev-qits-ci", "qits:system")
			return map[string]string{"authorization": gmCIBearer}
		},
		"a declared target":                            p.aDeclaredTarget,
		"a quarantined target":                         p.aQuarantinedTarget,
		"a target with its own memory reserve":         p.aTargetWithOwnMemoryReserve,
		"a target sized by its memory":                 p.aTargetSizedByMemory,
		"a target with a slots setting":                p.aTargetWithSlotsSetting,
		"a target keeping a node mirror":               p.aTargetKeepingNodeMirror,
		"a target without a node mirror":               p.aDeclaredTarget,
		"a target keeping an artifacts mirror":         p.aTargetKeepingArtifactsMirror,
		"a target without an artifacts mirror":         p.aDeclaredTarget,
		"a target keeping an image mirror":             p.aTargetKeepingImageMirror,
		"a target without an image mirror":             p.aDeclaredTarget,
		"a target cleaning its whole node":             p.aTargetCleaningItsWholeNode,
		"a target cleaning only its own resources":     p.aDeclaredTarget,
		"a target pinned to its own runner image":      p.aTargetPinnedToItsOwnRunnerImage,
		"a target pinned to its own node mirror image": p.aTargetPinnedToItsOwnNodeMirrorImage,
		// qits-orchestrator's registry gc reads GET /system/api/pins in this state (qits-4786).
		"targets with runner image pins exist": p.targetsWithRunnerImagePins,
		// Its patchTarget is the rename, which publishes TargetRenamed (qits-5284).
		"a declared target to rename": p.aDeclaredTarget,

		"an unregistered runner": p.anUnregisteredRunner,
		"a registered runner":    p.aRegisteredRunner,
		"a rotated runner":       p.aRotatedRunner,
		"target 00000000-0000-4000-8000-000000000001 has registration subject contract-registration-subject": p.aTargetWithLiveRegSubject,

		"an unused work volume":                          p.anUnusedWorkVolume,
		"no such lease":                                  func() map[string]string { return p.nothingHeld("leaseId", gmLeaseID) },
		"no such work volume":                            func() map[string]string { return p.nothingHeld("workKey", tenantWorkspaces.workKey) },
		"a queued workspace lease":                       func() map[string]string { return p.tenantLease(tenantWorkspaces, "QUEUED") },
		"a running workspace lease":                      func() map[string]string { return p.tenantLease(tenantWorkspaces, "RUNNING") },
		"an unused workspace work volume":                func() map[string]string { return p.tenantLease(tenantWorkspaces, "ENDED") },
		"a queued adhoc lease":                           func() map[string]string { return p.adhocLease("QUEUED", "", false) },
		"a running adhoc lease":                          func() map[string]string { return p.adhocLease("RUNNING", gmClaimant, false) },
		"an unclaimed adhoc lease of the caller":         func() map[string]string { return p.adhocLease("QUEUED", "", true) },
		"a claimed adhoc lease of the caller":            func() map[string]string { return p.adhocLease("GRANTED", gmClaimant, true) },
		"an adhoc lease of the caller claimed elsewhere": func() map[string]string { return p.adhocLease("RUNNING", "another-installation", true) },
		"an ending adhoc lease of the caller":            func() map[string]string { return p.adhocLease("ENDING", gmClaimant, true) },
		"an ended adhoc lease of the caller":             func() map[string]string { return p.adhocLease("ENDED", gmClaimant, true) },
		"a queued release lease":                         func() map[string]string { return p.tenantLease(tenantReleases, "QUEUED") },
		"a running release lease": func() map[string]string {
			m := p.tenantLease(tenantReleases, "RUNNING")
			p.runner.OnExec(execAnswer)
			return m
		},
		"a running release lease with a read-only git store":   p.aRunningReleaseLeaseReadOnlyGit,
		"a target offering release memory":                     func() map[string]string { return p.aTargetOfferingReleaseMemory(false) },
		"a held release work volume":                           func() map[string]string { return p.aTargetOfferingReleaseMemory(true) },
		"an exited release lease":                              p.anExitedReleaseLease,
		"a release lease running a command":                    p.aReleaseLeaseRunningCommand,
		"a release lease running a command after an ended one": p.aReleaseLeaseRunningCommandAfterEnded,
		"a standing release preparer":                          p.aStandingReleasePreparer,
		"a target with a release lease":                        p.aTargetWithReleaseLease,
		"a target reporting its usage":                         p.aTargetReportingUsage,
		"a target with little memory":                          p.aTargetWithLittleMemory,

		"a target asked for by its name":                             p.aTargetAskedForByItsName,
		"no target of that name":                                     func() map[string]string { return map[string]string{"target": "nowhere"} },
		"a connected target":                                         p.aConnectedTarget,
		"a target in maintenance":                                    p.aTargetInMaintenance,
		"a target with a maintenance schedule":                       p.aTargetWithAMaintenanceSchedule,
		"a connected target with leases":                             p.aConnectedTargetWithLeases,
		"a connected target with a claude sign-in awaiting its code": p.aClaudeSignInAwaitingCode,
		"a connected target with a lease container":                  p.aConnectedTargetWithLeaseContainer,
		"a released slot image":                                      p.aReleasedSlotImage,
		"no terminal":                                                func() map[string]string { return map[string]string{} },
		"a stopped container":                                        func() map[string]string { return map[string]string{} },
		"an open exec terminal":                                      p.anOpenExecTerminal,
	}
}

func (p *providerStates) marker(name string) {
	if err := p.env.FakeDocker.SetMarker(name, true); err != nil {
		p.t.Fatalf("set marker %s: %v", name, err)
	}
}

func (p *providerStates) execSQL(sql string, args ...any) {
	exec := p.env.Pool.Exec
	if p.tx != nil {
		exec = p.tx.Exec
	}
	if _, err := exec(context.Background(), sql, args...); err != nil {
		p.t.Fatalf("exec sql %q: %v", sql, err)
	}
}

// inTx runs seed with every execSQL in one transaction.
func (p *providerStates) inTx(seed func()) {
	ctx := context.Background()
	tx, err := p.env.Pool.Begin(ctx)
	if err != nil {
		p.t.Fatalf("begin seed tx: %v", err)
	}
	p.tx = tx
	// Also runs when seed exits through Fatalf; after a commit the rollback is a no-op (ErrTxClosed).
	defer func() {
		p.tx = nil
		_ = tx.Rollback(ctx)
	}()
	seed()
	if err := tx.Commit(ctx); err != nil {
		p.t.Fatalf("commit seed tx: %v", err)
	}
}

func (p *providerStates) seedTarget(id, name string, slots int, clientID string, quarantined bool) {
	var qAt *time.Time
	var qReason *string
	if quarantined {
		t0 := gmT0
		r := targets.AwaitingFirstHealthCheck
		qAt = &t0
		qReason = &r
	}
	s := int32(slots)
	slotsRep := &s
	var cid *string
	var regAt *time.Time
	if clientID != "" {
		cid = &clientID
		t0 := gmT0
		regAt = &t0
	}
	p.execSQL(`
		insert into target (
			id, name, slots_total, slots_reported, client_id, registered_at,
			quarantined_at, quarantine_reason, created_at
		) values ($1, $2, $3, $4, $5, $6, $7, $8, $9)
	`, id, name, slots, slotsRep, cid, regAt, qAt, qReason, gmT0)
}

func (p *providerStates) seedLease(id, slotType, ownerApp, ownerRef, state string, targetID *string) {
	var grantedAt *time.Time
	if targetID != nil {
		t0 := gmT0
		grantedAt = &t0
	}
	var relMB *int
	if slotType == "RELEASE" || slotType == "IMAGE_BUILD" {
		v := gmReleaseLeaseMB
		relMB = &v
	}
	p.execSQL(`
		insert into lease (
			id, slot_type, owner_app, owner_ref, target_id, state,
			spec, requested_at, granted_at, release_memory
		) values ($1, $2, $3, $4, $5, $6, '{}'::jsonb, $7, $8, $9)
	`, id, slotType, ownerApp, ownerRef, targetID, state, gmT0, grantedAt, relMB)
}

func (p *providerStates) connectRunner(slots int) {
	p.env.Idp.GrantBearer(gmRunnerBearer, gmRunnerClient, "qits:target-runner")
	fr := p.env.DialRunner(p.t, gmRunnerBearer)
	p.runner = fr
	if err := fr.Hello(slots, "qits-system-runner-dot-claude-00000000"); err != nil {
		p.t.Fatalf("runner hello: %v", err)
	}
	fr.AwaitFrame(p.t, 5*time.Second, func(e protocol.Envelope) bool { return e.Type == protocol.TypeAck })
	fr.AwaitFrame(p.t, 5*time.Second, func(e protocol.Envelope) bool { return e.Type == protocol.TypeEstate })
}

func (p *providerStates) aDeclaredTarget() map[string]string {
	p.seedTarget(gmTargetID, "lab", 6, gmRunnerClient, false)
	caps := `{"runnerVersion":"2026.1023.1","docker":true,"arch":"amd64","os":"linux","slots":6,"engineId":"ENGINE-LAB","hostname":"lab-host","credentialVolume":"qits-system-runner-dot-claude-00000000","buildkit":true,"kvm":true}`
	health := `{"at":"2026-01-01T00:00:00Z","ok":true,"detail":"","requestId":null,"checks":[{"name":"docker","ok":true,"detail":null,"data":{}},{"name":"login","ok":true,"detail":null,"data":{"claude":"PRESENT","kimi":"ABSENT"}},{"name":"slots","ok":true,"detail":null,"data":{"reservations":3,"total":6}}]}`
	p.execSQL(`
		update target set
			description = 'the lab box',
			reserved_workspace = 2, reserved_desk = 1,
			login_claude = 'PRESENT', login_kimi = 'ABSENT', login_checked_at = $2,
			credential_volume = 'qits-system-runner-dot-claude-00000000',
			runner_version = '2026.1023.1',
			capabilities = $3::jsonb,
			last_seen_at = $2,
			last_health_check_at = $2,
			last_health_check_ok = true,
			health = $4::jsonb
		where id = $1
	`, gmTargetID, gmT0, caps, health)
	return map[string]string{"targetId": gmTargetID}
}

func (p *providerStates) aQuarantinedTarget() map[string]string {
	p.aDeclaredTarget()
	p.execSQL(`update target set quarantined_at=$2, quarantine_reason='health check failed' where id=$1`, gmTargetID, gmT0)
	return map[string]string{"targetId": gmTargetID}
}

func (p *providerStates) aTargetWithOwnMemoryReserve() map[string]string {
	p.aDeclaredTarget()
	p.execSQL(`update target set node_memory_reserve_bytes=$2 where id=$1`, gmTargetID, gmOwnMemReserveBytes)
	return map[string]string{"targetId": gmTargetID}
}

func (p *providerStates) aTargetSizedByMemory() map[string]string {
	p.aDeclaredTarget()
	gib := int64(1) << 30
	p.execSQL(`
		update target set
			reserved_workspace=1, reserved_desk=0,
			memory_total_bytes=$2, builder_memory_bytes=$3
		where id=$1
	`, gmTargetID, 32*gib, 8*gib)
	tid := gmTargetID
	p.seedLease(gmSizingLeaseID, tenantWorkspaces.slotType, tenantWorkspaces.app, "run-0", "ENDED", &tid)
	p.execSQL(`update lease set spec='{"limits":{"memory":"6g"}}'::jsonb where id=$1`, gmSizingLeaseID)
	if _, err := p.env.Targets.RecalculateTarget(context.Background(), gmTargetID); err != nil {
		p.t.Fatalf("recalculate target slots: %v", err)
	}
	return map[string]string{"targetId": gmTargetID}
}

func (p *providerStates) aTargetWithSlotsSetting() map[string]string {
	p.aDeclaredTarget()
	p.execSQL(`update target set slots_setting=5 where id=$1`, gmTargetID)
	if _, err := p.env.Targets.RecalculateTarget(context.Background(), gmTargetID); err != nil {
		p.t.Fatalf("recalculate target slots: %v", err)
	}
	return map[string]string{"targetId": gmTargetID}
}

func (p *providerStates) aTargetKeepingNodeMirror() map[string]string {
	p.aDeclaredTarget()
	p.execSQL(`update target set git_mirror=true, node_mirror_client_id='contract-node-mirror-client', node_mirror_client_secret='contract-node-mirror-secret' where id=$1`, gmTargetID)
	return map[string]string{"targetId": gmTargetID}
}

func (p *providerStates) aTargetKeepingArtifactsMirror() map[string]string {
	p.aDeclaredTarget()
	p.execSQL(`update target set artifacts_mirror=true, node_mirror_client_id='contract-node-mirror-client', node_mirror_client_secret='contract-node-mirror-secret' where id=$1`, gmTargetID)
	return map[string]string{"targetId": gmTargetID}
}

// aTargetCleaningItsWholeNode is a target whose runner may clean its whole node (qits-4262).
func (p *providerStates) aTargetCleaningItsWholeNode() map[string]string {
	p.aDeclaredTarget()
	p.execSQL(`update target set host_cleanup='NODE' where id=$1`, gmTargetID)
	return map[string]string{"targetId": gmTargetID}
}

// aTargetPinnedToItsOwnRunnerImage is "a declared target" pinned to its own runner image
// (qits-4294), the tag its runner reported, rather than the service pin.
func (p *providerStates) aTargetPinnedToItsOwnRunnerImage() map[string]string {
	p.aDeclaredTarget()
	p.execSQL(`update target set runner_image='registry.qits.wohlben.eu/qits/qits-system-runner-go:2026.1023.1' where id=$1`, gmTargetID)
	return map[string]string{"targetId": gmTargetID}
}

// aTargetPinnedToItsOwnNodeMirrorImage is "a target keeping a node mirror" whose mirror is pinned to
// a Go mirror image of its own (qits-5049) rather than the service pin.
func (p *providerStates) aTargetPinnedToItsOwnNodeMirrorImage() map[string]string {
	p.aTargetKeepingNodeMirror()
	p.execSQL(`update target set node_mirror_image='registry.qits.wohlben.eu/qits/qits-mirror-node-go:2026.1224.1' where id=$1`, gmTargetID)
	return map[string]string{"targetId": gmTargetID}
}

// targetsWithRunnerImagePins (qits-4786) is "a declared target" pinned to a Go runner tag while its
// runner last reported another version, which GET /system/api/pins lists under both runner
// repositories, beside a disconnected target pinned to another Go tag that never reported one, and
// a target on the service pin that runs it. The disconnected one has a node mirror image of its own
// too (qits-5049); the others' mirrors are on the service pin.
func (p *providerStates) targetsWithRunnerImagePins() map[string]string {
	p.aDeclaredTarget()
	p.execSQL(`update target set runner_image='registry.qits.wohlben.eu/qits/qits-system-runner-go:2026.1222.203357' where id=$1`, gmTargetID)
	p.seedTarget(gmPinnedTargetID, "qits-laptop", 2, "", false)
	p.execSQL(`update target set runner_image='registry.qits.wohlben.eu/qits/qits-system-runner-go:2026.1222.191349',
		node_mirror_image='registry.qits.wohlben.eu/qits/qits-mirror-node-go:2026.1224.1' where id=$1`, gmPinnedTargetID)
	// A target on the service pin, running it, so the service pin's entry names a target too: the
	// orchestrator's pact holds every entry to at least one.
	p.seedTarget(gmServicePinTargetID, "workstation", 2, "", false)
	p.execSQL(`update target set runner_version=$2 where id=$1`, gmServicePinTargetID, p.env.Cfg.Targets.RunnerPin)
	return map[string]string{}
}

func (p *providerStates) aTargetKeepingImageMirror() map[string]string {
	p.aDeclaredTarget()
	p.execSQL(`update target set image_mirror=true, node_mirror_client_id='contract-node-mirror-client', node_mirror_client_secret='contract-node-mirror-secret' where id=$1`, gmTargetID)
	return map[string]string{"targetId": gmTargetID}
}

func (p *providerStates) anUnregisteredRunner() map[string]string {
	p.seedTarget(gmTargetID, "lab", 0, "", true)
	p.execSQL(`update target set registration_token_id='tok-contract', registration_token_subject=$2 where id=$1`, gmTargetID, gmRegSubject)
	p.env.Idp.GrantBearer(gmRegBearer, gmRegSubject, "qits:target-runner-registration")
	return map[string]string{"authorization": gmRegBearer, "runnerId": gmTargetID}
}

func (p *providerStates) aRegisteredRunner() map[string]string {
	p.seedTarget(gmTargetID, "lab", 0, gmRunnerClient, true)
	p.env.Idp.GrantBearer(gmRegBearer, gmRegSubject, "qits:target-runner-registration")
	return map[string]string{"authorization": gmRegBearer, "runnerId": gmTargetID}
}

func (p *providerStates) aRotatedRunner() map[string]string {
	p.seedTarget(gmTargetID, "lab", 4, gmRunnerClient, false)
	p.execSQL(`update target set registration_token_id='tok-contract', registration_token_subject=$2 where id=$1`, gmTargetID, gmRegSubject)
	p.env.Idp.GrantBearer(gmRegBearer, gmRegSubject, "qits:target-runner-registration")
	return map[string]string{"authorization": gmRegBearer, "runnerId": gmTargetID}
}

func (p *providerStates) aTargetWithLiveRegSubject() map[string]string {
	p.seedTarget(gmTargetID, "lab", 0, "", true)
	p.execSQL(`update target set registration_token_id='tok-contract', registration_token_subject=$2 where id=$1`, gmTargetID, gmRegSubject)
	p.env.Idp.GrantBearer(gmNetworkAccessBearer, "dev-qits-network-access", "qits:system")
	return map[string]string{
		"authorization": gmNetworkAccessBearer,
		"targetId":      gmTargetID,
		"subject":       gmRegSubject,
	}
}

func (p *providerStates) anUnusedWorkVolume() map[string]string {
	p.seedTarget(gmTargetID, "lab", 4, gmRunnerClient, false)
	tid := gmTargetID
	p.seedLease(gmLeaseID, "WORKSPACE", "qits-workspaces-goservice", "17", "ENDED", &tid)
	p.execSQL(`update lease set work_key='ws-17' where id=$1`, gmLeaseID)
	p.execSQL(`insert into work_volume (owner_app, work_key, target_id, volume_name, created_at) values ('qits-workspaces-goservice','ws-17',$1,'qits-system-runner-work-ws-17-00000000',$2)`, gmTargetID, gmT0)
	p.env.Idp.GrantBearer(gmWorkspacesBearer, "dev-qits-workspaces-goservice", "qits:system")
	return map[string]string{"authorization": gmWorkspacesBearer, "workKey": "ws-17"}
}

func (p *providerStates) tenantLease(ten gmTenant, state string) map[string]string {
	placed := state != "QUEUED"
	var tidPtr *string
	if placed {
		p.seedTarget(gmTargetID, "lab", 6, gmRunnerClient, false)
		if ten.slotType == "RELEASE" {
			p.execSQL(`update target set max_release_memory=$2 where id=$1`, gmTargetID, gmReleasePool)
		}
		tid := gmTargetID
		tidPtr = &tid
	}
	p.seedLease(gmLeaseID, ten.slotType, ten.app, ten.ownerRef, state, tidPtr)
	mem := "4g"
	var relMB *int
	if ten.slotType == "RELEASE" {
		mem = fmt.Sprintf("%dm", gmReleaseLeaseMB)
		v := gmReleaseLeaseMB
		relMB = &v
	}
	spec := fmt.Sprintf(`{"env":{"QITS_TOKEN":"qits_tok_lease"},"image":"%s","limits":{"memory":"%s"},"user":"1000"}`, ten.image, mem)
	var detail *string
	if state == "QUEUED" {
		d := "target lab is not signed in: qits targets sign-in --target lab"
		detail = &d
	}
	var startedAt, endedAt *time.Time
	if state == "RUNNING" {
		t0 := gmT0
		startedAt = &t0
	}
	if state == "ENDED" {
		t0 := gmT0
		endedAt = &t0
	}
	p.execSQL(`
		update lease set
			work_key=$2, release_memory=$3, spec=$4::jsonb, spec_hash='spec-hash-1',
			detail=$5, started_at=$6, ended_at=$7
		where id=$1
	`, gmLeaseID, ten.workKey, relMB, spec, detail, startedAt, endedAt)
	if placed {
		p.execSQL(`insert into work_volume (owner_app, work_key, target_id, volume_name, created_at) values ($1,$2,$3,$4,$5)`,
			ten.app, ten.workKey, gmTargetID, "qits-system-runner-work-"+ten.workKey+"-00000000", gmT0)
	}
	p.env.Idp.GrantBearer(ten.bearer, ten.client, "qits:system")
	if state == "RUNNING" {
		p.connectRunner(6)
		// The consumers' new specs name their project (qits-4739). After the Hello, which sets these.
		p.execSQL(`update target set capabilities = capabilities || '{"projectSessions":true}'::jsonb where id=$1`, gmTargetID)
	}
	out := map[string]string{
		"authorization": ten.bearer,
		"leaseId":       gmLeaseID,
		"workKey":       ten.workKey,
		"ownerRef":      ten.ownerRef,
	}
	if placed {
		out["targetId"] = gmTargetID
	}
	return out
}

const (
	gmHolder       = "contract-holder"
	gmHolderBearer = "Bearer qits_tok_contract-holder"
	gmClaimant     = "contract-cli"
	gmHost         = "laptop"
)

// adhocLease is a person's ADHOC lease of qits-workspaces (qits-4754), claimed by claimant unless
// that is empty. The caller of the state is its holder, or else its owner app.
func (p *providerStates) adhocLease(state, claimant string, byHolder bool) map[string]string {
	p.execSQL(`
		insert into lease (id, slot_type, owner_app, owner_ref, work_key, state, spec, spec_hash, requested_at, holder)
		values ($1, 'ADHOC', $2, '17', 'ws-17', $3, $4::jsonb, 'spec-hash-1', $5, $6)
	`, gmLeaseID, tenantWorkspaces.app, state,
		fmt.Sprintf(`{"env":{"QITS_TOKEN":"qits_tok_lease"},"image":"%s","limits":{"memory":"4g"},"user":"1000"}`, gmWorkspaceImage),
		gmT0, gmHolder)
	if claimant != "" {
		p.execSQL(`update lease set claimant=$2, host=$3, claimed_at=$4, granted_at=$4, last_report_at=$4 where id=$1`,
			gmLeaseID, claimant, gmHost, gmT0)
	}
	switch state {
	case "RUNNING":
		p.execSQL(`update lease set started_at=$2 where id=$1`, gmLeaseID, gmT0)
	case "ENDING":
		p.execSQL(`update lease set ending_since=$2 where id=$1`, gmLeaseID, gmT0)
	case "ENDED":
		p.execSQL(`update lease set ended_at=$2, detail='the workspace was deleted' where id=$1`, gmLeaseID, gmT0)
	}
	out := map[string]string{"authorization": gmHolderBearer, "leaseId": gmLeaseID}
	if byHolder {
		p.env.Idp.GrantPerson(gmHolderBearer, gmHolder, "qits:admin")
		return out
	}
	p.env.Idp.GrantBearer(tenantWorkspaces.bearer, tenantWorkspaces.client, "qits:system")
	out["authorization"] = tenantWorkspaces.bearer
	return out
}

// nothingHeld is a signed-in tenant with no lease and no work volume.
func (p *providerStates) nothingHeld(param, value string) map[string]string {
	p.env.Idp.GrantBearer(tenantWorkspaces.bearer, tenantWorkspaces.client, "qits:system")
	return map[string]string{"authorization": tenantWorkspaces.bearer, param: value}
}

func (p *providerStates) aTargetOfferingReleaseMemory(held bool) map[string]string {
	p.seedTarget(gmTargetID, "lab", 6, gmRunnerClient, false)
	p.execSQL(`update target set max_release_memory=$2 where id=$1`, gmTargetID, gmReleasePool)
	if held {
		p.execSQL(`insert into work_volume (owner_app, work_key, target_id, volume_name, created_at) values ($1,$2,$3,$4,$5)`,
			tenantReleases.app, tenantReleases.workKey, gmTargetID, "qits-system-runner-work-"+tenantReleases.workKey+"-00000000", gmT0)
	}
	p.env.Idp.GrantBearer(tenantReleases.bearer, tenantReleases.client, "qits:system")
	p.connectRunner(6)
	return map[string]string{
		"authorization": tenantReleases.bearer,
		"targetId":      gmTargetID,
		"workKey":       tenantReleases.workKey,
	}
}

func (p *providerStates) anExitedReleaseLease() map[string]string {
	m := p.tenantLease(tenantReleases, "EXITED")
	p.execSQL(`
		update lease set
			started_at=$2, ended_at=$3, exit_code=137,
			oom_killed=true, oom_kills=1, oom_events=1
		where id=$1
	`, gmLeaseID, gmT0, gmT0.Add(90*time.Second))
	p.connectRunner(6)
	p.runner.OnDocker(dockerAnswer)
	return m
}

func (p *providerStates) aReleaseLeaseRunningCommand() map[string]string {
	m := p.tenantLease(tenantReleases, "RUNNING")
	p.execSQL(`update target set max_release_memory=$2 where id=$1`, gmTargetID, gmCommandReleasePool)
	p.execSQL(`
		insert into lease_exec (
			id, lease_id, work_key, argv, env_keys, secret_env,
			start_key, state, created_at, started_at
		) values ($1,$2,$3,'["mvn","-B","verify"]'::jsonb,'["MAVEN_OPTS","QITS_TOKEN"]'::jsonb,true,$4,'RUNNING',$5,$5)
	`, gmExecID, gmLeaseID, tenantReleases.workKey, gmExecKey, gmT0)
	p.runner.OnExec(execAnswer)
	m["execId"] = gmExecID
	return m
}

func (p *providerStates) aReleaseLeaseRunningCommandAfterEnded() map[string]string {
	m := p.aReleaseLeaseRunningCommand()
	p.execSQL(`
		insert into lease_exec (
			id, lease_id, work_key, argv, env_keys, secret_env,
			start_key, state, exit_code, created_at, started_at, ended_at
		) values ($1,$2,$3,'["true"]'::jsonb,'[]'::jsonb,false,$4,'EXITED',0,$5,$5,$6)
	`, gmEarlierExecID, gmLeaseID, tenantReleases.workKey, gmEarlierExecKey, gmT0.Add(-60*time.Second), gmT0.Add(-30*time.Second))
	return m
}

func (p *providerStates) aRunningReleaseLeaseReadOnlyGit() map[string]string {
	m := p.tenantLease(tenantReleases, "RUNNING")
	spec := fmt.Sprintf(`{"env":{"QITS_TOKEN":"qits_tok_lease"},"image":"%s","limits":{"memory":"%dm"},"mountPolicy":"GIT_READ_ONLY","user":"1000"}`,
		tenantReleases.image, gmReleaseLeaseMB)
	p.execSQL(`update lease set spec=$2::jsonb where id=$1`, gmLeaseID, spec)
	p.runner.OnExec(execAnswer)
	return m
}

func (p *providerStates) aStandingReleasePreparer() map[string]string {
	p.seedTarget(gmTargetID, "lab", 6, gmRunnerClient, false)
	p.execSQL(`update target set max_release_memory=$2 where id=$1`, gmTargetID, gmReleasePool)
	p.env.Idp.GrantBearer(tenantReleases.bearer, tenantReleases.client, "qits:system")
	specMap := map[string]any{
		"image": "registry.qits.wohlben.eu/qits/build-images/maven:2026.1",
		"user":  "1000",
		"env":   map[string]any{"QITS_TOKEN": "qits_tok_preparer"},
	}
	p.connectRunner(6)
	view, err := p.env.Targets.PutReleasePreparer(context.Background(), tenantReleases.app, specMap)
	if err != nil {
		p.t.Fatalf("put release preparer: %v", err)
	}
	leaseID := view.Leases[0].ID
	// Wait briefly for any queued Pass() triggered by PutReleasePreparer to settle before pinning RUNNING.
	time.Sleep(50 * time.Millisecond)
	p.execSQL(`
		update lease set
			state='RUNNING', target_id=$2, requested_at=$3, granted_at=$3, started_at=$3, detail=null
		where id=$1
	`, leaseID, gmTargetID, gmT0)
	p.execSQL(`update release_preparer set updated_at=$1 where id=1`, gmT0)
	return map[string]string{
		"authorization": tenantReleases.bearer,
		"targetId":      gmTargetID,
		"leaseId":       leaseID,
	}
}

func (p *providerStates) aTargetWithReleaseLease() map[string]string {
	p.seedTarget(gmTargetID, "lab", 6, gmRunnerClient, false)
	p.execSQL(`update target set max_release_memory=$2 where id=$1`, gmTargetID, gmReleasePool)
	p.connectRunner(6)
	p.seedReleaseLease(gmLeaseID, "rr-1-build", "rel-rr-1", gmReleaseLeaseMB, "GRANTED")
	p.seedReleaseLease(gmQueuedReleaseID, "rr-2-build", "rel-rr-2", gmQueuedReleaseMB, "QUEUED")
	return map[string]string{"targetId": gmTargetID}
}

func (p *providerStates) aTargetReportingUsage() map[string]string {
	m := p.aTargetWithReleaseLease()
	if err := p.runner.Send(map[string]any{
		"type":                 protocol.TypeUsage,
		"cpuBusyPercent":       42.5,
		"cpuCount":             16,
		"memoryTotalBytes":     int64(32) << 30,
		"memoryAvailableBytes": int64(20) << 30,
		"diskTotalBytes":       int64(512) << 30,
		"diskUsedBytes":        int64(200) << 30,
	}); err != nil {
		p.t.Fatalf("send usage: %v", err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if u, err := p.env.Targets.TargetsUsage(context.Background()); err == nil && len(u.Targets) == 1 && u.Targets[0].SampledAt != nil {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	return m
}

func (p *providerStates) seedReleaseLease(id, ownerRef, workKey string, mb int, state string) {
	// The runner is already connected, so an allocation pass may read the lease at any time,
	// and a half-written QUEUED lease fits and is granted: commit it whole.
	p.inTx(func() {
		placed := state != "QUEUED"
		var tidPtr *string
		if placed {
			tid := gmTargetID
			tidPtr = &tid
		}
		p.seedLease(id, "RELEASE", tenantReleases.app, ownerRef, state, tidPtr)
		spec := fmt.Sprintf(`{"env":{"QITS_TOKEN":"qits_tok_lease"},"image":"%s","limits":{"memory":"%dm"},"user":"1000"}`, gmReleaseImage, mb)
		var detail *string
		if !placed {
			d := fmt.Sprintf("no target has %d MB of release memory free", mb)
			detail = &d
		}
		p.execSQL(`update lease set work_key=$2, release_memory=$3, spec=$4::jsonb, spec_hash='spec-hash-1', detail=$5 where id=$1`,
			id, workKey, mb, spec, detail)
		if placed {
			p.execSQL(`insert into work_volume (owner_app, work_key, target_id, volume_name, created_at) values ($1,$2,$3,$4,$5)`,
				tenantReleases.app, workKey, gmTargetID, "qits-system-runner-work-"+workKey+"-00000000", gmT0)
		}
	})
}

func (p *providerStates) aTargetWithLittleMemory() map[string]string {
	p.aDeclaredTarget()
	p.execSQL(`update target set memory_total_bytes=$2, memory_reported_at=$3 where id=$1`, gmTargetID, int64(8)<<30, gmT0)
	return map[string]string{"targetId": gmTargetID}
}

func (p *providerStates) aConnectedTarget() map[string]string {
	p.seedTarget(gmTargetID, "lab", 4, gmRunnerClient, false)
	p.connectRunner(4)
	return map[string]string{"targetId": gmTargetID}
}

// aTargetAskedForByItsName is "a connected target" that holds a workspace lease and its volume. Its
// operations name the target as a person does.
func (p *providerStates) aTargetAskedForByItsName() map[string]string {
	p.aConnectedTarget()
	p.seedRunningLease(gmWorkspaceLeaseID, tenantWorkspaces.slotType, tenantWorkspaces.app, gmListedWorkspaceRef, tenantWorkspaces.workKey, tenantWorkspaces.image, "1000")
	return map[string]string{"target": "lab"}
}

// gmMaintenanceScheduleID is "a target with a maintenance schedule"'s Saturday night window.
const gmMaintenanceScheduleID = "00000000-0000-4000-8000-000000000020"

// aTargetInMaintenance is "a connected target" in maintenance (qits-3705): its ad hoc window
// started at gmT0, set by an-operator for "kernel upgrade", draining, with no end (until cleared),
// and already announced. No schedule.
func (p *providerStates) aTargetInMaintenance() map[string]string {
	params := p.aConnectedTarget()
	p.execSQL(`update target set
			maintenance_starts_at = $2, maintenance_reason = 'kernel upgrade', maintenance_leases = 'DRAIN',
			maintenance_set_by = 'an-operator', maintenance_set_at = $2, maintenance_announced_at = $2
		where id = $1`, gmTargetID, gmT0)
	return params
}

// aTargetWithAMaintenanceSchedule is "a target in maintenance" with one recurring window as well:
// Saturdays 22:00 to 06:00 Europe/Berlin for "nightly backups". The ad hoc window holds the target
// whatever the time of the replay, so every answer is the same.
func (p *providerStates) aTargetWithAMaintenanceSchedule() map[string]string {
	p.aTargetInMaintenance()
	p.execSQL(`insert into target_maintenance_schedule
			(id, target_id, days, start_time, end_time, zone, reason, created_by, created_at)
		values ($1, $2, '6', '22:00', '06:00', 'Europe/Berlin', 'nightly backups', 'an-operator', $3)`,
		gmMaintenanceScheduleID, gmTargetID, gmT0)
	return map[string]string{"targetId": gmTargetID, "scheduleId": gmMaintenanceScheduleID}
}

func (p *providerStates) aConnectedTargetWithLeases() map[string]string {
	p.aDeclaredTarget()
	p.connectRunner(6)
	p.seedRunningLease(gmDeskLeaseID, tenantWorkspaces.slotType, tenantWorkspaces.app, gmProjectID, "", tenantWorkspaces.image, "1000")
	p.execSQL(`update lease set reserved=true where id=$1`, gmDeskLeaseID)
	p.seedRunningLease(gmWorkspaceLeaseID, tenantWorkspaces.slotType, tenantWorkspaces.app, gmListedWorkspaceRef, tenantWorkspaces.workKey, tenantWorkspaces.image, "1000")
	return map[string]string{"targetId": gmTargetID}
}

// gmListedWorkspaceRef is the workspace lease's ownerRef where the qits CLI lists a target's leases:
// its pact holds every listed ownerRef to a uuid, and the workspaces tenant's "17" is none.
const gmListedWorkspaceRef = "00000000-0000-4000-8000-0000000000c2"

func (p *providerStates) seedRunningLease(id, slotType, app, ownerRef, workKey, image, user string) {
	tid := gmTargetID
	p.seedLease(id, slotType, app, ownerRef, "RUNNING", &tid)
	spec := fmt.Sprintf(`{"env":{"QITS_TOKEN":"qits_tok_lease"},"image":"%s","limits":{"memory":"4g"},"user":"%s"}`, image, user)
	var wk *string
	if workKey != "" {
		wk = &workKey
	}
	p.execSQL(`update lease set work_key=$2, spec=$3::jsonb, spec_hash='spec-hash-1', started_at=$4 where id=$1`, id, wk, spec, gmT0)
	if workKey != "" {
		p.execSQL(`insert into work_volume (owner_app, work_key, target_id, volume_name, created_at) values ($1,$2,$3,$4,$5)`,
			app, workKey, gmTargetID, "qits-system-runner-work-"+workKey+"-00000000", gmT0)
	}
}

func (p *providerStates) aClaudeSignInAwaitingCode() map[string]string {
	p.aConnectedTarget()
	view, err := p.env.SignIns.Start(gmTargetID, "claude", false)
	if err != nil {
		p.t.Fatalf("start sign-in: %v", err)
	}
	p.runner.AwaitFrame(p.t, 5*time.Second, func(e protocol.Envelope) bool {
		return e.Type == protocol.TypeSignIn && e.Raw["signInId"] == view.SignInID
	})
	if err := p.runner.Send(map[string]any{
		"type":     protocol.TypeSignInProgress,
		"signInId": view.SignInID,
		"harness":  "claude",
		"state":    "AWAITING_CODE",
		"url":      gmClaudeSignInURL,
	}); err != nil {
		p.t.Fatalf("send signInProgress: %v", err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		v, err := p.env.SignIns.Get(gmTargetID, view.SignInID)
		if err == nil && v.State == "AWAITING_CODE" {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	return map[string]string{"targetId": gmTargetID, "signInId": view.SignInID}
}

func (p *providerStates) aConnectedTargetWithLeaseContainer() map[string]string {
	p.aConnectedTarget()
	p.runner.OnDocker(dockerAnswer)
	p.seedRunningLease(gmLeaseID, tenantWorkspaces.slotType, tenantWorkspaces.app, tenantWorkspaces.ownerRef, tenantWorkspaces.workKey, tenantWorkspaces.image, "1000")
	p.execSQL(`
		insert into target_audit (id, at, actor, roles, target_id, lease_id, operation, resource, args, outcome, detail)
		values
			($1, $2, 'an-operator', 'qits:admin', $3, $4, 'DOCKER_LOGS', $5, '{"tail":200}', 'OK', null),
			($6, $7, 'an-operator', 'qits:admin', $3, null, 'DOCKER_LIST_CONTAINERS', null, null, 'OK', null)
	`, frozenID(3), gmT0.Add(60*time.Second), gmTargetID, gmLeaseID, gmLeaseContainer, frozenID(4), gmT0)
	return map[string]string{
		"targetId":      gmTargetID,
		"leaseId":       gmLeaseID,
		"containerName": gmLeaseContainer,
		"volumeName":    gmLeaseVolume,
	}
}

func (p *providerStates) aReleasedSlotImage() map[string]string {
	p.execSQL(`insert into warm_image (slot_type, package_name, version, image, updated_at) values ('WORKSPACE','qits/workspace',$1,$2,$3)`,
		gmWarmVersion, gmWorkspaceImage, gmT0)
	return map[string]string{}
}

type noopSink struct{}

func (noopSink) Write(string) {}
func (noopSink) IsOpen() bool { return true }

func (p *providerStates) anOpenExecTerminal() map[string]string {
	target, err := p.env.Reads.RequireRunningContainer(context.Background(), gmContainerID)
	if err != nil {
		p.t.Fatalf("require running container: %v", err)
	}
	created, err := p.env.Terminals.Create(terminal.Launch{
		Kind:          terminal.KindExec,
		ContainerID:   target.ID,
		ContainerName: target.Name,
		Shell:         "sh",
	}, "an-operator")
	if err != nil {
		p.t.Fatalf("create terminal: %v", err)
	}
	idStr := created.Session.View().ID
	_ = p.env.Terminals.Attach(uuid.MustParse(idStr), noopSink{}, func(int) {})
	return map[string]string{"terminalId": idStr}
}

func execAnswer(req map[string]any) map[string]any {
	op, _ := req["op"].(string)
	reqID, _ := req["requestId"].(string)
	switch op {
	case "START":
		return map[string]any{"type": protocol.TypeExecResult, "requestId": reqID, "status": "OK", "text": "", "more": false, "execs": []any{}}
	case "STATES":
		execs := []map[string]any{}
		if arr, ok := req["execIds"].([]any); ok {
			for _, id := range arr {
				execs = append(execs, map[string]any{"execId": id, "state": "RUNNING"})
			}
		}
		return map[string]any{"type": protocol.TypeExecResult, "requestId": reqID, "status": "OK", "text": "", "more": false, "execs": execs}
	case "CANCEL":
		return map[string]any{
			"type": protocol.TypeExecResult, "requestId": reqID, "status": "OK", "text": "", "more": false,
			"execs": []map[string]any{{"execId": req["execId"], "state": "CANCELLED", "exitCode": 143, "oomKilled": false, "detail": "cancelled"}},
		}
	case "LOG_PAGE":
		var off int64
		if f, ok := req["offset"].(float64); ok {
			off = int64(f)
		}
		return map[string]any{
			"type": protocol.TypeExecResult, "requestId": reqID, "status": "OK",
			"text": gmExecLog, "offset": off + int64(len(gmExecLog)), "more": false, "execs": []any{},
		}
	default:
		return map[string]any{"type": protocol.TypeExecResult, "requestId": reqID, "status": "ERROR", "detail": "unknown op"}
	}
}

func dockerAnswer(req map[string]any) map[string]any {
	op, _ := req["op"].(string)
	reqID, _ := req["requestId"].(string)
	name, _ := req["name"].(string)
	volumeRoot := "/var/lib/docker/volumes/" + gmLeaseVolume + "/_data"
	isContainer := name == gmLeaseContainer
	okResp := func(body string) map[string]any {
		return map[string]any{"type": protocol.TypeDockerResult, "requestId": reqID, "status": "OK", "body": body, "truncated": false}
	}
	notFound := func(what string) map[string]any {
		return map[string]any{"type": protocol.TypeDockerResult, "requestId": reqID, "status": "NOT_FOUND", "body": "no " + what + " " + name + " of this target"}
	}
	switch op {
	case "LIST_CONTAINERS":
		return okResp(`[{"Command":"\"sleep infinity\"","CreatedAt":"2026-01-01 00:00:00 +0000 UTC","ID":"` + gmLeaseContainerDockerID + `","Image":"` + gmWorkspaceImage + `","Labels":"qits.system.runner=` + gmTargetID + `,qits.system.runner.lease=` + gmLeaseID + `","LocalVolumes":"1","Mounts":"` + gmLeaseVolume + `","Names":"` + gmLeaseContainer + `","Networks":"bridge","Ports":"","RunningFor":"2 hours ago","Size":"0B","State":"running","Status":"Up 2 hours"}]`)
	case "INSPECT_CONTAINER":
		if !isContainer {
			return notFound("container")
		}
		return okResp(`{"Id":"` + gmLeaseContainerDockerID + `","Created":"2026-01-01T00:00:00Z","Name":"/` + gmLeaseContainer + `","State":{"Status":"running","Running":true,"OOMKilled":false,"ExitCode":0,"StartedAt":"2026-01-01T00:00:00Z"},"Config":{"Image":"` + gmWorkspaceImage + `","User":"1000","Env":["QITS_TOKEN=qits_tok_lease","PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin"],"Labels":{"qits.system.runner":"` + gmTargetID + `","qits.system.runner.lease":"` + gmLeaseID + `"}},"HostConfig":{"Memory":4294967296},"Mounts":[{"Type":"volume","Name":"` + gmLeaseVolume + `","Source":"` + volumeRoot + `","Destination":"/work","Driver":"local","Mode":"z","RW":true,"Propagation":""}]}`)
	case "LOGS":
		if !isContainer {
			return notFound("container")
		}
		return okResp("starting the workspace\nready on /work\n")
	case "EXEC":
		if !isContainer {
			return notFound("container")
		}
		return map[string]any{"type": protocol.TypeDockerResult, "requestId": reqID, "status": "OK", "body": "README.md\nsrc\n", "truncated": false, "exitCode": 0, "stderr": ""}
	case "STOP", "REMOVE":
		if !isContainer {
			return notFound("container")
		}
		return okResp(gmLeaseContainer)
	case "LIST_VOLUMES":
		return okResp(`[{"Availability":"N/A","Driver":"local","Group":"N/A","Labels":"qits.system.runner=` + gmTargetID + `","Links":"N/A","Mountpoint":"` + volumeRoot + `","Name":"` + gmLeaseVolume + `","Scope":"local","Size":"N/A","Status":"N/A","ownedBy":"label"}]`)
	case "INSPECT_VOLUME":
		if name != gmLeaseVolume {
			return notFound("volume")
		}
		return okResp(`{"CreatedAt":"2026-01-01T00:00:00Z","Driver":"local","Labels":{"qits.system.runner":"` + gmTargetID + `"},"Mountpoint":"` + volumeRoot + `","Name":"` + gmLeaseVolume + `","Options":null,"Scope":"local"}`)
	case "LOG_PAGE":
		if !isContainer {
			return notFound("container")
		}
		return okResp(gmStepLog)
	case "DISK_USAGE":
		return okResp(`{"types":[{"Type":"Images","TotalCount":"3","Active":"1","Size":"2.1GB","Reclaimable":"1.4GB (66%)"},{"Type":"Containers","TotalCount":"1","Active":"1","Size":"12kB","Reclaimable":"0B (0%)"},{"Type":"Local Volumes","TotalCount":"1","Active":"1","Size":"48MB","Reclaimable":"0B (0%)"},{"Type":"Build Cache","TotalCount":"0","Active":"0","Size":"0B","Reclaimable":"0B"}]}`)
	case "VOLUME_SIZES":
		return okResp(`{"volumes":[{"name":"` + gmLeaseVolume + `","ownedBy":"label","sizeBytes":48000000,"links":1}]}`)
	// The host cleanup ops (qits-4262), as a runner on a scope OWN target reports them.
	case "GC_IMAGES":
		return okResp(`{"dryRun":true,"examined":3,"bytesReclaimed":0,"removed":[{"id":"sha256:5d0da3dc976460b72c77d94c8a1ad043720b0416bfc16c52c45d4847e53fadb6","tags":[],"sizeBytes":187000000,"reason":"DANGLING"}],"kept":[{"id":"sha256:9b1f6c3e2a4d5f7081a2b3c4d5e6f708192a3b4c5d6e7f8091a2b3c4d5e6f708","tags":["` + gmWorkspaceImage + `"],"sizeBytes":2100000000,"reason":"IN_USE"},{"id":"sha256:0c7e2f9d8b6a5c4e3f2a1b0c9d8e7f6a5b4c3d2e1f0a9b8c7d6e5f4a3b2c1d0e","tags":["registry.qits.wohlben.eu/qits/workspace:2025.1"],"sizeBytes":2000000000,"reason":"OUT_OF_SCOPE"}],"failed":[],"scope":"OWN","targetId":"` + gmTargetID + `"}`)
	case "GC_VOLUMES":
		return okResp(`{"dryRun":true,"examined":1,"removedByReason":{},"keptByReason":{"OUT_OF_SCOPE":1},"removed":[],"kept":[{"name":"` + gmLeaseVolume + `","reason":"OUT_OF_SCOPE"}],"failed":[],"scope":"OWN","targetId":"` + gmTargetID + `"}`)
	case "GC_BUILD_CACHE":
		return okResp(`{"dryRun":true,"host":{"reclaimedBytes":0,"detail":"dry run: would prune down to 10737418240 bytes","error":null},"builders":[],"scope":"OWN","targetId":"` + gmTargetID + `"}`)
	default:
		return notFound("op")
	}
}
