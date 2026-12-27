package targets_test

import (
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"qits.wohlben.eu/qits-system-goservice/internal/config"
	"qits.wohlben.eu/qits-system-goservice/internal/protocol"
	"qits.wohlben.eu/qits-system-goservice/internal/runner"
	"qits.wohlben.eu/qits-system-goservice/internal/syserr"
	"qits.wohlben.eu/qits-system-goservice/internal/targets"
	"qits.wohlben.eu/qits-system-goservice/internal/testkit"
)

// The edges of declaring and registering a target: a service that cannot render install lines,
// an identity provider that cannot be reached, a reserve that does not parse.

func TestLeaseWithoutADomainNoTargetIsDeclaredRotatedOrRegistered(t *testing.T) {
	r := leaseNewRig(t, func(c *config.Config) {
		c.Domain = ""
		c.Targets.NodeMemoryReserve = "bogus"
	}, nil)
	_, err := r.svc.CreateTarget(r.ctx, targets.CreateTargetInput{Name: "lab"})
	leaseWant(t, err, 503, "")
	lab := r.target("lab", 0)
	_, err = r.svc.RotateRegistrationToken(r.ctx, lab, nil)
	leaseWant(t, err, 503, "")
	r.exec("update target set registration_token_subject='sub-lab' where id=$1", lab)
	_, err = r.svc.RegisterTarget(r.ctx, lab, "sub-lab", nil)
	leaseWant(t, err, 503, "")

	// A reserve that does not parse falls back to the default 2 GiB.
	v, err := r.svc.GetTargetView(r.ctx, lab)
	if err != nil || v.Memory.NodeMemoryReserveBytes != targets.DefaultNodeMemoryReserve {
		t.Fatalf("reserve = %d, %v", v.Memory.NodeMemoryReserveBytes, err)
	}
}

func TestLeaseARefusingIdentityProviderCommissionsNothing(t *testing.T) {
	down := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		// 403 is not retried, so the commissioner gives up at once.
		http.Error(w, "identity provider refuses", http.StatusForbidden)
	}))
	t.Cleanup(down.Close)
	r := leaseNewRig(t, func(c *config.Config) { c.IdpURL = down.URL + "/idp" }, nil)
	_, err := r.svc.CreateTarget(r.ctx, targets.CreateTargetInput{Name: "lab"})
	if err == nil {
		t.Fatal("a declare without the identity provider passed")
	}
	if rows, _ := r.svc.ListTargets(r.ctx); len(rows) != 0 {
		t.Fatalf("a failed commission stored %d targets", len(rows))
	}
	lab := r.target("lab", 0)
	if _, err := r.svc.RotateRegistrationToken(r.ctx, lab, nil); err == nil {
		t.Fatal("a rotation without the identity provider passed")
	}
	r.exec("update target set registration_token_subject='sub-lab' where id=$1", lab)
	if _, err := r.svc.RegisterTarget(r.ctx, lab, "sub-lab", nil); err == nil {
		t.Fatal("a registration without the identity provider passed")
	}
	if _, err := r.svc.PatchTarget(r.ctx, lab, targets.PatchTargetInput{GitMirror: leasePtr(true)}); err == nil {
		t.Fatal("a mirror without its client passed")
	}
	if r.targetRow(lab).GitMirror {
		t.Fatal("the mirror was turned on without its client")
	}
	// Nothing to reap when the identity provider cannot list.
	r.svc.CommissionReconcileTick(r.ctx)
}

// A target registered for the first time and never quarantined awaits its first health check.
func TestLeaseAFirstRegistrationQuarantinesUntilTheFirstCheck(t *testing.T) {
	r := leaseNewRig(t, nil, nil)
	reg, err := r.svc.CreateTarget(r.ctx, targets.CreateTargetInput{Name: "lab"})
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	r.exec("update target set quarantined_at=null, quarantine_reason=null where id=$1", reg.Target.ID)
	sub := *r.targetRow(reg.Target.ID).RegistrationTokenSubject
	if _, err := r.svc.RegisterTarget(r.ctx, reg.Target.ID, sub, nil); err != nil {
		t.Fatalf("register: %v", err)
	}
	row := r.targetRow(reg.Target.ID)
	if row.QuarantinedAt == nil || *row.QuarantineReason != targets.AwaitingFirstHealthCheck {
		t.Fatalf("after registration = %v %v", row.QuarantinedAt, row.QuarantineReason)
	}
	// The registration token is spent: the same subject no longer registers.
	_, err = r.svc.RegisterTarget(r.ctx, reg.Target.ID, sub, nil)
	leaseWant(t, err, 409, syserr.AlreadyRegistered)
}

// A target's own reserve bounds the release memory it may offer.
func TestLeaseATargetsOwnReserveBoundsItsReleaseMemory(t *testing.T) {
	r := leaseNewRig(t, nil, nil)
	lab := r.target("lab", 0)
	r.exec("update target set memory_total_bytes=$2 where id=$1", lab, 16*leaseGiB)
	if _, err := r.svc.PatchTarget(r.ctx, lab, targets.PatchTargetInput{NodeMemoryReserveBytes: leasePtr(8 * leaseGiB), HasNodeMemoryReserve: true}); err != nil {
		t.Fatalf("reserve: %v", err)
	}
	// 16 GiB less its 8 GiB reserve is 8192 MB.
	_, err := r.svc.PatchTarget(r.ctx, lab, targets.PatchTargetInput{ReleaseMemory: leasePtr(8193), HasReleaseMemory: true})
	leaseWant(t, err, 400, syserr.ReleaseMemoryExceedsMemory)
	if _, err := r.svc.PatchTarget(r.ctx, lab, targets.PatchTargetInput{ReleaseMemory: leasePtr(8192), HasReleaseMemory: true}); err != nil {
		t.Fatalf("offer within the reserve: %v", err)
	}
}

// ReleaseIsolationTest: a mount policy is refused only where the target is known not to isolate.
func TestLeaseAMountPolicyIsRefusedOnlyWhereTheTargetCannotIsolate(t *testing.T) {
	r := leaseNewRig(t, nil, nil)
	old := r.target("old", 8000)
	r.connect(old)
	r.exec(`update target set capabilities='{"releaseIsolation":false}' where id=$1`, old)
	if _, _, err := r.svc.HoldWorkVolume(r.ctx, leaseRelease, "rel-rr-1", &old, false, nil); err != nil {
		t.Fatalf("hold: %v", err)
	}
	isolated := func(ref, wk string, pin *string) error {
		in := leaseReleaseIn(ref, wk, 0)
		in.Spec = map[string]any{"image": leaseImage, "mountPolicy": "GIT_READ_ONLY"}
		in.PinTargetID = pin
		_, err := r.svc.CreateLease(r.ctx, leaseRelease, in)
		return err
	}
	// Its work volume is on a target without isolation.
	leaseWant(t, isolated("rel-rr-1-a", "rel-rr-1", nil), 409, syserr.ReleaseIsolationUnsupported)
	// Nowhere known yet, or pinned to a target that does not exist: it waits.
	if err := isolated("rel-rr-2-a", "rel-rr-2", nil); err != nil {
		t.Fatalf("an unplaced isolated lease: %v", err)
	}
	if err := isolated("rel-rr-3-a", "rel-rr-3", leasePtr("00000000-0000-4000-8000-000000000999")); err != nil {
		t.Fatalf("pinned to an unknown target: %v", err)
	}
	// Requires on a pin that does not exist: it waits too.
	in := leaseReleaseIn("rel-rr-4-a", "rel-rr-4", 0)
	in.Requires = []string{"kvm"}
	in.PinTargetID = leasePtr("00000000-0000-4000-8000-000000000998")
	if _, err := r.svc.CreateLease(r.ctx, leaseRelease, in); err != nil {
		t.Fatalf("requires on an unknown pin: %v", err)
	}
}

// A preparer grows with no idle floor of its own; a rolled preparer spec reaches its runner.
func TestLeaseAPreparerGrowsWithoutAFloorAndItsSpecIsPushed(t *testing.T) {
	r := leaseNewRig(t, nil, nil)
	lab := r.target("lab", 300)
	s := r.connect(lab)
	if _, err := r.svc.PutReleasePreparer(r.ctx, leaseRelease, leaseSpec()); err != nil {
		t.Fatalf("put: %v", err)
	}
	v, _ := r.svc.GetReleasePreparer(r.ctx)
	prep := v.Leases[0].ID
	r.exec("update lease set state='RUNNING', target_id=$2, granted_at=now(), started_at=now() where id=$1", prep, lab)
	// 300 MB asked of a target offering 300: it fits only because a preparer keeps no idle floor.
	if _, err := r.svc.ResizeLease(r.ctx, prep, leaseRelease, leasePtr(300)); err != nil {
		t.Fatalf("preparer growth: %v", err)
	}
	s.clear()
	spec := leaseSpec()
	spec["env"] = map[string]any{"STEP": "2"}
	if _, err := r.svc.PutReleasePreparer(r.ctx, leaseRelease, spec); err != nil {
		t.Fatalf("put again: %v", err)
	}
	if s.last(protocol.TypeEstate) == nil {
		t.Fatal("the rolled preparer spec was not pushed")
	}
}

func TestLeaseAServiceWithoutALoggerAndTheDroppedStore(t *testing.T) {
	pool := testkit.OpenDB(t)
	cfg := config.FromEnv()
	reg := runner.NewRegistry(time.Minute, time.Minute, time.Minute, nil, slog.Default())
	svc := targets.NewService(pool.Pool, cfg, reg, nil, nil, nil, nil, nil, runner.NewAddresses(cfg), runner.NewPins(cfg),
		nil, nil, nil, targets.NewEvents(nil, nil, nil), nil, nil)
	t.Cleanup(svc.Close)
	svc.ResetInMemory()
	dropped := targets.NewDBDroppedStore(svc.Queries())
	if _, err := dropped.GetDroppedAt(t.Context(), "00000000-0000-4000-8000-000000000999"); err == nil {
		t.Fatal("the dropped time of an unknown target was read")
	}
	if err := svc.ProbeLogin(t.Context(), "nope"); err == nil || !strings.Contains(err.Error(), "nope") {
		t.Fatalf("probe of an unknown target = %v", err)
	}
}

// The audit of one lease leaves out the other leases' rows of its target.
func TestLeaseTheAuditOfOneLeaseLeavesTheOthersOut(t *testing.T) {
	r := leaseNewRig(t, nil, nil)
	lab := r.target("lab", 0)
	a, b := "00000000-0000-4000-8000-0000000000a1", "00000000-0000-4000-8000-0000000000b1"
	r.svc.RecordAudit(r.ctx, "an-operator", "qits:admin", &lab, &a, "LEASE_END", nil, map[string]string{"reason": "x"}, "ENDED", "")
	r.svc.RecordAudit(r.ctx, "an-operator", "qits:admin", &lab, &b, "LEASE_END", nil, nil, "ENDED", "detail")
	rows, err := r.svc.ListAudit(r.ctx, &lab, &a, 10)
	if err != nil || len(rows) != 1 || *rows[0].LeaseID != a {
		t.Fatalf("a's audit = %+v, %v", rows, err)
	}
	if all, _ := r.svc.ListAudit(r.ctx, &lab, leasePtr(""), 10); len(all) != 2 {
		t.Fatalf("an empty lease filter = %d rows", len(all))
	}
}
