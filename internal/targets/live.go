package targets

import (
	"context"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"qits.wohlben.eu/qits-integrations-golib/live"
	"qits.wohlben.eu/qits-system-goservice/internal/apigen"
)

const (
	// liveLease is the kind of a lease's frames.
	liveLease = "lease"
	// liveGap is the shortest time between two reads after commits.
	liveGap = 100 * time.Millisecond
	// liveReadTimeout bounds such a read.
	liveReadTimeout = 30 * time.Second
	// endedOverlap is how much further back than asked for a look reads the ended leases: ended_at is
	// when the sweep that ended the lease began, and its commit may come much later.
	endedOverlap = time.Minute
)

// liveLeases tells the open streams of GET /system/api/live what changes in the leases (qits-5566).
//
// A commit only wakes run, which reads the leases and publishes them all; the hub sends a connection
// only what is new to it. A lease row has no column that grows with each change, so Rev counts the
// reads: each takes its number before it reads. A frame of an earlier read may hold a newer row than
// one of a later read only when a commit came in between, and that commit makes another read: of run
// for this instance, of the hub's look for the other one that runs during a deployment.
type liveLeases struct {
	s       *Service
	hub     *live.Hub
	changed chan struct{} // holds one: something was committed since the last read began
	reads   atomic.Int64

	mu sync.Mutex // held for a whole read, so that the published reads are in order
	// live are the leases that were not ENDED when last read: the next read asks for them by id, to
	// see their end.
	live map[string]struct{}
}

type leaseScope struct{ ownerApp, slotType, targetID string }

// StartLive opens the live stream until ctx ends, which ends every open stream at once. Until it is
// called, ServeLiveLeases refuses with live.ErrClosed.
func (s *Service) StartLive(ctx context.Context) {
	l := &liveLeases{s: s, changed: make(chan struct{}, 1), live: map[string]struct{}{}}
	l.hub = live.NewHub(ctx, live.Options{Log: s.log, Look: func(ctx context.Context, since time.Time) error {
		return l.read(ctx, &since)
	}})
	s.live.Store(l)
	go l.run(ctx)
}

// tellLive says that a commit may have changed a lease. It reads nothing and waits for nobody.
func (s *Service) tellLive() {
	l := s.live.Load()
	if l == nil || l.hub.Open() == 0 {
		return // whoever connects from now on reads the committed row
	}
	select {
	case l.changed <- struct{}{}:
	default:
	}
}

// ServeLiveLeases answers r with the leases of scope and then each change of them, until the caller
// leaves or until, the expiry of its token. An error means that nothing is written yet.
func (s *Service) ServeLiveLeases(w http.ResponseWriter, r *http.Request, scope LeaseFilter, until time.Time) error {
	l := s.live.Load()
	if l == nil {
		return live.ErrClosed
	}
	return l.hub.Serve(w, r, live.Subscription{
		Until: until,
		Sees:  func(f live.Frame) bool { return scope.sees(f.Scope.(leaseScope)) },
		State: func(ctx context.Context) ([]live.Frame, error) {
			rev := l.reads.Add(1)
			views, err := s.ListLeases(ctx, scope)
			if err != nil {
				return nil, err
			}
			l.mu.Lock()
			defer l.mu.Unlock()
			for _, v := range views {
				l.live[v.ID] = struct{}{}
			}
			return leaseFrames(views, rev), nil
		},
	})
}

// sees is ListLeases' filter for one lease, whatever its state.
func (f LeaseFilter) sees(l leaseScope) bool {
	return (f.OwnerApp == nil || *f.OwnerApp == l.ownerApp) &&
		(f.SlotType == nil || *f.SlotType == l.slotType) &&
		(f.TargetID == nil || strings.EqualFold(*f.TargetID, l.targetID))
}

func leaseFrames(views []LeaseView, rev int64) []live.Frame {
	out := make([]live.Frame, 0, len(views))
	for _, v := range views {
		out = append(out, live.Frame{Kind: liveLease, ID: v.ID, Row: v, Rev: rev,
			Scope: leaseScope{ownerApp: v.OwnerApp, slotType: v.SlotType.String(), targetID: strOrEmpty(v.TargetID)}})
	}
	return out
}

func (l *liveLeases) run(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		case <-l.changed:
		}
		one, cancel := context.WithTimeout(ctx, liveReadTimeout)
		err := l.read(one, nil)
		cancel()
		if err != nil && ctx.Err() == nil {
			l.s.log.Warn("the live streams get this change of a lease with the next look", "error", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(liveGap):
		}
	}
}

// read publishes every lease that is not ENDED, and those that ended since they were last read. With
// since, also each that ended after it, which this instance may never have seen.
func (l *liveLeases) read(ctx context.Context, since *time.Time) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	rev := l.reads.Add(1)
	ids := make([]string, 0, len(l.live))
	for id := range l.live {
		ids = append(ids, id)
	}
	rows, err := l.s.q.ListLeasesLiveOrWithID(ctx, ids)
	if err != nil {
		return err
	}
	if since != nil {
		ended, err := l.s.q.ListLeasesEndedSince(ctx, since.Add(-endedOverlap))
		if err != nil {
			return err
		}
		rows = append(rows, ended...) // read later: of a lease in both, the hub keeps this one
	}
	l.hub.Publish(leaseFrames(l.s.leaseViews(ctx, rows), rev)...)
	clear(l.live)
	for _, r := range rows {
		if r.State != apigen.ListLeasesStateEnded.String() {
			l.live[r.ID] = struct{}{}
		}
	}
	return nil
}
