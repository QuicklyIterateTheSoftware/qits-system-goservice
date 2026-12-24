package runner

import (
	"context"
	"errors"
	"sync"
	"time"

	"qits.wohlben.eu/qits-system-goservice/internal/apigen"
)

// portSender is an in-memory Sender: it records what it was sent and how it was closed, and may
// answer each frame through onSend (which runs outside its lock, like a runner's reply would).
type portSender struct {
	id string

	mu        sync.Mutex
	frames    []map[string]any
	closed    bool
	closeCode int
	reason    string
	sendErr   error
	onSend    func(frame map[string]any)
}

func newPortSender(id string) *portSender { return &portSender{id: id} }

func (s *portSender) ID() string { return s.id }

func (s *portSender) Send(frame map[string]any) error {
	s.mu.Lock()
	if s.sendErr != nil {
		err := s.sendErr
		s.mu.Unlock()
		return err
	}
	s.frames = append(s.frames, frame)
	hook := s.onSend
	s.mu.Unlock()
	if hook != nil {
		hook(frame)
	}
	return nil
}

func (s *portSender) Close(code int, reason string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.closed, s.closeCode, s.reason = true, code, reason
	return nil
}

func (s *portSender) IsOpen() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return !s.closed
}

func (s *portSender) types() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]string, 0, len(s.frames))
	for _, f := range s.frames {
		out = append(out, f["type"].(string))
	}
	return out
}

func (s *portSender) last() map[string]any {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.frames) == 0 {
		return nil
	}
	return s.frames[len(s.frames)-1]
}

func (s *portSender) closedWith() (bool, int, string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.closed, s.closeCode, s.reason
}

// portDroppedStore is an in-memory DroppedStore that can be told to fail.
type portDroppedStore struct {
	mu      sync.Mutex
	at      map[string]time.Time
	cleared []string
	fail    bool
}

func newPortDroppedStore() *portDroppedStore { return &portDroppedStore{at: map[string]time.Time{}} }

var errPortStore = errors.New("store down")

func (d *portDroppedStore) GetDroppedAt(_ context.Context, id string) (*time.Time, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.fail {
		return nil, errPortStore
	}
	if t, ok := d.at[id]; ok {
		return &t, nil
	}
	return nil, nil
}

func (d *portDroppedStore) SetDroppedAt(_ context.Context, id string, at time.Time) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.fail {
		return errPortStore
	}
	d.at[id] = at
	return nil
}

func (d *portDroppedStore) ClearDroppedAt(_ context.Context, id string) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.fail {
		return errPortStore
	}
	delete(d.at, id)
	d.cleared = append(d.cleared, id)
	return nil
}

func (d *portDroppedStore) get(id string) (time.Time, bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	t, ok := d.at[id]
	return t, ok
}

// portAnnouncement is one ConnectionListener call.
type portAnnouncement struct {
	target      string
	connected   bool
	state       apigen.TargetConnectionState
	upgradingTo string
	version     string
}

type portListener struct {
	mu  sync.Mutex
	got []portAnnouncement
}

func (l *portListener) fn(targetID string, connected bool, state apigen.TargetConnectionState, upgradingTo, runnerVersion *string) {
	a := portAnnouncement{target: targetID, connected: connected, state: state}
	if upgradingTo != nil {
		a.upgradingTo = *upgradingTo
	}
	if runnerVersion != nil {
		a.version = *runnerVersion
	}
	l.mu.Lock()
	l.got = append(l.got, a)
	l.mu.Unlock()
}

func (l *portListener) all() []portAnnouncement {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]portAnnouncement(nil), l.got...)
}

// portGreeted registers a session and greets it as a serving runner of version.
func portGreeted(r *Registry, target, client, connID, version string) *portSender {
	s := newPortSender(connID)
	r.Register(target, client, s)
	r.MarkGreeted(context.Background(), connID, version, nil, "")
	return s
}
