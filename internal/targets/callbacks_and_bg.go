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
	"qits.wohlben.eu/qits-system-goservice/internal/config"
	"qits.wohlben.eu/qits-system-goservice/internal/peers"
	"qits.wohlben.eu/qits-system-goservice/internal/protocol"
	"qits.wohlben.eu/qits-system-goservice/internal/runner"
	"qits.wohlben.eu/qits-system-goservice/internal/store"
)

// --- runner.TargetCallbacks implementation ---

func (s *Service) FindTargetIDByClientID(ctx context.Context, clientID string) (string, bool, error) {
	cid := clientID
	t, err := s.q.GetTargetByClientID(ctx, &cid)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return "", false, nil
		}
		return "", false, err
	}
	return t.ID, true, nil
}

func (s *Service) OnHello(ctx context.Context, targetID, connID string, hello protocol.Hello) {
	// The runner is held to its target's effective pin (qits-4294): the target's own runner image
	// when it has one, else the service pin. Read under the target's row lock below.
	var pin runner.Pin
	upgradingTo := ""

	globalReserve := s.globalNodeMemoryReserve()
	now := time.Now().UTC()
	var updated store.Target
	err := s.withTx(ctx, func(q *store.Queries) error {
		t, gerr := q.GetTargetForUpdate(ctx, targetID)
		if gerr != nil {
			return gerr
		}
		pin = s.RunnerPin(t)
		upgradingTo = pin.UpgradeFrom(hello.RunnerVersion)
		repSlots := int32(maxInt(0, hello.Slots))
		t.SlotsReported = &repSlots
		_, _ = s.recalculateInTx(ctx, q, &t, globalReserve)
		if hello.RunnerVersion != "" {
			v := hello.RunnerVersion
			t.RunnerVersion = &v
		}
		if hello.Capabilities != nil {
			t.Capabilities = runner.MarshalCapabilities(hello.Capabilities)
		}
		if strings.TrimSpace(hello.CredentialVolume) != "" {
			cv := hello.CredentialVolume
			t.CredentialVolume = &cv
		}
		var uerr error
		updated, uerr = q.UpdateTargetHello(ctx, store.UpdateTargetHelloParams{
			ID:               t.ID,
			SlotsReported:    t.SlotsReported,
			SlotsByMemory:    t.SlotsByMemory,
			SlotsTotal:       t.SlotsTotal,
			RunnerVersion:    t.RunnerVersion,
			Capabilities:     t.Capabilities,
			CredentialVolume: t.CredentialVolume,
			LastSeenAt:       &now,
		})
		return uerr
	})
	if err != nil {
		s.log.Warn("failed recording runner hello", "targetId", targetID, "error", err)
		return
	}

	// A runner that pulls before it drains (qits-4786) keeps serving while it pulls: it is greeted
	// as serving, its rollover is pending, and it is drained only at its UpgradeReady.
	drainingTo := upgradingTo
	if hello.PullsBeforeDrain {
		drainingTo = ""
	}
	sess, retired := s.registry.MarkGreeted(ctx, connID, hello.RunnerVersion, hello.Capabilities, drainingTo)
	if sess == nil {
		return
	}
	select {
	case s.runnerConnected <- targetID:
	default: // full: the next interval reads it
	}
	if upgradingTo != "" && drainingTo == "" {
		s.registry.SetPendingUpgrade(connID, upgradingTo)
	}

	// Send Ack (slots=0 while quarantined or draining)
	s.sendAckTo(ctx, updated, sess, hello.HeldLeases, drainingTo != "")

	// If upgrading, send Upgrade frame right after Ack.
	if upgradingTo != "" {
		_ = sess.Sender.Send(protocol.BuildUpgrade(upgradingTo, pin.Image, ""))
	}

	// Retire superseded connections on smooth handover.
	for _, old := range retired {
		_ = old.Sender.Send(protocol.BuildRetire("superseded by new runner connection", "SUPERSEDED"))
		_ = old.Sender.Close(1000, "superseded")
	}

	// Push estate and trigger probe/health check if awaiting first check.
	s.PushEstate(ctx, targetID)
	if targetQuarantined(updated) && strOrEmpty(updated.QuarantineReason) == AwaitingFirstHealthCheck {
		_, _ = s.TriggerHealthCheck(ctx, targetID)
	}
	s.RequestPass()
}

func (s *Service) SendAck(ctx context.Context, targetID string) {
	t, err := s.q.GetTarget(ctx, targetID)
	if err != nil {
		return
	}
	sess := s.registry.AnyGreeted(targetID)
	if sess == nil {
		return
	}
	s.sendAckTo(ctx, t, sess, nil, sess.Draining)
}

func (s *Service) sendAckTo(ctx context.Context, t store.Target, sess *runner.Session, heldLeases []string, draining bool) {
	slots := int(t.SlotsTotal)
	if targetQuarantined(t) || draining {
		slots = 0
	}
	regHost := s.addresses.RegistryHost()
	slotImages := map[string]any{
		"workspace": "",
		"release":   "",
	}
	if regHost != "" {
		slotImages["workspace"] = regHost + "/" + config.WorkspaceImagePackage
		slotImages["release"] = regHost + "/" + config.BuildImagesDirectory
	}
	ext := map[string]any{
		"slotImages":      slotImages,
		"registryMirrors": s.addresses.RegistryMirrors(),
	}
	probe := s.probeImage()
	if probe != "" {
		ext["probeImage"] = probe
	} else {
		s.log.Info("no workspace image yet: the runner does not probe its logins", "targetId", t.ID)
	}
	if t.MaxReleaseMemory != nil && *t.MaxReleaseMemory > 0 {
		ext["builderMemory"] = int(*t.MaxReleaseMemory)
	}
	if (t.GitMirror || t.ArtifactsMirror || t.ImageMirror) && t.NodeMirrorClientID != nil && t.NodeMirrorClientSecret != nil {
		nm := map[string]any{
			"git":          t.GitMirror,
			"image":        s.MirrorPin(t).Image,
			"clientId":     *t.NodeMirrorClientID,
			"clientSecret": *t.NodeMirrorClientSecret,
			"tokenUrl":     s.addresses.TokenURL(),
			"githostUrl":   s.addresses.GithostURL(),
			"eventsUrl":    s.addresses.EventsURL(),
			"projectsUrl":  s.addresses.ProjectsURL(),
		}
		if t.ArtifactsMirror {
			nm["artifacts"] = true
			if mURL := s.addresses.MirrorURL(); mURL != "" {
				nm["mirrorUrl"] = mURL
			}
			if goPrefix := s.addresses.GoModulePrefix(); goPrefix != "" {
				nm["goModulePrefix"] = goPrefix
			}
		}
		if t.ImageMirror {
			nm["images"] = true
			if mURL := s.addresses.MirrorURL(); mURL != "" {
				nm["imageMirrorUrl"] = mURL
			}
		}
		if (t.ArtifactsMirror || t.ImageMirror) && regHost != "" {
			nm["registryUrl"] = "https://" + regHost
		}
		ext["nodeMirror"] = nm
	} else {
		ext["nodeMirror"] = map[string]any{"git": false}
	}
	if t.NodeMirrorGitResetGeneration > 0 || t.NodeMirrorArtifactsResetGeneration > 0 || t.NodeMirrorImagesResetGeneration > 0 {
		ext["nodeMirrorResets"] = map[string]any{
			"git":       t.NodeMirrorGitResetGeneration,
			"artifacts": t.NodeMirrorArtifactsResetGeneration,
			"images":    t.NodeMirrorImagesResetGeneration,
		}
	}

	var adopted []string
	if len(heldLeases) > 0 {
		adopted = []string{}
		tid := t.ID
		if rows, err := s.q.ListTargetEstateLeases(ctx, &tid); err == nil {
			liveSet := map[string]bool{}
			for _, r := range rows {
				liveSet[r.ID] = true
			}
			for _, hid := range heldLeases {
				if liveSet[hid] {
					adopted = append(adopted, hid)
				}
			}
		}
	}

	if err := sess.Sender.Send(protocol.BuildAck(slots, adopted, ext)); err == nil {
		s.probeMu.Lock()
		if s.ackedProbe == nil {
			s.ackedProbe = map[string]ackedProbe{}
		}
		s.ackedProbe[t.ID] = ackedProbe{session: sess, image: probe}
		s.probeMu.Unlock()
	}
}

// RefreshProbeImages re-sends the Ack to every connected runner whose last Ack named another
// login-probe image than the one probeImage answers now, and answers how many it sent
// (qits-4307). The probe image used to travel only in the Ack of the startup handshake, so a
// runner kept probing with, and protecting from its image sweep, a superseded workspace image
// until it next reconnected. The runner already takes a re-sent Ack whole (the same frame a
// target patch re-sends): it replaces the probe image, reprobes and drops the old image from its
// current set. Only a session this process has already acked is refreshed: a session still
// between its Hello and the Ack that answers it is left to that Ack, which alone carries the
// adopted leases (a re-sent Ack adopts nothing).
func (s *Service) RefreshProbeImages(ctx context.Context) int {
	probe := s.probeImage()
	if probe == "" {
		return 0
	}
	sent := 0
	for _, tid := range s.registry.ConnectedTargetIDs() {
		sess := s.registry.AnyGreeted(tid)
		if sess == nil {
			continue
		}
		s.probeMu.Lock()
		held, ok := s.ackedProbe[tid]
		s.probeMu.Unlock()
		if !ok || held.session != sess || held.image == probe {
			continue
		}
		t, err := s.q.GetTarget(ctx, tid)
		if err != nil {
			continue
		}
		s.log.Info("re-sending the Ack: the login-probe image moved", "targetId", tid, "from", held.image, "to", probe)
		s.sendAckTo(ctx, t, sess, nil, sess.Draining)
		sent++
	}
	return sent
}

func (s *Service) PushEstate(ctx context.Context, targetID string) {
	sess := s.registry.AnyGreeted(targetID)
	if sess == nil {
		return
	}
	frame, err := s.estateFor(ctx, targetID, s.registry.ProjectSessions(sess.Sender.ID()))
	if err != nil {
		s.log.Warn("failed building estate frame", "targetId", targetID, "error", err)
		return
	}
	_ = sess.Sender.Send(frame)
}

func (s *Service) OnInventory(ctx context.Context, targetID string, inv protocol.Inventory) {
	now := time.Now().UTC()
	_ = s.q.UpdateTargetSeen(ctx, store.UpdateTargetSeenParams{ID: targetID, LastSeenAt: &now})
	s.recordPressure(targetID, inv.Node)

	// 1. Apply lease reports
	reported := make(map[string]protocol.LeaseReport, len(inv.Leases))
	for _, r := range inv.Leases {
		reported[r.LeaseID] = r
	}
	var changed, applied []store.Lease
	var credited []string
	freed := false

	err := s.withTx(ctx, func(q *store.Queries) error {
		tid := targetID
		// Locked: each reported lease is written back whole, and must not undo its end (qits-5159).
		mine, gerr := q.ListOccupyingLeasesByTargetForUpdate(ctx, &tid)
		if gerr != nil {
			return gerr
		}
		for _, l := range mine {
			rep, has := reported[l.ID]
			var repPtr *protocol.LeaseReport
			if has {
				cp := rep
				repPtr = &cp
			}
			beforeLimit := AppliedMemoryLimitBytes(l)
			beforeHold := s.poolHoldOf(l)
			killed := applyLeaseMemory(&l, repPtr)
			if killed {
				credited = append(credited, l.ID)
			}
			applyLeaseResolvers(&l, repPtr)
			applyLeaseMemoryLimit(&l, repPtr)
			freed = freed || s.poolHoldOf(l) < beforeHold
			beforeState := l.State
			moved := transitionLease(&l, repPtr, now)
			limitApplied := !int64PtrEq(beforeLimit, AppliedMemoryLimitBytes(l))
			if moved || killed || limitApplied {
				upd, uerr := q.UpdateLease(ctx, leaseToUpdateParams(l))
				if uerr != nil {
					return uerr
				}
				switch {
				case upd.State != beforeState || killed:
					changed = append(changed, upd)
				case limitApplied && AppliedMemoryLimitBytes(upd) != nil && int32OrZero(upd.ReleaseMemory) > 0 &&
					upd.State == apigen.ListLeasesStateRunning.String():
					applied = append(applied, upd)
				}
			} else if repPtr != nil {
				_, _ = q.UpdateLease(ctx, leaseToUpdateParams(l))
			}
		}

		// 2. Reconcile purged / lost volumes reported absent by runner.
		presentVols := map[string]bool{}
		for _, vn := range inv.Volumes {
			presentVols[vn] = true
		}
		purging, _ := q.ListPurgingWorkVolumesByTarget(ctx, targetID)
		for _, pv := range purging {
			if !presentVols[pv.VolumeName] {
				_ = q.DeleteWorkVolume(ctx, store.DeleteWorkVolumeParams{OwnerApp: pv.OwnerApp, WorkKey: pv.WorkKey})
			}
		}
		lostVols, _ := q.ListLostWorkVolumesByTarget(ctx, targetID)
		for _, lv := range lostVols {
			if !presentVols[lv.VolumeName] {
				_ = q.DeleteLostWorkVolume(ctx, store.DeleteLostWorkVolumeParams{TargetID: lv.TargetID, VolumeName: lv.VolumeName})
			}
		}
		return nil
	})
	if err != nil {
		s.log.Warn("failed applying inventory", "targetId", targetID, "error", err)
		return
	}

	for _, l := range changed {
		s.publishLeaseChanged(ctx, l)
	}
	for _, l := range applied {
		s.events.LeaseMemoryApplied(ctx, l, s.targetNameOf(ctx, l))
	}

	// 3. Apply node memory & CPU facts
	if inv.Node != nil {
		s.applyNodeFacts(ctx, targetID, inv.Node, credited)
	}

	// 4. Trigger allocation pass if any slot was freed, or a shrink was applied (qits-4348)
	for _, l := range changed {
		freed = freed || !Occupying(l.State)
	}
	if freed {
		s.RequestPass()
	}
}

func (s *Service) applyNodeFacts(ctx context.Context, targetID string, node *protocol.NodeFacts, creditedLeases []string) {
	globalReserve := s.globalNodeMemoryReserve()
	now := time.Now().UTC()
	var updated store.Target
	var delta int64
	var projectIDs []string
	var slotsMoved bool
	var cpuBusyFlipped bool

	err := s.withTx(ctx, func(q *store.Queries) error {
		t, gerr := q.GetTargetForUpdate(ctx, targetID)
		if gerr != nil {
			return gerr
		}
		var beforeOOM, afterOOM *int64
		if node.NodeOomKills != nil {
			beforeOOM = t.NodeOomKills
			afterOOM = node.NodeOomKills
		} else {
			beforeOOM = t.KernelOomKills
			afterOOM = node.KernelOomKills
		}
		sized := !int64PtrEq(t.MemoryMaxBytes, node.MemoryMaxBytes) ||
			!int64PtrEq(t.MemoryTotalBytes, node.MemoryTotalBytes) ||
			!int64PtrEq(t.BuilderMemoryBytes, node.BuilderMemoryBytes)

		t.NodeOomKills = node.NodeOomKills
		t.KernelOomKills = node.KernelOomKills
		t.MemoryMaxBytes = node.MemoryMaxBytes
		t.MemoryTotalBytes = node.MemoryTotalBytes
		t.BuilderMemoryBytes = node.BuilderMemoryBytes
		t.BuilderConcurrentBuilds = intPtrToInt32Ptr(node.BuilderConcurrentBuilds)
		t.MemoryAvailableBytes = node.MemoryAvailableBytes
		t.SwapTotalBytes = node.SwapTotalBytes
		t.SwapFreeBytes = node.SwapFreeBytes
		t.MemoryPressureFullAvg300 = node.MemoryPressureFullAvg300
		t.MemoryReportedAt = &now

		if sized {
			slotsMoved, _ = s.recalculateInTx(ctx, q, &t, globalReserve)
		}
		var uerr error
		updated, uerr = q.UpdateTargetMemory(ctx, store.UpdateTargetMemoryParams{
			ID:                       t.ID,
			NodeOomKills:             t.NodeOomKills,
			KernelOomKills:           t.KernelOomKills,
			MemoryMaxBytes:           t.MemoryMaxBytes,
			MemoryTotalBytes:         t.MemoryTotalBytes,
			BuilderMemoryBytes:       t.BuilderMemoryBytes,
			BuilderConcurrentBuilds:  t.BuilderConcurrentBuilds,
			MemoryAvailableBytes:     t.MemoryAvailableBytes,
			SwapTotalBytes:           t.SwapTotalBytes,
			SwapFreeBytes:            t.SwapFreeBytes,
			MemoryPressureFullAvg300: t.MemoryPressureFullAvg300,
			MemoryReportedAt:         t.MemoryReportedAt,
			SlotsByMemory:            t.SlotsByMemory,
			SlotsTotal:               t.SlotsTotal,
		})
		if uerr != nil {
			return uerr
		}

		// CPU count/load
		if node.CPUCount != nil || node.CPULoad1 != nil {
			var oldCores *int
			if t.CpuCount != nil {
				v := int(*t.CpuCount)
				oldCores = &v
			}
			use := s.cpuUse(targetID, now)
			before := CPUOf(oldCores, t.CpuLoad).WithUse(use)
			after := CPUOf(node.CPUCount, node.CPULoad1).WithUse(use)
			cpuBusyFlipped = before.Busy() != after.Busy() || before.Loaded() != after.Loaded()
			s.recordCPULoad(targetID, node.CPUCount, node.CPULoad1)
			_ = q.UpdateTargetCpu(ctx, store.UpdateTargetCpuParams{
				ID:       t.ID,
				CpuCount: intPtrToInt32Ptr(node.CPUCount),
				CpuLoad:  node.CPULoad1,
			})
		}

		if beforeOOM != nil && afterOOM != nil && *afterOOM > *beforeOOM {
			delta = *afterOOM - *beforeOOM
			tid := targetID
			if leases, lerr := q.ListLiveLeasesWithProjectOnTarget(ctx, &tid); lerr == nil {
				seen := map[string]bool{}
				for _, l := range leases {
					// Only the leases occupying the target may have been hit (GRANTED, RUNNING,
					// ENDING), as Java's TargetOomKilled names them; an EXITED or FAILED one is not.
					if l.ProjectID != nil && Occupying(l.State) && !seen[*l.ProjectID] {
						seen[*l.ProjectID] = true
						projectIDs = append(projectIDs, *l.ProjectID)
					}
				}
			}
		}
		return nil
	})
	if err != nil {
		return
	}
	if delta > 0 {
		s.events.OomKilled(ctx, updated, delta, projectIDs, creditedLeases)
	}
	if slotsMoved {
		s.SendAck(ctx, targetID)
		s.RequestPass()
	} else if cpuBusyFlipped {
		s.RequestPass()
	}
}

func (s *Service) OnUsage(ctx context.Context, targetID string, usage protocol.NodeUsage) {
	s.RecordUsage(ctx, targetID, usage)
}

func (s *Service) OnLoginState(ctx context.Context, targetID string, login protocol.LoginState) {
	checkedAt := time.Now().UTC()
	if login.CheckedAt != "" {
		if parsed, err := time.Parse(time.RFC3339Nano, login.CheckedAt); err == nil {
			checkedAt = parsed
		}
	}
	var updated store.Target
	var changed bool
	err := s.withTx(ctx, func(q *store.Queries) error {
		t, gerr := q.GetTargetForUpdate(ctx, targetID)
		if gerr != nil {
			return gerr
		}
		vol := t.CredentialVolume
		if strings.TrimSpace(login.Volume) != "" {
			v := login.Volume
			vol = &v
		}
		next := heldLogin(t, login.Claude, login.Kimi, login.Agy, checkedAt)
		changed = strOrEmpty(t.LoginClaude) != next.claude || strOrEmpty(t.LoginKimi) != next.kimi ||
			strOrEmpty(t.LoginAgy) != next.agy
		if next.held {
			s.log.Info("a login probe got no answer; the last one stands", "targetId", t.ID,
				"claude", next.claude, "readAt", next.readAt, "unansweredSince", next.unansweredSince)
		}
		var uerr error
		updated, uerr = q.UpdateTargetLogin(ctx, store.UpdateTargetLoginParams{
			ID:                   t.ID,
			LoginClaude:          &next.claude,
			LoginKimi:            &next.kimi,
			LoginAgy:             &next.agy,
			LoginCheckedAt:       &checkedAt,
			CredentialVolume:     vol,
			LoginReadAt:          next.readAt,
			LoginUnansweredSince: next.unansweredSince,
		})
		return uerr
	})
	if err != nil {
		return
	}
	if changed {
		s.events.LoginChanged(ctx, updated)
		if targetSignedIn(updated) {
			s.RequestPass()
		}
	}
}

// LoginUnansweredGrace is how long the last answered login stands while the
// probes get no answer (qits-4834). The runner asks again a minute after one
// with no answer, so a slow docker costs no workspace slot; a login nobody
// could read for longer than this reads UNKNOWN.
const LoginUnansweredGrace = 15 * time.Minute

type loginOutcome struct {
	claude, kimi    string
	agy             string
	readAt          *time.Time
	unansweredSince *time.Time
	held            bool
}

// heldLogin is what a probe of claude, kimi and agy at checkedAt makes of t's
// login. An answer (PRESENT or ABSENT) counts at once and is the new read. An
// UNKNOWN says nothing about the login: the last answer stands, kimi's and
// agy's too, until the first probe with no answer is LoginUnansweredGrace old.
func heldLogin(t store.Target, claude, kimi, agy string, checkedAt time.Time) loginOutcome {
	if agy == "" {
		agy = "UNKNOWN"
	}
	if claude != "UNKNOWN" {
		at := checkedAt
		return loginOutcome{claude: claude, kimi: kimi, agy: agy, readAt: &at}
	}
	last := strOrEmpty(t.LoginClaude)
	if last != "PRESENT" && last != "ABSENT" {
		return loginOutcome{claude: claude, kimi: kimi, agy: agy, readAt: t.LoginReadAt, unansweredSince: t.LoginUnansweredSince}
	}
	since := checkedAt
	if t.LoginUnansweredSince != nil {
		since = *t.LoginUnansweredSince
	}
	if checkedAt.Sub(since) >= LoginUnansweredGrace {
		return loginOutcome{claude: claude, kimi: kimi, agy: agy, readAt: t.LoginReadAt, unansweredSince: &since}
	}
	if kimi == "UNKNOWN" && t.LoginKimi != nil {
		kimi = *t.LoginKimi
	}
	if agy == "UNKNOWN" && t.LoginAgy != nil {
		agy = *t.LoginAgy
	}
	return loginOutcome{claude: last, kimi: kimi, agy: agy, readAt: t.LoginReadAt, unansweredSince: &since, held: true}
}

func (s *Service) OnHealthChecked(ctx context.Context, targetID string, rep protocol.HealthReport) {
	now := time.Now().UTC()
	raw, _ := json.Marshal(rep)
	okVal := rep.OK
	updated, err := s.q.UpdateTargetHealth(ctx, store.UpdateTargetHealthParams{
		ID:                targetID,
		LastHealthCheckAt: &now,
		LastHealthCheckOk: &okVal,
		Health:            raw,
	})
	if err != nil {
		return
	}
	if rep.OK && targetQuarantined(updated) {
		_, _ = s.GreenlightTarget(ctx, targetID, "health-check")
	} else if !rep.OK && !targetQuarantined(updated) {
		reason := "health check failed"
		if rep.Detail != nil && *rep.Detail != "" {
			reason = *rep.Detail
		}
		if qt, began, qerr := s.quarantineFor(ctx, targetID, reason); qerr == nil && began {
			s.notifyQuarantined(ctx, qt)
		}
	}
}

func (s *Service) OnExecExited(ctx context.Context, targetID string, exited protocol.ExecExited) {
	row, err := s.q.GetLeaseExec(ctx, exited.Report.ExecID)
	if err != nil || row.State != "RUNNING" {
		return
	}
	now := time.Now().UTC()
	updated, err := s.q.UpdateLeaseExec(ctx, store.UpdateLeaseExecParams{
		ID:        row.ID,
		State:     exited.Report.State,
		ExitCode:  intPtrToInt32Ptr(exited.Report.ExitCode),
		OomKilled: exited.Report.OomKilled,
		Detail:    exited.Report.Detail,
		StartedAt: row.StartedAt,
		EndedAt:   &now,
	})
	if err != nil {
		return
	}
	if lease, lerr := s.q.GetLease(ctx, exited.LeaseID); lerr == nil {
		s.events.ExecChanged(ctx, lease, updated)
	}
}

func (s *Service) OnDisconnected(ctx context.Context, targetID string) {
	s.RequestPass()
}

// --- Inventory state transition helpers (matching Leases.java) ---

// pullDetail says whether d is a runner's word that a lease waits for its image:
// "pulling <image> since <instant>".
func pullDetail(d *string) bool { return d != nil && strings.HasPrefix(*d, "pulling ") }

func transitionLease(l *store.Lease, rep *protocol.LeaseReport, now time.Time) bool {
	if rep == nil {
		if l.State == apigen.ListLeasesStateEnding.String() {
			l.State = apigen.ListLeasesStateEnded.String()
			l.EndedAt = &now
			return true
		}
		return false
	}
	said := strings.ToUpper(strings.TrimSpace(rep.State))
	switch l.State {
	case apigen.ListLeasesStateEnding.String():
		if said == "ENDED" {
			l.State = apigen.ListLeasesStateEnded.String()
			l.EndedAt = &now
			return true
		}
		return false
	case apigen.ListLeasesStateGranted.String(), apigen.ListLeasesStateRunning.String():
		switch said {
		case "RUNNING":
			if l.State == apigen.ListLeasesStateRunning.String() {
				if !pullDetail(l.Detail) {
					return false
				}
				l.Detail = nil
				return true
			}
			l.State = apigen.ListLeasesStateRunning.String()
			l.StartedAt = &now
			l.Detail = nil
			return true
		case "STARTING":
			if l.State != apigen.ListLeasesStateGranted.String() {
				// qits-4735: a RUNNING lease whose container is made again stays RUNNING, and says
				// that its image is pulled. Another reason it has, a growth that waits, stays.
				if !pullDetail(rep.Detail) || l.Detail != nil && !pullDetail(l.Detail) || strOrEmpty(l.Detail) == *rep.Detail {
					return false
				}
				d := *rep.Detail
				l.Detail = &d
				return true
			}
			var det *string
			if rep.Detail != nil && strings.TrimSpace(*rep.Detail) != "" {
				d := *rep.Detail
				det = &d
			}
			if strOrEmpty(l.Detail) == strOrEmpty(det) && (l.Detail == nil) == (det == nil) {
				return false
			}
			l.Detail = det
			return true
		case "EXITED":
			l.State = apigen.ListLeasesStateExited.String()
			l.ExitCode = intPtrToInt32Ptr(rep.ExitCode)
			l.Detail = rep.Detail
			if rep.Digest != nil && strings.TrimSpace(*rep.Digest) != "" {
				l.Digest = rep.Digest
			}
			l.EndedAt = &now
			return true
		case "FAILED":
			l.State = apigen.ListLeasesStateFailed.String()
			l.ExitCode = intPtrToInt32Ptr(rep.ExitCode)
			if rep.Detail != nil {
				l.Detail = rep.Detail
			} else {
				d := "the runner could not start it"
				l.Detail = &d
			}
			l.EndedAt = &now
			return true
		case "ENDED":
			l.State = apigen.ListLeasesStateExited.String()
			l.ExitCode = intPtrToInt32Ptr(rep.ExitCode)
			if rep.Detail != nil {
				l.Detail = rep.Detail
			} else {
				d := "the runner removed its container"
				l.Detail = &d
			}
			l.EndedAt = &now
			return true
		}
	}
	return false
}

func applyLeaseMemory(l *store.Lease, rep *protocol.LeaseReport) bool {
	if rep == nil {
		return false
	}
	before := int64(0)
	if l.OomKills != nil {
		before = *l.OomKills
	}
	l.OomKills = highestInt64(l.OomKills, rep.OomKills)
	if rep.OomKilled != nil && *rep.OomKilled {
		one := int64(1)
		l.OomKills = highestInt64(l.OomKills, &one)
	}
	l.OomEvents = highestInt64(l.OomEvents, rep.OomEvents)
	l.MemoryPeakBytes = highestInt64(l.MemoryPeakBytes, rep.MemoryPeakBytes)
	if rep.OomKilled != nil {
		l.OomKilled = rep.OomKilled
	}
	return l.OomKills != nil && *l.OomKills > before
}

func applyLeaseResolvers(l *store.Lease, rep *protocol.LeaseReport) {
	if rep == nil {
		return
	}
	if rep.HasResolvers {
		raw, _ := json.Marshal(rep.Resolvers)
		l.Resolvers = raw
	}
	if rep.ResolversStale != nil {
		l.ResolversStale = *rep.ResolversStale
	}
}

func applyLeaseMemoryLimit(l *store.Lease, rep *protocol.LeaseReport) {
	if rep != nil && rep.MemoryLimitBytes != nil {
		l.MemoryLimitBytes = rep.MemoryLimitBytes
		// qits-3983: the generation the limit was applied for; nil from a runner that reports none.
		l.MemoryLimitGeneration = rep.MemoryLimitGeneration
		return
	}
	// qits-4348: STARTING without a limit is a lease with no container on the node, so nothing holds
	// the limit an earlier container had.
	if rep != nil && strings.EqualFold(strings.TrimSpace(rep.State), "STARTING") {
		l.MemoryLimitBytes, l.MemoryLimitGeneration = nil, nil
	}
}

func highestInt64(a, b *int64) *int64 {
	if b == nil {
		return a
	}
	if a == nil || *b > *a {
		v := *b
		return &v
	}
	return a
}

func int64PtrEq(a, b *int64) bool {
	if a == nil && b == nil {
		return true
	}
	if a == nil || b == nil {
		return false
	}
	return *a == *b
}

// --- Background Sweeps ---

// EstateTick runs an allocation pass, re-pushes estates to every connected target, and re-sends
// the Ack to a runner whose login-probe image moved (qits-4307).
func (s *Service) EstateTick(ctx context.Context) {
	if _, err := s.Pass(ctx); err != nil {
		s.log.Warn("estate tick allocation pass failed", "error", err)
	}
	for _, tid := range s.registry.ConnectedTargetIDs() {
		s.PushEstate(ctx, tid)
	}
	s.RefreshProbeImages(ctx)
}

// EndingDeadlineTick enforces ENDING nudge/deadline, GRANTED requeue/deadline, and
// absent-target abandonment (using DB-persisted target.dropped_at via Registry.AbsentSince!).
func (s *Service) EndingDeadlineTick(ctx context.Context, now time.Time) {
	// 1. ENDING leases: nudge after EndingNudgeAfter, force ENDED after EndingDeadline.
	if endingRows, err := s.q.ListEndingLeases(ctx); err == nil {
		for _, l := range endingRows {
			since := now
			if l.EndingSince != nil {
				since = *l.EndingSince
			}
			if now.Sub(since) >= s.cfg.Targets.EndingDeadline {
				det := fmt.Sprintf("ending deadline (%s) expired without runner confirmation", s.cfg.Targets.EndingDeadline)
				if ended, _, eerr := s.endOneLease(ctx, l.ID, true, &det); eerr == nil && ended.State == apigen.ListLeasesStateEnded.String() {
					s.log.Warn("forced ENDING lease past deadline", "leaseId", l.ID)
				}
			} else if l.EndingNudgedAt == nil && now.Sub(since) >= s.cfg.Targets.EndingNudgeAfter {
				if s.markEndingNudged(ctx, l.ID, now) && l.TargetID != nil {
					s.PushEstate(ctx, *l.TargetID)
				}
			}
		}
	}

	// 2. GRANTED leases without workKey: requeue when target is absent past reconnect grace.
	if grantedRows, err := s.q.ListGrantedWithoutWorkKey(ctx); err == nil {
		for _, l := range grantedRows {
			if l.TargetID != nil && !s.registry.Present(ctx, *l.TargetID, now) {
				s.requeueGranted(ctx, l, "target disconnected past reconnect grace")
			}
		}
	}

	// 3. GRANTED unreported leases past GrantedDeadline (qits-3565).
	if unreported, err := s.q.ListGrantedUnreported(ctx); err == nil {
		for _, l := range unreported {
			if l.GrantedAt == nil || l.TargetID == nil || now.Sub(*l.GrantedAt) < s.cfg.Targets.GrantedDeadline {
				continue
			}
			if !s.registry.Connected(*l.TargetID) {
				continue
			}
			det := fmt.Sprintf("target runner did not start lease within %s", s.cfg.Targets.GrantedDeadline)
			s.settleUnstarted(ctx, l, now, det)
		}
	}

	// 4. Absent targets past AbsentDeadline: abandon RUNNING RELEASE/IMAGE_BUILD, GRANTED with workKey, ENDING.
	if onTargets, err := s.q.ListOnTargetsForAbsentDeadline(ctx); err == nil {
		for _, l := range onTargets {
			if l.TargetID == nil {
				continue
			}
			absent := s.registry.AbsentSince(ctx, *l.TargetID)
			if absent == nil || now.Sub(*absent) < s.cfg.Targets.AbsentDeadline {
				continue
			}
			det := fmt.Sprintf("target absent since %s (past %s deadline)", absent.UTC().Format(time.RFC3339), s.cfg.Targets.AbsentDeadline)
			s.abandonLease(ctx, l, now, det)
		}
	}
}

// markEndingNudged stamps an ENDING lease not nudged yet as nudged at now, and answers whether it
// did. (MarkLeaseEndingNudged compares the previous stamp with a non-null parameter, so a lease
// never nudged, whose stamp is NULL, never matched it and was never nudged.)
func (s *Service) markEndingNudged(ctx context.Context, id string, now time.Time) bool {
	marked := false
	err := s.withTx(ctx, func(q *store.Queries) error {
		l, err := q.GetLeaseForUpdate(ctx, id)
		if err != nil || l.State != apigen.ListLeasesStateEnding.String() || l.EndingNudgedAt != nil {
			return err
		}
		l.EndingNudgedAt = &now
		if _, uerr := q.UpdateLease(ctx, leaseToUpdateParams(l)); uerr != nil {
			return uerr
		}
		marked = true
		return nil
	})
	return err == nil && marked
}

func (s *Service) requeueGranted(ctx context.Context, granted store.Lease, detail string) {
	var queued *store.Lease
	oldTarget := strOrEmpty(granted.TargetID)
	_ = s.withTx(ctx, func(q *store.Queries) error {
		l, err := q.GetLeaseForUpdate(ctx, granted.ID)
		if err != nil || l.State != apigen.ListLeasesStateGranted.String() || l.WorkKey != nil {
			return nil
		}
		queueAgain(&l, detail)
		if upd, uerr := q.UpdateLease(ctx, leaseToUpdateParams(l)); uerr == nil {
			queued = &upd
		}
		return nil
	})
	if queued != nil {
		s.events.LeaseChanged(ctx, *queued, nil)
		if oldTarget != "" {
			s.PushEstate(ctx, oldTarget)
		}
		s.RequestPass()
	}
}

func queueAgain(l *store.Lease, detail string) {
	l.State = apigen.ListLeasesStateQueued.String()
	l.TargetID = nil
	// qits-4348: the limit was that target's container's.
	l.MemoryLimitBytes, l.MemoryLimitGeneration = nil, nil
	l.GrantedAt = nil
	l.Detail = &detail
}

// settleUnstarted queues again or fails a lease its connected runner did not start, and quarantines
// the target in the same transaction (qits-5032): an allocation pass in between could grant the
// lease back to it, and a lease that has started meanwhile must not quarantine it.
func (s *Service) settleUnstarted(ctx context.Context, granted store.Lease, now time.Time, detail string) {
	var settled *store.Lease
	var target store.Target
	var began bool
	err := s.withTx(ctx, func(q *store.Queries) error {
		l, err := q.GetLeaseForUpdate(ctx, granted.ID)
		if err != nil || l.State != apigen.ListLeasesStateGranted.String() || l.Detail != nil || strOrEmpty(l.TargetID) != *granted.TargetID {
			return err
		}
		if l.WorkKey == nil {
			l.AvoidTargetID = l.TargetID
			queueAgain(&l, detail)
		} else {
			l.State = apigen.ListLeasesStateFailed.String()
			l.EndedAt = &now
			l.Detail = &detail
		}
		if l, err = q.UpdateLease(ctx, leaseToUpdateParams(l)); err != nil {
			return err
		}
		settled = &l
		target, began, err = quarantineInTx(ctx, q, *granted.TargetID, detail, &unstartedLeaseInfo{
			LeaseID:   granted.ID,
			GrantedAt: granted.GrantedAt,
			SettledAt: now,
		})
		return err
	})
	if err != nil {
		s.log.Warn("could not settle a lease its runner did not start", "leaseId", granted.ID, "error", err)
		return
	}
	if settled == nil {
		return
	}
	s.publishLeaseChanged(ctx, *settled)
	s.PushEstate(ctx, target.ID)
	if began {
		s.notifyQuarantined(ctx, target)
	}
	s.RequestPass()
}

func (s *Service) abandonLease(ctx context.Context, targetLease store.Lease, now time.Time, detail string) {
	var settled *store.Lease
	_ = s.withTx(ctx, func(q *store.Queries) error {
		l, err := q.GetLeaseForUpdate(ctx, targetLease.ID)
		if err != nil || strOrEmpty(l.TargetID) != strOrEmpty(targetLease.TargetID) {
			return nil
		}
		switch l.State {
		case apigen.ListLeasesStateRunning.String():
			if (l.SlotType != apigen.SlotTypeRelease.String() && l.SlotType != apigen.SlotTypeImageBuild.String()) || isPreparer(l) {
				return nil
			}
			l.State = apigen.ListLeasesStateFailed.String()
		case apigen.ListLeasesStateGranted.String():
			if l.WorkKey == nil {
				return nil
			}
			l.State = apigen.ListLeasesStateFailed.String()
		case apigen.ListLeasesStateEnding.String():
			l.State = apigen.ListLeasesStateEnded.String()
		default:
			return nil
		}
		l.EndedAt = &now
		l.Detail = &detail
		if upd, uerr := q.UpdateLease(ctx, leaseToUpdateParams(l)); uerr == nil {
			settled = &upd
		}
		return nil
	})
	if settled != nil {
		s.publishLeaseChanged(ctx, *settled)
		if settled.TargetID != nil {
			s.PushEstate(ctx, *settled.TargetID)
		}
		s.RequestPass()
	}
}

// RetentionTick deletes expired ENDED leases and ended lease_execs in bounded batches.
func (s *Service) RetentionTick(ctx context.Context, now time.Time) {
	_, _ = s.q.DeleteEndedLeasesBatch(ctx, store.DeleteEndedLeasesBatchParams{
		AgentCutoff: now.Add(-s.cfg.Targets.AgentLeaseRetention),
		Cutoff:      now.Add(-s.cfg.Targets.LeaseRetention),
		Batch:       int32(maxInt(1, s.cfg.Targets.LeaseRetentionBatch)),
	})

	execCutoff := now.Add(-s.cfg.Targets.LeaseExecRetention)
	if idsBatch, err := s.q.ListEndedLeaseExecIDsBatch(ctx, store.ListEndedLeaseExecIDsBatchParams{
		EndedAt: &execCutoff,
		Limit:   int32(maxInt(1, s.cfg.Targets.LeaseExecBatch)),
		Column2: int64(maxInt(0, s.cfg.Targets.LeaseExecKeepPerLease)),
	}); err == nil && len(idsBatch) > 0 {
		_, _ = s.q.DeleteLeaseExecsByIDs(ctx, idsBatch)
	}
}

// HealthTick runs periodic health checks against all connected targets.
func (s *Service) HealthTick(ctx context.Context) {
	for _, tid := range s.registry.ConnectedTargetIDs() {
		_, _ = s.TriggerHealthCheck(ctx, tid)
	}
}

// CommissionReconcileTick reaps orphaned IdP clients and registration tokens no longer referenced by any target row.
func (s *Service) CommissionReconcileTick(ctx context.Context) {
	if !s.commissioner.Enabled() {
		return
	}
	rows, err := s.q.ListTargets(ctx)
	if err != nil {
		return
	}
	knownClients := map[string]bool{}
	knownTokens := map[string]bool{}
	for _, t := range rows {
		if t.ClientID != nil {
			knownClients[*t.ClientID] = true
		}
		if t.NodeMirrorClientID != nil {
			knownClients[*t.NodeMirrorClientID] = true
		}
		if t.RegistrationTokenID != nil {
			knownTokens[*t.RegistrationTokenID] = true
		}
	}
	for _, kind := range []string{peers.RunnerKind, peers.NodeMirrorKind} {
		if clients, ok := s.commissioner.LiveClients(ctx, kind); ok {
			for _, c := range clients {
				if !knownClients[c.ClientID] && !(kind == peers.NodeMirrorKind && s.commissioner.CommissioningNodeMirror(c.ContextID)) {
					s.commissioner.DecommissionClient(ctx, c.ClientID)
				}
			}
		}
	}
	if tokens, ok := s.commissioner.LiveTokens(ctx); ok {
		cutoff := time.Now().UTC().Add(-2 * time.Minute)
		for _, tok := range tokens {
			if tok.ContextKind == peers.RegistrationKind && !knownTokens[tok.TokenID] {
				if tok.CreatedAt == nil || tok.CreatedAt.Before(cutoff) {
					s.commissioner.DeleteToken(ctx, tok.TokenID)
				}
			}
		}
	}
}
