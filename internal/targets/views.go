package targets

import (
	"context"
	"encoding/json"
	"strings"
	"time"

	"qits.wohlben.eu/qits-system-goservice/internal/apigen"
	"qits.wohlben.eu/qits-system-goservice/internal/runner"
	"qits.wohlben.eu/qits-system-goservice/internal/store"
)

// Wire view structs matching TargetViews.java and TargetUsageViews.java verbatim.

// The shapes of the API, as docs/openapi.yml has them.
type (
	SlotCounts                    = apigen.SlotCounts
	TargetHarnessLoginView        = apigen.TargetHarnessLogin
	TargetLoginView               = apigen.TargetLogin
	TargetMemoryView              = apigen.TargetMemory
	TargetSlotsView               = apigen.TargetSlots
	TargetMirrorResetView         = apigen.TargetMirrorReset
	TargetReleaseMemoryView       = apigen.TargetReleaseMemory
	TargetUnstartedLeaseView      = apigen.TargetUnstartedLease
	TargetView                    = apigen.Target
	TargetMaintenanceView         = apigen.TargetMaintenance
	TargetMaintenanceWindowView   = apigen.TargetMaintenanceWindow
	TargetMaintenanceScheduleView = apigen.TargetMaintenanceSchedule
	TargetRegistrationView        = apigen.TargetRegistration
	TargetRegisteredView          = apigen.TargetRegistered
	HealthCheckRequestedView      = apigen.TargetHealthCheckRequested
	RegistrationCheckView         = apigen.TargetRegistrationCheck
	LeaseView                     = apigen.Lease
	LeaseExecView                 = apigen.LeaseExec
	LeaseExecLogPageView          = apigen.LeaseExecLogPage
	ReleasePreparerView           = apigen.ReleasePreparer
	WorkVolumeView                = apigen.WorkVolume
	WarmImageView                 = apigen.WarmImage
	CapacityView                  = apigen.TargetCapacity
	TargetCapacityView            = apigen.TargetCapacityEntry
	TargetAuditView               = apigen.TargetAuditRow
	TargetsUsageView              = apigen.TargetsUsage
	TargetUsageView               = apigen.TargetUsage
	TargetUsageCPUView            = apigen.TargetUsageCpu
	TargetUsageBytesView          = apigen.TargetUsageBytes
	TargetUsageLeasesView         = apigen.TargetUsageLeases
	LeaseLogPageView              = apigen.LeaseLogPage
)

func slotCountsOf(m map[SlotType]int) SlotCounts {
	ws, dk := int32(m[apigen.SlotTypeWorkspace.String()]), int32(m[PoolDesk])
	return SlotCounts{Workspace: &ws, Desk: &dk}
}

func slotCountsNullable(m map[SlotType]*int) SlotCounts {
	return SlotCounts{
		Workspace: int32Ptr(m[apigen.SlotTypeWorkspace.String()]),
		Desk:      int32Ptr(m[PoolDesk]),
	}
}

// MaintenanceToView is status as a read shows it.
func MaintenanceToView(status MaintenanceStatus) TargetMaintenanceView {
	return TargetMaintenanceView{
		Active:     status.Active,
		Kind:       enumOrNil(status.Kind),
		Reason:     strOrNil(status.Reason),
		StartedAt:  utcPtr(status.StartedAt),
		Until:      utcPtr(status.Until),
		StartedBy:  strOrNil(status.StartedBy),
		Leases:     enumPtr(apigen.ParseTargetMaintenanceLeases, strOrNil(status.Leases)),
		ScheduleID: strOrNil(status.ScheduleID),
	}
}

// MaintenanceWindowToView is t's ad hoc window as a read shows it; nil when it holds none or its
// end has passed at now.
func MaintenanceWindowToView(t store.Target, now time.Time) *TargetMaintenanceWindowView {
	adHoc := AdHocOf(t)
	if adHoc == nil || adHoc.OverAt(now) {
		return nil
	}
	return &TargetMaintenanceWindowView{
		StartsAt: adHoc.StartsAt.UTC(),
		Until:    utcPtr(adHoc.Until),
		Reason:   strOrNil(adHoc.Reason),
		Leases:   enum(apigen.ParseTargetMaintenanceWindowLeases, adHoc.Leases),
		SetBy:    strOrNil(adHoc.SetBy),
		SetAt:    utcPtr(adHoc.SetAt),
		Active:   adHoc.ActiveAt(now),
	}
}

// MaintenanceScheduleToView is row as a read shows it, its next start after now.
func MaintenanceScheduleToView(row store.TargetMaintenanceSchedule, now time.Time) TargetMaintenanceScheduleView {
	var next *time.Time
	if w := RecurringOf(row); w != nil {
		next = utcPtr(w.NextStartAfter(now))
	}
	return TargetMaintenanceScheduleView{
		ID:           row.ID,
		Days:         ParseMaintenanceDays(row.Days).Names(),
		Start:        TimeOfDayOf(row.StartTime).String(),
		End:          TimeOfDayOf(row.EndTime).String(),
		Zone:         row.Zone,
		Reason:       row.Reason,
		CreatedBy:    row.CreatedBy,
		CreatedAt:    row.CreatedAt.UTC(),
		NextStartsAt: next,
	}
}

// --- View mappers ---

// enum is the value of the document's enum that a stored or a counted text names. The database's
// constraints let no other in; one that came all the same is no value, and an answer with it is a
// 500, not a word the document lacks.
func enum[E any](parse func(string) (E, error), text string) E {
	e, _ := parse(text)
	return e
}

func enumPtr[E any](parse func(string) (E, error), text *string) *E {
	if text == nil {
		return nil
	}
	e := enum(parse, *text)
	return &e
}

// enumOrNil is e, nil for no value.
func enumOrNil[E interface{ IsZero() bool }](e E) *E {
	if e.IsZero() {
		return nil
	}
	return &e
}

// rawJSON is v where the document has any JSON.
func rawJSON(v any) json.RawMessage {
	raw, err := json.Marshal(v)
	if err != nil { // v was read from JSON
		return nil
	}
	return raw
}

// rawObject is m, left out when it is empty.
func rawObject(m map[string]any) json.RawMessage {
	if len(m) == 0 {
		return nil
	}
	return rawJSON(m)
}

func trueOrNil(b bool) *bool {
	if !b {
		return nil
	}
	return &b
}

func int32Ptr(n *int) *int32 {
	if n == nil {
		return nil
	}
	v := int32(*n)
	return &v
}

func runnerPinView(p runner.Pin) apigen.TargetRunnerPin {
	return apigen.TargetRunnerPin{Version: p.Version, Image: p.Image, Source: enum(apigen.ParseTargetRunnerPinSource, p.Source)}
}

func mirrorPinView(p runner.Pin) apigen.TargetNodeMirrorPin {
	return apigen.TargetNodeMirrorPin{Version: p.Version, Image: p.Image, Source: enum(apigen.ParseTargetNodeMirrorPinSource, p.Source)}
}

// LeaseToView never shows an ADHOC lease's spec, not even redacted, and never its claimant
// (qits-4754): only the holder's claim answers the spec.
func LeaseToView(l store.Lease) LeaseView {
	spec := RedactSpec(l.Spec)
	if isAdhoc(l) {
		spec = nil
	}
	var adopt any
	if len(l.Adopt) > 0 {
		_ = json.Unmarshal(l.Adopt, &adopt)
	}
	var imageBuild any
	if len(l.ImageBuild) > 0 {
		_ = json.Unmarshal(l.ImageBuild, &imageBuild)
	}
	resolvers := []string{}
	if len(l.Resolvers) > 0 {
		_ = json.Unmarshal(l.Resolvers, &resolvers)
	}
	return LeaseView{
		ID:                     l.ID,
		SlotType:               enum(apigen.ParseSlotType, l.SlotType),
		Reserved:               trueOrNil(l.Reserved),
		OwnerApp:               l.OwnerApp,
		OwnerRef:               l.OwnerRef,
		ProjectID:              l.ProjectID,
		WorkKey:                l.WorkKey,
		PinTargetID:            l.PinTargetID,
		TargetID:               l.TargetID,
		Priority:               l.Priority,
		State:                  l.State,
		Spec:                   rawJSON(spec),
		SpecHash:               l.SpecHash,
		Adopt:                  rawJSON(adopt),
		ExitCode:               l.ExitCode,
		Detail:                 l.Detail,
		RequestedAt:            l.RequestedAt,
		GrantedAt:              l.GrantedAt,
		StartedAt:              l.StartedAt,
		EndedAt:                l.EndedAt,
		OomKills:               l.OomKills,
		OomScope:               enumPtr(apigen.ParseLeaseOomScope, OomScope(l)),
		MemoryPeakBytes:        l.MemoryPeakBytes,
		OomKilled:              l.OomKilled,
		Resolvers:              resolvers,
		ResolversStale:         l.ResolversStale,
		Generation:             l.Generation,
		ReleaseMemory:          l.ReleaseMemory,
		ReleaseMemoryRequested: l.ReleaseMemoryRequested,
		MemoryLimitBytes:       AppliedMemoryLimitBytes(l),
		Role:                   enumPtr(apigen.ParseLeaseRole, l.Role),
		Repository:             l.Repository,
		ImageBuild:             rawJSON(imageBuild),
		Digest:                 l.Digest,
		Holder:                 l.Holder,
		Host:                   l.Host,
		ProjectSlug:            nil, PinTargetName: nil, AvoidTargetName: nil, TargetName: nil,
	}
}

// AppliedMemoryLimitBytes is the container memory limit l's runner reported, answered only while it
// is known to be the limit l asks for now (qits-3983). The runner applies a new limit seconds after
// the estate asks for it, and a resize that shrinks and grows back to the same size would otherwise
// read as applied on the strength of the report made before the shrink. A report that names the
// memory generation it was applied for counts only for the current one: for an earlier generation
// the limit is unknown (nil). A report without a generation, from an older runner, is answered as
// it was reported.
func AppliedMemoryLimitBytes(l store.Lease) *int64 {
	if l.MemoryLimitGeneration != nil && *l.MemoryLimitGeneration != l.MemoryGeneration {
		return nil
	}
	return l.MemoryLimitBytes
}

func LeaseExecToView(e store.LeaseExec) LeaseExecView {
	argv := []string{}
	if len(e.Argv) > 0 {
		_ = json.Unmarshal(e.Argv, &argv)
	}
	envKeys := []string{}
	if len(e.EnvKeys) > 0 {
		_ = json.Unmarshal(e.EnvKeys, &envKeys)
	}
	return LeaseExecView{
		ID:        e.ID,
		LeaseID:   e.LeaseID,
		WorkKey:   e.WorkKey,
		Argv:      argv,
		EnvKeys:   envKeys,
		Workdir:   e.Workdir,
		Key:       e.StartKey,
		State:     enum(apigen.ParseLeaseExecState, e.State),
		ExitCode:  e.ExitCode,
		OomKilled: e.OomKilled,
		Detail:    e.Detail,
		CreatedAt: e.CreatedAt,
		StartedAt: e.StartedAt,
		EndedAt:   e.EndedAt,
	}
}

func WorkVolumeToView(v store.WorkVolume) WorkVolumeView {
	return WorkVolumeView{
		OwnerApp:         v.OwnerApp,
		WorkKey:          v.WorkKey,
		TargetID:         v.TargetID,
		VolumeName:       v.VolumeName,
		PurgeRequestedAt: v.PurgeRequestedAt,
		LostAt:           v.LostAt,
		LostDetail:       v.LostDetail,
		TargetName:       nil,
	}
}

func WarmImageToView(w store.WarmImage) WarmImageView {
	return WarmImageView{
		SlotType:    enum(apigen.ParseSlotType, w.SlotType),
		PackageName: w.PackageName,
		Version:     w.Version,
		Image:       w.Image,
		UpdatedAt:   w.UpdatedAt,
	}
}

func AuditToView(a store.TargetAudit) TargetAuditView {
	var args any
	if len(a.Args) > 0 {
		_ = json.Unmarshal(a.Args, &args)
	}
	return TargetAuditView{
		ID:         a.ID,
		At:         a.At,
		Actor:      a.Actor,
		Roles:      a.Roles,
		LeaseID:    a.LeaseID,
		Operation:  a.Operation,
		Resource:   a.Resource,
		Args:       rawJSON(args),
		Outcome:    a.Outcome,
		Detail:     a.Detail,
		TargetName: nil,
	}
}

func slotsSource(t store.Target) string {
	if t.SlotsSetting != nil {
		if t.SlotsByMemory != nil && *t.SlotsByMemory < *t.SlotsSetting {
			return "MEMORY"
		}
		return "SETTING"
	}
	if t.SlotsByMemory != nil {
		return "MEMORY"
	}
	return "REPORTED"
}

func capabilityText(caps []byte, key string) *string {
	if len(caps) == 0 {
		return nil
	}
	var m map[string]any
	if err := json.Unmarshal(caps, &m); err != nil {
		return nil
	}
	if s, ok := m[key].(string); ok && s != "" {
		return &s
	}
	return nil
}

func targetReservations(t store.Target) map[SlotType]int {
	return map[SlotType]int{
		apigen.SlotTypeWorkspace.String(): int(t.ReservedWorkspace),
		PoolDesk:                          int(t.ReservedDesk),
	}
}

func targetMaximums(t store.Target) map[SlotType]*int {
	m := map[SlotType]*int{}
	if t.MaxWorkspace != nil {
		v := int(*t.MaxWorkspace)
		m[apigen.SlotTypeWorkspace.String()] = &v
	}
	if t.MaxDesk != nil {
		v := int(*t.MaxDesk)
		m[PoolDesk] = &v
	}
	return m
}

func targetReleaseMemoryBytes(t store.Target) int64 {
	if t.MaxReleaseMemory == nil || *t.MaxReleaseMemory <= 0 {
		return 0
	}
	return int64(*t.MaxReleaseMemory) * MBBytes
}

func targetSignedIn(t store.Target) bool {
	return strOrEmpty(t.LoginClaude) == "PRESENT" || strOrEmpty(t.LoginKimi) == "PRESENT" ||
		strOrEmpty(t.LoginAgy) == "PRESENT"
}

func targetRegistered(t store.Target) bool {
	return t.ClientID != nil && *t.ClientID != ""
}

func targetQuarantined(t store.Target) bool {
	return t.QuarantinedAt != nil
}

func targetReservationsSum(t store.Target) int {
	return int(t.ReservedWorkspace + t.ReservedDesk)
}

func loginOrUnknown(v *string) *string {
	if v != nil && strings.TrimSpace(*v) != "" {
		return v
	}
	u := "UNKNOWN"
	return &u
}

// TargetToView builds the full TargetView for t.
func (s *Service) TargetToView(ctx context.Context, t store.Target, used map[SlotType]int, relMem *TargetReleaseMemoryView) TargetView {
	// qits-3705: asked of the windows at the time of the read, so a window is never stale here.
	now := time.Now().UTC()
	scheduleRows, err := s.q.ListMaintenanceSchedulesByTarget(ctx, t.ID)
	if err != nil {
		s.log.Warn("could not read a target's maintenance schedules", "targetId", t.ID, "error", err)
		scheduleRows = nil
	}
	schedules := make([]TargetMaintenanceScheduleView, 0, len(scheduleRows))
	for _, row := range scheduleRows {
		schedules = append(schedules, MaintenanceScheduleToView(row, now))
	}

	connState, upTo, _ := s.registry.ConnectionStateOf(t.ID)
	var connectedSince *time.Time
	var upFrom *string
	var upSince *time.Time
	if sess := s.registry.AnyGreeted(t.ID); sess != nil {
		ts := sess.ConnectedAt
		connectedSince = &ts
		if connState == apigen.TargetConnectionStateUpgrading {
			if sess.RunnerVersion != "" {
				v := sess.RunnerVersion
				upFrom = &v
			}
			if !sess.DrainingAt.IsZero() {
				us := sess.DrainingAt
				upSince = &us
			}
		}
	}

	reserveBytes := s.nodeMemoryReserveBytes(t)
	reserveSource := "GLOBAL"
	if t.NodeMemoryReserveBytes != nil {
		reserveSource = "TARGET"
	}

	var claudeCmd, kimiCmd, agyCmd *string
	if t.LoginCheckedAt != nil && connState != apigen.TargetConnectionStateDisconnected && s.registry.LoginSeen(t.ID) {
		vol := strOrEmpty(t.CredentialVolume)
		if img := s.probeImage(); img != "" {
			c := runner.LoginCommand(vol, img, "claude")
			k := runner.LoginCommand(vol, img, "kimi")
			a := runner.LoginCommand(vol, img, "agy")
			claudeCmd = &c
			kimiCmd = &k
			agyCmd = &a
		}
	}

	var unstarted *TargetUnstartedLeaseView
	if t.UnstartedLeaseID != nil {
		unstarted = &TargetUnstartedLeaseView{
			LeaseID:   *t.UnstartedLeaseID,
			GrantedAt: t.UnstartedLeaseGrantedAt,
			SettledAt: t.UnstartedLeaseAt,
		}
	}

	return TargetView{
		ID:          t.ID,
		Name:        t.Name,
		Description: t.Description,
		SlotsTotal:  t.SlotsTotal,
		Slots: TargetSlotsView{
			Setting:  t.SlotsSetting,
			ByMemory: t.SlotsByMemory,
			Reported: t.SlotsReported,
			Source:   enum(apigen.ParseTargetSlotsSource, slotsSource(t)),
		},
		Reservations: slotCountsOf(targetReservations(t)),
		Maximums:     slotCountsNullable(targetMaximums(t)),
		Used:         slotCountsOf(used),
		Login: TargetLoginView{
			Claude:          loginOrUnknown(t.LoginClaude),
			Kimi:            loginOrUnknown(t.LoginKimi),
			Agy:             loginOrUnknown(t.LoginAgy),
			CheckedAt:       t.LoginCheckedAt,
			ReadAt:          t.LoginReadAt,
			UnansweredSince: t.LoginUnansweredSince,
		},
		HarnessLogins: []TargetHarnessLoginView{
			{Harness: "claude", DisplayName: "Claude", State: *loginOrUnknown(t.LoginClaude), LoginCommand: claudeCmd},
			{Harness: "kimi", DisplayName: "Kimi", State: *loginOrUnknown(t.LoginKimi), LoginCommand: kimiCmd},
			{Harness: "agy", DisplayName: "Antigravity", State: *loginOrUnknown(t.LoginAgy), LoginCommand: agyCmd},
		},
		CredentialVolume:  t.CredentialVolume,
		LoginCommand:      claudeCmd,
		KimiLoginCommand:  kimiCmd,
		AgyLoginCommand:   agyCmd,
		Connected:         connState == apigen.TargetConnectionStateConnected,
		ConnectedSince:    connectedSince,
		ConnectionState:   connState,
		UpgradingFrom:     upFrom,
		UpgradingTo:       upTo,
		UpgradingSince:    upSince,
		Quarantined:       targetQuarantined(t),
		QuarantineReason:  t.QuarantineReason,
		QuarantinedAt:     t.QuarantinedAt,
		RunnerVersion:     t.RunnerVersion,
		RunnerImage:       t.RunnerImage,
		RunnerPin:         runnerPinView(s.RunnerPin(t)),
		NodeMirrorImage:   t.NodeMirrorImage,
		NodeMirrorPin:     mirrorPinView(s.MirrorPin(t)),
		Hostname:          capabilityText(t.Capabilities, "hostname"),
		EngineID:          capabilityText(t.Capabilities, "engineId"),
		Capabilities:      rawObject(CapabilitiesOf(t.Capabilities)),
		Registered:        targetRegistered(t),
		RegisteredAt:      t.RegisteredAt,
		LastSeenAt:        t.LastSeenAt,
		LastHealthCheckAt: t.LastHealthCheckAt,
		LastHealthCheckOk: t.LastHealthCheckOk,
		CreatedAt:         t.CreatedAt,
		Memory: TargetMemoryView{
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
			NodeMemoryReserveBytes:   reserveBytes,
			NodeMemoryReserveSource:  enum(apigen.ParseTargetMemoryNodeMemoryReserveSource, reserveSource),
			ReportedAt:               t.MemoryReportedAt,
		},
		GitMirror:       t.GitMirror,
		ArtifactsMirror: t.ArtifactsMirror,
		ImageMirror:     t.ImageMirror,
		MirrorResets: map[string]TargetMirrorResetView{
			"git":       {Generation: t.NodeMirrorGitResetGeneration, RequestedAt: t.NodeMirrorGitResetAt},
			"artifacts": {Generation: t.NodeMirrorArtifactsResetGeneration, RequestedAt: t.NodeMirrorArtifactsResetAt},
			"images":    {Generation: t.NodeMirrorImagesResetGeneration, RequestedAt: t.NodeMirrorImagesResetAt},
		},
		HostCleanup:          enum(apigen.ParseHostCleanup, HostCleanupOf(t)),
		ReleaseMemory:        relMem,
		UnstartedLease:       unstarted,
		Maintenance:          MaintenanceToView(maintenanceStatusOf(t, scheduleRows, now)),
		MaintenanceWindow:    MaintenanceWindowToView(t, now),
		MaintenanceSchedules: schedules,
	}
}
