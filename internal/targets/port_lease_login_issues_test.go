package targets_test

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"qits.wohlben.eu/qits-system-goservice/internal/config"
	"qits.wohlben.eu/qits-system-goservice/internal/peers"
	"qits.wohlben.eu/qits-system-goservice/internal/protocol"
	"qits.wohlben.eu/qits-system-goservice/internal/store"
	"qits.wohlben.eu/qits-system-goservice/internal/targets"
)

// Login issues, ported from the retired Java LoginIssuesTest and LoginIssueTextTest (the
// service-level parts; LoginIssueDoorsTest's HTTP doors are qits-projects' and qits-egress'
// clients, in internal/peers).

type leaseDesk struct {
	mu       sync.Mutex
	opened   []string // "project|title|description"
	resolved []string // "issue|reason"
	refuse   bool
	n        int
}

func (d *leaseDesk) OpenIssue(_ context.Context, project, title, description string) (string, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.refuse {
		return "", errors.New("qits-projects is down")
	}
	d.n++
	d.opened = append(d.opened, project+"|"+title+"|"+description)
	return fmt.Sprintf("%s-%d", project, d.n), nil
}

func (d *leaseDesk) ResolveIssue(_ context.Context, id, reason string) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.refuse {
		return errors.New("qits-projects is down")
	}
	d.resolved = append(d.resolved, id+"|"+reason)
	return nil
}

type leaseEgress struct {
	state *peers.EgressClaudeState
	err   error
}

func (e *leaseEgress) ClaudeCredential(context.Context) (*peers.EgressClaudeState, error) {
	return e.state, e.err
}

type leaseLoginRig struct {
	*leaseRig
	desk   *leaseDesk
	egress *leaseEgress
	li     *targets.LoginIssues
}

func leaseLoginIssuesRig(t *testing.T) *leaseLoginRig {
	desk := &leaseDesk{}
	egress := &leaseEgress{}
	var li *targets.LoginIssues
	r := leaseNewRig(t, func(c *config.Config) {
		c.Targets.LoginIssuesEnabled = true
		c.Targets.LoginIssuesConfirm = 5 * time.Minute
		c.Targets.LoginIssuesProjectSlug = "qits"
	}, func(q *store.Queries, cfg config.TargetsConfig) *targets.LoginIssues {
		li = targets.NewLoginIssues(q, cfg, desk, egress, nil)
		return li
	})
	return &leaseLoginRig{leaseRig: r, desk: desk, egress: egress, li: li}
}

func (r *leaseLoginRig) sweep(at time.Time) {
	r.t.Helper()
	if err := r.li.Sweep(r.ctx, at, r.reg.Connected); err != nil {
		r.t.Fatalf("sweep: %v", err)
	}
}

func (r *leaseLoginRig) login(targetID, claude string) {
	r.svc.OnLoginState(r.ctx, targetID, protocol.LoginState{Claude: claude, Kimi: "UNKNOWN"})
}

// anAbsentClaudeLoginFilesOneIssueCitingTheCommandAndResolvesOnTheFirstPresent;
// absentOnTwoProbesTheConfirmationApartFilesExactlyOneIssue;
// oneAbsentProbeBetweenPresentOnesFilesNothingHoweverLongItIsRead.
func TestLeaseAnAbsentLoginFilesOneIssueAndResolvesOnPresent(t *testing.T) {
	r := leaseLoginIssuesRig(t)
	if r.svc.LoginIssues() != r.li {
		t.Fatal("the service does not hand out its login issues")
	}
	lab := r.target("lab", 0)
	r.connect(lab)
	t0 := time.Now().UTC()

	// One absent reading between present ones files nothing, however long apart.
	r.login(lab, "ABSENT")
	r.sweep(t0)
	r.login(lab, "PRESENT")
	r.sweep(t0.Add(time.Minute))
	r.login(lab, "ABSENT")
	r.sweep(t0.Add(time.Hour))
	if len(r.desk.opened) != 0 {
		t.Fatalf("filed %v", r.desk.opened)
	}
	// Absent past the confirmation: exactly one issue, citing the command.
	r.sweep(t0.Add(time.Hour + 4*time.Minute))
	if len(r.desk.opened) != 0 {
		t.Fatal("filed inside the confirmation")
	}
	r.sweep(t0.Add(time.Hour + 5*time.Minute))
	r.sweep(t0.Add(time.Hour + 6*time.Minute))
	if len(r.desk.opened) != 1 {
		t.Fatalf("filed %d issues, want 1", len(r.desk.opened))
	}
	parts := strings.Split(r.desk.opened[0], "|")
	if parts[0] != "qits" || parts[1] != "Target lab: claude login absent" ||
		!strings.HasSuffix(parts[2], "qits targets sign-in --target lab --harness claude`") {
		t.Fatalf("the issue = %q", r.desk.opened[0])
	}
	// Present again: resolved, once.
	r.login(lab, "PRESENT")
	r.sweep(t0.Add(2 * time.Hour))
	r.sweep(t0.Add(3 * time.Hour))
	if len(r.desk.resolved) != 1 || !strings.HasPrefix(r.desk.resolved[0], "qits-1|claude login on target lab is present again") {
		t.Fatalf("resolved = %v", r.desk.resolved)
	}
}

// aDisconnectedTargetFilesNothingAndADeletedOnesIssueResolves; aTargetThatRunsOnlyCiFilesNothing.
func TestLeaseADisconnectedOrCiOnlyTargetFilesNothingAndADeletedOneResolves(t *testing.T) {
	r := leaseLoginIssuesRig(t)
	lab := r.target("lab", 0)
	offline := r.target("offline", 0)
	ciOnly := r.target("ci-only", 0)
	r.connect(lab)
	r.connect(ciOnly)
	r.exec("update target set max_workspace=0, max_desk=0 where id=$1", ciOnly)
	t0 := time.Now().UTC()
	for _, id := range []string{lab, offline, ciOnly} {
		r.login(id, "ABSENT")
	}
	r.sweep(t0)
	r.sweep(t0.Add(10 * time.Minute))
	if len(r.desk.opened) != 1 || !strings.Contains(r.desk.opened[0], "Target lab:") {
		t.Fatalf("filed = %v, want lab's alone", r.desk.opened)
	}
	if err := r.svc.DeleteTarget(r.ctx, lab); err != nil {
		t.Fatalf("delete: %v", err)
	}
	if len(r.desk.resolved) != 1 || !strings.Contains(r.desk.resolved[0], "target lab was deleted") {
		t.Fatalf("resolved = %v", r.desk.resolved)
	}
	// Login issues of nothing are safe to tell.
	var none *targets.LoginIssues
	none.TargetDeleted(r.ctx, lab, "lab")
}

// aDeadEgressLoginIsOneIssue / aDeadEgressLoginForOnePassFilesNothing /
// aDeadEgressLoginSustainedForTheConfirmationFilesOneIssue / theEgressIssueResolvesOnlyOnAUsableLogin.
func TestLeaseADeadEgressLoginSustainedFilesOneIssue(t *testing.T) {
	r := leaseLoginIssuesRig(t)
	t0 := time.Now().UTC()
	refresh := "invalid_grant"
	r.egress.state = &peers.EgressClaudeState{Held: true, Usable: true, LastRefreshError: &refresh}
	r.sweep(t0)
	if len(r.desk.opened) != 0 {
		t.Fatal("one dead pass filed an issue")
	}
	r.sweep(t0.Add(5 * time.Minute))
	if len(r.desk.opened) != 1 || !strings.Contains(r.desk.opened[0], "qits-egress: claude login unavailable") ||
		!strings.Contains(r.desk.opened[0], "refresh failed: invalid_grant") {
		t.Fatalf("filed = %v", r.desk.opened)
	}
	// Held but unusable is still dead; usable again resolves.
	r.egress.state = &peers.EgressClaudeState{Held: true, Usable: false}
	r.sweep(t0.Add(6 * time.Minute))
	if len(r.desk.resolved) != 0 {
		t.Fatal("an unusable login resolved the issue")
	}
	r.egress.err = errors.New("egress down")
	r.sweep(t0.Add(7 * time.Minute))
	r.egress.err = nil
	r.egress.state = &peers.EgressClaudeState{Held: true, Usable: true}
	r.sweep(t0.Add(8 * time.Minute))
	if len(r.desk.resolved) != 1 || !strings.Contains(r.desk.resolved[0], "healthy again") {
		t.Fatalf("resolved = %v", r.desk.resolved)
	}
}

// anIssueQitsProjectsCouldNotTakeIsFiledOnTheNextPass.
func TestLeaseAnIssueQitsProjectsCouldNotTakeIsFiledOnTheNextPass(t *testing.T) {
	r := leaseLoginIssuesRig(t)
	r.egress.state = &peers.EgressClaudeState{Held: false}
	t0 := time.Now().UTC()
	r.sweep(t0)
	r.desk.refuse = true
	r.sweep(t0.Add(5 * time.Minute))
	if len(r.desk.opened) != 0 {
		t.Fatal("a refused filing was recorded")
	}
	r.desk.refuse = false
	r.sweep(t0.Add(6 * time.Minute))
	if len(r.desk.opened) != 1 {
		t.Fatalf("filed %d on the next pass, want 1", len(r.desk.opened))
	}
	// A resolution qits-projects refuses is tried again.
	r.egress.state = &peers.EgressClaudeState{Held: true, Usable: true}
	r.desk.refuse = true
	r.sweep(t0.Add(7 * time.Minute))
	r.desk.refuse = false
	r.sweep(t0.Add(8 * time.Minute))
	if len(r.desk.resolved) != 1 {
		t.Fatalf("resolved %d, want 1", len(r.desk.resolved))
	}
}

// Disabled, or without qits-projects, a sweep does nothing.
func TestLeaseLoginIssuesDisabledDoNothing(t *testing.T) {
	r := leaseLoginIssuesRig(t)
	off := targets.NewLoginIssues(r.q, config.TargetsConfig{}, r.desk, r.egress, nil)
	noDesk := targets.NewLoginIssues(r.q, config.TargetsConfig{LoginIssuesEnabled: true}, nil, r.egress, nil)
	r.egress.state = &peers.EgressClaudeState{}
	for _, li := range []*targets.LoginIssues{off, noDesk} {
		if err := li.Sweep(r.ctx, time.Now().Add(time.Hour), r.reg.Connected); err != nil {
			t.Fatalf("sweep: %v", err)
		}
	}
	if n, _ := r.q.ListLoginIssueSightings(r.ctx); len(n) != 0 {
		t.Fatalf("a disabled sweep recorded %d sightings", len(n))
	}
}
