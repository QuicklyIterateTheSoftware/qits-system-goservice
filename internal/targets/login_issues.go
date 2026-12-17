package targets

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"qits.wohlben.eu/qits-integrations-golib/ids"
	"qits.wohlben.eu/qits-system-goservice/internal/config"
	"qits.wohlben.eu/qits-system-goservice/internal/peers"
	"qits.wohlben.eu/qits-system-goservice/internal/store"
)

// IssueDesk abstracts qits-projects issue creation & resolution for LoginIssues.
type IssueDesk interface {
	OpenIssue(ctx context.Context, project, title, description string) (string, error)
	ResolveIssue(ctx context.Context, qualifiedID, reason string) error
}

// EgressLoginSource abstracts qits-egress claude credential status.
type EgressLoginSource interface {
	ClaudeCredential(ctx context.Context) (*peers.EgressClaudeState, error)
}

// LoginIssues monitors target and egress AI harness logins, filing and resolving
// qits-projects ISSUEs once an outage persists past login-issues.confirm.
//
// Sightings are persisted in PostgreSQL (`login_issue_sighting`, V0002) so
// service restarts do not reset the confirmation window (qits-4040).
type LoginIssues struct {
	q      *store.Queries
	cfg    config.TargetsConfig
	desk   IssueDesk
	egress EgressLoginSource
	log    *slog.Logger
}

func NewLoginIssues(q *store.Queries, cfg config.TargetsConfig, desk IssueDesk, egress EgressLoginSource, log *slog.Logger) *LoginIssues {
	if log == nil {
		log = slog.Default()
	}
	return &LoginIssues{
		q:      q,
		cfg:    cfg,
		desk:   desk,
		egress: egress,
		log:    log,
	}
}

// Sweep checks all targets (and shared egress Claude login) and opens/resolves
// issues accordingly. Safe to call repeatedly and across process restarts.
func (li *LoginIssues) Sweep(ctx context.Context, now time.Time, connected func(targetID string) bool) error {
	if !li.cfg.LoginIssuesEnabled || li.desk == nil {
		return nil
	}

	openIssues, err := li.q.ListOpenLoginIssues(ctx)
	if err != nil {
		return err
	}
	openByKey := map[string]store.LoginIssue{}
	for _, iss := range openIssues {
		openByKey[iss.Subject+"\x00"+iss.Harness] = iss
	}

	sightings, err := li.q.ListLoginIssueSightings(ctx)
	if err != nil {
		return err
	}
	sightingByKey := map[string]store.LoginIssueSighting{}
	for _, s := range sightings {
		sightingByKey[s.Subject+"\x00"+s.Harness] = s
	}

	// 1. Check egress shared Claude login if configured.
	if li.egress != nil {
		if st, err := li.egress.ClaudeCredential(ctx); err == nil && st != nil {
			egressSubject := "egress:claude"
			if !st.Held || !st.Usable || (st.LastRefreshError != nil && *st.LastRefreshError != "") {
				detail := "shared egress claude credential is missing or unusable"
				if st.LastRefreshError != nil && *st.LastRefreshError != "" {
					detail = "shared egress claude credential refresh failed: " + *st.LastRefreshError
				}
				li.observeUnhealthy(ctx, now, egressSubject, "claude", nil, "qits-egress", detail, openByKey, sightingByKey)
			} else {
				li.observeHealthy(ctx, now, egressSubject, "claude", "shared egress claude credential is healthy again", openByKey)
			}
		}
	}

	// 2. Check every registered target's harness login state.
	targets, err := li.q.ListTargets(ctx)
	if err != nil {
		return err
	}
	for _, t := range targets {
		if t.RegisteredAt == nil || !connected(t.ID) {
			continue
		}
		if !targetNeedsLogin(t) {
			continue
		}
		li.checkHarness(ctx, now, t, "claude", strOrEmpty(t.LoginClaude), openByKey, sightingByKey)
		li.checkHarness(ctx, now, t, "kimi", strOrEmpty(t.LoginKimi), openByKey, sightingByKey)
	}
	return nil
}

func targetNeedsLogin(t store.Target) bool {
	res := targetReservations(t)
	maxm := targetMaximums(t)
	for _, st := range []SlotType{SlotWorkspace, SlotDesk, SlotAgent} {
		if CanEverRun(int(t.SlotsTotal), res, maxm, st) {
			return true
		}
	}
	return false
}

func (li *LoginIssues) checkHarness(ctx context.Context, now time.Time, t store.Target, harness, val string, openByKey map[string]store.LoginIssue, sightingByKey map[string]store.LoginIssueSighting) {
	subject := "target:" + t.ID
	switch val {
	case "PRESENT":
		li.observeHealthy(ctx, now, subject, harness, fmt.Sprintf("%s login on target %s is present again", harness, t.Name), openByKey)
	case "ABSENT":
		tid := t.ID
		detail := fmt.Sprintf("%s login is ABSENT on target %s; run `qits targets sign-in --target %s --harness %s`",
			harness, t.Name, t.Name, harness)
		li.observeUnhealthy(ctx, now, subject, harness, &tid, t.Name, detail, openByKey, sightingByKey)
	}
}

func (li *LoginIssues) observeUnhealthy(ctx context.Context, now time.Time, subject, harness string, targetID *string, targetName, detail string, openByKey map[string]store.LoginIssue, sightingByKey map[string]store.LoginIssueSighting) {
	key := subject + "\x00" + harness
	if _, alreadyOpen := openByKey[key]; alreadyOpen {
		return
	}

	existing, hasSighting := sightingByKey[key]
	if !hasSighting {
		if err := li.q.UpsertLoginIssueSighting(ctx, store.UpsertLoginIssueSightingParams{
			Subject:        subject,
			Harness:        harness,
			FirstReadingAt: now,
			FirstPassAt:    now,
		}); err != nil {
			li.log.Warn("failed to persist login_issue_sighting", "subject", subject, "harness", harness, "error", err)
			return
		}
		existing = store.LoginIssueSighting{
			Subject:        subject,
			Harness:        harness,
			FirstReadingAt: now,
			FirstPassAt:    now,
		}
		sightingByKey[key] = existing
	}

	// Wait until the outage has been observed for at least confirm duration (surviving restarts!).
	if now.Sub(existing.FirstPassAt) < li.cfg.LoginIssuesConfirm {
		return
	}

	title := fmt.Sprintf("Target %s: %s login absent", targetName, harness)
	if targetID == nil {
		title = fmt.Sprintf("%s: %s login unavailable", targetName, harness)
	}
	qualifiedID, err := li.desk.OpenIssue(ctx, li.cfg.LoginIssuesProjectSlug, title, detail)
	if err != nil {
		li.log.Warn("failed to open login issue", "subject", subject, "harness", harness, "error", err)
		return
	}

	iss, err := li.q.InsertLoginIssue(ctx, store.InsertLoginIssueParams{
		ID:         ids.New().String(),
		Subject:    subject,
		Harness:    harness,
		TargetID:   targetID,
		TargetName: targetName,
		Issue:      qualifiedID,
		OpenedAt:   now,
	})
	if err != nil {
		li.log.Warn("failed to record opened login_issue", "issue", qualifiedID, "error", err)
		return
	}
	openByKey[key] = iss
	_ = li.q.DeleteLoginIssueSighting(ctx, store.DeleteLoginIssueSightingParams{
		Subject: subject,
		Harness: harness,
	})
	li.log.Info("filed login issue", "subject", subject, "harness", harness, "issue", qualifiedID)
}

func (li *LoginIssues) observeHealthy(ctx context.Context, now time.Time, subject, harness, reason string, openByKey map[string]store.LoginIssue) {
	_ = li.q.DeleteLoginIssueSighting(ctx, store.DeleteLoginIssueSightingParams{
		Subject: subject,
		Harness: harness,
	})

	key := subject + "\x00" + harness
	open, ok := openByKey[key]
	if !ok {
		return
	}
	if err := li.desk.ResolveIssue(ctx, open.Issue, reason); err != nil {
		li.log.Warn("failed to resolve login issue", "issue", open.Issue, "error", err)
		return
	}
	res := reason
	_ = li.q.ResolveLoginIssue(ctx, store.ResolveLoginIssueParams{
		ID:         open.ID,
		ResolvedAt: &now,
		Resolution: &res,
	})
	delete(openByKey, key)
	li.log.Info("resolved login issue", "subject", subject, "harness", harness, "issue", open.Issue)
}

// TargetDeleted resolves any open login issues and deletes sightings for a decommissioned target.
func (li *LoginIssues) TargetDeleted(ctx context.Context, targetID, targetName string) {
	if li == nil || li.q == nil {
		return
	}
	openIssues, err := li.q.ListOpenLoginIssues(ctx)
	if err != nil {
		return
	}
	openByKey := map[string]store.LoginIssue{}
	for _, iss := range openIssues {
		openByKey[iss.Subject+"\x00"+iss.Harness] = iss
	}
	now := time.Now().UTC()
	subject := "target:" + targetID
	for _, h := range []string{"claude", "kimi"} {
		li.observeHealthy(ctx, now, subject, h, fmt.Sprintf("target %s was deleted", targetName), openByKey)
	}
}
