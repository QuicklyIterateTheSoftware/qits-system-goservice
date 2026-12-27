package targets_test

import (
	"bytes"
	"errors"
	"log"
	"log/slog"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"qits.wohlben.eu/qits-integrations-golib/ids"
	"qits.wohlben.eu/qits-system-goservice/internal/protocol"
	"qits.wohlben.eu/qits-system-goservice/internal/store"
	"qits.wohlben.eu/qits-system-goservice/internal/targets"
)

// estateLog is a log the service may still write to while the test reads it.
type estateLog struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (l *estateLog) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buf.Write(p)
}

// take answers what was logged since the last take.
func (l *estateLog) take() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	out := l.buf.String()
	l.buf.Reset()
	return out
}

// estateRig is a lease rig whose service logs into the answered log.
func estateRig(t *testing.T) (*leaseRig, *estateLog) {
	t.Helper()
	logged := &estateLog{}
	// The rig hands slog.Default() to the service. SetDefault redirects the log package too.
	prev, out, flags := slog.Default(), log.Writer(), log.Flags()
	defer func() {
		slog.SetDefault(prev)
		log.SetOutput(out)
		log.SetFlags(flags)
	}()
	slog.SetDefault(slog.New(slog.NewTextHandler(logged, nil)))
	return leaseNewRig(t, nil, nil), logged
}

// Each read of the estate after its leases fails alone: no estate is sent, because a runner cannot
// tell a list that was not read from an empty one (qits-5465).
func TestAllocNoEstateIsSentWhenOneOfItsReadsFails(t *testing.T) {
	r, logged := estateRig(t)
	lab := r.target("lab", 0)
	s := r.connect(lab)

	const held, purged, lost = "ws-held", "ws-purging", "ws-lost"
	for _, wk := range []string{held, purged} {
		if _, err := r.q.CreateWorkVolume(r.ctx, store.CreateWorkVolumeParams{
			OwnerApp: "qits-workspaces", WorkKey: wk, TargetID: lab, VolumeName: targets.WorkVolumeName(wk, lab),
			CreatedAt: time.Now().UTC().Add(-time.Hour),
		}); err != nil {
			t.Fatalf("volume %s: %v", wk, err)
		}
	}
	r.exec("update work_volume set purge_requested_at=now() where work_key=$1", purged)
	r.exec("insert into lost_work_volume (target_id, volume_name, owner_app, work_key, lost_at) values ($1,$2,'qits-workspaces',$3,now())",
		lab, targets.WorkVolumeName(lost, lab), lost)
	setWarm(t, r.ctx, r.q, "2026.1220.194722")

	// The reads after the leases, in the order the estate makes them.
	reads := []struct {
		name string
		call func() error
	}{
		{"purging", func() error { _, err := r.q.ListPurgingWorkVolumesByTarget(r.ctx, lab); return err }},
		{"lost", func() error { _, err := r.q.ListLostWorkVolumesByTarget(r.ctx, lab); return err }},
		{"held", func() error { _, err := r.q.ListHeldWorkVolumesByTarget(r.ctx, lab); return err }},
		{"target", func() error { _, err := r.q.GetTarget(r.ctx, lab); return err }},
		{"warm images", func() error { _, err := r.q.ListWarmImages(r.ctx); return err }},
	}

	// Held and purging volumes are one table: a view in its place fails the rows of one of them only.
	// The divisor depends on the row, so postgres cannot fold it away.
	workVolumeFailing := func(rows string) []string {
		return []string{
			"alter table work_volume rename to work_volume_x",
			`create view work_volume as select owner_app, work_key, target_id, volume_name, created_at, purge_requested_at,
				peak_release_memory / (case when purge_requested_at ` + rows + ` then 0 else 1 end) as peak_release_memory,
				lost_at, lost_detail, run_started_at from work_volume_x`,
		}
	}
	restoreWorkVolume := []string{"drop view work_volume", "alter table work_volume_x rename to work_volume"}
	rename := func(table string) (breaks, restores []string) {
		return []string{"alter table " + table + " rename to " + table + "_x"},
			[]string{"alter table " + table + "_x rename to " + table}
	}

	type breaking struct {
		read            string
		breaks, restore []string
	}
	cases := []breaking{
		{read: "purging", breaks: workVolumeFailing("is not null"), restore: restoreWorkVolume},
		{read: "held", breaks: workVolumeFailing("is null"), restore: restoreWorkVolume},
	}
	for _, c := range []struct{ read, table string }{{"lost", "lost_work_volume"}, {"target", "target"}, {"warm images", "warm_image"}} {
		breaks, restores := rename(c.table)
		cases = append(cases, breaking{read: c.read, breaks: breaks, restore: restores})
	}

	for _, c := range cases {
		t.Run(c.read, func(t *testing.T) {
			for _, sql := range c.breaks {
				r.exec(sql)
			}
			var failed []string
			var readErr error
			for _, rd := range reads {
				if err := rd.call(); err != nil {
					failed, readErr = append(failed, rd.name), err
				}
			}
			if !slices.Equal(failed, []string{c.read}) {
				t.Fatalf("failing reads %v, want only %s", failed, c.read)
			}
			s.clear()
			logged.take()
			r.svc.PushEstate(r.ctx, lab)
			if sent := s.typed(protocol.TypeEstate); len(sent) != 0 {
				t.Errorf("an estate was sent: %v", sent)
			}
			warned := false
			for line := range strings.Lines(logged.take()) {
				warned = warned || strings.Contains(line, "level=WARN") && strings.Contains(line, "failed building estate frame") &&
					strings.Contains(line, "targetId="+lab) && strings.Contains(line, "error="+strconv.Quote(readErr.Error()))
			}
			if !warned {
				t.Errorf("no warning names %s and %v", lab, readErr)
			}

			for _, sql := range c.restore {
				r.exec(sql)
			}
			s.clear()
			r.svc.PushEstate(r.ctx, lab)
			sent := s.typed(protocol.TypeEstate)
			if len(sent) != 1 {
				t.Fatalf("%d estate frames after the restore", len(sent))
			}
			workVolumes, _ := sent[0]["workVolumes"].([]string)
			purges, _ := sent[0]["purges"].([]string)
			if !slices.Contains(workVolumes, held) || !slices.Contains(purges, targets.WorkVolumeName(purged, lab)) {
				t.Errorf("estate after the restore: workVolumes %v, purges %v", workVolumes, purges)
			}
		})
	}

	// A target that is gone gets no estate either.
	if _, err := r.svc.EstateOf(r.ctx, ids.New().String()); !errors.Is(err, pgx.ErrNoRows) {
		t.Fatalf("a gone target: %v", err)
	}
}
