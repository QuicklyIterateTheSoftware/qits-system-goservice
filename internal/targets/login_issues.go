package targets

import (
	"context"
	"fmt"
	"log/slog"
	"strings"
	"time"
	"unicode/utf8"

	"qits.wohlben.eu/qits-integrations-golib/ids"
	"qits.wohlben.eu/qits-system-goservice/internal/apigen"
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
// issues accordingly. Safe to call repeatedly and across process restarts. connected says whether a
// target's runner serves, renewsSignIn whether that runner can renew a present login.
func (li *LoginIssues) Sweep(ctx context.Context, now time.Time, connected, renewsSignIn func(targetID string) bool) error {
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

	targets, err := li.q.ListTargets(ctx)
	if err != nil {
		return err
	}

	// 1. Check egress shared Claude login if configured.
	if li.egress != nil {
		if st, err := li.egress.ClaudeCredential(ctx); err == nil && st != nil {
			if title, reason, needed := li.sharedLoginNeedsSignIn(st, now); needed {
				detail := sharedLoginIssueText(renewalTarget(targets, connected, renewsSignIn), reason)
				li.observeUnhealthy(ctx, now, sharedLoginSubject, "claude", nil, "qits-egress", title, detail, openByKey, sightingByKey)
			} else {
				li.observeHealthy(ctx, now, sharedLoginSubject, "claude", "shared egress claude credential is healthy again", openByKey)
			}
		}
		if agySrc, ok := li.egress.(interface {
			AgyCredential(ctx context.Context) (*peers.EgressClaudeState, error)
		}); ok {
			if st, err := agySrc.AgyCredential(ctx); err == nil && st != nil && st.Held {
				if title, reason, needed := li.sharedAgyLoginNeedsSignIn(st); needed {
					detail := sharedAgyLoginIssueText(renewalTarget(targets, connected, renewsSignIn), reason)
					li.observeUnhealthy(ctx, now, sharedAgyLoginSubject, "agy", nil, "qits-egress", title, detail, openByKey, sightingByKey)
				} else {
					li.observeHealthy(ctx, now, sharedAgyLoginSubject, "agy", "shared egress agy credential is healthy again", openByKey)
				}
			}
		}
	}

	// 2. Check every registered target's harness login state.
	for _, t := range targets {
		if t.RegisteredAt == nil || !connected(t.ID) {
			continue
		}
		if !targetNeedsLogin(t) {
			continue
		}
		li.checkHarness(ctx, now, t, "claude", strOrEmpty(t.LoginClaude), openByKey, sightingByKey)
		li.checkHarness(ctx, now, t, "kimi", strOrEmpty(t.LoginKimi), openByKey, sightingByKey)
		li.checkHarness(ctx, now, t, "agy", strOrEmpty(t.LoginAgy), openByKey, sightingByKey)
	}
	return nil
}

// sharedLoginSubject names the one shared claude login, whether it failed or only expires soon: one
// issue is open for it at a time.
const (
	sharedLoginSubject    = "egress:claude"
	sharedAgyLoginSubject = "egress:agy"
)

func (li *LoginIssues) sharedAgyLoginNeedsSignIn(st *peers.EgressClaudeState) (title, reason string, needed bool) {
	const failed = "qits-egress: agy login unavailable"
	if st.LastRefreshError != nil && *st.LastRefreshError != "" {
		return failed, "The shared agy login's refresh failed: " + *st.LastRefreshError, true
	}
	if !st.Usable {
		return failed, "The shared agy login in qits-egress is unusable.", true
	}
	return "", "", false
}

func sharedAgyLoginIssueText(target, reason string) string {
	command := "Run `qits targets sign-in --target " + target + " --harness agy --renew`. "
	if target == "" {
		command = "First connect a target that runs agents: none is connected. Then `qits targets sign-in --harness agy` lists them; " +
			"sign in on one with --target and --renew. "
	}
	return command + cut(strings.Join(strings.Fields(reason), " "), issueDescriptionLimit-utf8.RuneCountInString(command))
}

// sharedLoginNeedsSignIn says whether the shared claude login needs a sign-in, because it failed or
// because it expires within the warning time (qits-4997), and the title and reason of its issue.
func (li *LoginIssues) sharedLoginNeedsSignIn(st *peers.EgressClaudeState, now time.Time) (title, reason string, needed bool) {
	const failed = "qits-egress: claude login unavailable"
	if st.LastRefreshError != nil && *st.LastRefreshError != "" {
		return failed, "The shared claude login's refresh failed: " + *st.LastRefreshError, true
	}
	if !st.Held || !st.Usable {
		return failed, "The shared claude login in qits-egress is missing or unusable.", true
	}
	warning := li.cfg.LoginIssuesExpiryWarning
	if warning <= 0 || st.RefreshExpiresAt == nil || st.RefreshExpiresAt.Sub(now) > warning {
		return "", "", false
	}
	at := st.RefreshExpiresAt.UTC()
	return "Shared claude login expires on " + at.Format(time.DateOnly),
		"The shared claude login in qits-egress expires on " + at.Format(time.DateTime) + " UTC. Agents stop then.", true
}

// renewalTarget is the name of the target to renew the shared login on: a registered, connected one
// that runs agents, before others one whose runner can renew, then the first by name. "" is none.
func renewalTarget(byName []store.Target, connected, renewsSignIn func(targetID string) bool) string {
	first := ""
	for _, t := range byName {
		if t.RegisteredAt == nil || !connected(t.ID) || !targetNeedsLogin(t) {
			continue
		}
		if renewsSignIn(t.ID) {
			return t.Name
		}
		if first == "" {
			first = t.Name
		}
	}
	return first
}

// sharedLoginIssueText is the command first, then the reason, which alone is cut to fit.
func sharedLoginIssueText(target, reason string) string {
	command := "Run `qits targets sign-in --target " + target + " --harness claude --renew`. "
	if target == "" {
		command = "First connect a target that runs agents: none is connected. Then `qits targets sign-in --harness claude` lists them; " +
			"sign in on one with --target and --renew. "
	}
	return command + cut(strings.Join(strings.Fields(reason), " "), issueDescriptionLimit-utf8.RuneCountInString(command))
}

// issueDescriptionLimit is the most characters qits-projects takes as an issue's description. It
// refuses a longer one, and the issue would never be filed.
const issueDescriptionLimit = 280

// cut shortens s to at most limit characters, the last an ellipsis when something is missing.
func cut(s string, limit int) string {
	if utf8.RuneCountInString(s) <= limit {
		return s
	}
	return string([]rune(s)[:limit-1]) + "…"
}

func targetNeedsLogin(t store.Target) bool {
	res := targetReservations(t)
	maxm := targetMaximums(t)
	for _, st := range []SlotType{apigen.SlotTypeWorkspace.String(), PoolDesk} {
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
		title := fmt.Sprintf("Target %s: %s login absent", t.Name, harness)
		li.observeUnhealthy(ctx, now, subject, harness, &tid, t.Name, title, detail, openByKey, sightingByKey)
	}
}

func (li *LoginIssues) observeUnhealthy(ctx context.Context, now time.Time, subject, harness string, targetID *string, targetName, title, detail string, openByKey map[string]store.LoginIssue, sightingByKey map[string]store.LoginIssueSighting) {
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

	qualifiedID, err := li.desk.OpenIssue(ctx, li.cfg.LoginIssuesProjectSlug, title, cut(detail, issueDescriptionLimit))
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
	for _, h := range []string{"claude", "kimi", "agy"} {
		li.observeHealthy(ctx, now, subject, h, fmt.Sprintf("target %s was deleted", targetName), openByKey)
	}
}
