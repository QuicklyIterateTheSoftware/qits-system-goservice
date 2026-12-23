package targets_test

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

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
		c.Targets.LoginIssuesExpiryWarning = 72 * time.Hour
	}, func(q *store.Queries, cfg config.TargetsConfig) *targets.LoginIssues {
		li = targets.NewLoginIssues(q, cfg, desk, egress, nil)
		return li
	})
	return &leaseLoginRig{leaseRig: r, desk: desk, egress: egress, li: li}
}

func (r *leaseLoginRig) sweep(at time.Time) {
	r.t.Helper()
	if err := r.li.Sweep(r.ctx, at, r.reg.Connected, r.reg.RenewsSignIn); err != nil {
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
		if err := li.Sweep(r.ctx, time.Now().Add(time.Hour), r.reg.Connected, r.reg.RenewsSignIn); err != nil {
			t.Fatalf("sweep: %v", err)
		}
	}
	if n, _ := r.q.ListLoginIssueSightings(r.ctx); len(n) != 0 {
		t.Fatalf("a disabled sweep recorded %d sightings", len(n))
	}
}

// sharedLogin is a usable shared login that expires at end; the zero time is no date.
func sharedLogin(end time.Time) *peers.EgressClaudeState {
	st := &peers.EgressClaudeState{Held: true, Usable: true}
	if !end.IsZero() {
		st.RefreshExpiresAt = &end
	}
	return st
}

// qits-4997: the shared login's issue is filed the warning time before it expires, once, and stays
// open until the expiry is outside that time.
func TestLeaseTheSharedLoginsExpiryIsWarnedOfEarly(t *testing.T) {
	r := leaseLoginIssuesRig(t)
	r.connect(r.target("lab", 0))
	end := time.Date(2026, 12, 28, 5, 50, 31, 0, time.UTC)
	due := end.Add(-72 * time.Hour)
	r.egress.state = sharedLogin(end)

	r.sweep(due.Add(-time.Second))
	if n, _ := r.q.ListLoginIssueSightings(r.ctx); len(n) != 0 {
		t.Fatalf("a login outside the warning time was sighted: %+v", n)
	}
	// Exactly the warning time away counts, and the confirm time applies.
	r.sweep(due)
	r.sweep(due.Add(5*time.Minute - time.Second))
	if len(r.desk.opened) != 0 {
		t.Fatalf("filed inside the confirmation: %v", r.desk.opened)
	}
	r.sweep(due.Add(5 * time.Minute))
	r.sweep(due.Add(6 * time.Minute))
	want := "qits|Shared claude login expires on 2026-12-28|" +
		"Run `qits targets sign-in --target lab --harness claude --renew`. " +
		"The shared claude login in qits-egress expires on 2026-12-28 05:50:31 UTC. Agents stop then."
	if len(r.desk.opened) != 1 || r.desk.opened[0] != want {
		t.Fatalf("filed %q, want one %q", r.desk.opened, want)
	}
	open, _ := r.q.ListOpenLoginIssues(r.ctx)
	if len(open) != 1 || open[0].Subject != "egress:claude" {
		t.Fatalf("open = %+v", open)
	}

	// Healthy but still inside the warning time, failing, and past its end: it stays the one open issue.
	r.sweep(end.Add(-time.Hour))
	refresh := "invalid_grant"
	r.egress.state.LastRefreshError = &refresh
	r.sweep(end.Add(-time.Minute))
	r.egress.state.LastRefreshError = nil
	r.sweep(end.Add(time.Minute))
	later := end.Add(73 * time.Hour)
	r.egress.state = sharedLogin(later)
	r.sweep(later.Add(-72 * time.Hour))
	if len(r.desk.resolved) != 0 || len(r.desk.opened) != 1 {
		t.Fatalf("resolved %v, opened %d; want it to stay open", r.desk.resolved, len(r.desk.opened))
	}
	r.egress.state = sharedLogin(end.Add(30 * 24 * time.Hour))
	r.sweep(end.Add(2 * time.Minute))
	if len(r.desk.resolved) != 1 || !strings.HasPrefix(r.desk.resolved[0], "qits-1|") {
		t.Fatalf("resolved = %v", r.desk.resolved)
	}
}

// A sighting ends with a healthy reading: a renewal inside the confirm time files nothing.
func TestLeaseARenewalInsideTheConfirmTimeFilesNothing(t *testing.T) {
	r := leaseLoginIssuesRig(t)
	t0 := time.Now().UTC()
	r.egress.state = sharedLogin(t0.Add(time.Hour))
	r.sweep(t0)
	r.egress.state = sharedLogin(t0.Add(30 * 24 * time.Hour))
	r.sweep(t0.Add(time.Minute))
	r.egress.state = sharedLogin(t0.Add(time.Hour))
	r.sweep(t0.Add(6 * time.Minute))
	if len(r.desk.opened) != 0 {
		t.Fatalf("filed %v", r.desk.opened)
	}
}

// No date, or the warning turned off, warns of nothing and resolves what was open.
func TestLeaseNoExpiryOrNoWarningTimeWarnsOfNothing(t *testing.T) {
	r := leaseLoginIssuesRig(t)
	cfg := config.TargetsConfig{LoginIssuesEnabled: true, LoginIssuesConfirm: 5 * time.Minute, LoginIssuesProjectSlug: "qits"}
	off := targets.NewLoginIssues(r.q, cfg, r.desk, r.egress, nil)
	t0 := time.Now().UTC()
	for name, c := range map[string]struct {
		li    *targets.LoginIssues
		state *peers.EgressClaudeState
	}{
		"no date":     {r.li, sharedLogin(time.Time{})},
		"warning off": {off, sharedLogin(t0.Add(time.Hour))},
	} {
		opened, resolved := len(r.desk.opened), len(r.desk.resolved)
		for _, at := range []time.Duration{0, 10 * time.Minute} {
			r.egress.state = c.state
			if err := c.li.Sweep(r.ctx, t0.Add(at), r.reg.Connected, r.reg.RenewsSignIn); err != nil {
				t.Fatal(err)
			}
		}
		if len(r.desk.opened) != opened {
			t.Errorf("%s: filed %v", name, r.desk.opened)
		}
		r.egress.state = sharedLogin(t0.Add(time.Hour))
		r.sweep(t0)
		r.sweep(t0.Add(5 * time.Minute))
		r.egress.state = c.state
		if err := c.li.Sweep(r.ctx, t0.Add(6*time.Minute), r.reg.Connected, r.reg.RenewsSignIn); err != nil {
			t.Fatal(err)
		}
		if len(r.desk.opened) != opened+1 || len(r.desk.resolved) != resolved+1 {
			t.Errorf("%s: opened %v, resolved %v", name, r.desk.opened, r.desk.resolved)
		}
	}
}

// The command names a registered, connected target that runs agents, one whose runner can renew
// first, then the first by name.
func TestLeaseTheSharedLoginsIssueNamesATargetToSignInOn(t *testing.T) {
	r := leaseLoginIssuesRig(t)
	t0 := time.Now().UTC()
	filed := func() string {
		t.Helper()
		r.egress.state = &peers.EgressClaudeState{Held: false}
		r.sweep(t0)
		r.sweep(t0.Add(5 * time.Minute))
		desc := strings.SplitN(r.desk.opened[len(r.desk.opened)-1], "|", 3)[2]
		r.egress.state = sharedLogin(time.Time{})
		r.sweep(t0.Add(6 * time.Minute))
		if open, _ := r.q.ListOpenLoginIssues(r.ctx); len(open) != 0 {
			t.Fatalf("still open: %+v", open)
		}
		return desc
	}
	renews := protocol.Hello{RunnerVersion: leasePin, CapabilityVersion: protocol.CapabilityVersion, Slots: 4,
		Capabilities: map[string]any{"docker": true, "renewsSignIn": true}}

	r.target("a-offline", 0)
	ciOnly := r.target("a-ci-only", 0)
	r.exec("update target set max_workspace=0, max_desk=0 where id=$1", ciOnly)
	r.connectWith(ciOnly, renews)
	unregistered := r.target("a-unregistered", 0)
	r.connectWith(unregistered, renews)
	r.exec("update target set registered_at=null where id=$1", unregistered)
	if got := filed(); strings.Contains(got, "--target a-") || !strings.HasPrefix(got, "First connect a target") ||
		!strings.Contains(got, "`qits targets sign-in --harness claude`") || !strings.HasSuffix(got, "is missing or unusable.") {
		t.Errorf("with no target to sign in on: %q", got)
	}
	r.connect(r.target("c-old", 0))
	r.connect(r.target("b-old", 0))
	if got := filed(); !strings.HasPrefix(got, "Run `qits targets sign-in --target b-old --harness claude --renew`. ") {
		t.Errorf("with old runners only: %q", got)
	}
	r.connectWith(r.target("z-new", 0), renews)
	r.connectWith(r.target("y-new", 0), renews)
	if got := filed(); !strings.HasPrefix(got, "Run `qits targets sign-in --target y-new --harness claude --renew`. ") {
		t.Errorf("with a runner that renews: %q", got)
	}
}

// qits-projects refuses an issue description above 280 characters: only the refresh error is cut.
func TestLeaseALoginIssuesDescriptionFitsWhateverTheRefreshError(t *testing.T) {
	r := leaseLoginIssuesRig(t)
	refresh := "invalid_grant:\n\t" + strings.Repeat("ü", 1000)
	t0 := time.Now().UTC()
	r.egress.state = &peers.EgressClaudeState{Held: true, Usable: true, LastRefreshError: &refresh}
	r.sweep(t0)
	r.sweep(t0.Add(5 * time.Minute)) // no target
	r.egress.state = sharedLogin(time.Time{})
	r.sweep(t0.Add(6 * time.Minute))

	// Names from before qits-4999 have up to 64 characters.
	long := "l" + strings.Repeat("o", 62) + "g"
	lab := r.target(long, 0)
	r.connect(lab)
	r.login(lab, "ABSENT")
	r.egress.state = &peers.EgressClaudeState{Held: true, Usable: true, LastRefreshError: &refresh}
	r.sweep(t0.Add(7 * time.Minute))
	r.sweep(t0.Add(12 * time.Minute))

	if len(r.desk.opened) != 3 {
		t.Fatalf("filed %d, want 3: %q", len(r.desk.opened), r.desk.opened)
	}
	for _, o := range r.desk.opened {
		if n := utf8.RuneCountInString(strings.SplitN(o, "|", 3)[2]); n > 280 {
			t.Errorf("%d characters: %q", n, o)
		}
	}
	for _, shared := range []string{r.desk.opened[0], r.desk.opened[1]} {
		if !strings.Contains(shared, "refresh failed: invalid_grant: üü") || !strings.HasSuffix(shared, "ü…") {
			t.Errorf("the shared login's issue = %q", shared)
		}
	}
	if !strings.Contains(r.desk.opened[1], "`qits targets sign-in --target "+long+" --harness claude --renew`") {
		t.Errorf("the command was cut: %q", r.desk.opened[1])
	}
	if !strings.HasSuffix(r.desk.opened[2], "`qits targets sign-in --target "+long+" --harness claude`") {
		t.Errorf("the target's command was cut: %q", r.desk.opened[2])
	}
}
