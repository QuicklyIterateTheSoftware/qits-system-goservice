package targets

import (
	"context"
	"fmt"
	"log/slog"
	"strconv"
	"strings"
	"sync"
	"time"

	"qits.wohlben.eu/qits-eventstream-golib"
	"qits.wohlben.eu/qits-integrations-golib/ids"
	"qits.wohlben.eu/qits-system-goservice/internal/apigen"
	"qits.wohlben.eu/qits-system-goservice/internal/peers"
	"qits.wohlben.eu/qits-system-goservice/internal/store"
)

// The names of the events this service publishes.
const (
	NameTargetLeaseChanged       = "TargetLeaseChanged"
	NameTargetLoginChanged       = "TargetLoginChanged"
	NameTargetConnectionChanged  = "TargetConnectionChanged"
	NameTargetDeleted            = "TargetDeleted"
	NameTargetRenamed            = "TargetRenamed"
	NameTargetOomKilled          = "TargetOomKilled"
	NameTargetExecChanged        = "TargetExecChanged"
	NameTargetUsageChanged       = "TargetUsageChanged"
	NameTargetMaintenanceStarted = "TargetMaintenanceStarted"
	NameTargetMaintenanceEnded   = "TargetMaintenanceEnded"
)

// keeps is how long qits-events keeps each event. The publisher decides; the
// events consumers rebuild their state from are for good; at least 8 days,
// as waits read 7 days back (qits-5391). A name missing here is not published.
var keeps = map[string]eventstream.Keep{
	NameTargetDeleted: eventstream.KeepForever,

	NameTargetLeaseChanged: eventstream.KeepDays(10),
	NameTargetExecChanged:  eventstream.KeepDays(10),
	NameTargetUsageChanged: eventstream.KeepDays(10),

	NameTargetLoginChanged:       eventstream.KeepDays(30),
	NameTargetConnectionChanged:  eventstream.KeepDays(30),
	NameTargetRenamed:            eventstream.KeepDays(30),
	NameTargetOomKilled:          eventstream.KeepDays(30),
	NameTargetMaintenanceStarted: eventstream.KeepDays(30),
	NameTargetMaintenanceEnded:   eventstream.KeepDays(30),
}

// eventFor is the event of name as it goes to the bus; a name keeps lacks is
// an error.
func eventFor(name string, payload any) (eventstream.Event, error) {
	keep, ok := keeps[name]
	if !ok {
		return eventstream.Event{}, fmt.Errorf("event %s declares no keep", name)
	}
	return eventstream.Event{Name: name, Payload: payload, Keep: keep}, nil
}

// Outbox abstracts eventstream.Outbox.Publish so tests can inspect emitted events.
type Outbox interface {
	Publish(ctx context.Context, name string, payload any) error
}

// EventstreamOutbox adapts *eventstream.Bus to Outbox.
type EventstreamOutbox struct {
	Inner *eventstream.Bus
}

func (o EventstreamOutbox) Publish(ctx context.Context, name string, payload any) error {
	if o.Inner == nil {
		return nil
	}
	ev, err := eventFor(name, payload)
	if err != nil {
		return err
	}
	_, err = o.Inner.Publish(ctx, ev)
	return err
}

// Events publishes all 9 qits-system domain events matching targets/events/*.java.
type Events struct {
	outbox   Outbox
	projects *peers.ProjectsClient
	log      *slog.Logger

	// qits-4152, qits-5566: what of each live lease was last published (its
	// state, node and OOM kills), so a write that changes none of it (its
	// memory, its detail) publishes nothing.
	leaseMu   sync.Mutex
	leaseSent map[string]string
}

func NewEvents(outbox Outbox, projects *peers.ProjectsClient, log *slog.Logger) *Events {
	if log == nil {
		log = slog.Default()
	}
	return &Events{outbox: outbox, projects: projects, log: log, leaseSent: map[string]string{}}
}

// leaseSentLimit bounds leaseSent: past it the map starts again empty, which
// at worst publishes one repeated view per lease.
const leaseSentLimit = 10000

// forgetLeaseView drops the view recorded for a lease, so its next change publishes.
func (e *Events) forgetLeaseView(leaseID string) {
	e.leaseMu.Lock()
	delete(e.leaseSent, leaseID)
	e.leaseMu.Unlock()
}

// leaseViewChanged answers whether ev's lease is in another state, or on
// another node, or had another OOM kill than last published, and records it. A
// lease that reached an end state is forgotten after this publish.
func (e *Events) leaseViewChanged(ev targetLeaseChangedEvent) bool {
	key := strings.Join([]string{ev.State, strOrEmpty(ev.TargetID), strOrEmpty(ev.OomScope),
		strconv.FormatInt(oomKillsOf(ev.OomKills), 10), strconv.FormatBool(ev.OomKilled != nil && *ev.OomKilled)}, "|")
	e.leaseMu.Lock()
	defer e.leaseMu.Unlock()
	if e.leaseSent == nil || len(e.leaseSent) >= leaseSentLimit {
		e.leaseSent = map[string]string{}
	}
	if prev, ok := e.leaseSent[ev.LeaseID]; ok && prev == key {
		return false
	}
	switch ev.State {
	case apigen.ListLeasesStateExited.String(), apigen.ListLeasesStateFailed.String(), apigen.ListLeasesStateEnded.String():
		delete(e.leaseSent, ev.LeaseID)
	default:
		e.leaseSent[ev.LeaseID] = key
	}
	return true
}

// SetOutbox installs or replaces the eventstream outbox after bootstrap.
func (e *Events) SetOutbox(outbox Outbox) {
	if e != nil {
		e.outbox = outbox
	}
}

type targetLeaseChangedEvent struct {
	EventID          string    `json:"eventId"`
	LeaseID          string    `json:"leaseId"`
	OwnerApp         string    `json:"ownerApp"`
	OwnerRef         string    `json:"ownerRef"`
	SlotType         string    `json:"slotType"`
	TargetID         *string   `json:"targetId"`
	State            string    `json:"state"`
	ExitCode         *int32    `json:"exitCode"`
	Detail           *string   `json:"detail"`
	OomKills         *int64    `json:"oomKills"`
	OomScope         *string   `json:"oomScope"`
	OccurredAt       time.Time `json:"occurredAt"`
	ProjectID        *string   `json:"projectId,omitempty"`
	TargetName       *string   `json:"targetName,omitempty"`
	OomKilled        *bool     `json:"oomKilled,omitempty"`
	MemoryLimitBytes *int64    `json:"memoryLimitBytes,omitempty"`
}

type targetLoginChangedEvent struct {
	EventID    string    `json:"eventId"`
	TargetID   string    `json:"targetId"`
	TargetName string    `json:"targetName"`
	Claude     string    `json:"claude"`
	Kimi       string    `json:"kimi"`
	Agy        string    `json:"agy"`
	CheckedAt  *string   `json:"checkedAt"`
	OccurredAt time.Time `json:"occurredAt"`
}

type targetConnectionChangedEvent struct {
	EventID         string    `json:"eventId"`
	TargetID        string    `json:"targetId"`
	TargetName      string    `json:"targetName"`
	Connected       bool      `json:"connected"`
	ConnectionState string    `json:"connectionState"`
	UpgradingTo     *string   `json:"upgradingTo"`
	RunnerVersion   *string   `json:"runnerVersion"`
	OccurredAt      time.Time `json:"occurredAt"`
}

type targetDeletedEvent struct {
	EventID    string    `json:"eventId"`
	TargetID   string    `json:"targetId"`
	TargetName string    `json:"targetName"`
	OccurredAt time.Time `json:"occurredAt"`
}

type targetOomKilledEvent struct {
	EventID        string    `json:"eventId"`
	TargetID       string    `json:"targetId"`
	TargetName     string    `json:"targetName"`
	NodeOomKills   *int64    `json:"nodeOomKills"`
	KernelOomKills *int64    `json:"kernelOomKills"`
	Delta          int64     `json:"delta"`
	ProjectIDs     []string  `json:"projectIds"`
	LeaseIDs       []string  `json:"leaseIds"`
	OccurredAt     time.Time `json:"occurredAt"`
}

type targetExecChangedEvent struct {
	EventID    string    `json:"eventId"`
	LeaseID    string    `json:"leaseId"`
	ExecID     string    `json:"execId"`
	OwnerApp   string    `json:"ownerApp"`
	OwnerRef   string    `json:"ownerRef"`
	WorkKey    *string   `json:"workKey"`
	State      string    `json:"state"`
	ExitCode   *int32    `json:"exitCode"`
	OomKilled  *bool     `json:"oomKilled"`
	Detail     *string   `json:"detail"`
	OccurredAt time.Time `json:"occurredAt"`
}

type targetUsageChangedEvent struct {
	EventID          string    `json:"eventId"`
	TargetID         string    `json:"targetId"`
	TargetName       string    `json:"targetName"`
	CPUBusyPercent   *float64  `json:"cpuBusyPercent"`
	CPUCount         *int      `json:"cpuCount"`
	MemoryUsedBytes  *int64    `json:"memoryUsedBytes"`
	MemoryTotalBytes *int64    `json:"memoryTotalBytes"`
	DiskUsedBytes    *int64    `json:"diskUsedBytes"`
	DiskTotalBytes   *int64    `json:"diskTotalBytes"`
	SampledAt        time.Time `json:"sampledAt"`
	OccurredAt       time.Time `json:"occurredAt"`
}

// OomScope derives LEASE vs NODE oomScope matching Lease.oomScope().
func OomScope(l store.Lease) *string {
	if l.OomKills == nil || *l.OomKills <= 0 {
		return nil
	}
	if l.OomEvents != nil && *l.OomEvents > 0 {
		s := "LEASE"
		return &s
	}
	// Docker's OOMKilled alone does not say whose memory ran out: a node or kernel OOM kill sets it
	// too. Without the lease's own oom events it is NODE, as in Java (qits-2502).
	s := "NODE"
	return &s
}

// LeaseChanged publishes a TargetLeaseChanged when lease's state changed, or a
// process in it was OOM-killed. A change of its memory limit or its detail is
// no event (qits-5566): whoever shows it reads the lease.
func (e *Events) LeaseChanged(ctx context.Context, lease store.Lease, targetName *string) {
	e.leaseChanged(ctx, lease, targetName, false)
}

// LeaseMemoryApplied publishes a TargetLeaseChanged for a running lease that holds
// release memory and whose runner has now applied the container's limit for it. It
// is the one event without a new state: a command of qits-release starts only once
// the limit is applied, and without the event it waits for that service's next
// pass, up to 10 s. A lease that holds no release memory is not told: every
// command needs some, so none waits for the idle limit.
func (e *Events) LeaseMemoryApplied(ctx context.Context, lease store.Lease, targetName *string) {
	e.leaseChanged(ctx, lease, targetName, true)
}

func (e *Events) leaseChanged(ctx context.Context, lease store.Lease, targetName *string, always bool) {
	if e == nil || e.outbox == nil {
		return
	}
	var projectSlug *string
	if lease.ProjectID != nil && *lease.ProjectID != "" {
		if slug := e.projects.SlugOf(ctx, *lease.ProjectID); slug != "" {
			projectSlug = &slug
		}
	}
	ev := targetLeaseChangedEvent{
		EventID:          ids.New().String(),
		LeaseID:          lease.ID,
		OwnerApp:         lease.OwnerApp,
		OwnerRef:         lease.OwnerRef,
		SlotType:         lease.SlotType,
		TargetID:         lease.TargetID,
		State:            lease.State,
		ExitCode:         lease.ExitCode,
		Detail:           lease.Detail,
		OomKills:         lease.OomKills,
		OomScope:         OomScope(lease),
		OccurredAt:       time.Now().UTC(),
		ProjectID:        projectSlug,
		TargetName:       targetName,
		OomKilled:        lease.OomKilled,
		MemoryLimitBytes: AppliedMemoryLimitBytes(lease),
	}
	if !e.leaseViewChanged(ev) && !always {
		return
	}
	if err := e.outbox.Publish(ctx, NameTargetLeaseChanged, ev); err != nil {
		e.log.Warn("failed to publish TargetLeaseChanged", "leaseId", lease.ID, "error", err)
		e.forgetLeaseView(lease.ID)
	}
}

func (e *Events) LoginChanged(ctx context.Context, target store.Target) {
	if e == nil || e.outbox == nil {
		return
	}
	var checked *string
	if target.LoginCheckedAt != nil {
		s := target.LoginCheckedAt.UTC().Format(time.RFC3339Nano)
		checked = &s
	}
	claude := strOrEmpty(target.LoginClaude)
	if claude == "" {
		claude = "UNKNOWN"
	}
	kimi := strOrEmpty(target.LoginKimi)
	if kimi == "" {
		kimi = "UNKNOWN"
	}
	agy := strOrEmpty(target.LoginAgy)
	if agy == "" {
		agy = "UNKNOWN"
	}
	ev := targetLoginChangedEvent{
		EventID:    ids.New().String(),
		TargetID:   target.ID,
		TargetName: target.Name,
		Claude:     claude,
		Kimi:       kimi,
		Agy:        agy,
		CheckedAt:  checked,
		OccurredAt: time.Now().UTC(),
	}
	if err := e.outbox.Publish(ctx, NameTargetLoginChanged, ev); err != nil {
		e.log.Warn("failed to publish TargetLoginChanged", "targetId", target.ID, "error", err)
	}
}

func (e *Events) ConnectionChanged(ctx context.Context, targetID, targetName string, connected bool, state apigen.TargetConnectionState, upgradingTo, runnerVersion *string) {
	if e == nil || e.outbox == nil {
		return
	}
	ev := targetConnectionChangedEvent{
		EventID:         ids.New().String(),
		TargetID:        targetID,
		TargetName:      targetName,
		Connected:       connected,
		ConnectionState: state.String(),
		UpgradingTo:     upgradingTo,
		RunnerVersion:   runnerVersion,
		OccurredAt:      time.Now().UTC(),
	}
	if err := e.outbox.Publish(ctx, NameTargetConnectionChanged, ev); err != nil {
		e.log.Warn("failed to publish TargetConnectionChanged", "targetId", targetID, "error", err)
	}
}

func (e *Events) TargetDeleted(ctx context.Context, targetID, targetName string) {
	if e == nil || e.outbox == nil {
		return
	}
	ev := targetDeletedEvent{
		EventID:    ids.New().String(),
		TargetID:   targetID,
		TargetName: targetName,
		OccurredAt: time.Now().UTC(),
	}
	if err := e.outbox.Publish(ctx, NameTargetDeleted, ev); err != nil {
		e.log.Warn("failed to publish TargetDeleted", "targetId", targetID, "error", err)
	}
}

// targetRenamedEvent: a target has another name (qits-4999). Its id is the same, and so is all else.
type targetRenamedEvent struct {
	EventID      string    `json:"eventId"`
	TargetID     string    `json:"targetId"`
	TargetName   string    `json:"targetName"`
	PreviousName string    `json:"previousName"`
	OccurredAt   time.Time `json:"occurredAt"`
}

func (e *Events) TargetRenamed(ctx context.Context, targetID, targetName, previousName string) {
	if e == nil || e.outbox == nil {
		return
	}
	ev := targetRenamedEvent{
		EventID:      ids.New().String(),
		TargetID:     targetID,
		TargetName:   targetName,
		PreviousName: previousName,
		OccurredAt:   time.Now().UTC(),
	}
	if err := e.outbox.Publish(ctx, NameTargetRenamed, ev); err != nil {
		e.log.Warn("failed to publish TargetRenamed", "targetId", targetID, "error", err)
	}
}

func (e *Events) OomKilled(ctx context.Context, target store.Target, delta int64, projectIDs, leaseIDs []string) {
	if e == nil || e.outbox == nil || delta <= 0 {
		return
	}
	resolvedProjects := make([]string, 0, len(projectIDs))
	for _, pid := range projectIDs {
		if slug := e.projects.SlugOf(ctx, pid); slug != "" {
			resolvedProjects = append(resolvedProjects, slug)
		} else {
			resolvedProjects = append(resolvedProjects, pid)
		}
	}
	if leaseIDs == nil {
		leaseIDs = []string{}
	}
	ev := targetOomKilledEvent{
		EventID:        ids.New().String(),
		TargetID:       target.ID,
		TargetName:     target.Name,
		NodeOomKills:   target.NodeOomKills,
		KernelOomKills: target.KernelOomKills,
		Delta:          delta,
		ProjectIDs:     resolvedProjects,
		LeaseIDs:       leaseIDs,
		OccurredAt:     time.Now().UTC(),
	}
	if err := e.outbox.Publish(ctx, NameTargetOomKilled, ev); err != nil {
		e.log.Warn("failed to publish TargetOomKilled", "targetId", target.ID, "error", err)
	}
}

func (e *Events) ExecChanged(ctx context.Context, lease store.Lease, exec store.LeaseExec) {
	if e == nil || e.outbox == nil {
		return
	}
	wk := exec.WorkKey
	if wk == nil {
		wk = lease.WorkKey
	}
	ev := targetExecChangedEvent{
		EventID:    ids.New().String(),
		LeaseID:    lease.ID,
		ExecID:     exec.ID,
		OwnerApp:   lease.OwnerApp,
		OwnerRef:   lease.OwnerRef,
		WorkKey:    wk,
		State:      exec.State,
		ExitCode:   exec.ExitCode,
		OomKilled:  exec.OomKilled,
		Detail:     exec.Detail,
		OccurredAt: time.Now().UTC(),
	}
	if err := e.outbox.Publish(ctx, NameTargetExecChanged, ev); err != nil {
		e.log.Warn("failed to publish TargetExecChanged", "execId", exec.ID, "error", err)
	}
}

func (e *Events) UsageChanged(ctx context.Context, targetID, targetName string, cpuBusy *float64, cpuCount *int, memUsed, memTotal, diskUsed, diskTotal *int64, sampledAt time.Time) {
	if e == nil || e.outbox == nil {
		return
	}
	ev := targetUsageChangedEvent{
		EventID:          ids.New().String(),
		TargetID:         targetID,
		TargetName:       targetName,
		CPUBusyPercent:   cpuBusy,
		CPUCount:         cpuCount,
		MemoryUsedBytes:  memUsed,
		MemoryTotalBytes: memTotal,
		DiskUsedBytes:    diskUsed,
		DiskTotalBytes:   diskTotal,
		SampledAt:        sampledAt,
		OccurredAt:       time.Now().UTC(),
	}
	if err := e.outbox.Publish(ctx, NameTargetUsageChanged, ev); err != nil {
		e.log.Warn("failed to publish TargetUsageChanged", "targetId", targetID, "error", err)
	}
}

// TargetMaintenanceStartedEvent: a target went into maintenance (qits-3705): a maintenance window
// became active where none was, so it takes no new lease of any type until Until (nil: until its ad
// hoc window is cleared by hand), and being disconnected meanwhile is expected, not an outage.
// Published once per start by the maintenance sweep or the door that set the window; windows that
// follow one another without a gap are one maintenance.
//
// Kind is AD_HOC or SCHEDULED, the window that holds it (the ad hoc one first); Reason its reason,
// StartedBy who set it, Leases what it does to running leases (DRAIN: they finish; END: they were
// ended), ScheduleID the scheduled window's id (nil for an ad hoc one) and StartedAt when the
// maintenance began.
type TargetMaintenanceStartedEvent struct {
	EventID    string     `json:"eventId"`
	TargetID   string     `json:"targetId"`
	TargetName string     `json:"targetName"`
	Kind       *string    `json:"kind"`
	Reason     *string    `json:"reason"`
	StartedAt  *time.Time `json:"startedAt"`
	Until      *time.Time `json:"until"`
	StartedBy  *string    `json:"startedBy"`
	Leases     *string    `json:"leases"`
	ScheduleID *string    `json:"scheduleId"`
	OccurredAt time.Time  `json:"occurredAt"`
}

// TargetMaintenanceEndedEvent: a target's maintenance ended (qits-3705): no maintenance window is
// active any more, so it takes leases again. Published once per end, after a
// TargetMaintenanceStarted: when the last window's time ran out (EndedBy nil), or when a person
// cleared the ad hoc window or removed the schedule that held it (EndedBy that principal).
// StartedAt is the start the matching TargetMaintenanceStarted carried.
type TargetMaintenanceEndedEvent struct {
	EventID    string     `json:"eventId"`
	TargetID   string     `json:"targetId"`
	TargetName string     `json:"targetName"`
	StartedAt  *time.Time `json:"startedAt"`
	EndedAt    time.Time  `json:"endedAt"`
	EndedBy    *string    `json:"endedBy"`
	OccurredAt time.Time  `json:"occurredAt"`
}

// MaintenanceStarted publishes TargetMaintenanceStarted: status, active, now holds the target.
func (e *Events) MaintenanceStarted(ctx context.Context, targetID, targetName string, status MaintenanceStatus) {
	if e == nil || e.outbox == nil {
		return
	}
	ev := TargetMaintenanceStartedEvent{
		EventID:    ids.New().String(),
		TargetID:   targetID,
		TargetName: targetName,
		Kind:       strOrNil(status.Kind.String()),
		Reason:     strOrNil(status.Reason),
		StartedAt:  utcPtr(status.StartedAt),
		Until:      utcPtr(status.Until),
		StartedBy:  strOrNil(status.StartedBy),
		Leases:     strOrNil(status.Leases),
		ScheduleID: strOrNil(status.ScheduleID),
		OccurredAt: time.Now().UTC(),
	}
	if err := e.outbox.Publish(ctx, NameTargetMaintenanceStarted, ev); err != nil {
		e.log.Warn("failed to publish TargetMaintenanceStarted", "targetId", targetID, "error", err)
	}
}

// MaintenanceEnded publishes TargetMaintenanceEnded: the maintenance that began at startedAt ended
// at endedAt, cleared by endedBy or, empty, by time.
func (e *Events) MaintenanceEnded(ctx context.Context, targetID, targetName string, startedAt *time.Time, endedAt time.Time, endedBy string) {
	if e == nil || e.outbox == nil {
		return
	}
	ev := TargetMaintenanceEndedEvent{
		EventID:    ids.New().String(),
		TargetID:   targetID,
		TargetName: targetName,
		StartedAt:  utcPtr(startedAt),
		EndedAt:    endedAt.UTC(),
		EndedBy:    strOrNil(endedBy),
		OccurredAt: time.Now().UTC(),
	}
	if err := e.outbox.Publish(ctx, NameTargetMaintenanceEnded, ev); err != nil {
		e.log.Warn("failed to publish TargetMaintenanceEnded", "targetId", targetID, "error", err)
	}
}

func strOrNil(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

func utcPtr(t *time.Time) *time.Time {
	if t == nil {
		return nil
	}
	u := t.UTC()
	return &u
}

func oomKillsOf(kills *int64) int64 {
	if kills == nil {
		return 0
	}
	return *kills
}
