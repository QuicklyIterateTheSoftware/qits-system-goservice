package targets

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"
	"unicode"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"qits.wohlben.eu/qits-system-goservice/internal/apigen"
	"qits.wohlben.eu/qits-system-goservice/internal/protocol"
	"qits.wohlben.eu/qits-system-goservice/internal/store"
	"qits.wohlben.eu/qits-system-goservice/internal/syserr"
)

// --- ADHOC leases (qits-4754) ---
//
// An ADHOC lease has no target. It waits QUEUED until the person it is for, its holder, claims it
// with their CLI, which gets the spec and runs the container on their own machine. The CLI's
// reports take the place of a runner's. A claimed lease without reports ends after AdhocReportGrace.

const (
	adhocNameMax   = 255
	adhocDetailMax = 2000
)

// ClaimInput is the body of a claim.
type ClaimInput struct {
	// Claimant is the id of the CLI installation. It is never shown.
	Claimant string
	// Host is the name of its machine.
	Host string
}

// ReportInput is the body of a report.
type ReportInput struct {
	Claimant string
	State    string
	Detail   *string
	ExitCode *int
}

// The shapes of the API, as docs/openapi.yml has them.
type (
	ClaimedLeaseView = apigen.ClaimedLease
)

func isAdhoc(l store.Lease) bool { return l.SlotType == apigen.SlotTypeAdhoc.String() }

// refuseAdhoc refuses what needs a target's runner; so names what does not happen.
func refuseAdhoc(l store.Lease, so string) error {
	if !isAdhoc(l) {
		return nil
	}
	return syserr.Conflict(syserr.LeaseIsAdhoc, fmt.Sprintf("Lease %s is ADHOC: it runs on its holder's machine, not on a target; %s", l.ID, so))
}

// RefuseAdhocLogs refuses to read the container log of an ADHOC lease.
func RefuseAdhocLogs(l store.Lease) error {
	return refuseAdhoc(l, "its log is only there")
}

// validName accepts a non-blank text of at most adhocNameMax bytes without control characters.
func validName(s string) bool {
	return strings.TrimSpace(s) != "" && len(s) <= adhocNameMax && strings.IndexFunc(s, unicode.IsControl) < 0
}

// validateAdhoc checks what a create may name for an ADHOC lease, and that no other type names a
// holder. CreateLease refuses releaseMemory, repository and imageBuild itself.
func validateAdhoc(st SlotType, in CreateLeaseInput) error {
	if st != apigen.SlotTypeAdhoc.String() {
		if in.Holder != nil {
			return syserr.BadRequest("Only an ADHOC lease names a holder")
		}
		return nil
	}
	if in.Holder == nil || !validName(*in.Holder) || strings.TrimSpace(*in.Holder) != *in.Holder {
		return syserr.BadRequest(fmt.Sprintf("An ADHOC lease needs a holder: the token subject of the person it is for, at most %d characters", adhocNameMax))
	}
	if in.PinTargetID != nil || in.AvoidTargetID != nil {
		return syserr.BadRequest("An ADHOC lease runs on no target: it names no pinTargetId and no avoidTargetId")
	}
	if len(in.Adopt) > 0 || len(in.Requires) > 0 {
		return syserr.BadRequest("An ADHOC lease runs on no target: it takes no adopt and no requires")
	}
	return nil
}

// adhocForHolder reads and locks the lease and refuses a caller who is not its holder.
func adhocForHolder(ctx context.Context, q *store.Queries, id, holder string) (store.Lease, error) {
	l, err := q.GetLeaseForUpdate(ctx, id)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return l, syserr.LeaseNotFound(id)
		}
		return l, err
	}
	if !isAdhoc(l) {
		return l, syserr.Conflict(syserr.NotAnAdhocLease, fmt.Sprintf("Lease %s is %s; only an ADHOC lease is claimed and reported on", id, l.SlotType))
	}
	if holder == "" || strOrEmpty(l.Holder) != holder {
		return l, syserr.Forbidden(syserr.NotYourLease, fmt.Sprintf("Lease %s is another person's; only its holder claims it and reports on it", id))
	}
	if l.State == apigen.ListLeasesStateEnded.String() {
		why := ""
		if d := strOrEmpty(l.Detail); d != "" {
			why = ": " + d
		}
		return l, syserr.New(http.StatusGone, syserr.LeaseEnded, fmt.Sprintf("Lease %s is ENDED%s", id, why))
	}
	return l, nil
}

func claimedElsewhere(l store.Lease) error {
	return syserr.Conflict(syserr.LeaseClaimed, fmt.Sprintf("Lease %s is claimed by another installation, on %s", l.ID, strOrEmpty(l.Host)))
}

// ClaimLease gives the lease and its spec to its holder's CLI. The same installation may claim it
// again while it runs and gets the same answer.
func (s *Service) ClaimLease(ctx context.Context, id, holder string, in ClaimInput) (ClaimedLeaseView, error) {
	if _, err := uuid.Parse(id); err != nil {
		return ClaimedLeaseView{}, syserr.LeaseNotFound(id)
	}
	if !validName(in.Claimant) || !validName(in.Host) {
		return ClaimedLeaseView{}, syserr.BadRequest(fmt.Sprintf("A claim needs a claimant and a host, each at most %d characters", adhocNameMax))
	}
	var claimed store.Lease
	var spec AdhocSpec
	var changed bool
	err := s.withTx(ctx, func(q *store.Queries) error {
		l, err := adhocForHolder(ctx, q, id, holder)
		if err != nil {
			return err
		}
		if l.Claimant != nil && *l.Claimant != in.Claimant {
			return claimedElsewhere(l)
		}
		switch l.State {
		case apigen.ListLeasesStateQueued.String(), apigen.ListLeasesStateGranted.String(), apigen.ListLeasesStateRunning.String():
		case apigen.ListLeasesStateEnding.String():
			return syserr.Conflict(syserr.LeaseEnding, fmt.Sprintf("Lease %s is ENDING; stop its container and report ENDED", id))
		default:
			return syserr.Conflict(syserr.LeaseNotRunning, fmt.Sprintf("Lease %s is %s; it is not started again", id, l.State))
		}
		if spec, err = readAdhocSpec(l.Spec); err != nil {
			return fmt.Errorf("the spec of lease %s: %w", id, err)
		}
		changed = l.State == apigen.ListLeasesStateQueued.String() || strOrEmpty(l.Host) != in.Host
		claimed, err = q.ClaimAdhocLease(ctx, store.ClaimAdhocLeaseParams{
			ID: id, Claimant: in.Claimant, Host: in.Host, At: time.Now().UTC(),
		})
		return err
	})
	if err != nil {
		return ClaimedLeaseView{}, err
	}
	if changed {
		s.log.Info("an ADHOC lease is claimed", "leaseId", id, "host", in.Host)
		s.publishLeaseChanged(ctx, claimed)
	}
	return ClaimedLeaseView{Lease: s.leaseView(ctx, claimed), Spec: spec}, nil
}

// ReportLease takes what the holder's CLI says of its container, with the states a runner reports.
// The answer's state tells the CLI more: ENDING asks it to stop the container and report ENDED.
func (s *Service) ReportLease(ctx context.Context, id, holder string, in ReportInput) (LeaseView, error) {
	if _, err := uuid.Parse(id); err != nil {
		return LeaseView{}, syserr.LeaseNotFound(id)
	}
	if !validName(in.Claimant) {
		return LeaseView{}, syserr.BadRequest("A report needs the claimant of the claim")
	}
	said := strings.ToUpper(strings.TrimSpace(in.State))
	switch said {
	case apigen.ListLeasesStateRunning.String(), apigen.ListLeasesStateExited.String(), apigen.ListLeasesStateFailed.String(), apigen.ListLeasesStateEnded.String():
	default:
		return LeaseView{}, syserr.BadRequest("A report's state is RUNNING, EXITED, FAILED or ENDED")
	}
	if in.ExitCode != nil && int(int32(*in.ExitCode)) != *in.ExitCode {
		return LeaseView{}, syserr.BadRequest("exitCode is a 32-bit number")
	}
	rep := &protocol.LeaseReport{State: string(said), Detail: adhocDetail(said, in.Detail), ExitCode: in.ExitCode}

	var reported store.Lease
	var changed bool
	now := time.Now().UTC()
	err := s.withTx(ctx, func(q *store.Queries) error {
		l, err := adhocForHolder(ctx, q, id, holder)
		if err != nil {
			return err
		}
		if l.Claimant == nil {
			return syserr.Conflict(syserr.LeaseNotClaimed, fmt.Sprintf("Lease %s is not claimed; claim it first", id))
		}
		if *l.Claimant != in.Claimant {
			return claimedElsewhere(l)
		}
		if err := q.TouchAdhocLease(ctx, store.TouchAdhocLeaseParams{ID: id, At: now}); err != nil {
			return err
		}
		if l.State == apigen.ListLeasesStateEnding.String() && said != apigen.ListLeasesStateRunning.String() {
			// The container is gone, whatever its last word: the end the owner asked for is done.
			rep.State = apigen.ListLeasesStateEnded.String()
		}
		changed = transitionLease(&l, rep, now)
		reported, err = q.UpdateLease(ctx, leaseToUpdateParams(l))
		return err
	})
	if err != nil {
		return LeaseView{}, err
	}
	if changed {
		s.publishLeaseChanged(ctx, reported)
	}
	return s.leaseView(ctx, reported), nil
}

// adhocDetail is the detail of a report: what the CLI said, cut to adhocDetailMax characters, or
// a text for a state that needs one.
func adhocDetail(said string, given *string) *string {
	d := strings.TrimSpace(strings.ReplaceAll(strOrEmpty(given), "\x00", ""))
	if r := []rune(d); len(r) > adhocDetailMax {
		d = string(r[:adhocDetailMax])
	}
	if d == "" {
		switch said {
		case apigen.ListLeasesStateFailed.String():
			d = "its holder's machine could not start it"
		case apigen.ListLeasesStateEnded.String():
			d = "its holder's machine removed its container"
		default:
			return nil
		}
	}
	return &d
}

// endUnreportedAdhoc ends every claimed ADHOC lease that is GRANTED, RUNNING or ENDING and whose
// CLI did not report for AdhocReportGrace. The CLI learns of it from the refusal of its next report.
// No CLI could report while this service was down, so a new start gives each one the whole time again.
func (s *Service) endUnreportedAdhoc(ctx context.Context, now time.Time) {
	since := now.Add(-s.cfg.Targets.AdhocReportGrace)
	if since.Before(s.started) {
		return
	}
	rows, err := s.q.ListAdhocLeasesUnreportedSince(ctx, since)
	if err != nil {
		s.log.Warn("could not read the ADHOC leases without reports", "error", err)
		return
	}
	for _, r := range rows {
		var ended *store.Lease
		err := s.withTx(ctx, func(q *store.Queries) error {
			l, err := q.GetLeaseForUpdate(ctx, r.ID)
			if err != nil {
				return err
			}
			// A report may have come in since the list was read.
			if !Occupying(l.State) || l.LastReportAt == nil || l.LastReportAt.After(since) {
				return nil
			}
			detail := fmt.Sprintf("no report from %s for %s", strOrEmpty(l.Host), s.cfg.Targets.AdhocReportGrace)
			if l.State == apigen.ListLeasesStateEnding.String() && strOrEmpty(l.Detail) != "" {
				detail = *l.Detail + "; " + detail
			}
			l.State = apigen.ListLeasesStateEnded.String()
			l.EndedAt = &now
			l.Detail = &detail
			upd, err := q.UpdateLease(ctx, leaseToUpdateParams(l))
			ended = &upd
			return err
		})
		if err != nil {
			s.log.Warn("an ADHOC lease without reports was not ended", "leaseId", r.ID, "error", err)
			continue
		}
		if ended != nil {
			s.log.Warn("ended an ADHOC lease without reports", "leaseId", r.ID, "host", strOrEmpty(ended.Host))
			s.publishLeaseChanged(ctx, *ended)
		}
	}
}
