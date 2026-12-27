package targets

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"qits.wohlben.eu/qits-system-goservice/internal/apigen"
	"qits.wohlben.eu/qits-system-goservice/internal/store"
	"qits.wohlben.eu/qits-system-goservice/internal/syserr"
)

// The history of every target's free disk (qits-4266, qits-5566), GET
// /system/api/targets/{id}/disk-history: the lowest free bytes in each DiskHistoryInterval, kept for
// DiskHistoryKeep. A target that reports nothing gets no rows.
const (
	DiskHistoryInterval = 5 * time.Minute
	DiskHistoryKeep     = 10 * 24 * time.Hour

	// diskHistoryStep is how far the free disk falls below what is stored before the running
	// interval is written again. What is left is written with the next interval's first report.
	diskHistoryStep = int64(1) << 30
	// diskHistoryUnwritten is how many intervals of a target wait for a database that takes no
	// writes, as when its own disk is full (qits-4266): a day.
	diskHistoryUnwritten = int(24 * time.Hour / DiskHistoryInterval)
	diskHistoryTimeout   = 2 * time.Second
)

// diskLow is the lowest free disk of one target in the interval that starts at at.
type diskLow struct {
	at          time.Time
	free, total int64
	stored      bool
	storedFree  int64
}

// diskHistory holds per target the running interval, last, and before it those not written yet.
type diskHistory struct {
	mu      sync.Mutex
	lows    map[string][]diskLow
	failing bool
}

// observe takes a report in and answers what to write now.
func (h *diskHistory) observe(targetID string, free, total int64, now time.Time) []diskLow {
	at := now.UTC().Truncate(DiskHistoryInterval)
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.lows == nil {
		h.lows = map[string][]diskLow{}
	}
	lows := h.lows[targetID]
	if n := len(lows); n == 0 || lows[n-1].at.Before(at) {
		lows = append(lows, diskLow{at: at, free: free, total: total})
	} else if last := &lows[n-1]; free < last.free {
		last.free, last.total = free, total
	}
	var due, keep []diskLow
	for i, l := range lows {
		running := i == len(lows)-1
		switch {
		case !l.stored, l.free < l.storedFree && (!running || l.storedFree-l.free >= diskHistoryStep):
			due = append(due, l)
		case !running:
			continue // over, and stored as it is
		}
		keep = append(keep, l)
	}
	h.lows[targetID] = keep[max(0, len(keep)-diskHistoryUnwritten):]
	return due
}

// wrote notes that l is stored.
func (h *diskHistory) wrote(targetID string, l diskLow) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for i := range h.lows[targetID] {
		if have := &h.lows[targetID][i]; have.at.Equal(l.at) {
			have.stored, have.storedFree = true, l.free
		}
	}
}

// turned notes whether the last write failed, and answers whether that is new.
func (h *diskHistory) turned(failing bool) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	was := h.failing
	h.failing = failing
	return was != failing
}

func (h *diskHistory) reset() {
	h.mu.Lock()
	h.lows, h.failing = nil, false
	h.mu.Unlock()
}

// recordDisk keeps a report's disk in the history. What cannot be written now is tried again with the
// target's next report.
func (s *Service) recordDisk(ctx context.Context, targetID string, used, total *int64, now time.Time) {
	if used == nil || total == nil || *total <= 0 {
		return
	}
	free := *total - min(max(*used, 0), *total)
	due := s.disks.observe(targetID, free, *total, now)
	if len(due) == 0 {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, diskHistoryTimeout)
	defer cancel()
	for _, l := range due {
		if err := s.q.RecordTargetDiskLow(ctx, store.RecordTargetDiskLowParams{
			TargetID: targetID, At: l.at, LowestFreeBytes: l.free, TotalBytes: l.total,
		}); err != nil {
			if s.disks.turned(true) {
				s.log.Warn("the disk history cannot be written; it is tried again with every report", "targetId", targetID, "error", err)
			}
			return
		}
		s.disks.wrote(targetID, l)
	}
	s.disks.turned(false)
}

// DiskHistory is the stored history of a target from since on, oldest first.
func (s *Service) DiskHistory(ctx context.Context, targetID string, since time.Time) (apigen.TargetDiskHistory, error) {
	t, err := s.q.GetTarget(ctx, targetID)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			err = syserr.NotFound("No target " + targetID)
		}
		return apigen.TargetDiskHistory{}, err
	}
	rows, err := s.q.ListTargetDiskHistory(ctx, store.ListTargetDiskHistoryParams{TargetID: targetID, At: since})
	if err != nil {
		return apigen.TargetDiskHistory{}, err
	}
	out := apigen.TargetDiskHistory{Name: t.Name, Points: make([]apigen.TargetDiskPoint, 0, len(rows))}
	for _, r := range rows {
		out.Points = append(out.Points, apigen.TargetDiskPoint{At: r.At.UTC(), LowestFreeBytes: r.LowestFreeBytes, TotalBytes: r.TotalBytes})
	}
	return out, nil
}
