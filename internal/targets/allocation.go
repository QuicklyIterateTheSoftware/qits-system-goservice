package targets

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"qits.wohlben.eu/qits-system-goservice/internal/apigen"
	"qits.wohlben.eu/qits-system-goservice/internal/protocol"
	"qits.wohlben.eu/qits-system-goservice/internal/store"
	"qits.wohlben.eu/qits-system-goservice/internal/syserr"
)

// TargetAllocation port: Pass, RequestPass, Capacity, EstateOf, release pool helpers.

const (
	VolumePurgingDetail = "its work volume is being purged"
	VolumeLostDetail    = "its work volume was lost with its offline target"
	WaitsForIsolation   = "its runner does not support release isolation yet"
)

func (s *Service) allocLoop() {
	for {
		select {
		case <-s.stopCh:
			return
		case <-s.allocCh:
			s.allocQueued.Store(false)
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			if _, err := s.Pass(ctx); err != nil {
				s.log.Warn("allocation pass failed", "error", err)
			}
			cancel()
		}
	}
}

// RequestPass schedules an asynchronous coalesced allocation pass.
func (s *Service) RequestPass() {
	if !s.allocQueued.CompareAndSwap(false, true) {
		return
	}
	select {
	case s.allocCh <- struct{}{}:
	default:
	}
}

// Pass runs one serialized allocation pass over all QUEUED leases and waiting growths.
func (s *Service) Pass(ctx context.Context) ([]AllocDecision, error) {
	s.allocMu.Lock()
	defer s.allocMu.Unlock()

	var decisions []AllocDecision
	grantedTargets := map[string]struct{}{}

	err := s.withTx(ctx, func(q *store.Queries) error {
		queued, err := q.ListQueuedLeases(ctx)
		if err != nil {
			return err
		}
		growing, err := q.ListGrowingLeases(ctx)
		if err != nil {
			return err
		}
		if len(queued) == 0 && len(growing) == 0 {
			return nil
		}
		targetRows, err := q.ListTargets(ctx)
		if err != nil {
			return err
		}
		byID := make(map[string]store.Target, len(targetRows))
		for _, t := range targetRows {
			byID[t.ID] = t
		}

		allVols, err := q.ListAllWorkVolumes(ctx)
		if err != nil {
			return err
		}
		volByKey := make(map[string]store.WorkVolume, len(allVols))
		for _, v := range allVols {
			volByKey[v.OwnerApp+"\x00"+v.WorkKey] = v
		}

		// Filter leases waiting for release isolation.
		var eligible []store.Lease
		for _, l := range queued {
			held, err := s.heldForIsolationInTx(ctx, q, l, targetRows, byID, volByKey)
			if err != nil {
				return err
			}
			if held {
				continue
			}
			eligible = append(eligible, l)
		}

		slots, err := s.slotsInTx(ctx, q, targetRows)
		if err != nil {
			return err
		}
		runs, err := s.runsInTx(ctx, q, allVols)
		if err != nil {
			return err
		}

		leaseMap := make(map[string]store.Lease, len(eligible))
		hasVol := make(map[string]bool, len(eligible))
		var requests []AllocRequest

		for _, l := range eligible {
			leaseMap[l.ID] = l
			pinned := strOrEmpty(l.PinTargetID)
			if volKey := volumeKeyOf(l); volKey != "" {
				if v, ok := volByKey[l.OwnerApp+"\x00"+volKey]; ok {
					if v.PurgeRequestedAt != nil {
						if _, err := setLeaseDetailInTx(ctx, q, &l, ptrStr(VolumePurgingDetail)); err != nil {
							return err
						}
						continue
					}
					if v.LostAt != nil {
						if _, err := setLeaseDetailInTx(ctx, q, &l, ptrStr(VolumeLostDetail)); err != nil {
							return err
						}
						continue
					}
					hasVol[l.ID] = true
					pinned = v.TargetID
				}
			}
			requests = append(requests, runs.order(l, s.requestOf(l, pinned)))
		}

		growsMap := make(map[string]store.Lease, len(growing))
		for _, l := range growing {
			if l.ReleaseMemoryRequested == nil || l.TargetID == nil {
				continue
			}
			wanted := s.poolHoldAt(int(*l.ReleaseMemoryRequested))
			on, hasTarget := byID[*l.TargetID]
			offered := 0
			if hasTarget && on.MaxReleaseMemory != nil && *on.MaxReleaseMemory > 0 {
				offered = int(*on.MaxReleaseMemory)
			}
			floor := s.poolHoldAt(0)
			if isPreparer(l) {
				floor = 0
			}
			if hasTarget && wanted+floor > offered {
				why := fmt.Sprintf("waits to grow to %d MB of release memory: target %s offers %d MB of release memory: it never fits there; raise the target's release memory",
					wanted, on.Name, offered)
				if _, err := setLeaseDetailInTx(ctx, q, &l, &why); err != nil {
					return err
				}
				continue
			}
			growsMap[l.ID] = l
			requests = append(requests, runs.order(l, s.growthOf(l, wanted, time.Now().UTC())))
		}

		now := time.Now().UTC()

		// A lease that changed since it was read is skipped, and its decision with it: whoever
		// changed it requests the next pass (qits-5159).
		for _, dec := range Allocate(slots, requests, runs.keeps) {
			if growing, isGrow := growsMap[dec.LeaseID]; isGrow {
				wanted := s.poolHoldAt(int(*growing.ReleaseMemoryRequested))
				if dec.Granted() {
					next := growing
					next.ReleaseMemory = growing.ReleaseMemoryRequested
					s.bumpMemoryGeneration(&next, s.memoryOf(growing))
					upd, err := q.GrowLease(ctx, store.GrowLeaseParams{
						ID:                         growing.ID,
						ReleaseMemory:              *next.ReleaseMemory,
						GenerationStep:             next.MemoryGeneration - growing.MemoryGeneration,
						ReadState:                  growing.State,
						ReadSpecHash:               growing.SpecHash,
						ReadReleaseMemory:          growing.ReleaseMemory,
						ReadReleaseMemoryRequested: growing.ReleaseMemoryRequested,
					})
					if errors.Is(err, pgx.ErrNoRows) {
						continue
					}
					if err != nil {
						return err
					}
					if err := runs.recordPeak(ctx, q, growing, wanted); err != nil {
						return err
					}
					if upd.TargetID != nil {
						grantedTargets[*upd.TargetID] = struct{}{}
					}
				} else {
					why := fmt.Sprintf("waits to grow to %d MB of release memory: %s", wanted, dec.Detail)
					stale, err := setLeaseDetailInTx(ctx, q, &growing, &why)
					if err != nil {
						return err
					}
					if stale {
						continue
					}
				}
				decisions = append(decisions, dec)
				continue
			}

			l, ok := leaseMap[dec.LeaseID]
			if !ok {
				decisions = append(decisions, dec)
				continue
			}
			if !dec.Granted() {
				d := dec.Detail
				stale, err := setLeaseDetailInTx(ctx, q, &l, &d)
				if err != nil {
					return err
				}
				if stale {
					continue
				}
				decisions = append(decisions, dec)
				continue
			}

			target := byID[dec.TargetID]
			_, err = q.GrantQueuedLease(ctx, store.GrantQueuedLeaseParams{
				ID:                         l.ID,
				TargetID:                   target.ID,
				GrantedAt:                  now,
				ReadState:                  l.State,
				ReadSpecHash:               l.SpecHash,
				ReadReleaseMemory:          l.ReleaseMemory,
				ReadReleaseMemoryRequested: l.ReleaseMemoryRequested,
			})
			if errors.Is(err, pgx.ErrNoRows) {
				continue
			}
			if err != nil {
				return err
			}
			if err := runs.recordPeak(ctx, q, l, s.requestOf(l, target.ID).PoolHold()); err != nil {
				return err
			}
			if volKey := volumeKeyOf(l); volKey != "" && !hasVol[l.ID] {
				startedAt := s.priorRunStartedAtInTx(ctx, q, l.OwnerApp, volKey, now)
				if _, cerr := q.CreateWorkVolume(ctx, store.CreateWorkVolumeParams{
					OwnerApp:     l.OwnerApp,
					WorkKey:      volKey,
					TargetID:     target.ID,
					VolumeName:   workVolumeNameForLease(l, target.ID),
					CreatedAt:    now,
					RunStartedAt: &startedAt,
				}); cerr != nil && !isUniqueViolation(cerr) {
					return cerr
				}
			}
			grantedTargets[target.ID] = struct{}{}
			decisions = append(decisions, dec)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}

	for tid := range grantedTargets {
		s.PushEstate(ctx, tid)
	}
	return decisions, nil
}

func (s *Service) heldForIsolationInTx(ctx context.Context, q *store.Queries, l store.Lease, targetRows []store.Target, byID map[string]store.Target, volByKey map[string]store.WorkVolume) (bool, error) {
	if l.SlotType != apigen.SlotTypeRelease.String() || MountPolicyOf(l.Spec) == "" {
		return false, nil
	}
	targetID := ""
	if l.WorkKey != nil {
		if v, ok := volByKey[l.OwnerApp+"\x00"+*l.WorkKey]; ok {
			if v.PurgeRequestedAt != nil {
				return false, nil
			}
			targetID = v.TargetID
		}
	}
	if targetID == "" {
		targetID = strOrEmpty(l.PinTargetID)
	}
	waits := ""
	if targetID != "" {
		if t, ok := byID[targetID]; ok && !SupportsReleaseIsolation(t.Capabilities) {
			waits = "target " + t.Name + ": " + WaitsForIsolation
		}
	} else {
		// In the targets' listed order, never the map's: the detail must name the same target
		// every pass, or each pass rewrites it for nothing.
		for _, t := range targetRows {
			if t.MaxReleaseMemory != nil && *t.MaxReleaseMemory > 0 && s.registry.Connected(t.ID) && !SupportsReleaseIsolation(t.Capabilities) {
				waits = "target " + t.Name + ": " + WaitsForIsolation
				break
			}
		}
	}
	if waits == "" {
		return false, nil
	}
	if _, err := setLeaseDetailInTx(ctx, q, &l, &waits); err != nil {
		return false, err
	}
	return true, nil
}

// Capacity answers GET /system/api/targets/capacity?slotType=...
func (s *Service) Capacity(ctx context.Context, slotType SlotType) (CapacityView, error) {
	var out CapacityView
	err := s.withTx(ctx, func(q *store.Queries) error {
		targetRows, err := q.ListTargets(ctx)
		if err != nil {
			return err
		}
		lastCharges, newestCharges, err := s.chargesInTx(ctx, q)
		if err != nil {
			return err
		}
		slots, err := s.slotsWithCharges(ctx, q, targetRows, lastCharges)
		if err != nil {
			return err
		}
		allVols, err := q.ListAllWorkVolumes(ctx)
		if err != nil {
			return err
		}
		volByKey := make(map[string]store.WorkVolume, len(allVols))
		for _, v := range allVols {
			volByKey[v.OwnerApp+"\x00"+v.WorkKey] = v
		}
		runs, err := s.runsInTx(ctx, q, allVols)
		if err != nil {
			return err
		}
		queuedRows, err := q.ListQueuedLeases(ctx)
		if err != nil {
			return err
		}
		queuedCount := 0
		var requests []AllocRequest
		for _, l := range queuedRows {
			if SlotTypeCounted(l) == slotType {
				queuedCount++
			}
			pinned := strOrEmpty(l.PinTargetID)
			if vk := volumeKeyOf(l); vk != "" {
				if v, ok := volByKey[l.OwnerApp+"\x00"+vk]; ok {
					if v.PurgeRequestedAt != nil || v.LostAt != nil {
						continue
					}
					pinned = v.TargetID
				}
			}
			requests = append(requests, runs.order(l, s.requestOf(l, pinned)))
		}
		offered := map[string]int{}
		for _, t := range targetRows {
			if t.MaxReleaseMemory != nil && *t.MaxReleaseMemory > 0 {
				offered[t.ID] = int(*t.MaxReleaseMemory)
			}
		}
		growingRows, err := q.ListGrowingLeases(ctx)
		if err != nil {
			return err
		}
		for _, l := range growingRows {
			if l.ReleaseMemoryRequested == nil || l.TargetID == nil {
				continue
			}
			wanted := s.poolHoldAt(int(*l.ReleaseMemoryRequested))
			floor := s.poolHoldAt(0)
			if isPreparer(l) {
				floor = 0
			}
			if wanted+floor <= offered[*l.TargetID] {
				requests = append(requests, runs.order(l, s.growthOf(l, wanted, time.Now().UTC())))
			}
		}

		grantables := Grantable(slots, requests, slotType, newestCharges[slotType], runs.keeps)
		heldSum, grantableSum := 0, 0
		entries := make([]TargetCapacityView, 0, len(grantables))
		for _, g := range grantables {
			heldSum += g.Held
			grantableSum += g.Grantable
			entries = append(entries, TargetCapacityView{
				Name:      g.Name,
				Held:      int32(g.Held),
				Grantable: int32(g.Grantable),
				Detail:    g.Detail,
			})
		}
		out = CapacityView{
			SlotType:  enum(apigen.ParseSlotType, slotType),
			Held:      int32(heldSum),
			Queued:    int32(queuedCount),
			Grantable: int32(grantableSum),
			Targets:   entries,
		}
		return nil
	})
	return out, err
}

// EstateOf builds the desired-state Estate frame for a connected target, with every lease in it.
func (s *Service) EstateOf(ctx context.Context, targetID string) (map[string]any, error) {
	return s.estateFor(ctx, targetID, true)
}

// estateFor is EstateOf for a runner that keeps projects' session files apart, or does not. The
// second is not told of a GRANTED lease with a project (qits-4739): it would start the container
// with every project's session files. Placement asks what the target last reported, and another
// runner may be connected by now. A lease that ran already stays in: without it the runner would
// remove its container, and it leaves one alone whose spec did not change. Any read that fails is
// an error and no estate is sent: a runner cannot tell a list that was not read from an empty one
// (qits-5465).
func (s *Service) estateFor(ctx context.Context, targetID string, projectSessions bool) (map[string]any, error) {
	tid := targetID
	leaseRows, err := s.q.ListTargetEstateLeases(ctx, &tid)
	if err != nil {
		return nil, err
	}
	entries := make([]map[string]any, 0, len(leaseRows))
	for _, l := range leaseRows {
		if l.State == apigen.ListLeasesStateQueued.String() {
			continue
		}
		if l.State == apigen.ListLeasesStateGranted.String() && !projectSessions && needsProjectSessions(l) {
			s.log.Warn("a granted lease with a project is kept from a runner without projectSessions", "leaseId", l.ID, "targetId", targetID)
			continue
		}
		desired := "ENDED"
		if l.State == apigen.ListLeasesStateGranted.String() || l.State == apigen.ListLeasesStateRunning.String() || l.State == apigen.ListLeasesStateExited.String() {
			desired = "RUNNING"
		}
		if desired == "ENDED" && requireReadable(l.SlotType, l.Spec, l.ImageBuild) != nil {
			// qits-4809: stored before the doors refused it. A runner that refuses the whole estate
			// for it reads the lease's end, which needs neither, and works again.
			l.Spec, l.ImageBuild = nil, nil
		}
		var specObj any
		if len(l.Spec) > 0 {
			_ = json.Unmarshal(l.Spec, &specObj)
		}
		var adoptObj any
		if len(l.Adopt) > 0 {
			_ = json.Unmarshal(l.Adopt, &adoptObj)
		}
		var workVol any
		if vk := volumeKeyOf(l); vk != "" {
			workVol = vk
		}
		entry := map[string]any{
			"leaseId":    l.ID,
			"slotType":   l.SlotType,
			"desired":    desired,
			"spec":       specObj,
			"specHash":   l.SpecHash,
			"workVolume": workVol,
			"adopt":      adoptObj,
		}
		if l.Generation > 0 {
			entry["generation"] = l.Generation
		}
		if mem := s.memoryOf(l); mem != "" {
			entry["memory"] = mem
			entry["memoryGeneration"] = l.MemoryGeneration
		}
		if l.Role != nil && *l.Role != "" {
			entry["role"] = *l.Role
		}
		if l.Repository != nil && *l.Repository != "" && l.ProjectID != nil && *l.ProjectID != "" {
			entry["repository"] = map[string]any{
				"projectId": *l.ProjectID,
				"name":      *l.Repository,
			}
		}
		if len(l.ImageBuild) > 0 {
			var ib any
			if err := json.Unmarshal(l.ImageBuild, &ib); err == nil && ib != nil {
				entry["imageBuild"] = ib
			}
		}
		entries = append(entries, entry)
	}

	purging, err := s.q.ListPurgingWorkVolumesByTarget(ctx, targetID)
	if err != nil {
		return nil, err
	}
	lostVols, err := s.q.ListLostWorkVolumesByTarget(ctx, targetID)
	if err != nil {
		return nil, err
	}
	heldVols, err := s.q.ListHeldWorkVolumesByTarget(ctx, targetID)
	if err != nil {
		return nil, err
	}
	purges := make([]string, 0, len(purging)+len(lostVols))
	seenPurge := map[string]struct{}{}
	// qits-3962: a volume's name is derived from its work key and target, so a lost volume's
	// name may be held again there; the estate never purges a name a held row names.
	for _, hv := range heldVols {
		seenPurge[hv.VolumeName] = struct{}{}
	}
	for _, p := range purging {
		if _, dup := seenPurge[p.VolumeName]; !dup {
			purges = append(purges, p.VolumeName)
			seenPurge[p.VolumeName] = struct{}{}
		}
	}
	for _, lv := range lostVols {
		if _, dup := seenPurge[lv.VolumeName]; !dup {
			purges = append(purges, lv.VolumeName)
			seenPurge[lv.VolumeName] = struct{}{}
		}
	}

	workVolumes := make([]string, 0, len(heldVols))
	for _, hv := range heldVols {
		workVolumes = append(workVolumes, hv.WorkKey)
	}

	t, err := s.q.GetTarget(ctx, targetID)
	if err != nil {
		return nil, err
	}
	hostCleanup := HostCleanupOf(t)
	wis, err := s.q.ListWarmImages(ctx)
	if err != nil {
		return nil, err
	}
	var warmImages []string
	res := targetReservations(t)
	maxm := targetMaximums(t)
	for _, wi := range wis {
		if warmsTarget(wi.SlotType, int(t.SlotsTotal), res, maxm) {
			warmImages = append(warmImages, wi.Image)
		}
	}

	return protocol.BuildEstate(entries, purges, warmImages, workVolumes, hostCleanup), nil
}

// --- Internal allocation state builders ---

func (s *Service) slotsInTx(ctx context.Context, q *store.Queries, targetRows []store.Target) ([]TargetSlots, error) {
	lastCharges, err := s.lastChargesInTx(ctx, q)
	if err != nil {
		return nil, err
	}
	return s.slotsWithCharges(ctx, q, targetRows, lastCharges)
}

// slotsWithCharges is slotsInTx with the last charges, by target id, already read.
func (s *Service) slotsWithCharges(ctx context.Context, q *store.Queries, targetRows []store.Target, lastCharges map[string]map[SlotType]int64) ([]TargetSlots, error) {
	used, err := s.usedCountsByTarget(ctx, q)
	if err != nil {
		return nil, err
	}
	occupying, err := q.ListOccupyingLeases(ctx)
	if err != nil {
		return nil, err
	}
	committed := map[string]int64{}
	releaseUsed := map[string]int{}
	imageBuilding := map[string]int{}

	for _, l := range occupying {
		if l.TargetID == nil {
			continue
		}
		tid := *l.TargetID
		st, _ := ParseSlotType(l.SlotType)
		if UsesReleaseMemory(st) {
			releaseUsed[tid] += s.poolHoldOf(l)
			if st == apigen.SlotTypeImageBuild.String() && l.ReleaseMemory != nil && *l.ReleaseMemory > 0 {
				imageBuilding[tid] += int(*l.ReleaseMemory)
			}
		} else {
			committed[tid] += ChargeOfSpec(l.Spec)
		}
	}

	globalReserve := s.globalNodeMemoryReserve()
	// qits-3705: a target in a maintenance window takes nothing new, asked at the time of the read.
	scheduleRows, err := q.ListMaintenanceSchedules(ctx)
	if err != nil {
		return nil, err
	}
	schedules := recurringByTarget(scheduleRows)
	now := time.Now().UTC()

	out := make([]TargetSlots, 0, len(targetRows))
	for _, t := range targetRows {
		var maxRel *int
		if t.MaxReleaseMemory != nil {
			v := int(*t.MaxReleaseMemory)
			maxRel = &v
		}
		pool := ReleasePoolOf(maxRel, releaseUsed[t.ID])
		pool.Builder = BuilderMB(t.BuilderMemoryBytes)
		pool.Building = imageBuilding[t.ID]
		pool.CPU = s.cpuOf(t)

		out = append(out, TargetSlots{
			ID:           t.ID,
			Name:         t.Name,
			Total:        int(t.SlotsTotal),
			Reservations: targetReservations(t),
			Maximums:     targetMaximums(t),
			Used:         used[t.ID],
			Connected:    s.registry.Connected(t.ID),
			Quarantined:  targetQuarantined(t),
			SignedIn:     targetSignedIn(t),
			Memory: MemoryState{
				CapacityBytes:  s.capacityOf(t, globalReserve),
				CommittedBytes: committed[t.ID],
				LastCharge:     lastCharges[t.ID],
			},
			Release:      pool,
			Maintenance:  DescribeMaintenance(t.Name, MaintenanceStatusAt(AdHocOf(t), schedules[t.ID], now), now),
			Capabilities: capabilityFlags(t.Capabilities),
		})
	}
	return out, nil
}

func (s *Service) usedCountsByTarget(ctx context.Context, q *store.Queries) (map[string]map[SlotType]int, error) {
	rows, err := q.UsedCountsByTargetAndSlotType(ctx)
	if err != nil {
		return nil, err
	}
	out := map[string]map[SlotType]int{}
	for _, r := range rows {
		if r.TargetID == nil {
			continue
		}
		st, ok := parseCounted(r.SlotType)
		if !ok {
			continue
		}
		if out[*r.TargetID] == nil {
			out[*r.TargetID] = map[SlotType]int{}
		}
		out[*r.TargetID][st] = int(r.Cnt)
	}
	return out, nil
}

func (s *Service) lastChargesInTx(ctx context.Context, q *store.Queries) (map[string]map[SlotType]int64, error) {
	rows, err := q.LastGrantedCharges(ctx)
	if err != nil {
		return nil, err
	}
	out := map[string]map[SlotType]int64{}
	for _, r := range rows {
		if r.TargetID == nil {
			continue
		}
		st, ok := parseCounted(r.SlotType)
		if !ok {
			continue
		}
		if out[*r.TargetID] == nil {
			out[*r.TargetID] = map[SlotType]int64{}
		}
		if b := ChargeOfSpec(r.Spec); b > 0 {
			out[*r.TargetID][st] = b
		}
	}
	return out, nil
}

// chargesInTx is lastChargesInTx and newestChargesInTx in one scan of the leases.
func (s *Service) chargesInTx(ctx context.Context, q *store.Queries) (last map[string]map[SlotType]int64, newest map[SlotType]int64, err error) {
	rows, err := q.GrantedCharges(ctx)
	if err != nil {
		return nil, nil, err
	}
	last, newest = map[string]map[SlotType]int64{}, map[SlotType]int64{}
	seen := map[SlotType]bool{}
	for _, r := range rows { // the latest granted first
		st, ok := parseCounted(r.SlotType)
		if !ok {
			continue
		}
		charge := ChargeOfSpec(r.Spec)
		if !seen[st] && charge > 0 {
			newest[st] = charge
		}
		seen[st] = true
		if r.TargetID == nil || charge <= 0 {
			continue
		}
		if last[*r.TargetID] == nil {
			last[*r.TargetID] = map[SlotType]int64{}
		}
		last[*r.TargetID][st] = charge
	}
	return last, newest, nil
}

func (s *Service) newestChargesInTx(ctx context.Context, q *store.Queries) (map[SlotType]int64, error) {
	rows, err := q.NewestGrantedChargeBySlotType(ctx)
	if err != nil {
		return nil, err
	}
	out := map[SlotType]int64{}
	for _, r := range rows {
		st, ok := parseCounted(r.SlotType)
		if !ok {
			continue
		}
		if b := ChargeOfSpec(r.Spec); b > 0 {
			out[st] = b
		}
	}
	return out, nil
}

func (s *Service) recalculateInTx(ctx context.Context, q *store.Queries, t *store.Target, globalReserve int64) (bool, error) {
	before := t.SlotsTotal
	capBytes := s.capacityOf(*t, globalReserve)
	if capBytes == nil {
		t.SlotsByMemory = nil
	} else {
		allLast, err := s.lastChargesInTx(ctx, q)
		if err != nil {
			return false, err
		}
		newest, err := s.newestChargesInTx(ctx, q)
		if err != nil {
			return false, err
		}
		prices := map[SlotType]int64{}
		own := allLast[t.ID]
		for _, st := range AllSlotTypes {
			p := own[st]
			if p <= 0 {
				p = newest[st]
			}
			if p > 0 {
				prices[st] = p
			}
		}
		byMem := SlotsByMemory(capBytes, targetMaximums(*t), prices)
		t.SlotsByMemory = intPtrToInt32Ptr(byMem)
	}
	t.SlotsTotal = int32(EffectiveSlots(t.SlotsSetting, t.SlotsByMemory, t.SlotsReported))
	return t.SlotsTotal != before, nil
}

func (s *Service) requireMemoryHoldsSlotsInTx(ctx context.Context, q *store.Queries, t store.Target, globalReserve int64) error {
	allLast, err := s.lastChargesInTx(ctx, q)
	if err != nil {
		return err
	}
	ref := SettingsRefusal(TargetSlots{
		ID:           t.ID,
		Name:         t.Name,
		Total:        int(t.SlotsTotal),
		Reservations: targetReservations(t),
		Maximums:     targetMaximums(t),
		Connected:    true,
		SignedIn:     true,
		Memory: MemoryState{
			CapacityBytes: s.capacityOf(t, globalReserve),
			LastCharge:    allLast[t.ID],
		},
	})
	if ref != "" {
		return syserr.BadRequestCode(syserr.SlotsExceedMemory, ref)
	}
	return nil
}

// --- Release runs & memory helpers ---

type releaseRuns struct {
	volumes    map[string]store.WorkVolume
	keeps      []RunKeep
	oldest     map[string]RunKeep
	priorities map[string]int
}

func (r *releaseRuns) order(l store.Lease, req AllocRequest) AllocRequest {
	if isPreparer(l) {
		if l.TargetID != nil {
			if first, ok := r.oldest[*l.TargetID]; ok {
				req.Run = ""
				ts := first.StartedAt
				req.RunStartedAt = &ts
				if first.Priority > req.Priority {
					req.Priority = first.Priority
				}
			}
		}
		return req
	}
	run := runOf(l)
	if run == "" {
		return req
	}
	vol, ok := r.volumes[run]
	if !ok {
		return req
	}
	req.Run = run
	ts := runStartedAtOf(vol)
	req.RunStartedAt = &ts
	if p, ok := r.priorities[run]; ok {
		req.Priority = p
	}
	return req
}

func (r *releaseRuns) recordPeak(ctx context.Context, q *store.Queries, l store.Lease, mb int) error {
	run := runOf(l)
	if run == "" {
		return nil
	}
	vol, ok := r.volumes[run]
	if !ok || int32(mb) <= vol.PeakReleaseMemory {
		return nil
	}
	vol.PeakReleaseMemory = int32(mb)
	r.volumes[run] = vol
	return q.UpdateWorkVolumePeakMemory(ctx, store.UpdateWorkVolumePeakMemoryParams{
		OwnerApp:          vol.OwnerApp,
		WorkKey:           vol.WorkKey,
		PeakReleaseMemory: vol.PeakReleaseMemory,
	})
}

func runOf(l store.Lease) string {
	st, _ := ParseSlotType(l.SlotType)
	if !UsesReleaseMemory(st) || isPreparer(l) || l.WorkKey == nil || !strings.HasPrefix(*l.WorkKey, ReleaseWorkKeyPrefix) {
		return ""
	}
	return l.OwnerApp + "/" + *l.WorkKey
}

// runStartedAtOf is the queue timestamp of v: its preserved run_started_at
// when set, else created_at (qits-4151).
func runStartedAtOf(v store.WorkVolume) time.Time {
	if v.RunStartedAt != nil {
		return *v.RunStartedAt
	}
	return v.CreatedAt
}

// priorRunStartedAtInTx returns the earliest recorded queue timestamp for a
// release work_key across prior volume purges, or now when none is recorded
// (qits-4151).
func (s *Service) priorRunStartedAtInTx(ctx context.Context, q *store.Queries, ownerApp, workKey string, now time.Time) time.Time {
	if !strings.HasPrefix(workKey, ReleaseWorkKeyPrefix) {
		return now
	}
	prior, err := q.GetReleaseRequestRunStartedAt(ctx, store.GetReleaseRequestRunStartedAtParams{
		OwnerApp: ownerApp,
		WorkKey:  workKey,
	})
	if err == nil && prior != nil && prior.Before(now) {
		return *prior
	}
	return now
}

func isPreparer(l store.Lease) bool {
	return l.Role != nil && *l.Role == apigen.LeaseRolePreparer.String()
}

func volumeKeyOf(l store.Lease) string {
	if l.WorkKey == nil || *l.WorkKey == "" {
		return ""
	}
	// qits-3952: an IMAGE_BUILD lease that names a repository builds from git, not a volume.
	if l.SlotType == apigen.SlotTypeImageBuild.String() && l.Repository != nil && *l.Repository != "" {
		return ""
	}
	return *l.WorkKey
}

func (s *Service) runsInTx(ctx context.Context, q *store.Queries, allVols []store.WorkVolume) (*releaseRuns, error) {
	vols := map[string]store.WorkVolume{}
	for _, v := range allVols {
		if v.PurgeRequestedAt == nil && v.LostAt == nil && strings.HasPrefix(v.WorkKey, ReleaseWorkKeyPrefix) {
			vols[v.OwnerApp+"/"+v.WorkKey] = v
		}
	}
	liveLeases, err := q.ListLeasesFiltered(ctx, store.ListLeasesFilteredParams{})
	if err != nil {
		return nil, err
	}
	priorities := map[string]int{}
	held := map[string]int{}
	running := map[string]bool{}
	proceeding := map[string]bool{}

	for _, l := range liveLeases {
		st, _ := ParseSlotType(l.SlotType)
		if !UsesReleaseMemory(st) {
			continue
		}
		run := runOf(l)
		if run == "" {
			continue
		}
		if cur, ok := priorities[run]; !ok || int(l.Priority) > cur {
			priorities[run] = int(l.Priority)
		}
		ls, _ := ParseLeaseState(l.State)
		if l.TargetID != nil && Occupying(ls) {
			if vol, ok := vols[run]; ok {
				running[run] = true
				if *l.TargetID == vol.TargetID {
					held[run] += s.poolHoldOf(l)
				}
			}
			if st == apigen.SlotTypeImageBuild.String() || l.ReleaseMemoryRequested != nil {
				proceeding[run] = true
			}
		}
	}

	var keeps []RunKeep
	oldest := map[string]RunKeep{}
	for run := range running {
		vol := vols[run]
		keep := 0
		if proceeding[run] {
			keep = maxInt(0, int(vol.PeakReleaseMemory)-held[run])
		}
		entry := RunKeep{
			TargetID:  vol.TargetID,
			Run:       run,
			StartedAt: runStartedAtOf(vol),
			KeepMB:    keep,
			Priority:  priorities[run],
		}
		keeps = append(keeps, entry)
		if cur, ok := oldest[vol.TargetID]; !ok ||
			entry.Priority > cur.Priority ||
			(entry.Priority == cur.Priority && entry.StartedAt.Before(cur.StartedAt)) {
			oldest[vol.TargetID] = entry
		}
	}
	return &releaseRuns{volumes: vols, keeps: keeps, oldest: oldest, priorities: priorities}, nil
}

func (s *Service) idleBytes() int64 {
	b, _ := ParseDockerSize(s.cfg.Targets.ReleaseIdleMemory)
	return b
}

func (s *Service) checkoutMB() int {
	b, _ := ParseDockerSize(s.cfg.Targets.ReleaseCheckoutMemory)
	return PoolHold(0, b)
}

func (s *Service) poolHoldAt(memoryMB int) int {
	limitBytes := s.idleBytes()
	if memoryMB > 0 {
		limitBytes = int64(memoryMB) * MBBytes
	}
	return PoolHold(memoryMB, limitBytes)
}

func (s *Service) memoryOf(l store.Lease) string {
	if l.SlotType != apigen.SlotTypeRelease.String() || l.ReleaseMemory == nil {
		return ""
	}
	if *l.ReleaseMemory > 0 {
		return fmt.Sprintf("%dm", *l.ReleaseMemory)
	}
	return s.cfg.Targets.ReleaseIdleMemory
}

// bumpMemoryGeneration advances l's memory generation when the container limit memoryOf asks for
// differs from limitBefore, the limit before l's release memory was changed (qits-3983). The
// estate sends the generation with the limit, and the runner reports it back with the limit it
// applied, so a report the runner made for an earlier limit is told apart from one for this.
func (s *Service) bumpMemoryGeneration(l *store.Lease, limitBefore string) {
	if s.memoryOf(*l) != limitBefore {
		l.MemoryGeneration++
	}
}

func (s *Service) limitBytesOf(l store.Lease) int64 {
	if mem := s.memoryOf(l); mem != "" {
		b, _ := ParseDockerSize(mem)
		return b
	}
	return ChargeOfSpec(l.Spec)
}

// grantHoldOf is the release memory l's grant holds of its target's pool.
func (s *Service) grantHoldOf(l store.Lease) int {
	st, _ := ParseSlotType(l.SlotType)
	if !UsesReleaseMemory(st) {
		return 0
	}
	return PoolHold(int32OrZero(l.ReleaseMemory), s.limitBytesOf(l))
}

// poolHoldOf is the release memory l takes of its target's pool: the larger of its grant and the
// limit its runner last reported for its container (qits-4348). A runner keeps the larger limit
// after a shrink while a smaller one would kill something in the container, so that memory is not
// free until the runner reports the smaller limit. The report counts whatever generation it names:
// an earlier one is still what the container has. Only for a lease that occupies its target.
func (s *Service) poolHoldOf(l store.Lease) int {
	hold := s.grantHoldOf(l)
	st, _ := ParseSlotType(l.SlotType)
	if !UsesReleaseMemory(st) || l.MemoryLimitBytes == nil {
		return hold
	}
	return maxInt(hold, PoolHold(0, *l.MemoryLimitBytes))
}

// keptMemoryGrace is how long a growth asked by a lease that still holds more than its grant waits
// behind older requests for that memory (qits-4348). A runner applies a shrink within seconds and
// tries one it kept every 15 s: what is kept longer is held by something left in the container,
// and is not coming back to the pool.
const keptMemoryGrace = time.Minute

func (s *Service) requestOf(l store.Lease, pinned string) AllocRequest {
	return AllocRequest{
		LeaseID:      l.ID,
		Type:         SlotTypeCounted(l),
		Priority:     int(l.Priority),
		RequestedAt:  l.RequestedAt,
		PinnedTo:     pinned,
		ChargeBytes:  ChargeOfSpec(l.Spec),
		Avoiding:     strOrEmpty(l.AvoidTargetID),
		ReleaseUnits: int32OrZero(l.ReleaseMemory),
		Requires:     neededCapabilities(l),
	}
}

// growthOf is l's growth to wanted MB. It asks for what its grant lacks, and is lent what its
// container still holds above the grant, so its own kept memory never blocks it (qits-4348). It is
// asked of the pool, not taken at once: usually the shrink is seconds away, and that memory then
// goes to who waits first.
func (s *Service) growthOf(l store.Lease, wanted int, now time.Time) AllocRequest {
	at := l.RequestedAt
	if l.ReleaseMemoryRequestedAt != nil {
		at = *l.ReleaseMemoryRequestedAt
	}
	granted := s.grantHoldOf(l)
	kept := s.poolHoldOf(l) - granted
	return AllocRequest{
		LeaseID:      l.ID,
		Type:         apigen.SlotTypeRelease.String(),
		Priority:     int(l.Priority),
		RequestedAt:  at,
		PinnedTo:     strOrEmpty(l.TargetID),
		ReleaseUnits: maxInt(0, wanted-granted),
		Growth:       true,
		KeptMB:       kept,
		KeptLong:     kept > 0 && now.Sub(at) >= keptMemoryGrace,
	}
}

func (s *Service) requestEstimateInTx(ctx context.Context, q *store.Queries) int {
	count := maxInt(1, s.cfg.Targets.ReleaseEstimateRequests)
	idle := s.poolHoldAt(0)
	rows, err := q.ListNewestReleaseRequestPeaks(ctx, store.ListNewestReleaseRequestPeaksParams{Idle: int32(idle), Count: int32(count)})
	if err != nil {
		return s.cfg.Targets.ReleaseImageBuildMemory
	}
	peaks := make([]int, 0, len(rows))
	for _, p := range rows {
		peaks = append(peaks, int(p))
	}
	return RequestEstimate(peaks, idle, s.cfg.Targets.ReleaseImageBuildMemory, count, s.cfg.Targets.ReleaseEstimatePct)
}

func (s *Service) requestsAtOnce(t store.Target, estimate int) int {
	var cores *int
	if t.CpuCount != nil {
		v := int(*t.CpuCount)
		cores = &v
	}
	return BuildsAtOnce(int32OrZero(t.MaxReleaseMemory), cores, estimate, s.cfg.Targets.ReleaseCoresPerBuild)
}

func (s *Service) provisionedVolumesInTx(ctx context.Context, q *store.Queries) (map[string][]store.WorkVolume, error) {
	allVols, err := q.ListAllWorkVolumes(ctx)
	if err != nil {
		return nil, err
	}
	liveLeases, err := q.ListLeasesFiltered(ctx, store.ListLeasesFilteredParams{SlotType: ptrStr(apigen.SlotTypeRelease.String())})
	if err != nil {
		return nil, err
	}
	liveKeys := map[string]bool{}
	for _, l := range liveLeases {
		if l.WorkKey != nil && strings.HasPrefix(*l.WorkKey, ReleaseWorkKeyPrefix) {
			ls, _ := ParseLeaseState(l.State)
			if ls == apigen.ListLeasesStateQueued.String() || Occupying(ls) {
				liveKeys[l.OwnerApp+"/"+*l.WorkKey] = true
			}
		}
	}
	// qits-4049: a volume counts while a live lease mounts it, or for the
	// provision grace while no lease has mounted it yet (its container is on
	// the way). A request whose container ended at a gate counts nowhere, as
	// in the Java service.
	mounted, err := q.ListMountedReleaseWorkVolumeKeys(ctx)
	if err != nil {
		return nil, err
	}
	ever := map[string]bool{}
	for _, k := range mounted {
		ever[k.OwnerApp+"/"+k.WorkKey] = true
	}
	cutoff := time.Now().UTC().Add(-s.cfg.Targets.ReleaseProvisionGrace)
	out := map[string][]store.WorkVolume{}
	for _, v := range allVols {
		if v.PurgeRequestedAt != nil || v.LostAt != nil || !strings.HasPrefix(v.WorkKey, ReleaseWorkKeyPrefix) {
			continue
		}
		key := v.OwnerApp + "/" + v.WorkKey
		if liveKeys[key] || !ever[key] && v.CreatedAt.After(cutoff) {
			out[v.TargetID] = append(out[v.TargetID], v)
		}
	}
	return out, nil
}

// heldOf is what each of vols is expected to hold: its learned peak, else
// estimate. Placement and the target view read it alike.
func heldOf(vols []store.WorkVolume, idle, estimate int) []int {
	held := make([]int, 0, len(vols))
	for _, v := range vols {
		if int(v.PeakReleaseMemory) > idle {
			held = append(held, int(v.PeakReleaseMemory))
		} else {
			held = append(held, estimate)
		}
	}
	return held
}

// takesAnotherRequest says whether t takes one more release request while it
// holds held (qits-3977, qits-4005): never more requests than it builds at
// once, and fewer while its memory or its CPUs say no. Every placement of a
// request on a target passes it: a new hold, a move, a resumed container.
func (s *Service) takesAnotherRequest(t store.Target, held []int, estimate int) bool {
	atOnce := s.requestsAtOnce(t, estimate)
	return TakesAnotherRequest(int32OrZero(t.MaxReleaseMemory), s.cpuOf(t), held, estimate, &atOnce)
}

// takesAnotherRequestInTx says whether targetID takes one more release
// request now (qits-4022), over the provisioned volumes and estimate
// placement reads. False for an unknown target.
func (s *Service) takesAnotherRequestInTx(ctx context.Context, q *store.Queries, targetID string) (bool, error) {
	t, err := q.GetTarget(ctx, targetID)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	provMap, err := s.provisionedVolumesInTx(ctx, q)
	if err != nil {
		return false, err
	}
	est := s.requestEstimateInTx(ctx, q)
	return s.takesAnotherRequest(t, heldOf(provMap[targetID], s.poolHoldAt(0), est), est), nil
}

// takesItsRequestInTx says whether the request of ownerApp's work volume
// workKey may run on the target that holds the volume (qits-4037): yes while
// it counts there already (a live lease mounts the volume, or it was held
// less than the provision grace ago), else only when that target takes one
// more request. A request that waited at a gate counts nowhere, so one that
// resumes onto a target that is full again is refused: qits-release moves
// it, or gives its volume back and lets it wait in the queue. True for a key
// with no volume.
func (s *Service) takesItsRequestInTx(ctx context.Context, q *store.Queries, ownerApp, workKey string) (bool, error) {
	vol, err := q.GetWorkVolume(ctx, store.GetWorkVolumeParams{OwnerApp: ownerApp, WorkKey: workKey})
	if errors.Is(err, pgx.ErrNoRows) {
		return true, nil
	}
	if err != nil {
		return false, err
	}
	provMap, err := s.provisionedVolumesInTx(ctx, q)
	if err != nil {
		return false, err
	}
	for _, v := range provMap[vol.TargetID] {
		if v.OwnerApp == ownerApp && v.WorkKey == workKey {
			return true, nil
		}
	}
	return s.takesAnotherRequestInTx(ctx, q, vol.TargetID)
}

// anyReleaseTargetInTx says whether an available target offers release
// memory now: with one, a hold that finds no target with a free place waits
// for one (RELEASE_TARGETS_BUSY, qits-3950) rather than failing.
func (s *Service) anyReleaseTargetInTx(ctx context.Context, q *store.Queries) (bool, error) {
	rows, err := q.ListTargets(ctx)
	if err != nil {
		return false, err
	}
	for _, t := range rows {
		if s.registry.Connected(t.ID) && !targetQuarantined(t) && t.MaxReleaseMemory != nil && *t.MaxReleaseMemory > 0 {
			return true, nil
		}
	}
	return false, nil
}

// waitsForCapabilitiesInTx is why a new request that requires requires waits (qits-4171), while
// no connected target that offers release memory reports them; "" once one does.
func (s *Service) waitsForCapabilitiesInTx(ctx context.Context, q *store.Queries, requires []string) (string, error) {
	rows, err := q.ListTargets(ctx)
	if err != nil {
		return "", err
	}
	var connected []TargetSlots
	for _, t := range rows {
		if !s.registry.Connected(t.ID) || t.MaxReleaseMemory == nil || *t.MaxReleaseMemory <= 0 {
			continue
		}
		ts := TargetSlots{ID: t.ID, Name: t.Name, Capabilities: capabilityFlags(t.Capabilities)}
		if ts.Capable(requires) {
			return "", nil
		}
		connected = append(connected, ts)
	}
	return WaitsForCapabilities(requires, connected), nil
}

// releaseReads is what the release memory views of all targets share.
type releaseReads struct {
	estimate    int
	provisioned map[string][]store.WorkVolume // by target id
	queued      int
}

func (s *Service) readReleases(ctx context.Context) releaseReads {
	provisioned, _ := s.provisionedVolumesInTx(ctx, s.q)
	return releaseReads{
		estimate:    s.requestEstimateInTx(ctx, s.q),
		provisioned: provisioned,
		queued:      s.queuedReleases(ctx),
	}
}

func (s *Service) releaseMemoryView(ctx context.Context, t store.Target) *TargetReleaseMemoryView {
	if t.MaxReleaseMemory == nil {
		return nil
	}
	occ, _ := s.q.ListOccupyingLeasesByTarget(ctx, &t.ID)
	return s.releaseMemoryOf(t, occ, s.readReleases(ctx))
}

// releaseMemoryViews is releaseMemoryView of each of rows, by target id. It reads the database as
// often for many targets as for one (qits-5595).
func (s *Service) releaseMemoryViews(ctx context.Context, rows []store.Target) map[string]*TargetReleaseMemoryView {
	all, _ := s.q.ListOccupyingLeases(ctx)
	occupying := map[string][]store.Lease{}
	for _, l := range all {
		if l.TargetID != nil {
			occupying[*l.TargetID] = append(occupying[*l.TargetID], l)
		}
	}
	reads := s.readReleases(ctx)
	out := make(map[string]*TargetReleaseMemoryView, len(rows))
	for _, t := range rows {
		out[t.ID] = s.releaseMemoryOf(t, occupying[t.ID], reads)
	}
	return out
}

// releaseMemoryOf is the view of t, whose occupying leases are occ; nil when it offers none.
func (s *Service) releaseMemoryOf(t store.Target, occ []store.Lease, reads releaseReads) *TargetReleaseMemoryView {
	if t.MaxReleaseMemory == nil {
		return nil
	}
	total := int(*t.MaxReleaseMemory)
	used := 0
	for _, l := range occ {
		st, _ := ParseSlotType(l.SlotType)
		if UsesReleaseMemory(st) {
			used += s.poolHoldOf(l)
		}
	}
	atOnce := s.requestsAtOnce(t, reads.estimate)
	provVols := reads.provisioned[t.ID]
	held := heldOf(provVols, s.poolHoldAt(0), reads.estimate)
	reqFree := RequestsTaken(total, s.cpuOf(t), held, reads.estimate, &atOnce)
	return &TargetReleaseMemoryView{
		Total:          int32(total),
		Used:           int32(used),
		Free:           int32(maxInt(0, total-used)),
		RequestsAtOnce: int32(atOnce),
		Provisioned:    int32(len(provVols)),
		RequestsFree:   int32(reqFree),
		Queued:         int32(reads.queued),
	}
}

// queuedReleases is how many release leases wait. They wait for any target.
func (s *Service) queuedReleases(ctx context.Context) int {
	rows, _ := s.q.ListQueuedLeases(ctx)
	n := 0
	for _, l := range rows {
		if l.SlotType == apigen.SlotTypeRelease.String() {
			n++
		}
	}
	return n
}

// volumeTargetInTx chooses the target of a new release work volume: an available one that offers
// release memory, reports every capability in requires (qits-4171) and takes one more request.
func (s *Service) volumeTargetInTx(ctx context.Context, q *store.Queries, excluded map[string]bool, requires []string) (string, error) {
	allTargets, err := q.ListTargets(ctx)
	if err != nil {
		return "", err
	}
	var rows []store.Target
	for _, t := range allTargets {
		if !excluded[t.ID] {
			rows = append(rows, t)
		}
	}
	slots, err := s.slotsInTx(ctx, q, rows)
	if err != nil {
		return "", err
	}
	provMap, err := s.provisionedVolumesInTx(ctx, q)
	if err != nil {
		return "", err
	}
	idle := s.poolHoldAt(0)
	est := s.requestEstimateInTx(ctx, q)
	provisioned := map[string]int{}
	concurrency := map[string]int{}
	for _, r := range rows {
		held := heldOf(provMap[r.ID], idle, est)
		provisioned[r.ID] = len(held)
		// qits-3958: a target that takes no more requests is bounded at what
		// it holds; the others are not bounded.
		if !s.takesAnotherRequest(r, held, est) {
			concurrency[r.ID] = len(held)
		}
	}
	pending := map[string]int64{}
	checkout := int64(maxInt(s.checkoutMB(), idle))
	for tid, vols := range provMap {
		pending[tid] += int64(len(vols)) * checkout
	}
	return VolumeTarget(slots, pending, provisioned, concurrency, requires), nil
}

func workVolumeNameForLease(l store.Lease, targetID string) string {
	if len(l.Adopt) > 0 {
		var m map[string]string
		if err := json.Unmarshal(l.Adopt, &m); err == nil && m["volume"] != "" {
			return m["volume"]
		}
	}
	return WorkVolumeName(strOrEmpty(l.WorkKey), targetID)
}

func WorkVolumeName(workKey, targetID string) string {
	prefix := targetID
	if len(prefix) > 8 {
		prefix = prefix[:8]
	}
	return "qits-system-runner-work-" + workKey + "-" + prefix
}

// setLeaseDetailInTx writes why l waits, when that is new, and updates l to the written row. stale
// answers that the lease changed since l was read; then nothing is written and l is left as it was.
func setLeaseDetailInTx(ctx context.Context, q *store.Queries, l *store.Lease, detail *string) (stale bool, err error) {
	if strOrEmpty(l.Detail) == strOrEmpty(detail) && (l.Detail == nil) == (detail == nil) {
		return false, nil
	}
	upd, err := q.SetLeaseDetail(ctx, store.SetLeaseDetailParams{
		ID:                         l.ID,
		Detail:                     detail,
		ReadState:                  l.State,
		ReadSpecHash:               l.SpecHash,
		ReadReleaseMemory:          l.ReleaseMemory,
		ReadReleaseMemoryRequested: l.ReleaseMemoryRequested,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return true, nil
	}
	if err != nil {
		return false, err
	}
	*l = upd
	return false, nil
}

func leaseToUpdateParams(l store.Lease) store.UpdateLeaseParams {
	return store.UpdateLeaseParams{
		ID:                       l.ID,
		TargetID:                 l.TargetID,
		AvoidTargetID:            l.AvoidTargetID,
		State:                    l.State,
		Spec:                     l.Spec,
		SpecHash:                 l.SpecHash,
		ExitCode:                 l.ExitCode,
		Detail:                   l.Detail,
		GrantedAt:                l.GrantedAt,
		StartedAt:                l.StartedAt,
		EndedAt:                  l.EndedAt,
		EndingSince:              l.EndingSince,
		EndingNudgedAt:           l.EndingNudgedAt,
		OomKills:                 l.OomKills,
		OomEvents:                l.OomEvents,
		MemoryPeakBytes:          l.MemoryPeakBytes,
		OomKilled:                l.OomKilled,
		Resolvers:                l.Resolvers,
		ResolversStale:           l.ResolversStale,
		Generation:               l.Generation,
		ReleaseMemory:            l.ReleaseMemory,
		ReleaseMemoryRequested:   l.ReleaseMemoryRequested,
		ReleaseMemoryRequestedAt: l.ReleaseMemoryRequestedAt,
		MemoryLimitBytes:         l.MemoryLimitBytes,
		Digest:                   l.Digest,
		MemoryGeneration:         l.MemoryGeneration,
		MemoryLimitGeneration:    l.MemoryLimitGeneration,
	}
}

// SlotTypeCounted is the slot type l counts as when leases are placed: its own, and PoolDesk for a
// reserved WORKSPACE lease (qits-4851), which takes the capacity a target keeps apart for it. The
// aggregate queries over leases count the same way.
func SlotTypeCounted(l store.Lease) SlotType {
	st, _ := ParseSlotType(l.SlotType)
	return CountedAs(st, l.Reserved)
}
