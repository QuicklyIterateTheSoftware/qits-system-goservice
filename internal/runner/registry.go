package runner

import (
	"context"
	"encoding/json"
	"log/slog"
	"sync"
	"time"

	"qits.wohlben.eu/qits-system-goservice/internal/protocol"
)

// ConnectionState matches TargetRegistry.ConnectionState in Java.
type ConnectionState string

const (
	ConnConnected    ConnectionState = "CONNECTED"
	ConnUpgrading    ConnectionState = "UPGRADING"
	ConnDisconnected ConnectionState = "DISCONNECTED"
)

// Sender is the write half of a live runner WebSocket connection.
type Sender interface {
	ID() string
	Send(frame map[string]any) error
	Close(code int, reason string) error
	IsOpen() bool
}

// DroppedStore persists target.dropped_at across service restarts (qits-4040).
// Keeping this narrow interface lets Registry survive restarts without taking
// a direct dependency on the full targets service.
type DroppedStore interface {
	GetDroppedAt(ctx context.Context, targetID string) (*time.Time, error)
	SetDroppedAt(ctx context.Context, targetID string, at time.Time) error
	ClearDroppedAt(ctx context.Context, targetID string) error
}

// ConnectionListener is notified when a target's effective connection state flips.
type ConnectionListener func(targetID string, connected bool, state ConnectionState, upgradingTo *string, runnerVersion *string)

// SlotInfo carries live connection metadata for one target.
type Session struct {
	Sender        Sender
	TargetID      string
	ClientID      string
	RunnerVersion string
	Greeted       bool
	Draining      bool
	UpgradingTo   string
	ConnectedAt   time.Time
	LastHeardAt   time.Time
	DrainingAt    time.Time
	// In-memory login-seen-on-connection tracking
	LoginSeen    bool
	Capabilities map[string]any
	// PendingUpgrade is the version a serving runner that pulls before it drains
	// (pullsBeforeDrain, qits-4786) was told to Upgrade to and has not yet reported
	// UpgradeReady for. It lives on the session: a reconnect's Hello derives it anew.
	PendingUpgrade string
}

// Registry tracks live runner WebSocket sessions per target and persists
// target.dropped_at in PostgreSQL so absent-deadline and offline-grace clocks
// survive service restarts (qits-4040).
type Registry struct {
	startedAt      time.Time
	reconnectGrace time.Duration
	staleAfter     time.Duration
	drainGrace     time.Duration
	droppedStore   DroppedStore
	onConnChange   ConnectionListener
	log            *slog.Logger

	mu       sync.Mutex
	byConnID map[string]*Session
	byTarget map[string][]*Session
	// In-memory cache of droppedAt; backed by droppedStore (DB) for restart durability.
	droppedAt map[string]time.Time
	// Last announced connection state per target (in-memory by design).
	announced map[string]announcedState
}

type announcedState struct {
	state       ConnectionState
	upgradingTo string
}

// NewRegistry creates a Registry backed by droppedStore (may be nil in unit tests).
func NewRegistry(reconnectGrace, staleAfter, drainGrace time.Duration, droppedStore DroppedStore, log *slog.Logger) *Registry {
	if log == nil {
		log = slog.Default()
	}
	return &Registry{
		startedAt:      time.Now().UTC(),
		reconnectGrace: reconnectGrace,
		staleAfter:     staleAfter,
		drainGrace:     drainGrace,
		droppedStore:   droppedStore,
		log:            log,
		byConnID:       map[string]*Session{},
		byTarget:       map[string][]*Session{},
		droppedAt:      map[string]time.Time{},
		announced:      map[string]announcedState{},
	}
}

// SetConnectionListener installs the callback invoked on connection state flips.
func (r *Registry) SetConnectionListener(fn ConnectionListener) {
	r.mu.Lock()
	r.onConnChange = fn
	r.mu.Unlock()
}

// StartedAt returns the process boot timestamp (fallback when a target has never connected).
func (r *Registry) StartedAt() time.Time { return r.startedAt }

// Register adds a newly opened (not yet greeted) WebSocket session.
func (r *Registry) Register(targetID, clientID string, sender Sender) *Session {
	now := time.Now().UTC()
	s := &Session{
		Sender:      sender,
		TargetID:    targetID,
		ClientID:    clientID,
		ConnectedAt: now,
		LastHeardAt: now,
	}
	r.mu.Lock()
	r.byConnID[sender.ID()] = s
	r.byTarget[targetID] = append(r.byTarget[targetID], s)
	r.mu.Unlock()
	return s
}

// MarkGreeted transitions a session into serving (or draining if upgradingTo != "").
// Clears target.dropped_at in PostgreSQL and retires superseded serving sessions on handover.
func (r *Registry) MarkGreeted(ctx context.Context, connID, runnerVersion string, caps map[string]any, upgradingTo string) (*Session, []*Session) {
	now := time.Now().UTC()
	var retired []*Session
	var targetID string
	var notify func()

	r.mu.Lock()
	s, ok := r.byConnID[connID]
	if !ok {
		r.mu.Unlock()
		return nil, nil
	}
	targetID = s.TargetID
	s.Greeted = true
	s.RunnerVersion = runnerVersion
	s.Capabilities = caps
	s.LastHeardAt = now
	s.PendingUpgrade = "" // every Hello derives its rollover anew (qits-4786)
	if upgradingTo != "" {
		s.Draining = true
		s.UpgradingTo = upgradingTo
		s.DrainingAt = now
	} else {
		s.Draining = false
		s.UpgradingTo = ""
		delete(r.droppedAt, targetID)
		// Retire any older greeted sessions for this target (smooth handover).
		for _, other := range r.byTarget[targetID] {
			if other.Sender.ID() != connID && other.Greeted {
				retired = append(retired, other)
			}
		}
	}
	notify = r.prepareAnnounceLocked(targetID, &runnerVersion)
	r.mu.Unlock()

	// Persist clearing dropped_at when a serving runner reconnects.
	if upgradingTo == "" && r.droppedStore != nil {
		if err := r.droppedStore.ClearDroppedAt(ctx, targetID); err != nil {
			r.log.Warn("failed to clear target dropped_at on greet", "targetId", targetID, "error", err)
		}
	}

	if notify != nil {
		notify()
	}
	return s, retired
}

// MarkDraining puts a serving session into UPGRADING state when pin moves.
func (r *Registry) MarkDraining(connID, upgradingTo string) {
	now := time.Now().UTC()
	var notify func()
	r.mu.Lock()
	if s, ok := r.byConnID[connID]; ok {
		s.Draining = true
		s.UpgradingTo = upgradingTo
		s.PendingUpgrade = ""
		s.DrainingAt = now
		ver := s.RunnerVersion
		notify = r.prepareAnnounceLocked(s.TargetID, &ver)
	}
	r.mu.Unlock()
	if notify != nil {
		notify()
	}
}

// MarkServing takes a draining session back into serving (qits-4294): its target's runner pin moved
// back to the version it runs, so it is no longer upgrading. It is a no-op, answering false, for an
// unknown session, one that is not draining, or while another session of its target serves.
func (r *Registry) MarkServing(connID string) bool {
	var notify func()
	r.mu.Lock()
	s, ok := r.byConnID[connID]
	if !ok || !s.Draining || r.servingLocked(s.TargetID) != nil {
		r.mu.Unlock()
		return false
	}
	s.Draining = false
	s.UpgradingTo = ""
	s.PendingUpgrade = ""
	s.DrainingAt = time.Time{}
	ver := s.RunnerVersion
	notify = r.prepareAnnounceLocked(s.TargetID, &ver)
	r.mu.Unlock()
	if notify != nil {
		notify()
	}
	return true
}

// SetPendingUpgrade records that the serving session connID was told to Upgrade to version, which
// it pulls while it keeps serving (qits-4786); "" clears it. It changes no connection state.
func (r *Registry) SetPendingUpgrade(connID, version string) {
	r.mu.Lock()
	if s, ok := r.byConnID[connID]; ok {
		s.PendingUpgrade = version
	}
	r.mu.Unlock()
}

// Rollover answers the session's pending rollover, the version it is to upgrade to (its pending
// upgrade while it serves, what it drains for once it drains), whether it drains, and whether
// its Hello said it pulls before it drains (qits-4786). ok is false for an unknown session.
func (r *Registry) Rollover(connID string) (pending string, draining, pullsBeforeDrain, ok bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	s, ok := r.byConnID[connID]
	if !ok {
		return "", false, false, false
	}
	pending = s.PendingUpgrade
	if s.Draining {
		pending = s.UpgradingTo
	}
	return pending, s.Draining, protocol.PullsBeforeDrain(s.Capabilities), true
}

// Session answers the live session connID, or nil.
func (r *Registry) Session(connID string) *Session {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.byConnID[connID]
}

// Touch updates the last-heard timestamp for a live connection.
func (r *Registry) Touch(connID string) {
	r.mu.Lock()
	if s, ok := r.byConnID[connID]; ok {
		s.LastHeardAt = time.Now().UTC()
	}
	r.mu.Unlock()
}

// Unregister removes a closed WebSocket session. If it was the last open greeted
// session for the target, records dropped_at in memory AND in PostgreSQL (qits-4040).
func (r *Registry) Unregister(ctx context.Context, connID string) (targetID string, wasLastGreeted bool) {
	now := time.Now().UTC()
	var notify func()
	var lastVer *string

	r.mu.Lock()
	s, ok := r.byConnID[connID]
	if !ok {
		r.mu.Unlock()
		return "", false
	}
	delete(r.byConnID, connID)
	targetID = s.TargetID
	if s.RunnerVersion != "" {
		v := s.RunnerVersion
		lastVer = &v
	}

	list := r.byTarget[targetID]
	next := list[:0]
	hasGreeted := false
	for _, item := range list {
		if item.Sender.ID() == connID {
			continue
		}
		next = append(next, item)
		if item.Greeted && !item.Draining && item.Sender.IsOpen() {
			hasGreeted = true
		}
	}
	if len(next) == 0 {
		delete(r.byTarget, targetID)
	} else {
		r.byTarget[targetID] = next
	}

	if s.Greeted && !hasGreeted {
		wasLastGreeted = true
		r.droppedAt[targetID] = now
	}
	notify = r.prepareAnnounceLocked(targetID, lastVer)
	r.mu.Unlock()

	if wasLastGreeted && r.droppedStore != nil {
		if err := r.droppedStore.SetDroppedAt(ctx, targetID, now); err != nil {
			r.log.Warn("failed to persist target dropped_at on disconnect", "targetId", targetID, "error", err)
		}
	}

	if notify != nil {
		notify()
	}
	return targetID, wasLastGreeted
}

// Serving returns the active non-draining greeted session for targetID, or nil.
func (r *Registry) Serving(targetID string) *Session {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.servingLocked(targetID)
}

func (r *Registry) servingLocked(targetID string) *Session {
	for _, s := range r.byTarget[targetID] {
		if s.Greeted && !s.Draining && s.Sender.IsOpen() {
			return s
		}
	}
	return nil
}

// AnyGreeted returns any greeted session (serving preferred, else draining) for targetID.
func (r *Registry) AnyGreeted(targetID string) *Session {
	r.mu.Lock()
	defer r.mu.Unlock()
	if s := r.servingLocked(targetID); s != nil {
		return s
	}
	for _, s := range r.byTarget[targetID] {
		if s.Greeted && s.Sender.IsOpen() {
			return s
		}
	}
	return nil
}

// Connected reports whether targetID currently has a serving (non-draining) runner connection.
func (r *Registry) Connected(targetID string) bool {
	return r.Serving(targetID) != nil
}

// RenewsSignIn reports whether targetID's serving runner said in its Hello that it can renew a login
// that is present (qits-4997).
func (r *Registry) RenewsSignIn(targetID string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	s := r.servingLocked(targetID)
	return s != nil && protocol.RenewsSignIn(s.Capabilities)
}

// ProjectSessions reports whether the runner on connection connID said in its Hello that it keeps
// projects' session files apart (qits-4739).
func (r *Registry) ProjectSessions(connID string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	s := r.byConnID[connID]
	return s != nil && protocol.ProjectSessions(s.Capabilities)
}

// ConnectionStateOf returns (CONNECTED|UPGRADING|DISCONNECTED, upgradingTo, runnerVersion).
func (r *Registry) ConnectionStateOf(targetID string) (ConnectionState, *string, *string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.stateLocked(targetID)
}

func (r *Registry) stateLocked(targetID string) (ConnectionState, *string, *string) {
	if s := r.servingLocked(targetID); s != nil {
		var ver *string
		if s.RunnerVersion != "" {
			v := s.RunnerVersion
			ver = &v
		}
		return ConnConnected, nil, ver
	}
	for _, s := range r.byTarget[targetID] {
		if s.Greeted && s.Draining && s.Sender.IsOpen() {
			var up, ver *string
			if s.UpgradingTo != "" {
				u := s.UpgradingTo
				up = &u
			}
			if s.RunnerVersion != "" {
				v := s.RunnerVersion
				ver = &v
			}
			return ConnUpgrading, up, ver
		}
	}
	return ConnDisconnected, nil, nil
}

// Present reports whether the target is serving or within reconnectGrace of its drop.
func (r *Registry) Present(ctx context.Context, targetID string, now time.Time) bool {
	absent := r.AbsentSince(ctx, targetID)
	if absent == nil {
		return true
	}
	return now.Sub(*absent) < r.reconnectGrace
}

// AbsentSince returns nil if a serving or draining runner is connected now.
// Otherwise it returns when the runner dropped — checking in-memory droppedAt first,
// then PostgreSQL target.dropped_at (surviving restarts, qits-4040), and falling back
// to process startedAt if the target has never disconnected.
func (r *Registry) AbsentSince(ctx context.Context, targetID string) *time.Time {
	r.mu.Lock()
	for _, s := range r.byTarget[targetID] {
		if s.Greeted && s.Sender.IsOpen() {
			r.mu.Unlock()
			return nil
		}
	}
	if t, ok := r.droppedAt[targetID]; ok {
		r.mu.Unlock()
		cp := t
		return &cp
	}
	r.mu.Unlock()

	if r.droppedStore != nil {
		if dbTime, err := r.droppedStore.GetDroppedAt(ctx, targetID); err == nil && dbTime != nil {
			r.mu.Lock()
			r.droppedAt[targetID] = *dbTime
			r.mu.Unlock()
			cp := *dbTime
			return &cp
		}
	}
	cp := r.startedAt
	return &cp
}

// SendToServing sends a protocol frame to the serving (or if allowDraining, draining) runner.
func (r *Registry) SendToServing(targetID string, frame map[string]any, allowDraining bool) bool {
	var s *Session
	if allowDraining {
		s = r.AnyGreeted(targetID)
	} else {
		s = r.Serving(targetID)
	}
	return s != nil && r.sendTo(s, frame)
}

// SendToCapable sends frame to the serving runner if the capabilities of its Hello satisfy capable,
// both on the one session. incapable reports a serving runner that got no frame because they do not.
func (r *Registry) SendToCapable(targetID string, frame map[string]any, capable func(caps map[string]any) bool) (sent, incapable bool) {
	r.mu.Lock()
	s := r.servingLocked(targetID)
	incapable = s != nil && !capable(s.Capabilities)
	r.mu.Unlock()
	if s == nil || incapable {
		return false, incapable
	}
	return r.sendTo(s, frame), false
}

func (r *Registry) sendTo(s *Session, frame map[string]any) bool {
	if err := s.Sender.Send(frame); err != nil {
		r.log.Debug("failed to send frame to runner", "targetId", s.TargetID, "type", frame["type"], "error", err)
		return false
	}
	return true
}

// SendAll sends a frame to every open greeted connection for targetID.
func (r *Registry) SendAll(targetID string, frame map[string]any) {
	r.mu.Lock()
	list := append([]*Session(nil), r.byTarget[targetID]...)
	r.mu.Unlock()
	for _, s := range list {
		if s.Greeted && s.Sender.IsOpen() {
			_ = s.Sender.Send(frame)
		}
	}
}

// Deleted retires and closes every connection of a deleted target and clears its in-memory state.
func (r *Registry) Deleted(targetID, reason string) {
	r.mu.Lock()
	list := append([]*Session(nil), r.byTarget[targetID]...)
	delete(r.droppedAt, targetID)
	delete(r.announced, targetID)
	r.mu.Unlock()
	frame := protocol.BuildRetire(reason, "DELETED")
	for _, s := range list {
		_ = s.Sender.Send(frame)
		_ = s.Sender.Close(1008, "RUNNER_DELETED")
	}
}

// ReplacedClient retires connections belonging to an older client_id after re-registration.
func (r *Registry) ReplacedClient(targetID, oldClientID string) {
	if oldClientID == "" {
		return
	}
	r.mu.Lock()
	list := append([]*Session(nil), r.byTarget[targetID]...)
	r.mu.Unlock()
	frame := protocol.BuildRetire("target re-registered with a new credential", "SUPERSEDED")
	for _, s := range list {
		if s.ClientID == oldClientID {
			_ = s.Sender.Send(frame)
			_ = s.Sender.Close(1008, "RUNNER_REPLACED")
		}
	}
}

// ConnectedTargetIDs returns all target IDs that currently have at least one serving connection.
func (r *Registry) ConnectedTargetIDs() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]string, 0, len(r.byTarget))
	for tid := range r.byTarget {
		if r.servingLocked(tid) != nil {
			out = append(out, tid)
		}
	}
	return out
}

// HeartbeatTick pings all open sessions and drops stale ones past staleAfter.
func (r *Registry) HeartbeatTick(now time.Time) {
	r.mu.Lock()
	all := make([]*Session, 0, len(r.byConnID))
	for _, s := range r.byConnID {
		all = append(all, s)
	}
	r.mu.Unlock()

	hb := protocol.BuildHeartbeat()
	for _, s := range all {
		if r.staleAfter > 0 && now.Sub(s.LastHeardAt) > r.staleAfter {
			r.log.Warn("closing stale runner connection", "targetId", s.TargetID, "connId", s.Sender.ID())
			_ = s.Sender.Close(1001, "heartbeat stale")
			continue
		}
		if r.drainGrace > 0 && s.Draining && !s.DrainingAt.IsZero() && now.Sub(s.DrainingAt) > r.drainGrace {
			// Check if target already has a serving replacement.
			if r.Serving(s.TargetID) != nil {
				_ = s.Sender.Send(protocol.BuildRetire("superseded by upgraded runner", "SUPERSEDED"))
				_ = s.Sender.Close(1000, "superseded")
				continue
			}
		}
		_ = s.Sender.Send(hb)
	}
}

func (r *Registry) prepareAnnounceLocked(targetID string, fallbackVer *string) func() {
	if r.onConnChange == nil {
		return nil
	}
	state, upTo, ver := r.stateLocked(targetID)
	if ver == nil {
		ver = fallbackVer
	}
	upStr := ""
	if upTo != nil {
		upStr = *upTo
	}
	prev, hadPrev := r.announced[targetID]
	if hadPrev && prev.state == state && prev.upgradingTo == upStr {
		return nil
	}
	if !hadPrev && state == ConnDisconnected {
		return nil
	}
	r.announced[targetID] = announcedState{state: state, upgradingTo: upStr}
	listener := r.onConnChange
	connected := state == ConnConnected
	return func() {
		listener(targetID, connected, state, upTo, ver)
	}
}

// MarkLoginSeen records that a loginState frame arrived on the target's live connection.
func (r *Registry) MarkLoginSeen(targetID string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, s := range r.byTarget[targetID] {
		if s.Greeted && s.Sender.IsOpen() {
			s.LoginSeen = true
		}
	}
}

// LoginSeen reports whether any live greeted connection for targetID has delivered a loginState frame.
func (r *Registry) LoginSeen(targetID string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, s := range r.byTarget[targetID] {
		if s.Greeted && s.Sender.IsOpen() && s.LoginSeen {
			return true
		}
	}
	return false
}

// ResetInMemory closes every open runner session and clears all in-memory maps (used by tests).
func (r *Registry) ResetInMemory() {
	r.mu.Lock()
	sessions := make([]*Session, 0, len(r.byConnID))
	for _, s := range r.byConnID {
		sessions = append(sessions, s)
	}
	r.byConnID = map[string]*Session{}
	r.byTarget = map[string][]*Session{}
	r.droppedAt = map[string]time.Time{}
	r.announced = map[string]announcedState{}
	r.mu.Unlock()
	for _, s := range sessions {
		_ = s.Sender.Close(1000, "reset")
	}
}

// MarshalCapabilities returns canonical JSON bytes for a hello capabilities map.
func MarshalCapabilities(caps map[string]any) []byte {
	if caps == nil {
		return nil
	}
	raw, err := json.Marshal(caps)
	if err != nil {
		return nil
	}
	return raw
}
