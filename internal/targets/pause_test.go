package targets_test

import (
	"errors"
	"testing"
	"time"

	"qits.wohlben.eu/qits-system-goservice/internal/syserr"
	"qits.wohlben.eu/qits-system-goservice/internal/targets"
)

// What was already placing work on the target when the maintenance began is waited for, and its work refuses the pause (nodes-15).
func TestAPauseSeesWorkThatWasBeingPlaced(t *testing.T) {
	for _, placing := range []string{"a pass", "an admission"} {
		t.Run(placing, func(t *testing.T) {
			f := newOfflineFleet(t)
			if _, err := f.svc.SetMaintenance(f.ctx, f.lab, nil, nil, nil, nil, targets.Operator{}, time.Now().UTC()); err != nil {
				t.Fatal(err)
			}
			target, err := f.q.GetTarget(f.ctx, f.lab)
			if err != nil {
				t.Fatal(err)
			}
			lock := f.svc.Placing()[placing]
			lock.Lock()
			asked := make(chan error, 1)
			go func() {
				_, err := f.svc.MayPauseTunnel(f.ctx, target, 5*time.Minute)
				asked <- err
			}()
			select {
			case err := <-asked:
				lock.Unlock()
				t.Fatalf("answered %v before the work was placed", err)
			case <-time.After(300 * time.Millisecond):
			}
			f.allocVolume("rel-rr-1", f.lab, 0)
			lock.Unlock()
			var refused *syserr.Error
			if err := <-asked; !errors.As(err, &refused) || refused.Code != syserr.TargetBusy {
				t.Fatalf("got %v, want %s", err, syserr.TargetBusy)
			}
		})
	}
}
