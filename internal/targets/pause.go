package targets

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"qits.wohlben.eu/qits-system-goservice/internal/apigen"
	"qits.wohlben.eu/qits-system-goservice/internal/store"
	"qits.wohlben.eu/qits-system-goservice/internal/syserr"
)

// PauseMargin is how long a maintenance window has to go on after a pause of the node tunnel: the pause may begin a minute
// late, and the runner has to come back.
const PauseMargin = 5 * time.Minute

// MayPauseTunnel refuses a pause of t's node tunnel for d while it would cost somebody their work (nodes-15). The target is
// offline meanwhile, and one that is offline past OfflineGrace or AbsentDeadline loses its release work, volumes of a
// release between two steps too, and every lease that is starting or ending. So the target has to be in maintenance, which
// brings nothing new to it, until after the pause. A lease that runs on in the pause without the tunnel, a workspace's, is
// no reason to refuse: cutOff has the owners' references.
func (s *Service) MayPauseTunnel(ctx context.Context, t store.Target, d time.Duration) (cutOff []string, _ error) {
	// What was placing work there before the window began has ended then, and is seen; what comes later sees the window.
	s.releaseAdmitMu.Lock()
	defer s.releaseAdmitMu.Unlock()
	s.allocMu.Lock()
	defer s.allocMu.Unlock()
	now := time.Now().UTC()
	var held []string
	err := s.withTx(ctx, func(q *store.Queries) error {
		cutOff, held = []string{}, nil
		t, err := q.GetTarget(ctx, t.ID) // the window as it is by now
		if err != nil {
			return err
		}
		windows, err := q.ListMaintenanceSchedulesByTarget(ctx, t.ID)
		if err != nil {
			return err
		}
		status := maintenanceStatusOf(t, windows, now)
		if !status.Active {
			return syserr.Conflict(syserr.NotInMaintenance, "target "+t.Name+" is not in maintenance; begin it with `qits targets maintenance start`")
		}
		if end := now.Add(d + PauseMargin); status.Until != nil && status.Until.Before(end) {
			return syserr.Conflict(syserr.NotInMaintenance, "the maintenance of target "+t.Name+" ends "+maintenanceUntilWords(status.Until, now)+
				"; for this pause it has to go on until "+maintenanceUntilWords(&end, now))
		}
		volumes, err := q.ListReleaseWorkVolumesByTargetForUpdate(ctx, t.ID)
		if err != nil {
			return err
		}
		for _, v := range volumes {
			if v.PurgeRequestedAt != nil {
				continue // its owner is done with it
			}
			held = append(held, "release "+v.WorkKey)
		}
		releases, err := q.ListReleaseLeasesOnTargetNonPreparer(ctx, &t.ID)
		if err != nil {
			return err
		}
		for _, l := range releases {
			held = append(held, "release "+l.OwnerRef)
		}
		leases, err := q.ListOccupyingLeasesByTarget(ctx, &t.ID)
		if err != nil {
			return err
		}
		for _, l := range leases {
			switch {
			case UsesReleaseMemory(l.SlotType) && !isPreparer(l): // named already
			case l.State != apigen.ListLeasesStateRunning.String():
				held = append(held, fmt.Sprintf("lease %s, which is %s", l.OwnerRef, l.State))
			case !isPreparer(l):
				cutOff = append(cutOff, l.OwnerRef)
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	if len(held) > 0 {
		slices.Sort(held)
		return nil, syserr.Conflict(syserr.TargetBusy, "target "+t.Name+" still holds work that a pause would end: "+strings.Join(slices.Compact(held), ", "))
	}
	return cutOff, nil
}
