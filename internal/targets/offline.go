package targets

import (
	"context"
	"fmt"
	"strings"
	"time"

	"qits.wohlben.eu/qits-system-goservice/internal/apigen"
	"qits.wohlben.eu/qits-system-goservice/internal/store"
)

// A target offline past the grace gives up its release work (qits-3962), as the Java
// OfflineTargets.settle and WorkVolumes.loseOn did. A release request's work volume pins every
// lease of it to one target, so a node that goes away would hold its requests and its queued
// leases for ever. A target is offline once it is not connected and has
// been absent (Registry.AbsentSince, persisted as target.dropped_at) for
// QITS_SYSTEM_TARGETS_OFFLINE_GRACE, whatever its release memory. Nothing is placed there already,
// since a hold or an admission picks only connected targets. Every tick, for each offline target:
//
//  1. every release work volume it holds (lost_at null) is lost: a lost_work_volume row is written
//     at once, so the returning runner's estate purges it whether or not the owner ever purges;
//     a volume already purge-requested is deleted, which frees its work key for a hold on an
//     online target; any other is marked lost, and a hold answers 409 WORK_VOLUME_LOST until its
//     owner purges it;
//  2. every live lease of that work, QUEUED ones too, and every live non-preparer RELEASE or
//     IMAGE_BUILD lease on the target is ENDED with detail "lost: <why>".
//
// Each lost volume and each ended lease is a target_audit row (WORK_VOLUME_LOST, LEASE_LOST) by
// SystemActor. A WORKSPACE lease is left to the absent deadline. A second tick
// finds nothing left to do.

// LostWorkVolume is one release work volume an offline target gave up.
type LostWorkVolume struct {
	TargetID   string
	OwnerApp   string
	WorkKey    string
	VolumeName string
}

// OfflineSwept is what one OfflineTargetsTick did.
type OfflineSwept struct {
	// Offline are the targets something was settled on.
	Offline []string
	Lost    []LostWorkVolume
	Ended   []string
}

// Empty reports whether the tick changed nothing.
func (w OfflineSwept) Empty() bool {
	return len(w.Lost) == 0 && len(w.Ended) == 0
}

// OfflineTargetsTick settles the release work of every target offline past OfflineGrace as of now.
func (s *Service) OfflineTargetsTick(ctx context.Context, now time.Time) OfflineSwept {
	var swept OfflineSwept
	rows, err := s.q.ListTargets(ctx)
	if err != nil {
		s.log.Warn("could not read the targets for the offline sweep", "error", err)
		return swept
	}
	for _, t := range rows {
		if s.registry.Connected(t.ID) {
			continue
		}
		absent := s.registry.AbsentSince(ctx, t.ID)
		if absent == nil || now.Sub(*absent) < s.cfg.Targets.OfflineGrace {
			continue
		}
		detail := fmt.Sprintf("target %s offline since %s", t.Name, absent.UTC().Format(time.RFC3339))
		s.settleOffline(ctx, t.ID, now, detail, &swept)
	}
	if len(swept.Lost) > 0 || len(swept.Ended) > 0 {
		s.RequestPass()
	}
	return swept
}

func (s *Service) settleOffline(ctx context.Context, targetID string, now time.Time, detail string, swept *OfflineSwept) {
	lost, err := s.loseWorkVolumesOn(ctx, targetID, now, detail)
	if err != nil {
		s.log.Warn("the release work volumes of an offline target were not lost", "targetId", targetID, "error", err)
		return
	}

	// Every live lease of the lost work, and every live non-preparer release lease on the target.
	var leaseIDs []string
	seen := map[string]bool{}
	add := func(ls []store.Lease) {
		for _, l := range ls {
			if !seen[l.ID] {
				seen[l.ID] = true
				leaseIDs = append(leaseIDs, l.ID)
			}
		}
	}
	for _, v := range lost {
		wk := v.WorkKey
		if ls, lerr := s.q.ListLiveLeasesByOwnerAndWorkKey(ctx, store.ListLiveLeasesByOwnerAndWorkKeyParams{
			OwnerApp: v.OwnerApp,
			WorkKey:  &wk,
		}); lerr == nil {
			add(ls)
		}
	}
	tid := targetID
	if ls, lerr := s.q.ListReleaseLeasesOnTargetNonPreparer(ctx, &tid); lerr == nil {
		add(ls)
	}
	if len(lost) == 0 && len(leaseIDs) == 0 {
		return
	}
	swept.Offline = append(swept.Offline, targetID)

	for _, v := range lost {
		s.log.Warn("a work volume is lost with its offline target",
			"workKey", v.WorkKey, "ownerApp", v.OwnerApp, "volume", v.VolumeName, "detail", detail)
		resource := v.VolumeName
		s.RecordAudit(ctx, SystemActor, "", &tid, nil, AuditWorkVolumeLost, &resource,
			map[string]string{"ownerApp": v.OwnerApp, "workKey": v.WorkKey}, "LOST", detail)
		swept.Lost = append(swept.Lost, v)
	}

	leaseDetail := "lost: " + detail
	for _, id := range leaseIDs {
		ended, before := s.endLostLease(ctx, id, now, leaseDetail)
		if ended == nil {
			continue
		}
		// Filed under the offline target even for a QUEUED lease of the lost work, which has none.
		lid := ended.ID
		s.RecordAudit(ctx, SystemActor, "", &tid, &lid, AuditLeaseLost, nil,
			map[string]string{"from": before, "to": ended.State}, ended.State, leaseDetail)
		swept.Ended = append(swept.Ended, id)
	}

	s.PushEstate(ctx, targetID)
}

// loseWorkVolumesOn loses every release work volume targetID holds, in one transaction: each gets
// a lost_work_volume row; a purge-requested one is deleted, any other marked lost.
func (s *Service) loseWorkVolumesOn(ctx context.Context, targetID string, now time.Time, detail string) ([]LostWorkVolume, error) {
	var lost []LostWorkVolume
	err := s.withTx(ctx, func(q *store.Queries) error {
		lost = nil
		vols, err := q.ListReleaseWorkVolumesByTargetForUpdate(ctx, targetID)
		if err != nil {
			return err
		}
		for _, v := range vols {
			if err := q.UpsertLostWorkVolume(ctx, store.UpsertLostWorkVolumeParams{
				TargetID:   v.TargetID,
				VolumeName: v.VolumeName,
				OwnerApp:   v.OwnerApp,
				WorkKey:    v.WorkKey,
				LostAt:     now,
			}); err != nil {
				return err
			}
			if strings.HasPrefix(v.WorkKey, ReleaseWorkKeyPrefix) {
				startedAt := runStartedAtOf(v)
				_ = q.UpsertReleaseRequestPeak(ctx, store.UpsertReleaseRequestPeakParams{
					OwnerApp:          v.OwnerApp,
					WorkKey:           v.WorkKey,
					TargetID:          v.TargetID,
					PeakReleaseMemory: v.PeakReleaseMemory,
					PurgedAt:          now,
					RunStartedAt:      &startedAt,
				})
			}
			if v.PurgeRequestedAt != nil {
				if err := q.DeleteWorkVolume(ctx, store.DeleteWorkVolumeParams{OwnerApp: v.OwnerApp, WorkKey: v.WorkKey}); err != nil {
					return err
				}
			} else if _, err := q.UpdateWorkVolumeLost(ctx, store.UpdateWorkVolumeLostParams{
				OwnerApp:   v.OwnerApp,
				WorkKey:    v.WorkKey,
				LostAt:     &now,
				LostDetail: &detail,
			}); err != nil {
				return err
			}
			lost = append(lost, LostWorkVolume{TargetID: v.TargetID, OwnerApp: v.OwnerApp, WorkKey: v.WorkKey, VolumeName: v.VolumeName})
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return lost, nil
}

// endLostLease ENDs lease id unless it already is, and announces it. It answers the ended lease
// and the state it left, or nil when there was nothing to end.
func (s *Service) endLostLease(ctx context.Context, id string, now time.Time, detail string) (*store.Lease, string) {
	var ended *store.Lease
	var before string
	err := s.withTx(ctx, func(q *store.Queries) error {
		l, err := q.GetLeaseForUpdate(ctx, id)
		if err != nil || l.State == apigen.ListLeasesStateEnded.String() {
			return nil
		}
		before = l.State
		l.State = apigen.ListLeasesStateEnded.String()
		l.EndedAt = &now
		l.Detail = &detail
		l.ReleaseMemoryRequested = nil
		l.ReleaseMemoryRequestedAt = nil
		upd, uerr := q.UpdateLease(ctx, leaseToUpdateParams(l))
		if uerr != nil {
			return uerr
		}
		ended = &upd
		return nil
	})
	if err != nil {
		s.log.Warn("failed ending lost lease", "leaseId", id, "error", err)
		return nil, ""
	}
	if ended != nil {
		s.publishLeaseChanged(ctx, *ended)
	}
	return ended, before
}
