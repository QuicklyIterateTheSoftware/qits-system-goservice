package targets

import (
	"testing"
	"time"
)

// drain writes what is due, as recordDisk does when the database takes it.
func (h *diskHistory) drain(id string, free int64, at time.Time) []diskLow {
	due := h.observe(id, free, 100*gib, at)
	for _, l := range due {
		h.wrote(id, l)
	}
	return due
}

func TestTheDiskHistoryIsWrittenSeldom(t *testing.T) {
	at := time.Date(2026, 12, 27, 14, 0, 0, 0, time.UTC)
	var h diskHistory
	due := h.drain("a", 50*gib, at.Add(7*time.Second))
	if len(due) != 1 || !due[0].at.Equal(at) || due[0].free != 50*gib {
		t.Fatalf("the first report of an interval = %+v", due)
	}
	writes := 0
	for s := 12; s < 300; s += 5 { // up, down and below, by less than the step
		writes += len(h.drain("a", 50*gib-int64(s%3)*1000, at.Add(time.Duration(s)*time.Second)))
	}
	if writes != 0 {
		t.Errorf("%d writes for a disk that hardly moves", writes)
	}
	if due = h.drain("a", 48*gib, at.Add(299*time.Second)); len(due) != 1 || due[0].free != 48*gib {
		t.Errorf("a fall of 2 GiB = %+v", due)
	}
	h.drain("a", 48*gib-5, at.Add(299*time.Second))
	// The next interval's first report writes what is left of the one before, and itself.
	due = h.drain("a", 60*gib, at.Add(301*time.Second))
	if len(due) != 2 || due[0].free != 48*gib-5 || !due[1].at.Equal(at.Add(DiskHistoryInterval)) || due[1].free != 60*gib {
		t.Errorf("the next interval = %+v", due)
	}
	if due = h.drain("b", gib, at); len(due) != 1 {
		t.Errorf("another target = %+v", due)
	}
	h.drain("a", 60*gib, at.Add(306*time.Second))
	if n := len(h.lows["a"]); n != 1 {
		t.Errorf("%d intervals held, want the running one", n)
	}
}

// The disk that is full can be the database's own (qits-4266): what could not be written then is
// written once it can.
func TestTheDiskHistoryOutlastsADatabaseThatTakesNoWrites(t *testing.T) {
	at := time.Date(2026, 12, 27, 14, 0, 0, 0, time.UTC)
	var h diskHistory
	for i := range 3 {
		h.observe("a", int64(3-i)*gib, 100*gib, at.Add(time.Duration(i)*DiskHistoryInterval))
	}
	due := h.drain("a", 50*gib, at.Add(3*DiskHistoryInterval))
	if len(due) != 4 || due[0].free != 3*gib || due[2].free != gib || due[3].free != 50*gib {
		t.Fatalf("due = %+v", due)
	}
	for i := range 2 * diskHistoryUnwritten {
		h.observe("a", gib, 100*gib, at.Add(time.Duration(4+i)*DiskHistoryInterval))
	}
	if n := len(h.lows["a"]); n != diskHistoryUnwritten {
		t.Errorf("%d intervals held, want at most %d", n, diskHistoryUnwritten)
	}
	if !h.turned(true) || h.turned(true) || !h.turned(false) {
		t.Error("only a change is told")
	}
}
