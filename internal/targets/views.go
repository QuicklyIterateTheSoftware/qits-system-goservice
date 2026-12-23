package targets

import (
	"context"
	"encoding/json"
	"strings"
	"time"

	"qits.wohlben.eu/qits-system-goservice/internal/runner"
	"qits.wohlben.eu/qits-system-goservice/internal/store"
)

// Wire view structs matching TargetViews.java and TargetUsageViews.java verbatim.

type SlotCounts struct {
	Workspace *int `json:"workspace"`
	Desk      *int `json:"desk"`
}

func slotCountsOf(m map[SlotType]int) SlotCounts {
	ws, dk := m[SlotWorkspace], m[SlotDesk]
	return SlotCounts{Workspace: &ws, Desk: &dk}
}

func slotCountsNullable(m map[SlotType]*int) SlotCounts {
	return SlotCounts{
		Workspace: m[SlotWorkspace],
		Desk:      m[SlotDesk],
	}
}

type TargetLoginView struct {
	Claude    *string    `json:"claude"`
	Kimi      *string    `json:"kimi"`
	CheckedAt *time.Time `json:"checkedAt"`
	// ReadAt is when a probe last answered for claude (qits-4834), null when none ever did.
	ReadAt *time.Time `json:"readAt"`
	// UnansweredSince is when the probes stopped answering, null while the last one answered.
	UnansweredSince *time.Time `json:"unansweredSince"`
}

type TargetMemoryView struct {
	NodeOomKills             *int64     `json:"nodeOomKills"`
	KernelOomKills           *int64     `json:"kernelOomKills"`
	MemoryMaxBytes           *int64     `json:"memoryMaxBytes"`
	MemoryTotalBytes         *int64     `json:"memoryTotalBytes"`
	BuilderMemoryBytes       *int64     `json:"builderMemoryBytes"`
	BuilderConcurrentBuilds  *int32     `json:"builderConcurrentBuilds"`
	MemoryAvailableBytes     *int64     `json:"memoryAvailableBytes"`
	SwapTotalBytes           *int64     `json:"swapTotalBytes"`
	SwapFreeBytes            *int64     `json:"swapFreeBytes"`
	MemoryPressureFullAvg300 *float64   `json:"memoryPressureFullAvg300"`
	NodeMemoryReserveBytes   int64      `json:"nodeMemoryReserveBytes"`
	NodeMemoryReserveSource  string     `json:"nodeMemoryReserveSource"`
	ReportedAt               *time.Time `json:"reportedAt"`
}

type TargetSlotsView struct {
	Setting  *int32 `json:"setting"`
	ByMemory *int32 `json:"byMemory"`
	Reported *int32 `json:"reported"`
	Source   string `json:"source"`
}

type TargetMirrorResetView struct {
	Generation  int64      `json:"generation"`
	RequestedAt *time.Time `json:"requestedAt"`
}

type TargetReleaseMemoryView struct {
	Total          int `json:"total"`
	Used           int `json:"used"`
	Free           int `json:"free"`
	RequestsAtOnce int `json:"requestsAtOnce"`
	Provisioned    int `json:"provisioned"`
	RequestsFree   int `json:"requestsFree"`
	// Queued are the release leases that wait for release memory, on any target.
	Queued int `json:"queued"`
}

type TargetUnstartedLeaseView struct {
	LeaseID   string     `json:"leaseId"`
	GrantedAt *time.Time `json:"grantedAt"`
	SettledAt *time.Time `json:"settledAt"`
}

type TargetView struct {
	ID                string                           `json:"id"`
	Name              string                           `json:"name"`
	Description       *string                          `json:"description"`
	SlotsTotal        int32                            `json:"slotsTotal"`
	Slots             TargetSlotsView                  `json:"slots"`
	Reservations      SlotCounts                       `json:"reservations"`
	Maximums          SlotCounts                       `json:"maximums"`
	Used              SlotCounts                       `json:"used"`
	Login             TargetLoginView                  `json:"login"`
	CredentialVolume  *string                          `json:"credentialVolume"`
	LoginCommand      *string                          `json:"loginCommand"`
	KimiLoginCommand  *string                          `json:"kimiLoginCommand"`
	Connected         bool                             `json:"connected"`
	ConnectedSince    *time.Time                       `json:"connectedSince"`
	ConnectionState   string                           `json:"connectionState"`
	UpgradingFrom     *string                          `json:"upgradingFrom"`
	UpgradingTo       *string                          `json:"upgradingTo"`
	UpgradingSince    *time.Time                       `json:"upgradingSince"`
	Quarantined       bool                             `json:"quarantined"`
	QuarantineReason  *string                          `json:"quarantineReason"`
	QuarantinedAt     *time.Time                       `json:"quarantinedAt"`
	RunnerVersion     *string                          `json:"runnerVersion"`
	RunnerImage       *string                          `json:"runnerImage"` // the target's own runner image (qits-4294); nil: it follows the service pin
	RunnerPin         runner.Pin                       `json:"runnerPin"`   // what its runner is held to: RunnerImage's (TARGET) or the service pin (SERVICE)
	Hostname          *string                          `json:"hostname"`
	EngineID          *string                          `json:"engineId"`
	Capabilities      map[string]any                   `json:"capabilities,omitempty"` // the runner's hello's (qits-4171); absent before one
	Registered        bool                             `json:"registered"`
	RegisteredAt      *time.Time                       `json:"registeredAt"`
	LastSeenAt        *time.Time                       `json:"lastSeenAt"`
	LastHealthCheckAt *time.Time                       `json:"lastHealthCheckAt"`
	LastHealthCheckOk *bool                            `json:"lastHealthCheckOk"`
	CreatedAt         time.Time                        `json:"createdAt"`
	Memory            TargetMemoryView                 `json:"memory"`
	GitMirror         bool                             `json:"gitMirror"`
	ArtifactsMirror   bool                             `json:"artifactsMirror"`
	ImageMirror       bool                             `json:"imageMirror"`
	MirrorResets      map[string]TargetMirrorResetView `json:"mirrorResets"`
	// HostCleanup is what the target's runner may clean on its node (qits-4262): OWN, the default,
	// only dangling images and build cache; NODE also unused unpinned images and anonymous unused
	// volumes. Set by PATCH hostCleanup, sent in every Estate.
	HostCleanup    string                    `json:"hostCleanup"`
	ReleaseMemory  *TargetReleaseMemoryView  `json:"releaseMemory"`
	UnstartedLease *TargetUnstartedLeaseView `json:"unstartedLease"`
	// Maintenance says whether a maintenance window holds the target now (qits-3705), asked of its
	// windows at the time of the read. Always present.
	Maintenance TargetMaintenanceView `json:"maintenance"`
	// MaintenanceWindow is the ad hoc window as set, active or still to start; nil when it holds
	// none (or its end has passed).
	MaintenanceWindow *TargetMaintenanceWindowView `json:"maintenanceWindow"`
	// MaintenanceSchedules are its recurring windows, oldest first; empty when none.
	MaintenanceSchedules []TargetMaintenanceScheduleView `json:"maintenanceSchedules"`
}

// TargetMaintenanceView is what holds a target in maintenance now (qits-3705); Active false and
// every other member null when nothing does.
type TargetMaintenanceView struct {
	Active     bool       `json:"active"`
	Kind       *string    `json:"kind"`
	Reason     *string    `json:"reason"`
	StartedAt  *time.Time `json:"startedAt"`
	Until      *time.Time `json:"until"`
	StartedBy  *string    `json:"startedBy"`
	Leases     *string    `json:"leases"`
	ScheduleID *string    `json:"scheduleId"`
}

// TargetMaintenanceWindowView is a target's ad hoc maintenance window as set (qits-3705).
type TargetMaintenanceWindowView struct {
	StartsAt time.Time  `json:"startsAt"`
	Until    *time.Time `json:"until"`
	Reason   *string    `json:"reason"`
	Leases   string     `json:"leases"`
	SetBy    *string    `json:"setBy"`
	SetAt    *time.Time `json:"setAt"`
	Active   bool       `json:"active"`
}

// TargetMaintenanceScheduleView is one recurring maintenance window (qits-3705).
type TargetMaintenanceScheduleView struct {
	ID           string     `json:"id"`
	Days         []string   `json:"days"`
	Start        string     `json:"start"`
	End          string     `json:"end"`
	Zone         string     `json:"zone"`
	Reason       *string    `json:"reason"`
	CreatedBy    string     `json:"createdBy"`
	CreatedAt    time.Time  `json:"createdAt"`
	NextStartsAt *time.Time `json:"nextStartsAt"`
}

// MaintenanceToView is status as a read shows it.
func MaintenanceToView(status MaintenanceStatus) TargetMaintenanceView {
	return TargetMaintenanceView{
		Active:     status.Active,
		Kind:       strOrNil(status.Kind),
		Reason:     strOrNil(status.Reason),
		StartedAt:  utcPtr(status.StartedAt),
		Until:      utcPtr(status.Until),
		StartedBy:  strOrNil(status.StartedBy),
		Leases:     strOrNil(status.Leases),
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
		Leases:   adHoc.Leases,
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

type TargetRegistrationView struct {
	Target            TargetView `json:"target"`
	RegistrationToken string     `json:"registrationToken"`
	InstallLine       string     `json:"installLine"`
}

type TargetRegisteredView struct {
	ClientID  string `json:"clientId"`
	Secret    string `json:"secret"`
	TokenURL  string `json:"tokenUrl"`
	Audience  string `json:"audience"`
	SocketURL string `json:"socketUrl"`
}

type HealthCheckRequestedView struct {
	RequestID string `json:"requestId"`
}

type RegistrationCheckView struct {
	TargetID   string `json:"targetId"`
	TargetName string `json:"targetName"`
}

type LeaseView struct {
	ID                     string         `json:"id"`
	SlotType               string         `json:"slotType"`
	Reserved               bool           `json:"reserved,omitempty"`
	OwnerApp               string         `json:"ownerApp"`
	OwnerRef               string         `json:"ownerRef"`
	ProjectID              *string        `json:"projectId"`
	ProjectSlug            *string        `json:"projectSlug"`
	WorkKey                *string        `json:"workKey"`
	PinTargetID            *string        `json:"pinTargetId"`
	PinTargetName          *string        `json:"pinTargetName"`
	AvoidTargetID          *string        `json:"avoidTargetId"`
	AvoidTargetName        *string        `json:"avoidTargetName"`
	TargetID               *string        `json:"targetId"`
	TargetName             *string        `json:"targetName"`
	Priority               int32          `json:"priority"`
	State                  string         `json:"state"`
	Spec                   map[string]any `json:"spec"`
	SpecHash               *string        `json:"specHash"`
	Adopt                  any            `json:"adopt"`
	ExitCode               *int32         `json:"exitCode"`
	Detail                 *string        `json:"detail"`
	RequestedAt            time.Time      `json:"requestedAt"`
	GrantedAt              *time.Time     `json:"grantedAt"`
	StartedAt              *time.Time     `json:"startedAt"`
	EndedAt                *time.Time     `json:"endedAt"`
	OomKills               *int64         `json:"oomKills"`
	OomScope               *string        `json:"oomScope"`
	MemoryPeakBytes        *int64         `json:"memoryPeakBytes"`
	OomKilled              *bool          `json:"oomKilled"`
	Resolvers              []string       `json:"resolvers"`
	ResolversStale         bool           `json:"resolversStale"`
	Generation             int64          `json:"generation"`
	ReleaseMemory          *int32         `json:"releaseMemory"`
	ReleaseMemoryRequested *int32         `json:"releaseMemoryRequested"`
	MemoryLimitBytes       *int64         `json:"memoryLimitBytes"`
	Role                   *string        `json:"role"`
	Repository             *string        `json:"repository"`
	ImageBuild             any            `json:"imageBuild"`
	Digest                 *string        `json:"digest"`
	// Holder is the person an ADHOC lease is for, Host the machine that claimed it (qits-4754).
	Holder *string `json:"holder"`
	Host   *string `json:"host"`
}

type LeaseExecView struct {
	ID        string     `json:"id"`
	LeaseID   string     `json:"leaseId"`
	WorkKey   *string    `json:"workKey"`
	Argv      []string   `json:"argv"`
	EnvKeys   []string   `json:"envKeys"`
	Workdir   *string    `json:"workdir"`
	Key       *string    `json:"key"`
	State     string     `json:"state"`
	ExitCode  *int32     `json:"exitCode"`
	OomKilled *bool      `json:"oomKilled"`
	Detail    *string    `json:"detail"`
	CreatedAt time.Time  `json:"createdAt"`
	StartedAt *time.Time `json:"startedAt"`
	EndedAt   *time.Time `json:"endedAt"`
}

type LeaseExecLogPageView struct {
	ExecID    string `json:"execId"`
	Text      string `json:"text"`
	Cursor    int64  `json:"cursor"`
	Truncated bool   `json:"truncated"`
}

type ReleasePreparerView struct {
	OwnerApp  *string        `json:"ownerApp"`
	Spec      map[string]any `json:"spec"`
	SpecHash  *string        `json:"specHash"`
	UpdatedAt *time.Time     `json:"updatedAt"`
	Leases    []LeaseView    `json:"leases"`
}

type WorkVolumeView struct {
	OwnerApp         string     `json:"ownerApp"`
	WorkKey          string     `json:"workKey"`
	TargetID         string     `json:"targetId"`
	TargetName       *string    `json:"targetName"`
	VolumeName       string     `json:"volumeName"`
	PurgeRequestedAt *time.Time `json:"purgeRequestedAt"`
	LostAt           *time.Time `json:"lostAt"`
	LostDetail       *string    `json:"lostDetail"`
}

type WarmImageView struct {
	SlotType    string    `json:"slotType"`
	PackageName string    `json:"packageName"`
	Version     string    `json:"version"`
	Image       string    `json:"image"`
	UpdatedAt   time.Time `json:"updatedAt"`
}

type CapacityView struct {
	SlotType  string               `json:"slotType"`
	Held      int                  `json:"held"`
	Queued    int                  `json:"queued"`
	Grantable int                  `json:"grantable"`
	Targets   []TargetCapacityView `json:"targets"`
}

type TargetCapacityView struct {
	ID        string  `json:"id"`
	Name      string  `json:"name"`
	Held      int     `json:"held"`
	Grantable int     `json:"grantable"`
	Detail    *string `json:"detail"`
}

type TargetAuditView struct {
	ID       string    `json:"id"`
	At       time.Time `json:"at"`
	Actor    string    `json:"actor"`
	Roles    string    `json:"roles"`
	TargetID *string   `json:"targetId"`
	// TargetName is null for a target that is gone.
	TargetName *string `json:"targetName"`
	LeaseID    *string `json:"leaseId"`
	Operation  string  `json:"operation"`
	Resource   *string `json:"resource"`
	Args       any     `json:"args"`
	Outcome    string  `json:"outcome"`
	Detail     *string `json:"detail"`
}

type TargetsUsageView struct {
	Targets        []TargetUsageView `json:"targets"`
	UnplacedQueued int               `json:"unplacedQueued"`
}

type TargetUsageView struct {
	ID              string                   `json:"id"`
	Name            string                   `json:"name"`
	Online          bool                     `json:"online"`
	ConnectionState string                   `json:"connectionState"`
	Quarantined     bool                     `json:"quarantined"`
	CPU             TargetUsageCPUView       `json:"cpu"`
	Memory          TargetUsageBytesView     `json:"memory"`
	Storage         TargetUsageBytesView     `json:"storage"`
	ReleaseMemory   *TargetReleaseMemoryView `json:"releaseMemory"`
	Leases          TargetUsageLeasesView    `json:"leases"`
	SampledAt       *time.Time               `json:"sampledAt"`
}

type TargetUsageCPUView struct {
	BusyPercent *float64 `json:"busyPercent"`
	Cores       *int     `json:"cores"`
}

type TargetUsageBytesView struct {
	UsedBytes  *int64 `json:"usedBytes"`
	TotalBytes *int64 `json:"totalBytes"`
}

type TargetUsageLeasesView struct {
	Running int `json:"running"`
	Queued  int `json:"queued"`
}

type LeaseLogPageView struct {
	LeaseID   string  `json:"leaseId"`
	Text      string  `json:"text"`
	Truncated bool    `json:"truncated"`
	Next      *string `json:"next"`
	Cursor    *string `json:"cursor"`
}

// --- View mappers ---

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
		SlotType:               l.SlotType,
		Reserved:               l.Reserved,
		OwnerApp:               l.OwnerApp,
		OwnerRef:               l.OwnerRef,
		ProjectID:              l.ProjectID,
		WorkKey:                l.WorkKey,
		PinTargetID:            l.PinTargetID,
		AvoidTargetID:          l.AvoidTargetID,
		TargetID:               l.TargetID,
		Priority:               l.Priority,
		State:                  l.State,
		Spec:                   spec,
		SpecHash:               l.SpecHash,
		Adopt:                  adopt,
		ExitCode:               l.ExitCode,
		Detail:                 l.Detail,
		RequestedAt:            l.RequestedAt,
		GrantedAt:              l.GrantedAt,
		StartedAt:              l.StartedAt,
		EndedAt:                l.EndedAt,
		OomKills:               l.OomKills,
		OomScope:               OomScope(l),
		MemoryPeakBytes:        l.MemoryPeakBytes,
		OomKilled:              l.OomKilled,
		Resolvers:              resolvers,
		ResolversStale:         l.ResolversStale,
		Generation:             l.Generation,
		ReleaseMemory:          l.ReleaseMemory,
		ReleaseMemoryRequested: l.ReleaseMemoryRequested,
		MemoryLimitBytes:       AppliedMemoryLimitBytes(l),
		Role:                   l.Role,
		Repository:             l.Repository,
		ImageBuild:             imageBuild,
		Digest:                 l.Digest,
		Holder:                 l.Holder,
		Host:                   l.Host,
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
		State:     e.State,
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
	}
}

func WarmImageToView(w store.WarmImage) WarmImageView {
	return WarmImageView{
		SlotType:    w.SlotType,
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
		ID:        a.ID,
		At:        a.At,
		Actor:     a.Actor,
		Roles:     a.Roles,
		TargetID:  a.TargetID,
		LeaseID:   a.LeaseID,
		Operation: a.Operation,
		Resource:  a.Resource,
		Args:      args,
		Outcome:   a.Outcome,
		Detail:    a.Detail,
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
		SlotWorkspace: int(t.ReservedWorkspace),
		SlotDesk:      int(t.ReservedDesk),
	}
}

func targetMaximums(t store.Target) map[SlotType]*int {
	m := map[SlotType]*int{}
	if t.MaxWorkspace != nil {
		v := int(*t.MaxWorkspace)
		m[SlotWorkspace] = &v
	}
	if t.MaxDesk != nil {
		v := int(*t.MaxDesk)
		m[SlotDesk] = &v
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
	return strOrEmpty(t.LoginClaude) == "PRESENT" || strOrEmpty(t.LoginKimi) == "PRESENT"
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
		if connState == runner.ConnUpgrading {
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

	var claudeCmd, kimiCmd *string
	if t.LoginCheckedAt != nil && connState != runner.ConnDisconnected && s.registry.LoginSeen(t.ID) {
		vol := strOrEmpty(t.CredentialVolume)
		if img := s.probeImage(); img != "" {
			c := runner.LoginCommand(vol, img, "claude")
			k := runner.LoginCommand(vol, img, "kimi")
			claudeCmd = &c
			kimiCmd = &k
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
			Source:   slotsSource(t),
		},
		Reservations: slotCountsOf(targetReservations(t)),
		Maximums:     slotCountsNullable(targetMaximums(t)),
		Used:         slotCountsOf(used),
		Login: TargetLoginView{
			Claude:          loginOrUnknown(t.LoginClaude),
			Kimi:            loginOrUnknown(t.LoginKimi),
			CheckedAt:       t.LoginCheckedAt,
			ReadAt:          t.LoginReadAt,
			UnansweredSince: t.LoginUnansweredSince,
		},
		CredentialVolume:  t.CredentialVolume,
		LoginCommand:      claudeCmd,
		KimiLoginCommand:  kimiCmd,
		Connected:         connState == runner.ConnConnected,
		ConnectedSince:    connectedSince,
		ConnectionState:   string(connState),
		UpgradingFrom:     upFrom,
		UpgradingTo:       upTo,
		UpgradingSince:    upSince,
		Quarantined:       targetQuarantined(t),
		QuarantineReason:  t.QuarantineReason,
		QuarantinedAt:     t.QuarantinedAt,
		RunnerVersion:     t.RunnerVersion,
		RunnerImage:       t.RunnerImage,
		RunnerPin:         s.RunnerPin(t),
		Hostname:          capabilityText(t.Capabilities, "hostname"),
		EngineID:          capabilityText(t.Capabilities, "engineId"),
		Capabilities:      CapabilitiesOf(t.Capabilities),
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
			NodeMemoryReserveSource:  reserveSource,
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
		HostCleanup:          HostCleanupOf(t),
		ReleaseMemory:        relMem,
		UnstartedLease:       unstarted,
		Maintenance:          MaintenanceToView(maintenanceStatusOf(t, scheduleRows, now)),
		MaintenanceWindow:    MaintenanceWindowToView(t, now),
		MaintenanceSchedules: schedules,
	}
}
